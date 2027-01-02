package kraken

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
)

var (
	errClientOrderIDWithUserReference = errors.New("client order ID cannot be sent with a user reference")
	errOrderIdentifierRequired        = errors.New("one kind of order identifier is required")
	errBatchSize                      = errors.New("invalid batch size")
	errInvalidTimeout                 = errors.New("invalid timeout")
)

// WebsocketAddOrder calls add_order, placing an order on the private websocket connection. Its updates are streamed on
// the executions channel
func (e *Exchange) WebsocketAddOrder(ctx context.Context, req *WebsocketAddOrderRequest) (*WebsocketAddOrderResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	symbol, err := e.websocketPairSymbol(req.Pair, req.PairName)
	if err != nil {
		return nil, err
	}
	orderParams, err := req.Order.params()
	if err != nil {
		return nil, err
	}
	params := &wsAddOrderParams{
		wsOrderParams: *orderParams,
		Symbol:        symbol,
		Validate:      req.Validate,
	}
	if !req.Deadline.IsZero() {
		params.Deadline = req.Deadline.UTC().Format(time.RFC3339Nano)
	}
	resp, err := e.wsPrivateRequest(ctx, "add_order", params)
	if err != nil {
		return nil, err
	}
	result := &WebsocketAddOrderResponse{TimeIn: resp.TimeIn, TimeOut: resp.TimeOut}
	return result, json.Unmarshal(resp.Result, result)
}

// WebsocketEditOrder calls edit_order, replacing a live order with a new order carrying the changed parameters and a
// new order ID. WebsocketAmendOrder changes an order in place, keeping its ID and, where possible, its queue priority
//
// Deprecated: Kraken decommissions edit_order on 1 February 2027; use WebsocketAmendOrder
func (e *Exchange) WebsocketEditOrder(ctx context.Context, req *WebsocketEditOrderRequest) (*WebsocketEditOrderResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if req.OrderID == "" {
		return nil, order.ErrOrderIDNotSet
	}
	symbol, err := e.websocketPairSymbol(req.Pair, req.PairName)
	if err != nil {
		return nil, err
	}
	if !isFiniteNonNegative(req.Quantity) || !isFiniteNonNegative(req.DisplayQuantity) {
		return nil, fmt.Errorf("%w: quantities must be finite and not negative", order.ErrAmountIsInvalid)
	}
	params := &wsEditOrderParams{
		OrderID:            req.OrderID,
		Symbol:             symbol,
		OrderQuantity:      req.Quantity,
		LimitPrice:         req.LimitPrice,
		DisplayQuantity:    req.DisplayQuantity,
		FeePreference:      req.FeePreference,
		PostOnly:           req.PostOnly,
		ReduceOnly:         req.ReduceOnly,
		Triggers:           req.Triggers,
		OrderUserReference: req.UserReference,
		Validate:           req.Validate,
	}
	if !req.Deadline.IsZero() {
		params.Deadline = req.Deadline.UTC().Format(time.RFC3339Nano)
	}
	resp, err := e.wsPrivateRequest(ctx, "edit_order", params)
	if err != nil {
		return nil, err
	}
	result := &WebsocketEditOrderResponse{TimeIn: resp.TimeIn, TimeOut: resp.TimeOut}
	return result, json.Unmarshal(resp.Result, result)
}

