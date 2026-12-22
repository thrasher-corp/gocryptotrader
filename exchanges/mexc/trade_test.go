package mexc

import (
	"context"
	"errors"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// The replies below are the venue's documented examples, as no credentials were available to record live ones. Some
// values are changed from the examples' zeros or empties, so that more fields' decoding is checked. The order query and
// cancel examples carry numeric order IDs, which MEXC sends as strings as its New Order example does, so those replies
// quote them. They also name cumulativeQuoteQty, and the Query Order example Qty, where OrderDetail decodes
// cummulativeQuoteQty and origQty, so those replies use OrderDetail's names

var (
	// tradeOrderStatuses are the order statuses MEXC documents
	tradeOrderStatuses = []string{"NEW", "FILLED", "PARTIALLY_FILLED", "CANCELED", "PARTIALLY_CANCELED"}
	// tradeOrderTypes are the order types MEXC documents
	tradeOrderTypes = []string{typeLimit, typeMarket, typeLimitMaker, typeImmediateOrCancel, typeFillOrKill, typeStopMarketOrder}
	// tradeOrderSides are the order sides MEXC documents
	tradeOrderSides = []string{"BUY", "SELL"}
	// tradeUnknownOrderRefusal is the refusal MEXC documents for a request naming an order it cannot find, not verified
	// live
	tradeUnknownOrderRefusal = tradeVenueRefusal{Code: -2011, Message: "Unknown order sent"}
)

// tradeLiveOrders serialises the live cases placing and cancelling spot orders, as a cancel-all case would otherwise
// cancel another case's order before it does
var tradeLiveOrders sync.Mutex

// tradeLockLiveOrders holds tradeLiveOrders until the test and the cleanups it registers later have finished
func tradeLockLiveOrders(t *testing.T) {
	t.Helper()
	tradeLiveOrders.Lock()
	t.Cleanup(tradeLiveOrders.Unlock)
}

// tradeLiveRestingOrder returns a post-only buy of spotTradablePair a tenth below the best bid, worth about 6 USDT,
// which rests unfilled
func tradeLiveRestingOrder(t *testing.T, ex *Exchange) *NewOrderRequest {
	t.Helper()
	ticker, err := ex.GetSymbolOrderbookTicker(t.Context(), spotTradablePair)
	require.NoError(t, err, "GetSymbolOrderbookTicker must not error")
	require.NotNil(t, ticker, "GetSymbolOrderbookTicker must return the best bid")
	price := math.Floor(ticker.BidPrice.Float64() * 0.9)
	require.Positive(t, price, "the resting price must be positive")
	return &NewOrderRequest{Symbol: spotTradablePair, Side: "BUY", OrderType: typeLimitMaker, Quantity: math.Ceil(6/price*1e6) / 1e6, Price: price}
}

// tradePlaceLiveOrder places a resting spot order, which is cancelled once the test ends
func tradePlaceLiveOrder(t *testing.T, ex *Exchange) (*NewOrderRequest, *OrderDetail) {
	t.Helper()
	req := tradeLiveRestingOrder(t, ex)
	placed, err := ex.NewOrder(t.Context(), req)
	require.NoError(t, err, "NewOrder must place the resting order")
	require.NotNil(t, placed, "NewOrder must return the placed order")
	require.NotEmpty(t, placed.OrderID, "the placed order must carry its ID")
	tradeCancelLiveOrderOnCleanup(t, ex, placed.OrderID)
	return req, placed
}

// tradeCancelLiveOrderOnCleanup cancels a live spot order once the test ends and checks it no longer rests, whichever
// cancel took it first
func tradeCancelLiveOrderOnCleanup(t *testing.T, ex *Exchange, orderID string) {
	t.Helper()
	ctx := context.WithoutCancel(t.Context())
	t.Cleanup(func() {
		_, cancelErr := ex.CancelTradeOrder(ctx, spotTradablePair, orderID, "", "")
		o, err := ex.GetOrderByID(ctx, spotTradablePair, "", orderID)
		require.NoErrorf(t, err, "GetOrderByID must read order %s back", orderID)
		require.NotNilf(t, o, "GetOrderByID must return order %s", orderID)
		assert.Containsf(t, []string{"CANCELED", "PARTIALLY_CANCELED", "FILLED"}, o.Status, "order %s should no longer rest once cancelled; the cancel returned %v", orderID, cancelErr)
	})
}

// tradeAssertLiveOrder reads a live spot order back and checks it carries the request's terms and the status given
func tradeAssertLiveOrder(t *testing.T, ex *Exchange, orderID string, req *NewOrderRequest, status string) {
	t.Helper()
	o, err := ex.GetOrderByID(t.Context(), req.Symbol, "", orderID)
	require.NoErrorf(t, err, "GetOrderByID must read order %s back", orderID)
	require.NotNilf(t, o, "GetOrderByID must return order %s", orderID)
	assert.Equalf(t, []any{req.Symbol.String(), orderID, req.Side, req.OrderType, req.Price, req.Quantity, status},
		[]any{o.Symbol, o.OrderID, o.Side, o.Type, o.Price.Float64(), o.OriginalQuantity.Float64(), o.Status},
		"order %s should carry the terms it was placed with and be %s", orderID, status)
}

// tradeAssertLiveOrderValues checks a live spot order holds documented values for the pair asked for
func tradeAssertLiveOrderValues(t *testing.T, o *OrderDetail, pair currency.Pair, statuses []string) {
	t.Helper()
	require.NotNil(t, o, "an order must not be null")
	assert.Equalf(t, pair.String(), o.Symbol, "order %s should be for the pair asked for", o.OrderID)
	assert.NotEmpty(t, o.OrderID, "an order should carry its ID")
	assert.Containsf(t, statuses, o.Status, "order %s should have a status listed", o.OrderID)
	assert.Containsf(t, tradeOrderTypes, o.Type, "order %s should have a documented type", o.OrderID)
	assert.Containsf(t, tradeOrderSides, o.Side, "order %s should have a documented side", o.OrderID)
	assert.GreaterOrEqualf(t, o.Price.Float64(), 0.0, "order %s should not have a negative price", o.OrderID)
	assert.Truef(t, o.OriginalQuantity.Float64() > 0 || o.OriginalQuoteOrderQuantity.Float64() > 0, "order %s should have a quantity or a quote quantity", o.OrderID)
	assert.GreaterOrEqualf(t, o.ExecutedQuantity.Float64(), 0.0, "order %s should not have a negative executed quantity", o.OrderID)
}

// tradeVenueRefusal is the code and message of a request the spot venue refused
type tradeVenueRefusal struct {
	Code    int64  `json:"code"`
	Message string `json:"msg"`
}

// tradeRefusal returns the refusal an error carries, which the spot venue answers with an HTTP error status and a body
// carrying its code and message
func tradeRefusal(err error) (tradeVenueRefusal, bool) {
	var refusal tradeVenueRefusal
	if errors.Is(err, request.ErrBadStatus) {
		if _, body, found := strings.Cut(err.Error(), "raw response: "); found &&
			json.Unmarshal([]byte(strings.TrimSuffix(body, ", "+request.ErrAuthRequestFailed.Error())), &refusal) == nil {
			return refusal, true
		}
	}
	return tradeVenueRefusal{}, false
}

// tradeAssertRefusal checks err is the spot venue's refusal with the code and message expected
func tradeAssertRefusal(t *testing.T, err error, expected tradeVenueRefusal) {
	t.Helper()
	refusal, ok := tradeRefusal(err)
	require.Truef(t, ok, "the venue must have refused the request rather than failed it otherwise: %v", err)
	assert.Equal(t, expected, refusal, "the refusal should carry the code and message expected")
}

func TestTradeRefusal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int
		reply  string
		exp    tradeVenueRefusal
		ok     bool
	}{
		{name: "a refusal", status: http.StatusBadRequest, reply: `{"code":-2013,"msg":"Order does not exist."}`, exp: tradeVenueRefusal{Code: -2013, Message: "Order does not exist."}, ok: true},
		{name: "a refusal of a positive code", status: http.StatusBadRequest, reply: `{"code":22222,"msg":"Record does not exist"}`, exp: tradeVenueRefusal{Code: 22222, Message: "Record does not exist"}, ok: true},
		{name: "a forbidden request", status: http.StatusForbidden, reply: `Forbidden`},
		{name: "a body other than a refusal", status: http.StatusBadRequest, reply: `[1,2]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				http.Error(w, tc.reply, tc.status)
			}))
			_, err := ex.GetOrderByID(t.Context(), spotTradablePair, "", "1234")
			require.ErrorIs(t, err, request.ErrBadStatus, "an HTTP error status must fail the request")
			refusal, ok := tradeRefusal(err)
			assert.Equal(t, []any{tc.exp, tc.ok}, []any{refusal, ok}, "tradeRefusal should read the venue's code and message only from a refusal")
		})
	}

	t.Run("an error other than an HTTP refusal", func(t *testing.T) {
		t.Parallel()
		refusal, ok := tradeRefusal(fmt.Errorf("%w raw response: %s", common.ErrNilPointer, `{"code":-2013,"msg":"Order does not exist."}`))
		assert.Equal(t, []any{tradeVenueRefusal{}, false}, []any{refusal, ok}, "an error which is not an HTTP refusal should not be read as one")
	})
}

// tradePreciseNumber returns the PreciseNumber of a decimal string
func tradePreciseNumber(t *testing.T, s string) types.PreciseNumber {
	t.Helper()
	n, err := types.NewPreciseNumberFromString(s)
	require.NoErrorf(t, err, "NewPreciseNumberFromString must read %s", s)
	return n
}

func TestNewTestOrder(t *testing.T) {
	t.Parallel()
	t.Run("nil request is refused", func(t *testing.T) {
		t.Parallel()
		_, err := e.NewTestOrder(t.Context(), nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "NewTestOrder should refuse a nil request")
	})

	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			req  *NewOrderRequest
			want url.Values
		}{
			{
				name: "every field a limit order takes",
				req:  &NewOrderRequest{Symbol: currency.NewBTCUSDT(), NewClientOrderID: "123123", Side: "BUY", OrderType: "limit", Quantity: 1, Price: 25000, SelfTradePreventionMode: "CANCEL_MAKER"},
				want: url.Values{"symbol": {"BTCUSDT"}, "newClientOrderId": {"123123"}, "side": {"BUY"}, "type": {"LIMIT"}, "quantity": {"1"}, "price": {"25000"}, "stpMode": {"CANCEL_MAKER"}},
			},
			{
				name: "the required fields",
				req:  &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: "BUY", OrderType: "limit", Quantity: 1, Price: 25000},
				want: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "quantity": {"1"}, "price": {"25000"}},
			},
			{
				name: "a market order by quote quantity",
				req:  &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: "BUY", OrderType: "market", QuoteOrderQuantity: 50},
				want: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"MARKET"}, "quoteOrderQty": {"50"}},
			},
			{
				name: "a market sell by base quantity",
				req:  &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: "SELL", OrderType: "market", Quantity: 0.5},
				want: url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"MARKET"}, "quantity": {"0.5"}},
			},
			{
				name: "a market sell with a self-trade prevention mode",
				req:  &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: "SELL", OrderType: "market", Quantity: 0.5, SelfTradePreventionMode: "CANCEL_BOTH"},
				want: url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"MARKET"}, "quantity": {"0.5"}, "stpMode": {"CANCEL_BOTH"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				sent := *tc.req
				testSentRequest(t, `{}`, func(ex *Exchange) error {
					result, err := ex.NewTestOrder(t.Context(), tc.req)
					assert.Equal(t, &OrderDetail{}, result, "NewTestOrder should return the venue's empty reply")
					return err
				}, http.MethodPost, "/api/v3/order/test", tc.want)
				assert.Equal(t, sent, *tc.req, "NewTestOrder should leave the request as it was")
			})
		}
	})

	testOrder := spotRoute{
		method: http.MethodPost,
		path:   "order/test",
		params: url.Values{"symbol": {"BTCUSDT"}, "newClientOrderId": {"123123"}, "side": {"SELL"}, "type": {"LIMIT"}, "quantity": {"1"}, "price": {"123456.78"}},
		reply:  `{}`,
	}
	testOrderRequest := func() *NewOrderRequest {
		return &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", Side: "SELL", OrderType: typeLimit, Quantity: 1, Price: 123456.78}
	}

	t.Run("a test order draws on the IP limit", func(t *testing.T) {
		t.Parallel()
		handler, requests := countRequests(spotHandler(t, testOrder))
		ex := testExchangeFor(t, handler, liveUnavailable)
		// With no other endpoint's limiter held, a request drawing on another budget fails before it is sent
		request.WithLimiter(request.RateLimitDefinitions{testNewOrderEPL: rateLimits[testNewOrderEPL]})(ex.Requester)
		result, err := ex.NewTestOrder(t.Context(), testOrderRequest())
		require.NoError(t, err, "NewTestOrder must draw on its own limit, outside the order budget")
		assert.Equal(t, &OrderDetail{}, result, "NewTestOrder should return the venue's empty reply")
		assert.EqualValues(t, 1, requests.Load(), "NewTestOrder should send one request")
	})

	for _, tc := range []struct {
		name string
		req  *NewOrderRequest
		err  error
	}{
		{"no symbol", &NewOrderRequest{NewClientOrderID: "123123", Side: "SELL", OrderType: typeLimit, Quantity: 1, Price: 123456.78}, currency.ErrSymbolStringEmpty},
		{"no side", &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", OrderType: typeLimit, Quantity: 1, Price: 123456.78}, order.ErrSideIsInvalid},
		{"no order type", &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", Side: "SELL", Quantity: 1, Price: 123456.78}, order.ErrTypeIsInvalid},
		{"a limit order without a quantity", &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", Side: "SELL", OrderType: typeLimit, Price: 123456.78}, limits.ErrAmountBelowMin},
		{"a limit order without a price", &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", Side: "SELL", OrderType: typeLimit, Quantity: 1}, limits.ErrPriceBelowMin},
		{"a market order without an amount", &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", Side: "SELL", OrderType: typeMarket, Price: 123456.78}, limits.ErrAmountBelowMin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := newUnsentTestExchange(t).NewTestOrder(t.Context(), tc.req)
			assert.ErrorIsf(t, err, tc.err, "NewTestOrder should refuse %s before sending it", tc.name)
		})
	}

	handler, requests := countRequests(spotHandler(t, testOrder))
	ex := testExchangeFor(t, handler, liveReadOnly)
	result, err := ex.NewTestOrder(t.Context(), testOrderRequest())
	require.NoError(t, err, "NewTestOrder must not error")
	// The venue validates a test order without placing it, so live it returns no order either
	assert.Equal(t, &OrderDetail{}, result, "NewTestOrder should return the venue's empty reply")
	if mockTests {
		assert.EqualValues(t, 1, requests.Load(), "NewTestOrder should send one request")
	}
}

func TestNewOrder(t *testing.T) {
	t.Parallel()
	t.Run("nil request is refused", func(t *testing.T) {
		t.Parallel()
		_, err := e.NewOrder(t.Context(), nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "NewOrder should refuse a nil request")
	})

	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			req  *NewOrderRequest
			want url.Values
		}{
			{
				name: "every field a limit order takes",
				req:  &NewOrderRequest{Symbol: currency.NewBTCUSDT(), NewClientOrderID: "123123", Side: "BUY", OrderType: "limit", Quantity: 1, Price: 25000, SelfTradePreventionMode: "CANCEL_MAKER"},
				want: url.Values{"symbol": {"BTCUSDT"}, "newClientOrderId": {"123123"}, "side": {"BUY"}, "type": {"LIMIT"}, "quantity": {"1"}, "price": {"25000"}, "stpMode": {"CANCEL_MAKER"}},
			},
			{
				name: "the required fields",
				req:  &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: "BUY", OrderType: "limit", Quantity: 1, Price: 25000},
				want: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "quantity": {"1"}, "price": {"25000"}},
			},
			{
				name: "a market order by quote quantity",
				req:  &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: "BUY", OrderType: "market", QuoteOrderQuantity: 50},
				want: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"MARKET"}, "quoteOrderQty": {"50"}},
			},
			{
				name: "a market sell by base quantity",
				req:  &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: "SELL", OrderType: "market", Quantity: 0.5},
				want: url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"MARKET"}, "quantity": {"0.5"}},
			},
			{
				name: "a market sell with a self-trade prevention mode",
				req:  &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: "SELL", OrderType: "market", Quantity: 0.5, SelfTradePreventionMode: "CANCEL_TAKER"},
				want: url.Values{"symbol": {"BTCUSDT"}, "side": {"SELL"}, "type": {"MARKET"}, "quantity": {"0.5"}, "stpMode": {"CANCEL_TAKER"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				sent := *tc.req
				testSentRequest(t, `{"symbol":"BTCUSDT","orderId":"1"}`, func(ex *Exchange) error {
					result, err := ex.NewOrder(t.Context(), tc.req)
					assert.Equal(t, &OrderDetail{Symbol: "BTCUSDT", OrderID: "1"}, result, "NewOrder should decode the venue's reply")
					return err
				}, http.MethodPost, "/api/v3/order", tc.want)
				assert.Equal(t, sent, *tc.req, "NewOrder should leave the request as it was")
			})
		}
	})

	// The venue takes one of quantity or quoteOrderQty for a MARKET order and has no price for it
	t.Run("market order parameters", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name                                string
			orderType                           string
			quantity, quoteOrderQuantity, price float64
			expected                            url.Values
		}{
			{"market with both amounts", "MARKET", 1, 50, 0, url.Values{"quoteOrderQty": {"50"}}},
			{"market with a price", "MARKET", 1, 0, 25000, url.Values{"quantity": {"1"}}},
			{"market by quote", "MARKET", 0, 50, 25000, url.Values{"quoteOrderQty": {"50"}}},
			{"limit", "LIMIT", 1, 0, 25000, url.Values{"quantity": {"1"}, "price": {"25000"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var got url.Values
				e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					got = r.URL.Query()
					_, _ = w.Write([]byte(`{"symbol":"BTCUSDT","orderId":"1"}`))
				}))
				result, err := e.NewOrder(t.Context(), &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: "BUY", OrderType: tc.orderType, Quantity: tc.quantity, QuoteOrderQuantity: tc.quoteOrderQuantity, Price: tc.price})
				require.NoError(t, err, "NewOrder must not error")
				assert.Equal(t, &OrderDetail{Symbol: "BTCUSDT", OrderID: "1"}, result, "NewOrder should decode the venue's reply")
				for _, field := range []string{"quantity", "quoteOrderQty", "price"} {
					assert.Equalf(t, tc.expected.Get(field), got.Get(field), "%s should be sent only when the order type takes it", field)
				}
			})
		}
	})

	placement := spotRoute{
		method: http.MethodPost,
		path:   "order",
		params: url.Values{"symbol": {"MXUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "quantity": {"50"}, "price": {"0.1"}, "stpMode": {"CANCEL_MAKER"}},
		reply: `{"symbol":"MXUSDT","orderId":"06a480e69e604477bfb48dddd5f0b750","orderListId":-1,"price":"0.1","origQty":"50","type":"LIMIT",` +
			`"side":"BUY","stpMode":"CANCEL_MAKER","transactTime":1666676533741}`,
	}
	placementRequest := func() *NewOrderRequest {
		return &NewOrderRequest{Symbol: currency.NewPair(currency.MX, currency.USDT), Side: "BUY", OrderType: typeLimit, Quantity: 50, Price: 0.1, SelfTradePreventionMode: "CANCEL_MAKER"}
	}
	documentedPlacement := &OrderDetail{
		Symbol:                  "MXUSDT",
		OrderID:                 "06a480e69e604477bfb48dddd5f0b750",
		OrderListID:             -1,
		Price:                   0.1,
		OriginalQuantity:        50,
		Type:                    "LIMIT",
		Side:                    "BUY",
		TransactTime:            types.Time(time.UnixMilli(1666676533741)),
		SelfTradePreventionMode: "CANCEL_MAKER",
	}

	t.Run("an order draws on the order budget", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, spotHandler(t, placement), liveUnavailable)
		// With no other endpoint's limiter held, a request drawing on another budget fails before it is sent
		request.WithLimiter(request.RateLimitDefinitions{newOrderEPL: rateLimits[newOrderEPL]})(ex.Requester)
		result, err := ex.NewOrder(t.Context(), placementRequest())
		require.NoError(t, err, "NewOrder must draw on the order budget it shares with cancels")
		assert.Equal(t, documentedPlacement, result, "NewOrder should decode every field")
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		tradeLockLiveOrders(t)
		req := tradeLiveRestingOrder(t, ex)
		start := time.Now()
		result, err := ex.NewOrder(t.Context(), req)
		require.NoError(t, err, "NewOrder must place the resting order")
		require.NotNil(t, result, "NewOrder must return the placed order")
		require.NotEmpty(t, result.OrderID, "the placed order must carry its ID")
		tradeCancelLiveOrderOnCleanup(t, ex, result.OrderID)
		assert.Equal(t, []any{spotTradablePair.String(), req.Side, req.OrderType, req.Price, req.Quantity},
			[]any{result.Symbol, result.Side, result.Type, result.Price.Float64(), result.OriginalQuantity.Float64()},
			"NewOrder should return the order with the terms it was placed with")
		assert.WithinRange(t, result.TransactTime.Time(), start.Add(-10*time.Second), time.Now().Add(10*time.Second), "the order should be placed within 10 seconds of the request")
		tradeAssertLiveOrder(t, ex, result.OrderID, req, "NEW")
	})

	for _, tc := range []struct {
		name string
		req  *NewOrderRequest
		err  error
	}{
		{"no symbol", &NewOrderRequest{NewClientOrderID: "123123", Side: "SELL", OrderType: typeLimit, Quantity: 1, Price: 123456.78}, currency.ErrSymbolStringEmpty},
		{"no side", &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", OrderType: typeLimit, Quantity: 1, Price: 123456.78}, order.ErrSideIsInvalid},
		{"no order type", &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", Side: "SELL", Quantity: 1, Price: 123456.78}, order.ErrTypeIsInvalid},
		{"a limit order without a quantity", &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", Side: "SELL", OrderType: typeLimit, Price: 123456.78}, limits.ErrAmountBelowMin},
		{"a limit order without a price", &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", Side: "SELL", OrderType: typeLimit, Quantity: 1}, limits.ErrPriceBelowMin},
		{"a market order without an amount", &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", Side: "SELL", OrderType: typeMarket, Price: 123456.78}, limits.ErrAmountBelowMin},
		// IMMEDIATE_OR_CANCEL and FILL_OR_KILL are limit order types on MEXC, so both require a price
		{"an IOC order without a price", &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", Side: "SELL", OrderType: typeImmediateOrCancel, Quantity: 1}, limits.ErrPriceBelowMin},
		{"an FOK order without a price", &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", Side: "SELL", OrderType: typeFillOrKill, Quantity: 1}, limits.ErrPriceBelowMin},
		{"an FOK order without a quantity", &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", Side: "SELL", OrderType: typeFillOrKill, Price: 123456.78}, limits.ErrAmountBelowMin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := newUnsentTestExchange(t).NewOrder(t.Context(), tc.req)
			assert.ErrorIsf(t, err, tc.err, "NewOrder should refuse %s before sending it", tc.name)
		})
	}

	ex := testExchangeFor(t, spotHandler(t, placement), liveUnavailable)
	result, err := ex.NewOrder(t.Context(), placementRequest())
	require.NoError(t, err, "NewOrder must not error")
	assert.Equal(t, documentedPlacement, result, "NewOrder should decode every field")
}

func TestSendSpotOrder(t *testing.T) {
	t.Parallel()
	t.Run("nil request is refused", func(t *testing.T) {
		t.Parallel()
		_, err := e.sendSpotOrder(t.Context(), nil, "order", newOrderEPL)
		assert.ErrorIs(t, err, common.ErrNilPointer, "sendSpotOrder should refuse a nil request")
	})
	for _, tc := range []struct {
		name, path, selfTradePreventionMode string
		want                                url.Values
	}{
		{
			name: "order",
			path: "order",
			want: url.Values{"symbol": {"BTCUSDT"}, "newClientOrderId": {"123123"}, "side": {"BUY"}, "type": {"LIMIT"}, "quantity": {"1"}, "price": {"25000"}},
		},
		{
			name:                    "order with a self-trade prevention mode",
			path:                    "order",
			selfTradePreventionMode: "CANCEL_BOTH",
			want:                    url.Values{"symbol": {"BTCUSDT"}, "newClientOrderId": {"123123"}, "side": {"BUY"}, "type": {"LIMIT"}, "quantity": {"1"}, "price": {"25000"}, "stpMode": {"CANCEL_BOTH"}},
		},
		{
			name: "order/test",
			path: "order/test",
			want: url.Values{"symbol": {"BTCUSDT"}, "newClientOrderId": {"123123"}, "side": {"BUY"}, "type": {"LIMIT"}, "quantity": {"1"}, "price": {"25000"}},
		},
		{
			name:                    "order/test with a self-trade prevention mode",
			path:                    "order/test",
			selfTradePreventionMode: "CANCEL_TAKER",
			want:                    url.Values{"symbol": {"BTCUSDT"}, "newClientOrderId": {"123123"}, "side": {"BUY"}, "type": {"LIMIT"}, "quantity": {"1"}, "price": {"25000"}, "stpMode": {"CANCEL_TAKER"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testSentRequest(t, `{"symbol":"BTCUSDT","orderId":"1"}`, func(ex *Exchange) error {
				req := &NewOrderRequest{Symbol: currency.NewBTCUSDT(), NewClientOrderID: "123123", Side: "BUY", OrderType: "limit", Quantity: 1, Price: 25000, SelfTradePreventionMode: tc.selfTradePreventionMode}
				result, err := ex.sendSpotOrder(t.Context(), req, tc.path, newOrderEPL)
				assert.Equal(t, &OrderDetail{Symbol: "BTCUSDT", OrderID: "1"}, result, "sendSpotOrder should decode the venue's reply")
				return err
			}, http.MethodPost, "/api/v3/"+tc.path, tc.want)
		})
	}

	for _, tc := range []struct {
		name         string
		limit, other request.EndpointLimit
	}{
		{name: "the order budget", limit: newOrderEPL, other: testNewOrderEPL},
		{name: "the IP limit", limit: testNewOrderEPL, other: newOrderEPL},
	} {
		t.Run("draws on "+tc.name+" when given it", func(t *testing.T) {
			t.Parallel()
			handler, requests := countRequests(spotHandler(t, spotRoute{
				method: http.MethodPost,
				path:   "order",
				params: url.Values{"symbol": {"BTCUSDT"}, "side": {"BUY"}, "type": {"LIMIT"}, "quantity": {"1"}, "price": {"25000"}},
				reply:  `{"symbol":"BTCUSDT","orderId":"1"}`,
			}))
			ex := testExchangeFor(t, handler, liveUnavailable)
			// With no other endpoint's limiter held, a request drawing on another limit fails before it is sent
			request.WithLimiter(request.RateLimitDefinitions{tc.limit: rateLimits[tc.limit]})(ex.Requester)
			req := &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: "BUY", OrderType: typeLimit, Quantity: 1, Price: 25000}
			result, err := ex.sendSpotOrder(t.Context(), req, "order", tc.limit)
			require.NoError(t, err, "sendSpotOrder must draw on the limit it is given")
			assert.Equal(t, &OrderDetail{Symbol: "BTCUSDT", OrderID: "1"}, result, "sendSpotOrder should decode the venue's reply")
			_, err = ex.sendSpotOrder(t.Context(), req, "order", tc.other)
			assert.ErrorIs(t, err, common.ErrNilPointer, "sendSpotOrder should draw on no limit but the one it is given")
			assert.EqualValues(t, 1, requests.Load(), "a request drawing on a limit the exchange does not hold should not be sent")
		})
	}
}

func TestOrderTypeStringFromOrderTypeAndTimeInForce(t *testing.T) {
	t.Parallel()
	// MEXC spot carries post-only and a limit order's IOC or FOK in the order type, so none may degrade to a plain LIMIT
	t.Run("post-only and time in force", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			typ  order.Type
			tif  order.TimeInForce
			want string
		}{
			{"limit post-only is LIMIT_MAKER", order.Limit, order.PostOnly, typeLimitMaker},
			{"limit IOC is preserved", order.Limit, order.ImmediateOrCancel, typeImmediateOrCancel},
			{"limit FOK is preserved", order.Limit, order.FillOrKill, typeFillOrKill},
			{"plain limit stays LIMIT", order.Limit, order.GoodTillCancel, typeLimit},
			{"market IOC is a plain MARKET", order.Market, order.ImmediateOrCancel, typeMarket},
			{"plain market stays MARKET", order.Market, order.UnknownTIF, typeMarket},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				got, err := e.OrderTypeStringFromOrderTypeAndTimeInForce(tc.typ, tc.tif)
				require.NoError(t, err, "OrderTypeStringFromOrderTypeAndTimeInForce must not error")
				assert.Equalf(t, tc.want, got, "%s with %s should map to %s", tc.typ, tc.tif, tc.want)
			})
		}
	})

	// A market order never rests, so IOC is a plain MARKET; MEXC has no all-or-nothing market order, so FOK is refused
	t.Run("market order time in force", func(t *testing.T) {
		t.Parallel()
		got, err := e.OrderTypeStringFromOrderTypeAndTimeInForce(order.Market, order.ImmediateOrCancel)
		require.NoError(t, err, "a market IOC order must map without error")
		assert.Equal(t, typeMarket, got, "a market IOC order should be sent as a plain MARKET")

		got, err = e.OrderTypeStringFromOrderTypeAndTimeInForce(order.Market, order.UnknownTIF)
		require.NoError(t, err, "a plain market order must map without error")
		assert.Equal(t, typeMarket, got, "a market order without a time-in-force should be a plain MARKET")

		got, err = e.OrderTypeStringFromOrderTypeAndTimeInForce(order.Market, order.FillOrKill)
		require.ErrorIs(t, err, order.ErrUnsupportedTimeInForce, "a market FOK order has no MEXC equivalent and must be rejected")
		assert.EqualError(t, err, order.ErrUnsupportedTimeInForce.Error()+` "FOK" for a market order`, "the refusal should name the time in force and the order type")
		assert.Empty(t, got, "a refused order should map to no order type")
	})

	// A post-only flag carried with GTC is kept, and a constraint MEXC cannot express is refused rather than dropped
	t.Run("combined time in force is honoured", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			typ     order.Type
			tif     order.TimeInForce
			want    string
			err     error
			message string
		}{
			{name: "GTC post-only limit", typ: order.Limit, tif: order.GoodTillCancel | order.PostOnly, want: typeLimitMaker},
			{name: "GTC IOC limit", typ: order.Limit, tif: order.GoodTillCancel | order.ImmediateOrCancel, want: typeImmediateOrCancel},
			{name: "GTD limit", typ: order.Limit, tif: order.GoodTillDay, err: order.ErrUnsupportedTimeInForce, message: ` "GTD" for a limit order`},
			{name: "GTX limit", typ: order.Limit, tif: order.GoodTillCrossing, err: order.ErrUnsupportedTimeInForce, message: ` "GTX" for a limit order`},
			{name: "GTD post-only limit", typ: order.Limit, tif: order.GoodTillDay | order.PostOnly, err: order.ErrUnsupportedTimeInForce, message: ` "GTD,POSTONLY" for a limit order`},
			{name: "FOK post-only limit", typ: order.Limit, tif: order.FillOrKill | order.PostOnly, err: order.ErrUnsupportedTimeInForce, message: ` "FOK,POSTONLY" for a limit order`},
			{name: "post-only market", typ: order.Market, tif: order.PostOnly, err: order.ErrUnsupportedTimeInForce, message: ` "POSTONLY" for a market order`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				got, err := e.OrderTypeStringFromOrderTypeAndTimeInForce(tc.typ, tc.tif)
				require.ErrorIsf(t, err, tc.err, "%s with %s must map as expected", tc.typ, tc.tif)
				if tc.err != nil {
					assert.EqualErrorf(t, err, tc.err.Error()+tc.message, "the refusal of %s with %s should name both", tc.typ, tc.tif)
				}
				assert.Equalf(t, tc.want, got, "%s with %s should map to %q", tc.typ, tc.tif, tc.want)
			})
		}
	})

	// The refusal leads with the order type, which has no MEXC mapping, rather than the usually empty time in force,
	// and wraps both sentinels
	t.Run("unsupported type message", func(t *testing.T) {
		t.Parallel()
		got, err := e.OrderTypeStringFromOrderTypeAndTimeInForce(order.StopMarket, order.UnknownTIF)
		require.ErrorIs(t, err, order.ErrUnsupportedOrderType, "the error must wrap the unsupported order type sentinel")
		require.ErrorIs(t, err, order.ErrUnsupportedTimeInForce, "the error must still wrap the time-in-force sentinel")
		assert.EqualError(t, err, order.ErrUnsupportedOrderType.Error()+` "STOP MARKET" with `+order.ErrUnsupportedTimeInForce.Error(),
			"the message should lead with the unsupported order type, not the time-in-force")
		assert.Empty(t, got, "a refused order should map to no order type")
	})

	for _, tc := range []struct {
		name    string
		typ     order.Type
		tif     order.TimeInForce
		want    string
		err     error
		message string
	}{
		{name: "limit", typ: order.Limit, want: typeLimit},
		{name: "post-only", tif: order.PostOnly, want: typeLimitMaker},
		{name: "market", typ: order.Market, want: typeMarket},
		{name: "immediate or cancel", tif: order.ImmediateOrCancel, want: typeImmediateOrCancel},
		{name: "fill or kill", tif: order.FillOrKill, want: typeFillOrKill},
		{name: "stop limit", typ: order.StopLimit, want: typeStopLimit},
		{
			name:    "market maker protection is unsupported",
			typ:     order.MarketMakerProtection,
			err:     order.ErrUnsupportedOrderType,
			message: order.ErrUnsupportedOrderType.Error() + ` "MMP" with ` + order.ErrUnsupportedTimeInForce.Error(),
		},
		{
			name:    "no order type or time in force is unsupported",
			err:     order.ErrUnsupportedOrderType,
			message: order.ErrUnsupportedOrderType.Error() + ` "UNKNOWN" with ` + order.ErrUnsupportedTimeInForce.Error(),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := e.OrderTypeStringFromOrderTypeAndTimeInForce(tc.typ, tc.tif)
			assert.Equal(t, tc.want, got, "OrderTypeStringFromOrderTypeAndTimeInForce should return the expected order type")
			assert.ErrorIs(t, err, tc.err, "OrderTypeStringFromOrderTypeAndTimeInForce should return the expected error")
			if tc.err != nil {
				assert.EqualError(t, err, tc.message, "OrderTypeStringFromOrderTypeAndTimeInForce should name the unsupported order type")
			}
		})
	}
}

func TestStringToOrderTypeAndTimeInForce(t *testing.T) {
	t.Parallel()
	type mapping struct {
		Type        order.Type
		TimeInForce order.TimeInForce
	}
	// The reverse mapping recognises MEXC's own order types, which the generic parser rejects
	t.Run("IOC", func(t *testing.T) {
		t.Parallel()
		oType, tif, err := e.StringToOrderTypeAndTimeInForce(typeImmediateOrCancel)
		require.NoError(t, err, "IMMEDIATE_OR_CANCEL must be recognised")
		assert.Equal(t, mapping{order.Limit, order.ImmediateOrCancel}, mapping{oType, tif}, "IMMEDIATE_OR_CANCEL should be an IOC limit order on MEXC")
	})

	for _, tc := range []struct {
		name, input string
		exp         mapping
		err         error
	}{
		{name: typeLimit, input: typeLimit, exp: mapping{order.Limit, order.GoodTillCancel}},
		{name: typeLimitMaker, input: typeLimitMaker, exp: mapping{order.Limit, order.PostOnly}},
		{name: typePostOnly, input: typePostOnly, exp: mapping{order.Limit, order.PostOnly}},
		{name: typeMarket, input: typeMarket, exp: mapping{order.Market, order.UnknownTIF}},
		{name: typeImmediateOrCancel, input: typeImmediateOrCancel, exp: mapping{order.Limit, order.ImmediateOrCancel}},
		{name: typeFillOrKill, input: typeFillOrKill, exp: mapping{order.Limit, order.FillOrKill}},
		{name: typeStopLimit, input: typeStopLimit, exp: mapping{order.StopLimit, order.UnknownTIF}},
		{name: typeStopMarketOrder, input: typeStopMarketOrder, exp: mapping{order.StopMarket, order.UnknownTIF}},
		{name: "no order type", exp: mapping{order.UnknownType, order.UnknownTIF}, err: order.ErrUnsupportedOrderType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			oType, tif, err := e.StringToOrderTypeAndTimeInForce(tc.input)
			require.ErrorIsf(t, err, tc.err, "StringToOrderTypeAndTimeInForce must map %q as expected", tc.input)
			assert.Equalf(t, tc.exp, mapping{oType, tif}, "%q should map to its order type and time in force", tc.input)
		})
	}
}

func TestCreateBatchOrder(t *testing.T) {
	t.Parallel()
	// MEXC expects the numeric fields as quoted decimal strings, which types.Number never writes in exponent notation
	t.Run("parameters marshal numbers as strings", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name     string
			param    BatchOrderCreationRequest
			expected string
		}{
			{
				name:     "populated",
				param:    BatchOrderCreationRequest{OrderType: "LIMIT", Price: 1.23, Quantity: 0.5, Symbol: currency.NewBTCUSDT(), Side: "BUY"},
				expected: `{"type":"LIMIT","price":"1.23","quantity":"0.5","symbol":"BTCUSDT","side":"BUY"}`,
			},
			{
				name:     "zero numbers omitted",
				param:    BatchOrderCreationRequest{OrderType: "LIMIT", QuoteOrderQuantity: 10, Symbol: currency.NewBTCUSDT(), Side: "BUY", NewClientOrderID: "7"},
				expected: `{"type":"LIMIT","quoteOrderQty":"10","symbol":"BTCUSDT","side":"BUY","newClientOrderId":"7"}`,
			},
			{
				name:     "large value stays decimal",
				param:    BatchOrderCreationRequest{OrderType: "LIMIT", Price: 1e21, Quantity: 0.000001, Symbol: currency.NewBTCUSDT()},
				expected: `{"type":"LIMIT","price":"1000000000000000000000","quantity":"0.000001","symbol":"BTCUSDT"}`,
			},
			{
				name:     "self-trade prevention mode",
				param:    BatchOrderCreationRequest{OrderType: "LIMIT", Price: 1, Quantity: 2, Symbol: currency.NewBTCUSDT(), Side: "SELL", SelfTradePreventionMode: "cancel_maker"},
				expected: `{"type":"LIMIT","price":"1","quantity":"2","symbol":"BTCUSDT","side":"SELL","stpMode":"cancel_maker"}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				got, err := json.Marshal(tc.param)
				require.NoError(t, err, "Marshal must not error")
				assert.JSONEq(t, tc.expected, string(got), "batch order parameters should marshal numeric fields as quoted decimal strings")
			})
		}
	})

	// A rejected entry carries code and msg in place of the order fields and must not pass for a placed order, while a
	// placed entry echoes the caller's ID as newClientOrderId
	t.Run("partial rejection", func(t *testing.T) {
		t.Parallel()
		e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`[{"symbol":"BTCUSDT","orderId":"ok1","newClientOrderId":"101","price":"20000","origQty":"1","type":"LIMIT","side":"BUY","status":"NEW"},{"newClientOrderId":"rej1","code":30002,"msg":"oversold"}]`))
		}))
		args := []BatchOrderCreationRequest{
			{Symbol: currency.NewBTCUSDT(), Side: order.Buy.String(), OrderType: "LIMIT", Quantity: 1, Price: 20000, NewClientOrderID: "101"},
			{Symbol: currency.NewBTCUSDT(), Side: order.Sell.String(), OrderType: "LIMIT", Quantity: 1, Price: 21000},
		}
		orders, err := e.CreateBatchOrder(t.Context(), args)
		require.ErrorIs(t, err, errBatchOrderRejected, "a rejected batch entry must surface as an error")
		assert.EqualError(t, err, errBatchOrderRejected.Error()+`: order "rej1" (code 30002): oversold`, "the rejection should carry its order, code and message")
		exp := []*OrderDetail{{Symbol: "BTCUSDT", OrderID: "ok1", ClientOrderID: "101", Price: 20000, OriginalQuantity: 1, Type: "LIMIT", Side: "BUY", Status: "NEW"}}
		assert.Equal(t, exp, orders, "only the accepted order should be returned, carrying the echoed client order ID")
	})

	// The limit-family types the venue lists as order types are sent through the batch endpoint under the same quantity
	// and price checks a single order gets
	t.Run("limit order types are accepted", func(t *testing.T) {
		t.Parallel()
		for _, orderType := range []string{"LIMIT_MAKER", "IMMEDIATE_OR_CANCEL", "FILL_OR_KILL"} {
			t.Run(orderType, func(t *testing.T) {
				t.Parallel()
				var batch string
				e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					batch = r.URL.Query().Get("batchOrders")
					_, _ = w.Write([]byte(`[{"symbol":"BTCUSDT","orderId":"1","orderListId":-1}]`))
				}))
				result, err := e.CreateBatchOrder(t.Context(), []BatchOrderCreationRequest{{OrderType: orderType, Symbol: currency.NewBTCUSDT(), Side: "BUY", Quantity: 1, Price: 2}})
				require.NoError(t, err, "CreateBatchOrder must not error")
				assert.Equal(t, []*OrderDetail{{Symbol: "BTCUSDT", OrderID: "1", OrderListID: -1}}, result, "CreateBatchOrder should decode the placed order")
				assert.Contains(t, batch, `"type":"`+orderType+`"`, "the batch should carry the order type on the wire")

				_, err = e.CreateBatchOrder(t.Context(), []BatchOrderCreationRequest{{OrderType: orderType, Symbol: currency.NewBTCUSDT(), Side: "BUY", Quantity: 1}})
				assert.ErrorIs(t, err, limits.ErrPriceBelowMin, "a priceless limit-family order should be rejected before it is sent")
			})
		}
	})

	// Each batch entry takes the single-order market rules: no price, and a quote amount sent alone when one is given
	t.Run("market order parameters", func(t *testing.T) {
		t.Parallel()
		var batch string
		e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			batch = r.URL.Query().Get("batchOrders")
			_, _ = w.Write([]byte(`[{"symbol":"BTCUSDT","orderId":"1","orderListId":-1},{"symbol":"BTCUSDT","orderId":"2","orderListId":-1},{"symbol":"BTCUSDT","orderId":"3","orderListId":-1}]`))
		}))
		result, err := e.CreateBatchOrder(t.Context(), []BatchOrderCreationRequest{
			{OrderType: "MARKET", Symbol: currency.NewBTCUSDT(), Side: "BUY", Quantity: 1, QuoteOrderQuantity: 50, Price: 25000},
			{OrderType: "MARKET", Symbol: currency.NewBTCUSDT(), Side: "SELL", Quantity: 1, Price: 25000},
			{OrderType: "LIMIT", Symbol: currency.NewBTCUSDT(), Side: "BUY", Quantity: 1, Price: 25000},
		})
		require.NoError(t, err, "CreateBatchOrder must not error")
		exp := []*OrderDetail{
			{Symbol: "BTCUSDT", OrderID: "1", OrderListID: -1},
			{Symbol: "BTCUSDT", OrderID: "2", OrderListID: -1},
			{Symbol: "BTCUSDT", OrderID: "3", OrderListID: -1},
		}
		assert.Equal(t, exp, result, "CreateBatchOrder should decode every placed order")
		assert.JSONEq(t, `[`+
			`{"type":"MARKET","quoteOrderQty":"50","symbol":"BTCUSDT","side":"BUY"},`+
			`{"type":"MARKET","quantity":"1","symbol":"BTCUSDT","side":"SELL"},`+
			`{"type":"LIMIT","price":"25000","quantity":"1","symbol":"BTCUSDT","side":"BUY"}]`,
			batch, "market entries should carry no price and a quote amount alone")
	})

	t.Run("negative error code decodes", func(t *testing.T) {
		t.Parallel()
		var r BatchOrderResult
		require.NoError(t, json.Unmarshal([]byte(`{"code":-1121,"msg":"Invalid symbol."}`), &r), "Unmarshal must not error")
		assert.Equal(t, BatchOrderResult{Code: -1121, Message: "Invalid symbol."}, r, "a negative error code should decode")
	})

	// The page wraps its two example replies in one malformed object, so each is served on its own
	t.Run("the documented placement", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, spotHandler(t, spotRoute{
			method: http.MethodPost,
			path:   "batchOrders",
			params: url.Values{"batchOrders": {`[{"type":"LIMIT","price":"20000","quantity":"0.0003","symbol":"BTCUSDT","side":"BUY"},` +
				`{"type":"LIMIT","price":"21000","quantity":"0.0003","symbol":"BTCUSDT","side":"BUY"}]`}},
			reply: `[{"symbol":"BTCUSDT","orderId":"1196315350023612316","orderListId":-1},{"symbol":"BTCUSDT","orderId":"1196315350023612318","orderListId":-1}]`,
		}), liveUnavailable)
		result, err := ex.CreateBatchOrder(t.Context(), []BatchOrderCreationRequest{
			{OrderType: "limit", Price: 20000, Quantity: 0.0003, Symbol: currency.NewBTCUSDT(), Side: "BUY"},
			{OrderType: "limit", Price: 21000, Quantity: 0.0003, Symbol: currency.NewBTCUSDT(), Side: "BUY"},
		})
		require.NoError(t, err, "CreateBatchOrder must not error")
		exp := []*OrderDetail{
			{Symbol: "BTCUSDT", OrderID: "1196315350023612316", OrderListID: -1},
			{Symbol: "BTCUSDT", OrderID: "1196315350023612318", OrderListID: -1},
		}
		assert.Equal(t, exp, result, "CreateBatchOrder should decode every placed order")
	})

	t.Run("the documented partial rejection", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, spotHandler(t, spotRoute{
			method: http.MethodPost,
			path:   "batchOrders",
			params: url.Values{"batchOrders": {`[{"type":"LIMIT","price":"20000","quantity":"0.0003","symbol":"BTCUSDT","side":"BUY","newClientOrderId":"hio8279hbdsds"},` +
				`{"type":"LIMIT","price":"20000","quantity":"0.000001","symbol":"BTCUSDT","side":"BUY","newClientOrderId":"123456"},` +
				`{"type":"LIMIT","price":"21000","quantity":"0.0003","symbol":"BTCUSDT","side":"BUY"}]`}},
			reply: `[{"symbol":"BTCUSDT","orderId":"1196315350023612316","newClientOrderId":"hio8279hbdsds","orderListId":-1},` +
				`{"newClientOrderId":"123456","msg":"The minimum transaction volume cannot be less than:0.5USDT","code":30002},` +
				`{"symbol":"BTCUSDT","orderId":"1196315350023612318","orderListId":-1}]`,
		}), liveUnavailable)
		result, err := ex.CreateBatchOrder(t.Context(), []BatchOrderCreationRequest{
			{OrderType: "LIMIT", Price: 20000, Quantity: 0.0003, Symbol: currency.NewBTCUSDT(), Side: "BUY", NewClientOrderID: "hio8279hbdsds"},
			{OrderType: "LIMIT", Price: 20000, Quantity: 0.000001, Symbol: currency.NewBTCUSDT(), Side: "BUY", NewClientOrderID: "123456"},
			{OrderType: "LIMIT", Price: 21000, Quantity: 0.0003, Symbol: currency.NewBTCUSDT(), Side: "BUY"},
		})
		require.ErrorIs(t, err, errBatchOrderRejected, "CreateBatchOrder must report the rejected order")
		assert.EqualError(t, err, errBatchOrderRejected.Error()+`: order "123456" (code 30002): The minimum transaction volume cannot be less than:0.5USDT`,
			"the rejection should carry the order's ID, the venue's code and its message")
		exp := []*OrderDetail{
			{Symbol: "BTCUSDT", OrderID: "1196315350023612316", OrderListID: -1, ClientOrderID: "hio8279hbdsds"},
			{Symbol: "BTCUSDT", OrderID: "1196315350023612318", OrderListID: -1},
		}
		assert.Equal(t, exp, result, "CreateBatchOrder should return the placed orders only")
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		tradeLockLiveOrders(t)
		resting := tradeLiveRestingOrder(t, ex)
		requests := []*NewOrderRequest{resting, {Symbol: resting.Symbol, Side: resting.Side, OrderType: resting.OrderType, Quantity: resting.Quantity, Price: resting.Price - 1}}
		args := make([]BatchOrderCreationRequest, len(requests))
		for i, r := range requests {
			args[i] = BatchOrderCreationRequest{OrderType: r.OrderType, Price: types.Number(r.Price), Quantity: types.Number(r.Quantity), Symbol: r.Symbol, Side: r.Side}
		}
		result, err := ex.CreateBatchOrder(t.Context(), args)
		for _, o := range result {
			if o != nil && o.OrderID != "" {
				tradeCancelLiveOrderOnCleanup(t, ex, o.OrderID)
			}
		}
		require.NoError(t, err, "CreateBatchOrder must place every order")
		require.Len(t, result, len(requests), "CreateBatchOrder must return every placed order")
		for i, o := range result {
			require.NotNilf(t, o, "order %d must not be null", i)
			assert.Equalf(t, spotTradablePair.String(), o.Symbol, "order %d should be for the pair asked for", i)
			tradeAssertLiveOrder(t, ex, o.OrderID, requests[i], "NEW")
		}
	})

	// MEXC places up to 20 orders, all for one symbol, in a batch
	batch := make([]BatchOrderCreationRequest, 21)
	for i := range batch {
		batch[i] = BatchOrderCreationRequest{Symbol: currency.NewBTCUSDT(), Side: order.Buy.String(), OrderType: typeLimit, Quantity: 1, Price: 20000 + types.Number(i)}
	}
	symbolAt := func(i int, symbol currency.Pair) []BatchOrderCreationRequest {
		orders := slices.Clone(batch[:20])
		orders[i].Symbol = symbol
		return orders
	}
	for _, tc := range []struct {
		name   string
		orders []BatchOrderCreationRequest
		symbol string
	}{
		{"the most orders a batch takes", slices.Clone(batch[:20]), "BTCUSDT"},
		{"one symbol written from pairs split differently", []BatchOrderCreationRequest{
			{Symbol: currency.NewPair(currency.MX, currency.USDT), Side: order.Buy.String(), OrderType: typeLimit, Quantity: 1, Price: 2},
			{Symbol: currency.NewPair(currency.NewCode("MXU"), currency.NewCode("SDT")), Side: order.Buy.String(), OrderType: typeLimit, Quantity: 1, Price: 3},
		}, "MXUSDT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wantSent := make([]map[string]string, len(tc.orders))
			wantPlaced := make([]*OrderDetail, len(tc.orders))
			placed := make([]string, len(tc.orders))
			for i := range tc.orders {
				price := strconv.FormatFloat(tc.orders[i].Price.Float64(), 'f', -1, 64)
				wantSent[i] = map[string]string{"type": "LIMIT", "price": price, "quantity": "1", "symbol": tc.symbol, "side": "BUY"}
				wantPlaced[i] = &OrderDetail{Symbol: tc.symbol, OrderID: "o" + price, OrderListID: -1}
				placed[i] = `{"symbol":"` + tc.symbol + `","orderId":"o` + price + `","orderListId":-1}`
			}
			var mu sync.Mutex
			var batches []string
			ex := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				batches = append(batches, r.URL.Query().Get("batchOrders"))
				mu.Unlock()
				_, _ = w.Write([]byte("[" + strings.Join(placed, ",") + "]"))
			}))
			result, err := ex.CreateBatchOrder(t.Context(), tc.orders)
			require.NoError(t, err, "CreateBatchOrder must not error")
			assert.Equal(t, wantPlaced, result, "every placed order should be returned, in order")
			mu.Lock()
			defer mu.Unlock()
			require.Len(t, batches, 1, "the batch must be sent in one request")
			var sent []map[string]string
			require.NoError(t, json.Unmarshal([]byte(batches[0]), &sent), "the batch must be a JSON array of orders")
			assert.Equal(t, wantSent, sent, "every order should be sent, in order, for the one symbol")
		})
	}

	for _, tc := range []struct {
		name   string
		orders []BatchOrderCreationRequest
		err    error
	}{
		{"21 orders", slices.Clone(batch), errTooManyOrders},
		{"a second order for another symbol", symbolAt(1, currency.NewPair(currency.ETH, currency.USDT)), errMixedBatchSymbols},
		{"a 20th order for another symbol", symbolAt(19, currency.NewPair(currency.ETH, currency.USDT)), errMixedBatchSymbols},
		{"a second order for another quote currency", symbolAt(1, currency.NewPair(currency.BTC, currency.USDC)), errMixedBatchSymbols},
		{"a second order for the pair written with a delimiter", symbolAt(1, currency.NewPairWithDelimiter("BTC", "USDT", "-")), errMixedBatchSymbols},
		{"no orders", nil, common.ErrEmptyParams},
		{"an empty list", make([]BatchOrderCreationRequest, 0, 1), common.ErrEmptyParams},
		{"an empty order", []BatchOrderCreationRequest{{}}, common.ErrEmptyParams},
		{"no symbol", []BatchOrderCreationRequest{{NewClientOrderID: "1234"}}, currency.ErrSymbolStringEmpty},
		{"no side", []BatchOrderCreationRequest{{NewClientOrderID: "1234", Symbol: spotTradablePair}}, order.ErrSideIsInvalid},
		{"no order type", []BatchOrderCreationRequest{{NewClientOrderID: "1234", Symbol: spotTradablePair, Side: order.Sell.String()}}, order.ErrUnsupportedOrderType},
		{"a limit order without a quantity", []BatchOrderCreationRequest{{NewClientOrderID: "1234", Symbol: spotTradablePair, Side: order.Sell.String(), OrderType: typeLimit}}, limits.ErrAmountBelowMin},
		{"a limit order without a price", []BatchOrderCreationRequest{{NewClientOrderID: "1234", Symbol: spotTradablePair, Side: order.Sell.String(), OrderType: typeLimit, Quantity: 123478.5}}, limits.ErrPriceBelowMin},
		{"a market order without an amount", []BatchOrderCreationRequest{{NewClientOrderID: "1234", Symbol: spotTradablePair, Side: order.Sell.String(), OrderType: typeMarket}}, limits.ErrAmountBelowMin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := newUnsentTestExchange(t).CreateBatchOrder(t.Context(), tc.orders)
			assert.ErrorIsf(t, err, tc.err, "CreateBatchOrder should refuse %s before sending it", tc.name)
		})
	}
}

