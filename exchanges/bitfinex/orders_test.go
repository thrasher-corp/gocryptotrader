package bitfinex

import (
	"context"
	"math"
	"net/http"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

const (
	// testOrderID and testClientOrderID identify the order the documented write examples act on
	testOrderID       uint64 = 1747566428
	testClientOrderID uint64 = 1678987199446
)

var (
	// testClientOrderIDDate is the UTC day testClientOrderID belongs to
	testClientOrderIDDate = time.Date(2023, time.March, 16, 0, 0, 0, 0, time.UTC)

	// testActiveOrder is the order the documented Retrieve Orders examples return
	testActiveOrder = OrderResponse{
		ID: 33950998275, ClientOrderID: 1573476747887, Symbol: "tETHUSD", CreatedAt: types.Time(time.UnixMilli(1573476748000)), UpdatedAt: types.Time(time.UnixMilli(1573476748000)),
		Amount: -0.5, OriginalAmount: -0.5, Type: OrderTypeLimit, Status: "ACTIVE", Price: 220, Routing: "BFX",
	}
	// testSubmittedOrder is the order the documented Submit Order and Cancel Orders (multiple) examples return
	testSubmittedOrder = OrderResponse{
		ID: testOrderID, ClientOrderID: testClientOrderID, Symbol: "tBTCUSD", CreatedAt: types.Time(time.UnixMilli(1678987199446)), UpdatedAt: types.Time(time.UnixMilli(1678987199448)),
		Amount: 0.1, OriginalAmount: 0.1, Type: ExchangeOrderTypePrefix + OrderTypeLimit, Status: "ACTIVE", Price: 10000, Routing: "API>BFX",
	}
	// testUpdatedOrder is the order the documented Update Order example returns
	testUpdatedOrder = OrderResponse{
		ID: testOrderID, ClientOrderID: testClientOrderID, Symbol: "tBTCUSD", CreatedAt: types.Time(time.UnixMilli(1678987199446)), UpdatedAt: types.Time(time.UnixMilli(1678988263843)),
		Amount: 0.25, OriginalAmount: 0.1, Type: ExchangeOrderTypePrefix + OrderTypeLimit, PreviousType: ExchangeOrderTypePrefix + OrderTypeLimit, Status: "ACTIVE", Price: 25000, Routing: "API>BFX",
	}
	// testCancelledOrder is the order the documented Cancel Order example returns
	testCancelledOrder = OrderResponse{
		ID: testOrderID, ClientOrderID: testClientOrderID, Symbol: "tBTCUSD", CreatedAt: types.Time(time.UnixMilli(1678987199446)), UpdatedAt: types.Time(time.UnixMilli(1678989283489)),
		Amount: 0.25, OriginalAmount: 0.1, Type: ExchangeOrderTypePrefix + OrderTypeLimit, PreviousType: ExchangeOrderTypePrefix + OrderTypeLimit, Status: "CANCELED", Price: 25000, Routing: "API>BFX",
	}
	// testHistoricOrder is the order the documented Orders History examples return
	testHistoricOrder = OrderResponse{
		ID: 33961681942, GroupID: 1227, ClientOrderID: 1337, Symbol: "tBTCUSD", CreatedAt: types.Time(time.UnixMilli(1573482478000)), UpdatedAt: types.Time(time.UnixMilli(1573485373000)),
		Amount: 0.001, OriginalAmount: 0.001, Type: ExchangeOrderTypePrefix + OrderTypeLimit, Status: "CANCELED", Price: 15, Routing: "API>BFX",
	}
	// testOverTheCounterOrder is the order the documented OTC Orders History example returns
	testOverTheCounterOrder = OverTheCounterOrderResponse{
		ID: 123, Symbol: "tBTCUSD", CreatedAt: types.Time(time.UnixMilli(1669126974000)), UpdatedAt: types.Time(time.UnixMilli(1670596411000)), IsInitiator: true,
		InitiatorNickname: "john-doe", CounterpartyNickname: "jane-btc", Amount: 0.025, Price: 26325, Status: "REJECTED",
	}
	// testLedgerEntry is the entry the documented Ledgers example returns
	testLedgerEntry = LedgerEntryResponse{
		ID: 2531822314, Currency: currency.USD, Wallet: "margin", Time: types.Time(time.UnixMilli(1573521810000)), Amount: 0.01644445, Description: "Settlement @ 185.79 on wallet margin",
	}
)

// liveTestOrderRequest returns an exchange limit buy on tBTCUSD priced at half the last price, so it rests on the book
// without filling
func liveTestOrderRequest(t *testing.T) *PlaceOrderRequest {
	t.Helper()
	tick, err := e.GetTicker(t.Context(), "tBTCUSD")
	require.NoError(t, err, "GetTicker must not error")
	// Bitfinex takes prices of five significant digits
	price := math.Round(tick.LastPrice/2000) * 1000
	require.Positive(t, price, "The live test order must have a price")
	return &PlaceOrderRequest{Type: ExchangeOrderTypePrefix + OrderTypeLimit, Symbol: "tBTCUSD", Amount: 0.0002, Price: price}
}

// cancelLiveTestOrderOnCleanup cancels an order the test placed once it ends, whether or not it reached its own
// cancellation; cancelling an order already cancelled fails harmlessly
func cancelLiveTestOrderOnCleanup(t *testing.T, id uint64) {
	t.Helper()
	t.Cleanup(func() {
		_, _ = e.CancelExistingOrder(context.WithoutCancel(t.Context()), &CancelExistingOrderRequest{ID: id})
	})
}

// assertBodyJSON asserts the JSON a request body marshals to
func assertBodyJSON(t *testing.T, exp string, body any) {
	t.Helper()
	encoded, err := json.Marshal(body)
	require.NoError(t, err, "Marshal must not error")
	assert.JSONEq(t, exp, string(encoded), "The body should marshal to the request Bitfinex takes")
}

// openOrderFilters holds each filter of the open orders alone, and all of them together, by the body it is sent as
var openOrderFilters = map[string]OpenOrdersRequest{
	`{"id":[1,2]}`:                      {IDs: []uint64{1, 2}},
	`{"gid":3}`:                         {GroupID: 3},
	`{"gid":4294967297}`:                {GroupID: 4294967297},
	`{"cid":4,"cid_date":"2023-03-16"}`: {ClientOrderID: 4, ClientOrderIDDate: testClientOrderIDDate},
	`{"id":[1,2],"gid":3,"cid":4,"cid_date":"2023-03-16"}`: {IDs: []uint64{1, 2}, GroupID: 3, ClientOrderID: 4, ClientOrderIDDate: testClientOrderIDDate},
}

// testFullOrder, testFullUpdate and testFullCancellation hold every field of an order, an update and a cancellation of
// several orders, and are sent as testFullOrderBody, testFullUpdateBody and testFullCancellationBody
var (
	testFullOrder = PlaceOrderRequest{
		Type:                     OrderTypeLimit,
		Symbol:                   "tBTCF0:USTF0",
		Amount:                   -0.00000001,
		Price:                    25000.5,
		Leverage:                 20,
		TrailingPrice:            10,
		AuxiliaryLimitPrice:      24999,
		OneCancelsOtherStopPrice: 26000,
		GroupID:                  7,
		ClientOrderID:            8,
		Flags:                    OrderFlagHidden | OrderFlagOneCancelsOther,
		TimeInForce:              time.Date(2020, time.January, 15, 21, 45, 23, 0, time.FixedZone("AEDT", 11*60*60)),
		Meta:                     &OrderMeta{AffiliateCode: "abc", MakeVisible: true, ProtectSelfMatch: true},
	}
	testFullUpdate = UpdateOrderRequest{
		ID:                  1,
		Amount:              -0.5,
		Price:               100,
		Delta:               0.1,
		ClientOrderID:       2,
		ClientOrderIDDate:   testClientOrderIDDate,
		GroupID:             3,
		Flags:               new(uint64(0)),
		Leverage:            5,
		TrailingPrice:       1.5,
		AuxiliaryLimitPrice: 99,
		TimeInForce:         time.Date(2020, time.June, 30, 12, 0, 0, 0, time.UTC),
		Meta:                &OrderMeta{AffiliateCode: "abc", MakeVisible: true, ProtectSelfMatch: true},
	}
	testFullCancellation = CancelOrdersRequest{
		IDs:            []uint64{1, 2},
		GroupIDs:       []uint64{3},
		ClientOrderIDs: []DatedClientOrderID{{ID: 4, Date: testClientOrderIDDate}, {ID: 5, Date: time.Date(2023, time.March, 16, 23, 30, 0, 0, time.FixedZone("UTC-1", -60*60))}},
		All:            true,
	}
)

const (
	testFullOrderBody        = `{"type":"LIMIT","symbol":"tBTCF0:USTF0","amount":"-0.00000001","price":"25000.5","lev":20,"price_trailing":"10","price_aux_limit":"24999","price_oco_stop":"26000","gid":7,"cid":8,"flags":16448,"tif":"2020-01-15 10:45:23","meta":{"aff_code":"abc","make_visible":1,"protect_selfmatch":1}}`
	testFullUpdateBody       = `{"id":1,"amount":"-0.5","price":"100","delta":"0.1","cid":2,"cid_date":"2023-03-16","gid":3,"flags":0,"lev":5,"price_trailing":"1.5","price_aux_limit":"99","tif":"2020-06-30 12:00:00","meta":{"aff_code":"abc","make_visible":1,"protect_selfmatch":1}}`
	testFullCancellationBody = `{"id":[1,2],"gid":[3],"cid":[[4,"2023-03-16"],[5,"2023-03-17"]],"all":1}`
)

// testRequestOrderTypes are the types an order can be sent as, each also after ExchangeOrderTypePrefix, by the name
// Bitfinex gives it
var testRequestOrderTypes = map[string]string{
	"LIMIT": OrderTypeLimit, "MARKET": OrderTypeMarket, "STOP": OrderTypeStop, "STOP LIMIT": OrderTypeStopLimit,
	"TRAILING STOP": OrderTypeTrailingStop, "FOK": OrderTypeFillOrKill, "IOC": OrderTypeImmediateOrCancel,
}

func TestGetOpenOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetOpenOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetOpenOrders must reject a nil request")
	_, err = e.GetOpenOrders(t.Context(), &OpenOrdersRequest{ClientOrderID: 1})
	assert.ErrorIs(t, err, errClientOrderIDDateUnset, "GetOpenOrders should refuse a client order ID without its date")

	t.Run("the account's open orders", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		req := &OpenOrdersRequest{}
		if mockTests {
			req = &OpenOrdersRequest{IDs: []uint64{33950998275}, ClientOrderID: 1573476747887, ClientOrderIDDate: time.Date(2019, time.November, 11, 0, 0, 0, 0, time.UTC)}
		}
		result, err := e.GetOpenOrders(t.Context(), req)
		require.NoError(t, err, "GetOpenOrders must not error")
		if mockTests {
			exp := []OrderResponse{testActiveOrder}
			assert.Equal(t, exp, result, "GetOpenOrders should decode every field")
		} else {
			for i := range result {
				assert.NotZero(t, result[i].ID, "GetOpenOrders should return each order's ID")
			}
		}
	})

	for body, req := range openOrderFilters {
		t.Run(body, func(t *testing.T) {
			t.Parallel()
			_, err := newRequestCheckExchange(t, http.StatusOK, `[]`, "POST /v2/auth/r/orders "+body).GetOpenOrders(t.Context(), &req)
			assert.NoError(t, err, "GetOpenOrders should not error")
		})
	}

	_, err = newUnavailableServerExchange(t).GetOpenOrders(t.Context(), &OpenOrdersRequest{})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetOpenOrders should return the request failure")
}

