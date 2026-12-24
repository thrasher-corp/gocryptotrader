package coinbase

import (
	"context"
	"errors"
	"fmt"
	"io"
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
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
)

const (
	// testSandboxOrderID is the order the sandbox's create, cancel and edit responses name
	testSandboxOrderID = "f898eaf4-6ffc-47be-a159-7ff292e5cdcf"
	// testSandboxBracketedOrderID is the sandbox's order with an attached take profit/stop loss order, and
	// testSandboxAttachedOrderID that attached order
	testSandboxBracketedOrderID = "c6981abf-a8b4-4209-b33f-2aa6ee8cd72f"
	testSandboxAttachedOrderID  = "3daff354-c513-4c9d-869e-6ebf223364f4"
	// testSandboxFuturesProductID is the product the sandbox's close position response names
	testSandboxFuturesProductID = "BIT-30AUG24-CDE"
	// testUnknownOrderID is an order Coinbase does not know, whose fixtures hold the sandbox's failure responses
	testUnknownOrderID = "00000000-0000-0000-0000-000000000000"
	// testSecondUnknownOrderID is a second order Coinbase does not know, which batch cancels name beside
	// testUnknownOrderID. Neither is a version 4 UUID, as Coinbase's order IDs are
	testSecondUnknownOrderID = "00000000-0000-0000-0000-000000000001"
	// liveTestOrderSize is the size of the order live tests place, worth more than the minimum order at its price
	liveTestOrderSize = 0.002
	// liveTestOrderPrice is the limit price of the order live tests place, far below the market so the order rests
	liveTestOrderPrice = 1000
	// testOrderNotFoundBody is Coinbase's answer to a request for an order it does not know
	testOrderNotFoundBody = `{"error":"NOT_FOUND","error_details":"order with this orderID was not found","message":"order with this orderID was not found"}`
)

// advancedTradeRequestRefusalErrors name the Advanced Trade errors, gRPC status names, that refuse or fail a request
// itself rather than answer what it asks for: refused credentials, a rate limit or an outage. Any other error, such as
// NOT_FOUND, INVALID_ARGUMENT or PERMISSION_DENIED for a product the account cannot trade, is an answer
var advancedTradeRequestRefusalErrors = []string{"UNAUTHENTICATED", "RESOURCE_EXHAUSTED", "INTERNAL", "UNAVAILABLE", "DEADLINE_EXCEEDED", "UNIMPLEMENTED"}

// requireAdvancedTradeAnsweredOnMerits fails a live case unless Advanced Trade answered its request on the merits: the
// request succeeded, Coinbase created no order for a reason it gave, or it refused what the request asked for. It
// reports whether the request succeeded
func requireAdvancedTradeAnsweredOnMerits(t *testing.T, err error, method string) bool {
	t.Helper()
	if err == nil {
		return true
	}
	if errors.Is(err, errOrderNotCreated) {
		return false
	}
	apiErr, ok := errors.AsType[*APIError](err)
	require.Truef(t, ok, "%s must return Advanced Trade's answer, not %v", method, err)
	require.NotContainsf(t, advancedTradeRequestRefusalErrors, apiErr.ErrorType, "%s must be answered on its merits rather than refused as a request", method)
	return false
}

// skipLiveUnlessNoFuturesPosition skips a live case that closes a US derivative's position unless Advanced Trade shows
// the account holds none in it: no position, one without contracts, or NOT_FOUND, as Coinbase documents no answer for
// a product the account holds no position in. Any other answer leaves the position unknown, and a live test must not
// close one the account holds
func skipLiveUnlessNoFuturesPosition(t *testing.T, productID string) {
	t.Helper()
	position, err := e.GetFuturesPosition(t.Context(), productID)
	if errors.Is(err, common.ErrNoResponse) {
		return
	}
	if requireAdvancedTradeAnsweredOnMerits(t, err, "GetFuturesPosition") {
		if position.NumberOfContracts.Float64() != 0 {
			t.Skip("the account holds a position in the live future, which a live test must not close")
		}
		return
	}
	if apiErr, ok := errors.AsType[*APIError](err); ok && apiErr.ErrorType == "NOT_FOUND" {
		return
	}
	t.Skipf("the account's position in the live future cannot be read, so it may hold one a live test must not close: %v", err)
}

// testCreateOrderRequest is the order the sandbox's create order response confirms
func testCreateOrderRequest() *CreateOrderRequest {
	return &CreateOrderRequest{
		ClientOrderID:      "sandbox_success_order",
		ProductID:          testSpotProductID,
		Side:               OrderSideSell,
		OrderConfiguration: &LimitLimitGTCRequest{BaseSize: 1, LimitPrice: 70000.44},
	}
}

// testInsufficientFundsCreateOrderRequest is an order the sandbox's insufficient funds response refuses
func testInsufficientFundsCreateOrderRequest() *CreateOrderRequest {
	return &CreateOrderRequest{
		ClientOrderID:      "sandbox_insufficient_fund_order",
		ProductID:          testSpotProductID,
		Side:               OrderSideBuy,
		OrderConfiguration: &LimitLimitGTCRequest{BaseSize: 1000, LimitPrice: 70000.44},
	}
}

// testClosePositionRequest is the position the sandbox's close position response closes
func testClosePositionRequest() *ClosePositionRequest {
	return &ClosePositionRequest{ClientOrderID: "sandbox_success_close_position", ProductID: testSandboxFuturesProductID, Size: 100}
}

// testEditOrderRequest is the edit the sandbox's edit and edit preview responses describe, of orderID
func testEditOrderRequest(orderID string) *EditOrderRequest {
	return &EditOrderRequest{OrderID: orderID, Price: 68000.44, Size: 1}
}

// testPreviewOrderRequest is the order the sandbox's preview response describes, for a quote size of quoteSize
func testPreviewOrderRequest(quoteSize float64) *PreviewOrderRequest {
	return &PreviewOrderRequest{ProductID: testSpotProductID, Side: OrderSideBuy, OrderConfiguration: &MarketMarketIOCRequest{QuoteSize: quoteSize}}
}

// testListOrdersRequest selects the sandbox's open order
func testListOrdersRequest() *ListOrdersRequest {
	return &ListOrdersRequest{OrderStatuses: []string{OrderStatusOpen}}
}

// liveTestCreateOrderRequest is a post only limit buy priced far below the market, which live tests place and cancel
func liveTestCreateOrderRequest() *CreateOrderRequest {
	return &CreateOrderRequest{
		ClientOrderID:      "gct-test-" + strconv.FormatInt(time.Now().UnixNano(), 10),
		ProductID:          testSpotProductID,
		Side:               OrderSideBuy,
		OrderConfiguration: &LimitLimitGTCRequest{BaseSize: liveTestOrderSize, LimitPrice: liveTestOrderPrice, PostOnly: true},
	}
}

// cancelLiveTestOrder cancels a live test order through ex when the test ends. An order the test closed itself cannot
// be cancelled again, so after a refused cancel the order must reach a final status, as one whose cancellation is
// queued does shortly
func cancelLiveTestOrder(t *testing.T, ex *Exchange, orderID string) {
	t.Helper()
	t.Cleanup(func() {
		ctx := context.WithoutCancel(t.Context())
		_, err := ex.CancelOrders(ctx, []string{orderID})
		if err == nil {
			return
		}
		final := []string{OrderStatusFilled, OrderStatusCancelled, OrderStatusExpired, OrderStatusFailed}
		assert.Eventuallyf(t, func() bool {
			o, getErr := ex.GetOrder(ctx, orderID)
			return getErr == nil && slices.Contains(final, o.Status)
		}, 30*time.Second, time.Second, "live test order %s should reach a final status after its cancel failed: %v", orderID, err)
	})
}

// newOrderNotFoundServerExchange returns an exchange whose requests are answered as Coinbase answers a request for an
// order it does not know
func newOrderNotFoundServerExchange(t *testing.T) *Exchange {
	t.Helper()
	return newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, err := w.Write([]byte(testOrderNotFoundBody))
		assert.NoError(t, err, "Writing the response should not error")
	}))
}

// newUnknownOrderServerExchange returns an exchange whose Advanced Trade order requests are answered as the tests
// expect Coinbase to answer requests naming orders it does not know, which has not been checked against Coinbase
// itself: a read is refused with testOrderNotFoundBody, and, as the sandbox recordings give, an edit and its preview
// fail with ORDER_NOT_FOUND and a cancel with UNKNOWN_CANCEL_ORDER for each order. Each request is asserted to carry a
// JWT signed for it. It returns a function giving the requests sent, each as its method, path and query, and body
func newUnknownOrderServerExchange(t *testing.T) (ex *Exchange, sent func() []string) {
	t.Helper()
	var mu sync.Mutex
	var requests []string
	ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assertRequestJWT(t, r)
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err, "reading the request body should not error")
		mu.Lock()
		requests = append(requests, strings.TrimSpace(r.Method+" "+r.URL.RequestURI()+" "+string(body)))
		mu.Unlock()
		var answer string
		switch {
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, advancedTradePath+"orders/historical/"):
			w.WriteHeader(http.StatusNotFound)
			answer = testOrderNotFoundBody
		case r.Method == http.MethodPost && r.URL.Path == advancedTradePath+"orders/edit":
			answer = `{"success":false,"errors":[{"edit_failure_reason":"ORDER_NOT_FOUND"}]}`
		case r.Method == http.MethodPost && r.URL.Path == advancedTradePath+"orders/edit_preview":
			answer = `{"errors":[{"edit_failure_reason":"ORDER_NOT_FOUND"}]}`
		case r.Method == http.MethodPost && r.URL.Path == advancedTradePath+"orders/batch_cancel":
			var req CancelOrdersWireRequest
			assert.NoError(t, json.Unmarshal(body, &req), "decoding the cancel request should not error")
			results := make([]string, len(req.OrderIDs))
			for i, id := range req.OrderIDs {
				results[i] = `{"success":false,"failure_reason":"UNKNOWN_CANCEL_ORDER","order_id":"` + id + `"}`
			}
			answer = `{"results":[` + strings.Join(results, ",") + `]}`
		default:
			assert.Failf(t, "the stand-in should only be sent order reads, edits and cancels", "%s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		_, err = w.Write([]byte(answer))
		assert.NoError(t, err, "writing the response should not error")
	}))
	return ex, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(requests)
	}
}

func TestCancelOrders(t *testing.T) {
	t.Parallel()
	_, err := e.CancelOrders(t.Context(), nil)
	require.ErrorIs(t, err, errOrderIDRequired, "CancelOrders must require an order ID")
	_, err = e.CancelOrders(t.Context(), []string{testSandboxOrderID, ""})
	require.ErrorIs(t, err, errOrderIDRequired, "CancelOrders must refuse an empty order ID")

	t.Run("cancels the order", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the mock's order is not the account's, so Coinbase would refuse to cancel it")
		}
		ex, sent := newCapturingTestExchange(t)
		resp, err := ex.CancelOrders(t.Context(), []string{testSandboxOrderID})
		require.NoError(t, err, "CancelOrders must not error")
		exp := &CancelOrdersResponse{
			Results: []CancelOrderResult{
				{
					Success:       true,
					FailureReason: "UNKNOWN_CANCEL_FAILURE_REASON",
					OrderID:       "f898eaf4-6ffc-47be-a159-7ff292e5cdcf",
				},
			},
		}
		assert.Equal(t, exp, resp, "CancelOrders should decode every field")

		resp, err = ex.CancelOrders(t.Context(), []string{testUnknownOrderID})
		assert.ErrorIs(t, err, order.ErrOrderNotFound, "CancelOrders should report an order Coinbase does not know")
		exp = &CancelOrdersResponse{
			Results: []CancelOrderResult{
				{
					FailureReason: "UNKNOWN_CANCEL_ORDER",
					OrderID:       "00000000-0000-0000-0000-000000000000",
				},
			},
		}
		assert.Equal(t, exp, resp, "CancelOrders should return the results reporting the failure")
		assert.Equal(t, []string{"POST /api/v3/brokerage/orders/batch_cancel", "POST /api/v3/brokerage/orders/batch_cancel"}, sent(), "CancelOrders should send each cancel alone")
	})
	t.Run("refuses orders Coinbase does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex := e
		var sent func() []string
		if mockTests {
			ex, sent = newUnknownOrderServerExchange(t)
		}
		resp, err := ex.CancelOrders(t.Context(), []string{testUnknownOrderID, testSecondUnknownOrderID})
		require.ErrorIs(t, err, order.ErrOrderNotFound, "CancelOrders must report the orders Coinbase does not know")
		assert.ElementsMatch(t, []string{
			`order not found: order "` + testUnknownOrderID + `": UNKNOWN_CANCEL_ORDER`,
			`order not found: order "` + testSecondUnknownOrderID + `": UNKNOWN_CANCEL_ORDER`,
		}, strings.Split(err.Error(), "\n"), "CancelOrders should report Coinbase's refusal of each order")
		require.NotNil(t, resp, "CancelOrders must return the results reporting the failures")
		exp := []CancelOrderResult{
			{FailureReason: "UNKNOWN_CANCEL_ORDER", OrderID: testUnknownOrderID},
			{FailureReason: "UNKNOWN_CANCEL_ORDER", OrderID: testSecondUnknownOrderID},
		}
		assert.ElementsMatch(t, exp, resp.Results, "CancelOrders should report each order Coinbase does not know")
		if mockTests {
			assert.Equal(t, []string{`POST /api/v3/brokerage/orders/batch_cancel {"order_ids":["` + testUnknownOrderID + `","` + testSecondUnknownOrderID + `"]}`}, sent(), "CancelOrders should send one cancel naming both orders")
		}
	})

	_, err = newResponseServerExchange(t, `{"results":[{"success":false,"failure_reason":"ORDER_IS_FULLY_FILLED","order_id":"`+testSandboxOrderID+`"}]}`).CancelOrders(t.Context(), []string{testSandboxOrderID})
	assert.ErrorIs(t, err, errCancelOrderFailed, "CancelOrders should report a cancel request Coinbase did not submit")
	_, err = newOrderNotFoundServerExchange(t).CancelOrders(t.Context(), []string{testUnknownOrderID})
	assert.ErrorIs(t, err, order.ErrOrderNotFound, "CancelOrders should report a request refused for an order Coinbase does not know")
	_, err = newResponseServerExchange(t, `null`).CancelOrders(t.Context(), []string{testSandboxOrderID})
	assert.ErrorIs(t, err, common.ErrNoResponse, "CancelOrders should error for a null response")
	_, err = newUnavailableServerExchange(t).CancelOrders(t.Context(), []string{testSandboxOrderID})
	assert.ErrorIs(t, err, request.ErrBadStatus, "CancelOrders should return the request failure")

	t.Run("returns no response with an answer that does not decode", func(t *testing.T) {
		t.Parallel()
		resp, err := newResponseServerExchange(t, `{"results":[{"order_id":"`+testSandboxOrderID+`","success":"yes"}]}`).CancelOrders(t.Context(), []string{testSandboxOrderID})
		assert.Error(t, err, "CancelOrders should error for an answer that does not decode")
		assert.Nil(t, resp, "CancelOrders should return no response with an answer that does not decode")
	})
}