func TestCancelTradeOrder(t *testing.T) {
	t.Parallel()
	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name                                   string
			orderID, clientOrderID, newClientOrder string
			want                                   url.Values
		}{
			{name: "by order ID", orderID: "4", want: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"4"}}},
			{name: "by client order ID", clientOrderID: "myOrder1", want: url.Values{"symbol": {"BTCUSDT"}, "origClientOrderId": {"myOrder1"}}},
			{
				name:    "every field",
				orderID: "4", clientOrderID: "myOrder1", newClientOrder: "cancelMyOrder1",
				want: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"4"}, "origClientOrderId": {"myOrder1"}, "newClientOrderId": {"cancelMyOrder1"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `{"symbol":"BTCUSDT","orderId":"4"}`, func(ex *Exchange) error {
					result, err := ex.CancelTradeOrder(t.Context(), currency.NewBTCUSDT(), tc.orderID, tc.clientOrderID, tc.newClientOrder)
					assert.Equal(t, &OrderDetail{Symbol: "BTCUSDT", OrderID: "4"}, result, "CancelTradeOrder should decode the venue's reply")
					return err
				}, http.MethodDelete, "/api/v3/order", tc.want)
			})
		}
	})

	// Order 1 is assumed unused. MEXC documents -2011 for an order it does not hold; its refusal of a cancel is not
	// verified live
	t.Run("an order MEXC does not hold", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, spotHandler(t, spotRoute{
			method: http.MethodDelete,
			path:   "order",
			params: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"1"}},
			status: http.StatusBadRequest,
			reply:  `{"code":-2011,"msg":"Unknown order sent"}`,
		}), liveManipulatesOrders)
		_, err := ex.CancelTradeOrder(t.Context(), spotTradablePair, "1", "", "")
		tradeAssertRefusal(t, err, tradeUnknownOrderRefusal)
	})

	_, err := e.CancelTradeOrder(t.Context(), currency.EMPTYPAIR, "", "", "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "CancelTradeOrder must refuse a cancel naming no symbol")
	_, err = e.CancelTradeOrder(t.Context(), spotTradablePair, "", "", "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CancelTradeOrder must refuse a cancel naming no order")

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodDelete,
		path:   "order",
		params: url.Values{"symbol": {"LTCBTC"}, "origClientOrderId": {"myOrder1"}, "newClientOrderId": {"cancelMyOrder1"}},
		reply: `{"symbol":"LTCBTC","origClientOrderId":"myOrder1","orderId":"4","clientOrderId":"cancelMyOrder1","price":"2.00000000",` +
			`"origQty":"1.00000000","executedQty":"0.50000000","cummulativeQuoteQty":"1.00000000","status":"CANCELED","type":"LIMIT","side":"BUY"}`,
	}), liveUnavailable)
	result, err := ex.CancelTradeOrder(t.Context(), currency.NewPair(currency.LTC, currency.BTC), "", "myOrder1", "cancelMyOrder1")
	require.NoError(t, err, "CancelTradeOrder must not error")
	exp := &OrderDetail{
		Symbol:                  "LTCBTC",
		OrderID:                 "4",
		Price:                   2,
		OriginalQuantity:        1,
		Type:                    "LIMIT",
		Side:                    "BUY",
		ClientOrderID:           "cancelMyOrder1",
		ExecutedQuantity:        0.5,
		CumulativeQuoteQuantity: 1,
		Status:                  "CANCELED",
		OriginalClientOrderID:   "myOrder1",
	}
	assert.Equal(t, exp, result, "CancelTradeOrder should decode every field")
}