// WebsocketAmendOrder calls amend_order, changing an order's quantity, display quantity, limit price or trigger price in place,
// keeping its identifiers and, where possible, its queue priority. A quantity below the filled quantity cancels the
// remainder
func (e *Exchange) WebsocketAmendOrder(ctx context.Context, req *WebsocketAmendOrderRequest) (*WebsocketAmendOrderResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if (req.OrderID == "") == (req.ClientOrderID == "") {
		return nil, fmt.Errorf("%w: send either the order ID or the client order ID", errOrderIdentifierRequired)
	}
	if !isFiniteNonNegative(req.Quantity) || !isFiniteNonNegative(req.DisplayQuantity) {
		return nil, fmt.Errorf("%w: quantities must be finite and not negative", order.ErrAmountIsInvalid)
	}
	params := &wsAmendOrderParams{
		OrderID:          req.OrderID,
		ClientOrderID:    req.ClientOrderID,
		OrderQuantity:    req.Quantity,
		DisplayQuantity:  req.DisplayQuantity,
		LimitPrice:       wsLimitPrice(req.LimitPrice, req.LimitPriceType),
		LimitPriceType:   req.LimitPriceType,
		PostOnly:         req.PostOnly,
		TriggerPrice:     req.TriggerPrice,
		TriggerPriceType: req.TriggerPriceType,
	}
	if err := checkPairFilter(req.Pair); err != nil {
		return nil, err
	}
	if req.PairName != "" || !req.Pair.IsEmpty() {
		symbol, err := e.websocketPairSymbol(req.Pair, req.PairName)
		if err != nil {
			return nil, err
		}
		params.Symbol = symbol
	}
	if !req.Deadline.IsZero() {
		params.Deadline = req.Deadline.UTC().Format(time.RFC3339Nano)
	}
	resp, err := e.wsPrivateRequest(ctx, "amend_order", params)
	if err != nil {
		return nil, err
	}
	result := &WebsocketAmendOrderResponse{TimeIn: resp.TimeIn, TimeOut: resp.TimeOut}
	return result, json.Unmarshal(resp.Result, result)
}

// WebsocketCancelOrders calls cancel_order, cancelling orders by order ID or by client order ID. Kraken replies for
// each order on its own, so each result reports its order's outcome. It does not cancel by user reference, as a
// reference can tag any number of orders and Kraken replies for each one it cancels, so the replies to wait for are
// unknown; instead, CancelExistingOrder cancels by user reference over REST and reports the count, and
// WebsocketBatchCancelOrders takes 2 to 50 user references
func (e *Exchange) WebsocketCancelOrders(ctx context.Context, req *WebsocketCancelOrdersRequest) ([]WebsocketCancelOrderResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	var kinds, expected int
	for _, n := range []int{len(req.OrderIDs), len(req.ClientOrderIDs)} {
		if n != 0 {
			kinds++
			expected = n
		}
	}
	if kinds != 1 {
		return nil, fmt.Errorf("%w: send either order IDs or client order IDs", errOrderIdentifierRequired)
	}
	params := &wsCancelOrderParams{
		OrderIDs:       req.OrderIDs,
		ClientOrderIDs: req.ClientOrderIDs,
	}
	resps, err := e.wsPrivateRequests(ctx, "cancel_order", params, expected)
	if err != nil {
		return nil, err
	}
	results := make([]WebsocketCancelOrderResponse, len(resps))
	for i := range resps {
		results[i].TimeIn, results[i].TimeOut = resps[i].TimeIn, resps[i].TimeOut
		if !resps[i].Success {
			results[i].Error = &APIError{Errors: []string{resps[i].Error}}
			continue
		}
		if err := json.Unmarshal(resps[i].Result, &results[i]); err != nil {
			return nil, err
		}
	}
	return results, nil
}

// WebsocketCancelAllOpenOrders calls cancel_all, cancelling every open order, including untriggered ones
func (e *Exchange) WebsocketCancelAllOpenOrders(ctx context.Context) (*WebsocketCancelAllOpenOrdersResponse, error) {
	resp, err := e.wsPrivateRequest(ctx, "cancel_all", &wsTokenParams{})
	if err != nil {
		return nil, err
	}
	result := &WebsocketCancelAllOpenOrdersResponse{TimeIn: resp.TimeIn, TimeOut: resp.TimeOut}
	return result, json.Unmarshal(resp.Result, result)
}

