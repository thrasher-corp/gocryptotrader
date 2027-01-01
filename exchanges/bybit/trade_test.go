package bybit

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestPlaceOrder(t *testing.T) {
	t.Parallel()
	_, err := e.PlaceOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "PlaceOrder must reject a nil request")
	_, err = e.PlaceOrder(t.Context(), &PlaceOrderRequest{})
	require.ErrorIs(t, err, errCategoryNotSet, "PlaceOrder must reject a request without a category")
	t.Run("option order without an order link ID", func(t *testing.T) {
		t.Parallel()
		_, err := e.PlaceOrder(t.Context(), &PlaceOrderRequest{Category: cOption, Symbol: "BTC-26NOV24-92000-C", Side: "Buy", OrderType: "Market", Quantity: 1})
		assert.ErrorIs(t, err, errOrderLinkIDMissing, "PlaceOrder should reject an option order without an order link ID")
	})
	requireRefusal(t, func(ex *Exchange) error {
		_, err := ex.PlaceOrder(t.Context(), &PlaceOrderRequest{Category: cSpot, Symbol: "BTCUSDT", Side: "Buy", OrderType: "Market", Quantity: 1})
		return err
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	for _, tc := range []struct {
		name string
		req  *PlaceOrderRequest
		exp  *OrderResponse
	}{
		{
			name: "spot post only",
			req:  &PlaceOrderRequest{Category: cSpot, Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 0.1, Price: 15600, TimeInForce: "PostOnly", OrderLinkID: "spot-test-01", OrderFilter: "Order"},
			exp:  &OrderResponse{OrderID: "1321003749386327552", OrderLinkID: "spot-test-01"},
		},
		{
			name: "linear with partial limit take profit and stop loss",
			req:  &PlaceOrderRequest{Category: cLinear, Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 1, Price: 25000, TimeInForce: "GTC", OrderLinkID: "usdt-test-01", TakeProfit: 28000, StopLoss: 20000, TakeProfitStopLossMode: "Partial", TPOrderType: "Limit", SLOrderType: "Limit", TPLimitPrice: 27500, SLLimitPrice: 20500},
			exp:  &OrderResponse{OrderID: "9ac8a0c5-5fb4-4b47-a0bb-4a6a7c2d1bb1", OrderLinkID: "usdt-test-01"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.PlaceOrder(t.Context(), tc.req)
			require.NoError(t, err, "PlaceOrder must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "PlaceOrder should decode every field")
				return
			}
			assert.NotEmpty(t, result.OrderID, "PlaceOrder should return the order ID")
		})
	}
}

func TestPlaceOrderRequestValidate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		req  *PlaceOrderRequest
		err  error
		// names is the take profit or stop loss the error names
		names string
	}{
		{name: "nil", err: common.ErrNilPointer},
		{name: "no category", req: &PlaceOrderRequest{}, err: errCategoryNotSet},
		{name: "no symbol", req: &PlaceOrderRequest{Category: cSpot}, err: errSymbolMissing},
		{name: "no side", req: &PlaceOrderRequest{Category: cSpot, Symbol: "BTCUSDT"}, err: order.ErrSideIsInvalid},
		{name: "no order type", req: &PlaceOrderRequest{Category: cSpot, Symbol: "BTCUSDT", Side: "Buy"}, err: order.ErrTypeIsInvalid},
		{name: "no quantity", req: &PlaceOrderRequest{Category: cSpot, Symbol: "BTCUSDT", Side: "Buy", OrderType: "Market"}, err: limits.ErrAmountBelowMin},
		{name: "negative quantity", req: &PlaceOrderRequest{Category: cSpot, Symbol: "BTCUSDT", Side: "Buy", OrderType: "Market", Quantity: -1}, err: limits.ErrAmountBelowMin},
		{name: "zero quantity reduce only", req: &PlaceOrderRequest{Category: cLinear, Symbol: "BTCUSDT", Side: "Sell", OrderType: "Market", ReduceOnly: true}, err: limits.ErrAmountBelowMin},
		{name: "zero quantity close on trigger", req: &PlaceOrderRequest{Category: cLinear, Symbol: "BTCUSDT", Side: "Sell", OrderType: "Market", CloseOnTrigger: true}, err: limits.ErrAmountBelowMin},
		{name: "zero quantity closes the position", req: &PlaceOrderRequest{Category: cLinear, Symbol: "BTCUSDT", Side: "Sell", OrderType: "Market", ReduceOnly: true, CloseOnTrigger: true}},
		{name: "option without an order link ID", req: &PlaceOrderRequest{Category: cOption, Symbol: "BTC-26NOV24-92000-C", Side: "Buy", OrderType: "Market", Quantity: 1}, err: errOrderLinkIDMissing},
		{name: "reduce-only option without an order link ID", req: &PlaceOrderRequest{Category: cOption, Symbol: "BTC-24SEP27-35000-P-USDT", Side: "Sell", OrderType: "Market", Quantity: 1, ReduceOnly: true}, err: errOrderLinkIDMissing},
		{name: "option limit order without an order link ID", req: &PlaceOrderRequest{Category: cOption, Symbol: "BTC-26NOV24-92000-C", Side: "Buy", OrderType: "Limit", Quantity: 1, Price: 100}, err: errOrderLinkIDMissing},
		{name: "option", req: &PlaceOrderRequest{Category: cOption, Symbol: "BTC-26NOV24-92000-C", Side: "Buy", OrderType: "Market", Quantity: 1, OrderLinkID: "option-test-01"}},
		{name: "inverse", req: &PlaceOrderRequest{Category: cInverse, Symbol: "BTCUSD", Side: "Buy", OrderType: "Market", Quantity: 1}},
		{name: "valid", req: &PlaceOrderRequest{Category: cSpot, Symbol: "BTCUSDT", Side: "Buy", OrderType: "Market", Quantity: 1}},
		{name: "spot limit order without a price", req: &PlaceOrderRequest{Category: cSpot, Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 1}, err: order.ErrPriceMustBeSetIfLimitOrder},
		{name: "spot conditional limit order without a price", req: &PlaceOrderRequest{Category: cSpot, Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 1, TriggerPrice: 79000}, err: order.ErrPriceMustBeSetIfLimitOrder},
		{name: "linear limit order with a negative price", req: &PlaceOrderRequest{Category: cLinear, Symbol: "BTCUSDT", Side: "Sell", OrderType: "Limit", Quantity: 1, Price: -1}, err: order.ErrPriceMustBeSetIfLimitOrder},
		{name: "inverse limit order without a price", req: &PlaceOrderRequest{Category: cInverse, Symbol: "BTCUSD", Side: "Buy", OrderType: "Limit", Quantity: 1}, err: order.ErrPriceMustBeSetIfLimitOrder},
		{name: "inverse limit order", req: &PlaceOrderRequest{Category: cInverse, Symbol: "BTCUSD", Side: "Buy", OrderType: "Limit", Quantity: 1, Price: 28000}},
		{name: "linear limit order at a best bid or offer price", req: &PlaceOrderRequest{Category: cLinear, Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 1, BBOSideType: "Queue"}},
		{name: "linear limit order at a best bid or offer level without its side", req: &PlaceOrderRequest{Category: cLinear, Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 1, BBOLevel: 1}, err: order.ErrPriceMustBeSetIfLimitOrder},
		{name: "inverse limit order at an orderbook level", req: &PlaceOrderRequest{Category: cInverse, Symbol: "BTCUSD", Side: "Buy", OrderType: "Limit", Quantity: 1, BBOSideType: "Counterparty", BBOLevel: 5}},
		{name: "spot limit order at a best bid or offer price", req: &PlaceOrderRequest{Category: cSpot, Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 1, BBOSideType: "Queue", BBOLevel: 1}, err: order.ErrPriceMustBeSetIfLimitOrder},
		{name: "option limit order at a best bid or offer price", req: &PlaceOrderRequest{Category: cOption, Symbol: "BTC-26NOV24-92000-C", Side: "Buy", OrderType: "Limit", Quantity: 1, BBOSideType: "Queue", BBOLevel: 1, OrderLinkID: "option-test-01"}, err: order.ErrPriceMustBeSetIfLimitOrder},
		{name: "option limit order at an implied volatility without an order link ID", req: &PlaceOrderRequest{Category: cOption, Symbol: "BTC-26NOV24-92000-C", Side: "Buy", OrderType: "Limit", Quantity: 1, OrderImpliedVolatility: 0.1}, err: errOrderLinkIDMissing},
		{name: "option limit order at an implied volatility", req: &PlaceOrderRequest{Category: cOption, Symbol: "BTC-26NOV24-92000-C", Side: "Buy", OrderType: "Limit", Quantity: 1, OrderImpliedVolatility: 0.1, OrderLinkID: "option-test-01"}},
		{name: "option limit order at a negative implied volatility", req: &PlaceOrderRequest{Category: cOption, Symbol: "BTC-26NOV24-92000-C", Side: "Buy", OrderType: "Limit", Quantity: 1, OrderImpliedVolatility: -0.1, OrderLinkID: "option-test-01"}, err: order.ErrPriceMustBeSetIfLimitOrder},
		{name: "linear limit order at an implied volatility", req: &PlaceOrderRequest{Category: cLinear, Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 1, OrderImpliedVolatility: 0.1}, err: order.ErrPriceMustBeSetIfLimitOrder},
		{name: "spot limit take profit without its limit price", req: &PlaceOrderRequest{Category: cSpot, Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 1, Price: 25000, TakeProfit: 28000, TPOrderType: "Limit", StopLoss: 20000, SLOrderType: "Limit", SLLimitPrice: 19500}, err: errLimitPriceRequired, names: "take profit"},
		{name: "spot limit stop loss without its limit price", req: &PlaceOrderRequest{Category: cSpot, Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 1, Price: 25000, TakeProfit: 28000, TPOrderType: "Limit", TPLimitPrice: 28500, StopLoss: 20000, SLOrderType: "Limit"}, err: errLimitPriceRequired, names: "stop loss"},
		{name: "spot limit take profit and stop loss", req: &PlaceOrderRequest{Category: cSpot, Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 1, Price: 25000, TakeProfit: 28000, TPOrderType: "Limit", TPLimitPrice: 28500, StopLoss: 20000, SLOrderType: "Limit", SLLimitPrice: 19500}},
		{name: "linear limit take profit without a TP/SL mode", req: &PlaceOrderRequest{Category: cLinear, Symbol: "BTCUSDT", Side: "Buy", OrderType: "Market", Quantity: 1, TakeProfit: 28000, TPOrderType: "Limit", TPLimitPrice: 28500}, err: errPartialModeRequired, names: "take profit"},
		{name: "inverse limit stop loss in Full TP/SL mode", req: &PlaceOrderRequest{Category: cInverse, Symbol: "BTCUSD", Side: "Buy", OrderType: "Market", Quantity: 1, TakeProfitStopLossMode: "Full", StopLoss: 20000, SLOrderType: "Limit", SLLimitPrice: 19500}, err: errPartialModeRequired, names: "stop loss"},
		{name: "linear limit take profit and stop loss in Partial TP/SL mode", req: &PlaceOrderRequest{Category: cLinear, Symbol: "BTCUSDT", Side: "Buy", OrderType: "Market", Quantity: 1, TakeProfitStopLossMode: "Partial", TakeProfit: 28000, TPOrderType: "Limit", TPLimitPrice: 28500, StopLoss: 20000, SLOrderType: "Limit", SLLimitPrice: 19500}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.req.Validate()
			assert.ErrorIs(t, err, tc.err, "Validate should return the expected error")
			if tc.names != "" {
				assert.ErrorContains(t, err, tc.names, "Validate should name the take profit or stop loss it refuses")
			}
		})
	}
}

func TestCheckLimitTakeProfitStopLoss(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		category   string
		mode       string
		orderType  string
		price      float64
		limitPrice float64
		err        error
	}{
		{name: "spot limit order", category: cSpot, orderType: "Limit", price: 28000, limitPrice: 28500},
		{name: "spot limit order with a limit price below one", category: cSpot, orderType: "Limit", price: 0.4, limitPrice: 0.5},
		{name: "spot limit order without a limit price", category: cSpot, orderType: "Limit", price: 28000, err: errLimitPriceRequired},
		{name: "spot limit order with a negative limit price", category: cSpot, orderType: "Limit", price: 28000, limitPrice: -1, err: errLimitPriceRequired},
		{name: "spot market order", category: cSpot, orderType: "Market", price: 28000},
		{name: "spot order of the default type", category: cSpot, price: 28000},
		{name: "spot limit order without a trigger price", category: cSpot, orderType: "Limit"},
		{name: "linear limit order in Partial mode", category: cLinear, mode: "Partial", orderType: "Limit", price: 28000, limitPrice: 28500},
		{name: "linear limit order in Partial mode without a limit price, left to Bybit", category: cLinear, mode: "Partial", orderType: "Limit", price: 28000},
		{name: "linear limit order in Full mode", category: cLinear, mode: "Full", orderType: "Limit", price: 28000, limitPrice: 28500, err: errPartialModeRequired},
		{name: "linear limit order without a mode", category: cLinear, orderType: "Limit", price: 28000, limitPrice: 28500, err: errPartialModeRequired},
		{name: "linear limit order without a mode or a limit price", category: cLinear, orderType: "Limit", price: 28000, err: errPartialModeRequired},
		{name: "linear market order in Full mode", category: cLinear, mode: "Full", orderType: "Market", price: 28000},
		{name: "linear order of the default type without a mode", category: cLinear, price: 28000},
		{name: "linear limit order without a trigger price or a mode", category: cLinear, orderType: "Limit"},
		{name: "inverse limit order in Partial mode", category: cInverse, mode: "Partial", orderType: "Limit", price: 28000, limitPrice: 28500},
		{name: "inverse limit order without a mode", category: cInverse, orderType: "Limit", price: 28000, limitPrice: 28500, err: errPartialModeRequired},
		{name: "option limit order", category: cOption, orderType: "Limit", price: 700},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIs(t, checkLimitTakeProfitStopLoss(tc.category, tc.mode, tc.orderType, tc.price, tc.limitPrice), tc.err, "checkLimitTakeProfitStopLoss should return the expected error")
		})
	}
}