func TestCancelAllOpenOrdersBySymbol(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		tradeLockLiveOrders(t)
		result, err := ex.CancelAllOpenOrdersBySymbol(t.Context(), spotTradablePair)
		// MEXC documents no reply for a symbol with nothing open, so its refusal of an unknown order answers the
		// cancel too; neither is verified live
		if err != nil {
			tradeAssertRefusal(t, err, tradeUnknownOrderRefusal)
			return
		}
		for _, o := range result {
			require.NotNil(t, o, "a cancelled order must not be null")
			assert.NotEmpty(t, o.OrderID, "a cancelled order should carry its ID")
			assert.Equalf(t, spotTradablePair.String(), o.Symbol, "order %s should be for the pair asked for", o.OrderID)
			assert.Containsf(t, []string{"CANCELED", "PARTIALLY_CANCELED"}, o.Status, "order %s should be cancelled", o.OrderID)
		}
	})

	_, err := e.CancelAllOpenOrdersBySymbol(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "CancelAllOpenOrdersBySymbol must refuse an empty symbol")

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodDelete,
		path:   "openOrders",
		params: url.Values{"symbol": {"BTCUSDT"}},
		reply: `[{"symbol":"BTCUSDT","origClientOrderId":"E6APeyTJvkMvLMYMqu1KQ4","orderId":"11","orderListId":-1,"clientOrderId":"pXLV6Hz6mprAcVYpVMTGgx",` +
			`"price":"0.089853","origQty":"0.178622","executedQty":"0.000000","cummulativeQuoteQty":"0.000000","status":"CANCELED","type":"LIMIT","side":"BUY"},` +
			`{"symbol":"BTCUSDT","origClientOrderId":"A3EF2HCwxgZPFMrfwbgrhv","orderId":"13","orderListId":-1,"clientOrderId":"pXLV6Hz6mprAcVYpVMTGgx",` +
			`"price":"0.090430","origQty":"0.178622","executedQty":"0.000000","cummulativeQuoteQty":"0.000000","status":"CANCELED","type":"LIMIT","side":"BUY"}]`,
	}), liveUnavailable)
	result, err := ex.CancelAllOpenOrdersBySymbol(t.Context(), currency.NewBTCUSDT())
	require.NoError(t, err, "CancelAllOpenOrdersBySymbol must not error")
	exp := []*OrderDetail{
		{
			Symbol:                "BTCUSDT",
			OrderID:               "11",
			OrderListID:           -1,
			Price:                 0.089853,
			OriginalQuantity:      0.178622,
			Type:                  "LIMIT",
			Side:                  "BUY",
			ClientOrderID:         "pXLV6Hz6mprAcVYpVMTGgx",
			Status:                "CANCELED",
			OriginalClientOrderID: "E6APeyTJvkMvLMYMqu1KQ4",
		},
		{
			Symbol:                "BTCUSDT",
			OrderID:               "13",
			OrderListID:           -1,
			Price:                 0.09043,
			OriginalQuantity:      0.178622,
			Type:                  "LIMIT",
			Side:                  "BUY",
			ClientOrderID:         "pXLV6Hz6mprAcVYpVMTGgx",
			Status:                "CANCELED",
			OriginalClientOrderID: "A3EF2HCwxgZPFMrfwbgrhv",
		},
	}
	assert.Equal(t, exp, result, "CancelAllOpenOrdersBySymbol should decode every cancelled order")
}