func TestGetOpenOrdersBySymbol(t *testing.T) {
	t.Parallel()
	_, err := e.GetOpenOrdersBySymbol(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetOpenOrdersBySymbol must reject a nil request")
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, symbol := range []string{"", "t", "fUSD", "BTCUSD"} {
		t.Run(subtestName(symbol), func(t *testing.T) {
			_, err = e.GetOpenOrdersBySymbol(t.Context(), &OpenOrdersBySymbolRequest{Symbol: symbol})
			assert.ErrorIsf(t, err, errTradingSymbolRequired, "GetOpenOrdersBySymbol should refuse symbol %q", symbol)
		})
	}
	_, err = e.GetOpenOrdersBySymbol(t.Context(), &OpenOrdersBySymbolRequest{Symbol: "tBTCUSD", ClientOrderID: 1})
	assert.ErrorIs(t, err, errClientOrderIDDateUnset, "GetOpenOrdersBySymbol should refuse a client order ID without its date")

	t.Run("the account's open orders on a pair", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		symbol := "tBTCUSD"
		if mockTests {
			symbol = "tETHUSD"
		}
		result, err := e.GetOpenOrdersBySymbol(t.Context(), &OpenOrdersBySymbolRequest{Symbol: symbol})
		require.NoError(t, err, "GetOpenOrdersBySymbol must not error")
		if mockTests {
			exp := []OrderResponse{testActiveOrder}
			assert.Equal(t, exp, result, "GetOpenOrdersBySymbol should decode every field")
		} else {
			for i := range result {
				assert.Equal(t, symbol, result[i].Symbol, "GetOpenOrdersBySymbol should return only the pair's orders")
			}
		}
	})

	for body, req := range openOrderFilters {
		t.Run(body, func(t *testing.T) {
			t.Parallel()
			_, err := newRequestCheckExchange(t, http.StatusOK, `[]`, "POST /v2/auth/r/orders/tBTCUSD "+body).
				GetOpenOrdersBySymbol(t.Context(), &OpenOrdersBySymbolRequest{Symbol: "tBTCUSD", IDs: req.IDs, GroupID: req.GroupID, ClientOrderID: req.ClientOrderID, ClientOrderIDDate: req.ClientOrderIDDate})
			assert.NoError(t, err, "GetOpenOrdersBySymbol should not error")
		})
	}

	_, err = newUnavailableServerExchange(t).GetOpenOrdersBySymbol(t.Context(), &OpenOrdersBySymbolRequest{Symbol: "tBTCUSD"})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetOpenOrdersBySymbol should return the request failure")
}

func TestPlaceOrder(t *testing.T) {
	t.Parallel()
	_, err := e.PlaceOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "PlaceOrder must reject a nil request")
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, orderType := range []string{"", "LIMITED", "limit", ExchangeOrderTypePrefix, ExchangeOrderTypePrefix + ExchangeOrderTypePrefix + OrderTypeLimit} {
		t.Run(subtestName(orderType), func(t *testing.T) {
			_, err = e.PlaceOrder(t.Context(), &PlaceOrderRequest{Type: orderType, Symbol: "tBTCUSD", Amount: 1, Price: 1})
			assert.ErrorIsf(t, err, errInvalidOrderType, "PlaceOrder should refuse order type %q", orderType)
		})
	}
	_, err = e.PlaceOrder(t.Context(), &PlaceOrderRequest{Type: OrderTypeLimit, Symbol: "fUSD", Amount: 1, Price: 1})
	assert.ErrorIs(t, err, errTradingSymbolRequired, "PlaceOrder should refuse a funding currency symbol")
	_, err = e.PlaceOrder(t.Context(), &PlaceOrderRequest{Type: OrderTypeLimit, Symbol: "tBTCUSD", Price: 1})
	assert.ErrorIs(t, err, errInvalidAmount, "PlaceOrder should refuse a zero amount")
	_, err = e.PlaceOrder(t.Context(), &PlaceOrderRequest{Type: OrderTypeLimit, Symbol: "tBTCUSD", Amount: 1, Price: -1})
	assert.ErrorIs(t, err, errInvalidPrice, "PlaceOrder should refuse a negative price")

	t.Run("an order for the account", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			result, err := e.PlaceOrder(t.Context(), &PlaceOrderRequest{Type: ExchangeOrderTypePrefix + OrderTypeLimit, Symbol: "tBTCUSD", Amount: 0.1, Price: 10000, ClientOrderID: testClientOrderID})
			require.NoError(t, err, "PlaceOrder must not error")
			exp := &Notification[[]OrderResponse]{
				Time:   types.Time(time.Unix(1678987199, 0)),
				Type:   "on-req",
				Data:   []OrderResponse{testSubmittedOrder},
				Status: NotificationStatusSuccess,
				Text:   "Submitting exchange limit buy order for 0.1 BTC.",
			}
			assert.Equal(t, exp, result, "PlaceOrder should decode every field")
		} else {
			sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
			result, err := e.PlaceOrder(t.Context(), liveTestOrderRequest(t))
			require.NoError(t, err, "PlaceOrder must not error")
			require.Len(t, result.Data, 1, "PlaceOrder must return the order placed")
			cancelLiveTestOrderOnCleanup(t, result.Data[0].ID)
			assert.Equal(t, "ACTIVE", result.Data[0].Status, "PlaceOrder should place an active order")
		}
	})

	t.Run("every field", func(t *testing.T) {
		t.Parallel()
		ex := newRequestCheckExchange(t, http.StatusOK, `[1678987199,"on-req",null,null,[],null,"SUCCESS",null]`, "POST /v2/auth/w/order/submit "+testFullOrderBody)
		_, err := ex.PlaceOrder(t.Context(), &testFullOrder)
		assert.NoError(t, err, "PlaceOrder should send every field of an order")
	})

	req := &PlaceOrderRequest{Type: OrderTypeLimit, Symbol: "tBTCUSD", Amount: 1, Price: 1}
	_, err = newResponseServerExchange(t, `null`).PlaceOrder(t.Context(), req)
	assert.ErrorIs(t, err, common.ErrNoResponse, "PlaceOrder should error for a null response")
	_, err = newUnavailableServerExchange(t).PlaceOrder(t.Context(), req)
	assert.ErrorIs(t, err, request.ErrBadStatus, "PlaceOrder should return the request failure")
}

func TestUpdateOrder(t *testing.T) {
	t.Parallel()
	_, err := e.UpdateOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "UpdateOrder must reject a nil request")
	_, err = e.UpdateOrder(t.Context(), &UpdateOrderRequest{Price: 1})
	assert.ErrorIs(t, err, errOrderIDRequired, "UpdateOrder should refuse a request without an order ID")
	_, err = e.UpdateOrder(t.Context(), &UpdateOrderRequest{ID: 1, Price: -1})
	assert.ErrorIs(t, err, errInvalidPrice, "UpdateOrder should refuse a negative price")

	t.Run("an order updated", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("The recorded order is not the account's, so Bitfinex would refuse to update it")
		}
		result, err := e.UpdateOrder(t.Context(), &UpdateOrderRequest{ID: testOrderID, Amount: 0.25, Price: 25000})
		require.NoError(t, err, "UpdateOrder must not error")
		exp := &Notification[OrderResponse]{
			Time:   types.Time(time.UnixMilli(1678988263842)),
			Type:   "ou-req",
			Data:   testUpdatedOrder,
			Status: NotificationStatusSuccess,
			Text:   "Submitting update to exchange limit buy order for 0.1 BTC.",
		}
		assert.Equal(t, exp, result, "UpdateOrder should decode every field")
	})
	t.Run("an order Bitfinex does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex := e
		if mockTests {
			ex = newRequestCheckExchange(t, http.StatusInternalServerError, unknownOrderRefusal, `POST /v2/auth/w/order/update {"id":4503599627370496,"price":"25000"}`)
		}
		_, err := ex.UpdateOrder(t.Context(), &UpdateOrderRequest{ID: liveForeignID, Price: 25000})
		requireRefusedAsUnknownOrder(t, err, "UpdateOrder")
	})

	t.Run("every field", func(t *testing.T) {
		t.Parallel()
		ex := newRequestCheckExchange(t, http.StatusOK, `[1678988263842,"ou-req",null,null,[1],null,"SUCCESS",null]`, "POST /v2/auth/w/order/update "+testFullUpdateBody)
		_, err := ex.UpdateOrder(t.Context(), &testFullUpdate)
		assert.NoError(t, err, "UpdateOrder should send every field of an update")
	})

	_, err = newResponseServerExchange(t, `null`).UpdateOrder(t.Context(), &UpdateOrderRequest{ID: 1})
	assert.ErrorIs(t, err, common.ErrNoResponse, "UpdateOrder should error for a null response")
	_, err = newUnavailableServerExchange(t).UpdateOrder(t.Context(), &UpdateOrderRequest{ID: 1})
	assert.ErrorIs(t, err, request.ErrBadStatus, "UpdateOrder should return the request failure")
}

func TestCancelExistingOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CancelExistingOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CancelExistingOrder must reject a nil request")
	_, err = e.CancelExistingOrder(t.Context(), &CancelExistingOrderRequest{ClientOrderIDDate: testClientOrderIDDate})
	assert.ErrorIs(t, err, errOrderIDRequired, "CancelExistingOrder should refuse a request without an order ID or client order ID")
	_, err = e.CancelExistingOrder(t.Context(), &CancelExistingOrderRequest{ClientOrderID: 1})
	assert.ErrorIs(t, err, errClientOrderIDDateUnset, "CancelExistingOrder should refuse a client order ID without its date")

	t.Run("orders cancelled", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("The recorded order is not the account's, so Bitfinex would refuse to cancel it")
		}
		exp := &Notification[OrderResponse]{
			Time:   types.Time(time.UnixMilli(1678989283488)),
			Type:   "oc-req",
			Data:   testCancelledOrder,
			Status: NotificationStatusSuccess,
			Text:   "Submitted for cancellation; waiting for confirmation (ID: 1747566428).",
		}
		// The cases share e in order, so each also checks that a call keeps nothing from the last
		for _, tc := range []struct {
			name string
			req  *CancelExistingOrderRequest
		}{
			{"order ID", &CancelExistingOrderRequest{ID: testOrderID}},
			{"client order ID", &CancelExistingOrderRequest{ClientOrderID: testClientOrderID, ClientOrderIDDate: testClientOrderIDDate}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				result, err := e.CancelExistingOrder(t.Context(), tc.req)
				require.NoErrorf(t, err, "CancelExistingOrder must not error for %+v", tc.req)
				assert.Equalf(t, exp, result, "CancelExistingOrder should decode every field for %+v", tc.req)
			})
		}
	})
	t.Run("an order Bitfinex does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex := e
		if mockTests {
			ex = newRequestCheckExchange(t, http.StatusInternalServerError, unknownOrderRefusal, `POST /v2/auth/w/order/cancel {"id":4503599627370496}`)
		}
		_, err := ex.CancelExistingOrder(t.Context(), &CancelExistingOrderRequest{ID: liveForeignID})
		requireRefusedAsUnknownOrder(t, err, "CancelExistingOrder")
	})

	_, err = newResponseServerExchange(t, `null`).CancelExistingOrder(t.Context(), &CancelExistingOrderRequest{ID: 1})
	assert.ErrorIs(t, err, common.ErrNoResponse, "CancelExistingOrder should error for a null response")
	_, err = newUnavailableServerExchange(t).CancelExistingOrder(t.Context(), &CancelExistingOrderRequest{ID: 1})
	assert.ErrorIs(t, err, request.ErrBadStatus, "CancelExistingOrder should return the request failure")
}

func TestCancelOrders(t *testing.T) {
	t.Parallel()
	_, err := e.CancelOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CancelOrders must reject a nil request")
	_, err = e.CancelOrders(t.Context(), &CancelOrdersRequest{})
	assert.ErrorIs(t, err, errOrdersToCancelRequired, "CancelOrders should refuse a request selecting no orders")
	_, err = e.CancelOrders(t.Context(), &CancelOrdersRequest{ClientOrderIDs: []DatedClientOrderID{{ID: 1, Date: testClientOrderIDDate}, {ID: 2}}})
	assert.ErrorIs(t, err, errClientOrderIDDateUnset, "CancelOrders should refuse a client order ID without its date")

	t.Run("orders cancelled", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("The recorded orders are not the account's, so Bitfinex would refuse to cancel them")
		}
		result, err := e.CancelOrders(t.Context(), &CancelOrdersRequest{IDs: []uint64{testOrderID}, ClientOrderIDs: []DatedClientOrderID{{ID: testClientOrderID, Date: testClientOrderIDDate}}})
		require.NoError(t, err, "CancelOrders must not error")
		exp := &Notification[[]OrderResponse]{
			Time:   types.Time(time.UnixMilli(1568711312683)),
			Type:   "oc_multi-req",
			Data:   []OrderResponse{testSubmittedOrder},
			Status: NotificationStatusSuccess,
			Text:   "Submitting 2 order cancellations.",
		}
		assert.Equal(t, exp, result, "CancelOrders should decode every field")
	})
	t.Run("orders Bitfinex does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex := e
		if mockTests {
			ex = newRequestCheckExchange(t, http.StatusOK, noOrdersCancelled, `POST /v2/auth/w/order/cancel/multi {"id":[4503599627370496,4503599627370497]}`)
		}
		result, err := ex.CancelOrders(t.Context(), &CancelOrdersRequest{IDs: []uint64{liveForeignID, liveForeignID + 1}})
		require.NoError(t, err, "CancelOrders must not error for orders Bitfinex does not know")
		assert.Equal(t, "oc_multi-req", result.Type, "CancelOrders should return its request's notification")
		assert.Equal(t, NotificationStatusSuccess, result.Status, "CancelOrders should succeed for orders Bitfinex does not know")
		assert.Empty(t, result.Data, "CancelOrders should cancel neither order Bitfinex does not know")
	})

	t.Run("every field", func(t *testing.T) {
		t.Parallel()
		ex := newRequestCheckExchange(t, http.StatusOK, noOrdersCancelled, "POST /v2/auth/w/order/cancel/multi "+testFullCancellationBody)
		_, err := ex.CancelOrders(t.Context(), &testFullCancellation)
		assert.NoError(t, err, "CancelOrders should send every field of a cancellation")
	})

	_, err = newResponseServerExchange(t, `null`).CancelOrders(t.Context(), &CancelOrdersRequest{All: true})
	assert.ErrorIs(t, err, common.ErrNoResponse, "CancelOrders should error for a null response")
	_, err = newUnavailableServerExchange(t).CancelOrders(t.Context(), &CancelOrdersRequest{All: true})
	assert.ErrorIs(t, err, request.ErrBadStatus, "CancelOrders should return the request failure")
}

