package kraken

import (
	"context"
	"fmt"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"
	"unicode/utf8"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
)

// SendFuturesOrder calls Send order, placing an order on a futures contract. On a market with maker protection, an
// order that would take liquidity as it arrives is held for the market's window before it reaches the matching
// engine, so the response arrives after the hold and ProcessBefore must allow for it
func (e *Exchange) SendFuturesOrder(ctx context.Context, req *FuturesSendOrderRequest) (*FuturesSendOrderResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if err := futuresValidateNewOrder(req.Symbol, req.Side, req.OrderType, req.Size, req.LimitPrice, req.StopPrice, req.TrailingStopMaximumDeviation, req.TrailingStopDeviationUnit, req.ClientOrderID); err != nil {
		return nil, err
	}
	// An offset may be negative, so only one that is not finite is refused
	if !isFinite(req.LimitPriceOffsetValue) {
		return nil, fmt.Errorf("%w: limit price offset %v", errInvalidOrderPrice, req.LimitPriceOffsetValue)
	}
	if req.LimitPriceOffsetValue != 0 && req.LimitPriceOffsetUnit == "" {
		return nil, errFuturesLimitPriceOffsetUnitRequired
	}
	symbol, err := e.FormatSymbol(req.Symbol, asset.Futures)
	if err != nil {
		return nil, err
	}
	params := url.Values{}
	params.Set("symbol", symbol)
	params.Set("side", req.Side)
	params.Set("orderType", req.OrderType)
	params.Set("size", strconv.FormatFloat(req.Size, 'f', -1, 64))
	if req.LimitPrice != 0 {
		params.Set("limitPrice", strconv.FormatFloat(req.LimitPrice, 'f', -1, 64))
	}
	if req.StopPrice != 0 {
		params.Set("stopPrice", strconv.FormatFloat(req.StopPrice, 'f', -1, 64))
	}
	if req.ClientOrderID != "" {
		params.Set("cliOrdId", req.ClientOrderID)
	}
	if req.TriggerSignal != "" {
		params.Set("triggerSignal", req.TriggerSignal)
	}
	if req.ReduceOnly {
		params.Set("reduceOnly", "true")
	}
	if req.TrailingStopMaximumDeviation != 0 {
		params.Set("trailingStopMaxDeviation", strconv.FormatFloat(req.TrailingStopMaximumDeviation, 'f', -1, 64))
	}
	if req.TrailingStopDeviationUnit != "" {
		params.Set("trailingStopDeviationUnit", req.TrailingStopDeviationUnit)
	}
	// A zero offset is meaningful, so the offset is sent whenever its unit is
	if req.LimitPriceOffsetUnit != "" {
		params.Set("limitPriceOffsetValue", strconv.FormatFloat(req.LimitPriceOffsetValue, 'f', -1, 64))
		params.Set("limitPriceOffsetUnit", req.LimitPriceOffsetUnit)
	}
	if req.Broker != "" {
		params.Set("broker", req.Broker)
	}
	futuresSetProcessBefore(params, req.ProcessBefore)
	var resp *FuturesSendOrderResponse
	// Not retried: a timed-out attempt may have placed the order, and a retry could place it again
	return resp, e.SendFuturesAuthenticatedHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestFutures, http.MethodPost, "/api/v3/sendorder", params, futuresAlgorithmHeader(req.AlgorithmID), &resp)
}