// WebsocketCancelAllOrdersAfter calls cancel_all_orders_after, Kraken's dead man's switch: every order is cancelled
// unless another request resets the timer within timeout, which is sent in whole seconds and must be under a day. A
// zero timeout disables the switch. Kraken suggests a 60 second timeout reset every 15 to 30 seconds
func (e *Exchange) WebsocketCancelAllOrdersAfter(ctx context.Context, timeout time.Duration) (*WebsocketCancelAllOrdersAfterResponse, error) {
	if timeout < 0 || (timeout > 0 && timeout < time.Second) || timeout >= 24*time.Hour {
		return nil, fmt.Errorf("%w: %s must be 0 or from a second to under a day", errInvalidTimeout, timeout)
	}
	resp, err := e.wsPrivateRequest(ctx, "cancel_all_orders_after", &wsCancelAfterParams{Timeout: uint64(timeout / time.Second)})
	if err != nil {
		return nil, err
	}
	result := &WebsocketCancelAllOrdersAfterResponse{TimeIn: resp.TimeIn, TimeOut: resp.TimeOut}
	return result, json.Unmarshal(resp.Result, result)
}

// WebsocketBatchAddOrders calls batch_add, placing 2 to 15 orders on one pair. Kraken rejects the whole batch when an
// order fails validation, while an order failing pre-match checks such as funding is rejected alone. The results are in
// the orders' order
func (e *Exchange) WebsocketBatchAddOrders(ctx context.Context, req *WebsocketBatchAddOrdersRequest) ([]WebsocketAddOrderResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if len(req.Orders) < 2 || len(req.Orders) > 15 {
		return nil, fmt.Errorf("%w: %d orders, 2 to 15 are allowed", errBatchSize, len(req.Orders))
	}
	symbol, err := e.websocketPairSymbol(req.Pair, req.PairName)
	if err != nil {
		return nil, err
	}
	params := &wsBatchAddParams{
		Symbol:   symbol,
		Orders:   make([]wsOrderParams, len(req.Orders)),
		Validate: req.Validate,
	}
	for i := range req.Orders {
		o, err := req.Orders[i].params()
		if err != nil {
			return nil, err
		}
		params.Orders[i] = *o
	}
	if !req.Deadline.IsZero() {
		params.Deadline = req.Deadline.UTC().Format(time.RFC3339Nano)
	}
	resp, err := e.wsPrivateRequest(ctx, "batch_add", params)
	if err != nil {
		return nil, err
	}
	var results []WebsocketAddOrderResponse
	if err := json.Unmarshal(resp.Result, &results); err != nil {
		return nil, err
	}
	for i := range results {
		results[i].TimeIn, results[i].TimeOut = resp.TimeIn, resp.TimeOut
	}
	return results, nil
}

// WebsocketBatchCancelOrders calls batch_cancel, cancelling 2 to 50 orders by order ID or user reference, and by client
// order ID
func (e *Exchange) WebsocketBatchCancelOrders(ctx context.Context, req *WebsocketBatchCancelOrdersRequest) (*WebsocketBatchCancelOrdersResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if n := len(req.Orders) + len(req.ClientOrderIDs); n < 2 || n > 50 {
		return nil, fmt.Errorf("%w: %d orders, 2 to 50 are allowed", errBatchSize, n)
	}
	params := &wsBatchCancelParams{Orders: req.Orders, ClientOrderIDs: req.ClientOrderIDs}
	if params.Orders == nil {
		// Kraken lists orders as a required array, with no exception for client order IDs alone
		params.Orders = []string{}
	}
	resp, err := e.wsPrivateRequest(ctx, "batch_cancel", params)
	if err != nil {
		return nil, err
	}
	result := &WebsocketBatchCancelOrdersResponse{TimeIn: resp.TimeIn, TimeOut: resp.TimeOut}
	return result, json.Unmarshal(resp.Result, result)
}

// websocketPairSymbol returns the symbol a websocket request sends: pairName as given, for symbols a Pair's currency
// codes would change, or else pair's display symbol
func (e *Exchange) websocketPairSymbol(pair currency.Pair, pairName string) (string, error) {
	switch {
	case pairName != "" && !pair.IsEmpty():
		return "", errPairNameConflict
	case pairName != "":
		return pairName, nil
	case !pair.IsPopulated():
		return "", currency.ErrCurrencyPairEmpty
	}
	return e.displaySymbol(pair), nil
}