func TestCancelAllOpenOrders(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		tradeLockLiveOrders(t)
		// MEXC documents no reply for an account with nothing open, so its refusal of an unknown order answers the
		// cancel too; neither is verified live
		if err := ex.CancelAllOpenOrders(t.Context()); err != nil {
			tradeAssertRefusal(t, err, tradeUnknownOrderRefusal)
		}
	})

	// The venue confirms the cancel with code 200 and names no orders, so any other reply must fail it
	for _, tc := range []struct {
		name    string
		reply   string
		err     error
		message string
	}{
		{name: "the documented confirmation", reply: `{"code":200,"msg":"success","timestamp":1778744778528}`},
		{
			name:    "an unconfirmed cancel",
			reply:   `{"code":30000,"msg":"suspended","timestamp":1778744778528}`,
			err:     errCancelAllOrdersFailed,
			message: errCancelAllOrdersFailed.Error() + ": code 30000: suspended",
		},
		{name: "no reply", reply: `null`, err: common.ErrNoResponse, message: common.ErrNoResponse.Error()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			handler, requests := countRequests(spotHandler(t, spotRoute{method: http.MethodDelete, path: "order/all", reply: tc.reply}))
			ex := testExchangeFor(t, handler, liveUnavailable)
			err := ex.CancelAllOpenOrders(t.Context())
			require.ErrorIs(t, err, tc.err, "CancelAllOpenOrders must succeed on a confirmed cancel only")
			assert.EqualValues(t, 1, requests.Load(), "CancelAllOpenOrders should send one request")
			if tc.err != nil {
				assert.EqualError(t, err, tc.message, "the failure should carry the venue's code and message")
			}
		})
	}
}