// EditFuturesOrder calls Edit order, changing an open order's size or prices. Sending a trailing stop's maximum
// deviation and unit unchanged has Kraken recalculate its stop price. On a market with maker protection, an edit that
// would take liquidity is held like a placement, except that a smaller size applies at once
func (e *Exchange) EditFuturesOrder(ctx context.Context, req *FuturesEditOrderRequest) (*FuturesEditOrderResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if req.OrderID == "" && req.ClientOrderID == "" {
		return nil, order.ErrOrderIDNotSet
	}
	if err := futuresValidateEdit(req.Size, req.LimitPrice, req.StopPrice, req.TrailingStopMaximumDeviation, req.TrailingStopDeviationUnit); err != nil {
		return nil, err
	}
	params := url.Values{}
	if req.OrderID != "" {
		params.Set("orderId", req.OrderID)
	}
	if req.ClientOrderID != "" {
		params.Set("cliOrdId", req.ClientOrderID)
	}
	if req.Size != 0 {
		params.Set("size", strconv.FormatFloat(req.Size, 'f', -1, 64))
	}
	if req.LimitPrice != 0 {
		params.Set("limitPrice", strconv.FormatFloat(req.LimitPrice, 'f', -1, 64))
	}
	if req.StopPrice != 0 {
		params.Set("stopPrice", strconv.FormatFloat(req.StopPrice, 'f', -1, 64))
	}
	if req.TrailingStopMaximumDeviation != 0 {
		params.Set("trailingStopMaxDeviation", strconv.FormatFloat(req.TrailingStopMaximumDeviation, 'f', -1, 64))
	}
	if req.TrailingStopDeviationUnit != "" {
		params.Set("trailingStopDeviationUnit", req.TrailingStopDeviationUnit)
	}
	if req.QuantityMode != "" {
		params.Set("qtyMode", req.QuantityMode)
	}
	futuresSetProcessBefore(params, req.ProcessBefore)
	if futuresEditSetsOpenSize(req.Size, req.QuantityMode) {
		// Not retried: a timed-out attempt may have set the open size, and a retry would add back what has filled since
		ctx = request.WithRetryNotAllowed(ctx)
	}
	var resp *FuturesEditOrderResponse
	return resp, e.SendFuturesAuthenticatedHTTPRequest(ctx, exchange.RestFutures, http.MethodPost, "/api/v3/editorder", params, futuresAlgorithmHeader(req.AlgorithmID), &resp)
}

// futuresEditSetsOpenSize reports whether an edit's size is what stays open, as it is unless the mode is ABSOLUTE,
// rather than the order's total size, past fills included
func futuresEditSetsOpenSize(size float64, quantityMode string) bool {
	return size != 0 && quantityMode != "ABSOLUTE"
}

// CancelFuturesOrder calls Cancel order. On a market with maker protection, cancelling a held order does not stop it
// trading: Kraken answers the cancel at the end of the hold, once the order has taken what liquidity it can, and
// cancels only what would have rested
func (e *Exchange) CancelFuturesOrder(ctx context.Context, req *FuturesCancelOrderRequest) (*FuturesCancelOrderResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if req.OrderID == "" && req.ClientOrderID == "" {
		return nil, order.ErrOrderIDNotSet
	}
	params := url.Values{}
	if req.OrderID != "" {
		params.Set("order_id", req.OrderID)
	}
	if req.ClientOrderID != "" {
		params.Set("cliOrdId", req.ClientOrderID)
	}
	futuresSetProcessBefore(params, req.ProcessBefore)
	var resp *FuturesCancelOrderResponse
	return resp, e.SendFuturesAuthenticatedHTTPRequest(ctx, exchange.RestFutures, http.MethodPost, "/api/v3/cancelorder", params, futuresAlgorithmHeader(req.AlgorithmID), &resp)
}

// CancelAllFuturesOrders calls Cancel all orders, cancelling a contract's open orders, or every open order when the
// request or its symbol is empty. On a market with maker protection, a held order is still matched as submitted when
// its hold ends, and only what would have rested is cancelled; an order whose edit is held stays in the book until then
func (e *Exchange) CancelAllFuturesOrders(ctx context.Context, req *FuturesCancelAllOrdersRequest) (*FuturesCancelAllOrdersResponse, error) {
	params := url.Values{}
	var headers map[string]string
	if req != nil {
		if err := checkPairFilter(req.Symbol); err != nil {
			return nil, err
		}
		if !req.Symbol.IsEmpty() {
			symbol, err := e.FormatSymbol(req.Symbol, asset.Futures)
			if err != nil {
				return nil, err
			}
			params.Set("symbol", symbol)
		}
		headers = futuresAlgorithmHeader(req.AlgorithmID)
	}
	var resp *FuturesCancelAllOrdersResponse
	return resp, e.SendFuturesAuthenticatedHTTPRequest(ctx, exchange.RestFutures, http.MethodPost, "/api/v3/cancelallorders", params, headers, &resp)
}