func TestClosePosition(t *testing.T) { //nolint:tparallel // the live case runs before the cases on local servers
	t.Parallel()
	_, err := e.ClosePosition(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "ClosePosition must reject a nil request")
	_, err = e.ClosePosition(t.Context(), &ClosePositionRequest{ProductID: testSandboxFuturesProductID})
	require.ErrorIs(t, err, errClientOrderIDRequired, "ClosePosition must require a client order ID")
	_, err = e.ClosePosition(t.Context(), &ClosePositionRequest{ClientOrderID: "close"})
	require.ErrorIs(t, err, errProductIDRequired, "ClosePosition must require a product ID")
	_, err = e.ClosePosition(t.Context(), &ClosePositionRequest{ClientOrderID: "close", ProductID: testSandboxFuturesProductID, Size: -1})
	require.ErrorIs(t, err, errInvalidAmount, "ClosePosition must refuse a negative size")

	// The live cases run first, as the cases on local servers after them call the same method
	t.Run("refuses to close a position the account does not hold", func(t *testing.T) {
		if mockTests {
			t.Skip("the mock records the documented close, which the next case checks")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		future, err := liveDatedFuture()
		require.NoError(t, err, "liveDatedFuture must not error")
		skipLiveUnlessNoFuturesPosition(t, future.String())
		resp, err := e.ClosePosition(t.Context(), &ClosePositionRequest{ClientOrderID: "gct-test-" + strconv.FormatInt(time.Now().UnixNano(), 10), ProductID: future.String()})
		require.NotNilf(t, resp, "ClosePosition must return Coinbase's answer, not %v", err)
		require.NotNil(t, resp.ErrorResponse, "ClosePosition must report why Coinbase created no order")
		assert.Equal(t, "CANNOT_CLOSE_ZERO_POSITION", resp.ErrorResponse.NewOrderFailureReason, "ClosePosition should be refused for the position the account does not hold")
		assert.ErrorIs(t, err, errOrderNotCreated, "ClosePosition should report that Coinbase created no order")
	})
	t.Run("closes the position", func(t *testing.T) {
		if !mockTests || e.HTTPRecording {
			t.Skip("closing a position cannot be undone, so the case before runs live instead")
		}
		resp, err := e.ClosePosition(t.Context(), testClosePositionRequest())
		require.NoError(t, err, "ClosePosition must not error")
		exp := &CreateOrderResponse{
			Success: true,
			SuccessResponse: &CreateOrderSuccess{
				OrderID:       "f898eaf4-6ffc-47be-a159-7ff292e5cdcf",
				ProductID:     "BIT-30AUG24-CDE",
				Side:          "SELL",
				ClientOrderID: "sandbox_success_close_position",
			},
			OrderConfiguration: &OrderConfiguration{
				MarketMarketIOC: &MarketMarketIOC{
					BaseSize: 100,
				},
			},
		}
		assert.Equal(t, exp, resp, "ClosePosition should decode every field")
	})

	resp, err := newResponseServerExchange(t, `{"success":false,"error_response":{"error":"UNKNOWN_FAILURE_REASON","message":"Position cannot be closed","error_details":"no open position","preview_failure_reason":"UNKNOWN_PREVIEW_FAILURE_REASON","new_order_failure_reason":"CANNOT_CLOSE_ZERO_POSITION"}}`).ClosePosition(t.Context(), testClosePositionRequest())
	assert.ErrorIs(t, err, errOrderNotCreated, "ClosePosition should report an order Coinbase did not create")
	exp := &CreateOrderResponse{
		ErrorResponse: &CreateOrderFailure{
			FailureReason:         "UNKNOWN_FAILURE_REASON",
			Message:               "Position cannot be closed",
			ErrorDetails:          "no open position",
			PreviewFailureReason:  "UNKNOWN_PREVIEW_FAILURE_REASON",
			NewOrderFailureReason: "CANNOT_CLOSE_ZERO_POSITION",
		},
	}
	assert.Equal(t, exp, resp, "ClosePosition should return the response reporting the failure")
	_, err = newResponseServerExchange(t, `null`).ClosePosition(t.Context(), testClosePositionRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "ClosePosition should error for a null response")
	_, err = newUnavailableServerExchange(t).ClosePosition(t.Context(), testClosePositionRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "ClosePosition should return the request failure")
}

func TestCreateOrder(t *testing.T) { //nolint:tparallel // the live case runs before the cases on local servers
	t.Parallel()
	_, err := e.CreateOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CreateOrder must reject a nil request")
	req := testCreateOrderRequest()
	req.ClientOrderID = ""
	_, err = e.CreateOrder(t.Context(), req)
	require.ErrorIs(t, err, errClientOrderIDRequired, "CreateOrder must require a client order ID")
	req = testCreateOrderRequest()
	req.OrderConfiguration = nil
	_, err = e.CreateOrder(t.Context(), req)
	require.ErrorIs(t, err, errOrderConfigurationRequired, "CreateOrder must require an order configuration")

	// The live case runs first, as the cases on local servers after it call the same method
	t.Run("places an order", func(t *testing.T) {
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		req = testCreateOrderRequest()
		if !mockTests || e.HTTPRecording {
			req = liveTestCreateOrderRequest()
		}
		resp, err := e.CreateOrder(t.Context(), req)
		require.NoError(t, err, "CreateOrder must not error")
		if mockTests && !e.HTTPRecording {
			exp := &CreateOrderResponse{
				Success: true,
				SuccessResponse: &CreateOrderSuccess{
					OrderID:       "f898eaf4-6ffc-47be-a159-7ff292e5cdcf",
					ProductID:     "BTC-USD",
					Side:          "SELL",
					ClientOrderID: "sandbox_success_order",
				},
				OrderConfiguration: &OrderConfiguration{
					LimitLimitGTC: &LimitLimitGTC{
						BaseSize:   1,
						LimitPrice: 70000.44,
					},
				},
			}
			assert.Equal(t, exp, resp, "CreateOrder should decode every field")
		} else {
			require.NotNil(t, resp.SuccessResponse, "CreateOrder must identify the order it placed")
			cancelLiveTestOrder(t, e, resp.SuccessResponse.OrderID)
			assert.Equal(t, req.ClientOrderID, resp.SuccessResponse.ClientOrderID, "CreateOrder should return the order's client order ID")
		}

		if mockTests && !e.HTTPRecording {
			resp, err = e.CreateOrder(t.Context(), testInsufficientFundsCreateOrderRequest())
			assert.ErrorIs(t, err, errOrderNotCreated, "CreateOrder should report an order Coinbase did not create")
			exp := &CreateOrderResponse{
				ErrorResponse: &CreateOrderFailure{
					FailureReason:        "INSUFFICIENT_FUND",
					Message:              "Insufficient balance in source account",
					PreviewFailureReason: "PREVIEW_INSUFFICIENT_FUND",
				},
				OrderConfiguration: &OrderConfiguration{
					LimitLimitGTC: &LimitLimitGTC{
						BaseSize:   1,
						LimitPrice: 70000.44,
					},
				},
			}
			assert.Equal(t, exp, resp, "CreateOrder should return the response reporting the failure")
		}
	})

	_, err = newResponseServerExchange(t, `null`).CreateOrder(t.Context(), testCreateOrderRequest())
	assert.ErrorIs(t, err, common.ErrNoResponse, "CreateOrder should error for a null response")
	_, err = newUnavailableServerExchange(t).CreateOrder(t.Context(), testCreateOrderRequest())
	assert.ErrorIs(t, err, request.ErrBadStatus, "CreateOrder should return the request failure")
}

func TestEditOrder(t *testing.T) {
	t.Parallel()
	_, err := e.EditOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "EditOrder must reject a nil request")
	_, err = e.EditOrder(t.Context(), testEditOrderRequest(""))
	require.ErrorIs(t, err, errOrderIDRequired, "EditOrder must require an order ID")

	t.Run("edits the order", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the mock's order is not the account's, so Coinbase would refuse to edit it")
		}
		ex, sent := newCapturingTestExchange(t)
		resp, err := ex.EditOrder(t.Context(), testEditOrderRequest(testSandboxOrderID))
		require.NoError(t, err, "EditOrder must not error")
		exp := &EditOrderResponse{
			Success: true,
			Errors:  []EditOrderError{},
		}
		assert.Equal(t, exp, resp, "EditOrder should decode every field")

		resp, err = ex.EditOrder(t.Context(), testEditOrderRequest(testUnknownOrderID))
		assert.ErrorIs(t, err, order.ErrOrderNotFound, "EditOrder should report an order Coinbase does not know")
		assert.ErrorIs(t, err, errOrderNotEdited, "EditOrder should report an edit Coinbase did not place")
		exp = &EditOrderResponse{
			Errors: []EditOrderError{
				{
					EditFailureReason: "ORDER_NOT_FOUND",
				},
			},
		}
		assert.Equal(t, exp, resp, "EditOrder should return the response reporting the failure")
		assert.Equal(t, []string{"POST /api/v3/brokerage/orders/edit", "POST /api/v3/brokerage/orders/edit"}, sent(), "EditOrder should send each edit alone")
	})
	t.Run("refuses an order Coinbase does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex := e
		var sent func() []string
		if mockTests {
			ex, sent = newUnknownOrderServerExchange(t)
		}
		resp, err := ex.EditOrder(t.Context(), &EditOrderRequest{OrderID: testUnknownOrderID, Price: liveTestOrderPrice, Size: liveTestOrderSize})
		assert.ErrorIs(t, err, errOrderNotEdited, "EditOrder should report an edit Coinbase did not place")
		assert.ErrorIs(t, err, order.ErrOrderNotFound, "EditOrder should report an order Coinbase does not know")
		assert.Equal(t, &EditOrderResponse{Errors: []EditOrderError{{EditFailureReason: "ORDER_NOT_FOUND"}}}, resp, "EditOrder should return the edit's refusal of an order Coinbase does not know")
		if mockTests {
			assert.Equal(t, []string{`POST /api/v3/brokerage/orders/edit {"order_id":"` + testUnknownOrderID + `","price":"1000","size":"0.002"}`}, sent(), "EditOrder should send the edit of the order named")
		}
	})

	_, err = newOrderNotFoundServerExchange(t).EditOrder(t.Context(), testEditOrderRequest(testUnknownOrderID))
	assert.ErrorIs(t, err, order.ErrOrderNotFound, "EditOrder should report a request refused for an order Coinbase does not know")
	_, err = newResponseServerExchange(t, `null`).EditOrder(t.Context(), testEditOrderRequest(testSandboxOrderID))
	assert.ErrorIs(t, err, common.ErrNoResponse, "EditOrder should error for a null response")
	_, err = newUnavailableServerExchange(t).EditOrder(t.Context(), testEditOrderRequest(testSandboxOrderID))
	assert.ErrorIs(t, err, request.ErrBadStatus, "EditOrder should return the request failure")
}

func TestEditOrderPreview(t *testing.T) {
	t.Parallel()
	_, err := e.EditOrderPreview(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "EditOrderPreview must reject a nil request")
	_, err = e.EditOrderPreview(t.Context(), &EditOrderRequest{OrderID: testSandboxOrderID, Size: 1})
	require.ErrorIs(t, err, errInvalidPrice, "EditOrderPreview must require a price")

	t.Run("previews an edit", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the mock's order is not the account's, so Coinbase would refuse to preview its edit")
		}
		ex, sent := newCapturingTestExchange(t)
		resp, err := ex.EditOrderPreview(t.Context(), testEditOrderRequest(testSandboxOrderID))
		require.NoError(t, err, "EditOrderPreview must not error")
		exp := &EditOrderPreviewResponse{
			Errors:             []EditOrderError{},
			OrderTotal:         67456.43648,
			CommissionTotal:    544.00352,
			QuoteSize:          68000.44,
			BaseSize:           1,
			BestBid:            62675.96,
			BestAsk:            62683.73,
			AverageFilledPrice: 68000.44,
		}
		assert.Equal(t, exp, resp, "EditOrderPreview should decode every field")

		resp, err = ex.EditOrderPreview(t.Context(), testEditOrderRequest(testUnknownOrderID))
		assert.ErrorIs(t, err, errOrderEditPreviewFailed, "EditOrderPreview should report an edit that would fail")
		assert.ErrorIs(t, err, order.ErrOrderNotFound, "EditOrderPreview should report an order Coinbase does not know")
		exp = &EditOrderPreviewResponse{
			Errors: []EditOrderError{
				{
					EditFailureReason: "ORDER_NOT_FOUND",
				},
			},
			OrderTotal:         67456.43648,
			CommissionTotal:    544.00352,
			QuoteSize:          68000.44,
			BaseSize:           1,
			BestBid:            62675.96,
			BestAsk:            62683.73,
			AverageFilledPrice: 68000.44,
		}
		assert.Equal(t, exp, resp, "EditOrderPreview should return the response reporting the failure")
		assert.Equal(t, []string{"POST /api/v3/brokerage/orders/edit_preview", "POST /api/v3/brokerage/orders/edit_preview"}, sent(), "EditOrderPreview should send each preview alone")
	})
	t.Run("refuses an order Coinbase does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex := e
		var sent func() []string
		if mockTests {
			ex, sent = newUnknownOrderServerExchange(t)
		}
		resp, err := ex.EditOrderPreview(t.Context(), &EditOrderRequest{OrderID: testUnknownOrderID, Price: liveTestOrderPrice, Size: liveTestOrderSize})
		assert.ErrorIs(t, err, errOrderEditPreviewFailed, "EditOrderPreview should report an edit that would fail")
		assert.ErrorIs(t, err, order.ErrOrderNotFound, "EditOrderPreview should report an order Coinbase does not know")
		require.NotNil(t, resp, "EditOrderPreview must return the preview reporting the failure")
		assert.Equal(t, []EditOrderError{{EditFailureReason: "ORDER_NOT_FOUND"}}, resp.Errors, "EditOrderPreview should return the preview's refusal of an order Coinbase does not know")
		if mockTests {
			assert.Equal(t, []string{`POST /api/v3/brokerage/orders/edit_preview {"order_id":"` + testUnknownOrderID + `","price":"1000","size":"0.002"}`}, sent(), "EditOrderPreview should send the preview of the order named")
		}
	})

	_, err = newOrderNotFoundServerExchange(t).EditOrderPreview(t.Context(), testEditOrderRequest(testUnknownOrderID))
	assert.ErrorIs(t, err, order.ErrOrderNotFound, "EditOrderPreview should report a request refused for an order Coinbase does not know")
	_, err = newResponseServerExchange(t, `null`).EditOrderPreview(t.Context(), testEditOrderRequest(testSandboxOrderID))
	assert.ErrorIs(t, err, common.ErrNoResponse, "EditOrderPreview should error for a null response")
	_, err = newUnavailableServerExchange(t).EditOrderPreview(t.Context(), testEditOrderRequest(testSandboxOrderID))
	assert.ErrorIs(t, err, request.ErrBadStatus, "EditOrderPreview should return the request failure")
}