func TestGetOrderByID(t *testing.T) {
	t.Parallel()
	// stpMode is the mode the order was placed with and cancelReason is stp_cancel when the venue cancelled the order
	// under that rule
	t.Run("self-trade prevention fields decode", func(t *testing.T) {
		t.Parallel()
		var o OrderDetail
		require.NoError(t, json.Unmarshal([]byte(`{"symbol":"BTCUSDT","orderId":"1","status":"CANCELED","type":"LIMIT","side":"BUY","stpMode":"cancel_taker","cancelReason":"stp_cancel"}`), &o), "Unmarshal must not error")
		exp := OrderDetail{Symbol: "BTCUSDT", OrderID: "1", Status: "CANCELED", Type: "LIMIT", Side: "BUY", SelfTradePreventionMode: "cancel_taker", CancelReason: "stp_cancel"}
		assert.Equal(t, exp, o, "OrderDetail should carry the stpMode and cancelReason fields")
	})

	// An order outside an order list carries an orderListId of -1
	t.Run("order list ID of -1 decodes", func(t *testing.T) {
		t.Parallel()
		var o OrderDetail
		require.NoError(t, json.Unmarshal([]byte(`{"orderId":"1","orderListId":-1}`), &o), "Unmarshal must not error")
		assert.Equal(t, OrderDetail{OrderID: "1", OrderListID: -1}, o, "OrderDetail.OrderListID should decode -1")
	})

	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, clientOrderID, orderID string
			want                         url.Values
		}{
			{name: "by order ID", orderID: "1", want: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"1"}}},
			{name: "by client order ID", clientOrderID: "myOrder1", want: url.Values{"symbol": {"BTCUSDT"}, "origClientOrderId": {"myOrder1"}}},
			{name: "both IDs", clientOrderID: "myOrder1", orderID: "1", want: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"1"}, "origClientOrderId": {"myOrder1"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `{"symbol":"BTCUSDT","orderId":"1"}`, func(ex *Exchange) error {
					result, err := ex.GetOrderByID(t.Context(), currency.NewBTCUSDT(), tc.clientOrderID, tc.orderID)
					assert.Equal(t, &OrderDetail{Symbol: "BTCUSDT", OrderID: "1"}, result, "GetOrderByID should decode the venue's reply")
					return err
				}, http.MethodGet, "/api/v3/order", tc.want)
			})
		}
	})

	t.Run("an order of the account's", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		// liveTestOrderID is the order ID of a BTCUSDT LIMIT order the account placed in the last 7 days; please supply
		// your own for live testing
		liveTestOrderID := ""
		if liveTestOrderID == "" {
			t.Skip("liveTestOrderID names no order of the account's to look up")
		}
		result, err := ex.GetOrderByID(t.Context(), spotTradablePair, "", liveTestOrderID)
		require.NoError(t, err, "GetOrderByID must read the order back")
		tradeAssertLiveOrderValues(t, result, spotTradablePair, tradeOrderStatuses)
		assert.Equal(t, liveTestOrderID, result.OrderID, "GetOrderByID should return the order asked for")
		assert.Equal(t, typeLimit, result.Type, "GetOrderByID should return a LIMIT order")
		assert.Positive(t, result.Price.Float64(), "a LIMIT order should carry its price")
		assert.Positive(t, result.OriginalQuantity.Float64(), "a LIMIT order should carry its quantity")
		assert.False(t, result.Time.Time().IsZero(), "the order should carry its creation time")
	})

	// Order 1234 is assumed unused. MEXC documents -2011 for an order it does not hold; its refusal of a lookup is not
	// verified live
	t.Run("an order MEXC does not hold", func(t *testing.T) {
		t.Parallel()
		ex := testExchangeFor(t, spotHandler(t, spotRoute{
			method: http.MethodGet,
			path:   "order",
			params: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"1234"}},
			status: http.StatusBadRequest,
			reply:  `{"code":-2011,"msg":"Unknown order sent"}`,
		}), liveReadOnly)
		_, err := ex.GetOrderByID(t.Context(), spotTradablePair, "", "1234")
		tradeAssertRefusal(t, err, tradeUnknownOrderRefusal)
	})

	_, err := e.GetOrderByID(t.Context(), currency.EMPTYPAIR, "123455", "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "GetOrderByID must refuse an empty symbol")
	_, err = e.GetOrderByID(t.Context(), spotTradablePair, "", "")
	require.ErrorIs(t, err, order.ErrClientOrderIDMustBeSet, "GetOrderByID must refuse a query naming no order")

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "order",
		params: url.Values{"symbol": {"LTCBTC"}, "orderId": {"1"}},
		reply: `{"symbol":"LTCBTC","orderId":"1","orderListId":-1,"clientOrderId":"myOrder1","price":"0.1","origQty":"1.0","executedQty":"0.0",` +
			`"cummulativeQuoteQty":"0.0","status":"NEW","timeInForce":"GTC","type":"LIMIT","side":"BUY","stopPrice":"0.0","time":1499827319559,` +
			`"updateTime":1499827319559,"stpMode":"cancel_maker","cancelReason":"stp_cancel","isWorking":true,"origQuoteOrderQty":"0.100000"}`,
	}), liveUnavailable)
	result, err := ex.GetOrderByID(t.Context(), currency.NewPair(currency.LTC, currency.BTC), "", "1")
	require.NoError(t, err, "GetOrderByID must not error")
	exp := &OrderDetail{
		Symbol:                     "LTCBTC",
		OrderID:                    "1",
		OrderListID:                -1,
		Price:                      0.1,
		OriginalQuantity:           1,
		Type:                       "LIMIT",
		Side:                       "BUY",
		ClientOrderID:              "myOrder1",
		TimeInForce:                "GTC",
		Status:                     "NEW",
		Time:                       types.Time(time.UnixMilli(1499827319559)),
		UpdateTime:                 types.Time(time.UnixMilli(1499827319559)),
		IsWorking:                  true,
		OriginalQuoteOrderQuantity: 0.1,
		SelfTradePreventionMode:    "cancel_maker",
		CancelReason:               "stp_cancel",
	}
	assert.Equal(t, exp, result, "GetOrderByID should decode every field")
}