func TestPlaceOrderRequestPayload(t *testing.T) {
	t.Parallel()
	_, err := (*PlaceOrderRequest)(nil).Payload()
	require.ErrorIs(t, err, common.ErrNilPointer, "Payload must reject a nil request")
	_, err = (&PlaceOrderRequest{}).Payload()
	require.ErrorIs(t, err, errCategoryNotSet, "Payload must validate the request")
	t.Run("spot limit take profit without its limit price", func(t *testing.T) {
		t.Parallel()
		body, err := (&PlaceOrderRequest{Category: cSpot, Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 1, Price: 25000, TakeProfit: 28000, TPOrderType: "Limit"}).Payload()
		require.ErrorIs(t, err, errLimitPriceRequired, "Payload must reject a limit take profit without its limit price")
		assert.Nil(t, body, "Payload should return no body for an order it rejects")
	})
	for _, tc := range []struct {
		name string
		req  *PlaceOrderRequest
		exp  map[string]any
	}{
		{name: "required parameters alone", req: &PlaceOrderRequest{Category: cLinear, Symbol: "BTCUSDT", Side: "Buy", OrderType: "Market", Quantity: 0.01}, exp: map[string]any{"category": "linear", "symbol": "BTCUSDT", "side": "Buy", "orderType": "Market", "qty": "0.01"}},
		{
			name: "numbers with decimals, and a trigger direction unlike the position index",
			req: &PlaceOrderRequest{
				Category: cLinear, Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 0.01, SlippageTolerance: 0.25, Price: 28000.5,
				TriggerDirection: 2, TriggerPrice: 28100.5, OrderImpliedVolatility: 0.125, PositionIndex: 1, TakeProfit: 35000.5, StopLoss: 27000.5,
				TakeProfitStopLossMode: "Partial", TPLimitPrice: 34900.5, SLLimitPrice: 26900.5, TPOrderType: "Limit", SLOrderType: "Limit",
			},
			exp: map[string]any{
				"category": "linear", "symbol": "BTCUSDT", "side": "Buy", "orderType": "Limit", "qty": "0.01", "slippageTolerance": "0.25",
				"price": "28000.5", "triggerDirection": uint64(2), "triggerPrice": "28100.5", "orderIv": "0.125", "positionIdx": uint64(1),
				"takeProfit": "35000.5", "stopLoss": "27000.5", "tpslMode": "Partial", "tpLimitPrice": "34900.5", "slLimitPrice": "26900.5",
				"tpOrderType": "Limit", "slOrderType": "Limit",
			},
		},
		{name: "market order with a limit take profit", req: &PlaceOrderRequest{Category: cLinear, Symbol: "BTCUSDT", Side: "Buy", OrderType: "Market", Quantity: 0.01, TakeProfit: 35000, StopLoss: 27000, TakeProfitStopLossMode: "Partial", TPLimitPrice: 34900, TPOrderType: "Limit", SLOrderType: "Market"}, exp: map[string]any{"category": "linear", "symbol": "BTCUSDT", "side": "Buy", "orderType": "Market", "qty": "0.01", "takeProfit": "35000", "stopLoss": "27000", "tpslMode": "Partial", "tpLimitPrice": "34900", "tpOrderType": "Limit", "slOrderType": "Market"}},
		{name: "reduce-only alone", req: &PlaceOrderRequest{Category: cLinear, Symbol: "BTCUSDT", Side: "Sell", OrderType: "Market", Quantity: 0.01, ReduceOnly: true}, exp: map[string]any{"category": "linear", "symbol": "BTCUSDT", "side": "Sell", "orderType": "Market", "qty": "0.01", "reduceOnly": true}},
		{name: "market maker protection alone", req: &PlaceOrderRequest{Category: cOption, Symbol: "BTC-24SEP27-170000-C-USDT", Side: "Sell", OrderType: "Limit", Quantity: 0.01, Price: 700, OrderLinkID: "option-test-01", MarketMakerProtection: true}, exp: map[string]any{"category": "option", "symbol": "BTC-24SEP27-170000-C-USDT", "side": "Sell", "orderType": "Limit", "qty": "0.01", "price": "700", "orderLinkId": "option-test-01", "mmp": true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body, err := tc.req.Payload()
			require.NoError(t, err, "Payload must not error")
			assert.Equal(t, tc.exp, body, "Payload should send each parameter the order sets in full and leave out the rest")
		})
	}

	r := &PlaceOrderRequest{
		Category: cLinear, Symbol: "BTCUSDT", IsLeverage: true, Side: "Buy", OrderType: "Limit", Quantity: 0.01,
		MarketUnit: "baseCoin", SlippageToleranceType: "Percent", SlippageTolerance: 0.5,
		Price: 28000, TriggerDirection: 1, OrderFilter: "Order", TriggerPrice: 27500, TriggerBy: "MarkPrice",
		OrderImpliedVolatility: 0.1, TimeInForce: "GTC", PositionIndex: 1, OrderLinkID: "usdt-test-03",
		TakeProfit: 35000, StopLoss: 27000, TPTriggerBy: "LastPrice", SLTriggerBy: "IndexPrice", ReduceOnly: true,
		CloseOnTrigger: true, SelfMatchPreventionType: "CancelMaker", MarketMakerProtection: true, TakeProfitStopLossMode: "Partial", TPLimitPrice: 36000,
		SLLimitPrice: 26500, TPOrderType: "Limit", SLOrderType: "Limit", BBOSideType: "Queue", BBOLevel: 2,
	}
	exp := map[string]any{
		"category": "linear", "symbol": "BTCUSDT", "isLeverage": 1, "side": "Buy", "orderType": "Limit", "qty": "0.01",
		"marketUnit": "baseCoin", "slippageToleranceType": "Percent", "slippageTolerance": "0.5",
		"price": "28000", "triggerDirection": uint64(1), "orderFilter": "Order", "triggerPrice": "27500",
		"triggerBy": "MarkPrice", "orderIv": "0.1", "timeInForce": "GTC", "positionIdx": uint64(1),
		"orderLinkId": "usdt-test-03", "takeProfit": "35000", "stopLoss": "27000", "tpTriggerBy": "LastPrice",
		"slTriggerBy": "IndexPrice", "reduceOnly": true, "closeOnTrigger": true, "smpType": "CancelMaker", "mmp": true,
		"tpslMode": "Partial", "tpLimitPrice": "36000", "slLimitPrice": "26500", "tpOrderType": "Limit",
		"slOrderType": "Limit", "bboSideType": "Queue", "bboLevel": "2",
	}
	body, err := r.Payload()
	require.NoError(t, err, "Payload must not error")
	assert.Equal(t, exp, body, "Payload should send every supplied parameter")
}

func TestAmendOrder(t *testing.T) {
	t.Parallel()
	_, err := e.AmendOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "AmendOrder must reject a nil request")
	_, err = e.AmendOrder(t.Context(), &AmendOrderRequest{})
	require.ErrorIs(t, err, errCategoryNotSet, "AmendOrder must reject a request without a category")
	requireRefusal(t, func(ex *Exchange) error {
		_, err := ex.AmendOrder(t.Context(), &AmendOrderRequest{Category: cLinear, Symbol: "BTCUSDT", OrderID: "1", Quantity: 1})
		return err
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	cancel := 0.0
	result, err := e.AmendOrder(t.Context(), &AmendOrderRequest{Category: cLinear, Symbol: "ETHPERP", OrderLinkID: "linear-004", TriggerPrice: 1145, Quantity: 0.15, Price: 1050, TakeProfit: &cancel, StopLoss: &cancel})
	require.NoError(t, err, "AmendOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &OrderResponse{OrderID: "c6f055d9-7f21-4079-913d-e6523a9cfffa", OrderLinkID: "linear-004"}
		assert.Equal(t, exp, result, "AmendOrder should decode every field")
		return
	}
	assert.NotEmpty(t, result.OrderID, "AmendOrder should return the order ID")
}

func TestAmendOrderRequestValidate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		req  *AmendOrderRequest
		err  error
	}{
		{name: "nil", err: common.ErrNilPointer},
		{name: "no category", req: &AmendOrderRequest{}, err: errCategoryNotSet},
		{name: "no symbol", req: &AmendOrderRequest{Category: cSpot}, err: errSymbolMissing},
		{name: "no order ID", req: &AmendOrderRequest{Category: cSpot, Symbol: "BTCUSDT"}, err: errEitherOrderIDOROrderLinkIDRequired},
		{name: "order ID", req: &AmendOrderRequest{Category: cSpot, Symbol: "BTCUSDT", OrderID: "1321003749386327552"}},
		{name: "order link ID", req: &AmendOrderRequest{Category: cSpot, Symbol: "BTCUSDT", OrderLinkID: "spot-test-01"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIs(t, tc.req.Validate(), tc.err, "Validate should return the expected error")
		})
	}
}

func TestAmendOrderRequestPayload(t *testing.T) {
	t.Parallel()
	_, err := (*AmendOrderRequest)(nil).Payload()
	require.ErrorIs(t, err, common.ErrNilPointer, "Payload must reject a nil request")
	_, err = (&AmendOrderRequest{}).Payload()
	require.ErrorIs(t, err, errCategoryNotSet, "Payload must validate the request")

	for _, tc := range []struct {
		name string
		req  *AmendOrderRequest
		exp  map[string]any
	}{
		{name: "price alone, by order ID", req: &AmendOrderRequest{Category: cLinear, Symbol: "ETHUSDT", OrderID: "fd4300ae-7847-404e-b947-b46980a4d140", Price: 2450}, exp: map[string]any{"category": "linear", "symbol": "ETHUSDT", "orderId": "fd4300ae-7847-404e-b947-b46980a4d140", "price": "2450"}},
		{name: "quantity alone, by order link ID", req: &AmendOrderRequest{Category: cLinear, Symbol: "ETHUSDT", OrderLinkID: "test-000005", Quantity: 0.2}, exp: map[string]any{"category": "linear", "symbol": "ETHUSDT", "orderLinkId": "test-000005", "qty": "0.2"}},
		{name: "numbers with decimals", req: &AmendOrderRequest{Category: cLinear, Symbol: "ETHUSDT", OrderLinkID: "test-000005", OrderImpliedVolatility: 0.325, TriggerPrice: 2500.5, Quantity: 0.225, Price: 2450.5, TakeProfitStopLossMode: "Partial", TakeProfit: new(2600.25), StopLoss: new(2300.5), TPLimitPrice: 2590.5, SLLimitPrice: 2290.5}, exp: map[string]any{"category": "linear", "symbol": "ETHUSDT", "orderLinkId": "test-000005", "orderIv": "0.325", "triggerPrice": "2500.5", "qty": "0.225", "price": "2450.5", "tpslMode": "Partial", "takeProfit": "2600.25", "stopLoss": "2300.5", "tpLimitPrice": "2590.5", "slLimitPrice": "2290.5"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body, err := tc.req.Payload()
			require.NoError(t, err, "Payload must not error")
			assert.Equal(t, tc.exp, body, "Payload should leave out what the request does not set")
		})
	}

	takeProfit, stopLoss := 2600.5, 0.0
	r := &AmendOrderRequest{
		Category: cLinear, Symbol: "ETHUSDT", OrderID: "fd4300ae-7847-404e-b947-b46980a4d140",
		OrderLinkID: "test-000005", OrderImpliedVolatility: 0.3, TriggerPrice: 2500, Quantity: 0.2, Price: 2450,
		TakeProfitStopLossMode: "Partial", TakeProfit: &takeProfit, StopLoss: &stopLoss, TPTriggerBy: "MarkPrice",
		SLTriggerBy: "IndexPrice", TriggerBy: "LastPrice", TPLimitPrice: 2590, SLLimitPrice: 1450,
	}
	exp := map[string]any{
		"category": "linear", "symbol": "ETHUSDT", "orderId": "fd4300ae-7847-404e-b947-b46980a4d140",
		"orderLinkId": "test-000005", "orderIv": "0.3", "triggerPrice": "2500", "qty": "0.2", "price": "2450",
		"tpslMode": "Partial", "takeProfit": "2600.5", "stopLoss": "0", "tpTriggerBy": "MarkPrice",
		"slTriggerBy": "IndexPrice", "triggerBy": "LastPrice", "tpLimitPrice": "2590", "slLimitPrice": "1450",
	}
	body, err := r.Payload()
	require.NoError(t, err, "Payload must not error")
	assert.Equal(t, exp, body, "Payload should send every documented parameter, and a zero stop loss to cancel it")
}

func TestCancelTradeOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CancelTradeOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CancelTradeOrder must reject a nil request")
	_, err = e.CancelTradeOrder(t.Context(), &CancelOrderRequest{})
	require.ErrorIs(t, err, errCategoryNotSet, "CancelTradeOrder must reject a request without a category")
	requireRefusal(t, func(ex *Exchange) error {
		_, err := ex.CancelTradeOrder(t.Context(), &CancelOrderRequest{Category: cLinear, Symbol: "BTCUSDT", OrderID: "1"})
		return err
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ensureWriteTestPairs(t)
	for _, tc := range []struct {
		name string
		req  *CancelOrderRequest
		exp  *OrderResponse
	}{
		{
			name: "option by order ID",
			req:  &CancelOrderRequest{Category: cOption, Symbol: optionsTradablePair.String(), OrderID: "c6f055d9-7f21-4079-913d-e6523a9cfffa"},
			exp:  &OrderResponse{OrderID: "c6f055d9-7f21-4079-913d-e6523a9cfffa", OrderLinkID: "option-test-001"},
		},
		{
			name: "spot TP/SL order by order link ID",
			req:  &CancelOrderRequest{Category: cSpot, Symbol: "BTCUSDT", OrderLinkID: "spot-test-02", OrderFilter: "tpslOrder"},
			exp:  &OrderResponse{OrderID: "1321003749386327553", OrderLinkID: "spot-test-02"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.CancelTradeOrder(t.Context(), tc.req)
			require.NoError(t, err, "CancelTradeOrder must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "CancelTradeOrder should decode every field")
				return
			}
			assert.NotEmpty(t, result.OrderID, "CancelTradeOrder should return the order ID")
		})
	}
}

func TestCancelOrderRequestValidate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		req  *CancelOrderRequest
		err  error
	}{
		{name: "nil", err: common.ErrNilPointer},
		{name: "no category", req: &CancelOrderRequest{}, err: errCategoryNotSet},
		{name: "no symbol", req: &CancelOrderRequest{Category: cSpot}, err: errSymbolMissing},
		{name: "no order ID", req: &CancelOrderRequest{Category: cSpot, Symbol: "BTCUSDT"}, err: errEitherOrderIDOROrderLinkIDRequired},
		{name: "order ID", req: &CancelOrderRequest{Category: cSpot, Symbol: "BTCUSDT", OrderID: "1321003749386327552"}},
		{name: "order link ID", req: &CancelOrderRequest{Category: cSpot, Symbol: "BTCUSDT", OrderLinkID: "spot-test-01"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIs(t, tc.req.Validate(), tc.err, "Validate should return the expected error")
		})
	}
}