func TestOrderMultiOp(t *testing.T) {
	t.Parallel()
	const accepted = `[1569347312984,"ox_multi-req",null,null,[],null,"SUCCESS","Submitting order operations."]`
	_, err := e.OrderMultiOp(t.Context(), nil)
	require.ErrorIs(t, err, errOrderOperationsRequired, "OrderMultiOp must refuse no operations")
	ops := make([]OrderOperation, maxOrderOperations+1)
	for i := range ops {
		ops[i] = &CancelExistingOrderRequest{ID: uint64(i) + 1}
	}
	_, err = e.OrderMultiOp(t.Context(), ops)
	assert.ErrorIs(t, err, errTooManyOrderOperations, "OrderMultiOp should refuse more operations than Bitfinex takes")
	// newOperations returns n operations of every kind, their IDs out of order and the second to last repeating the
	// one before it, and the operations as the request carries them
	newOperations := func(n int) ([]OrderOperation, [][2]any) {
		batch, sent := make([]OrderOperation, n), make([][2]any, n)
		for i := range batch {
			id := 1000 + uint64(i*7%n)
			switch i % 4 {
			case 0:
				batch[i] = &PlaceOrderRequest{Type: OrderTypeLimit, Symbol: "tBTCUSD", Amount: 1, Price: 1, ClientOrderID: id}
				sent[i] = [2]any{"on", map[string]any{"type": "LIMIT", "symbol": "tBTCUSD", "amount": "1", "price": "1", "cid": id}}
			case 1:
				batch[i], sent[i] = &UpdateOrderRequest{ID: id, Price: 1}, [2]any{"ou", map[string]any{"id": id, "price": "1"}}
			case 2:
				batch[i], sent[i] = &CancelExistingOrderRequest{ID: id}, [2]any{"oc", map[string]any{"id": id}}
			default:
				batch[i], sent[i] = &CancelOrdersRequest{IDs: []uint64{id}}, [2]any{"oc_multi", map[string]any{"id": []uint64{id}}}
			}
		}
		batch[n-2], sent[n-2] = batch[n-3], sent[n-3]
		return batch, sent
	}
	for _, tc := range []struct {
		name       string
		operations int
	}{
		{"74 operations are sent in one request", 74},
		{"75 operations, the most Bitfinex takes, are sent in one request", 75},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, bodies := newRequestBodyExchange(t, "/v2/auth/w/order/multi", accepted)
			batch, sent := newOperations(tc.operations)
			_, err := ex.OrderMultiOp(t.Context(), batch)
			require.NoErrorf(t, err, "OrderMultiOp must send %d operations", tc.operations)
			exp, err := json.Marshal(map[string]any{"ops": sent})
			require.NoError(t, err, "Marshal must encode the operations sent")
			assert.JSONEqf(t, string(exp), requestBody(t, bodies), "OrderMultiOp should send all %d operations, in order, in one request", tc.operations)
		})
	}
	for _, operations := range []int{76, 150} {
		t.Run(strconv.Itoa(operations)+" operations are refused without a request", func(t *testing.T) {
			t.Parallel()
			ex, bodies := newRequestBodyExchange(t, "/v2/auth/w/order/multi", accepted)
			batch, _ := newOperations(operations)
			_, err := ex.OrderMultiOp(t.Context(), batch)
			assert.ErrorIsf(t, err, errTooManyOrderOperations, "OrderMultiOp should refuse %d operations", operations)
			assert.Empty(t, bodies, "OrderMultiOp should send no request for operations it refuses")
		})
	}
	t.Run("76 operations are refused for their number before any is checked", func(t *testing.T) {
		t.Parallel()
		ex, bodies := newRequestBodyExchange(t, "/v2/auth/w/order/multi", accepted)
		batch, _ := newOperations(76)
		batch[0] = nil
		_, err := ex.OrderMultiOp(t.Context(), batch)
		assert.ErrorIs(t, err, errTooManyOrderOperations, "OrderMultiOp should refuse too many operations before checking each one")
		assert.Empty(t, bodies, "OrderMultiOp should send no request for operations it refuses")
	})
	// The cases share unsent in order, so each also checks that a call keeps nothing from the last
	unsent := newRefusingTestExchange(t)
	for _, tc := range []struct {
		name string
		op   OrderOperation
	}{
		{"nil OrderOperation", nil},
		{"nil PlaceOrderRequest", (*PlaceOrderRequest)(nil)},
		{"nil UpdateOrderRequest", (*UpdateOrderRequest)(nil)},
		{"nil CancelExistingOrderRequest", (*CancelExistingOrderRequest)(nil)},
		{"nil CancelOrdersRequest", (*CancelOrdersRequest)(nil)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := unsent.OrderMultiOp(t.Context(), []OrderOperation{&CancelExistingOrderRequest{ID: 1}, tc.op})
			assert.ErrorIsf(t, err, common.ErrNilPointer, "OrderMultiOp should refuse a nil %T operation, sending nothing", tc.op)
		})
	}
	// The cases share unsent in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		name string
		op   OrderOperation
		err  error
	}{
		{"PlaceOrderRequest without an amount", &PlaceOrderRequest{Type: OrderTypeLimit, Symbol: "tBTCUSD", Price: 1}, errInvalidAmount},
		{"UpdateOrderRequest without an ID", &UpdateOrderRequest{Price: 1}, errOrderIDRequired},
		{"CancelExistingOrderRequest without an ID", &CancelExistingOrderRequest{}, errOrderIDRequired},
		{"CancelOrdersRequest selecting no orders", &CancelOrdersRequest{}, errOrdersToCancelRequired},
	} {
		for name, ops := range map[string][]OrderOperation{tc.name: {tc.op}, tc.name + ", after a valid operation": {&CancelExistingOrderRequest{ID: 1}, tc.op}} {
			t.Run(name, func(t *testing.T) {
				_, err := unsent.OrderMultiOp(t.Context(), ops)
				assert.ErrorIsf(t, err, tc.err, "OrderMultiOp should return the validation error of a %T, sending nothing", tc.op)
			})
		}
	}

	t.Run("every field of each operation", func(t *testing.T) {
		t.Parallel()
		ex := newRequestCheckExchange(t, http.StatusOK, accepted,
			`POST /v2/auth/w/order/multi {"ops":[["on",`+testFullOrderBody+`],["ou",`+testFullUpdateBody+`],["oc",{"id":1,"cid":2,"cid_date":"2023-03-16"}],["oc_multi",`+testFullCancellationBody+`]]}`)
		_, err := ex.OrderMultiOp(t.Context(), []OrderOperation{&testFullOrder, &testFullUpdate, &CancelExistingOrderRequest{ID: 1, ClientOrderID: 2, ClientOrderIDDate: testClientOrderIDDate}, &testFullCancellation})
		assert.NoError(t, err, "OrderMultiOp should send every field of each operation")
	})
	t.Run("orders on two markets, each in a group of its own", func(t *testing.T) {
		t.Parallel()
		ex := newRequestCheckExchange(t, http.StatusOK, accepted,
			`POST /v2/auth/w/order/multi {"ops":[["on",{"type":"LIMIT","symbol":"tBTCUSD","amount":"0.1","price":"65000","gid":12}],["on",{"type":"STOP","symbol":"tETHUSD","amount":"-1","price":"3000","gid":43}]]}`)
		_, err := ex.OrderMultiOp(t.Context(), []OrderOperation{
			&PlaceOrderRequest{Type: OrderTypeLimit, Symbol: "tBTCUSD", Amount: 0.1, Price: 65000, GroupID: 12},
			&PlaceOrderRequest{Type: OrderTypeStop, Symbol: "tETHUSD", Amount: -1, Price: 3000, GroupID: 43},
		})
		assert.NoError(t, err, "OrderMultiOp should send each order with its own type, market and group")
	})
	t.Run("operations carried out", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("The recorded orders are not the account's, so Bitfinex would refuse to update or cancel them")
		}
		result, err := e.OrderMultiOp(t.Context(), []OrderOperation{
			&PlaceOrderRequest{Type: OrderTypeLimit, Symbol: "tBTCUSD", Amount: 0.001, Price: 15, ClientOrderID: 1569347312970, Flags: OrderFlagPostOnly},
			&PlaceOrderRequest{Type: OrderTypeLimit, Symbol: "tBTCUSD", Amount: 0.001, Price: 15, ClientOrderID: 1569347312977},
			&UpdateOrderRequest{ID: testOrderID, Amount: 0.25, Price: 25000},
			&CancelExistingOrderRequest{ID: testOrderID},
			&CancelOrdersRequest{IDs: []uint64{testOrderID}},
		})
		require.NoError(t, err, "OrderMultiOp must not error")
		exp := &Notification[[]Notification[OrderOperationOrdersResponse]]{
			Time: types.Time(time.UnixMilli(1569347312984)),
			Type: "ox_multi-req",
			Data: []Notification[OrderOperationOrdersResponse]{
				{
					Time: types.Time(time.UnixMilli(1569347312977)),
					Type: "on-req",
					Data: OrderOperationOrdersResponse{Orders: []OrderResponse{{
						ID: 31492970019, ClientOrderID: 1569347312970, Symbol: "tBTCUSD", CreatedAt: types.Time(time.UnixMilli(1569347312971)), UpdatedAt: types.Time(time.UnixMilli(1569347312971)),
						Amount: 0.001, OriginalAmount: 0.001, Type: OrderTypeLimit, Flags: OrderFlagPostOnly, Status: "ACTIVE", Price: 15, Routing: "API>BFX", Meta: json.RawMessage(`{"$F7":1}`),
					}}},
					Status: NotificationStatusSuccess,
					Text:   "Submitting 1 orders.",
				},
				{
					Time: types.Time(time.UnixMilli(1569347312984)),
					Type: "on-req",
					Data: OrderOperationOrdersResponse{Orders: []OrderResponse{{
						ID: 31492970020, ClientOrderID: 1569347312977, Symbol: "tBTCUSD", CreatedAt: types.Time(time.UnixMilli(1569347312978)), UpdatedAt: types.Time(time.UnixMilli(1569347312978)),
						Amount: 0.001, OriginalAmount: 0.001, Type: OrderTypeLimit, Status: "ACTIVE", Price: 15, Routing: "API>BFX",
					}}},
					Status: NotificationStatusSuccess,
					Text:   "Submitting 1 orders.",
				},
				{
					Time:   types.Time(time.UnixMilli(1678988263842)),
					Type:   "ou-req",
					Data:   OrderOperationOrdersResponse{Orders: []OrderResponse{testUpdatedOrder}},
					Status: NotificationStatusSuccess,
					Text:   "Submitting update to exchange limit buy order for 0.1 BTC.",
				},
				{
					Time:   types.Time(time.UnixMilli(1678989283488)),
					Type:   "oc-req",
					Data:   OrderOperationOrdersResponse{Orders: []OrderResponse{testCancelledOrder}},
					Status: NotificationStatusSuccess,
					Text:   "Submitted for cancellation; waiting for confirmation (ID: 1747566428).",
				},
				{
					Time:   types.Time(time.UnixMilli(1568711312683)),
					Type:   "oc_multi-req",
					Data:   OrderOperationOrdersResponse{Orders: []OrderResponse{testSubmittedOrder}},
					Status: NotificationStatusSuccess,
					Text:   "Submitting 2 order cancellations.",
				},
			},
			Status: NotificationStatusSuccess,
			Text:   "Submitting 5 order operations.",
		}
		assert.Equal(t, exp, result, "OrderMultiOp should decode every operation's notification")
	})
	t.Run("an order submitted", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("Replaying the mock, the recorded operations' case checks the orders submitted")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		submitted, err := e.OrderMultiOp(t.Context(), []OrderOperation{liveTestOrderRequest(t)})
		require.NoError(t, err, "OrderMultiOp must not error submitting an order")
		require.Len(t, submitted.Data, 1, "OrderMultiOp must return the submission's notification")
		require.NoError(t, submitted.Data[0].Err(), "OrderMultiOp's submission must succeed")
		require.Len(t, submitted.Data[0].Data.Orders, 1, "OrderMultiOp must return the order submitted")
		cancelLiveTestOrderOnCleanup(t, submitted.Data[0].Data.Orders[0].ID)
	})
	// Bitfinex documents a status for each operation's notification, so each operation is expected to be refused in a
	// reply that succeeds, which is not verified live
	t.Run("orders Bitfinex does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex := e
		if mockTests {
			ex = newRequestCheckExchange(t, http.StatusOK, `[1569347312984,"ox_multi-req",null,null,[[1569347312984,"ou-req",null,null,[],null,"ERROR","Order not found."],[1569347312984,"oc-req",null,null,[],null,"ERROR","Order not found."]],null,"SUCCESS",null]`,
				`POST /v2/auth/w/order/multi {"ops":[["ou",{"id":4503599627370496,"price":"25000"}],["oc",{"id":4503599627370496}]]}`,
			)
		}
		result, err := ex.OrderMultiOp(t.Context(), []OrderOperation{&UpdateOrderRequest{ID: liveForeignID, Price: 25000}, &CancelExistingOrderRequest{ID: liveForeignID}})
		require.NoError(t, err, "OrderMultiOp must not error, as each operation reports its own outcome")
		assert.Equal(t, "ox_multi-req", result.Type, "OrderMultiOp should return its request's notification")
		assert.Equal(t, NotificationStatusSuccess, result.Status, "OrderMultiOp should succeed, as each operation reports its own outcome")
		require.Len(t, result.Data, 2, "OrderMultiOp must return each operation's notification")
		assert.Equal(t, "ou-req", result.Data[0].Type, "OrderMultiOp's first notification should answer the update")
		assert.Equal(t, "oc-req", result.Data[1].Type, "OrderMultiOp's second notification should answer the cancellation")
		requireRefusedAsUnknownOrder(t, result.Data[0].Err(), "OrderMultiOp's update")
		requireRefusedAsUnknownOrder(t, result.Data[1].Err(), "OrderMultiOp's cancellation")
		if mockTests {
			assert.Empty(t, result.Data[0].Data.Orders, "OrderMultiOp's refused update should name no order")
			assert.Empty(t, result.Data[1].Data.Orders, "OrderMultiOp's refused cancellation should name no order")
		}
	})

	ops = []OrderOperation{&CancelExistingOrderRequest{ID: 1}}
	_, err = newResponseServerExchange(t, `null`).OrderMultiOp(t.Context(), ops)
	assert.ErrorIs(t, err, common.ErrNoResponse, "OrderMultiOp should error for a null response")
	_, err = newUnavailableServerExchange(t).OrderMultiOp(t.Context(), ops)
	assert.ErrorIs(t, err, request.ErrBadStatus, "OrderMultiOp should return the request failure")
}

func TestGetOrdersHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrdersHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetOrdersHistory must reject a nil request")
	_, err = e.GetOrdersHistory(t.Context(), &OrdersHistoryRequest{Start: time.UnixMilli(1573486000000), End: time.UnixMilli(1573482000000)})
	assert.ErrorIs(t, err, common.ErrStartAfterEnd, "GetOrdersHistory should refuse a reversed window")

	t.Run("the account's order history", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		req := &OrdersHistoryRequest{Start: time.Now().AddDate(0, 0, -14), End: time.Now()}
		if mockTests {
			req = &OrdersHistoryRequest{Start: time.UnixMilli(1573482000000), End: time.UnixMilli(1573486000000), Limit: 25, IDs: []uint64{33961681942}}
		}
		result, err := e.GetOrdersHistory(t.Context(), req)
		require.NoError(t, err, "GetOrdersHistory must not error")
		if mockTests {
			exp := []OrderResponse{testHistoricOrder}
			assert.Equal(t, exp, result, "GetOrdersHistory should decode every field")
		} else {
			for i := range result {
				assert.NotZero(t, result[i].ID, "GetOrdersHistory should return each order's ID")
			}
		}
	})

	_, err = newUnavailableServerExchange(t).GetOrdersHistory(t.Context(), &OrdersHistoryRequest{})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetOrdersHistory should return the request failure")
}