func TestGetOpenOrders(t *testing.T) {
	t.Parallel()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		result, err := ex.GetOpenOrders(t.Context(), spotTradablePair)
		require.NoError(t, err, "GetOpenOrders must not error")
		for _, o := range result {
			tradeAssertLiveOrderValues(t, o, spotTradablePair, []string{"NEW", "PARTIALLY_FILLED"})
		}
	})

	t.Run("live with a resting order", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		tradeLockLiveOrders(t)
		req, placed := tradePlaceLiveOrder(t, ex)
		result, err := ex.GetOpenOrders(t.Context(), spotTradablePair)
		require.NoError(t, err, "GetOpenOrders must not error")
		i := slices.IndexFunc(result, func(o *OrderDetail) bool { return o != nil && o.OrderID == placed.OrderID })
		require.NotEqual(t, -1, i, "GetOpenOrders must list the resting order")
		o := result[i]
		assert.Equal(t, []any{req.Symbol.String(), req.Side, req.OrderType, req.Price, req.Quantity, "NEW"},
			[]any{o.Symbol, o.Side, o.Type, o.Price.Float64(), o.OriginalQuantity.Float64(), o.Status},
			"GetOpenOrders should list the resting order with the terms it was placed with")
	})

	_, err := e.GetOpenOrders(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "GetOpenOrders must refuse an empty symbol")

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "openOrders",
		params: url.Values{"symbol": {"LTCBTC"}},
		reply: `[{"symbol":"LTCBTC","orderId":"1","orderListId":-1,"clientOrderId":"myOrder1","price":"0.1","origQty":"1.0","executedQty":"0.0",` +
			`"cummulativeQuoteQty":"0.0","status":"NEW","timeInForce":"GTC","type":"LIMIT","side":"BUY","stopPrice":"0.0","icebergQty":"0.5",` +
			`"time":1499827319559,"updateTime":1499827319559,"isWorking":true,"stpMode":"","cancelReason":"stp_cancel","origQuoteOrderQty":"0.000000"}]`,
	}), liveUnavailable)
	result, err := ex.GetOpenOrders(t.Context(), currency.NewPair(currency.LTC, currency.BTC))
	require.NoError(t, err, "GetOpenOrders must not error")
	exp := []*OrderDetail{{
		Symbol:           "LTCBTC",
		OrderID:          "1",
		OrderListID:      -1,
		Price:            0.1,
		OriginalQuantity: 1,
		Type:             "LIMIT",
		Side:             "BUY",
		ClientOrderID:    "myOrder1",
		TimeInForce:      "GTC",
		Status:           "NEW",
		IcebergQuantity:  0.5,
		Time:             types.Time(time.UnixMilli(1499827319559)),
		UpdateTime:       types.Time(time.UnixMilli(1499827319559)),
		IsWorking:        true,
		CancelReason:     "stp_cancel",
	}}
	assert.Equal(t, exp, result, "GetOpenOrders should decode every field")
}