func TestCancelOrderRequestPayload(t *testing.T) {
	t.Parallel()
	_, err := (*CancelOrderRequest)(nil).Payload()
	require.ErrorIs(t, err, common.ErrNilPointer, "Payload must reject a nil request")
	_, err = (&CancelOrderRequest{}).Payload()
	require.ErrorIs(t, err, errCategoryNotSet, "Payload must validate the request")

	for _, tc := range []struct {
		name string
		req  *CancelOrderRequest
		exp  map[string]any
	}{
		{name: "order ID alone", req: &CancelOrderRequest{Category: cSpot, Symbol: "BTCUSDT", OrderID: "1321003749386327553"}, exp: map[string]any{"category": "spot", "symbol": "BTCUSDT", "orderId": "1321003749386327553"}},
		{name: "order link ID alone", req: &CancelOrderRequest{Category: cSpot, Symbol: "BTCUSDT", OrderLinkID: "spot-test-02"}, exp: map[string]any{"category": "spot", "symbol": "BTCUSDT", "orderLinkId": "spot-test-02"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body, err := tc.req.Payload()
			require.NoError(t, err, "Payload must not error")
			assert.Equal(t, tc.exp, body, "Payload should leave out what the request does not set")
		})
	}

	r := &CancelOrderRequest{Category: cSpot, Symbol: "BTCUSDT", OrderID: "1321003749386327553", OrderLinkID: "spot-test-02", OrderFilter: "tpslOrder"}
	exp := map[string]any{"category": "spot", "symbol": "BTCUSDT", "orderId": "1321003749386327553", "orderLinkId": "spot-test-02", "orderFilter": "tpslOrder"}
	body, err := r.Payload()
	require.NoError(t, err, "Payload must not error")
	assert.Equal(t, exp, body, "Payload should send every documented parameter")
}

func TestGetOpenOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetOpenOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetOpenOrders must reject a nil request")
	_, err = e.GetOpenOrders(t.Context(), &OpenOrdersRequest{})
	require.ErrorIs(t, err, errCategoryNotSet, "GetOpenOrders must reject a request without a category")
	ex := restReplyTestInstance(t, map[string]string{"/v5/order/realtime": `{"retCode":0,"retMsg":"OK","result":{"nextPageCursor":"","category":"","list":[]},"retExtInfo":{},"time":1760000000000}`})
	for _, tc := range []struct {
		name string
		req  *OpenOrdersRequest
		err  error
	}{
		{name: "linear orders without a symbol or coin", req: &OpenOrdersRequest{Category: cLinear}, err: errSymbolBaseCoinOrSettleCoinRequired},
		{name: "linear conditional orders without a symbol or coin", req: &OpenOrdersRequest{Category: cLinear, OrderFilter: "StopOrder"}, err: errSymbolBaseCoinOrSettleCoinRequired},
		{name: "next page of linear orders without a symbol or coin", req: &OpenOrdersRequest{Category: cLinear, OpenOnly: 1, OrderFilter: "Order", Limit: 50, Cursor: "page2"}, err: errSymbolBaseCoinOrSettleCoinRequired},
		{name: "linear orders of a symbol", req: &OpenOrdersRequest{Category: cLinear, Symbol: "BTCUSDT"}},
		{name: "linear orders of a base coin", req: &OpenOrdersRequest{Category: cLinear, BaseCoin: currency.BTC}},
		{name: "linear orders of a settle coin", req: &OpenOrdersRequest{Category: cLinear, SettleCoin: currency.USDT}},
		{name: "linear order by order ID", req: &OpenOrdersRequest{Category: cLinear, OrderID: "fd4300ae-7847-404e-b947-b46980a4d140"}},
		{name: "linear order by order link ID", req: &OpenOrdersRequest{Category: cLinear, OrderLinkID: "test-000005"}},
		{name: "linear order by order ID with OpenOnly set", req: &OpenOrdersRequest{Category: cLinear, OrderID: "fd4300ae-7847-404e-b947-b46980a4d140", OpenOnly: 1}},
		{name: "linear order by order link ID with OpenOnly set", req: &OpenOrdersRequest{Category: cLinear, OrderLinkID: "test-000005", OpenOnly: 1}},
		{name: "linear orders of a base coin and a settle coin", req: &OpenOrdersRequest{Category: cLinear, BaseCoin: currency.BTC, SettleCoin: currency.USDT}},
		{name: "inverse orders without a symbol or coin", req: &OpenOrdersRequest{Category: cInverse}},
		{name: "option orders without a symbol or coin", req: &OpenOrdersRequest{Category: cOption}},
		{name: "spot orders without a symbol or coin", req: &OpenOrdersRequest{Category: cSpot}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := ex.GetOpenOrders(t.Context(), tc.req)
			assert.ErrorIs(t, err, tc.err, "GetOpenOrders should return the expected error")
		})
	}
	t.Run("a reduce-only order that does not close on trigger", func(t *testing.T) {
		t.Parallel()
		ex := restReplyTestInstance(t, map[string]string{"/v5/order/realtime": `{"retCode":0,"result":{"list":[{"reduceOnly":true,"closeOnTrigger":false}]}}`})
		result, err := ex.GetOpenOrders(t.Context(), &OpenOrdersRequest{Category: cLinear, Symbol: "BTCUSDT"})
		require.NoError(t, err, "GetOpenOrders must not error")
		assert.Equal(t, []OpenOrder{{ReduceOnly: true}}, result.List, "GetOpenOrders should read the order as reduce-only")
	})
	t.Run("filtered linear orders of a base coin", func(t *testing.T) {
		t.Parallel()
		requireQuery(t, "baseCoin=BTC&category=linear&orderFilter=Order", func(ex *Exchange) error {
			_, err := ex.GetOpenOrders(t.Context(), &OpenOrdersRequest{Category: cLinear, BaseCoin: currency.BTC, OrderFilter: "Order"})
			return err
		})
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	for _, tc := range []struct {
		name string
		req  *OpenOrdersRequest
		// mockOnly marks requests with a placeholder cursor that Bybit could reject live
		mockOnly bool
		exp      *OpenOrdersResponse
	}{
		{
			name: "spot open orders",
			req:  &OpenOrdersRequest{Category: cSpot},
			exp: &OpenOrdersResponse{
				Category:       "spot",
				NextPageCursor: "page_args1321003749386327553",
				List: []OpenOrder{
					{
						OrderID:                    "1321003749386327552",
						OrderLinkID:                "spot-test-01",
						Symbol:                     "BTCUSDT",
						Price:                      15600,
						Quantity:                   0.1,
						Side:                       "Buy",
						IsLeverage:                 "1",
						OrderStatus:                "PartiallyFilled",
						CancelType:                 "UNKNOWN",
						RejectReason:               "EC_NoError",
						AveragePrice:               15600,
						LeavesQuantity:             0.06,
						LeavesValue:                936,
						CumulativeExecutedQuantity: 0.04,
						CumulativeExecutedValue:    624,
						CumulativeExecutedFee:      0.00004,
						TimeInForce:                "GTC",
						OrderType:                  "Limit",
						BasePrice:                  15610.5,
						SelfMatchPreventionType:    "None",
						CreatedTime:                types.Time(time.UnixMilli(1684738540559)),
						UpdatedTime:                types.Time(time.UnixMilli(1684738540561)),
						CumulativeFeeDetail: map[currency.Code]types.Number{
							currency.BTC: 0.00004,
						},
					},
					{
						OrderID:                 "1321003749386327553",
						OrderLinkID:             "spot-test-02",
						Symbol:                  "BTCUSDT",
						Quantity:                0.05,
						Side:                    "Sell",
						IsLeverage:              "0",
						OrderStatus:             "Untriggered",
						CancelType:              "UNKNOWN",
						RejectReason:            "EC_NoError",
						LeavesQuantity:          0.05,
						LeavesValue:             825,
						TimeInForce:             "GTC",
						OrderType:               "Limit",
						StopOrderType:           "OcoOrder",
						TakeProfit:              16400,
						StopLoss:                15000,
						OCOTriggerBy:            "OcoTriggerByUnknown",
						TPLimitPrice:            16500,
						SLLimitPrice:            14900,
						BasePrice:               15610.5,
						SelfMatchPreventionType: "None",
						CreatedTime:             types.Time(time.Unix(1684738600, 0)),
						UpdatedTime:             types.Time(time.Unix(1684738600, 0)),
						CumulativeFeeDetail:     map[currency.Code]types.Number{},
					},
				},
			},
		},
		{
			name: "spot closed order by order link ID",
			req:  &OpenOrdersRequest{Category: cSpot, OrderLinkID: "spot-test-04", OpenOnly: 1, OrderFilter: "Order", Limit: 1},
			exp: &OpenOrdersResponse{
				Category: "spot",
				List: []OpenOrder{
					{
						OrderID:                    "1321003749386327560",
						OrderLinkID:                "spot-test-04",
						Symbol:                     "BTCUSDT",
						Quantity:                   0.002,
						Side:                       "Buy",
						IsLeverage:                 "0",
						OrderStatus:                "Filled",
						CancelType:                 "UNKNOWN",
						RejectReason:               "EC_NoError",
						AveragePrice:               15620.5,
						CumulativeExecutedQuantity: 0.002,
						CumulativeExecutedValue:    31.241,
						CumulativeExecutedFee:      0.000002,
						TimeInForce:                "IOC",
						OrderType:                  "Market",
						MarketUnit:                 "baseCoin",
						BasePrice:                  15619,
						SelfMatchPreventionType:    "None",
						CreatedTime:                types.Time(time.Unix(1684738700, 0)),
						UpdatedTime:                types.Time(time.UnixMilli(1684738700003)),
						CumulativeFeeDetail: map[currency.Code]types.Number{
							currency.BTC: 0.000002,
						},
					},
				},
			},
		},
		{
			name:     "linear by symbol, base coin and settle coin",
			req:      &OpenOrdersRequest{Category: cLinear, Symbol: "ETHUSDT", BaseCoin: currency.ETH, SettleCoin: currency.USDT, Limit: 2, Cursor: "page2"},
			mockOnly: true,
			exp: &OpenOrdersResponse{
				Category:       "linear",
				NextPageCursor: "page3",
				List: []OpenOrder{
					{
						OrderID:                    "fd4300ae-7847-404e-b947-b46980a4d140",
						OrderLinkID:                "test-000005",
						ParentOrderLinkID:          "test-000004",
						Symbol:                     "ETHUSDT",
						Price:                      2450,
						Quantity:                   0.1,
						Side:                       "Sell",
						PositionIndex:              1,
						OrderStatus:                "Untriggered",
						CreateType:                 "CreateByPartialTakeProfit",
						CancelType:                 "UNKNOWN",
						RejectReason:               "EC_NoError",
						LeavesQuantity:             0.1,
						LeavesValue:                245,
						TimeInForce:                "GTC",
						OrderType:                  "Limit",
						StopOrderType:              "PartialTakeProfit",
						TriggerPrice:               2500,
						TakeProfitStopLossMode:     "Partial",
						TriggerDirection:           1,
						TriggerBy:                  "LastPrice",
						LastPriceOnCreated:         1600.05,
						ReduceOnly:                 true,
						CloseOnTrigger:             true,
						SelfMatchPreventionType:    "CancelMaker",
						SelfMatchPreventionGroup:   12,
						SelfMatchPreventionOrderID: "5ab0f1d4-b25c-4d2f-a0f7-6c4f0e8d1e2a",
						CreatedTime:                types.Time(time.UnixMilli(1684738540600)),
						UpdatedTime:                types.Time(time.UnixMilli(1684738540600)),
						CumulativeFeeDetail:        map[currency.Code]types.Number{},
					},
					{
						OrderID:                    "5bf6aa3e-0c07-4a1f-a3a3-1cb5e3bf8f30",
						OrderLinkID:                "test-000004",
						Symbol:                     "ETHUSDT",
						Price:                      1600,
						Quantity:                   0.2,
						Side:                       "Buy",
						PositionIndex:              1,
						OrderStatus:                "PartiallyFilled",
						CreateType:                 "CreateByUser",
						CancelType:                 "UNKNOWN",
						RejectReason:               "EC_NoError",
						AveragePrice:               1600,
						LeavesQuantity:             0.1,
						LeavesValue:                160,
						CumulativeExecutedQuantity: 0.1,
						CumulativeExecutedValue:    160,
						CumulativeExecutedFee:      0.0352,
						TimeInForce:                "GTC",
						OrderType:                  "Limit",
						StopOrderType:              "UNKNOWN",
						TakeProfit:                 2500,
						StopLoss:                   1500,
						TakeProfitStopLossMode:     "Partial",
						TPLimitPrice:               2450,
						SLLimitPrice:               1450,
						TPTriggerBy:                "LastPrice",
						SLTriggerBy:                "MarkPrice",
						TriggerBy:                  "UNKNOWN",
						LastPriceOnCreated:         1600.05,
						SelfMatchPreventionType:    "None",
						CreatedTime:                types.Time(time.UnixMilli(1684738540559)),
						UpdatedTime:                types.Time(time.UnixMilli(1684738540600)),
						CumulativeFeeDetail: map[currency.Code]types.Number{
							currency.USDT: 0.0352,
						},
					},
				},
			},
		},
		{
			name: "option by order ID",
			req:  &OpenOrdersRequest{Category: cOption, BaseCoin: currency.BTC, OrderID: "8d3a3cbd-14ac-4f3e-a72b-3a5b1a4d1f9a"},
			exp: &OpenOrdersResponse{
				Category: "option",
				List: []OpenOrder{
					{
						OrderID:                    "8d3a3cbd-14ac-4f3e-a72b-3a5b1a4d1f9a",
						OrderLinkID:                "option-test-001",
						BlockTradeID:               "1a82e5801af74b67b7ad71ba00a7391a",
						Symbol:                     "BTC-26NOV24-92000-C",
						Price:                      3500,
						Quantity:                   0.5,
						Side:                       "Buy",
						OrderStatus:                "PartiallyFilled",
						CreateType:                 "CreateByUser",
						CancelType:                 "UNKNOWN",
						RejectReason:               "EC_NoError",
						AveragePrice:               3500,
						LeavesQuantity:             0.2,
						LeavesValue:                700,
						CumulativeExecutedQuantity: 0.3,
						CumulativeExecutedValue:    1050,
						CumulativeExecutedFee:      0.6,
						TimeInForce:                "GTC",
						OrderType:                  "Limit",
						StopOrderType:              "UNKNOWN",
						OrderImpliedVolatility:     0.48,
						LastPriceOnCreated:         3480,
						PlaceType:                  "iv",
						SelfMatchPreventionType:    "None",
						CreatedTime:                types.Time(time.Unix(1731900000, 0)),
						UpdatedTime:                types.Time(time.Unix(1731900005, 0)),
					},
				},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.mockOnly && !sendsReplayInputs(e) {
				t.Skip("request carries a placeholder cursor")
			}
			result, err := e.GetOpenOrders(t.Context(), tc.req)
			require.NoError(t, err, "GetOpenOrders must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetOpenOrders should decode every field")
				return
			}
			assert.Equal(t, tc.req.Category, result.Category, "GetOpenOrders should return the requested category")
		})
	}
}

