package mexc

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
)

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
				req:  &NewOrderRequest{Symbol: currency.NewBTCUSDT(), NewClientOrderID: "123123", Side: "BUY", OrderType: "limit", Quantity: 1, Price: 25000},
				want: url.Values{"symbol": {"BTCUSDT"}, "newClientOrderId": {"123123"}, "side": {"BUY"}, "type": {"LIMIT"}, "quantity": {"1"}, "price": {"25000"}},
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
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				sent := *tc.req
				testSentRequest(t, `{}`, func(ex *Exchange) error {
					result, err := ex.NewTestOrder(t.Context(), tc.req)
					assert.NotNil(t, result, "NewTestOrder should return the venue's reply")
					return err
				}, http.MethodPost, "/api/v3/order/test", tc.want)
				assert.Equal(t, sent, *tc.req, "NewTestOrder should leave the request as it was")
			})
		}
	})

	_, err := e.NewTestOrder(t.Context(), &NewOrderRequest{NewClientOrderID: "123123", Side: "SELL", OrderType: typeLimit, Quantity: 1, Price: 123456.78})
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)
	_, err = e.NewTestOrder(t.Context(), &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", OrderType: typeLimit, Quantity: 1, Price: 123456.78})
	require.ErrorIs(t, err, order.ErrSideIsInvalid)
	_, err = e.NewTestOrder(t.Context(), &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", Side: "SELL", Quantity: 1, Price: 123456.78})
	require.ErrorIs(t, err, order.ErrTypeIsInvalid)
	_, err = e.NewTestOrder(t.Context(), &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", Side: "SELL", OrderType: typeLimit, Price: 123456.78})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)
	_, err = e.NewTestOrder(t.Context(), &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", Side: "SELL", OrderType: typeLimit, Quantity: 1})
	require.ErrorIs(t, err, limits.ErrPriceBelowMin)
	_, err = e.NewTestOrder(t.Context(), &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", Side: "SELL", OrderType: typeMarket, Price: 123456.78})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.NewTestOrder(t.Context(), &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", Side: "SELL", OrderType: typeLimit, Quantity: 1, Price: 123456.78})
		require.NoError(t, err, "NewTestOrder must not error")
		assert.NotNil(t, result, "NewTestOrder should return a result")
	})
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
				req:  &NewOrderRequest{Symbol: currency.NewBTCUSDT(), NewClientOrderID: "123123", Side: "BUY", OrderType: "limit", Quantity: 1, Price: 25000},
				want: url.Values{"symbol": {"BTCUSDT"}, "newClientOrderId": {"123123"}, "side": {"BUY"}, "type": {"LIMIT"}, "quantity": {"1"}, "price": {"25000"}},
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
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				sent := *tc.req
				testSentRequest(t, `{"symbol":"BTCUSDT","orderId":"1"}`, func(ex *Exchange) error {
					result, err := ex.NewOrder(t.Context(), tc.req)
					assert.NotNil(t, result, "NewOrder should return the venue's reply")
					return err
				}, http.MethodPost, "/api/v3/order", tc.want)
				assert.Equal(t, sent, *tc.req, "NewOrder should leave the request as it was")
			})
		}
	})

	// Sends a market order with quantity or quoteOrderQty, never both and never a price: the venue takes one of
	// the two amounts for a MARKET order and has no price for it.
	t.Run("market order parameters", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name                           string
			orderType                      string
			quantity, quoteOrderQty, price float64
			expected                       url.Values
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
				_, err := e.NewOrder(t.Context(), &NewOrderRequest{Symbol: currency.NewBTCUSDT(), Side: "BUY", OrderType: tc.orderType, Quantity: tc.quantity, QuoteOrderQuantity: tc.quoteOrderQty, Price: tc.price})
				require.NoError(t, err, "NewOrder must not error")
				for _, field := range []string{"quantity", "quoteOrderQty", "price"} {
					assert.Equalf(t, tc.expected.Get(field), got.Get(field), "%s should be sent only when the order type takes it", field)
				}
			})
		}
	})

	_, err := e.NewOrder(t.Context(), &NewOrderRequest{NewClientOrderID: "123123", Side: "SELL", OrderType: typeLimit, Quantity: 1, Price: 123456.78})
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)
	_, err = e.NewOrder(t.Context(), &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", OrderType: typeLimit, Quantity: 1, Price: 123456.78})
	require.ErrorIs(t, err, order.ErrSideIsInvalid)
	_, err = e.NewOrder(t.Context(), &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", Side: "SELL", Quantity: 1, Price: 123456.78})
	require.ErrorIs(t, err, order.ErrTypeIsInvalid)
	_, err = e.NewOrder(t.Context(), &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", Side: "SELL", OrderType: typeLimit, Price: 123456.78})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)
	_, err = e.NewOrder(t.Context(), &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", Side: "SELL", OrderType: typeLimit, Quantity: 1})
	require.ErrorIs(t, err, limits.ErrPriceBelowMin)
	_, err = e.NewOrder(t.Context(), &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", Side: "SELL", OrderType: typeMarket, Price: 123456.78})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)
	// IMMEDIATE_OR_CANCEL and FILL_OR_KILL are limit order types on MEXC: both require a price.
	_, err = e.NewOrder(t.Context(), &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", Side: "SELL", OrderType: typeImmediateOrCancel, Quantity: 1})
	require.ErrorIs(t, err, limits.ErrPriceBelowMin)
	_, err = e.NewOrder(t.Context(), &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", Side: "SELL", OrderType: typeFillOrKill, Quantity: 1})
	require.ErrorIs(t, err, limits.ErrPriceBelowMin)
	_, err = e.NewOrder(t.Context(), &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", Side: "SELL", OrderType: typeFillOrKill, Price: 123456.78})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		result, err := e.NewOrder(t.Context(), &NewOrderRequest{Symbol: spotTradablePair, NewClientOrderID: "123123", Side: "BUY", OrderType: typeLimit, Quantity: 1, Price: 123456.78})
		require.NoError(t, err, "NewOrder must not error")
		assert.NotNil(t, result, "NewOrder should return a result")
	})
}

func TestSendSpotOrder(t *testing.T) {
	t.Parallel()
	t.Run("nil request is refused", func(t *testing.T) {
		t.Parallel()
		_, err := e.sendSpotOrder(t.Context(), nil, "order")
		assert.ErrorIs(t, err, common.ErrNilPointer, "sendSpotOrder should refuse a nil request")
	})
	for _, path := range []string{"order", "order/test"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			testSentRequest(t, `{"symbol":"BTCUSDT","orderId":"1"}`, func(ex *Exchange) error {
				_, err := ex.sendSpotOrder(t.Context(), &NewOrderRequest{Symbol: currency.NewBTCUSDT(), NewClientOrderID: "123123", Side: "BUY", OrderType: "limit", Quantity: 1, Price: 25000}, path)
				return err
			}, http.MethodPost, "/api/v3/"+path, url.Values{"symbol": {"BTCUSDT"}, "newClientOrderId": {"123123"}, "side": {"BUY"}, "type": {"LIMIT"}, "quantity": {"1"}, "price": {"25000"}})
		})
	}
}

func TestOrderTypeStringFromOrderTypeAndTimeInForce(t *testing.T) {
	t.Parallel()
	// Maps a limit order's time-in-force into MEXC's order type field: post-only is LIMIT_MAKER and a limit
	// IOC/FOK must not degrade to a plain LIMIT.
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
				require.NoError(t, err, "mapping must not error")
				assert.Equal(t, tc.want, got, "order type string mismatch")
			})
		}
	})

	// Covers the forward mapping of a market order's time-in-force. A market order never rests, so IOC (and no
	// time-in-force) is a plain MARKET; all-or-nothing has no market equivalent on MEXC, so a market FOK is
	// rejected rather than silently sent.
	t.Run("market order time in force", func(t *testing.T) {
		t.Parallel()
		got, err := e.OrderTypeStringFromOrderTypeAndTimeInForce(order.Market, order.ImmediateOrCancel)
		require.NoError(t, err, "a market IOC order must map without error")
		assert.Equal(t, typeMarket, got, "a market IOC order should be sent as a plain MARKET")

		got, err = e.OrderTypeStringFromOrderTypeAndTimeInForce(order.Market, order.UnknownTIF)
		require.NoError(t, err, "a plain market order must map without error")
		assert.Equal(t, typeMarket, got, "a market order without a time-in-force should be a plain MARKET")

		_, err = e.OrderTypeStringFromOrderTypeAndTimeInForce(order.Market, order.FillOrKill)
		require.ErrorIs(t, err, order.ErrUnsupportedTimeInForce, "a market FOK order has no MEXC equivalent and must be rejected")
	})

	// Keeps a post-only flag carried with GTC, and rejects a constraint MEXC cannot express instead of sending a
	// plain LIMIT, LIMIT_MAKER or MARKET without it.
	t.Run("combined time in force is honoured", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			typ  order.Type
			tif  order.TimeInForce
			want string
			err  error
		}{
			{order.Limit, order.GoodTillCancel | order.PostOnly, typeLimitMaker, nil},
			{order.Limit, order.GoodTillDay, "", order.ErrUnsupportedTimeInForce},
			{order.Limit, order.GoodTillCrossing, "", order.ErrUnsupportedTimeInForce},
			{order.Limit, order.GoodTillDay | order.PostOnly, "", order.ErrUnsupportedTimeInForce},
			{order.Market, order.PostOnly, "", order.ErrUnsupportedTimeInForce},
		} {
			got, err := e.OrderTypeStringFromOrderTypeAndTimeInForce(tc.typ, tc.tif)
			require.ErrorIsf(t, err, tc.err, "%s with %s must map as expected", tc.typ, tc.tif)
			assert.Equalf(t, tc.want, got, "%s with %s should map to %q", tc.typ, tc.tif, tc.want)
		}
	})

	// The unsupported-mapping error leads with the order type, which is the field that has no MEXC mapping, rather
	// than the usually-empty time-in-force, while still wrapping both sentinels so errors.Is resolves either.
	t.Run("unsupported type message", func(t *testing.T) {
		t.Parallel()
		_, err := e.OrderTypeStringFromOrderTypeAndTimeInForce(order.StopMarket, order.UnknownTIF)
		require.Error(t, err, "an unmapped order type must return an error")
		require.ErrorIs(t, err, order.ErrUnsupportedOrderType, "the error must wrap the unsupported order type sentinel")
		require.ErrorIs(t, err, order.ErrUnsupportedTimeInForce, "the error must still wrap the time-in-force sentinel")
		assert.True(t, strings.HasPrefix(err.Error(), order.ErrUnsupportedOrderType.Error()), "the message should lead with the unsupported order type, not the time-in-force")
	})

	for _, tc := range []struct {
		name string
		typ  order.Type
		tif  order.TimeInForce
		want string
		err  error
	}{
		{name: "limit", typ: order.Limit, want: typeLimit},
		{name: "post-only", tif: order.PostOnly, want: typeLimitMaker},
		{name: "market", typ: order.Market, want: typeMarket},
		{name: "immediate or cancel", tif: order.ImmediateOrCancel, want: typeImmediateOrCancel},
		{name: "fill or kill", tif: order.FillOrKill, want: typeFillOrKill},
		{name: "stop limit", typ: order.StopLimit, want: typeStopLimit},
		{name: "market maker protection is unsupported", typ: order.MarketMakerProtection, err: order.ErrUnsupportedOrderType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := e.OrderTypeStringFromOrderTypeAndTimeInForce(tc.typ, tc.tif)
			assert.Equal(t, tc.want, got, "OrderTypeStringFromOrderTypeAndTimeInForce should return the expected order type")
			assert.ErrorIs(t, err, tc.err, "OrderTypeStringFromOrderTypeAndTimeInForce should return the expected error")
		})
	}
}