func TestGetAllOrders(t *testing.T) {
	t.Parallel()
	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name       string
			start, end time.Time
			limit      uint64
			want       url.Values
		}{
			{
				name: "every field", start: requestFieldsStart, end: requestFieldsEnd, limit: 1000,
				want: url.Values{"symbol": {"BTCUSDT"}, "startTime": {"1793491200123"}, "endTime": {"1793577600456"}, "limit": {"1000"}},
			},
			{name: "the symbol alone", want: url.Values{"symbol": {"BTCUSDT"}}},
			{name: "a start without an end", start: requestFieldsStart, want: url.Values{"symbol": {"BTCUSDT"}, "startTime": {"1793491200123"}}},
			{name: "an end without a start", end: requestFieldsEnd, want: url.Values{"symbol": {"BTCUSDT"}, "endTime": {"1793577600456"}}},
			{name: "the largest limit", limit: math.MaxUint64, want: url.Values{"symbol": {"BTCUSDT"}, "limit": {"18446744073709551615"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `[]`, func(ex *Exchange) error {
					result, err := ex.GetAllOrders(t.Context(), currency.NewBTCUSDT(), tc.start, tc.end, tc.limit)
					assert.Equal(t, []*OrderDetail{}, result, "GetAllOrders should decode the venue's empty list")
					return err
				}, http.MethodGet, "/api/v3/allOrders", tc.want)
			})
		}
	})

	// The endpoint answers "Only 7 day's data can be queried", so a window pinned to a fixed date ages out
	startTime, endTime := recentWindow()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		result, err := ex.GetAllOrders(t.Context(), spotTradablePair, startTime, endTime, 10)
		require.NoError(t, err, "GetAllOrders must not error")
		assert.LessOrEqual(t, len(result), 10, "GetAllOrders should return no more orders than the limit")
		for _, o := range result {
			tradeAssertLiveOrderValues(t, o, spotTradablePair, tradeOrderStatuses)
			assert.WithinRangef(t, o.Time.Time(), startTime, endTime, "order %s should be from the window asked for", o.OrderID)
		}
	})

	_, err := e.GetAllOrders(t.Context(), currency.EMPTYPAIR, time.Time{}, time.Time{}, 10)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "GetAllOrders must refuse an empty symbol")
	_, err = e.GetAllOrders(t.Context(), spotTradablePair, endTime, startTime, 10)
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetAllOrders must refuse a window ending before it starts")
	testTimeOutOfRangeRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetAllOrders(ctx, spotTradablePair, start, end, 10)
		return err
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "allOrders",
		params: url.Values{"symbol": {"LTCBTC"}, "limit": {"500"}},
		reply: `[{"symbol":"LTCBTC","orderId":"1","orderListId":-1,"clientOrderId":"myOrder1","price":"0.1","origQty":"1.0","executedQty":"0.0",` +
			`"cummulativeQuoteQty":"0.0","status":"NEW","timeInForce":"GTC","type":"LIMIT","side":"BUY","stopPrice":"0.09","icebergQty":"0.0",` +
			`"time":1499827319559,"updateTime":1499827319559,"isWorking":true,"stpMode":"","origQuoteOrderQty":"0.000000"}]`,
	}), liveUnavailable)
	result, err := ex.GetAllOrders(t.Context(), currency.NewPair(currency.LTC, currency.BTC), time.Time{}, time.Time{}, 500)
	require.NoError(t, err, "GetAllOrders must not error")
	exp := []*OrderDetail{{
		Symbol:           "LTCBTC",
		OrderID:          "1",
		OrderListID:      -1,
		Price:            0.1,
		OriginalQuantity: 1,
		Type:             "LIMIT",
		Side:             "BUY",
		ClientOrderID:    "myOrder1",
		TimeInForce:      "GTC",
		Status:           "NEW",
		StopPrice:        0.09,
		Time:             types.Time(time.UnixMilli(1499827319559)),
		UpdateTime:       types.Time(time.UnixMilli(1499827319559)),
		IsWorking:        true,
	}}
	assert.Equal(t, exp, result, "GetAllOrders should decode every field")
}