// CancelAllFuturesOrdersAfter calls Dead man's switch, cancelling every order as CancelAllFuturesOrders does once the
// timeout passes, unless it is called again before then; a zero timeout deactivates the switch. Kraken recommends
// calling it every 15 to 20 seconds with a 60 second timeout
func (e *Exchange) CancelAllFuturesOrdersAfter(ctx context.Context, req *FuturesCancelAllOrdersAfterRequest) (*FuturesCancelAllOrdersAfterResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	// A fraction of a second would be truncated, and truncating a sub-second timeout to zero deactivates the switch
	if req.Timeout < 0 || req.Timeout%time.Second != 0 || req.Timeout > math.MaxUint32*time.Second {
		return nil, fmt.Errorf("%w: %s is not a whole number of seconds from 0 to %d", errFuturesInvalidTimeout, req.Timeout, uint32(math.MaxUint32))
	}
	params := url.Values{}
	params.Set("timeout", strconv.FormatInt(int64(req.Timeout/time.Second), 10))
	var resp *FuturesCancelAllOrdersAfterResponse
	return resp, e.SendFuturesAuthenticatedHTTPRequest(ctx, exchange.RestFutures, http.MethodPost, "/api/v3/cancelallordersafter", params, futuresAlgorithmHeader(req.AlgorithmID), &resp)
}

// FuturesBatchOrder calls Batch order management, placing, editing and cancelling orders in one request, applying
// the instructions in the order given. On a market with maker protection, each instruction that would take liquidity
// is held on its own, while every other one, cancels included, is processed at once wherever it comes in the batch
func (e *Exchange) FuturesBatchOrder(ctx context.Context, req *FuturesBatchOrderRequest) (*FuturesBatchOrderResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if len(req.Instructions) == 0 {
		return nil, fmt.Errorf("%w: no batch instructions", common.ErrEmptyParams)
	}
	if len(req.Instructions) > 500 {
		return nil, fmt.Errorf("%w: %d batch instructions exceed 500", errFuturesTooManyEntries, len(req.Instructions))
	}
	batch := futuresBatchOrderJSON{BatchOrder: make([]futuresBatchInstructionJSON, len(req.Instructions))}
	for i := range req.Instructions {
		instruction, err := e.futuresBatchInstruction(&req.Instructions[i])
		if err != nil {
			return nil, fmt.Errorf("batch instruction %d: %w", i, err)
		}
		batch.BatchOrder[i] = instruction
	}
	data, err := json.Marshal(batch)
	if err != nil {
		return nil, err
	}
	params := url.Values{}
	params.Set("json", string(data))
	if req.Broker != "" {
		params.Set("broker", req.Broker)
	}
	futuresSetProcessBefore(params, req.ProcessBefore)
	if slices.ContainsFunc(req.Instructions, func(i FuturesBatchInstruction) bool {
		return i.Send != nil || (i.Edit != nil && futuresEditSetsOpenSize(i.Edit.Size, i.Edit.QuantityMode))
	}) {
		// Not retried: a timed-out attempt may have placed the orders or set an open size, and a retry could place them
		// again or add back what has filled since
		ctx = request.WithRetryNotAllowed(ctx)
	}
	var resp *FuturesBatchOrderResponse
	return resp, e.SendFuturesAuthenticatedHTTPRequest(ctx, exchange.RestFutures, http.MethodPost, "/api/v3/batchorder", params, futuresAlgorithmHeader(req.AlgorithmID), &resp)
}