func TestCancelAllTradeOrders(t *testing.T) {
	t.Parallel()
	_, err := e.CancelAllTradeOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CancelAllTradeOrders must reject a nil request")
	_, err = e.CancelAllTradeOrders(t.Context(), &CancelAllOrdersRequest{})
	require.ErrorIs(t, err, errCategoryNotSet, "CancelAllTradeOrders must reject a request without a category")
	ex := restReplyTestInstance(t, map[string]string{"/v5/order/cancel-all": `{"retCode":0,"retMsg":"OK","result":{"list":[],"success":"1"},"retExtInfo":{},"time":1760000000000}`})
	for _, tc := range []struct {
		name string
		req  *CancelAllOrdersRequest
		err  error
	}{
		{name: "linear orders without a symbol or coin", req: &CancelAllOrdersRequest{Category: cLinear}, err: errSymbolBaseCoinOrSettleCoinRequired},
		{name: "inverse orders without a symbol or coin", req: &CancelAllOrdersRequest{Category: cInverse}, err: errSymbolBaseCoinOrSettleCoinRequired},
		{name: "inverse conditional orders without a symbol or coin", req: &CancelAllOrdersRequest{Category: cInverse, OrderFilter: "StopOrder", StopOrderType: "Stop"}, err: errSymbolBaseCoinOrSettleCoinRequired},
		{name: "linear orders of a symbol", req: &CancelAllOrdersRequest{Category: cLinear, Symbol: "BTCUSDT"}},
		{name: "linear orders of a base coin", req: &CancelAllOrdersRequest{Category: cLinear, BaseCoin: currency.BTC}},
		{name: "linear orders of a settle coin", req: &CancelAllOrdersRequest{Category: cLinear, SettleCoin: currency.USDT}},
		{name: "linear orders of a base coin and a settle coin", req: &CancelAllOrdersRequest{Category: cLinear, BaseCoin: currency.BTC, SettleCoin: currency.USDT}},
		{name: "inverse orders of a symbol", req: &CancelAllOrdersRequest{Category: cInverse, Symbol: "BTCUSD"}},
		{name: "inverse orders of a base coin", req: &CancelAllOrdersRequest{Category: cInverse, BaseCoin: currency.BTC}},
		{name: "inverse orders of a settle coin", req: &CancelAllOrdersRequest{Category: cInverse, SettleCoin: currency.BTC}},
		{name: "option orders without a symbol or coin", req: &CancelAllOrdersRequest{Category: cOption}},
		{name: "spot orders without a symbol or coin", req: &CancelAllOrdersRequest{Category: cSpot}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := ex.CancelAllTradeOrders(t.Context(), tc.req)
			assert.ErrorIs(t, err, tc.err, "CancelAllTradeOrders should return the expected error")
		})
	}
	requireRefusal(t, func(ex *Exchange) error {
		_, err := ex.CancelAllTradeOrders(t.Context(), &CancelAllOrdersRequest{Category: cSpot})
		return err
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	for _, tc := range []struct {
		name string
		req  *CancelAllOrdersRequest
		exp  *CancelAllOrdersResponse
	}{
		{
			name: "every option order",
			req:  &CancelAllOrdersRequest{Category: cOption},
			exp: &CancelAllOrdersResponse{
				List:    []OrderResponse{{OrderID: "8d3a3cbd-14ac-4f3e-a72b-3a5b1a4d1f9a", OrderLinkID: "option-test-001"}},
				Success: true,
			},
		},
		{
			name: "linear conditional orders",
			req:  &CancelAllOrdersRequest{Category: cLinear, Symbol: "BTCUSDT", BaseCoin: currency.BTC, SettleCoin: currency.USDT, OrderFilter: "StopOrder", StopOrderType: "Stop"},
			exp: &CancelAllOrdersResponse{
				List: []OrderResponse{
					{
						OrderID:     "1616024329462743808",
						OrderLinkID: "1616024329462743809",
					},
					{
						OrderID:     "1616024287544869632",
						OrderLinkID: "1616024287544869633",
					},
				},
				Success: true,
			},
		},
		{
			name: "spot TP/SL orders",
			req:  &CancelAllOrdersRequest{Category: cSpot, OrderFilter: "tpslOrder"},
			exp: &CancelAllOrdersResponse{
				List:    []OrderResponse{{OrderID: "1321003749386327553", OrderLinkID: "spot-test-02"}},
				Success: true,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.CancelAllTradeOrders(t.Context(), tc.req)
			require.NoError(t, err, "CancelAllTradeOrders must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "CancelAllTradeOrders should decode every field")
				return
			}
			assert.True(t, result.Success.Bool(), "CancelAllTradeOrders should succeed")
		})
	}
}

func TestGetTradeOrderHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetTradeOrderHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetTradeOrderHistory must reject a nil request")
	_, err = e.GetTradeOrderHistory(t.Context(), &OrderHistoryRequest{})
	require.ErrorIs(t, err, errCategoryNotSet, "GetTradeOrderHistory must reject a request without a category")
	_, err = e.GetTradeOrderHistory(t.Context(), &OrderHistoryRequest{Category: cSpot, StartTime: time.UnixMilli(1788739200000), EndTime: time.UnixMilli(1788220800000)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetTradeOrderHistory must reject a start time after the end time")
	t.Run("category alone", func(t *testing.T) {
		t.Parallel()
		requireQuery(t, "category=linear", func(ex *Exchange) error {
			_, err := ex.GetTradeOrderHistory(t.Context(), &OrderHistoryRequest{Category: cLinear})
			return err
		})
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	for _, tc := range []struct {
		name string
		req  *OrderHistoryRequest
		// mockOnly marks requests with a placeholder cursor that Bybit could reject live
		mockOnly bool
		exp      *OrderHistoryResponse
	}{
		{
			name: "spot conditional orders in a window",
			req:  &OrderHistoryRequest{Category: cSpot, Symbol: "BTCUSDT", BaseCoin: currency.BTC, OrderFilter: "StopOrder", StartTime: time.UnixMilli(1788220800000), EndTime: time.UnixMilli(1788739200000), Limit: 50},
			exp: &OrderHistoryResponse{
				Category:       "spot",
				NextPageCursor: "page_token1321003749386327571",
				List: []HistoricalOrder{
					{
						OrderID:                    "1321003749386327570",
						OrderLinkID:                "spot-test-05",
						Symbol:                     "BTCUSDT",
						Quantity:                   0.004,
						Side:                       "Buy",
						IsLeverage:                 "1",
						OrderStatus:                "Filled",
						CancelType:                 "UNKNOWN",
						RejectReason:               "EC_NoError",
						AveragePrice:               15640,
						CumulativeExecutedQuantity: 0.004,
						CumulativeExecutedValue:    62.56,
						CumulativeExecutedFee:      0.000004,
						TimeInForce:                "IOC",
						OrderType:                  "Market",
						StopOrderType:              "Stop",
						MarketUnit:                 "baseCoin",
						TriggerPrice:               15630,
						TriggerDirection:           1,
						BasePrice:                  15500,
						SelfMatchPreventionType:    "None",
						CreatedTime:                types.Time(time.Unix(1788300000, 0)),
						UpdatedTime:                types.Time(time.UnixMilli(1788300000002)),
						CumulativeFeeDetail: map[currency.Code]types.Number{
							currency.BTC: 0.000004,
						},
						SlippageToleranceType:                 "Percent",
						SlippageTolerance:                     0.5,
						ExtraFees:                             "[{\"feeCoin\":\"USDT\",\"feeType\":\"GST\",\"subFeeType\":\"IND_GST\",\"feeRate\":\"0.0000675\",\"fee\":\"0.0042\"}]",
						RetailPriceImprovementTakerAccess:     true,
						RetailPriceImprovementMatchedQuantity: 0.001,
					},
					{
						OrderID:                 "1321003749386327571",
						OrderLinkID:             "spot-test-06",
						Symbol:                  "BTCUSDT",
						Price:                   16000,
						Quantity:                0.01,
						Side:                    "Sell",
						IsLeverage:              "0",
						OrderStatus:             "Deactivated",
						CancelType:              "UNKNOWN",
						RejectReason:            "EC_NoError",
						LeavesQuantity:          0.01,
						LeavesValue:             160,
						TimeInForce:             "GTC",
						OrderType:               "Limit",
						StopOrderType:           "Stop",
						TriggerPrice:            15900,
						TriggerDirection:        2,
						BasePrice:               15610.5,
						SelfMatchPreventionType: "None",
						CreatedTime:             types.Time(time.Unix(1788300100, 0)),
						UpdatedTime:             types.Time(time.Unix(1788390100, 0)),
						CumulativeFeeDetail:     map[currency.Code]types.Number{},
						SlippageToleranceType:   "UNKNOWN",
					},
				},
			},
		},
		{
			name: "spot OCO order by order link ID",
			req:  &OrderHistoryRequest{Category: cSpot, OrderFilter: "OcoOrder", OrderLinkID: "spot-test-02"},
			exp: &OrderHistoryResponse{
				Category: "spot",
				List: []HistoricalOrder{
					{
						OrderID:                    "1321003749386327553",
						OrderLinkID:                "spot-test-02",
						Symbol:                     "BTCUSDT",
						Quantity:                   0.05,
						Side:                       "Sell",
						IsLeverage:                 "0",
						OrderStatus:                "Filled",
						CancelType:                 "UNKNOWN",
						RejectReason:               "EC_NoError",
						AveragePrice:               16500,
						CumulativeExecutedQuantity: 0.05,
						CumulativeExecutedValue:    825,
						CumulativeExecutedFee:      0.825,
						TimeInForce:                "GTC",
						OrderType:                  "Limit",
						StopOrderType:              "OcoOrder",
						TakeProfit:                 16400,
						StopLoss:                   15000,
						OCOTriggerBy:               "OcoTriggerByTp",
						TPLimitPrice:               16500,
						SLLimitPrice:               14900,
						BasePrice:                  15610.5,
						SelfMatchPreventionType:    "None",
						CreatedTime:                types.Time(time.Unix(1684738600, 0)),
						UpdatedTime:                types.Time(time.Unix(1684740000, 0)),
						CumulativeFeeDetail: map[currency.Code]types.Number{
							currency.USDT: 0.825,
						},
						SlippageToleranceType: "UNKNOWN",
					},
				},
			},
		},
		{
			name:     "linear cancelled orders by settle coin",
			req:      &OrderHistoryRequest{Category: cLinear, SettleCoin: currency.USDT, OrderStatus: "Cancelled", Limit: 2, Cursor: "page2"},
			mockOnly: true,
			exp: &OrderHistoryResponse{
				Category:       "linear",
				NextPageCursor: "page3",
				List: []HistoricalOrder{
					{
						OrderID:                    "5bf6aa3e-0c07-4a1f-a3a3-1cb5e3bf8f30",
						OrderLinkID:                "test-000004",
						Symbol:                     "ETHUSDT",
						Price:                      1600,
						Quantity:                   0.2,
						Side:                       "Buy",
						PositionIndex:              1,
						OrderStatus:                "Cancelled",
						CreateType:                 "CreateByUser",
						CancelType:                 "CancelByUser",
						RejectReason:               "EC_NoError",
						AveragePrice:               1600,
						CumulativeExecutedQuantity: 0.1,
						CumulativeExecutedValue:    160,
						CumulativeExecutedFee:      0.0352,
						TimeInForce:                "GTC",
						OrderType:                  "Limit",
						StopOrderType:              "UNKNOWN",
						TakeProfit:                 2500,
						StopLoss:                   1500,
						TakeProfitStopLossMode:     "Partial",
						TPLimitPrice:               2450,
						SLLimitPrice:               1450,
						TPTriggerBy:                "LastPrice",
						SLTriggerBy:                "MarkPrice",
						TriggerBy:                  "UNKNOWN",
						LastPriceOnCreated:         1600.05,
						SelfMatchPreventionType:    "None",
						CreatedTime:                types.Time(time.UnixMilli(1684738540559)),
						UpdatedTime:                types.Time(time.Unix(1684738600, 0)),
						CumulativeFeeDetail: map[currency.Code]types.Number{
							currency.USDT: 0.0352,
						},
						SlippageToleranceType: "TickSize",
						SlippageTolerance:     5,
					},
					{
						OrderID:                    "fd4300ae-7847-404e-b947-b46980a4d140",
						OrderLinkID:                "test-000005",
						ParentOrderLinkID:          "test-000004",
						Symbol:                     "ETHUSDT",
						Price:                      2450,
						Quantity:                   0.1,
						Side:                       "Sell",
						PositionIndex:              1,
						OrderStatus:                "Cancelled",
						CreateType:                 "CreateByPartialTakeProfit",
						CancelType:                 "CancelByTpSlTsClear",
						RejectReason:               "EC_NoError",
						TimeInForce:                "GTC",
						OrderType:                  "Limit",
						StopOrderType:              "PartialTakeProfit",
						TriggerPrice:               2500,
						TakeProfitStopLossMode:     "Partial",
						TriggerDirection:           1,
						TriggerBy:                  "LastPrice",
						LastPriceOnCreated:         1600.05,
						ReduceOnly:                 true,
						CloseOnTrigger:             true,
						SelfMatchPreventionType:    "CancelMaker",
						SelfMatchPreventionGroup:   12,
						SelfMatchPreventionOrderID: "5ab0f1d4-b25c-4d2f-a0f7-6c4f0e8d1e2a",
						CreatedTime:                types.Time(time.UnixMilli(1684738540600)),
						UpdatedTime:                types.Time(time.UnixMilli(1684738600001)),
						CumulativeFeeDetail:        map[currency.Code]types.Number{},
						SlippageToleranceType:      "UNKNOWN",
					},
				},
			},
		},
		{
			name: "option order by order ID",
			req:  &OrderHistoryRequest{Category: cOption, BaseCoin: currency.BTC, OrderID: "8d3a3cbd-14ac-4f3e-a72b-3a5b1a4d1f9a", OrderLinkID: "option-test-001", OrderFilter: "Order"},
			exp: &OrderHistoryResponse{
				Category: "option",
				List: []HistoricalOrder{
					{
						OrderID:                    "8d3a3cbd-14ac-4f3e-a72b-3a5b1a4d1f9a",
						OrderLinkID:                "option-test-001",
						BlockTradeID:               "1a82e5801af74b67b7ad71ba00a7391a",
						Symbol:                     "BTC-26NOV24-92000-C",
						Price:                      3500,
						Quantity:                   0.5,
						Side:                       "Buy",
						OrderStatus:                "PartiallyFilled",
						CreateType:                 "CreateByUser",
						CancelType:                 "UNKNOWN",
						RejectReason:               "EC_NoError",
						AveragePrice:               3500,
						LeavesQuantity:             0.2,
						LeavesValue:                700,
						CumulativeExecutedQuantity: 0.3,
						CumulativeExecutedValue:    1050,
						CumulativeExecutedFee:      0.6,
						TimeInForce:                "GTC",
						OrderType:                  "Limit",
						StopOrderType:              "UNKNOWN",
						OrderImpliedVolatility:     0.48,
						LastPriceOnCreated:         3480,
						PlaceType:                  "iv",
						SelfMatchPreventionType:    "None",
						CreatedTime:                types.Time(time.Unix(1731900000, 0)),
						UpdatedTime:                types.Time(time.Unix(1731900005, 0)),
						SlippageToleranceType:      "UNKNOWN",
					},
				},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.mockOnly && !sendsReplayInputs(e) {
				t.Skip("request carries a placeholder cursor")
			}
			result, err := e.GetTradeOrderHistory(t.Context(), tc.req)
			require.NoError(t, err, "GetTradeOrderHistory must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetTradeOrderHistory should decode every field")
				return
			}
			assert.Equal(t, tc.req.Category, result.Category, "GetTradeOrderHistory should return the requested category")
		})
	}
}

func TestGetExecution(t *testing.T) {
	t.Parallel()
	_, err := e.GetExecution(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetExecution must reject a nil request")
	_, err = e.GetExecution(t.Context(), &ExecutionRequest{})
	require.ErrorIs(t, err, errCategoryNotSet, "GetExecution must reject a request without a category")
	_, err = e.GetExecution(t.Context(), &ExecutionRequest{Category: cSpot, StartTime: time.UnixMilli(1788307200000), EndTime: time.UnixMilli(1788220800000)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetExecution must reject a start time after the end time")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	for _, tc := range []struct {
		name string
		req  *ExecutionRequest
		// mockOnly marks requests with a placeholder cursor that Bybit could reject live
		mockOnly bool
		exp      *ExecutionResponse
	}{
		{
			name: "spot trades",
			req:  &ExecutionRequest{Category: cSpot, ExecutionType: "Trade"},
			exp: &ExecutionResponse{
				Category:       "spot",
				NextPageCursor: "132766%3A2%2C132766%3A2",
				List: []Execution{
					{
						Symbol:            "BTCUSDT",
						OrderID:           "1321003749386327552",
						OrderLinkID:       "spot-test-01",
						Side:              "Buy",
						OrderQuantity:     0.1,
						OrderType:         "Market",
						ExecutionFee:      0.0001,
						ExecutionID:       "2100000000041295316",
						ExecutionPrice:    15600.25,
						ExecutionQuantity: 0.1,
						ExecutionType:     "Trade",
						ExecutionValue:    1560.025,
						ExecutionTime:     types.Time(time.UnixMilli(1684738540560)),
						FeeCurrency:       currency.BTC,
						FeeRate:           0.001,
						Sequence:          4688002127,
						ExtraFees:         "[{\"feeCoin\":\"USDT\",\"feeType\":\"GST\",\"subFeeType\":\"IND_GST\",\"feeRate\":\"0.0000675\",\"fee\":\"0.1053\"}]",
					},
				},
			},
		},
		{
			name:     "linear fills of an order in a window",
			req:      &ExecutionRequest{Category: cLinear, Symbol: "ETHUSDT", OrderLinkID: "test-000004", BaseCoin: currency.ETH, SettleCoin: currency.USDT, StartTime: time.UnixMilli(1788220800000), EndTime: time.UnixMilli(1788307200000), Limit: 1, Cursor: "page2"},
			mockOnly: true,
			exp: &ExecutionResponse{
				Category:       "linear",
				NextPageCursor: "page3",
				List: []Execution{
					{
						Symbol:            "ETHUSDT",
						OrderID:           "5bf6aa3e-0c07-4a1f-a3a3-1cb5e3bf8f30",
						OrderLinkID:       "test-000004",
						Side:              "Sell",
						OrderPrice:        1236.9,
						OrderQuantity:     0.1,
						CreateType:        "CreateByUser",
						OrderType:         "Market",
						StopOrderType:     "UNKNOWN",
						ExecutionFee:      0.071409,
						ExecutionFeeV2:    0.0185,
						ExecutionID:       "e0cbe81d-0f18-5866-9415-cf319b5dab3b",
						ExecutionPrice:    1190.15,
						ExecutionQuantity: 0.1,
						ExecutionType:     "FutureSpread",
						ExecutionValue:    119.015,
						ExecutionTime:     types.Time(time.UnixMilli(1788282722429)),
						FeeCurrency:       currency.USDT,
						IsMaker:           true,
						FeeRate:           0.0006,
						MarkPrice:         1183.54,
						ClosedSize:        0.1,
						Sequence:          4688002128,
					},
				},
			},
		},
		{
			name: "option fills of an order",
			req:  &ExecutionRequest{Category: cOption, OrderID: "8d3a3cbd-14ac-4f3e-a72b-3a5b1a4d1f9a"},
			exp: &ExecutionResponse{
				Category: "option",
				List: []Execution{
					{
						Symbol:                 "BTC-26NOV24-92000-C",
						OrderID:                "8d3a3cbd-14ac-4f3e-a72b-3a5b1a4d1f9a",
						OrderLinkID:            "option-test-001",
						Side:                   "Buy",
						OrderPrice:             3500,
						OrderQuantity:          0.5,
						LeavesQuantity:         0.2,
						CreateType:             "CreateByUser",
						OrderType:              "Limit",
						StopOrderType:          "UNKNOWN",
						ExecutionFee:           0.6,
						ExecutionID:            "7e3f2a01-3c55-58b2-9f8a-4bd2b6d90a17",
						ExecutionPrice:         3500,
						ExecutionQuantity:      0.3,
						ExecutionType:          "BlockTrade",
						ExecutionValue:         1050,
						ExecutionTime:          types.Time(time.Unix(1731900003, 0)),
						FeeCurrency:            currency.USDT,
						FeeRate:                0.0003,
						TradeImpliedVolatility: 0.4812,
						MarkImpliedVolatility:  0.4798,
						MarkPrice:              3495.2,
						IndexPrice:             91840.55,
						UnderlyingPrice:        91850.12,
						BlockTradeID:           "1a82e5801af74b67b7ad71ba00a7391a",
						Sequence:               4688002129,
					},
				},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.mockOnly && !sendsReplayInputs(e) {
				t.Skip("request carries a placeholder cursor")
			}
			result, err := e.GetExecution(t.Context(), tc.req)
			require.NoError(t, err, "GetExecution must not error")
			if mockTests && !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetExecution should decode every field")
				return
			}
			assert.Equal(t, tc.req.Category, result.Category, "GetExecution should return the requested category")
		})
	}
}

// waitingBatchInstance returns an exchange with rate limits of its own whose batch budget is already full, so that a
// batch sent with it waits on a budget no other test draws on, and the transport the exchange would send it to. The
// budget is filled through its websocket limit, which leaves the HTTP IP limit idle
func waitingBatchInstance(t *testing.T, budget orderBudget) (*Exchange, *batchTransport) {
	t.Helper()
	ex, transport := batchTransportExchange(t)
	noDelay := request.WithDelayNotAllowed(t.Context())
	for range endpointBudgets[budget.rest].requests {
		require.NoError(t, ex.Requester.GetRateLimiterDefinitions()[budget.websocket].RateLimit(noDelay), "other orders must take the whole budget")
	}
	return ex, transport
}

// oneOrderBatchReply is Bybit's answer to a batch of one order, which it accepts
const oneOrderBatchReply = `{"retCode":0,"retMsg":"OK","result":{"list":[{}]},"retExtInfo":{"list":[{"code":0,"msg":"OK"}]},"time":1760000000000}`

func TestPlaceBatchOrder(t *testing.T) {
	t.Parallel()
	_, err := e.PlaceBatchOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "PlaceBatchOrder must reject a nil request")
	_, err = e.PlaceBatchOrder(t.Context(), &BatchPlaceOrderRequest{})
	require.ErrorIs(t, err, errCategoryNotSet, "PlaceBatchOrder must reject a request without a category")
	t.Run("option order without an order link ID", func(t *testing.T) {
		t.Parallel()
		_, err := e.PlaceBatchOrder(t.Context(), &BatchPlaceOrderRequest{Category: cOption, Request: []BatchPlaceOrderItem{
			{Symbol: "BTC-26NOV24-92000-C", Side: "Buy", OrderType: "Limit", Quantity: 1, Price: 700, OrderLinkID: "option-test-003"},
			{Symbol: "BTC-26NOV24-92000-C", Side: "Sell", OrderType: "Limit", Quantity: 1, Price: 800},
		}})
		assert.ErrorIs(t, err, errOrderLinkIDMissing, "PlaceBatchOrder should reject an option order without an order link ID")
	})
	synctest.Test(t, func(t *testing.T) {
		ex, transport := waitingBatchInstance(t, createBatchOrderBudgets.spot)
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(500*time.Millisecond, cancel)
		result, err := ex.PlaceBatchOrder(ctx, &BatchPlaceOrderRequest{Category: cSpot, Request: []BatchPlaceOrderItem{
			{Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 0.01, Price: 60000},
			{Symbol: "ETHUSDT", Side: "Buy", OrderType: "Limit", Quantity: 0.1, Price: 2500},
			{Symbol: "SOLUSDT", Side: "Buy", OrderType: "Limit", Quantity: 1, Price: 150},
		}})
		assert.ErrorIs(t, err, context.Canceled, "PlaceBatchOrder should give up a batch cancelled while its orders wait for their rate limit")
		assert.Nil(t, result, "PlaceBatchOrder should return no result for a batch it did not send")
		assert.Empty(t, transport.recorded(), "PlaceBatchOrder should not send a batch cancelled while it waits")
	})
	testCtx := t.Context()
	// Bybit reports one result and one outcome for each order, so a reply with more or fewer of either cannot be matched
	// to the orders sent
	for _, tc := range []struct {
		name    string
		reply   string
		request []BatchPlaceOrderItem
	}{
		{
			name:  "more outcomes than orders",
			reply: `{"retCode":0,"retMsg":"OK","result":{"list":[{"category":"spot","symbol":"BTCUSDT","orderId":"1666800494330512128","orderLinkId":"spot-btc-05","createAt":"1713434102752"}]},"retExtInfo":{"list":[{"code":0,"msg":"OK"},{"code":0,"msg":"OK"}]},"time":1713434102753}`,
			request: []BatchPlaceOrderItem{
				{Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 0.05, Price: 30000, OrderLinkID: "spot-btc-05"},
			},
		},
		{
			name:  "fewer results and outcomes than orders",
			reply: `{"retCode":0,"retMsg":"OK","result":{"list":[{"category":"spot","symbol":"BTCUSDT","orderId":"1666800494330512128","orderLinkId":"spot-btc-06","createAt":"1713434102752"}]},"retExtInfo":{"list":[{"code":0,"msg":"OK"}]},"time":1713434102753}`,
			request: []BatchPlaceOrderItem{
				{Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 0.05, Price: 30000, OrderLinkID: "spot-btc-06"},
				{Symbol: "ATOMUSDT", Side: "Buy", OrderType: "Limit", Quantity: 1, Price: 4, OrderLinkID: "spot-atom-06"},
			},
		},
		{
			name:  "more results and outcomes than orders",
			reply: `{"retCode":0,"retMsg":"OK","result":{"list":[{"category":"spot","symbol":"BTCUSDT","orderId":"1666800494330512128","orderLinkId":"spot-btc-07","createAt":"1713434102752"},{"category":"spot","symbol":"ATOMUSDT","orderId":"1666800494330512129","orderLinkId":"spot-atom-07","createAt":"1713434102752"}]},"retExtInfo":{"list":[{"code":0,"msg":"OK"},{"code":0,"msg":"OK"}]},"time":1713434102753}`,
			request: []BatchPlaceOrderItem{
				{Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 0.05, Price: 30000, OrderLinkID: "spot-btc-07"},
			},
		},
		{
			name:  "fewer results than orders",
			reply: `{"retCode":0,"retMsg":"OK","result":{"list":[{"category":"spot","symbol":"BTCUSDT","orderId":"1666800494330512128","orderLinkId":"spot-btc-08","createAt":"1713434102752"}]},"retExtInfo":{"list":[{"code":0,"msg":"OK"},{"code":0,"msg":"OK"}]},"time":1713434102753}`,
			request: []BatchPlaceOrderItem{
				{Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 0.05, Price: 30000, OrderLinkID: "spot-btc-08"},
				{Symbol: "ATOMUSDT", Side: "Buy", OrderType: "Limit", Quantity: 1, Price: 4, OrderLinkID: "spot-atom-08"},
			},
		},
	} {
		// The test builds each case's exchange, as the loop did, so the exchange keeps the test's name and server
		ex := restReplyTestInstance(t, map[string]string{"/v5/order/create-batch": tc.reply})
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			unmatched, err := ex.PlaceBatchOrder(testCtx, &BatchPlaceOrderRequest{Category: cSpot, Request: tc.request})
			require.ErrorIsf(t, err, errBatchOutcomeMismatch, "PlaceBatchOrder must reject a reply with %s", tc.name)
			assert.Nilf(t, unmatched, "PlaceBatchOrder should return no result for a reply with %s", tc.name)
		})
	}
	requireOneRequest(t, "", oneOrderBatchReply, func(ex *Exchange) error {
		_, err := ex.PlaceBatchOrder(t.Context(), &BatchPlaceOrderRequest{Category: cSpot, Request: []BatchPlaceOrderItem{{Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 0.05, Price: 30000}}})
		return err
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if mockTests && !e.HTTPRecording {
		_, err = e.PlaceBatchOrder(t.Context(), &BatchPlaceOrderRequest{Category: cSpot, Request: []BatchPlaceOrderItem{
			{Symbol: "BTCUSDT", IsLeverage: true, Side: "Buy", OrderType: "Limit", Quantity: 0.05, Price: 30000, TimeInForce: "GTC", OrderLinkID: "spot-btc-03"},
		}})
		require.ErrorIs(t, err, errBatchOutcomeMismatch, "PlaceBatchOrder must reject a reply whose outcomes do not match its orders")
		_, err = e.PlaceBatchOrder(t.Context(), &BatchPlaceOrderRequest{Category: cLinear, Request: []BatchPlaceOrderItem{
			{Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 0.01, Price: 60000, OrderLinkID: "linear-btc-04"},
		}})
		require.ErrorIs(t, err, errAPIResponse, "PlaceBatchOrder must return an error reply")
	}
	ensureWriteTestPairs(t)
	result, err := e.PlaceBatchOrder(t.Context(), &BatchPlaceOrderRequest{Category: cOption, Request: []BatchPlaceOrderItem{
		{Symbol: optionsTradablePair.String(), OrderType: "Limit", Side: "Buy", Quantity: 1, OrderImpliedVolatility: 6, TimeInForce: "GTC", OrderLinkID: "option-test-001"},
		{Symbol: optionsTradablePair.String(), OrderType: "Limit", Side: "Sell", Quantity: 2, Price: 700, TimeInForce: "GTC", OrderLinkID: "option-test-002"},
	}})
	require.NoError(t, err, "PlaceBatchOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &BatchPlaceOrderResponse{
			List: []BatchPlacedOrder{
				{
					Category:    "option",
					Symbol:      "BTC-26NOV24-92000-C",
					OrderID:     "1666800494330512128",
					OrderLinkID: "option-test-001",
					CreateAt:    types.Time(time.UnixMilli(1713434102752)),
					Message:     "OK",
				},
				{
					Code:    110007,
					Message: "Insufficient available balance",
				},
			},
		}
		assert.Equal(t, exp, result, "PlaceBatchOrder should decode every field and each order's outcome")
		return
	}
	assert.Len(t, result.List, 2, "PlaceBatchOrder should return an outcome for each order")
}

func TestBatchPlaceOrderRequestPayload(t *testing.T) {
	t.Parallel()
	_, err := (*BatchPlaceOrderRequest)(nil).Payload()
	require.ErrorIs(t, err, common.ErrNilPointer, "Payload must reject a nil request")
	_, err = (&BatchPlaceOrderRequest{}).Payload()
	require.ErrorIs(t, err, errCategoryNotSet, "Payload must reject a request without a category")
	_, err = (&BatchPlaceOrderRequest{Category: cLinear}).Payload()
	require.ErrorIs(t, err, errNoOrderPassed, "Payload must reject a request without orders")
	_, err = (&BatchPlaceOrderRequest{Category: cLinear, Request: []BatchPlaceOrderItem{{}}}).Payload()
	require.ErrorIs(t, err, errSymbolMissing, "Payload must validate each order")
	t.Run("option order without a symbol or an order link ID", func(t *testing.T) {
		t.Parallel()
		_, err := (&BatchPlaceOrderRequest{Category: cOption, Request: []BatchPlaceOrderItem{{}}}).Payload()
		require.ErrorIs(t, err, errSymbolMissing, "Payload must validate an option order before its order link ID")
	})

	r := &BatchPlaceOrderRequest{Category: cLinear, Request: []BatchPlaceOrderItem{
		{Symbol: "BTCUSDT", Side: "Buy", OrderType: "Market", Quantity: 0.01},
		{Symbol: "ETHUSDT", Side: "Sell", OrderType: "Limit", Quantity: 0.1, Price: 2500},
	}}
	exp := map[string]any{"category": "linear", "request": []map[string]any{
		{"symbol": "BTCUSDT", "side": "Buy", "orderType": "Market", "qty": "0.01"},
		{"symbol": "ETHUSDT", "side": "Sell", "orderType": "Limit", "qty": "0.1", "price": "2500"},
	}}
	body, err := r.Payload()
	require.NoError(t, err, "Payload must not error")
	assert.Equal(t, exp, body, "Payload should send the category and every order")

	for _, tc := range []struct {
		name     string
		category string
		symbol   string
		ids      []string
		err      string
	}{
		{name: "options with order link IDs", category: cOption, symbol: "BTC-26NOV24-92000-C", ids: []string{"option-test-01", "option-test-02"}},
		{name: "one option without an order link ID", category: cOption, symbol: "BTC-26NOV24-92000-C", ids: []string{""}, err: "request 0"},
		{name: "first option without an order link ID", category: cOption, symbol: "BTC-26NOV24-92000-C", ids: []string{"", "option-test-02"}, err: "request 0"},
		{name: "last option without an order link ID", category: cOption, symbol: "BTC-26NOV24-92000-C", ids: []string{"option-test-01", ""}, err: "request 1"},
		{name: "inverse orders without order link IDs", category: cInverse, symbol: "BTCUSD", ids: []string{"", ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := &BatchPlaceOrderRequest{Category: tc.category}
			for _, id := range tc.ids {
				r.Request = append(r.Request, BatchPlaceOrderItem{Symbol: tc.symbol, Side: "Buy", OrderType: "Market", Quantity: 1, OrderLinkID: id})
			}
			_, err := r.Payload()
			if tc.err == "" {
				require.NoError(t, err, "Payload must not error")
				return
			}
			require.ErrorIs(t, err, errOrderLinkIDMissing, "Payload must reject an option order without an order link ID")
			assert.ErrorContains(t, err, tc.err, "Payload should name the order it rejects")
		})
	}

	for _, tc := range []struct {
		name     string
		category string
		item     BatchPlaceOrderItem
		err      error
		names    string
	}{
		{name: "reduce-only option without an order link ID", category: cOption, item: BatchPlaceOrderItem{Symbol: "BTC-26NOV24-92000-C", Side: "Sell", OrderType: "Market", Quantity: 1, ReduceOnly: true}, err: errOrderLinkIDMissing, names: "order link id"},
		{name: "option limit order without an order link ID", category: cOption, item: BatchPlaceOrderItem{Symbol: "BTC-26NOV24-92000-C", Side: "Buy", OrderType: "Limit", Quantity: 1, Price: 100}, err: errOrderLinkIDMissing, names: "order link id"},
		{name: "spot limit take profit without its limit price", category: cSpot, item: BatchPlaceOrderItem{Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 1, Price: 25000, TakeProfit: 28000, TPOrderType: "Limit", StopLoss: 20000, SLOrderType: "Limit", SLLimitPrice: 19500}, err: errLimitPriceRequired, names: "take profit"},
		{name: "spot limit stop loss without its limit price", category: cSpot, item: BatchPlaceOrderItem{Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 1, Price: 25000, TakeProfit: 28000, TPOrderType: "Limit", TPLimitPrice: 28500, StopLoss: 20000, SLOrderType: "Limit"}, err: errLimitPriceRequired, names: "stop loss"},
		{name: "spot limit take profit and stop loss", category: cSpot, item: BatchPlaceOrderItem{Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 1, Price: 25000, TakeProfit: 28000, TPOrderType: "Limit", TPLimitPrice: 28500, StopLoss: 20000, SLOrderType: "Limit", SLLimitPrice: 19500}},
		{name: "linear limit take profit without a TP/SL mode", category: cLinear, item: BatchPlaceOrderItem{Symbol: "BTCUSDT", Side: "Buy", OrderType: "Market", Quantity: 1, TakeProfit: 28000, TPOrderType: "Limit", TPLimitPrice: 28500}, err: errPartialModeRequired, names: "take profit"},
		{name: "inverse limit stop loss in Full TP/SL mode", category: cInverse, item: BatchPlaceOrderItem{Symbol: "BTCUSD", Side: "Buy", OrderType: "Market", Quantity: 1, TakeProfitStopLossMode: "Full", StopLoss: 20000, SLOrderType: "Limit", SLLimitPrice: 19500}, err: errPartialModeRequired, names: "stop loss"},
		{name: "linear limit take profit and stop loss in Partial TP/SL mode", category: cLinear, item: BatchPlaceOrderItem{Symbol: "BTCUSDT", Side: "Buy", OrderType: "Market", Quantity: 1, TakeProfitStopLossMode: "Partial", TakeProfit: 28000, TPOrderType: "Limit", TPLimitPrice: 28500, StopLoss: 20000, SLOrderType: "Limit", SLLimitPrice: 19500}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for i := range 3 {
				orders := make([]BatchPlaceOrderItem, 3)
				for j := range orders {
					orders[j] = BatchPlaceOrderItem{Symbol: tc.item.Symbol, Side: "Buy", OrderType: "Market", Quantity: 1, OrderLinkID: fmt.Sprintf("batch-test-%d", j)}
				}
				orders[i] = tc.item
				_, err := (&BatchPlaceOrderRequest{Category: tc.category, Request: orders}).Payload()
				assert.ErrorIsf(t, err, tc.err, "Payload should return the expected error for request %d", i)
				if tc.err != nil {
					assert.ErrorContains(t, err, fmt.Sprintf("request %d: %s", i, tc.names), "Payload should name the order it refuses and the part of it at fault")
				}
			}
		})
	}
}

func TestBatchPlaceOrderItemPayload(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		item *BatchPlaceOrderItem
		err  error
	}{
		{name: "nil", err: common.ErrNilPointer},
		{name: "no symbol", item: &BatchPlaceOrderItem{}, err: errSymbolMissing},
		{name: "no side", item: &BatchPlaceOrderItem{Symbol: "BTCUSDT"}, err: order.ErrSideIsInvalid},
		{name: "no order type", item: &BatchPlaceOrderItem{Symbol: "BTCUSDT", Side: "Buy"}, err: order.ErrTypeIsInvalid},
		{name: "no quantity", item: &BatchPlaceOrderItem{Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit"}, err: limits.ErrAmountBelowMin},
		{name: "negative quantity", item: &BatchPlaceOrderItem{Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: -1}, err: limits.ErrAmountBelowMin},
		{name: "zero quantity reduce only", item: &BatchPlaceOrderItem{Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", ReduceOnly: true}, err: limits.ErrAmountBelowMin},
		{name: "zero quantity close on trigger", item: &BatchPlaceOrderItem{Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", CloseOnTrigger: true}, err: limits.ErrAmountBelowMin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := tc.item.Payload()
			assert.ErrorIs(t, err, tc.err, "Payload should return the expected error")
		})
	}
	for _, tc := range []struct {
		name string
		item *BatchPlaceOrderItem
		exp  map[string]any
	}{
		{name: "required parameters alone", item: &BatchPlaceOrderItem{Symbol: "BTCUSDT", Side: "Buy", OrderType: "Market", Quantity: 0.01}, exp: map[string]any{"symbol": "BTCUSDT", "side": "Buy", "orderType": "Market", "qty": "0.01"}},
		{name: "reduce-only alone", item: &BatchPlaceOrderItem{Symbol: "BTCUSDT", Side: "Sell", OrderType: "Market", Quantity: 0.01, ReduceOnly: true}, exp: map[string]any{"symbol": "BTCUSDT", "side": "Sell", "orderType": "Market", "qty": "0.01", "reduceOnly": true}},
		{name: "market maker protection alone", item: &BatchPlaceOrderItem{Symbol: "BTC-24SEP27-170000-C-USDT", Side: "Sell", OrderType: "Limit", Quantity: 0.01, Price: 700, OrderLinkID: "option-test-01", MarketMakerProtection: true}, exp: map[string]any{"symbol": "BTC-24SEP27-170000-C-USDT", "side": "Sell", "orderType": "Limit", "qty": "0.01", "price": "700", "orderLinkId": "option-test-01", "mmp": true}},
		{name: "limit take profit and market stop loss", item: &BatchPlaceOrderItem{Symbol: "BTCUSDT", Side: "Buy", OrderType: "Market", Quantity: 0.01, TakeProfit: 35000, StopLoss: 27000, TakeProfitStopLossMode: "Partial", TPLimitPrice: 34900, TPOrderType: "Limit", SLOrderType: "Market"}, exp: map[string]any{"symbol": "BTCUSDT", "side": "Buy", "orderType": "Market", "qty": "0.01", "takeProfit": "35000", "stopLoss": "27000", "tpslMode": "Partial", "tpLimitPrice": "34900", "tpOrderType": "Limit", "slOrderType": "Market"}},
		{
			name: "prices with decimals, and a trigger direction unlike the position index",
			item: &BatchPlaceOrderItem{
				Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 0.01, Price: 28000.5, TriggerDirection: 2, TriggerPrice: 28100.5,
				PositionIndex: 1, TakeProfit: 35000.5, StopLoss: 27000.5, TakeProfitStopLossMode: "Partial", TPLimitPrice: 34900.5,
				SLLimitPrice: 26900.5, TPOrderType: "Limit", SLOrderType: "Limit",
			},
			exp: map[string]any{
				"symbol": "BTCUSDT", "side": "Buy", "orderType": "Limit", "qty": "0.01", "price": "28000.5", "triggerDirection": uint64(2),
				"triggerPrice": "28100.5", "positionIdx": uint64(1), "takeProfit": "35000.5", "stopLoss": "27000.5", "tpslMode": "Partial",
				"tpLimitPrice": "34900.5", "slLimitPrice": "26900.5", "tpOrderType": "Limit", "slOrderType": "Limit",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			body, err := tc.item.Payload()
			require.NoError(t, err, "Payload must not error")
			assert.Equal(t, tc.exp, body, "Payload should send each parameter the order sets in full and leave out the rest")
		})
	}

	item := &BatchPlaceOrderItem{
		Symbol: "BTCUSDT", IsLeverage: true, Side: "Sell", OrderType: "Market", ReduceOnly: true, CloseOnTrigger: true,
		MarketUnit: "baseCoin", Price: 28000, TriggerDirection: 2, OrderFilter: "StopOrder", TriggerPrice: 27900,
		TriggerBy: "LastPrice", OrderImpliedVolatility: 0.25, TimeInForce: "IOC", PositionIndex: 2,
		OrderLinkID: "batch-close-01", TakeProfit: 25000, StopLoss: 29000, TPTriggerBy: "MarkPrice",
		SLTriggerBy: "IndexPrice", SelfMatchPreventionType: "CancelTaker", MarketMakerProtection: true, TakeProfitStopLossMode: "Partial", TPLimitPrice: 25100,
		SLLimitPrice: 29100, TPOrderType: "Limit", SLOrderType: "Limit",
	}
	exp := map[string]any{
		"symbol": "BTCUSDT", "isLeverage": 1, "side": "Sell", "orderType": "Market", "qty": "0", "reduceOnly": true,
		"closeOnTrigger": true, "marketUnit": "baseCoin", "price": "28000", "triggerDirection": uint64(2),
		"orderFilter": "StopOrder", "triggerPrice": "27900", "triggerBy": "LastPrice", "orderIv": "0.25",
		"timeInForce": "IOC", "positionIdx": uint64(2), "orderLinkId": "batch-close-01", "takeProfit": "25000",
		"stopLoss": "29000", "tpTriggerBy": "MarkPrice", "slTriggerBy": "IndexPrice", "smpType": "CancelTaker",
		"mmp": true, "tpslMode": "Partial", "tpLimitPrice": "25100", "slLimitPrice": "29100", "tpOrderType": "Limit",
		"slOrderType": "Limit",
	}
	body, err := item.Payload()
	require.NoError(t, err, "Payload must not error")
	assert.Equal(t, exp, body, "Payload should send every documented parameter, and a zero quantity to close the position")
}

func TestBatchAmendOrder(t *testing.T) {
	t.Parallel()
	_, err := e.BatchAmendOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "BatchAmendOrder must reject a nil request")
	_, err = e.BatchAmendOrder(t.Context(), &BatchAmendOrderRequest{})
	require.ErrorIs(t, err, errCategoryNotSet, "BatchAmendOrder must reject a request without a category")
	synctest.Test(t, func(t *testing.T) {
		ex, transport := waitingBatchInstance(t, amendBatchOrderBudgets.derivatives)
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(500*time.Millisecond, cancel)
		result, err := ex.BatchAmendOrder(ctx, &BatchAmendOrderRequest{Category: cLinear, Request: []BatchAmendOrderItem{
			{Symbol: "BTCUSDT", OrderID: "c0ffee00-0000-4000-8000-000000000011", Price: 61000},
			{Symbol: "ETHUSDT", OrderID: "c0ffee00-0000-4000-8000-000000000012", Price: 2600},
			{Symbol: "SOLUSDT", OrderID: "c0ffee00-0000-4000-8000-000000000013", Price: 160},
		}})
		assert.ErrorIs(t, err, context.Canceled, "BatchAmendOrder should give up a batch cancelled while its orders wait for their rate limit")
		assert.Nil(t, result, "BatchAmendOrder should return no result for a batch it did not send")
		assert.Empty(t, transport.recorded(), "BatchAmendOrder should not send a batch cancelled while it waits")
	})
	// Bybit reports one result and one outcome for each order, so a reply whose lists agree with each other but not with
	// the orders sent cannot be matched to them
	first := BatchAmendOrderItem{Symbol: "ETH-30DEC22-500-C", OrderImpliedVolatility: 6.8, OrderID: "b551f227-7059-4fb5-a6a6-699c04dbd2f2"}
	second := BatchAmendOrderItem{Symbol: "ETH-30DEC22-700-C", Price: 650, OrderID: "fa6a595f-1a57-483f-b9d3-30e9c8235a52"}
	testCtx := t.Context()
	for _, tc := range []struct {
		name    string
		reply   string
		request []BatchAmendOrderItem
	}{
		{
			name:    "fewer",
			reply:   `{"retCode":0,"retMsg":"OK","result":{"list":[{"category":"option","symbol":"ETH-30DEC22-500-C","orderId":"b551f227-7059-4fb5-a6a6-699c04dbd2f2","orderLinkId":"option-amend-001"}]},"retExtInfo":{"list":[{"code":0,"msg":"OK"}]},"time":1672222808060}`,
			request: []BatchAmendOrderItem{first, second},
		},
		{
			name:    "more",
			reply:   `{"retCode":0,"retMsg":"OK","result":{"list":[{"category":"option","symbol":"ETH-30DEC22-500-C","orderId":"b551f227-7059-4fb5-a6a6-699c04dbd2f2","orderLinkId":"option-amend-001"},{"category":"option","symbol":"ETH-30DEC22-700-C","orderId":"fa6a595f-1a57-483f-b9d3-30e9c8235a52","orderLinkId":""}]},"retExtInfo":{"list":[{"code":0,"msg":"OK"},{"code":0,"msg":"OK"}]},"time":1672222808060}`,
			request: []BatchAmendOrderItem{first},
		},
	} {
		// The test builds each case's exchange, as the loop did, so the exchange keeps the test's name and server
		ex := restReplyTestInstance(t, map[string]string{"/v5/order/amend-batch": tc.reply})
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			unmatched, err := ex.BatchAmendOrder(testCtx, &BatchAmendOrderRequest{Category: cOption, Request: tc.request})
			require.ErrorIsf(t, err, errBatchOutcomeMismatch, "BatchAmendOrder must reject a reply for %s orders than it sent", tc.name)
			assert.Nilf(t, unmatched, "BatchAmendOrder should return no result for %s orders than it sent", tc.name)
		})
	}
	requireOneRequest(t, "", oneOrderBatchReply, func(ex *Exchange) error {
		_, err := ex.BatchAmendOrder(t.Context(), &BatchAmendOrderRequest{Category: cOption, Request: []BatchAmendOrderItem{first}})
		return err
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if mockTests && !e.HTTPRecording {
		for _, tc := range []struct {
			name    string
			orderID string
			err     error
		}{
			{name: "API error", orderID: "c0ffee00-0000-4000-8000-000000000001", err: order.ErrOrderNotFound},
			{name: "null result", orderID: "c0ffee00-0000-4000-8000-000000000002", err: common.ErrNoResponse},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				_, err := e.BatchAmendOrder(testCtx, &BatchAmendOrderRequest{Category: cLinear, Request: []BatchAmendOrderItem{{Symbol: "BTCUSDT", OrderID: tc.orderID, Price: 61000}}})
				require.ErrorIsf(t, err, tc.err, "BatchAmendOrder must return the expected error for a reply with an %s", tc.name)
			})
		}
		_, err = e.BatchAmendOrder(t.Context(), &BatchAmendOrderRequest{Category: cLinear, Request: []BatchAmendOrderItem{{Symbol: "BTCUSDT", OrderID: "c0ffee00-0000-4000-8000-000000000003", Price: 61000}}})
		require.Error(t, err, "BatchAmendOrder must reject a reply whose retExtInfo is not an object, since its outcomes are unknown")
	}
	result, err := e.BatchAmendOrder(t.Context(), &BatchAmendOrderRequest{Category: cOption, Request: []BatchAmendOrderItem{
		{Symbol: "ETH-30DEC22-500-C", OrderImpliedVolatility: 6.8, OrderID: "b551f227-7059-4fb5-a6a6-699c04dbd2f2"},
		{Symbol: "ETH-30DEC22-700-C", Price: 650, OrderID: "fa6a595f-1a57-483f-b9d3-30e9c8235a52"},
	}})
	require.NoError(t, err, "BatchAmendOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &BatchOrderResponse{
			List: []BatchOrderResult{
				{
					Category:    "option",
					Symbol:      "ETH-30DEC22-500-C",
					OrderID:     "b551f227-7059-4fb5-a6a6-699c04dbd2f2",
					OrderLinkID: "option-amend-001",
					Message:     "OK",
				},
				{
					Category: "option",
					Symbol:   "ETH-30DEC22-700-C",
					OrderID:  "fa6a595f-1a57-483f-b9d3-30e9c8235a52",
					Code:     110001,
					Message:  "order not exists or too late to replace",
				},
			},
		}
		assert.Equal(t, exp, result, "BatchAmendOrder should decode every field and each order's outcome")
		return
	}
	assert.Len(t, result.List, 2, "BatchAmendOrder should return an outcome for each order")
}