func TestStringToOrderTypeAndTimeInForce(t *testing.T) {
	t.Parallel()
	// The reverse mapping recognises MEXC's own order types (the generic parser rejects them).
	t.Run("IOC", func(t *testing.T) {
		t.Parallel()
		oType, tif, err := e.StringToOrderTypeAndTimeInForce(typeImmediateOrCancel)
		require.NoError(t, err, "IMMEDIATE_OR_CANCEL must be recognised")
		assert.Equal(t, order.ImmediateOrCancel, tif, "time-in-force should be IOC")
		assert.Equal(t, order.Limit, oType, "IMMEDIATE_OR_CANCEL is a limit order type on MEXC")
	})

	orderTypeAndTimeInForceFromOrderTypeString := []struct {
		String      string
		Type        order.Type
		TimeInForce order.TimeInForce
		Error       error
	}{
		{typeLimit, order.Limit, order.GoodTillCancel, nil},
		{typeLimitMaker, order.Limit, order.PostOnly, nil},
		{typePostOnly, order.Limit, order.PostOnly, nil},
		{typeMarket, order.Market, order.UnknownTIF, nil},
		{typeImmediateOrCancel, order.Limit, order.ImmediateOrCancel, nil},
		{typeFillOrKill, order.Limit, order.FillOrKill, nil},
		{typeStopLimit, order.StopLimit, order.UnknownTIF, nil},
		{typeStopMarketOrder, order.StopMarket, order.UnknownTIF, nil},
		{"", order.UnknownType, order.UnknownTIF, order.ErrUnsupportedOrderType},
	}
	for x := range orderTypeAndTimeInForceFromOrderTypeString {
		t.Run(orderTypeAndTimeInForceFromOrderTypeString[x].String, func(t *testing.T) {
			t.Parallel()
			oType, tif, err := e.StringToOrderTypeAndTimeInForce(orderTypeAndTimeInForceFromOrderTypeString[x].String)
			require.ErrorIs(t, err, orderTypeAndTimeInForceFromOrderTypeString[x].Error)
			assert.Equal(t, orderTypeAndTimeInForceFromOrderTypeString[x].Type, oType)
			assert.Equal(t, orderTypeAndTimeInForceFromOrderTypeString[x].TimeInForce, tif)
		})
	}
}