func TestGetOrder(t *testing.T) { //nolint:tparallel // the live case runs before the cases on local servers
	t.Parallel()
	_, err := e.GetOrder(t.Context(), "")
	require.ErrorIs(t, err, errOrderIDRequired, "GetOrder must require an order ID")

	// The live case runs first, as the cases on local servers after it call the same method
	t.Run("returns the order", func(t *testing.T) {
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		orderID := testSandboxBracketedOrderID
		if !mockTests {
			// liveTestOrderID is the order ID of an order of the account's; please supply your own for live testing
			liveTestOrderID := ""
			if liveTestOrderID == "" {
				t.Skip("liveTestOrderID names no order of the account's to look up")
			}
			orderID = liveTestOrderID
		}
		resp, err := e.GetOrder(t.Context(), orderID)
		require.NoError(t, err, "GetOrder must not error")
		if mockTests {
			exp := &Order{
				OrderID:   "c6981abf-a8b4-4209-b33f-2aa6ee8cd72f",
				ProductID: "BTC-USD",
				UserID:    "eec99928-3d46-5b38-a1ca-122d0e5fb7f0",
				OrderConfiguration: &OrderConfiguration{
					LimitLimitGTC: &LimitLimitGTC{
						BaseSize:   0.05,
						LimitPrice: 99900.83,
					},
				},
				Side:                  "BUY",
				ClientOrderID:         "originating_order",
				Status:                "OPEN",
				TimeInForce:           "GOOD_UNTIL_CANCELLED",
				CreatedTime:           time.Date(2024, 12, 11, 18, 36, 12, 323813000, time.UTC),
				CompletionPercentage:  20,
				FilledSize:            0.01,
				AverageFilledPrice:    99900.83,
				NumberOfFills:         1,
				FilledValue:           999.0083,
				TotalFees:             0.69930581,
				TotalValueAfterFees:   999.70760581,
				TriggerStatus:         "INVALID_ORDER_TYPE",
				OrderType:             "LIMIT",
				RejectReason:          "REJECT_REASON_UNSPECIFIED",
				ProductType:           "SPOT",
				OrderPlacementSource:  "RETAIL_ADVANCED",
				OutstandingHoldAmount: 5003.0335664000001,
				LastFillTime:          time.Date(2024, 12, 11, 18, 36, 14, 410774000, time.UTC),
				EditHistory:           []OrderEdit{},
				MarginType:            "UNKNOWN_MARGIN_TYPE",
				RetailPortfolioID:     "eec99928-3d46-5b38-a1ca-122d0e5fb7f0",
				AttachedOrderID:       "3daff354-c513-4c9d-869e-6ebf223364f4",
				AttachedOrderConfiguration: &OrderConfiguration{
					TriggerBracketGTC: &TriggerBracketGTC{
						LimitPrice:       99990,
						StopTriggerPrice: 99800,
					},
				},
				CostBasisMethod:      "COST_BASIS_METHOD_UNSPECIFIED",
				DisplayedOrderConfig: "UNKNOWN_DISPLAYED_ORDER_CONFIG",
				EquityTradingSession: "UNKNOWN_EQUITY_TRADING_SESSION",
				PredictionSide:       "PREDICTION_SIDE_UNKNOWN",
				OrderDataSource:      "ORDER_DATA_SOURCE_UNKNOWN",
				FundingSource:        "FUNDING_SOURCE_UNSPECIFIED",
				OptionLegs:           json.RawMessage(`[]`),
				Holds:                json.RawMessage(`null`),
				ComboLegs:            json.RawMessage(`[]`),
			}
			if !e.HTTPRecording {
				assert.Equal(t, exp, resp, "GetOrder should decode every field")
			}

			resp, err = e.GetOrder(t.Context(), testSandboxAttachedOrderID)
			require.NoError(t, err, "GetOrder must not error for an attached order")
			exp = &Order{
				OrderID:   "3daff354-c513-4c9d-869e-6ebf223364f4",
				ProductID: "BTC-USD",
				UserID:    "eec99928-3d46-5b38-a1ca-122d0e5fb7f0",
				OrderConfiguration: &OrderConfiguration{
					TriggerBracketGTC: &TriggerBracketGTC{
						BaseSize:         0.05,
						LimitPrice:       99990,
						StopTriggerPrice: 99800,
					},
				},
				Side:                 "SELL",
				ClientOrderID:        "attached_order",
				Status:               "FILLED",
				TimeInForce:          "GOOD_UNTIL_CANCELLED",
				CreatedTime:          time.Date(2024, 12, 11, 18, 36, 18, 184309000, time.UTC),
				CompletionPercentage: 100,
				FilledSize:           0.05,
				AverageFilledPrice:   99990,
				NumberOfFills:        3,
				FilledValue:          4999.5,
				TotalFees:            3.49965,
				TotalValueAfterFees:  4996.00035,
				TriggerStatus:        "INVALID_ORDER_TYPE",
				OrderType:            "TAKE_PROFIT_STOP_LOSS",
				RejectReason:         "REJECT_REASON_UNSPECIFIED",
				Settled:              true,
				ProductType:          "SPOT",
				OrderPlacementSource: "RETAIL_ADVANCED",
				LastFillTime:         time.Date(2024, 12, 11, 18, 36, 23, 430757000, time.UTC),
				EditHistory:          []OrderEdit{},
				MarginType:           "UNKNOWN_MARGIN_TYPE",
				RetailPortfolioID:    "eec99928-3d46-5b38-a1ca-122d0e5fb7f0",
				OriginatingOrderID:   "c6981abf-a8b4-4209-b33f-2aa6ee8cd72f",
				CostBasisMethod:      "COST_BASIS_METHOD_UNSPECIFIED",
				DisplayedOrderConfig: "UNKNOWN_DISPLAYED_ORDER_CONFIG",
				EquityTradingSession: "UNKNOWN_EQUITY_TRADING_SESSION",
				PredictionSide:       "PREDICTION_SIDE_UNKNOWN",
				OrderDataSource:      "ORDER_DATA_SOURCE_UNKNOWN",
				FundingSource:        "FUNDING_SOURCE_UNSPECIFIED",
				OptionLegs:           json.RawMessage(`[]`),
				Holds:                json.RawMessage(`null`),
				ComboLegs:            json.RawMessage(`[]`),
			}
			if !e.HTTPRecording {
				assert.Equal(t, exp, resp, "GetOrder should decode every field of an attached take profit/stop loss order")
			}
		} else {
			assert.Equal(t, orderID, resp.OrderID, "GetOrder should return the order")
		}
	})

	_, err = newOrderNotFoundServerExchange(t).GetOrder(t.Context(), testUnknownOrderID)
	assert.ErrorIs(t, err, order.ErrOrderNotFound, "GetOrder should report an order Coinbase does not know")
	_, err = newResponseServerExchange(t, `{"order":null}`).GetOrder(t.Context(), testSandboxOrderID)
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetOrder should error for a response without an order")
	_, err = newResponseServerExchange(t, `null`).GetOrder(t.Context(), testSandboxOrderID)
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetOrder should error for a null response")
	_, err = newUnavailableServerExchange(t).GetOrder(t.Context(), testSandboxOrderID)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetOrder should return the request failure")
}

func TestListFills(t *testing.T) { //nolint:tparallel // the live case runs before the cases on local servers
	t.Parallel()
	_, err := e.ListFills(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "ListFills must reject a nil request")
	_, err = e.ListFills(t.Context(), &ListFillsRequest{SortBy: OrdersSortByLimitPrice})
	require.ErrorIs(t, err, errInvalidFillsSortBy, "ListFills must refuse an order list sort field")

	// The live case runs first, as the cases on local servers after it call the same method
	t.Run("lists the fills", func(t *testing.T) {
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		req := &ListFillsRequest{}
		if !mockTests {
			req.Limit = 5
		}
		resp, err := e.ListFills(t.Context(), req)
		require.NoError(t, err, "ListFills must not error")
		if mockTests && !e.HTTPRecording {
			exp := &ListFillsResponse{
				Fills: []Fill{
					{
						EntryID:            "f8b3aa2ba0825457bad20056c52cbe51177af5dd2f66dc55445640f95658f1f3",
						TradeID:            "d006d1e0-cf64-4cdf-8fe1-8441221cd96f",
						OrderID:            "37f17b89-cd9e-41eb-9187-2df6aa72f895",
						TradeTime:          time.Date(2024, 6, 27, 20, 32, 6, 568973000, time.UTC),
						TradeType:          "FILL",
						Price:              70000.44,
						Size:               0.00137199,
						Commission:         0.3841596147024,
						ProductID:          "BTC-USD",
						SequenceTimestamp:  time.Date(2024, 6, 27, 20, 32, 6, 574070000, time.UTC),
						LiquidityIndicator: "MAKER",
						UserID:             "eec99928-3d46-5b38-a1ca-122d0e5fb7f0",
						Side:               "SELL",
						RetailPortfolioID:  "eec99928-3d46-5b38-a1ca-122d0e5fb7f0",
						FillSource:         "FILL_SOURCE_UNKNOWN",
						OrderDataSource:    "ORDER_DATA_SOURCE_UNKNOWN",
						FutureLegs:         []FillFutureLeg{},
						OptionLegs:         json.RawMessage(`[]`),
						ProductType:        "UNKNOWN_PRODUCT_TYPE",
					},
					{
						EntryID:            "49e5397c27030f629a3f02c8a359022fa295b96681e1a630b4dd94eca3837582",
						TradeID:            "0b639999-60d1-4b9c-bf2e-90b3b5f48dfd",
						OrderID:            "439e8aa4-47ab-48f6-bb44-33907960e92f",
						TradeTime:          time.Date(2024, 6, 18, 19, 59, 10, 102220957, time.UTC),
						TradeType:          "FILL",
						Price:              60000.44,
						Size:               1,
						Commission:         480.00352,
						ProductID:          "BTC-USD",
						SequenceTimestamp:  time.Date(2024, 6, 18, 19, 59, 10, 111915000, time.UTC),
						LiquidityIndicator: "UNKNOWN_LIQUIDITY_INDICATOR",
						UserID:             "eec99928-3d46-5b38-a1ca-122d0e5fb7f0",
						Side:               "BUY",
						RetailPortfolioID:  "eec99928-3d46-5b38-a1ca-122d0e5fb7f0",
						FillSource:         "FILL_SOURCE_UNKNOWN",
						OrderDataSource:    "ORDER_DATA_SOURCE_UNKNOWN",
						FutureLegs:         []FillFutureLeg{},
						OptionLegs:         json.RawMessage(`[]`),
						ProductType:        "UNKNOWN_PRODUCT_TYPE",
					},
					{
						EntryID:            "dc91f6cd8c78f47685530484bf34585769b062f8fd1497e0e503388928d69614",
						TradeID:            "2a013f5a-f8e1-4f73-b15b-336fcf4d88d6",
						OrderID:            "48c3142a-3601-40b0-bb42-ac88872fe40a",
						TradeTime:          time.Date(2024, 6, 18, 19, 58, 42, 263681859, time.UTC),
						TradeType:          "FILL",
						Price:              61000.44,
						Size:               1,
						Commission:         488.00352,
						ProductID:          "BTC-USD",
						SequenceTimestamp:  time.Date(2024, 6, 18, 19, 58, 42, 265863000, time.UTC),
						LiquidityIndicator: "UNKNOWN_LIQUIDITY_INDICATOR",
						UserID:             "eec99928-3d46-5b38-a1ca-122d0e5fb7f0",
						Side:               "BUY",
						RetailPortfolioID:  "eec99928-3d46-5b38-a1ca-122d0e5fb7f0",
						FillSource:         "FILL_SOURCE_UNKNOWN",
						OrderDataSource:    "ORDER_DATA_SOURCE_UNKNOWN",
						FutureLegs:         []FillFutureLeg{},
						OptionLegs:         json.RawMessage(`[]`),
						ProductType:        "UNKNOWN_PRODUCT_TYPE",
					},
				},
			}
			assert.Equal(t, exp, resp, "ListFills should decode every field")
		} else if !mockTests {
			assert.LessOrEqual(t, len(resp.Fills), 5, "ListFills should return at most the limited fills")
		}
	})

	// The mock joins a repeated param's values before matching them, so a test server checks they are repeated
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method, "ListFills should send a GET request")
		assert.Equal(t, "/api/v3/brokerage/orders/historical/fills", r.URL.Path, "ListFills should request the fills")
		query := r.URL.Query()
		assert.Equal(t, []string{"a", "b"}, query["order_ids"], "ListFills should repeat the order IDs param")
		assert.Equal(t, []string{"BTC", "ETH"}, query["asset_filters"], "ListFills should repeat the asset filters param")
		assert.Equal(t, []string{ProductTypeSpot, ProductTypeFuture}, query["product_types"], "ListFills should repeat the product types param")
		_, err := w.Write([]byte(`{"fills":[],"cursor":"","proof_token_required":false}`))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	resp, err := ex.ListFills(t.Context(), &ListFillsRequest{OrderIDs: []string{"a", "b"}, AssetFilters: []currency.Code{currency.BTC, currency.ETH}, ProductTypes: []string{ProductTypeSpot, ProductTypeFuture}})
	require.NoError(t, err, "ListFills must not error")
	assert.Equal(t, &ListFillsResponse{Fills: []Fill{}}, resp, "ListFills should decode an empty page")

	_, err = newResponseServerExchange(t, `null`).ListFills(t.Context(), &ListFillsRequest{})
	assert.ErrorIs(t, err, common.ErrNoResponse, "ListFills should error for a null response")
	_, err = newUnavailableServerExchange(t).ListFills(t.Context(), &ListFillsRequest{})
	assert.ErrorIs(t, err, request.ErrBadStatus, "ListFills should return the request failure")
}