// futuresBatchInstruction validates a batch instruction and converts it to the form Batch order management takes
func (e *Exchange) futuresBatchInstruction(instruction *FuturesBatchInstruction) (futuresBatchInstructionJSON, error) {
	var kinds int
	for _, set := range []bool{instruction.Send != nil, instruction.Edit != nil, instruction.Cancel != nil} {
		if set {
			kinds++
		}
	}
	if kinds != 1 {
		return futuresBatchInstructionJSON{}, fmt.Errorf("%w: %d of send, edit and cancel set, expected 1", errFuturesInvalidBatchInstruction, kinds)
	}
	switch {
	case instruction.Send != nil:
		send := instruction.Send
		if send.OrderTag == "" {
			return futuresBatchInstructionJSON{}, errFuturesOrderTagRequired
		}
		if err := futuresValidateNewOrder(send.Symbol, send.Side, send.OrderType, send.Size, send.LimitPrice, send.StopPrice, send.TrailingStopMaximumDeviation, send.TrailingStopDeviationUnit, send.ClientOrderID); err != nil {
			return futuresBatchInstructionJSON{}, err
		}
		symbol, err := e.FormatSymbol(send.Symbol, asset.Futures)
		if err != nil {
			return futuresBatchInstructionJSON{}, err
		}
		return futuresBatchInstructionJSON{
			Order:                        "send",
			OrderTag:                     send.OrderTag,
			OrderType:                    send.OrderType,
			Symbol:                       symbol,
			Side:                         send.Side,
			Size:                         send.Size,
			LimitPrice:                   send.LimitPrice,
			StopPrice:                    send.StopPrice,
			ClientOrderID:                send.ClientOrderID,
			TriggerSignal:                send.TriggerSignal,
			ReduceOnly:                   send.ReduceOnly,
			TrailingStopMaximumDeviation: send.TrailingStopMaximumDeviation,
			TrailingStopDeviationUnit:    send.TrailingStopDeviationUnit,
		}, nil
	case instruction.Edit != nil:
		edit := instruction.Edit
		if edit.OrderID == "" && edit.ClientOrderID == "" {
			return futuresBatchInstructionJSON{}, order.ErrOrderIDNotSet
		}
		if err := futuresValidateEdit(edit.Size, edit.LimitPrice, edit.StopPrice, edit.TrailingStopMaximumDeviation, edit.TrailingStopDeviationUnit); err != nil {
			return futuresBatchInstructionJSON{}, err
		}
		return futuresBatchInstructionJSON{
			Order:                        "edit",
			OrderID:                      edit.OrderID,
			ClientOrderID:                edit.ClientOrderID,
			Size:                         edit.Size,
			LimitPrice:                   edit.LimitPrice,
			StopPrice:                    edit.StopPrice,
			TrailingStopMaximumDeviation: edit.TrailingStopMaximumDeviation,
			TrailingStopDeviationUnit:    edit.TrailingStopDeviationUnit,
			QuantityMode:                 edit.QuantityMode,
		}, nil
	default:
		cancel := instruction.Cancel
		if cancel.OrderID == "" && cancel.ClientOrderID == "" {
			return futuresBatchInstructionJSON{}, order.ErrOrderIDNotSet
		}
		return futuresBatchInstructionJSON{Order: "cancel", OrderID: cancel.OrderID, ClientOrderID: cancel.ClientOrderID}, nil
	}
}

// GetFuturesOpenOrders calls Get open orders, returning every open order on every contract, newest first
func (e *Exchange) GetFuturesOpenOrders(ctx context.Context) (*FuturesOpenOrdersResponse, error) {
	var resp *FuturesOpenOrdersResponse
	return resp, e.SendFuturesAuthenticatedHTTPRequest(ctx, exchange.RestFutures, http.MethodGet, "/api/v3/openorders", nil, nil, &resp)
}

// GetFuturesOrdersStatus calls Get Specific Orders' Status, returning the status of the orders and trigger orders named
// that are open or closed within the last 5 seconds
func (e *Exchange) GetFuturesOrdersStatus(ctx context.Context, req *FuturesOrdersStatusRequest) (*FuturesOrdersStatusResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if len(req.OrderIDs) == 0 && len(req.ClientOrderIDs) == 0 {
		return nil, order.ErrOrderIDNotSet
	}
	if slices.Contains(req.OrderIDs, "") || slices.Contains(req.ClientOrderIDs, "") {
		return nil, fmt.Errorf("%w: empty ID", order.ErrOrderIDNotSet)
	}
	params := url.Values{}
	for _, id := range req.OrderIDs {
		params.Add("orderIds", id)
	}
	for _, id := range req.ClientOrderIDs {
		params.Add("cliOrdIds", id)
	}
	var resp *FuturesOrdersStatusResponse
	return resp, e.SendFuturesAuthenticatedHTTPRequest(ctx, exchange.RestFutures, http.MethodPost, "/api/v3/orders/status", params, nil, &resp)
}