func TestGetAccountTradeList(t *testing.T) {
	t.Parallel()
	t.Run("nil request is refused", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetAccountTradeList(t.Context(), nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "GetAccountTradeList should refuse a nil request")
	})

	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			req  *AccountTradeListRequest
			want url.Values
		}{
			{
				name: "every field",
				req:  &AccountTradeListRequest{Symbol: currency.NewBTCUSDT(), OrderID: "1", StartTime: requestFieldsStart, EndTime: requestFieldsEnd, Limit: 100},
				want: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"1"}, "startTime": {"1793491200123"}, "endTime": {"1793577600456"}, "limit": {"100"}},
			},
			{
				name: "every field but the window",
				req:  &AccountTradeListRequest{Symbol: currency.NewBTCUSDT(), OrderID: "1", Limit: 100},
				want: url.Values{"symbol": {"BTCUSDT"}, "orderId": {"1"}, "limit": {"100"}},
			},
			{
				name: "a start without an end",
				req:  &AccountTradeListRequest{Symbol: currency.NewBTCUSDT(), StartTime: requestFieldsStart},
				want: url.Values{"symbol": {"BTCUSDT"}, "startTime": {"1793491200123"}},
			},
			{
				name: "an end without a start",
				req:  &AccountTradeListRequest{Symbol: currency.NewBTCUSDT(), EndTime: requestFieldsEnd},
				want: url.Values{"symbol": {"BTCUSDT"}, "endTime": {"1793577600456"}},
			},
			{
				name: "the largest limit",
				req:  &AccountTradeListRequest{Symbol: currency.NewBTCUSDT(), Limit: math.MaxUint64},
				want: url.Values{"symbol": {"BTCUSDT"}, "limit": {"18446744073709551615"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `[]`, func(ex *Exchange) error {
					result, err := ex.GetAccountTradeList(t.Context(), tc.req)
					assert.Equal(t, []*AccountTrade{}, result, "GetAccountTradeList should decode the venue's empty list")
					return err
				}, http.MethodGet, "/api/v3/myTrades", tc.want)
			})
		}
	})

	t.Run("commission asset decodes as a code", func(t *testing.T) {
		t.Parallel()
		var fill AccountTrade
		require.NoError(t, json.Unmarshal([]byte(`{"commissionAsset":"MX"}`), &fill), "Unmarshal must not error")
		assert.Equal(t, AccountTrade{CommissionAsset: currency.MX}, fill, "CommissionAsset should decode as MX")
	})

	// A fill outside an order list carries an orderListId of -1
	t.Run("order list ID of -1 decodes", func(t *testing.T) {
		t.Parallel()
		var fill AccountTrade
		require.NoError(t, json.Unmarshal([]byte(`{"id":"1","orderListId":-1}`), &fill), "Unmarshal must not error")
		assert.Equal(t, AccountTrade{ID: "1", OrderListID: -1}, fill, "AccountTrade.OrderListID should decode -1")
	})

	// The endpoint answers "Exceeded the queryable time range" for a window that has aged out
	startTime, endTime := recentWindow()
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		result, err := ex.GetAccountTradeList(t.Context(), &AccountTradeListRequest{Symbol: spotTradablePair, StartTime: startTime, EndTime: endTime, Limit: 10})
		require.NoError(t, err, "GetAccountTradeList must not error")
		assert.LessOrEqual(t, len(result), 10, "GetAccountTradeList should return no more fills than the limit")
		for _, fill := range result {
			require.NotNil(t, fill, "a fill must not be null")
			assert.Equalf(t, spotTradablePair.String(), fill.Symbol, "fill %s should be for the pair asked for", fill.ID)
			assert.WithinRangef(t, fill.Time.Time(), startTime, endTime, "fill %s should be from the window asked for", fill.ID)
			assert.Positivef(t, fill.Price.Float64(), "fill %s should have a price", fill.ID)
			assert.Positivef(t, fill.Quantity.Float64(), "fill %s should have a quantity", fill.ID)
			assert.InEpsilonf(t, fill.Price.Float64()*fill.Quantity.Float64(), fill.QuoteQuantity.Float64(), 1e-3, "fill %s's quote quantity should be its price times its quantity", fill.ID)
			assert.GreaterOrEqualf(t, fill.Commission.Float64(), 0.0, "fill %s should not have a negative commission", fill.ID)
			assert.Falsef(t, fill.CommissionAsset.IsEmpty(), "fill %s should name its commission asset", fill.ID)
		}
	})

	_, err := e.GetAccountTradeList(t.Context(), &AccountTradeListRequest{Limit: 10})
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "GetAccountTradeList must refuse an empty symbol")
	_, err = e.GetAccountTradeList(t.Context(), &AccountTradeListRequest{Symbol: spotTradablePair, StartTime: endTime, EndTime: startTime, Limit: 10})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetAccountTradeList must refuse a window ending before it starts")
	testTimeOutOfRangeRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetAccountTradeList(ctx, &AccountTradeListRequest{Symbol: spotTradablePair, StartTime: start, EndTime: end})
		return err
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "myTrades",
		params: url.Values{"symbol": {"BNBBTC"}, "orderId": {"bb41e5663e124046bd9497a3f5692f39"}, "limit": {"10"}},
		reply: `[{"symbol":"BNBBTC","id":"fad2af9e942049b6adbda1a271f990c6","orderId":"bb41e5663e124046bd9497a3f5692f39","orderListId":-1,` +
			`"price":"4.00000100","qty":"12.00000000","quoteQty":"48.000012","commission":"10.10000000","commissionAsset":"BNB","time":1499865549590,` +
			`"isBuyer":true,"isMaker":true,"isBestMatch":true,"isSelfTrade":true,"clientOrderId":null}]`,
	}), liveUnavailable)
	result, err := ex.GetAccountTradeList(t.Context(), &AccountTradeListRequest{Symbol: currency.NewPair(currency.BNB, currency.BTC), OrderID: "bb41e5663e124046bd9497a3f5692f39", Limit: 10})
	require.NoError(t, err, "GetAccountTradeList must not error")
	exp := []*AccountTrade{{
		Symbol:          "BNBBTC",
		ID:              "fad2af9e942049b6adbda1a271f990c6",
		OrderID:         "bb41e5663e124046bd9497a3f5692f39",
		OrderListID:     -1,
		Commission:      10.1,
		CommissionAsset: currency.BNB,
		IsBuyer:         true,
		IsMaker:         true,
		IsBestMatch:     true,
		IsSelfTrade:     true,
		Price:           4.000001,
		Quantity:        tradePreciseNumber(t, "12.00000000"),
		QuoteQuantity:   48.000012,
		Time:            types.Time(time.UnixMilli(1499865549590)),
	}}
	assert.Equal(t, exp, result, "GetAccountTradeList should decode every field")
}