func TestListOrders(t *testing.T) { //nolint:tparallel // the live case runs before the cases on local servers
	t.Parallel()
	_, err := e.ListOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "ListOrders must reject a nil request")
	_, err = e.ListOrders(t.Context(), &ListOrdersRequest{OrderStatuses: []string{"ACTIVE"}})
	require.ErrorIs(t, err, errInvalidOrderStatus, "ListOrders must refuse an unknown order status")

	// The live case runs first, as the cases on local servers after it call the same method
	t.Run("lists the orders", func(t *testing.T) {
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		resp, err := e.ListOrders(t.Context(), testListOrdersRequest())
		require.NoError(t, err, "ListOrders must not error")
		if mockTests && !e.HTTPRecording {
			exp := &ListOrdersResponse{
				Orders: []Order{
					{
						OrderID:   "ff6e8dad-22c4-422d-bbf2-3c55b70e42d2",
						ProductID: "BTC-USD",
						UserID:    "eec99928-3d46-5b38-a1ca-122d0e5fb7f0",
						OrderConfiguration: &OrderConfiguration{
							LimitLimitGTC: &LimitLimitGTC{
								BaseSize:   1,
								LimitPrice: 70000.44,
							},
						},
						Side:                  "SELL",
						ClientOrderID:         "spot_order_2",
						Status:                "OPEN",
						TimeInForce:           "GOOD_UNTIL_CANCELLED",
						CreatedTime:           time.Date(2024, 6, 28, 15, 16, 47, 696748000, time.UTC),
						TriggerStatus:         "INVALID_ORDER_TYPE",
						OrderType:             "LIMIT",
						RejectReason:          "REJECT_REASON_UNSPECIFIED",
						ProductType:           "SPOT",
						OrderPlacementSource:  "RETAIL_ADVANCED",
						OutstandingHoldAmount: 1,
						EditHistory:           []OrderEdit{},
						MarginType:            "UNKNOWN_MARGIN_TYPE",
						RetailPortfolioID:     "eec99928-3d46-5b38-a1ca-122d0e5fb7f0",
						CostBasisMethod:       "COST_BASIS_METHOD_UNSPECIFIED",
						DisplayedOrderConfig:  "UNKNOWN_DISPLAYED_ORDER_CONFIG",
						EquityTradingSession:  "UNKNOWN_EQUITY_TRADING_SESSION",
						PredictionSide:        "PREDICTION_SIDE_UNKNOWN",
						OrderDataSource:       "ORDER_DATA_SOURCE_UNKNOWN",
						FundingSource:         "FUNDING_SOURCE_UNSPECIFIED",
						OptionLegs:            json.RawMessage(`[]`),
						Holds:                 json.RawMessage(`null`),
						ComboLegs:             json.RawMessage(`[]`),
					},
				},
			}
			assert.Equal(t, exp, resp, "ListOrders should decode every field")
		} else if !mockTests {
			for i := range resp.Orders {
				assert.Equalf(t, OrderStatusOpen, resp.Orders[i].Status, "ListOrders should return only open orders, not order %s", resp.Orders[i].OrderID)
			}
		}
	})

	// The mock joins a repeated param's values before matching them, so a test server checks they are repeated
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method, "ListOrders should send a GET request")
		assert.Equal(t, "/api/v3/brokerage/orders/historical/batch", r.URL.Path, "ListOrders should request the orders")
		query := r.URL.Query()
		assert.Equal(t, []string{"BTC-USD", "ETH-USD"}, query["product_ids"], "ListOrders should repeat the product IDs param")
		assert.Equal(t, []string{OrderStatusOpen, OrderStatusPending}, query["order_status"], "ListOrders should repeat the order status param")
		assert.Equal(t, []string{TimeInForceGoodUntilCancelled, TimeInForceFillOrKill}, query["time_in_forces"], "ListOrders should repeat the times in force param")
		_, err := w.Write([]byte(`{"orders":[],"sequence":"0","has_next":false,"cursor":"","proof_token_required":false}`))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	resp, err := ex.ListOrders(t.Context(), &ListOrdersRequest{
		ProductIDs:    []string{"BTC-USD", "ETH-USD"},
		OrderStatuses: []string{OrderStatusOpen, OrderStatusPending},
		TimeInForces:  []string{TimeInForceGoodUntilCancelled, TimeInForceFillOrKill},
	})
	require.NoError(t, err, "ListOrders must not error")
	assert.Equal(t, &ListOrdersResponse{Orders: []Order{}}, resp, "ListOrders should decode an empty page")

	_, err = newResponseServerExchange(t, `null`).ListOrders(t.Context(), &ListOrdersRequest{})
	assert.ErrorIs(t, err, common.ErrNoResponse, "ListOrders should error for a null response")
	_, err = newUnavailableServerExchange(t).ListOrders(t.Context(), &ListOrdersRequest{})
	assert.ErrorIs(t, err, request.ErrBadStatus, "ListOrders should return the request failure")
}

func TestPreviewOrder(t *testing.T) { //nolint:tparallel // the live case runs before the cases on local servers
	t.Parallel()
	_, err := e.PreviewOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "PreviewOrder must reject a nil request")
	req := testPreviewOrderRequest(5)
	req.Side = ""
	_, err = e.PreviewOrder(t.Context(), req)
	require.ErrorIs(t, err, errInvalidOrderSide, "PreviewOrder must require a side")

	// The live case runs first, as the cases on local servers after it call the same method
	t.Run("previews an order", func(t *testing.T) {
		// A preview places nothing, so it only needs credentials
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		resp, err := e.PreviewOrder(t.Context(), testPreviewOrderRequest(5))
		if mockTests {
			require.NoError(t, err, "PreviewOrder must not error")
			exp := &PreviewOrderResponse{
				OrderTotal:      5.04,
				CommissionTotal: 0.04,
				Errors:          []string{},
				Warnings:        []string{},
				QuoteSize:       5,
				BaseSize:        0.0001,
				BestBid:         65769.37,
				BestAsk:         65769.38,
				PreviewID:       "d5524676-73b5-4616-abe8-3abcf6bf001f",
				FillLikelihood:  "FILL_LIKELIHOOD_UNSPECIFIED",
			}
			if !e.HTTPRecording {
				assert.Equal(t, exp, resp, "PreviewOrder should decode every field")
			}

			resp, err = e.PreviewOrder(t.Context(), testPreviewOrderRequest(5000000))
			assert.ErrorIs(t, err, errOrderPreviewFailed, "PreviewOrder should report an order that would fail")
			if !e.HTTPRecording {
				exp.Errors = []string{"PREVIEW_INSUFFICIENT_FUND"}
				assert.Equal(t, exp, resp, "PreviewOrder should return the response reporting the failure")
			}
		} else {
			// The account may lack the funds to place the order, which the preview reports along with its totals
			if err != nil {
				require.ErrorIs(t, err, errOrderPreviewFailed, "PreviewOrder must only report the order's failures")
			}
			require.NotNil(t, resp, "PreviewOrder must return the preview")
			assert.Positive(t, resp.QuoteSize.Float64(), "PreviewOrder should return the order's quote size")
		}
	})

	_, err = newResponseServerExchange(t, `null`).PreviewOrder(t.Context(), testPreviewOrderRequest(5))
	assert.ErrorIs(t, err, common.ErrNoResponse, "PreviewOrder should error for a null response")
	_, err = newUnavailableServerExchange(t).PreviewOrder(t.Context(), testPreviewOrderRequest(5))
	assert.ErrorIs(t, err, request.ErrBadStatus, "PreviewOrder should return the request failure")
}

func TestOrderNotFoundError(t *testing.T) {
	t.Parallel()
	notFound := &APIError{ErrorType: "NOT_FOUND", Message: "order with this orderID was not found"}
	err := orderNotFoundError(notFound)
	assert.ErrorIs(t, err, order.ErrOrderNotFound, "orderNotFoundError should mark an order Coinbase does not know")
	assert.ErrorIs(t, err, notFound, "orderNotFoundError should keep the error Coinbase reported")
	err = orderNotFoundError(fmt.Errorf("%w: %w", request.ErrAuthRequestFailed, notFound))
	assert.ErrorIs(t, err, order.ErrOrderNotFound, "orderNotFoundError should mark a wrapped NOT_FOUND error")
	assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "orderNotFoundError should keep the request failure")
	invalidArgument := &APIError{ErrorType: "INVALID_ARGUMENT", Message: "invalid OrderId {order_id} passed to endpoint"}
	assert.Same(t, invalidArgument, orderNotFoundError(invalidArgument), "orderNotFoundError should not take an invalid argument for a missing order")
	other := errors.New("unrelated")
	assert.Same(t, other, orderNotFoundError(other), "orderNotFoundError should return any other error as it is")
	assert.NoError(t, orderNotFoundError(nil), "orderNotFoundError should not make an error of none")
}

func TestCreateOrderRequestBody(t *testing.T) {
	t.Parallel()
	_, err := (*CreateOrderRequest)(nil).body()
	require.ErrorIs(t, err, common.ErrNilPointer, "body must reject a nil request")
	req := testCreateOrderRequest()
	req.ClientOrderID = ""
	_, err = req.body()
	assert.ErrorIs(t, err, errClientOrderIDRequired, "body should require a client order ID")
	req.ClientOrderID = strings.Repeat("a", maximumClientOrderIDLength+1)
	_, err = req.body()
	assert.ErrorIs(t, err, errClientOrderIDTooLong, "body should refuse a client order ID over 128 characters")
	// The limit counts characters, so 128 two byte characters are accepted
	req.ClientOrderID = strings.Repeat("é", maximumClientOrderIDLength)
	_, err = req.body()
	assert.NoError(t, err, "body should accept a client order ID of 128 characters")
	req = testCreateOrderRequest()
	req.SORPreference = "SOR_ON"
	_, err = req.body()
	assert.ErrorIs(t, err, errInvalidSORPreference, "body should refuse an unknown smart order routing preference")
	req = testCreateOrderRequest()
	req.ProductID = ""
	_, err = req.body()
	assert.ErrorIs(t, err, errProductIDRequired, "body should validate the fields Preview Order shares")

	aedt := time.FixedZone("AEDT", 11*60*60)
	body, err := (&CreateOrderRequest{
		ClientOrderID:              "client-order",
		ProductID:                  "BIT-30OCT26-CDE",
		Side:                       OrderSideBuy,
		OrderConfiguration:         &LimitLimitGTDRequest{BaseSize: 2, LimitPrice: 80000, EndTime: time.Date(2026, 10, 20, 11, 0, 0, 0, aedt), PostOnly: true},
		Leverage:                   2.5,
		MarginType:                 OrderMarginTypeIsolated,
		PreviewID:                  "preview",
		AttachedOrderConfiguration: &TriggerBracketGTCRequest{LimitPrice: 90000, StopTriggerPrice: 70000},
		SORPreference:              SORPreferenceDisabled,
		PredictionMetadata:         &PredictionMetadataRequest{PredictionSide: PredictionSideYes, PreviewOrderEstimatedAverageFilledPrice: 0.42, SupportsFractionalBaseSize: true},
		EquityOrderMetadata:        &EquityOrderMetadata{EquityTradingSession: EquityTradingSessionNormal, DisplayedOrderConfig: DisplayedOrderConfigLimitGFD},
		CostBasisMethod:            CostBasisMethodFIFO,
	}).body()
	require.NoError(t, err, "body must not error")
	raw, err := json.Marshal(body)
	require.NoError(t, err, "Marshal must not error")
	assert.JSONEq(t, `{
		"client_order_id":"client-order",
		"product_id":"BIT-30OCT26-CDE",
		"side":"BUY",
		"order_configuration":{"limit_limit_gtd":{"base_size":"2","limit_price":"80000","end_time":"2026-10-20T00:00:00Z","post_only":true}},
		"leverage":"2.5",
		"margin_type":"ISOLATED",
		"preview_id":"preview",
		"attached_order_configuration":{"trigger_bracket_gtc":{"limit_price":"90000","stop_trigger_price":"70000"}},
		"sor_preference":"SOR_DISABLED",
		"prediction_metadata":{"prediction_side":"PREDICTION_SIDE_YES","preview_order_est_average_filled_price":"0.42","supports_fractional_base_size":true},
		"equity_order_metadata":{"equity_trading_session":"EQUITY_TRADING_SESSION_NORMAL","displayed_order_config":"LIMIT_GFD"},
		"cost_basis_method":"COST_BASIS_METHOD_FIFO"
	}`, string(raw), "body should send every field, times in UTC")
}

func TestPreviewOrderRequestBody(t *testing.T) {
	t.Parallel()
	_, err := (*PreviewOrderRequest)(nil).body()
	require.ErrorIs(t, err, common.ErrNilPointer, "body must reject a nil request")
	for _, tc := range []struct {
		name   string
		modify func(*PreviewOrderRequest)
		err    error
	}{
		{name: "no product ID", modify: func(r *PreviewOrderRequest) { r.ProductID = "" }, err: errProductIDRequired},
		{name: "no side", modify: func(r *PreviewOrderRequest) { r.Side = "" }, err: errInvalidOrderSide},
		{name: "lower case side", modify: func(r *PreviewOrderRequest) { r.Side = "buy" }, err: errInvalidOrderSide},
		{name: "no configuration", modify: func(r *PreviewOrderRequest) { r.OrderConfiguration = nil }, err: errOrderConfigurationRequired},
		{name: "typed nil configuration", modify: func(r *PreviewOrderRequest) { r.OrderConfiguration = (*MarketMarketIOCRequest)(nil) }, err: errOrderConfigurationRequired},
		{name: "invalid configuration", modify: func(r *PreviewOrderRequest) {
			r.OrderConfiguration = &LimitLimitGTCRequest{BaseSize: 1, LimitPrice: -1}
		}, err: errInvalidPrice},
		{name: "ineligible attached configuration", modify: func(r *PreviewOrderRequest) { r.AttachedOrderConfiguration = &LimitLimitGTCRequest{LimitPrice: 1} }, err: errInvalidAttachedOrderConfiguration},
		{name: "negative leverage", modify: func(r *PreviewOrderRequest) { r.Leverage = -1 }, err: errInvalidOrderLeverage},
		{name: "a leverage that is not a number", modify: func(r *PreviewOrderRequest) { r.Leverage = math.NaN() }, err: errInvalidOrderLeverage},
		{name: "an infinite leverage", modify: func(r *PreviewOrderRequest) { r.Leverage = math.Inf(1) }, err: errInvalidOrderLeverage},
		{name: "unknown margin type", modify: func(r *PreviewOrderRequest) { r.MarginType = "MARGIN_TYPE_CROSS" }, err: errInvalidOrderMarginType},
		{name: "unknown cost basis method", modify: func(r *PreviewOrderRequest) { r.CostBasisMethod = "FIFO" }, err: errInvalidCostBasisMethod},
		{name: "unknown equity session", modify: func(r *PreviewOrderRequest) {
			r.EquityOrderMetadata = &EquityOrderMetadata{EquityTradingSession: "NORMAL"}
		}, err: errInvalidEquityTradingSession},
		{name: "unknown prediction side", modify: func(r *PreviewOrderRequest) { r.PredictionMetadata = &PredictionMetadataRequest{PredictionSide: "YES"} }, err: errInvalidPredictionSide},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := testPreviewOrderRequest(5)
			tc.modify(req)
			_, err := req.body()
			assert.ErrorIsf(t, err, tc.err, "body should refuse a request with %s", tc.name)
		})
	}

	body, err := (&PreviewOrderRequest{
		ProductID:                  testSpotProductID,
		Side:                       OrderSideSell,
		OrderConfiguration:         &StopLimitStopLimitGTCRequest{BaseSize: 0.5, LimitPrice: 60000, StopPrice: 61000, StopDirection: StopDirectionStopDown},
		Leverage:                   3,
		MarginType:                 OrderMarginTypeCross,
		AttachedOrderConfiguration: &TriggerBracketGTCRequest{LimitPrice: 50000, StopTriggerPrice: 65000},
		EquityOrderMetadata:        &EquityOrderMetadata{EquityTradingSession: EquityTradingSessionAfterHours},
		PredictionMetadata:         &PredictionMetadataRequest{PredictionSide: PredictionSideNo},
		CostBasisMethod:            CostBasisMethodHIFO,
	}).body()
	require.NoError(t, err, "body must not error")
	raw, err := json.Marshal(body)
	require.NoError(t, err, "Marshal must not error")
	assert.JSONEq(t, `{
		"product_id":"BTC-USD",
		"side":"SELL",
		"order_configuration":{"stop_limit_stop_limit_gtc":{"base_size":"0.5","limit_price":"60000","stop_price":"61000","stop_direction":"STOP_DIRECTION_STOP_DOWN"}},
		"leverage":"3",
		"margin_type":"CROSS",
		"attached_order_configuration":{"trigger_bracket_gtc":{"limit_price":"50000","stop_trigger_price":"65000"}},
		"prediction_metadata":{"prediction_side":"PREDICTION_SIDE_NO"},
		"equity_order_metadata":{"equity_trading_session":"EQUITY_TRADING_SESSION_AFTER_HOURS"},
		"cost_basis_method":"COST_BASIS_METHOD_HIFO"
	}`, string(raw), "body should send every field, leaving out Create Order's own")
	raw, err = json.Marshal(&OrderWireRequest{ProductID: testSpotProductID, Side: OrderSideBuy, OrderConfiguration: OrderConfigurationWire{"market_market_ioc": {QuoteSize: "5"}}})
	require.NoError(t, err, "Marshal must not error")
	assert.JSONEq(t, `{"product_id":"BTC-USD","side":"BUY","order_configuration":{"market_market_ioc":{"quote_size":"5"}}}`, string(raw), "body should leave out every unset optional field")
}