func TestCreateBatchOrder(t *testing.T) {
	t.Parallel()
	// Pins the wire format of the batch order parameters. MEXC expects the numeric fields as quoted decimal
	// strings; types.Number encodes them that way (and, unlike a float64 with json:",string", never falls back to
	// exponent notation), while zero values stay omitted.
	t.Run("parameters marshal numbers as strings", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name     string
			param    BatchOrderCreationParam
			expected string
		}{
			{
				name:     "populated",
				param:    BatchOrderCreationParam{OrderType: "LIMIT", Price: 1.23, Quantity: 0.5, Symbol: currency.NewBTCUSDT(), Side: "BUY"},
				expected: `{"type":"LIMIT","price":"1.23","quantity":"0.5","symbol":"BTCUSDT","side":"BUY"}`,
			},
			{
				name:     "zero numbers omitted",
				param:    BatchOrderCreationParam{OrderType: "LIMIT", QuoteOrderQty: 10, Symbol: currency.NewBTCUSDT(), Side: "BUY", NewClientOrderID: "7"},
				expected: `{"type":"LIMIT","quoteOrderQty":"10","symbol":"BTCUSDT","side":"BUY","newClientOrderId":"7"}`,
			},
			{
				name:     "large value stays decimal",
				param:    BatchOrderCreationParam{OrderType: "LIMIT", Price: 1e21, Quantity: 0.000001, Symbol: currency.NewBTCUSDT()},
				expected: `{"type":"LIMIT","price":"1000000000000000000000","quantity":"0.000001","symbol":"BTCUSDT"}`,
			},
			{
				name:     "self-trade prevention mode",
				param:    BatchOrderCreationParam{OrderType: "LIMIT", Price: 1, Quantity: 2, Symbol: currency.NewBTCUSDT(), Side: "SELL", SelfTradePreventionMode: "cancel_maker"},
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

	// A partially rejected batch does not report a rejected entry as a placed order. MEXC returns a mixed array
	// where a rejected order carries code+msg in place of the order fields; decoding it into []*OrderDetail turned
	// it into a zero-value order the caller could not tell from a success. A placed entry echoes the caller id as
	// newClientOrderId, so the accepted order must still carry the client order id.
	t.Run("partial rejection", func(t *testing.T) {
		t.Parallel()
		e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`[{"symbol":"BTCUSDT","orderId":"ok1","newClientOrderId":"101","price":"20000","origQty":"1","type":"LIMIT","side":"BUY","status":"NEW"},{"newClientOrderId":"rej1","code":30002,"msg":"oversold"}]`))
		}))
		args := []BatchOrderCreationParam{
			{Symbol: currency.NewBTCUSDT(), Side: order.Buy.String(), OrderType: "LIMIT", Quantity: 1, Price: 20000, NewClientOrderID: "101"},
			{Symbol: currency.NewBTCUSDT(), Side: order.Sell.String(), OrderType: "LIMIT", Quantity: 1, Price: 21000},
		}
		orders, err := e.CreateBatchOrder(t.Context(), args)
		require.ErrorIs(t, err, errBatchOrderRejected, "a rejected batch entry must surface as an error")
		assert.Contains(t, err.Error(), "30002", "the rejection code should be reported")
		require.Len(t, orders, 1, "only the accepted order must be returned, not a zero-value stand-in for the rejected one")
		assert.Equal(t, "ok1", orders[0].OrderID, "the accepted order should be present")
		assert.Equal(t, "101", orders[0].ClientOrderID, "the accepted order should carry the echoed client order id")
	})

	// Sends the limit-family types the venue lists as order types (LIMIT_MAKER, IMMEDIATE_OR_CANCEL, FILL_OR_KILL)
	// through the batch endpoint under the same quantity and price checks a single order gets.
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
				_, err := e.CreateBatchOrder(t.Context(), []BatchOrderCreationParam{{OrderType: orderType, Symbol: currency.NewBTCUSDT(), Side: "BUY", Quantity: 1, Price: 2}})
				require.NoError(t, err, "CreateBatchOrder must not error")
				assert.Contains(t, batch, `"type":"`+orderType+`"`, "the batch should carry the order type on the wire")

				_, err = e.CreateBatchOrder(t.Context(), []BatchOrderCreationParam{{OrderType: orderType, Symbol: currency.NewBTCUSDT(), Side: "BUY", Quantity: 1}})
				assert.ErrorIs(t, err, limits.ErrPriceBelowMin, "a priceless limit-family order should be rejected before it is sent")
			})
		}
	})

	// Applies the single-order market rules to each batch entry: no price, and a quote amount sent alone when one
	// is given.
	t.Run("market order parameters", func(t *testing.T) {
		t.Parallel()
		var batch string
		e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			batch = r.URL.Query().Get("batchOrders")
			_, _ = w.Write([]byte(`[{"symbol":"BTCUSDT","orderId":"1","orderListId":-1},{"symbol":"BTCUSDT","orderId":"2","orderListId":-1},{"symbol":"BTCUSDT","orderId":"3","orderListId":-1}]`))
		}))
		_, err := e.CreateBatchOrder(t.Context(), []BatchOrderCreationParam{
			{OrderType: "MARKET", Symbol: currency.NewBTCUSDT(), Side: "BUY", Quantity: 1, QuoteOrderQty: 50, Price: 25000},
			{OrderType: "MARKET", Symbol: currency.NewBTCUSDT(), Side: "SELL", Quantity: 1, Price: 25000},
			{OrderType: "LIMIT", Symbol: currency.NewBTCUSDT(), Side: "BUY", Quantity: 1, Price: 25000},
		})
		require.NoError(t, err, "CreateBatchOrder must not error")
		assert.JSONEq(t, `[`+
			`{"type":"MARKET","quoteOrderQty":"50","symbol":"BTCUSDT","side":"BUY"},`+
			`{"type":"MARKET","quantity":"1","symbol":"BTCUSDT","side":"SELL"},`+
			`{"type":"LIMIT","price":"25000","quantity":"1","symbol":"BTCUSDT","side":"BUY"}]`,
			batch, "market entries should carry no price and a quote amount alone")
	})

	// Decodes the negative error codes the venue answers with, such as -1121.
	t.Run("negative error code decodes", func(t *testing.T) {
		t.Parallel()
		var r BatchOrderResult
		require.NoError(t, json.Unmarshal([]byte(`{"code":-1121,"msg":"Invalid symbol."}`), &r), "Unmarshal must not error")
		assert.Equal(t, int64(-1121), r.Code, "a negative error code should decode")
	})

	_, err := e.CreateBatchOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrEmptyParams)
	_, err = e.CreateBatchOrder(t.Context(), make([]BatchOrderCreationParam, 0, 1))
	require.ErrorIs(t, err, common.ErrEmptyParams)
	_, err = e.CreateBatchOrder(t.Context(), []BatchOrderCreationParam{{}})
	require.ErrorIs(t, err, common.ErrEmptyParams)

	arg := BatchOrderCreationParam{
		NewClientOrderID: "1234",
	}
	_, err = e.CreateBatchOrder(t.Context(), []BatchOrderCreationParam{arg})
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	arg.Symbol = spotTradablePair
	_, err = e.CreateBatchOrder(t.Context(), []BatchOrderCreationParam{arg})
	require.ErrorIs(t, err, order.ErrSideIsInvalid)

	arg.Side = order.Sell.String()
	_, err = e.CreateBatchOrder(t.Context(), []BatchOrderCreationParam{arg})
	require.ErrorIs(t, err, order.ErrUnsupportedOrderType)

	arg.OrderType, err = e.OrderTypeStringFromOrderTypeAndTimeInForce(order.Limit, order.UnknownTIF)
	require.NoError(t, err)
	_, err = e.CreateBatchOrder(t.Context(), []BatchOrderCreationParam{arg})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	arg.Quantity = 123478.5
	_, err = e.CreateBatchOrder(t.Context(), []BatchOrderCreationParam{arg})
	require.ErrorIs(t, err, limits.ErrPriceBelowMin)

	arg.OrderType, err = e.OrderTypeStringFromOrderTypeAndTimeInForce(order.Market, order.UnknownTIF)
	require.NoError(t, err)

	arg.Quantity = 0
	_, err = e.CreateBatchOrder(t.Context(), []BatchOrderCreationParam{arg})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		arg.Quantity = 1231231
		result, err := e.CreateBatchOrder(t.Context(), []BatchOrderCreationParam{arg})
		require.NoError(t, err, "CreateBatchOrder must not error")
		assert.NotNil(t, result, "CreateBatchOrder should return a result")
	})
}

func TestCancelTradeOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CancelTradeOrder(t.Context(), currency.EMPTYPAIR, "", "", "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)
	_, err = e.CancelTradeOrder(t.Context(), spotTradablePair, "", "", "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CancelTradeOrder(t.Context(), spotTradablePair, "1234", "", "")
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestCancelAllOpenOrdersBySymbol(t *testing.T) {
	t.Parallel()
	_, err := e.CancelAllOpenOrdersBySymbol(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CancelAllOpenOrdersBySymbol(t.Context(), spotTradablePair)
	require.NoError(t, err)
	assert.NotNil(t, result)
}

// TestCancelAllOpenOrders cancels every open order of the account in one call. The venue confirms
// with code 200 and names no orders; any other code is a failure the caller must see.
func TestCancelAllOpenOrders(t *testing.T) {
	t.Parallel()
	var method, path string
	body := `{"code":200,"msg":"success","timestamp":1778744778528}`
	e := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, path = r.Method, r.URL.Path
		_, _ = w.Write([]byte(body))
	}))
	require.NoError(t, e.CancelAllOpenOrders(t.Context()), "CancelAllOpenOrders must not error on a confirmed cancel")
	assert.Equal(t, http.MethodDelete, method, "cancel-all should be a DELETE")
	assert.Equal(t, "/api/v3/order/all", path, "cancel-all should target the account-wide endpoint")

	body = `{"code":30000,"msg":"suspended","timestamp":1778744778528}`
	assert.ErrorIs(t, e.CancelAllOpenOrders(t.Context()), errCancelAllOrdersFailed, "an unconfirmed cancel-all should be reported as failed")
}