func TestBatchAmendOrderRequestPayload(t *testing.T) {
	t.Parallel()
	_, err := (*BatchAmendOrderRequest)(nil).Payload()
	require.ErrorIs(t, err, common.ErrNilPointer, "Payload must reject a nil request")
	_, err = (&BatchAmendOrderRequest{}).Payload()
	require.ErrorIs(t, err, errCategoryNotSet, "Payload must reject a request without a category")
	_, err = (&BatchAmendOrderRequest{Category: cOption}).Payload()
	require.ErrorIs(t, err, errNoOrderPassed, "Payload must reject a request without orders")
	_, err = (&BatchAmendOrderRequest{Category: cOption, Request: []BatchAmendOrderItem{{}}}).Payload()
	require.ErrorIs(t, err, errSymbolMissing, "Payload must validate each order")

	r := &BatchAmendOrderRequest{Category: cOption, Request: []BatchAmendOrderItem{
		{Symbol: "ETH-30DEC22-500-C", OrderImpliedVolatility: 6.8, OrderID: "b551f227-7059-4fb5-a6a6-699c04dbd2f2"},
	}}
	exp := map[string]any{"category": "option", "request": []map[string]any{
		{"symbol": "ETH-30DEC22-500-C", "orderIv": "6.8", "orderId": "b551f227-7059-4fb5-a6a6-699c04dbd2f2"},
	}}
	body, err := r.Payload()
	require.NoError(t, err, "Payload must not error")
	assert.Equal(t, exp, body, "Payload should send the category and every order")
}