func TestEditOrderRequestBody(t *testing.T) {
	t.Parallel()
	_, err := (*EditOrderRequest)(nil).body()
	require.ErrorIs(t, err, common.ErrNilPointer, "body must reject a nil request")
	for _, tc := range []struct {
		name   string
		modify func(*EditOrderRequest)
		err    error
	}{
		{name: "no order ID", modify: func(r *EditOrderRequest) { r.OrderID = "" }, err: errOrderIDRequired},
		{name: "no price", modify: func(r *EditOrderRequest) { r.Price = 0 }, err: errInvalidPrice},
		{name: "a price that is not a number", modify: func(r *EditOrderRequest) { r.Price = math.NaN() }, err: errInvalidPrice},
		{name: "an infinite price", modify: func(r *EditOrderRequest) { r.Price = math.Inf(1) }, err: errInvalidPrice},
		{name: "no size", modify: func(r *EditOrderRequest) { r.Size = 0 }, err: errInvalidAmount},
		{name: "a size that is not a number", modify: func(r *EditOrderRequest) { r.Size = math.NaN() }, err: errInvalidAmount},
		{name: "an infinite size", modify: func(r *EditOrderRequest) { r.Size = math.Inf(1) }, err: errInvalidAmount},
		{name: "negative stop price", modify: func(r *EditOrderRequest) { r.StopPrice = -1 }, err: errInvalidPrice},
		{name: "negative average entry price", modify: func(r *EditOrderRequest) { r.AverageEntryPrice = -1 }, err: errInvalidPrice},
		{name: "ineligible attached configuration", modify: func(r *EditOrderRequest) { r.AttachedOrderConfiguration = &TriggerBracketGTDRequest{LimitPrice: 1} }, err: errInvalidAttachedOrderConfiguration},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req := testEditOrderRequest(testSandboxOrderID)
			tc.modify(req)
			_, err := req.body()
			assert.ErrorIsf(t, err, tc.err, "body should refuse an edit with %s", tc.name)
		})
	}

	body, err := (&EditOrderRequest{
		OrderID:                    testSandboxOrderID,
		Price:                      19000,
		Size:                       0.001,
		AttachedOrderConfiguration: &StopLimitStopLimitGTCRequest{LimitPrice: 16500, StopPrice: 17000, StopDirection: StopDirectionStopDown},
		CancelAttachedOrder:        true,
		StopPrice:                  17000,
		AverageEntryPrice:          18000,
	}).body()
	require.NoError(t, err, "body must not error")
	raw, err := json.Marshal(body)
	require.NoError(t, err, "Marshal must not error")
	assert.JSONEq(t, `{
		"order_id":"f898eaf4-6ffc-47be-a159-7ff292e5cdcf",
		"price":"19000",
		"size":"0.001",
		"attached_order_configuration":{"stop_limit_stop_limit_gtc":{"limit_price":"16500","stop_price":"17000","stop_direction":"STOP_DIRECTION_STOP_DOWN"}},
		"cancel_attached_order":true,
		"stop_price":"17000",
		"average_entry_price":"18000"
	}`, string(raw), "body should send every field")
	body, err = testEditOrderRequest(testSandboxOrderID).body()
	require.NoError(t, err, "body must not error")
	raw, err = json.Marshal(body)
	require.NoError(t, err, "Marshal must not error")
	assert.JSONEq(t, `{"order_id":"f898eaf4-6ffc-47be-a159-7ff292e5cdcf","price":"68000.44","size":"1"}`, string(raw), "body should leave out every unset optional field")
}

func TestEquityOrderMetadataValidate(t *testing.T) {
	t.Parallel()
	assert.NoError(t, (*EquityOrderMetadata)(nil).validate(), "validate should leave nil metadata to Coinbase's defaults")
	assert.NoError(t, (&EquityOrderMetadata{EquityTradingSession: EquityTradingSessionPreMarket, DisplayedOrderConfig: DisplayedOrderConfigLimitGTC}).validate(), "validate should accept a documented session and time in force")
	assert.ErrorIs(t, (&EquityOrderMetadata{EquityTradingSession: "PRE_MARKET"}).validate(), errInvalidEquityTradingSession, "validate should refuse an unknown session")
	assert.ErrorIs(t, (&EquityOrderMetadata{DisplayedOrderConfig: "GTC"}).validate(), errInvalidDisplayedOrderConfig, "validate should refuse an unknown time in force")
}

func TestPredictionMetadataRequestBody(t *testing.T) {
	t.Parallel()
	body, err := (*PredictionMetadataRequest)(nil).body()
	require.NoError(t, err, "body must not error for nil metadata")
	assert.Nil(t, body, "body should send no metadata for nil metadata")
	body, err = (&PredictionMetadataRequest{PredictionSide: PredictionSideYes, PreviewOrderEstimatedAverageFilledPrice: 0.0000001, SupportsFractionalBaseSize: true}).body()
	require.NoError(t, err, "body must not error")
	assert.Equal(t, &PredictionMetadataWire{PredictionSide: PredictionSideYes, PreviewOrderEstimatedAverageFilledPrice: "0.0000001", SupportsFractionalBaseSize: true}, body, "body should send every field, the price without exponent notation")
	_, err = (&PredictionMetadataRequest{PredictionSide: "NO"}).body()
	assert.ErrorIs(t, err, errInvalidPredictionSide, "body should refuse an unknown prediction side")
	_, err = (&PredictionMetadataRequest{PreviewOrderEstimatedAverageFilledPrice: -1}).body()
	assert.ErrorIs(t, err, errInvalidPrice, "body should refuse a negative price")
}

func TestIsOrderConfigurationSet(t *testing.T) {
	t.Parallel()
	assert.False(t, isOrderConfigurationSet(nil), "isOrderConfigurationSet should report a nil configuration unset")
	assert.False(t, isOrderConfigurationSet((*TriggerBracketGTCRequest)(nil)), "isOrderConfigurationSet should report a typed nil configuration unset")
	assert.True(t, isOrderConfigurationSet(&TriggerBracketGTCRequest{}), "isOrderConfigurationSet should report a configuration set")
}

func TestNewOrderConfigurationBody(t *testing.T) {
	t.Parallel()
	body, err := newOrderConfigurationBody(&MarketMarketIOCRequest{BaseSize: 1})
	require.NoError(t, err, "newOrderConfigurationBody must not error")
	assert.Equal(t, OrderConfigurationWire{"market_market_ioc": {BaseSize: "1"}}, body, "newOrderConfigurationBody should key the configuration's body")
	_, err = newOrderConfigurationBody(nil)
	assert.ErrorIs(t, err, common.ErrNilPointer, "newOrderConfigurationBody should refuse a nil configuration")
	_, err = newOrderConfigurationBody((*LimitLimitGTCRequest)(nil))
	assert.ErrorIs(t, err, common.ErrNilPointer, "newOrderConfigurationBody should refuse a typed nil configuration")
	_, err = newOrderConfigurationBody(&MarketMarketIOCRequest{BaseSize: -1})
	assert.ErrorIs(t, err, errInvalidAmount, "newOrderConfigurationBody should return the configuration's error")
}

func TestAttachedOrderConfigurationBody(t *testing.T) {
	t.Parallel()
	for name, configuration := range map[string]OrderConfigurationRequest{"nil": nil, "typed nil": (*TriggerBracketGTCRequest)(nil)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body, err := attachedOrderConfigurationBody(configuration)
			require.NoErrorf(t, err, "attachedOrderConfigurationBody must not error for %T", configuration)
			assert.Nilf(t, body, "attachedOrderConfigurationBody should attach nothing for %T", configuration)
		})
	}
	body, err := attachedOrderConfigurationBody(&TriggerBracketGTCRequest{LimitPrice: 1600, StopTriggerPrice: 1300})
	require.NoError(t, err, "attachedOrderConfigurationBody must not error")
	assert.Equal(t, OrderConfigurationWire{"trigger_bracket_gtc": {LimitPrice: "1600", StopTriggerPrice: "1300"}}, body, "attachedOrderConfigurationBody should send the trigger bracket")
	_, err = attachedOrderConfigurationBody(&TriggerBracketGTDRequest{LimitPrice: 1600, StopTriggerPrice: 1300})
	assert.ErrorIs(t, err, errInvalidAttachedOrderConfiguration, "attachedOrderConfigurationBody should refuse any configuration but a GTC trigger bracket")
	_, err = attachedOrderConfigurationBody(&TriggerBracketGTCRequest{BaseSize: 1, LimitPrice: 1600, StopTriggerPrice: 1300})
	assert.ErrorIs(t, err, errAttachedOrderSizeSet, "attachedOrderConfigurationBody should refuse a size, as the attached order takes its parent's")
	_, err = attachedOrderConfigurationBody(&TriggerBracketGTCRequest{LimitPrice: -1})
	assert.ErrorIs(t, err, errInvalidPrice, "attachedOrderConfigurationBody should return the configuration's error")
}

func TestEditAttachedOrderConfigurationBody(t *testing.T) {
	t.Parallel()
	for name, configuration := range map[string]OrderConfigurationRequest{"nil": nil, "typed nil": (*LimitLimitGTCRequest)(nil)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body, err := editAttachedOrderConfigurationBody(configuration)
			require.NoErrorf(t, err, "editAttachedOrderConfigurationBody must not error for %T", configuration)
			assert.Nilf(t, body, "editAttachedOrderConfigurationBody should set nothing for %T", configuration)
		})
	}
	for name, configuration := range map[string]OrderConfigurationRequest{
		"trigger bracket GTC": &TriggerBracketGTCRequest{LimitPrice: 1600, StopTriggerPrice: 1300},
		"limit GTC":           &LimitLimitGTCRequest{BaseSize: 1, LimitPrice: 1600},
		"stop limit GTC":      &StopLimitStopLimitGTCRequest{BaseSize: 1, LimitPrice: 1250, StopPrice: 1300, StopDirection: StopDirectionStopDown},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			body, err := editAttachedOrderConfigurationBody(configuration)
			require.NoErrorf(t, err, "editAttachedOrderConfigurationBody must not error for %T", configuration)
			assert.Lenf(t, body, 1, "editAttachedOrderConfigurationBody should send %T", configuration)
		})
	}
	for name, configuration := range map[string]OrderConfigurationRequest{"market IOC": &MarketMarketIOCRequest{BaseSize: 1}, "trigger bracket GTD": &TriggerBracketGTDRequest{LimitPrice: 1}, "scaled limit GTC": &ScaledLimitGTCRequest{BaseSize: 1}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := editAttachedOrderConfigurationBody(configuration)
			assert.ErrorIsf(t, err, errInvalidAttachedOrderConfiguration, "editAttachedOrderConfigurationBody should refuse %T", configuration)
		})
	}
	_, err := editAttachedOrderConfigurationBody(&LimitLimitGTCRequest{LimitPrice: -1})
	assert.ErrorIs(t, err, errInvalidPrice, "editAttachedOrderConfigurationBody should return the configuration's error")
}

type orderConfigurationCase struct {
	name          string
	configuration OrderConfigurationRequest
	body          string
	err           error
	errText       string
}

func testOrderConfiguration(t *testing.T, key string, cases []orderConfigurationCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, leg, err := tc.configuration.orderConfiguration()
			if tc.err != nil {
				assert.ErrorIsf(t, err, tc.err, "orderConfiguration should refuse %+v", tc.configuration)
				if tc.errText != "" {
					assert.ErrorContainsf(t, err, tc.errText, "orderConfiguration should say what it refuses of %+v", tc.configuration)
				}
				assert.Emptyf(t, got, "orderConfiguration should return no key with an error for %T", tc.configuration)
				assert.Nilf(t, leg, "orderConfiguration should return no body with an error for %T", tc.configuration)
				return
			}
			require.NoErrorf(t, err, "orderConfiguration must not error for %T", tc.configuration)
			assert.Equalf(t, key, got, "orderConfiguration should key %T", tc.configuration)
			raw, err := json.Marshal(leg)
			require.NoError(t, err, "Marshal must not error")
			assert.JSONEqf(t, tc.body, string(raw), "orderConfiguration should send every field of %T, times in UTC", tc.configuration)
		})
	}
}

// testOrderStart and testOrderEnd are an order's start and end times, in a zone ahead of the UTC it sends them in
var (
	testOrderStart = testOrderEnd.Add(-time.Hour)
	testOrderEnd   = time.Date(2026, 10, 20, 11, 0, 0, 0, time.FixedZone("AEDT", 11*60*60))
)

func TestMarketMarketIOCRequestOrderConfiguration(t *testing.T) {
	t.Parallel()
	testOrderConfiguration(t, "market_market_ioc", []orderConfigurationCase{
		{name: "quote size", configuration: &MarketMarketIOCRequest{QuoteSize: 10}, body: `{"quote_size":"10"}`},
		{name: "quote size with a fraction", configuration: &MarketMarketIOCRequest{QuoteSize: 10.05}, body: `{"quote_size":"10.05"}`},
		{name: "base size", configuration: &MarketMarketIOCRequest{BaseSize: 0.001}, body: `{"base_size":"0.001"}`},
		{name: "nothing set", configuration: &MarketMarketIOCRequest{}, body: `{}`},
		{name: "negative quote size", configuration: &MarketMarketIOCRequest{QuoteSize: -1}, err: errInvalidAmount},
		{name: "negative base size", configuration: &MarketMarketIOCRequest{BaseSize: -1}, err: errInvalidAmount},
		{name: "a quote size beside a base size that is not a number", configuration: &MarketMarketIOCRequest{QuoteSize: 10, BaseSize: math.NaN()}, err: errInvalidAmount},
		{name: "an infinite quote size beside a base size", configuration: &MarketMarketIOCRequest{QuoteSize: math.Inf(1), BaseSize: 0.001}, err: errInvalidAmount},
	})
}

func TestMarketMarketFOKRequestOrderConfiguration(t *testing.T) {
	t.Parallel()
	testOrderConfiguration(t, "market_market_fok", []orderConfigurationCase{
		{name: "quote size", configuration: &MarketMarketFOKRequest{QuoteSize: 10}, body: `{"quote_size":"10"}`},
		{name: "base size", configuration: &MarketMarketFOKRequest{BaseSize: 0.001}, body: `{"base_size":"0.001"}`},
		{name: "nothing set", configuration: &MarketMarketFOKRequest{}, body: `{}`},
		{name: "negative quote size", configuration: &MarketMarketFOKRequest{QuoteSize: -1}, err: errInvalidAmount},
		{name: "negative base size", configuration: &MarketMarketFOKRequest{BaseSize: -1}, err: errInvalidAmount},
		{name: "a quote size beside a negative base size", configuration: &MarketMarketFOKRequest{QuoteSize: 10, BaseSize: -1}, err: errInvalidAmount},
		{name: "a quote size beside a base size that is not a number", configuration: &MarketMarketFOKRequest{QuoteSize: 10, BaseSize: math.NaN()}, err: errInvalidAmount},
		{name: "an infinite quote size beside a base size", configuration: &MarketMarketFOKRequest{QuoteSize: math.Inf(1), BaseSize: 0.001}, err: errInvalidAmount},
	})
}