func TestGetOrderByID(t *testing.T) {
	t.Parallel()
	// Decodes the self-trade prevention fields the order queries carry: stpMode is the mode the order was placed
	// with and cancelReason is stp_cancel when the venue cancelled it under that rule.
	t.Run("self-trade prevention fields decode", func(t *testing.T) {
		t.Parallel()
		var o OrderDetail
		require.NoError(t, json.Unmarshal([]byte(`{"symbol":"BTCUSDT","orderId":"1","status":"CANCELED","type":"LIMIT","side":"BUY","stpMode":"cancel_taker","cancelReason":"stp_cancel"}`), &o), "Unmarshal must not error")
		assert.Equal(t, "cancel_taker", o.SelfTradePreventionMode, "SelfTradePreventionMode should carry the stpMode field")
		assert.Equal(t, "stp_cancel", o.CancelReason, "CancelReason should carry the cancelReason field")
	})

	// Decodes the orderListId of -1 that an order outside an order list carries.
	t.Run("order list ID of -1 decodes", func(t *testing.T) {
		t.Parallel()
		var o OrderDetail
		require.NoError(t, json.Unmarshal([]byte(`{"orderId":"1","orderListId":-1}`), &o), "Unmarshal must not error")
		assert.Equal(t, int64(-1), o.OrderListID, "OrderDetail.OrderListID should decode -1")
	})

	_, err := e.GetOrderByID(t.Context(), currency.EMPTYPAIR, "123455", "")
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	_, err = e.GetOrderByID(t.Context(), spotTradablePair, "", "")
	require.ErrorIs(t, err, order.ErrClientOrderIDMustBeSet)

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		// Order "1234" belongs to nobody, and the tests may not create one (canManipulateRealOrders),
		// so "Order does not exist" is the expected answer from any account. What is asserted is that
		// the request reaches the exchange and comes back with that answer rather than anything else.
		result, err := e.GetOrderByID(t.Context(), spotTradablePair, "1234", "")
		if err != nil {
			assert.ErrorContains(t, err, "Order does not exist", "GetOrderByID should fail only because the order is absent")
			return
		}
		require.NotNil(t, result, "GetOrderByID must return the order")
		assert.Equal(t, "1234", result.ClientOrderID, "GetOrderByID should return the order asked for")
	})
}

func TestGetOpenOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetOpenOrders(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetOpenOrders(t.Context(), spotTradablePair)
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetAllOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetAllOrders(t.Context(), currency.EMPTYPAIR, time.Time{}, time.Time{}, 10)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	// Relative to now: the endpoint answers "Only 7 day's data can be queried", so a window pinned
	// to a fixed date falls outside the queryable range as soon as that date is a week old.
	startTime, endTime := recentWindow()
	_, err = e.GetAllOrders(t.Context(), spotTradablePair, endTime, startTime, 10)
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetAllOrders(t.Context(), spotTradablePair, startTime, endTime, 10)
	require.NoError(t, err)
	assert.NotNil(t, result)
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
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `[]`, func(ex *Exchange) error {
					_, err := ex.GetAccountTradeList(t.Context(), tc.req)
					return err
				}, http.MethodGet, "/api/v3/myTrades", tc.want)
			})
		}
	})

	t.Run("commission asset decodes as a code", func(t *testing.T) {
		t.Parallel()
		var fill AccountTrade
		require.NoError(t, json.Unmarshal([]byte(`{"commissionAsset":"MX"}`), &fill), "Unmarshal must not error")
		assert.True(t, fill.CommissionAsset.Equal(currency.MX), "CommissionAsset should decode as MX")
	})

	// Decodes the orderListId of -1 that a fill outside an order list carries.
	t.Run("order list ID of -1 decodes", func(t *testing.T) {
		t.Parallel()
		var fill AccountTrade
		require.NoError(t, json.Unmarshal([]byte(`{"id":"1","orderListId":-1}`), &fill), "Unmarshal must not error")
		assert.Equal(t, int64(-1), fill.OrderListID, "AccountTrade.OrderListID should decode -1")
	})

	_, err := e.GetAccountTradeList(t.Context(), &AccountTradeListRequest{Limit: 10})
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	// Relative to now: the endpoint answers "Exceeded the queryable time range" for a window that
	// has aged out, which a fixed date does within a week of being written.
	startTime, endTime := recentWindow()
	_, err = e.GetAccountTradeList(t.Context(), &AccountTradeListRequest{Symbol: spotTradablePair, StartTime: endTime, EndTime: startTime, Limit: 10})
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetAccountTradeList(t.Context(), &AccountTradeListRequest{Symbol: spotTradablePair, StartTime: startTime, EndTime: endTime, Limit: 10})
		require.NoError(t, err, "GetAccountTradeList must not error")
		assert.NotNil(t, result, "GetAccountTradeList should return a result")
	})
}