func TestBatchAmendOrderItemPayload(t *testing.T) {
	t.Parallel()
	_, err := (*BatchAmendOrderItem)(nil).Payload()
	require.ErrorIs(t, err, common.ErrNilPointer, "Payload must reject a nil order")
	_, err = (&BatchAmendOrderItem{}).Payload()
	require.ErrorIs(t, err, errSymbolMissing, "Payload must reject an order without a symbol")
	_, err = (&BatchAmendOrderItem{Symbol: "BTCUSDT"}).Payload()
	require.ErrorIs(t, err, errEitherOrderIDOROrderLinkIDRequired, "Payload must reject an order without an ID")

	takeProfit, stopLoss := 0.0, 1450.0
	item := &BatchAmendOrderItem{
		Symbol: "ETHUSDT", OrderID: "5bf6aa3e-0c07-4a1f-a3a3-1cb5e3bf8f30", OrderLinkID: "test-000004",
		OrderImpliedVolatility: 0.4, TriggerPrice: 1590, Quantity: 0.3, Price: 1595, TakeProfitStopLossMode: "Full",
		TakeProfit: &takeProfit, StopLoss: &stopLoss, TPTriggerBy: "LastPrice", SLTriggerBy: "MarkPrice",
		TriggerBy: "IndexPrice", TPLimitPrice: 2440, SLLimitPrice: 1440,
	}
	exp := map[string]any{
		"symbol": "ETHUSDT", "orderId": "5bf6aa3e-0c07-4a1f-a3a3-1cb5e3bf8f30", "orderLinkId": "test-000004",
		"orderIv": "0.4", "triggerPrice": "1590", "qty": "0.3", "price": "1595", "tpslMode": "Full", "takeProfit": "0",
		"stopLoss": "1450", "tpTriggerBy": "LastPrice", "slTriggerBy": "MarkPrice", "triggerBy": "IndexPrice",
		"tpLimitPrice": "2440", "slLimitPrice": "1440",
	}
	body, err := item.Payload()
	require.NoError(t, err, "Payload must not error")
	assert.Equal(t, exp, body, "Payload should send every documented parameter, and a zero take profit to cancel it")
	body, err = (&BatchAmendOrderItem{Symbol: "ETHUSDT", OrderLinkID: "test-000004", Price: 1595}).Payload()
	require.NoError(t, err, "Payload must not error for an order named by its link ID")
	assert.Equal(t, map[string]any{"symbol": "ETHUSDT", "orderLinkId": "test-000004", "price": "1595"}, body, "Payload should leave out what the amendment does not set")
	t.Run("numbers with decimals", func(t *testing.T) {
		t.Parallel()
		body, err := (&BatchAmendOrderItem{
			Symbol: "ETHUSDT", OrderLinkID: "test-000004", OrderImpliedVolatility: 0.425, TriggerPrice: 1590.5, Quantity: 0.325, Price: 1595.5,
			TakeProfitStopLossMode: "Partial", TakeProfit: new(2450.5), StopLoss: new(1450.5), TPLimitPrice: 2440.5, SLLimitPrice: 1440.5,
		}).Payload()
		require.NoError(t, err, "Payload must not error")
		assert.Equal(t, map[string]any{
			"symbol": "ETHUSDT", "orderLinkId": "test-000004", "orderIv": "0.425", "triggerPrice": "1590.5", "qty": "0.325", "price": "1595.5",
			"tpslMode": "Partial", "takeProfit": "2450.5", "stopLoss": "1450.5", "tpLimitPrice": "2440.5", "slLimitPrice": "1440.5",
		}, body, "Payload should send each number in full")
	})
}