func TestSORLimitIOCRequestOrderConfiguration(t *testing.T) {
	t.Parallel()
	testOrderConfiguration(t, "sor_limit_ioc", []orderConfigurationCase{
		{name: "every field", configuration: &SORLimitIOCRequest{QuoteSize: 5, BaseSize: 0.001, LimitPrice: 10000}, body: `{"quote_size":"5","base_size":"0.001","limit_price":"10000"}`},
		{name: "base size", configuration: &SORLimitIOCRequest{BaseSize: 0.001, LimitPrice: 10000}, body: `{"base_size":"0.001","limit_price":"10000"}`},
		{name: "nothing set", configuration: &SORLimitIOCRequest{}, body: `{}`},
		{name: "negative quote size", configuration: &SORLimitIOCRequest{QuoteSize: -1}, err: errInvalidAmount},
		{name: "negative base size", configuration: &SORLimitIOCRequest{BaseSize: -1}, err: errInvalidAmount},
		{name: "a quote size beside a base size that is not a number", configuration: &SORLimitIOCRequest{QuoteSize: 10, BaseSize: math.NaN()}, err: errInvalidAmount},
		{name: "an infinite quote size beside a base size", configuration: &SORLimitIOCRequest{QuoteSize: math.Inf(1), BaseSize: 0.001}, err: errInvalidAmount},
		{name: "negative limit price", configuration: &SORLimitIOCRequest{LimitPrice: -1}, err: errInvalidPrice},
		{name: "a limit price that is not a number", configuration: &SORLimitIOCRequest{LimitPrice: math.NaN()}, err: errInvalidPrice},
	})
}

func TestLimitLimitGTCRequestOrderConfiguration(t *testing.T) {
	t.Parallel()
	testOrderConfiguration(t, "limit_limit_gtc", []orderConfigurationCase{
		{name: "quote size", configuration: &LimitLimitGTCRequest{QuoteSize: 10, LimitPrice: 10000, PostOnly: true}, body: `{"quote_size":"10","limit_price":"10000","post_only":true}`},
		{name: "base size", configuration: &LimitLimitGTCRequest{BaseSize: 0.001, LimitPrice: 10000}, body: `{"base_size":"0.001","limit_price":"10000"}`},
		{name: "a post only base size", configuration: &LimitLimitGTCRequest{BaseSize: 1, LimitPrice: 100, PostOnly: true}, body: `{"base_size":"1","limit_price":"100","post_only":true}`},
		{name: "nothing set", configuration: &LimitLimitGTCRequest{}, body: `{}`},
		{name: "negative quote size", configuration: &LimitLimitGTCRequest{QuoteSize: -1}, err: errInvalidAmount},
		{name: "negative base size", configuration: &LimitLimitGTCRequest{BaseSize: -1}, err: errInvalidAmount},
		{name: "a quote size beside a base size that is not a number", configuration: &LimitLimitGTCRequest{QuoteSize: 10, BaseSize: math.NaN()}, err: errInvalidAmount},
		{name: "an infinite quote size beside a base size", configuration: &LimitLimitGTCRequest{QuoteSize: math.Inf(1), BaseSize: 0.001}, err: errInvalidAmount},
		{name: "negative limit price", configuration: &LimitLimitGTCRequest{LimitPrice: -1}, err: errInvalidPrice},
		{name: "a limit price that is not a number", configuration: &LimitLimitGTCRequest{LimitPrice: math.NaN()}, err: errInvalidPrice},
	})
}

func TestLimitLimitGTDRequestOrderConfiguration(t *testing.T) {
	t.Parallel()
	testOrderConfiguration(t, "limit_limit_gtd", []orderConfigurationCase{
		{name: "base size", configuration: &LimitLimitGTDRequest{BaseSize: 0.001, LimitPrice: 10000, EndTime: testOrderEnd, PostOnly: true}, body: `{"base_size":"0.001","limit_price":"10000","end_time":"2026-10-20T00:00:00Z","post_only":true}`},
		{name: "quote size", configuration: &LimitLimitGTDRequest{QuoteSize: 10, LimitPrice: 10000, EndTime: testOrderEnd}, body: `{"quote_size":"10","limit_price":"10000","end_time":"2026-10-20T00:00:00Z"}`},
		{name: "a base size without post only", configuration: &LimitLimitGTDRequest{BaseSize: 1, LimitPrice: 100, EndTime: testOrderEnd}, body: `{"base_size":"1","limit_price":"100","end_time":"2026-10-20T00:00:00Z"}`},
		{name: "an end time alone", configuration: &LimitLimitGTDRequest{EndTime: testOrderEnd.Add(time.Hour + 2*time.Minute + 3*time.Second)}, body: `{"end_time":"2026-10-20T01:02:03Z"}`},
		{name: "nothing set", configuration: &LimitLimitGTDRequest{}, body: `{}`},
		{name: "negative quote size", configuration: &LimitLimitGTDRequest{QuoteSize: -1}, err: errInvalidAmount},
		{name: "negative base size", configuration: &LimitLimitGTDRequest{BaseSize: -1}, err: errInvalidAmount},
		{name: "a quote size beside a base size that is not a number", configuration: &LimitLimitGTDRequest{QuoteSize: 10, BaseSize: math.NaN()}, err: errInvalidAmount},
		{name: "an infinite quote size beside a base size", configuration: &LimitLimitGTDRequest{QuoteSize: math.Inf(1), BaseSize: 0.001}, err: errInvalidAmount},
		{name: "negative limit price", configuration: &LimitLimitGTDRequest{LimitPrice: -1}, err: errInvalidPrice},
		{name: "a limit price that is not a number", configuration: &LimitLimitGTDRequest{LimitPrice: math.NaN()}, err: errInvalidPrice},
	})
}

func TestLimitLimitFOKRequestOrderConfiguration(t *testing.T) {
	t.Parallel()
	testOrderConfiguration(t, "limit_limit_fok", []orderConfigurationCase{
		{name: "quote size", configuration: &LimitLimitFOKRequest{QuoteSize: 10, LimitPrice: 10000}, body: `{"quote_size":"10","limit_price":"10000"}`},
		{name: "base size", configuration: &LimitLimitFOKRequest{BaseSize: 0.001, LimitPrice: 10000}, body: `{"base_size":"0.001","limit_price":"10000"}`},
		{name: "a limit price with a fraction", configuration: &LimitLimitFOKRequest{BaseSize: 1, LimitPrice: 100.25}, body: `{"base_size":"1","limit_price":"100.25"}`},
		{name: "nothing set", configuration: &LimitLimitFOKRequest{}, body: `{}`},
		{name: "negative quote size", configuration: &LimitLimitFOKRequest{QuoteSize: -1}, err: errInvalidAmount},
		{name: "negative base size", configuration: &LimitLimitFOKRequest{BaseSize: -1}, err: errInvalidAmount},
		{name: "a quote size beside a base size that is not a number", configuration: &LimitLimitFOKRequest{QuoteSize: 10, BaseSize: math.NaN()}, err: errInvalidAmount},
		{name: "an infinite quote size beside a base size", configuration: &LimitLimitFOKRequest{QuoteSize: math.Inf(1), BaseSize: 0.001}, err: errInvalidAmount},
		{name: "negative limit price", configuration: &LimitLimitFOKRequest{LimitPrice: -1}, err: errInvalidPrice},
		{name: "a limit price that is not a number", configuration: &LimitLimitFOKRequest{LimitPrice: math.NaN()}, err: errInvalidPrice},
	})
}

func TestTWAPLimitGTDRequestOrderConfiguration(t *testing.T) {
	t.Parallel()
	testOrderConfiguration(t, "twap_limit_gtd", []orderConfigurationCase{
		{
			name:          "base size",
			configuration: &TWAPLimitGTDRequest{BaseSize: 10, StartTime: testOrderStart, EndTime: testOrderEnd, LimitPrice: 10000, NumberOfBuckets: 5, BucketSize: 2, BucketDuration: 300 * time.Second},
			body:          `{"base_size":"10","start_time":"2026-10-19T23:00:00Z","end_time":"2026-10-20T00:00:00Z","limit_price":"10000","number_buckets":"5","bucket_size":"2","bucket_duration":"300s"}`,
		},
		{
			// Only a start after the end is refused locally; Coinbase decides whether a window this short can execute
			name:          "starting at its end",
			configuration: &TWAPLimitGTDRequest{BaseSize: 10, StartTime: testOrderEnd, EndTime: testOrderEnd, LimitPrice: 10000},
			body:          `{"base_size":"10","start_time":"2026-10-20T00:00:00Z","end_time":"2026-10-20T00:00:00Z","limit_price":"10000"}`,
		},
		{
			name:          "without a bucket duration",
			configuration: &TWAPLimitGTDRequest{BaseSize: 10, StartTime: testOrderStart, EndTime: testOrderEnd, LimitPrice: 10000, NumberOfBuckets: 5, BucketSize: 2},
			body:          `{"base_size":"10","start_time":"2026-10-19T23:00:00Z","end_time":"2026-10-20T00:00:00Z","limit_price":"10000","number_buckets":"5","bucket_size":"2"}`,
		},
		{name: "quote size without a window", configuration: &TWAPLimitGTDRequest{QuoteSize: 10, LimitPrice: 10000}, body: `{"quote_size":"10","limit_price":"10000"}`},
		{name: "a start alone", configuration: &TWAPLimitGTDRequest{StartTime: testOrderStart}, body: `{"start_time":"2026-10-19T23:00:00Z"}`},
		{name: "an end alone", configuration: &TWAPLimitGTDRequest{EndTime: testOrderEnd}, body: `{"end_time":"2026-10-20T00:00:00Z"}`},
		{name: "a number of buckets alone", configuration: &TWAPLimitGTDRequest{NumberOfBuckets: 12}, body: `{"number_buckets":"12"}`},
		{name: "a bucket duration with a fraction of a second", configuration: &TWAPLimitGTDRequest{BucketDuration: 1500 * time.Millisecond}, body: `{"bucket_duration":"1.5s"}`},
		{name: "nothing set", configuration: &TWAPLimitGTDRequest{}, body: `{}`},
		{name: "negative quote size", configuration: &TWAPLimitGTDRequest{QuoteSize: -1}, err: errInvalidAmount},
		{name: "negative base size", configuration: &TWAPLimitGTDRequest{BaseSize: -1}, err: errInvalidAmount},
		{name: "a quote size beside a base size that is not a number", configuration: &TWAPLimitGTDRequest{QuoteSize: 10, BaseSize: math.NaN()}, err: errInvalidAmount},
		{name: "an infinite quote size beside a base size", configuration: &TWAPLimitGTDRequest{QuoteSize: math.Inf(1), BaseSize: 0.001}, err: errInvalidAmount},
		{name: "negative bucket size", configuration: &TWAPLimitGTDRequest{BucketSize: -1}, err: errInvalidAmount},
		{name: "negative limit price", configuration: &TWAPLimitGTDRequest{LimitPrice: -1}, err: errInvalidPrice},
		{name: "a limit price that is not a number", configuration: &TWAPLimitGTDRequest{LimitPrice: math.NaN()}, err: errInvalidPrice},
		{name: "reversed window", configuration: &TWAPLimitGTDRequest{StartTime: testOrderEnd, EndTime: testOrderStart}, err: common.ErrStartAfterEnd},
		{name: "negative bucket duration", configuration: &TWAPLimitGTDRequest{BucketDuration: -time.Second}, err: errInvalidDuration},
	})
}

func TestStopLimitStopLimitGTCRequestOrderConfiguration(t *testing.T) {
	t.Parallel()
	testOrderConfiguration(t, "stop_limit_stop_limit_gtc", []orderConfigurationCase{
		{
			name:          "every field",
			configuration: &StopLimitStopLimitGTCRequest{BaseSize: 0.001, LimitPrice: 10000, StopPrice: 20000, StopDirection: StopDirectionStopUp},
			body:          `{"base_size":"0.001","limit_price":"10000","stop_price":"20000","stop_direction":"STOP_DIRECTION_STOP_UP"}`,
		},
		{name: "a stop direction alone", configuration: &StopLimitStopLimitGTCRequest{StopDirection: StopDirectionStopDown}, body: `{"stop_direction":"STOP_DIRECTION_STOP_DOWN"}`},
		{name: "nothing set", configuration: &StopLimitStopLimitGTCRequest{}, body: `{}`},
		{name: "negative base size", configuration: &StopLimitStopLimitGTCRequest{BaseSize: -1}, err: errInvalidAmount},
		{name: "a base size that is not a number", configuration: &StopLimitStopLimitGTCRequest{BaseSize: math.NaN()}, err: errInvalidAmount},
		{name: "negative limit price", configuration: &StopLimitStopLimitGTCRequest{LimitPrice: -1}, err: errInvalidPrice},
		{name: "a limit price that is not a number", configuration: &StopLimitStopLimitGTCRequest{LimitPrice: math.NaN()}, err: errInvalidPrice},
		{name: "negative stop price", configuration: &StopLimitStopLimitGTCRequest{StopPrice: -1}, err: errInvalidPrice},
		{name: "a limit price beside a negative stop price", configuration: &StopLimitStopLimitGTCRequest{LimitPrice: 100, StopPrice: -1}, err: errInvalidPrice},
		{name: "a stop price that is not a number", configuration: &StopLimitStopLimitGTCRequest{StopPrice: math.NaN()}, err: errInvalidPrice},
		{name: "unknown stop direction", configuration: &StopLimitStopLimitGTCRequest{StopDirection: "STOP_UP"}, err: errInvalidStopDirection},
	})
}