// params validates an order and returns its request parameters
func (o *WebsocketOrder) params() (*wsOrderParams, error) {
	if o.OrderType == "" {
		return nil, order.ErrTypeIsInvalid
	}
	if o.Side == "" {
		return nil, order.ErrSideIsInvalid
	}
	if !isFinitePositive(o.Quantity) {
		return nil, fmt.Errorf("%w: %v", order.ErrAmountIsInvalid, o.Quantity)
	}
	if !isFiniteNonNegative(o.DisplayQuantity) || !isFiniteNonNegative(o.CashOrderQuantity) {
		return nil, fmt.Errorf("%w: display and cash order quantities must be finite and not negative", order.ErrAmountIsInvalid)
	}
	if o.ClientOrderID != "" && o.UserReference != 0 {
		return nil, errClientOrderIDWithUserReference
	}
	if o.TimeInForce == "gtd" && o.ExpireTime.IsZero() {
		return nil, fmt.Errorf("%w: GTD orders need an expiry", order.ErrInvalidTimeInForce)
	}
	p := &wsOrderParams{
		OrderType:           o.OrderType,
		Side:                o.Side,
		OrderQuantity:       o.Quantity,
		LimitPrice:          wsLimitPrice(o.LimitPrice, o.LimitPriceType),
		LimitPriceType:      o.LimitPriceType,
		Triggers:            o.Triggers,
		TimeInForce:         o.TimeInForce,
		Margin:              o.Margin,
		PostOnly:            o.PostOnly,
		ReduceOnly:          o.ReduceOnly,
		ClientOrderID:       o.ClientOrderID,
		OrderUserReference:  o.UserReference,
		DisplayQuantity:     o.DisplayQuantity,
		FeePreference:       o.FeePreference,
		SelfTradePrevention: o.SelfTradePrevention,
		CashOrderQuantity:   o.CashOrderQuantity,
		SenderSubID:         o.SenderSubID,
	}
	if c := o.Conditional; c != nil {
		p.Conditional = &wsConditionalOrder{WebsocketConditionalOrder: c, LimitPrice: wsLimitPrice(c.LimitPrice, c.LimitPriceType)}
	}
	if !o.EffectiveTime.IsZero() {
		p.EffectiveTime = o.EffectiveTime.UTC().Format(time.RFC3339)
	}
	if !o.ExpireTime.IsZero() {
		p.ExpireTime = o.ExpireTime.UTC().Format(time.RFC3339)
	}
	return p, nil
}

// wsLimitPrice returns a limit price as a request carries it, nil for one left unset. A 0 is only sent as an offset, which
// puts a trailing stop limit order's limit at its trigger price
func wsLimitPrice(price float64, priceType string) *float64 {
	if price == 0 && priceType != "quote" && priceType != "pct" {
		return nil
	}
	return &price
}

// wsPrivateRequest sends a request on the private connection with the websocket token added, returning its reply, or
// the error a failed reply carries
func (e *Exchange) wsPrivateRequest(ctx context.Context, method string, params wsTokenSetter) (*wsResponse, error) {
	resps, err := e.wsPrivateRequests(ctx, method, params, 1)
	if err != nil {
		return nil, err
	}
	if !resps[0].Success {
		return nil, &APIError{Errors: []string{resps[0].Error}}
	}
	return &resps[0], nil
}

// wsPrivateRequests sends a request on the private connection with the websocket token added and returns its expected
// number of replies
func (e *Exchange) wsPrivateRequests(ctx context.Context, method string, params wsTokenSetter, expected int) ([]wsResponse, error) {
	conn, err := e.Websocket.GetConnection(wsPrivateConnection)
	if err != nil {
		return nil, err
	}
	token, err := e.websocketToken(ctx, false)
	if err != nil {
		return nil, err
	}
	params.setToken(token)
	req := &wsRequest{Method: method, Params: params, RequestID: e.MessageSequence()}
	raw, err := conn.SendMessageReturnResponses(ctx, request.Unset, req.RequestID, req, expected)
	if err != nil {
		return nil, err
	}
	resps := make([]wsResponse, len(raw))
	for i := range raw {
		if err := json.Unmarshal(raw[i], &resps[i]); err != nil {
			return nil, err
		}
	}
	return resps, nil
}