func TestGetOrdersHistoryBySymbol(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrdersHistoryBySymbol(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetOrdersHistoryBySymbol must reject a nil request")
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, symbol := range []string{"", "t", "fUSD", "BTCUSD"} {
		t.Run(subtestName(symbol), func(t *testing.T) {
			_, err = e.GetOrdersHistoryBySymbol(t.Context(), &OrdersHistoryBySymbolRequest{Symbol: symbol})
			assert.ErrorIsf(t, err, errTradingSymbolRequired, "GetOrdersHistoryBySymbol should refuse symbol %q", symbol)
		})
	}
	_, err = e.GetOrdersHistoryBySymbol(t.Context(), &OrdersHistoryBySymbolRequest{Symbol: "tBTCUSD", Start: time.UnixMilli(1573486000000), End: time.UnixMilli(1573482000000)})
	assert.ErrorIs(t, err, common.ErrStartAfterEnd, "GetOrdersHistoryBySymbol should refuse a reversed window")

	t.Run("the account's order history on a pair", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		req := &OrdersHistoryBySymbolRequest{Symbol: "tBTCUSD", Start: time.Now().AddDate(0, 0, -14), End: time.Now()}
		if mockTests {
			req = &OrdersHistoryBySymbolRequest{Symbol: "tBTCUSD", Limit: 25}
		}
		result, err := e.GetOrdersHistoryBySymbol(t.Context(), req)
		require.NoError(t, err, "GetOrdersHistoryBySymbol must not error")
		if mockTests {
			exp := []OrderResponse{testHistoricOrder}
			assert.Equal(t, exp, result, "GetOrdersHistoryBySymbol should decode every field")
		} else {
			for i := range result {
				assert.Equal(t, req.Symbol, result[i].Symbol, "GetOrdersHistoryBySymbol should return only the pair's orders")
			}
		}
	})

	for body, req := range map[string]*OrdersHistoryBySymbolRequest{
		`{"id":[1,2]}`: {Symbol: "tBTCUSD", IDs: []uint64{1, 2}},
		`{"start":1573482000000,"end":1573486000000,"limit":25,"id":[1,2]}`: {Symbol: "tBTCUSD", Start: time.UnixMilli(1573482000000), End: time.UnixMilli(1573486000000), Limit: 25, IDs: []uint64{1, 2}},
	} {
		t.Run("orders by ID, sending "+body, func(t *testing.T) {
			t.Parallel()
			_, err := newRequestCheckExchange(t, http.StatusOK, `[]`, "POST /v2/auth/r/orders/tBTCUSD/hist "+body).GetOrdersHistoryBySymbol(t.Context(), req)
			assert.NoError(t, err, "GetOrdersHistoryBySymbol should not error for orders by ID")
		})
	}

	_, err = newUnavailableServerExchange(t).GetOrdersHistoryBySymbol(t.Context(), &OrdersHistoryBySymbolRequest{Symbol: "tBTCUSD"})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetOrdersHistoryBySymbol should return the request failure")
}

func TestGetOrderTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrderTrades(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetOrderTrades must reject a nil request")
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, symbol := range []string{"", "t", "fUSD", "BTCUSD"} {
		t.Run(subtestName(symbol), func(t *testing.T) {
			_, err = e.GetOrderTrades(t.Context(), &OrderTradesRequest{Symbol: symbol, OrderID: 1})
			assert.ErrorIsf(t, err, errTradingSymbolRequired, "GetOrderTrades should refuse symbol %q", symbol)
		})
	}
	_, err = e.GetOrderTrades(t.Context(), &OrderTradesRequest{Symbol: "tBTCUSD"})
	assert.ErrorIs(t, err, errOrderIDRequired, "GetOrderTrades should refuse a request without an order ID")

	t.Run("the trades of an order of the account's", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		req := &OrderTradesRequest{Symbol: "tETHUSD", OrderID: 33963608932}
		if !mockTests {
			trades, err := e.GetAccountTrades(t.Context(), &AccountTradesRequest{Limit: 1})
			require.NoError(t, err, "GetAccountTrades must not error")
			if len(trades) == 0 {
				t.Skip("The account has no trades whose order's trades could be returned")
			}
			req = &OrderTradesRequest{Symbol: trades[0].Symbol, OrderID: trades[0].OrderID}
		}
		result, err := e.GetOrderTrades(t.Context(), req)
		require.NoError(t, err, "GetOrderTrades must not error")
		if mockTests {
			exp := []AccountTradeResponse{{
				ID: 399251013, Symbol: "tETHUSD", ExecutedAt: types.Time(time.UnixMilli(1573485493000)), OrderID: 33963608932, ExecutedAmount: 0.26334268, ExecutedPrice: 187.37,
				OrderType: ExchangeOrderTypePrefix + OrderTypeMarket, Maker: -1, Fee: -0.09868591, FeeCurrency: currency.USD, ClientOrderID: 1234,
			}}
			assert.Equal(t, exp, result, "GetOrderTrades should decode every field")
		} else {
			for i := range result {
				assert.Equal(t, req.OrderID, result[i].OrderID, "GetOrderTrades should return only the order's trades")
			}
		}
	})

	_, err = newUnavailableServerExchange(t).GetOrderTrades(t.Context(), &OrderTradesRequest{Symbol: "tBTCUSD", OrderID: 1})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetOrderTrades should return the request failure")
}

func TestGetAccountTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetAccountTrades(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetAccountTrades must reject a nil request")
	_, err = e.GetAccountTrades(t.Context(), &AccountTradesRequest{Start: time.UnixMilli(1574970000000), End: time.UnixMilli(1574960000000)})
	assert.ErrorIs(t, err, common.ErrStartAfterEnd, "GetAccountTrades should refuse a reversed window")
	_, err = e.GetAccountTrades(t.Context(), &AccountTradesRequest{Sort: 2})
	assert.ErrorIs(t, err, errInvalidSort, "GetAccountTrades should refuse an invalid sort")

	t.Run("the account's trades", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		req := &AccountTradesRequest{End: time.Now(), Limit: 25}
		if mockTests {
			req = &AccountTradesRequest{Start: time.UnixMilli(1574960000000), End: time.UnixMilli(1574970000000), Limit: 25, Sort: -1}
		}
		result, err := e.GetAccountTrades(t.Context(), req)
		require.NoError(t, err, "GetAccountTrades must not error")
		if mockTests {
			exp := []AccountTradeResponse{{
				ID: 402088407, Symbol: "tETHUST", ExecutedAt: types.Time(time.UnixMilli(1574963975602)), OrderID: 34938060782, ExecutedAmount: -0.2, ExecutedPrice: 153.57,
				OrderType: OrderTypeMarket, Maker: -1, Fee: -0.061668, FeeCurrency: currency.USD, ClientOrderID: 1234,
			}}
			assert.Equal(t, exp, result, "GetAccountTrades should decode every field")
		} else {
			for i := range result {
				assert.NotZero(t, result[i].OrderID, "GetAccountTrades should return each trade's order")
			}
		}
	})

	_, err = newUnavailableServerExchange(t).GetAccountTrades(t.Context(), &AccountTradesRequest{})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetAccountTrades should return the request failure")
}

func TestGetAccountTradesBySymbol(t *testing.T) {
	t.Parallel()
	_, err := e.GetAccountTradesBySymbol(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetAccountTradesBySymbol must reject a nil request")
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, symbol := range []string{"", "t", "fUSD", "BTCUSD"} {
		t.Run(subtestName(symbol), func(t *testing.T) {
			_, err = e.GetAccountTradesBySymbol(t.Context(), &AccountTradesBySymbolRequest{Symbol: symbol})
			assert.ErrorIsf(t, err, errTradingSymbolRequired, "GetAccountTradesBySymbol should refuse symbol %q", symbol)
		})
	}
	_, err = e.GetAccountTradesBySymbol(t.Context(), &AccountTradesBySymbolRequest{Symbol: "tBTCUSD", Start: time.UnixMilli(1574970000000), End: time.UnixMilli(1574960000000)})
	assert.ErrorIs(t, err, common.ErrStartAfterEnd, "GetAccountTradesBySymbol should refuse a reversed window")
	_, err = e.GetAccountTradesBySymbol(t.Context(), &AccountTradesBySymbolRequest{Symbol: "tBTCUSD", Sort: -2})
	assert.ErrorIs(t, err, errInvalidSort, "GetAccountTradesBySymbol should refuse an invalid sort")

	t.Run("the account's trades on a pair", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		req := &AccountTradesBySymbolRequest{Symbol: "tBTCUSD", End: time.Now(), Limit: 25}
		if mockTests {
			req = &AccountTradesBySymbolRequest{Symbol: "tETHUST", Sort: 1}
		}
		result, err := e.GetAccountTradesBySymbol(t.Context(), req)
		require.NoError(t, err, "GetAccountTradesBySymbol must not error")
		if mockTests {
			exp := []AccountTradeResponse{{
				ID: 402088407, Symbol: "tETHUST", ExecutedAt: types.Time(time.UnixMilli(1574963975602)), OrderID: 34938060782, ExecutedAmount: -0.2, ExecutedPrice: 153.57,
				OrderType: OrderTypeMarket, Maker: -1, Fee: -0.061668, FeeCurrency: currency.USD, ClientOrderID: 1234,
			}}
			assert.Equal(t, exp, result, "GetAccountTradesBySymbol should decode every field")
		} else {
			for i := range result {
				assert.Equal(t, req.Symbol, result[i].Symbol, "GetAccountTradesBySymbol should return only the pair's trades")
			}
		}
	})

	t.Run("a window, limit and sort", func(t *testing.T) {
		t.Parallel()
		_, err := newRequestCheckExchange(t, http.StatusOK, `[]`, `POST /v2/auth/r/trades/tBTCUSD/hist {"start":1,"end":2,"limit":3,"sort":-1}`).
			GetAccountTradesBySymbol(t.Context(), &AccountTradesBySymbolRequest{Symbol: "tBTCUSD", Start: time.UnixMilli(1), End: time.UnixMilli(2), Limit: 3, Sort: -1})
		assert.NoError(t, err, "GetAccountTradesBySymbol should not error for a window, limit and sort")
	})

	_, err = newUnavailableServerExchange(t).GetAccountTradesBySymbol(t.Context(), &AccountTradesBySymbolRequest{Symbol: "tBTCUSD"})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetAccountTradesBySymbol should return the request failure")
}

func TestGetOverTheCounterOrdersHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetOverTheCounterOrdersHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetOverTheCounterOrdersHistory must reject a nil request")
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for _, symbol := range []string{"t", "fUSD", "BTCUSD"} {
		t.Run("refuses "+symbol, func(t *testing.T) {
			_, err = e.GetOverTheCounterOrdersHistory(t.Context(), &OverTheCounterOrdersHistoryRequest{Symbol: symbol})
			assert.ErrorIsf(t, err, errTradingSymbolRequired, "GetOverTheCounterOrdersHistory should refuse symbol %q", symbol)
		})
	}
	_, err = e.GetOverTheCounterOrdersHistory(t.Context(), &OverTheCounterOrdersHistoryRequest{Start: time.UnixMilli(1670600000000), End: time.UnixMilli(1669000000000)})
	assert.ErrorIs(t, err, common.ErrStartAfterEnd, "GetOverTheCounterOrdersHistory should refuse a reversed window")

	t.Run("the account's over the counter order history", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		reqs := []*OverTheCounterOrdersHistoryRequest{{}, {Symbol: "tBTCUSD"}}
		if mockTests {
			reqs = []*OverTheCounterOrdersHistoryRequest{{}, {Symbol: "tBTCUSD", Start: time.UnixMilli(1669000000000), End: time.UnixMilli(1670600000000), Limit: 25, IDs: []uint64{123}}}
		}
		// The cases share e in order, so each also checks that a call keeps nothing from the last
		for _, req := range reqs {
			t.Run(subtestName(req.Symbol), func(t *testing.T) {
				result, err := e.GetOverTheCounterOrdersHistory(t.Context(), req)
				require.NoErrorf(t, err, "GetOverTheCounterOrdersHistory must not error for symbol %q", req.Symbol)
				if mockTests {
					exp := []OverTheCounterOrderResponse{testOverTheCounterOrder}
					assert.Equalf(t, exp, result, "GetOverTheCounterOrdersHistory should decode every field for symbol %q", req.Symbol)
				} else {
					for i := range result {
						assert.NotZerof(t, result[i].ID, "GetOverTheCounterOrdersHistory should return each order's ID for symbol %q", req.Symbol)
					}
				}
			})
		}
	})

	t.Run("orders by their IDs", func(t *testing.T) {
		t.Parallel()
		_, err := newRequestCheckExchange(t, http.StatusOK, `[]`, `POST /v2/auth/r/orders/otc/hist {"id":[123]}`).GetOverTheCounterOrdersHistory(t.Context(), &OverTheCounterOrdersHistoryRequest{IDs: []uint64{123}})
		assert.NoError(t, err, "GetOverTheCounterOrdersHistory should not error")
	})

	_, err = newUnavailableServerExchange(t).GetOverTheCounterOrdersHistory(t.Context(), &OverTheCounterOrdersHistoryRequest{})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetOverTheCounterOrdersHistory should return the request failure")
}

func TestGetLedgers(t *testing.T) {
	t.Parallel()
	_, err := e.GetLedgers(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetLedgers must reject a nil request")
	_, err = e.GetLedgers(t.Context(), &LedgersRequest{Category: 6})
	assert.ErrorIs(t, err, errInvalidLedgerCategory, "GetLedgers should refuse an undocumented category")
	_, err = e.GetLedgers(t.Context(), &LedgersRequest{Start: time.UnixMilli(1573530000000), End: time.UnixMilli(1573500000000)})
	assert.ErrorIs(t, err, common.ErrStartAfterEnd, "GetLedgers should refuse a reversed window")

	t.Run("the account's ledgers", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		reqs := []*LedgersRequest{{}, {Currency: currency.USD, End: time.Now(), Limit: 25}}
		if mockTests {
			// The lower case currency is sent upper case
			reqs = []*LedgersRequest{{}, {Currency: currency.NewCode("usd"), Category: LedgerCategorySettlement, Start: time.UnixMilli(1573500000000), End: time.UnixMilli(1573530000000), Limit: 25, Wallet: "margin"}}
		}
		// The cases share e in order, so each also checks that a call keeps nothing from the last
		for _, req := range reqs {
			t.Run(subtestName(req.Currency.String()), func(t *testing.T) {
				result, err := e.GetLedgers(t.Context(), req)
				require.NoErrorf(t, err, "GetLedgers must not error for currency %q", req.Currency)
				if mockTests {
					exp := []LedgerEntryResponse{testLedgerEntry}
					assert.Equalf(t, exp, result, "GetLedgers should decode every field for currency %q", req.Currency)
				} else {
					for i := range result {
						assert.NotZerof(t, result[i].ID, "GetLedgers should return each entry's ID for currency %q", req.Currency)
					}
				}
			})
		}
	})

	for sent, req := range map[string]*LedgersRequest{
		`ledgers/USD/hist {}`:                      {Currency: currency.USD},
		`ledgers/hist {"wallet":"margin"}`:         {Wallet: "margin"},
		`ledgers/hist {"limit":25}`:                {Limit: 25},
		`ledgers/hist {"limit":100,"category":51}`: {Category: LedgerCategoryTransfer, Limit: 100},
		`ledgers/hist {"start":1573500000000,"end":1573530000000,"wallet":"margin"}`: {Start: time.UnixMilli(1573500000000), End: time.UnixMilli(1573530000000), Wallet: "margin"},
	} {
		t.Run(sent, func(t *testing.T) {
			t.Parallel()
			_, err := newRequestCheckExchange(t, http.StatusOK, `[]`, "POST /v2/auth/r/"+sent).GetLedgers(t.Context(), req)
			assert.NoError(t, err, "GetLedgers should not error")
		})
	}

	_, err = newUnavailableServerExchange(t).GetLedgers(t.Context(), &LedgersRequest{})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetLedgers should return the request failure")
}

func TestNewOpenOrdersBody(t *testing.T) {
	t.Parallel()
	body, err := newOpenOrdersBody([]uint64{1, 2}, 3, 4, time.Date(2023, time.March, 16, 23, 30, 0, 0, time.FixedZone("UTC-1", -60*60)))
	require.NoError(t, err, "newOpenOrdersBody must not error")
	assertBodyJSON(t, `{"id":[1,2],"gid":3,"cid":4,"cid_date":"2023-03-17"}`, body)
	body, err = newOpenOrdersBody(nil, 0, 0, time.Time{})
	require.NoError(t, err, "newOpenOrdersBody must not error without filters")
	assertBodyJSON(t, `{}`, body)
	_, err = newOpenOrdersBody(nil, 0, 4, time.Time{})
	assert.ErrorIs(t, err, errClientOrderIDDateUnset, "newOpenOrdersBody should refuse a client order ID without its date")
}