func TestStopLimitStopLimitGTDRequestOrderConfiguration(t *testing.T) {
	t.Parallel()
	testOrderConfiguration(t, "stop_limit_stop_limit_gtd", []orderConfigurationCase{
		{
			name:          "every field",
			configuration: &StopLimitStopLimitGTDRequest{BaseSize: 0.001, LimitPrice: 10000, StopPrice: 20000, EndTime: testOrderEnd, StopDirection: StopDirectionStopDown},
			body:          `{"base_size":"0.001","limit_price":"10000","stop_price":"20000","end_time":"2026-10-20T00:00:00Z","stop_direction":"STOP_DIRECTION_STOP_DOWN"}`,
		},
		{name: "a stop direction alone", configuration: &StopLimitStopLimitGTDRequest{StopDirection: StopDirectionStopUp}, body: `{"stop_direction":"STOP_DIRECTION_STOP_UP"}`},
		{name: "an end time alone", configuration: &StopLimitStopLimitGTDRequest{EndTime: testOrderEnd.Add(time.Hour + 2*time.Minute + 3*time.Second)}, body: `{"end_time":"2026-10-20T01:02:03Z"}`},
		{name: "an end time with a fraction of a second", configuration: &StopLimitStopLimitGTDRequest{EndTime: testOrderEnd.Add(900 * time.Millisecond)}, body: `{"end_time":"2026-10-20T00:00:00Z"}`},
		{name: "nothing set", configuration: &StopLimitStopLimitGTDRequest{}, body: `{}`},
		{name: "negative base size", configuration: &StopLimitStopLimitGTDRequest{BaseSize: -1}, err: errInvalidAmount},
		{name: "a base size that is not a number", configuration: &StopLimitStopLimitGTDRequest{BaseSize: math.NaN()}, err: errInvalidAmount},
		{name: "negative limit price", configuration: &StopLimitStopLimitGTDRequest{LimitPrice: -1}, err: errInvalidPrice},
		{name: "a limit price that is not a number", configuration: &StopLimitStopLimitGTDRequest{LimitPrice: math.NaN()}, err: errInvalidPrice},
		{name: "negative stop price", configuration: &StopLimitStopLimitGTDRequest{StopPrice: -1}, err: errInvalidPrice},
		{name: "a stop price that is not a number", configuration: &StopLimitStopLimitGTDRequest{StopPrice: math.NaN()}, err: errInvalidPrice},
		{name: "unknown stop direction", configuration: &StopLimitStopLimitGTDRequest{StopDirection: "STOP_DOWN"}, err: errInvalidStopDirection},
	})
}

func TestTriggerBracketGTCRequestOrderConfiguration(t *testing.T) {
	t.Parallel()
	testOrderConfiguration(t, "trigger_bracket_gtc", []orderConfigurationCase{
		{name: "every field", configuration: &TriggerBracketGTCRequest{BaseSize: 0.001, LimitPrice: 10000, StopTriggerPrice: 20000}, body: `{"base_size":"0.001","limit_price":"10000","stop_trigger_price":"20000"}`},
		{name: "prices without a size", configuration: &TriggerBracketGTCRequest{LimitPrice: 1600, StopTriggerPrice: 1300}, body: `{"limit_price":"1600","stop_trigger_price":"1300"}`},
		{name: "nothing set", configuration: &TriggerBracketGTCRequest{}, body: `{}`},
		{name: "negative base size", configuration: &TriggerBracketGTCRequest{BaseSize: -1}, err: errInvalidAmount},
		{name: "a base size that is not a number", configuration: &TriggerBracketGTCRequest{BaseSize: math.NaN()}, err: errInvalidAmount},
		{name: "negative limit price", configuration: &TriggerBracketGTCRequest{LimitPrice: -1}, err: errInvalidPrice},
		{name: "a limit price that is not a number", configuration: &TriggerBracketGTCRequest{LimitPrice: math.NaN()}, err: errInvalidPrice},
		{name: "negative stop trigger price", configuration: &TriggerBracketGTCRequest{StopTriggerPrice: -1}, err: errInvalidPrice},
		{name: "a stop trigger price that is not a number", configuration: &TriggerBracketGTCRequest{StopTriggerPrice: math.NaN()}, err: errInvalidPrice},
	})
}

func TestTriggerBracketGTDRequestOrderConfiguration(t *testing.T) {
	t.Parallel()
	testOrderConfiguration(t, "trigger_bracket_gtd", []orderConfigurationCase{
		{
			name:          "every field",
			configuration: &TriggerBracketGTDRequest{BaseSize: 0.001, LimitPrice: 10000, StopTriggerPrice: 20000, EndTime: testOrderEnd},
			body:          `{"base_size":"0.001","limit_price":"10000","stop_trigger_price":"20000","end_time":"2026-10-20T00:00:00Z"}`,
		},
		{name: "a limit price alone", configuration: &TriggerBracketGTDRequest{LimitPrice: 125}, body: `{"limit_price":"125"}`},
		{name: "an end time alone", configuration: &TriggerBracketGTDRequest{EndTime: testOrderEnd.Add(time.Hour + 2*time.Minute + 3*time.Second)}, body: `{"end_time":"2026-10-20T01:02:03Z"}`},
		{name: "nothing set", configuration: &TriggerBracketGTDRequest{}, body: `{}`},
		{name: "negative base size", configuration: &TriggerBracketGTDRequest{BaseSize: -1}, err: errInvalidAmount},
		{name: "a base size that is not a number", configuration: &TriggerBracketGTDRequest{BaseSize: math.NaN()}, err: errInvalidAmount},
		{name: "negative limit price", configuration: &TriggerBracketGTDRequest{LimitPrice: -1}, err: errInvalidPrice},
		{name: "a limit price that is not a number", configuration: &TriggerBracketGTDRequest{LimitPrice: math.NaN()}, err: errInvalidPrice},
		{name: "negative stop trigger price", configuration: &TriggerBracketGTDRequest{StopTriggerPrice: -1}, err: errInvalidPrice},
		{name: "a stop trigger price that is not a number", configuration: &TriggerBracketGTDRequest{StopTriggerPrice: math.NaN()}, err: errInvalidPrice},
	})
}

func TestScaledLimitGTCRequestOrderConfiguration(t *testing.T) {
	t.Parallel()
	testOrderConfiguration(t, "scaled_limit_gtc", []orderConfigurationCase{
		{
			name: "custom orders",
			configuration: &ScaledLimitGTCRequest{
				Orders:            []LimitLimitGTCRequest{{BaseSize: 0.5, LimitPrice: 10000}, {BaseSize: 0.5, LimitPrice: 11000, PostOnly: true}},
				QuoteSize:         10500,
				BaseSize:          1,
				NumberOfOrders:    2,
				MinimumPrice:      10000,
				MaximumPrice:      11000,
				PriceDistribution: ScaledPriceDistributionCustom,
				SizeDistribution:  ScaledSizeDistributionCustom,
				SizeDifference:    0.1,
				SizeRatio:         1.5,
			},
			body: `{"orders":[{"base_size":"0.5","limit_price":"10000"},{"base_size":"0.5","limit_price":"11000","post_only":true}],"quote_size":"10500","base_size":"1","num_orders":2,"min_price":"10000","max_price":"11000","price_distribution":"CUSTOM_PRICE_DISTRIBUTION","size_distribution":"CUSTOM_SIZE_DISTRIBUTION","size_diff":"0.1","size_ratio":"1.5"}`,
		},
		{name: "one order", configuration: &ScaledLimitGTCRequest{Orders: []LimitLimitGTCRequest{{BaseSize: 1, LimitPrice: 10000}}}, body: `{"orders":[{"base_size":"1","limit_price":"10000"}]}`},
		{name: "a price range", configuration: &ScaledLimitGTCRequest{BaseSize: 1, NumberOfOrders: 3, MinimumPrice: 10000, MaximumPrice: 11000}, body: `{"base_size":"1","num_orders":3,"min_price":"10000","max_price":"11000"}`},
		{name: "a price range with a flat distribution", configuration: &ScaledLimitGTCRequest{BaseSize: 1, NumberOfOrders: 3, MinimumPrice: 10000, MaximumPrice: 11000, PriceDistribution: ScaledPriceDistributionFlat}, body: `{"base_size":"1","num_orders":3,"min_price":"10000","max_price":"11000","price_distribution":"FLAT"}`},
		{name: "nothing set", configuration: &ScaledLimitGTCRequest{}, body: `{}`},
		{name: "negative quote size", configuration: &ScaledLimitGTCRequest{QuoteSize: -1}, err: errInvalidAmount},
		{name: "negative base size", configuration: &ScaledLimitGTCRequest{BaseSize: -1}, err: errInvalidAmount},
		{name: "a quote size beside a base size that is not a number", configuration: &ScaledLimitGTCRequest{QuoteSize: 10, BaseSize: math.NaN()}, err: errInvalidAmount},
		{name: "an infinite quote size beside a base size", configuration: &ScaledLimitGTCRequest{QuoteSize: math.Inf(1), BaseSize: 0.001}, err: errInvalidAmount},
		{name: "negative minimum price", configuration: &ScaledLimitGTCRequest{MinimumPrice: -1}, err: errInvalidPrice},
		{name: "a minimum price that is not a number", configuration: &ScaledLimitGTCRequest{MinimumPrice: math.NaN()}, err: errInvalidPrice},
		{name: "negative maximum price", configuration: &ScaledLimitGTCRequest{MaximumPrice: -1}, err: errInvalidPrice},
		{name: "a maximum price that is not a number", configuration: &ScaledLimitGTCRequest{MaximumPrice: math.NaN()}, err: errInvalidPrice},
		{name: "unknown price distribution", configuration: &ScaledLimitGTCRequest{PriceDistribution: "LINEAR"}, err: errInvalidScaledPriceDistribution},
		{name: "unknown size distribution", configuration: &ScaledLimitGTCRequest{SizeDistribution: "EVEN"}, err: errInvalidScaledSizeDistribution},
		{name: "an order with a negative limit price", configuration: &ScaledLimitGTCRequest{Orders: []LimitLimitGTCRequest{{BaseSize: 1, LimitPrice: 1}, {LimitPrice: -1}}}, err: errInvalidPrice},
		{name: "an order with a negative base size", configuration: &ScaledLimitGTCRequest{Orders: []LimitLimitGTCRequest{{BaseSize: 1, LimitPrice: 1}, {BaseSize: -1}}}, err: errInvalidAmount, errText: "scaled order child 1"},
		{name: "a negative size difference", configuration: &ScaledLimitGTCRequest{SizeDifference: -0.25}, body: `{"size_diff":"-0.25"}`},
		{name: "a size difference that is not a number", configuration: &ScaledLimitGTCRequest{SizeDifference: math.NaN()}, err: errInvalidAmount},
		{name: "an infinite negative size difference", configuration: &ScaledLimitGTCRequest{SizeDifference: math.Inf(-1)}, err: errInvalidAmount, errText: "-Inf"},
		{name: "a negative size ratio", configuration: &ScaledLimitGTCRequest{SizeRatio: -1.5}, body: `{"size_ratio":"-1.5"}`},
		{name: "a size ratio that is not a number", configuration: &ScaledLimitGTCRequest{SizeRatio: math.NaN()}, err: errInvalidAmount},
		{name: "an infinite size ratio", configuration: &ScaledLimitGTCRequest{SizeRatio: math.Inf(1)}, err: errInvalidAmount},
	})
}

func TestListFillsParams(t *testing.T) {
	t.Parallel()
	_, err := listFillsParams(nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "listFillsParams must reject a nil request")
	for _, tc := range []struct {
		name string
		req  *ListFillsRequest
		err  error
	}{
		{name: "a reversed window", req: &ListFillsRequest{StartSequenceTimestamp: time.Unix(2, 0), EndSequenceTimestamp: time.Unix(1, 0)}, err: common.ErrStartAfterEnd},
		{name: "an unknown sort field", req: &ListFillsRequest{SortBy: "SIZE"}, err: errInvalidFillsSortBy},
		{name: "an unknown order type", req: &ListFillsRequest{OrderTypes: []string{OrderTypeLimit, "ICEBERG"}}, err: errInvalidOrderType},
		{name: "an unknown side", req: &ListFillsRequest{OrderSide: "Buy"}, err: errInvalidOrderSide},
		{name: "an unknown product type", req: &ListFillsRequest{ProductTypes: []string{"FUTURES"}}, err: errInvalidOrderProductType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := listFillsParams(tc.req)
			assert.ErrorIsf(t, err, tc.err, "listFillsParams should refuse %s", tc.name)
		})
	}

	params, err := listFillsParams(&ListFillsRequest{
		OrderIDs:               []string{"o1", "o2"},
		TradeIDs:               []string{"t1"},
		ProductIDs:             []string{"BTC-USD", "ETH-USD"},
		StartSequenceTimestamp: time.Date(2026, 10, 19, 11, 0, 0, 0, time.FixedZone("AEDT", 11*60*60)),
		EndSequenceTimestamp:   time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC),
		Limit:                  50,
		Cursor:                 "789100",
		SortBy:                 FillsSortByTradeTime,
		AssetFilters:           []currency.Code{currency.BTC, currency.NewCode("eth")},
		OrderTypes:             []string{OrderTypeLimit, OrderTypeMarket},
		OrderSide:              OrderSideBuy,
		ProductTypes:           []string{ProductTypeSpot, "FUTURE_GROUP"},
		ProofToken:             "proof",
	})
	require.NoError(t, err, "listFillsParams must not error")
	exp := url.Values{
		"order_ids":                {"o1", "o2"},
		"trade_ids":                {"t1"},
		"product_ids":              {"BTC-USD", "ETH-USD"},
		"start_sequence_timestamp": {"2026-10-19T00:00:00Z"},
		"end_sequence_timestamp":   {"2026-10-20T00:00:00Z"},
		"limit":                    {"50"},
		"cursor":                   {"789100"},
		"sort_by":                  {"TRADE_TIME"},
		"asset_filters":            {"BTC", "ETH"},
		"order_types":              {"LIMIT", "MARKET"},
		"order_side":               {"BUY"},
		"product_types":            {"SPOT", "FUTURE_GROUP"},
		"proof_token":              {"proof"},
	}
	assert.Equal(t, exp, params, "listFillsParams should send every field, repeating list params and times in UTC")
	params, err = listFillsParams(&ListFillsRequest{})
	require.NoError(t, err, "listFillsParams must not error")
	assert.Empty(t, params, "listFillsParams should send nothing for an empty request")
}