func TestCancelBatchOrder(t *testing.T) {
	t.Parallel()
	_, err := e.CancelBatchOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "CancelBatchOrder must reject a nil request")
	_, err = e.CancelBatchOrder(t.Context(), &BatchCancelOrderRequest{})
	require.ErrorIs(t, err, errCategoryNotSet, "CancelBatchOrder must reject a request without a category")
	synctest.Test(t, func(t *testing.T) {
		ex, transport := waitingBatchInstance(t, cancelBatchOrderBudgets.spot)
		ctx, cancel := context.WithCancel(t.Context())
		time.AfterFunc(500*time.Millisecond, cancel)
		result, err := ex.CancelBatchOrder(ctx, &BatchCancelOrderRequest{Category: cSpot, Request: []BatchCancelOrderItem{
			{Symbol: "BTCUSDT", OrderID: "1666800494330512128"},
			{Symbol: "ETHUSDT", OrderID: "1666800494330512130"},
			{Symbol: "SOLUSDT", OrderID: "1666800494330512131"},
		}})
		assert.ErrorIs(t, err, context.Canceled, "CancelBatchOrder should give up a batch cancelled while its orders wait for their rate limit")
		assert.Nil(t, result, "CancelBatchOrder should return no result for a batch it did not send")
		assert.Empty(t, transport.recorded(), "CancelBatchOrder should not send a batch cancelled while it waits")
	})
	t.Run("a reply without outcomes whose results carry no IDs", func(t *testing.T) {
		t.Parallel()
		ex := restReplyTestInstance(t, map[string]string{"/v5/order/cancel-batch": `{"retCode":0,"retMsg":"OK","result":{"list":[{"category":"spot","symbol":"BTCUSDT","orderId":"","orderLinkId":""},{"category":"spot","symbol":"ETHUSDT","orderId":"","orderLinkId":""}]},"retExtInfo":{},"time":1760000000000}`})
		result, err := ex.CancelBatchOrder(t.Context(), &BatchCancelOrderRequest{Category: cSpot, Request: []BatchCancelOrderItem{
			{Symbol: "BTCUSDT", OrderID: "1666800494330512128"},
			{Symbol: "ETHUSDT", OrderID: "1666800494330512130"},
		}})
		require.ErrorIs(t, err, errBatchOutcomeMismatch, "CancelBatchOrder must reject a reply that gives no outcome for its orders")
		assert.Nil(t, result, "CancelBatchOrder should return no result for a reply it cannot match to its orders")
	})
	requireOneRequest(t, "", oneOrderBatchReply, func(ex *Exchange) error {
		_, err := ex.CancelBatchOrder(t.Context(), &BatchCancelOrderRequest{Category: cSpot, Request: []BatchCancelOrderItem{{Symbol: "BTCUSDT", OrderID: "1666800494330512128"}}})
		return err
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	if mockTests && !e.HTTPRecording {
		_, err = e.CancelBatchOrder(t.Context(), &BatchCancelOrderRequest{Category: cOption, Request: []BatchCancelOrderItem{
			{Symbol: "BTC-26NOV24-92000-C", OrderID: "b551f227-7059-4fb5-a6a6-699c04dbd2f2"},
		}})
		require.ErrorIs(t, err, errBatchOutcomeMismatch, "CancelBatchOrder must reject a reply whose outcomes do not match its orders")
		_, err = e.CancelBatchOrder(t.Context(), &BatchCancelOrderRequest{Category: cLinear, Request: []BatchCancelOrderItem{
			{Symbol: "BTCUSDT", OrderLinkID: "linear-btc-04"},
		}})
		require.ErrorIs(t, err, errAPIResponse, "CancelBatchOrder must return an error reply")
	}
	result, err := e.CancelBatchOrder(t.Context(), &BatchCancelOrderRequest{Category: cSpot, Request: []BatchCancelOrderItem{
		{Symbol: "BTCUSDT", OrderID: "1666800494330512128"},
		{Symbol: "ATOMUSDT", OrderLinkID: "1666800494330512129"},
	}})
	require.NoError(t, err, "CancelBatchOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &BatchOrderResponse{
			List: []BatchOrderResult{
				{
					Category:    "spot",
					Symbol:      "BTCUSDT",
					OrderID:     "1666800494330512128",
					OrderLinkID: "spot-btc-03",
					Message:     "OK",
				},
				{
					Category:    "spot",
					Symbol:      "ATOMUSDT",
					OrderLinkID: "1666800494330512129",
					Code:        170213,
					Message:     "Order does not exist.",
				},
			},
		}
		assert.Equal(t, exp, result, "CancelBatchOrder should decode every field and each order's outcome")
		return
	}
	assert.Len(t, result.List, 2, "CancelBatchOrder should return an outcome for each order")
}