// futuresValidateNewOrder checks the parameters Send order and a batch's send instructions require
func futuresValidateNewOrder(symbol currency.Pair, side, orderType string, size, limitPrice, stopPrice, trailingStopMaximumDeviation float64, trailingStopDeviationUnit, clientOrderID string) error {
	switch {
	case !symbol.IsPopulated():
		return currency.ErrCurrencyPairEmpty
	case side == "":
		return order.ErrSideIsInvalid
	case orderType == "":
		return order.ErrTypeIsInvalid
	case !isFinitePositive(size):
		return fmt.Errorf("%w: size %v", order.ErrAmountIsInvalid, size)
	case stopPrice == 0 && (orderType == "stp" || orderType == "take_profit"):
		return fmt.Errorf("%w for a %s order", errFuturesStopPriceRequired, orderType)
	case orderType == "trailing_stop" && (trailingStopMaximumDeviation == 0 || trailingStopDeviationUnit == ""):
		return errFuturesTrailingStopDeviationRequired
	case utf8.RuneCountInString(clientOrderID) > 100:
		return fmt.Errorf("%w: %d characters exceed 100", errFuturesClientOrderIDTooLong, utf8.RuneCountInString(clientOrderID))
	}
	if err := futuresValidatePrices(limitPrice, stopPrice); err != nil {
		return err
	}
	return futuresValidateTrailingStopDeviation(trailingStopMaximumDeviation, trailingStopDeviationUnit)
}

// futuresValidateEdit checks the size, prices and trailing stop deviation Edit order and a batch's edit instructions
// change, each of which 0 leaves unchanged
func futuresValidateEdit(size, limitPrice, stopPrice, trailingStopMaximumDeviation float64, trailingStopDeviationUnit string) error {
	if !isFiniteNonNegative(size) {
		return fmt.Errorf("%w: size %v", order.ErrAmountIsInvalid, size)
	}
	if err := futuresValidatePrices(limitPrice, stopPrice); err != nil {
		return err
	}
	return futuresValidateTrailingStopDeviation(trailingStopMaximumDeviation, trailingStopDeviationUnit)
}

// futuresValidatePrices checks an order's limit and stop prices, which 0 leaves unset and which must otherwise be
// finite and positive
func futuresValidatePrices(limitPrice, stopPrice float64) error {
	if !isFiniteNonNegative(limitPrice) {
		return fmt.Errorf("%w: limit price %v", errInvalidOrderPrice, limitPrice)
	}
	if !isFiniteNonNegative(stopPrice) {
		return fmt.Errorf("%w: stop price %v", errInvalidOrderPrice, stopPrice)
	}
	return nil
}

// futuresValidateTrailingStopDeviation checks a trailing stop's maximum deviation, which 0 leaves unset, which must
// otherwise be finite and positive, and which as a percentage must be from 0.1 to 50. Kraken's specification bounds
// every deviation so, but its own example trails by 100 in quote currency
func futuresValidateTrailingStopDeviation(maximumDeviation float64, unit string) error {
	switch {
	case !isFiniteNonNegative(maximumDeviation):
		return fmt.Errorf("%w: %v", errFuturesInvalidTrailingStopDeviation, maximumDeviation)
	case maximumDeviation != 0 && unit == "PERCENT" && (maximumDeviation < 0.1 || maximumDeviation > 50):
		return fmt.Errorf("%w: %v percent is outside 0.1 to 50", errFuturesInvalidTrailingStopDeviation, maximumDeviation)
	}
	return nil
}

// futuresSetProcessBefore sets the processBefore parameter when the time is set, in the microsecond precision of
// Kraken's example
func futuresSetProcessBefore(params url.Values, processBefore time.Time) {
	if !processBefore.IsZero() {
		params.Set("processBefore", processBefore.UTC().Format("2006-01-02T15:04:05.000000Z07:00"))
	}
}

// futuresAlgorithmHeader returns the algoId header the order management endpoints take, or nil without an algorithm ID
func futuresAlgorithmHeader(algorithmID string) map[string]string {
	if algorithmID == "" {
		return nil
	}
	return map[string]string{"algoId": algorithmID}
}