func TestListOrdersParams(t *testing.T) {
	t.Parallel()
	_, err := listOrdersParams(nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "listOrdersParams must reject a nil request")
	for _, tc := range []struct {
		name string
		req  *ListOrdersRequest
		err  error
	}{
		{name: "a reversed window", req: &ListOrdersRequest{StartDate: time.Unix(2, 0), EndDate: time.Unix(1, 0)}, err: common.ErrStartAfterEnd},
		{name: "an unknown product type", req: &ListOrdersRequest{ProductType: "FUTURES"}, err: errInvalidOrderProductType},
		{name: "an unknown order status", req: &ListOrdersRequest{OrderStatuses: []string{OrderStatusOpen, "ACTIVE"}}, err: errInvalidOrderStatus},
		{name: "an empty order status", req: &ListOrdersRequest{OrderStatuses: []string{""}}, err: errInvalidOrderStatus},
		{name: "an unknown time in force", req: &ListOrdersRequest{TimeInForces: []string{"GTC"}}, err: errInvalidOrderTimeInForce},
		{name: "an unknown order type", req: &ListOrdersRequest{OrderTypes: []string{OrderTypeTakeProfitStopLoss}}, err: errInvalidOrderType},
		{name: "an unknown side", req: &ListOrdersRequest{OrderSide: "sell"}, err: errInvalidOrderSide},
		{name: "an unknown placement source", req: &ListOrdersRequest{OrderPlacementSource: "ADVANCED"}, err: errInvalidOrderPlacementSource},
		{name: "an unknown contract expiry type", req: &ListOrdersRequest{ContractExpiryType: "EXPIRED"}, err: errInvalidOrderContractExpiryType},
		{name: "an unknown sort field", req: &ListOrdersRequest{SortBy: FillsSortByTradeTime}, err: errInvalidOrdersSortBy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := listOrdersParams(tc.req)
			assert.ErrorIsf(t, err, tc.err, "listOrdersParams should refuse %s", tc.name)
		})
	}

	simplified := false
	params, err := listOrdersParams(&ListOrdersRequest{
		OrderIDs:                           []string{"o1", "o2"},
		ProductIDs:                         []string{"BIT-30OCT26-CDE"},
		ProductType:                        ProductTypeFuture,
		OrderStatuses:                      []string{OrderStatusOpen, OrderStatusCancelled},
		TimeInForces:                       []string{TimeInForceGoodUntilDateTime, TimeInForceImmediateOrCancel},
		OrderTypes:                         []string{OrderTypeBracket, OrderTypeScaled},
		OrderSide:                          OrderSideSell,
		StartDate:                          time.Date(2026, 10, 19, 11, 0, 0, 0, time.FixedZone("AEDT", 11*60*60)),
		EndDate:                            time.Date(2026, 10, 20, 0, 0, 0, 0, time.UTC),
		OrderPlacementSource:               OrderPlacementSourceRetailSimple,
		ContractExpiryType:                 ContractExpiryTypePerpetual,
		AssetFilters:                       []currency.Code{currency.NewCode("btc")},
		Limit:                              100,
		Cursor:                             "789100",
		SortBy:                             OrdersSortByLastFillTime,
		UseSimplifiedTotalValueCalculation: &simplified,
		ProofToken:                         "proof",
	})
	require.NoError(t, err, "listOrdersParams must not error")
	exp := url.Values{
		"order_ids":                              {"o1", "o2"},
		"product_ids":                            {"BIT-30OCT26-CDE"},
		"product_type":                           {"FUTURE"},
		"order_status":                           {"OPEN", "CANCELLED"},
		"time_in_forces":                         {"GOOD_UNTIL_DATE_TIME", "IMMEDIATE_OR_CANCEL"},
		"order_types":                            {"BRACKET", "SCALED"},
		"order_side":                             {"SELL"},
		"start_date":                             {"2026-10-19T00:00:00Z"},
		"end_date":                               {"2026-10-20T00:00:00Z"},
		"order_placement_source":                 {"RETAIL_SIMPLE"},
		"contract_expiry_type":                   {"PERPETUAL"},
		"asset_filters":                          {"BTC"},
		"limit":                                  {"100"},
		"cursor":                                 {"789100"},
		"sort_by":                                {"LAST_FILL_TIME"},
		"use_simplified_total_value_calculation": {"false"},
		"proof_token":                            {"proof"},
	}
	assert.Equal(t, exp, params, "listOrdersParams should send every field, repeating list params, times in UTC and an explicit false")
	params, err = listOrdersParams(&ListOrdersRequest{})
	require.NoError(t, err, "listOrdersParams must not error")
	assert.Empty(t, params, "listOrdersParams should send nothing for an empty request")
}

func TestAddOrderParams(t *testing.T) {
	t.Parallel()
	params := map[string][]string{}
	addOrderParams(params, "order_ids", []string{"a", "b"})
	addOrderParams(params, "trade_ids", nil)
	assert.Equal(t, map[string][]string{"order_ids": {"a", "b"}}, params, "addOrderParams should add each value and nothing for none")
}

func TestCheckOrderEnum(t *testing.T) {
	t.Parallel()
	assert.NoError(t, checkOrderEnum("", errInvalidOrderSide, orderSides), "checkOrderEnum should leave an unset value to Coinbase's default")
	assert.NoError(t, checkOrderEnum(OrderSideSell, errInvalidOrderSide, orderSides), "checkOrderEnum should accept a documented value")
	assert.ErrorIs(t, checkOrderEnum("sell", errInvalidOrderSide, orderSides), errInvalidOrderSide, "checkOrderEnum should refuse an undocumented value")
}

func TestCheckOrderEnums(t *testing.T) {
	t.Parallel()
	assert.NoError(t, checkOrderEnums(nil, errInvalidOrderStatus, orderStatuses), "checkOrderEnums should accept no values")
	assert.NoError(t, checkOrderEnums([]string{OrderStatusOpen, OrderStatusFilled}, errInvalidOrderStatus, orderStatuses), "checkOrderEnums should accept documented values")
	assert.ErrorIs(t, checkOrderEnums([]string{OrderStatusOpen, "open"}, errInvalidOrderStatus, orderStatuses), errInvalidOrderStatus, "checkOrderEnums should refuse an undocumented value")
	assert.ErrorIs(t, checkOrderEnums([]string{""}, errInvalidOrderStatus, orderStatuses), errInvalidOrderStatus, "checkOrderEnums should refuse an empty value")
}

func TestCheckOrderNumbers(t *testing.T) {
	t.Parallel()
	assert.NoError(t, checkOrderNumbers(errInvalidAmount), "checkOrderNumbers should accept no values")
	assert.NoError(t, checkOrderNumbers(errInvalidAmount, 0, 1.5), "checkOrderNumbers should accept zero and positive values")
	assert.ErrorIs(t, checkOrderNumbers(errInvalidPrice, 1, -0.5), errInvalidPrice, "checkOrderNumbers should refuse a negative value with the sentinel given")
	for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		t.Run("value "+strconv.FormatFloat(v, 'g', -1, 64), func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, checkOrderNumbers(errInvalidAmount, v), errInvalidAmount, "checkOrderNumbers should refuse %v", v)
		})
	}
}

func TestCheckPositiveNumber(t *testing.T) {
	t.Parallel()
	t.Run("the smallest positive value", func(t *testing.T) {
		t.Parallel()
		assert.NoError(t, checkPositiveNumber(errInvalidAmount, math.SmallestNonzeroFloat64), "checkPositiveNumber should accept any positive number")
	})
	for _, v := range []float64{0, -1, math.NaN(), math.Inf(1), math.Inf(-1)} {
		t.Run("value "+strconv.FormatFloat(v, 'g', -1, 64), func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, checkPositiveNumber(errInvalidPrice, v), errInvalidPrice, "checkPositiveNumber should refuse %v with the sentinel given", v)
		})
	}
}

func TestOrderDecimalParam(t *testing.T) {
	t.Parallel()
	assert.Empty(t, orderDecimalParam(0), "orderDecimalParam should leave zero unset")
	assert.Equal(t, "0.00000001", orderDecimalParam(1e-8), "orderDecimalParam should not use exponent notation")
	assert.Equal(t, "70000.44", orderDecimalParam(70000.44), "orderDecimalParam should format a price")
}

func TestOrderTimeParam(t *testing.T) {
	t.Parallel()
	assert.Empty(t, orderTimeParam(time.Time{}), "orderTimeParam should leave the zero time unset")
	assert.Equal(t, "2026-10-19T01:02:03Z", orderTimeParam(time.Date(2026, 10, 19, 12, 2, 3, 0, time.FixedZone("AEDT", 11*60*60))), "orderTimeParam should format in UTC")
}

func TestOrderDurationParam(t *testing.T) {
	t.Parallel()
	assert.Empty(t, orderDurationParam(0), "orderDurationParam should leave zero unset")
	assert.Equal(t, "300s", orderDurationParam(5*time.Minute), "orderDurationParam should format whole seconds")
	assert.Equal(t, "1.5s", orderDurationParam(1500*time.Millisecond), "orderDurationParam should format fractional seconds")
}

func TestCreateOrderResponseErr(t *testing.T) {
	t.Parallel()
	assert.NoError(t, (&CreateOrderResponse{Success: true}).Err(), "Err should not error for a created order")
	for _, tc := range []struct {
		name    string
		failure *CreateOrderFailure
		exp     string
	}{
		{name: "no failure", exp: "order not created: no reason given"},
		{
			name:    "a new order failure reason",
			failure: &CreateOrderFailure{FailureReason: "UNKNOWN_FAILURE_REASON", Message: "The order configuration was invalid", ErrorDetails: "Market orders cannot be placed with empty order sizes", PreviewFailureReason: "UNKNOWN_PREVIEW_FAILURE_REASON", NewOrderFailureReason: "UNSUPPORTED_ORDER_CONFIGURATION"},
			exp:     "order not created: UNSUPPORTED_ORDER_CONFIGURATION: The order configuration was invalid: Market orders cannot be placed with empty order sizes",
		},
		{
			name:    "the deprecated failure reason",
			failure: &CreateOrderFailure{FailureReason: "INSUFFICIENT_FUND", Message: "Insufficient balance in source account", PreviewFailureReason: "PREVIEW_INSUFFICIENT_FUND"},
			exp:     "order not created: INSUFFICIENT_FUND: Insufficient balance in source account",
		},
		{
			name:    "only a preview failure reason",
			failure: &CreateOrderFailure{NewOrderFailureReason: "UNKNOWN_FAILURE_REASON", PreviewFailureReason: "PREVIEW_INVALID_LIMIT_PRICE", Message: "Invalid limit price", ErrorDetails: "Invalid limit price"},
			exp:     "order not created: PREVIEW_INVALID_LIMIT_PRICE: Invalid limit price",
		},
		{
			name:    "only unknown reasons",
			failure: &CreateOrderFailure{FailureReason: "UNKNOWN_FAILURE_REASON", PreviewFailureReason: "UNKNOWN_PREVIEW_FAILURE_REASON", NewOrderFailureReason: "UNKNOWN_FAILURE_REASON"},
			exp:     "order not created: no reason given",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := (&CreateOrderResponse{ErrorResponse: tc.failure}).Err()
			assert.ErrorIsf(t, err, errOrderNotCreated, "Err should report an order Coinbase did not create, with %s", tc.name)
			assert.EqualErrorf(t, err, tc.exp, "Err should give Coinbase's reasons, with %s", tc.name)
		})
	}
}

func TestCancelOrdersResponseErr(t *testing.T) {
	t.Parallel()
	assert.NoError(t, (&CancelOrdersResponse{}).Err(), "Err should not error for no results")
	resp := &CancelOrdersResponse{Results: []CancelOrderResult{
		{Success: true, FailureReason: CancelFailureReasonUnknown, OrderID: "submitted"},
		{FailureReason: CancelFailureReasonUnknownOrder, OrderID: "unknown"},
		{FailureReason: CancelFailureReasonOrderFullyFilled, OrderID: "filled"},
	}}
	assert.NoError(t, (&CancelOrdersResponse{Results: resp.Results[:1]}).Err(), "Err should not error when every request was submitted")
	err := resp.Err()
	assert.ErrorIs(t, err, order.ErrOrderNotFound, "Err should report the order Coinbase does not know")
	assert.ErrorIs(t, err, errCancelOrderFailed, "Err should report the request Coinbase did not submit")
	assert.EqualError(t, err, "order not found: order \"unknown\": UNKNOWN_CANCEL_ORDER\norder cancel request not submitted: order \"filled\": ORDER_IS_FULLY_FILLED", "Err should name each failed order and its reason")
}

func TestCancelOrderResultErr(t *testing.T) {
	t.Parallel()
	assert.NoError(t, (&CancelOrderResult{Success: true, FailureReason: CancelFailureReasonUnknown}).Err(), "Err should not error for a submitted request")
	err := (&CancelOrderResult{FailureReason: CancelFailureReasonUnknownOrder, OrderID: testUnknownOrderID}).Err()
	assert.ErrorIs(t, err, order.ErrOrderNotFound, "Err should report an order Coinbase does not know")
	assert.NotErrorIs(t, err, errCancelOrderFailed, "Err should report an unknown order as missing alone")
	err = (&CancelOrderResult{FailureReason: CancelFailureReasonDuplicateRequest, OrderID: testSandboxOrderID}).Err()
	assert.ErrorIs(t, err, errCancelOrderFailed, "Err should report any other failure")
	assert.NotErrorIs(t, err, order.ErrOrderNotFound, "Err should not report a known order as missing")
}

func TestEditOrderResponseErr(t *testing.T) {
	t.Parallel()
	assert.NoError(t, (&EditOrderResponse{Success: true, Errors: []EditOrderError{}}).Err(), "Err should not error for a placed edit")
	err := (&EditOrderResponse{Errors: []EditOrderError{{EditFailureReason: "ORDER_NOT_FOUND"}}}).Err()
	assert.ErrorIs(t, err, errOrderNotEdited, "Err should report an edit Coinbase did not place")
	assert.ErrorIs(t, err, order.ErrOrderNotFound, "Err should report an order Coinbase does not know")
}

func TestEditOrderPreviewResponseErr(t *testing.T) {
	t.Parallel()
	assert.NoError(t, (&EditOrderPreviewResponse{Errors: []EditOrderError{}}).Err(), "Err should not error for an edit that would succeed")
	err := (&EditOrderPreviewResponse{Errors: []EditOrderError{{EditFailureReason: "INVALID_EDITED_PRICE"}}}).Err()
	assert.ErrorIs(t, err, errOrderEditPreviewFailed, "Err should report an edit that would fail")
	assert.NotErrorIs(t, err, order.ErrOrderNotFound, "Err should not report a known order as missing")
}

func TestEditOrderFailure(t *testing.T) {
	t.Parallel()
	err := editOrderFailure(errOrderNotEdited, []EditOrderError{
		{EditFailureReason: "INVALID_EDITED_SIZE", PreviewFailureReason: "PREVIEW_INVALID_SIZE_PRECISION"},
		{EditFailureReason: "UNKNOWN_EDIT_ORDER_FAILURE_REASON", PreviewFailureReason: "UNKNOWN_PREVIEW_FAILURE_REASON"},
	})
	assert.ErrorIs(t, err, errOrderNotEdited, "editOrderFailure should wrap the sentinel")
	assert.NotErrorIs(t, err, order.ErrOrderNotFound, "editOrderFailure should not report a known order as missing")
	assert.EqualError(t, err, "order not edited: INVALID_EDITED_SIZE, PREVIEW_INVALID_SIZE_PRECISION", "editOrderFailure should give each reason, leaving out the unknown ones")
	for _, reason := range editOrderNotFoundReasons {
		t.Run(subtestName(reason), func(t *testing.T) {
			t.Parallel()
			err := editOrderFailure(errOrderEditPreviewFailed, []EditOrderError{{EditFailureReason: reason}})
			assert.ErrorIsf(t, err, order.ErrOrderNotFound, "editOrderFailure should report %s as a missing order", reason)
			assert.ErrorIsf(t, err, errOrderEditPreviewFailed, "editOrderFailure should wrap the sentinel for %s", reason)
		})
	}
	assert.EqualError(t, editOrderFailure(errOrderNotEdited, nil), "order not edited: no reason given", "editOrderFailure should say when Coinbase gave no reason")
}

func TestPreviewOrderResponseErr(t *testing.T) {
	t.Parallel()
	assert.NoError(t, (&PreviewOrderResponse{Errors: []string{}}).Err(), "Err should not error for an order that would succeed")
	err := (&PreviewOrderResponse{Errors: []string{"PREVIEW_INSUFFICIENT_FUND", "PREVIEW_INVALID_LIMIT_PRICE"}}).Err()
	assert.ErrorIs(t, err, errOrderPreviewFailed, "Err should report an order that would fail")
	assert.EqualError(t, err, "order preview reported failures: PREVIEW_INSUFFICIENT_FUND, PREVIEW_INVALID_LIMIT_PRICE", "Err should give each reason")
}