func TestPlaceOrderRequestBody(t *testing.T) {
	t.Parallel()
	_, err := (*PlaceOrderRequest)(nil).body()
	require.ErrorIs(t, err, common.ErrNilPointer, "body must reject a nil request")
	for prefix, exchangeName := range map[string]string{"": "", ExchangeOrderTypePrefix: "EXCHANGE "} {
		for name, orderType := range testRequestOrderTypes {
			name = exchangeName + name
			t.Run("every field with type "+name, func(t *testing.T) {
				t.Parallel()
				r := testFullOrder
				r.Type = prefix + orderType
				body, err := r.body()
				require.NoError(t, err, "body must not error")
				assertBodyJSON(t, strings.Replace(testFullOrderBody, `"LIMIT"`, strconv.Quote(name), 1), body)
			})
		}
	}
	expiry := time.Date(2020, time.January, 15, 10, 45, 23, 0, time.UTC)
	// The cases run in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		name string
		r    PlaceOrderRequest
		exp  string
	}{
		{name: "a stop at a small price with an expiry", r: PlaceOrderRequest{Type: OrderTypeStop, Amount: 1, Price: 0.0000051234, TimeInForce: expiry}, exp: `{"type":"STOP","symbol":"tBTCUSD","amount":"1","price":"0.0000051234","tif":"2020-01-15 10:45:23"}`},
		{name: "a market order without a price", r: PlaceOrderRequest{Type: ExchangeOrderTypePrefix + OrderTypeMarket, Amount: 1}, exp: `{"type":"EXCHANGE MARKET","symbol":"tBTCUSD","amount":"1","price":"0"}`},
		{name: "every digit of an amount and a price", r: PlaceOrderRequest{Type: OrderTypeLimit, Amount: 1234567.1234567892, Price: 0.000012345678912345678}, exp: `{"type":"LIMIT","symbol":"tBTCUSD","amount":"1234567.1234567892","price":"0.000012345678912345678"}`},
		{
			name: "every digit of an amount and each price",
			r:    PlaceOrderRequest{Type: OrderTypeLimit, Amount: 1234567.1234567892, Price: 0.000012345678912345678, TrailingPrice: 1234567.1234567892, AuxiliaryLimitPrice: 1234567.1234567892, OneCancelsOtherStopPrice: 1234567.1234567892},
			exp:  `{"type":"LIMIT","symbol":"tBTCUSD","amount":"1234567.1234567892","price":"0.000012345678912345678","price_trailing":"1234567.1234567892","price_aux_limit":"1234567.1234567892","price_oco_stop":"1234567.1234567892"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.r.Symbol = "tBTCUSD"
			body, err := tc.r.body()
			require.NoError(t, err, "body must not error")
			assertBodyJSON(t, tc.exp, body)
		})
	}
	for exp, r := range map[string]PlaceOrderRequest{
		`"flags":64`:                  {Flags: OrderFlagHidden},
		`"flags":512`:                 {Flags: OrderFlagClose},
		`"flags":1024`:                {Flags: OrderFlagReduceOnly},
		`"flags":4096`:                {Flags: OrderFlagPostOnly},
		`"flags":16384`:               {Flags: OrderFlagOneCancelsOther},
		`"flags":524288`:              {Flags: OrderFlagNoVariableRates},
		`"lev":20`:                    {Leverage: 20},
		`"price_trailing":"10"`:       {TrailingPrice: 10},
		`"price_aux_limit":"24999"`:   {AuxiliaryLimitPrice: 24999},
		`"price_oco_stop":"26000"`:    {OneCancelsOtherStopPrice: 26000},
		`"gid":7`:                     {GroupID: 7},
		`"gid":4294967297`:            {GroupID: 4294967297},
		`"cid":8`:                     {ClientOrderID: 8},
		`"tif":"2020-01-15 10:45:23"`: {TimeInForce: expiry},
		`"meta":{"aff_code":"abc"}`:   {Meta: &OrderMeta{AffiliateCode: "abc"}},
	} {
		t.Run(exp+" alone", func(t *testing.T) {
			t.Parallel()
			r.Type, r.Symbol, r.Amount, r.Price = OrderTypeLimit, "tBTCUSD", 1, 2
			body, err := r.body()
			require.NoErrorf(t, err, "body must not error for %s alone", exp)
			assertBodyJSON(t, `{"type":"LIMIT","symbol":"tBTCUSD","amount":"1","price":"2",`+exp+`}`, body)
		})
	}
	for _, tc := range []struct {
		name string
		r    PlaceOrderRequest
		err  error
	}{
		{name: "NaN amount", r: PlaceOrderRequest{Amount: math.NaN()}, err: errInvalidAmount},
		{name: "negative infinite amount", r: PlaceOrderRequest{Amount: math.Inf(-1)}, err: errInvalidAmount},
		{name: "NaN price", r: PlaceOrderRequest{Amount: 1, Price: math.NaN()}, err: errInvalidPrice},
		{name: "infinite trailing price", r: PlaceOrderRequest{Amount: 1, TrailingPrice: math.Inf(1)}, err: errInvalidPrice},
		{name: "negative auxiliary limit price", r: PlaceOrderRequest{Amount: 1, AuxiliaryLimitPrice: -1}, err: errInvalidPrice},
		{name: "NaN one cancels other stop price", r: PlaceOrderRequest{Amount: 1, OneCancelsOtherStopPrice: math.NaN()}, err: errInvalidPrice},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.r.Type, tc.r.Symbol = OrderTypeLimit, "tBTCUSD"
			_, err := tc.r.body()
			assert.ErrorIsf(t, err, tc.err, "body should refuse %+v", tc.r)
		})
	}
}

func TestUpdateOrderRequestBody(t *testing.T) {
	t.Parallel()
	_, err := (*UpdateOrderRequest)(nil).body()
	require.ErrorIs(t, err, common.ErrNilPointer, "body must reject a nil request")
	body, err := testFullUpdate.body()
	require.NoError(t, err, "body must not error")
	assertBodyJSON(t, testFullUpdateBody, body)
	body, err = (&UpdateOrderRequest{ID: 1}).body()
	require.NoError(t, err, "body must not error for an update of nothing")
	assertBodyJSON(t, `{"id":1}`, body)
	t.Run("every digit of each amount and price", func(t *testing.T) {
		t.Parallel()
		body, err := (&UpdateOrderRequest{ID: 1, Amount: 1234567.1234567892, Price: 0.000012345678912345678, Delta: -1234567.1234567892, TrailingPrice: 1234567.1234567892, AuxiliaryLimitPrice: 1234567.1234567892}).body()
		require.NoError(t, err, "body must not error")
		assertBodyJSON(t, `{"id":1,"amount":"1234567.1234567892","price":"0.000012345678912345678","delta":"-1234567.1234567892","price_trailing":"1234567.1234567892","price_aux_limit":"1234567.1234567892"}`, body)
	})
	for exp, r := range map[string]UpdateOrderRequest{
		`"amount":"-0.5"`:                          {Amount: -0.5},
		`"price":"0.0000051234"`:                   {Price: 0.0000051234},
		`"delta":"-0.1"`:                           {Delta: -0.1},
		`"cid":2,"cid_date":"2023-03-16"`:          {ClientOrderID: 2, ClientOrderIDDate: testClientOrderIDDate},
		`"cid":4294967297,"cid_date":"2023-03-16"`: {ClientOrderID: 4294967297, ClientOrderIDDate: testClientOrderIDDate},
		`"gid":3`:                                 {GroupID: 3},
		`"gid":4294967297`:                        {GroupID: 4294967297},
		`"flags":4160`:                            {Flags: new(OrderFlagHidden | OrderFlagPostOnly)},
		`"lev":5`:                                 {Leverage: 5},
		`"price_trailing":"1.5"`:                  {TrailingPrice: 1.5},
		`"price_aux_limit":"99"`:                  {AuxiliaryLimitPrice: 99},
		`"tif":"2020-06-30 12:00:00"`:             {TimeInForce: time.Date(2020, time.June, 30, 12, 0, 0, 0, time.UTC)},
		`"meta":{"make_visible":1}`:               {Meta: &OrderMeta{MakeVisible: true}},
		`"delta":"0.1","meta":{"make_visible":1}`: {Delta: 0.1, Meta: &OrderMeta{MakeVisible: true}},
	} {
		t.Run(exp+" alone", func(t *testing.T) {
			t.Parallel()
			r.ID = 1
			body, err := r.body()
			require.NoErrorf(t, err, "body must not error for %s alone", exp)
			assertBodyJSON(t, `{"id":1,`+exp+`}`, body)
		})
	}
	for _, tc := range []struct {
		name string
		r    UpdateOrderRequest
		err  error
	}{
		{name: "NaN amount", r: UpdateOrderRequest{Amount: math.NaN()}, err: errInvalidAmount},
		{name: "infinite delta", r: UpdateOrderRequest{Delta: math.Inf(1)}, err: errInvalidAmount},
		{name: "negative infinite price", r: UpdateOrderRequest{Price: math.Inf(-1)}, err: errInvalidPrice},
		{name: "negative trailing price", r: UpdateOrderRequest{TrailingPrice: -1}, err: errInvalidPrice},
		{name: "negative auxiliary limit price", r: UpdateOrderRequest{AuxiliaryLimitPrice: -1}, err: errInvalidPrice},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.r.ID = 1
			_, err := tc.r.body()
			assert.ErrorIsf(t, err, tc.err, "body should refuse %+v", tc.r)
		})
	}
}

func TestCheckOrderNumbers(t *testing.T) {
	t.Parallel()
	require.NoError(t, checkOrderNumbers([]float64{-1, 0, 1}, []float64{0, 1}), "checkOrderNumbers must accept signed amounts and prices of at least zero")
	for _, tc := range []struct {
		name            string
		amounts, prices []float64
		err             error
	}{
		{name: "NaN second amount", amounts: []float64{1, math.NaN()}, err: errInvalidAmount},
		{name: "infinite amount", amounts: []float64{math.Inf(1)}, err: errInvalidAmount},
		{name: "negative second price", prices: []float64{1, -0.1}, err: errInvalidPrice},
		{name: "NaN price", prices: []float64{math.NaN()}, err: errInvalidPrice},
		{name: "infinite price", prices: []float64{math.Inf(1)}, err: errInvalidPrice},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, checkOrderNumbers(tc.amounts, tc.prices), tc.err, "checkOrderNumbers should refuse amounts %v and prices %v", tc.amounts, tc.prices)
		})
	}
}

func TestCancelExistingOrderRequestBody(t *testing.T) {
	t.Parallel()
	_, err := (*CancelExistingOrderRequest)(nil).body()
	require.ErrorIs(t, err, common.ErrNilPointer, "body must reject a nil request")
	for exp, req := range map[string]*CancelExistingOrderRequest{
		`{"id":1}`:                                 {ID: 1},
		`{"cid":2,"cid_date":"2023-03-17"}`:        {ClientOrderID: 2, ClientOrderIDDate: time.Date(2023, time.March, 16, 23, 30, 0, 0, time.FixedZone("UTC-1", -60*60))},
		`{"id":1,"cid":2,"cid_date":"2023-03-16"}`: {ID: 1, ClientOrderID: 2, ClientOrderIDDate: testClientOrderIDDate},
	} {
		t.Run(exp, func(t *testing.T) {
			t.Parallel()
			body, err := req.body()
			require.NoError(t, err, "body must not error")
			assertBodyJSON(t, exp, body)
		})
	}
}

func TestCancelOrdersRequestBody(t *testing.T) {
	t.Parallel()
	_, err := (*CancelOrdersRequest)(nil).body()
	require.ErrorIs(t, err, common.ErrNilPointer, "body must reject a nil request")
	body, err := testFullCancellation.body()
	require.NoError(t, err, "body must not error")
	assertBodyJSON(t, testFullCancellationBody, body)
	body, err = (&CancelOrdersRequest{All: true}).body()
	require.NoError(t, err, "body must not error cancelling every order")
	assertBodyJSON(t, `{"all":1}`, body)
	for exp, req := range map[string]*CancelOrdersRequest{
		`{"id":[1]}`:                 {IDs: []uint64{1}},
		`{"gid":[2]}`:                {GroupIDs: []uint64{2}},
		`{"gid":[2,3]}`:              {GroupIDs: []uint64{2, 3}},
		`{"gid":[4294967297]}`:       {GroupIDs: []uint64{4294967297}},
		`{"cid":[[3,"2023-03-16"]]}`: {ClientOrderIDs: []DatedClientOrderID{{ID: 3, Date: testClientOrderIDDate}}},
	} {
		t.Run(exp, func(t *testing.T) {
			t.Parallel()
			body, err := req.body()
			require.NoErrorf(t, err, "body must not error for %s", exp)
			assertBodyJSON(t, exp, body)
		})
	}
}

func TestPlaceOrderRequestOperation(t *testing.T) {
	t.Parallel()
	t.Run("an order", func(t *testing.T) {
		t.Parallel()
		abbreviation, body, err := (&PlaceOrderRequest{Type: OrderTypeMarket, Symbol: "tBTCUSD", Amount: 1}).operation()
		require.NoError(t, err, "operation must not error")
		assert.Equal(t, "on", abbreviation, "operation should give a new order's abbreviation")
		assertBodyJSON(t, `{"type":"MARKET","symbol":"tBTCUSD","amount":"1","price":"0"}`, body)
	})
	for name, tc := range map[string]struct {
		req *PlaceOrderRequest
		err error
	}{
		"an empty request":           {req: &PlaceOrderRequest{}, err: errInvalidOrderType},
		"an order without an amount": {req: &PlaceOrderRequest{Type: OrderTypeMarket, Symbol: "tBTCUSD"}, err: errInvalidAmount},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, _, err := tc.req.operation()
			assert.ErrorIsf(t, err, tc.err, "operation should return the validation error of %s", name)
		})
	}
}

func TestUpdateOrderRequestOperation(t *testing.T) {
	t.Parallel()
	t.Run("an update", func(t *testing.T) {
		t.Parallel()
		abbreviation, body, err := (&UpdateOrderRequest{ID: 1, Price: 2}).operation()
		require.NoError(t, err, "operation must not error")
		assert.Equal(t, "ou", abbreviation, "operation should give an order update's abbreviation")
		assertBodyJSON(t, `{"id":1,"price":"2"}`, body)
	})
	for name, tc := range map[string]struct {
		req *UpdateOrderRequest
		err error
	}{
		"an empty request":              {req: &UpdateOrderRequest{}, err: errOrderIDRequired},
		"an update to a negative price": {req: &UpdateOrderRequest{ID: 1, Price: -1}, err: errInvalidPrice},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, _, err := tc.req.operation()
			assert.ErrorIsf(t, err, tc.err, "operation should return the validation error of %s", name)
		})
	}
}

func TestCancelExistingOrderRequestOperation(t *testing.T) {
	t.Parallel()
	t.Run("a cancellation", func(t *testing.T) {
		t.Parallel()
		abbreviation, body, err := (&CancelExistingOrderRequest{ID: 1}).operation()
		require.NoError(t, err, "operation must not error")
		assert.Equal(t, "oc", abbreviation, "operation should give an order cancellation's abbreviation")
		assertBodyJSON(t, `{"id":1}`, body)
	})
	for name, tc := range map[string]struct {
		req *CancelExistingOrderRequest
		err error
	}{
		"an empty request":                   {req: &CancelExistingOrderRequest{}, err: errOrderIDRequired},
		"a client order ID without its date": {req: &CancelExistingOrderRequest{ClientOrderID: 1}, err: errClientOrderIDDateUnset},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, _, err := tc.req.operation()
			assert.ErrorIsf(t, err, tc.err, "operation should return the validation error of %s", name)
		})
	}
}

func TestCancelOrdersRequestOperation(t *testing.T) {
	t.Parallel()
	t.Run("a cancellation of every order", func(t *testing.T) {
		t.Parallel()
		abbreviation, body, err := (&CancelOrdersRequest{All: true}).operation()
		require.NoError(t, err, "operation must not error")
		assert.Equal(t, "oc_multi", abbreviation, "operation should give a multiple order cancellation's abbreviation")
		assertBodyJSON(t, `{"all":1}`, body)
	})
	for name, tc := range map[string]struct {
		req *CancelOrdersRequest
		err error
	}{
		"an empty request":                   {req: &CancelOrdersRequest{}, err: errOrdersToCancelRequired},
		"a client order ID without its date": {req: &CancelOrdersRequest{ClientOrderIDs: []DatedClientOrderID{{ID: 1}}}, err: errClientOrderIDDateUnset},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, _, err := tc.req.operation()
			assert.ErrorIsf(t, err, tc.err, "operation should return the validation error of %s", name)
		})
	}
}

func TestOrderMetaBody(t *testing.T) {
	t.Parallel()
	assert.Nil(t, (*OrderMeta)(nil).body(), "body should send no meta object without meta data")
	for exp, meta := range map[string]*OrderMeta{
		`{}`:                      {},
		`{"aff_code":"abc"}`:      {AffiliateCode: "abc"},
		`{"make_visible":1}`:      {MakeVisible: true},
		`{"protect_selfmatch":1}`: {ProtectSelfMatch: true},
		`{"aff_code":"abc","make_visible":1,"protect_selfmatch":1}`: {AffiliateCode: "abc", MakeVisible: true, ProtectSelfMatch: true},
	} {
		t.Run(exp, func(t *testing.T) {
			t.Parallel()
			assertBodyJSON(t, exp, meta.body())
		})
	}
}

func TestOrderOperationOrdersResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	testTupleDecode(t, "an order", `[1,null,2,"tBTCUSD"]`, OrderOperationOrdersResponse{Orders: []OrderResponse{{ID: 1, ClientOrderID: 2, Symbol: "tBTCUSD"}}})
	testTupleDecode(t, "a list of orders", ` [ [1,null,2,"tBTCUSD"], [3] ] `, OrderOperationOrdersResponse{Orders: []OrderResponse{{ID: 1, ClientOrderID: 2, Symbol: "tBTCUSD"}, {ID: 3}}})
	testTupleDecode(t, "an empty list", `[]`, OrderOperationOrdersResponse{Orders: []OrderResponse{}})
	// An operation's notification, whose data the tuple decoder hands to OrderOperationOrdersResponse
	testTupleDecode(t, "an operation's notification", `[1678989283488,"oc-req",null,null,[1,null,2,"tBTCUSD"],null,"SUCCESS","Submitted"]`,
		Notification[OrderOperationOrdersResponse]{Time: types.Time(time.UnixMilli(1678989283488)), Type: "oc-req", Data: OrderOperationOrdersResponse{Orders: []OrderResponse{{ID: 1, ClientOrderID: 2, Symbol: "tBTCUSD"}}}, Status: NotificationStatusSuccess, Text: "Submitted"})

	reused := OrderOperationOrdersResponse{Orders: []OrderResponse{{ID: 9, Symbol: "tETHUSD", Price: 9}}}
	require.NoError(t, reused.UnmarshalJSON([]byte(`[[1,null,2,null]]`)), "UnmarshalJSON must not error into decoded orders")
	assert.Equal(t, OrderOperationOrdersResponse{Orders: []OrderResponse{{ID: 1, ClientOrderID: 2}}}, reused, "UnmarshalJSON should not keep an earlier decode's fields where the new orders are null")

	var orders OrderOperationOrdersResponse
	assert.ErrorIs(t, orders.UnmarshalJSON([]byte(`[1,"x"]`)), json.ErrTupleElementType, "UnmarshalJSON should refuse a malformed order")
	assert.ErrorIs(t, orders.UnmarshalJSON([]byte(`[["x"]]`)), json.ErrTupleElementType, "UnmarshalJSON should refuse a malformed order in a list")
	assert.Error(t, orders.UnmarshalJSON([]byte(`{}`)), "UnmarshalJSON should refuse an object")
}

func TestOverTheCounterOrderResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	testTupleDecode(t, "every position", `[1000,"s1",1700000000002,1700000000003,null,1,"s6","s7",null,9.5,10.5,null,"s12",1700000000013]`,
		OverTheCounterOrderResponse{ID: 1000, Symbol: "s1", CreatedAt: types.Time(time.UnixMilli(1700000000002)), UpdatedAt: types.Time(time.UnixMilli(1700000000003)), IsInitiator: true, InitiatorNickname: "s6", CounterpartyNickname: "s7", Amount: 9.5, Price: 10.5, Status: "s12", TimeInForce: types.Time(time.UnixMilli(1700000000013))})
	testTupleRefusesObject[OverTheCounterOrderResponse](t)
}

func TestLedgerEntryResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	testTupleDecode(t, "every position", `[1000,"UST","s2",1700000000003,null,5.5,6.5,null,"s8"]`,
		LedgerEntryResponse{ID: 1000, Currency: currency.UST, Wallet: "s2", Time: types.Time(time.UnixMilli(1700000000003)), Amount: 5.5, Balance: 6.5, Description: "s8"})
	testTupleRefusesObject[LedgerEntryResponse](t)
}

func TestIsOrderType(t *testing.T) {
	t.Parallel()
	// Serial, as isOrderType is called again after these cases
	for _, orderType := range testRequestOrderTypes {
		t.Run("accepts "+orderType, func(t *testing.T) {
			assert.Truef(t, isOrderType(orderType), "isOrderType should accept %q", orderType)
			assert.Truef(t, isOrderType(ExchangeOrderTypePrefix+orderType), "isOrderType should accept %q", ExchangeOrderTypePrefix+orderType)
		})
	}
	for _, orderType := range []string{"", "limit", "LIMITED", "EXCHANGE", ExchangeOrderTypePrefix, "EXCHANGELIMIT", ExchangeOrderTypePrefix + ExchangeOrderTypePrefix + OrderTypeLimit} {
		t.Run("refuses "+subtestName(orderType), func(t *testing.T) {
			t.Parallel()
			assert.Falsef(t, isOrderType(orderType), "isOrderType should refuse %q", orderType)
		})
	}
}

func TestIsLedgerCategory(t *testing.T) {
	t.Parallel()
	for number, category := range map[uint64]uint64{
		5: LedgerCategoryExchange, 22: LedgerCategoryPositionChange, 23: LedgerCategoryPositionClaim, 25: LedgerCategoryPositionTransfer,
		26: LedgerCategoryPositionSwap, 27: LedgerCategoryPositionFundingCost, 28: LedgerCategoryMarginPayment, 29: LedgerCategoryDerivativesFunding,
		31: LedgerCategorySettlement, 51: LedgerCategoryTransfer, 101: LedgerCategoryDeposit, 104: LedgerCategoryWithdrawal,
		105: LedgerCategoryCancelledWithdrawal, 201: LedgerCategoryTradingFee, 202: LedgerCategoryTradingRebate, 204: LedgerCategoryHiddenOrderFee,
		207: LedgerCategoryOverTheCounterTradeFee, 222: LedgerCategorySwapFee, 224: LedgerCategoryClaimingFee, 226: LedgerCategoryUsedMarginFundingCharge,
		228: LedgerCategoryUnusedMarginFundingFee, 241: LedgerCategoryEarnedFee, 243: LedgerCategoryEthfinexLoyaltyFee, 251: LedgerCategoryDepositFee,
		254: LedgerCategoryWithdrawalFee, 255: LedgerCategoryWithdrawalExpressFee, 258: LedgerCategoryMinerFee, 262: LedgerCategoryStakingPayment,
		401: LedgerCategoryAdjustment, 501: LedgerCategoryExpense, 905: LedgerCategoryCurrencyConversionFee, 907: LedgerCategoryMonthlyProfitPayment,
		911: LedgerCategoryLosses,
	} {
		t.Run("accepts "+strconv.FormatUint(number, 10), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, number, category, "ledger category %d should have the number the docs give it", number)
			assert.Truef(t, isLedgerCategory(category), "isLedgerCategory should accept %d", category)
		})
	}
	for _, category := range []uint64{0, 1, 6, 30, 999, math.MaxUint64} {
		t.Run("refuses "+strconv.FormatUint(category, 10), func(t *testing.T) {
			t.Parallel()
			assert.Falsef(t, isLedgerCategory(category), "isLedgerCategory should refuse %d", category)
		})
	}
}

func TestOrderDecimalParam(t *testing.T) {
	t.Parallel()
	for v, want := range map[float64]string{0: "", 0.1: "0.1", -2.5: "-2.5", 1e-8: "0.00000001", 0.0000051234: "0.0000051234", 1e21: "1000000000000000000000", 25000: "25000", 1234567.1234567892: "1234567.1234567892"} {
		t.Run(strconv.FormatFloat(v, 'g', -1, 64), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, want, orderDecimalParam(v), "orderDecimalParam should format %v", v)
		})
	}
}

func TestOrderTimeParam(t *testing.T) {
	t.Parallel()
	assert.Empty(t, orderTimeParam(time.Time{}, timeInForceLayout), "orderTimeParam should leave the zero time unsent")
	for _, tc := range []struct {
		name           string
		at             time.Time
		expiry, idDate string
	}{
		{name: "a time in another location", at: time.Date(2020, time.January, 15, 21, 45, 23, 999, time.FixedZone("AEDT", 11*60*60)), expiry: "2020-01-15 10:45:23", idDate: "2020-01-15"},
		{name: "a day's last nanosecond", at: time.Date(2020, time.January, 15, 23, 59, 59, 999999999, time.UTC), expiry: "2020-01-15 23:59:59", idDate: "2020-01-15"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.expiry, orderTimeParam(tc.at, timeInForceLayout), "orderTimeParam should format a time in force in UTC, cut to its second")
			assert.Equal(t, tc.idDate, orderTimeParam(tc.at, clientOrderIDDateLayout), "orderTimeParam should format a client order ID date in UTC")
		})
	}
}