func TestBatchCancelOrderRequestPayload(t *testing.T) {
	t.Parallel()
	_, err := (*BatchCancelOrderRequest)(nil).Payload()
	require.ErrorIs(t, err, common.ErrNilPointer, "Payload must reject a nil request")
	_, err = (&BatchCancelOrderRequest{}).Payload()
	require.ErrorIs(t, err, errCategoryNotSet, "Payload must reject a request without a category")
	_, err = (&BatchCancelOrderRequest{Category: cSpot}).Payload()
	require.ErrorIs(t, err, errNoOrderPassed, "Payload must reject a request without orders")
	_, err = (&BatchCancelOrderRequest{Category: cSpot, Request: []BatchCancelOrderItem{{}}}).Payload()
	require.ErrorIs(t, err, errSymbolMissing, "Payload must validate each order")

	r := &BatchCancelOrderRequest{Category: cSpot, Request: []BatchCancelOrderItem{
		{Symbol: "BTCUSDT", OrderID: "1666800494330512128"},
		{Symbol: "ATOMUSDT", OrderLinkID: "1666800494330512129"},
	}}
	exp := map[string]any{"category": "spot", "request": []map[string]any{
		{"symbol": "BTCUSDT", "orderId": "1666800494330512128"},
		{"symbol": "ATOMUSDT", "orderLinkId": "1666800494330512129"},
	}}
	body, err := r.Payload()
	require.NoError(t, err, "Payload must not error")
	assert.Equal(t, exp, body, "Payload should send the category and every order")
}

func TestBatchCancelOrderItemPayload(t *testing.T) {
	t.Parallel()
	_, err := (*BatchCancelOrderItem)(nil).Payload()
	require.ErrorIs(t, err, common.ErrNilPointer, "Payload must reject a nil order")
	_, err = (&BatchCancelOrderItem{}).Payload()
	require.ErrorIs(t, err, errSymbolMissing, "Payload must reject an order without a symbol")
	_, err = (&BatchCancelOrderItem{Symbol: "BTCUSDT"}).Payload()
	require.ErrorIs(t, err, errEitherOrderIDOROrderLinkIDRequired, "Payload must reject an order without an ID")

	body, err := (&BatchCancelOrderItem{Symbol: "BTCUSDT", OrderID: "1666800494330512128", OrderLinkID: "spot-btc-03"}).Payload()
	require.NoError(t, err, "Payload must not error")
	exp := map[string]any{"symbol": "BTCUSDT", "orderId": "1666800494330512128", "orderLinkId": "spot-btc-03"}
	assert.Equal(t, exp, body, "Payload should send every documented parameter")
}

func TestSendBatchOrderRequest(t *testing.T) {
	t.Parallel()
	if !mockTests || e.HTTPRecording {
		t.Skip("sendBatchOrderRequest's failure cases need crafted replies, and its success case changes orders")
	}
	requireRefusal(t, func(ex *Exchange) error {
		_, err := ex.sendBatchOrderRequest(t.Context(), "/v5/order/amend-batch", map[string]any{"category": cOption}, amendOptionBatchOrderEPL, new(BatchOrderResponse))
		return err
	})
	var result BatchOrderResponse
	outcomes, err := e.sendBatchOrderRequest(t.Context(), "/v5/order/amend-batch", map[string]any{"category": cOption, "request": []map[string]any{
		{"symbol": "ETH-30DEC22-500-C", "orderIv": "6.8", "orderId": "b551f227-7059-4fb5-a6a6-699c04dbd2f2"},
		{"symbol": "ETH-30DEC22-700-C", "price": "650", "orderId": "fa6a595f-1a57-483f-b9d3-30e9c8235a52"},
	}}, amendOptionBatchOrderEPL, &result)
	require.NoError(t, err, "sendBatchOrderRequest must not error")
	expResult := BatchOrderResponse{List: []BatchOrderResult{
		{Category: "option", Symbol: "ETH-30DEC22-500-C", OrderID: "b551f227-7059-4fb5-a6a6-699c04dbd2f2", OrderLinkID: "option-amend-001"},
		{Category: "option", Symbol: "ETH-30DEC22-700-C", OrderID: "fa6a595f-1a57-483f-b9d3-30e9c8235a52"},
	}}
	assert.Equal(t, expResult, result, "sendBatchOrderRequest should decode the result into the given value")
	expOutcomes := []BatchOrderOutcome{{Message: "OK"}, {Code: 110001, Message: "order not exists or too late to replace"}}
	assert.Equal(t, expOutcomes, outcomes, "sendBatchOrderRequest should return each order's outcome from retExtInfo in the result's order")

	for _, tc := range []struct {
		name    string
		orderID string
		err     error
		errText string
	}{
		{name: "error reply", orderID: "c0ffee00-0000-4000-8000-000000000001", err: order.ErrOrderNotFound},
		{name: "null result", orderID: "c0ffee00-0000-4000-8000-000000000002", err: common.ErrNoResponse},
		{name: "no result", orderID: "c0ffee00-0000-4000-8000-000000000005", err: common.ErrNoResponse},
		{name: "retExtInfo that is not an object", orderID: "c0ffee00-0000-4000-8000-000000000003", errText: "decoding batch order outcomes"},
		{name: "result whose list is not an array", orderID: "c0ffee00-0000-4000-8000-000000000004", errText: "decoding batch order result"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var result BatchOrderResponse
			outcomes, err := e.sendBatchOrderRequest(t.Context(), "/v5/order/amend-batch", map[string]any{"category": cLinear, "request": []map[string]any{
				{"symbol": "BTCUSDT", "orderId": tc.orderID, "price": "61000"},
			}}, amendBatchOrderEPL, &result)
			if tc.err != nil {
				assert.ErrorIs(t, err, tc.err, "sendBatchOrderRequest should return the expected error")
			} else {
				assert.ErrorContains(t, err, tc.errText, "sendBatchOrderRequest should say which part of the reply did not decode")
			}
			assert.Nil(t, outcomes, "sendBatchOrderRequest should return no outcomes for a failed request")
		})
	}
}

func TestCheckBatchCounts(t *testing.T) {
	t.Parallel()
	require.NoError(t, checkBatchCounts(2, 2, 2), "checkBatchCounts must accept a result and an outcome for each order")
	for _, tc := range []struct{ results, outcomes int }{
		{results: 1, outcomes: 1},
		{results: 3, outcomes: 3},
		{results: 1, outcomes: 2},
		{results: 3, outcomes: 2},
		{results: 2, outcomes: 1},
		{results: 2, outcomes: 3},
	} {
		t.Run(fmt.Sprintf("%d results and %d outcomes", tc.results, tc.outcomes), func(t *testing.T) {
			t.Parallel()
			err := checkBatchCounts(2, tc.results, tc.outcomes)
			assert.ErrorIsf(t, err, errBatchOutcomeMismatch, "checkBatchCounts should reject %d results and %d outcomes for 2 orders", tc.results, tc.outcomes)
		})
	}
}

func TestApplyBatchOrderOutcomes(t *testing.T) {
	t.Parallel()
	orders := func() *BatchOrderResponse {
		return &BatchOrderResponse{List: []BatchOrderResult{
			{Category: "spot", Symbol: "BTCUSDT", OrderID: "1666800494330512128", OrderLinkID: "spot-btc-03"},
			{Category: "spot", Symbol: "ATOMUSDT", OrderLinkID: "1666800494330512129"},
		}}
	}
	for _, tc := range []struct {
		name     string
		resp     *BatchOrderResponse
		outcomes []BatchOrderOutcome
	}{
		{name: "no outcomes", resp: orders()},
		{name: "fewer outcomes than orders", resp: orders(), outcomes: []BatchOrderOutcome{{Message: "OK"}}},
		{name: "more outcomes than orders", resp: orders(), outcomes: []BatchOrderOutcome{{Message: "OK"}, {Code: 170213, Message: "Order does not exist."}, {Message: "OK"}}},
		// Lists that agree with each other but not with the orders sent cannot be matched to them either
		{name: "one result and outcome for two orders", resp: &BatchOrderResponse{List: orders().List[:1]}, outcomes: []BatchOrderOutcome{{Message: "OK"}}},
		{
			name:     "three results and outcomes for two orders",
			resp:     &BatchOrderResponse{List: append(orders().List, BatchOrderResult{Category: "spot", Symbol: "ETHUSDT", OrderLinkID: "spot-eth-03"})},
			outcomes: []BatchOrderOutcome{{Message: "OK"}, {Message: "OK"}, {Message: "OK"}},
		},
		// Nor can a result list that does not match the orders, whatever the outcomes
		{name: "one result and two outcomes for two orders", resp: &BatchOrderResponse{List: orders().List[:1]}, outcomes: []BatchOrderOutcome{{Message: "OK"}, {Message: "OK"}}},
		{
			name:     "three results and two outcomes for two orders",
			resp:     &BatchOrderResponse{List: append(orders().List, BatchOrderResult{Category: "spot", Symbol: "ETHUSDT", OrderLinkID: "spot-eth-03"})},
			outcomes: []BatchOrderOutcome{{Message: "OK"}, {Message: "OK"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := applyBatchOrderOutcomes(tc.resp, tc.outcomes, 2)
			assert.ErrorIsf(t, err, errBatchOutcomeMismatch, "applyBatchOrderOutcomes should reject %s", tc.name)
			assert.Nilf(t, result, "applyBatchOrderOutcomes should return no result with %s", tc.name)
		})
	}

	resp := orders()
	result, err := applyBatchOrderOutcomes(resp, []BatchOrderOutcome{{Message: "OK"}, {Code: 170213, Message: "Order does not exist."}}, 2)
	require.NoError(t, err, "applyBatchOrderOutcomes must not error")
	exp := &BatchOrderResponse{List: []BatchOrderResult{
		{Category: "spot", Symbol: "BTCUSDT", OrderID: "1666800494330512128", OrderLinkID: "spot-btc-03", Message: "OK"},
		{Category: "spot", Symbol: "ATOMUSDT", OrderLinkID: "1666800494330512129", Code: 170213, Message: "Order does not exist."},
	}}
	assert.Equal(t, exp, result, "applyBatchOrderOutcomes should give each order the outcome at its position, so a rejected order carries its error code")
	assert.Same(t, resp, result, "applyBatchOrderOutcomes should set the outcomes on the result it was given")
}

func TestGetBorrowQuota(t *testing.T) {
	t.Parallel()
	_, err := e.GetBorrowQuota(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetBorrowQuota must reject a nil request")
	_, err = e.GetBorrowQuota(t.Context(), &BorrowQuotaRequest{Symbol: "BTCUSDT", Side: "Buy"})
	require.ErrorIs(t, err, errCategoryNotSet, "GetBorrowQuota must reject a request without a category")
	_, err = e.GetBorrowQuota(t.Context(), &BorrowQuotaRequest{Category: cSpot, Side: "Buy"})
	require.ErrorIs(t, err, errSymbolMissing, "GetBorrowQuota must reject a request without a symbol")
	_, err = e.GetBorrowQuota(t.Context(), &BorrowQuotaRequest{Category: cSpot, Symbol: "BTCUSDT"})
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "GetBorrowQuota must reject a request without a side")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetBorrowQuota(t.Context(), &BorrowQuotaRequest{Category: cSpot, Symbol: "BTCUSDT", Side: "Buy"})
	require.NoError(t, err, "GetBorrowQuota must not error")
	if mockTests && !e.HTTPRecording {
		exp := &BorrowQuotaResponse{
			Symbol:               "BTCUSDT",
			Side:                 "Buy",
			MaxTradeQuantity:     6.6065,
			MaxTradeAmount:       218014.01330797,
			SpotMaxTradeQuantity: 0.2728,
			SpotMaxTradeAmount:   9004.75628594,
			BorrowCoin:           currency.USDT,
		}
		assert.Equal(t, exp, result, "GetBorrowQuota should decode every field")
		return
	}
	assert.Equal(t, "BTCUSDT", result.Symbol, "GetBorrowQuota should return the requested symbol")
}

func TestSetDisconnectCancelAll(t *testing.T) {
	t.Parallel()
	err := e.SetDisconnectCancelAll(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "SetDisconnectCancelAll must reject a nil request")
	err = e.SetDisconnectCancelAll(t.Context(), &SetDisconnectCancelAllRequest{TimeWindow: time.Millisecond * 500})
	require.ErrorIs(t, err, errDisconnectTimeWindowNotSet, "SetDisconnectCancelAll must reject a window under a second")
	requireRefusal(t, func(ex *Exchange) error {
		return ex.SetDisconnectCancelAll(t.Context(), &SetDisconnectCancelAllRequest{TimeWindow: 40 * time.Second})
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ctx := t.Context()
	for _, req := range []*SetDisconnectCancelAllRequest{
		{TimeWindow: 300 * time.Second},
		{Product: "DERIVATIVES", TimeWindow: 40 * time.Second},
	} {
		t.Run(fmt.Sprintf("product %q", req.Product), func(t *testing.T) {
			t.Parallel()
			assert.NoErrorf(t, e.SetDisconnectCancelAll(ctx, req), "SetDisconnectCancelAll should not error for product %q", req.Product)
		})
	}
}

func TestPreCheckOrder(t *testing.T) {
	t.Parallel()
	_, err := e.PreCheckOrder(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "PreCheckOrder must reject a nil request")
	_, err = e.PreCheckOrder(t.Context(), &PlaceOrderRequest{})
	require.ErrorIs(t, err, errCategoryNotSet, "PreCheckOrder must reject a request without a category")
	t.Run("limit order without a price", func(t *testing.T) {
		t.Parallel()
		_, err := e.PreCheckOrder(t.Context(), &PlaceOrderRequest{Category: cLinear, Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 0.01})
		assert.ErrorIs(t, err, order.ErrPriceMustBeSetIfLimitOrder, "PreCheckOrder should reject a limit order without a price")
	})
	req := &PlaceOrderRequest{Category: cLinear, Symbol: "BTCUSDT", Side: "Buy", OrderType: "Limit", Quantity: 0.01, Price: 28000, TimeInForce: "GTC", OrderLinkID: "test129"}
	requireRefusal(t, func(ex *Exchange) error {
		_, err := ex.PreCheckOrder(t.Context(), req)
		return err
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.PreCheckOrder(t.Context(), req)
	require.NoError(t, err, "PreCheckOrder must not error")
	if mockTests && !e.HTTPRecording {
		exp := &PreCheckOrderResponse{
			OrderID:                              "24920bdb-4019-4e37-ad1c-876e3a855ac3",
			OrderLinkID:                          "test129",
			PreInitialMarginRateScaledBy1E4:      30,
			PreMaintenanceMarginRateScaledBy1E4:  21,
			PostInitialMarginRateScaledBy1E4:     357,
			PostMaintenanceMarginRateScaledBy1E4: 294,
		}
		assert.Equal(t, exp, result, "PreCheckOrder should decode every field")
		return
	}
	assert.Positive(t, result.PostInitialMarginRateScaledBy1E4.Float64(), "PreCheckOrder should return the margin rate after the order")
}
