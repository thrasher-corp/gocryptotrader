package mexc

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// NewTestOrder creates and validates a new order but does not send it into the matching engine.
func (e *Exchange) NewTestOrder(ctx context.Context, req *NewOrderRequest) (*OrderDetail, error) {
	return e.sendSpotOrder(ctx, req, "order/test", testNewOrderEPL)
}

// NewOrder creates a new order
func (e *Exchange) NewOrder(ctx context.Context, req *NewOrderRequest) (*OrderDetail, error) {
	// Not retried: a timed-out attempt may already have been applied, and a retry would repeat it
	return e.sendSpotOrder(request.WithRetryNotAllowed(ctx), req, "order", newOrderEPL)
}

// sendSpotOrder sends a new order to path, where order places it and order/test only validates it, drawing on the
// path's rate limit
func (e *Exchange) sendSpotOrder(ctx context.Context, req *NewOrderRequest, path string, epl request.EndpointLimit) (*OrderDetail, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if req.Symbol.IsEmpty() {
		return nil, currency.ErrSymbolStringEmpty
	}
	if req.Side == "" {
		return nil, order.ErrSideIsInvalid
	}
	if req.OrderType == "" {
		return nil, order.ErrTypeIsInvalid
	}
	orderType := strings.ToUpper(req.OrderType)
	if err := validateSpotOrderParams(orderType, req.Quantity, req.QuoteOrderQuantity, req.Price); err != nil {
		return nil, err
	}
	params := url.Values{}
	params.Set("symbol", req.Symbol.String())
	params.Set("side", req.Side)
	params.Set("type", orderType)
	quantity, quoteOrderQuantity, price := spotOrderAmounts(orderType, req.Quantity, req.QuoteOrderQuantity, req.Price)
	if quantity > 0 {
		params.Set("quantity", strconv.FormatFloat(quantity, 'f', -1, 64))
	}
	if quoteOrderQuantity > 0 {
		params.Set("quoteOrderQty", strconv.FormatFloat(quoteOrderQuantity, 'f', -1, 64))
	}
	if price != 0 {
		params.Set("price", strconv.FormatFloat(price, 'f', -1, 64))
	}
	if req.NewClientOrderID != "" {
		params.Set("newClientOrderId", req.NewClientOrderID)
	}
	if req.SelfTradePreventionMode != "" {
		params.Set("stpMode", req.SelfTradePreventionMode)
	}
	var resp *OrderDetail
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, epl, http.MethodPost, path, params, nil, &resp, true)
}

// validateSpotOrderParams checks the amounts an order type requires before it is sent. It is shared by
// the single and batch order endpoints, which take the same order types and parameters.
func validateSpotOrderParams(orderType string, quantity, quoteOrderQuantity, price float64) error {
	switch orderType {
	case typeLimit, typeLimitMaker, typeImmediateOrCancel, typeFillOrKill:
		// LIMIT_MAKER, IMMEDIATE_OR_CANCEL and FILL_OR_KILL are limit order types on MEXC: all require a
		// quantity and a price.
		if quantity <= 0 {
			return fmt.Errorf("%w, quantity %v", limits.ErrAmountBelowMin, quantity)
		}
		if price <= 0 {
			return fmt.Errorf("%w, price %v", limits.ErrPriceBelowMin, price)
		}
	case typeMarket:
		if quantity <= 0 && quoteOrderQuantity <= 0 {
			return fmt.Errorf("%w, either quantity or quote order quantity must be filled", limits.ErrAmountBelowMin)
		}
	default:
		return fmt.Errorf("%w, order type %s", order.ErrUnsupportedOrderType, orderType)
	}
	return nil
}

// spotOrderAmounts returns the amounts an order of the given type is sent with; a zero amount is left
// off the request. A MARKET order takes quantity or quoteOrderQty and no price, so its price is dropped
// and a quote amount, when given, is sent alone. Other types are sent as given. It is shared by the
// single and batch order endpoints.
func spotOrderAmounts(orderType string, quantity, quoteOrderQuantity, price float64) (sendQuantity, sendQuoteOrderQuantity, sendPrice float64) {
	if orderType != typeMarket {
		return quantity, quoteOrderQuantity, price
	}
	if quoteOrderQuantity > 0 {
		return 0, quoteOrderQuantity, 0
	}
	return quantity, 0, 0
}

// OrderTypeStringFromOrderTypeAndTimeInForce returns a string representation of an order.Type instance.
func (e *Exchange) OrderTypeStringFromOrderTypeAndTimeInForce(oType order.Type, tif order.TimeInForce) (string, error) {
	// MEXC spot carries the time-in-force in the order type field: there is no separate timeInForce
	// parameter and no POST_ONLY type - post-only is LIMIT_MAKER. A limit order with IOC/FOK must be
	// sent as IMMEDIATE_OR_CANCEL/FILL_OR_KILL or the constraint is silently dropped to a plain LIMIT.
	switch oType {
	case order.Limit:
		// Time-in-force is a bit set, and a limit order already rests until cancelled, so only a GTC bit
		// can be set alongside the one constraint MEXC carries in the order type; any other bit would be
		// dropped on the wire.
		switch tif &^ order.GoodTillCancel {
		case order.UnknownTIF:
			return typeLimit, nil
		case order.PostOnly:
			return typeLimitMaker, nil
		case order.ImmediateOrCancel:
			return typeImmediateOrCancel, nil
		case order.FillOrKill:
			return typeFillOrKill, nil
		}
		return "", fmt.Errorf("%w %q for a limit order", order.ErrUnsupportedTimeInForce, tif)
	case order.Market:
		switch tif {
		case order.UnknownTIF, order.GoodTillCancel, order.ImmediateOrCancel:
			// A market order never rests, so an IOC market order (and the default) is a plain MARKET; the
			// IMMEDIATE_OR_CANCEL/FILL_OR_KILL types are limit-only on MEXC and require a price.
			return typeMarket, nil
		}
		// A market order can be neither all-or-nothing nor maker-only: MEXC has no market equivalent.
		return "", fmt.Errorf("%w %q for a market order", order.ErrUnsupportedTimeInForce, tif)
	case order.StopLimit:
		return typeStopLimit, nil
	case order.UnknownType:
		switch tif {
		case order.PostOnly:
			return typeLimitMaker, nil
		case order.ImmediateOrCancel:
			return typeImmediateOrCancel, nil
		case order.FillOrKill:
			return typeFillOrKill, nil
		}
	}
	// The order type is what has no MEXC mapping here; the time-in-force is usually empty. Lead with
	// the order type and name it so the message reads as one sentence, and keep both sentinels wrapped
	// so errors.Is still resolves either one.
	return "", fmt.Errorf("%w %q with %w", order.ErrUnsupportedOrderType, oType, order.ErrUnsupportedTimeInForce)
}

// StringToOrderTypeAndTimeInForce returns an order type from string
func (e *Exchange) StringToOrderTypeAndTimeInForce(oType string) (order.Type, order.TimeInForce, error) {
	switch oType {
	case typeLimit:
		return order.Limit, order.GoodTillCancel, nil
	case typeMarket:
		return order.Market, order.UnknownTIF, nil
	case typeLimitMaker:
		return order.Limit, order.PostOnly, nil
	case typePostOnly:
		return order.Limit, order.PostOnly, nil
	case typeImmediateOrCancel:
		return order.Limit, order.ImmediateOrCancel, nil
	case typeFillOrKill:
		return order.Limit, order.FillOrKill, nil
	case typeStopLimit:
		return order.StopLimit, order.UnknownTIF, nil
	case typeStopMarketOrder:
		// MEXC's market take-profit/stop-loss, documented as query only.
		return order.StopMarket, order.UnknownTIF, nil
	default:
		return order.UnknownType, order.UnknownTIF, order.ErrUnsupportedOrderType
	}
}

// spotBatchOrderLimit is the most orders one batch request places
const spotBatchOrderLimit = 20

// CreateBatchOrder places up to 20 orders for one symbol in a single request.
func (e *Exchange) CreateBatchOrder(ctx context.Context, args []BatchOrderCreationRequest) ([]*OrderDetail, error) {
	if len(args) == 0 {
		return nil, common.ErrEmptyParams
	}
	if len(args) > spotBatchOrderLimit {
		return nil, fmt.Errorf("%w: %d orders, at most %d", errTooManyOrders, len(args), spotBatchOrderLimit)
	}
	for i := range args {
		if args[i] == (BatchOrderCreationRequest{}) {
			return nil, common.ErrEmptyParams
		}
		if args[i].Symbol.IsEmpty() {
			return nil, currency.ErrSymbolStringEmpty
		}
		// Compared as sent, since pairs equal as currencies can be written as different symbols, and pairs split
		// differently as the same one
		if args[i].Symbol.String() != args[0].Symbol.String() {
			return nil, fmt.Errorf("%w: order %d is for %s, order 0 for %s", errMixedBatchSymbols, i, args[i].Symbol, args[0].Symbol)
		}
		if args[i].Side == "" {
			return nil, order.ErrSideIsInvalid
		}
		args[i].OrderType = strings.ToUpper(args[i].OrderType)
		if err := validateSpotOrderParams(args[i].OrderType, args[i].Quantity.Float64(), args[i].QuoteOrderQuantity.Float64(), args[i].Price.Float64()); err != nil {
			return nil, err
		}
		quantity, quoteOrderQuantity, price := spotOrderAmounts(args[i].OrderType, args[i].Quantity.Float64(), args[i].QuoteOrderQuantity.Float64(), args[i].Price.Float64())
		args[i].Quantity, args[i].QuoteOrderQuantity, args[i].Price = types.Number(quantity), types.Number(quoteOrderQuantity), types.Number(price)
	}
	batchOrders, err := json.Marshal(args)
	if err != nil {
		return nil, err
	}
	params := url.Values{}
	params.Set("batchOrders", string(batchOrders))
	// Decode into a type carrying code+msg: MEXC returns a mixed array where a rejected order carries
	// code+msg in place of the order fields. Decoding into []*OrderDetail turned a rejected entry into
	// a zero-value order the caller could not tell from a success.
	var raw []BatchOrderResult
	// Not retried: a timed-out attempt may already have been applied, and a retry would repeat it
	if err := e.SendHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, createBatchOrdersEPL, http.MethodPost, "batchOrders", params, nil, &raw, true); err != nil {
		return nil, err
	}
	resp := make([]*OrderDetail, 0, len(raw))
	var rejected error
	for i := range raw {
		if raw[i].Code != 0 {
			id := raw[i].NewClientOrderID
			if id == "" {
				id = raw[i].ClientOrderID
			}
			rejected = common.AppendError(rejected, fmt.Errorf("%w: order %q (code %d): %s", errBatchOrderRejected, id, raw[i].Code, raw[i].Message))
			continue
		}
		od := raw[i].OrderDetail
		if od.ClientOrderID == "" {
			od.ClientOrderID = raw[i].NewClientOrderID // placed entry echoes the caller id as newClientOrderId
		}
		resp = append(resp, &od)
	}
	return resp, rejected
}

// CancelTradeOrder cancels an order
func (e *Exchange) CancelTradeOrder(ctx context.Context, symbol currency.Pair, orderID, clientOrderID, newClientOrderID string) (*OrderDetail, error) {
	if symbol.IsEmpty() {
		return nil, currency.ErrSymbolStringEmpty
	}
	if orderID == "" && clientOrderID == "" {
		return nil, order.ErrOrderIDNotSet
	}
	params := url.Values{}
	params.Set("symbol", symbol.String())
	if orderID != "" {
		params.Set("orderId", orderID)
	}
	if clientOrderID != "" {
		params.Set("origClientOrderId", clientOrderID)
	}
	if newClientOrderID != "" {
		params.Set("newClientOrderId", newClientOrderID)
	}
	var resp *OrderDetail
	// Not retried: a timed-out attempt may already have been applied, and a retry would repeat it
	return resp, e.SendHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, cancelTradeOrderEPL, http.MethodDelete, "order", params, nil, &resp, true)
}

// CancelAllOpenOrdersBySymbol cancel all pending orders for a single symbol, including OCO pending orders.
func (e *Exchange) CancelAllOpenOrdersBySymbol(ctx context.Context, symbol currency.Pair) ([]*OrderDetail, error) {
	if symbol.IsEmpty() {
		return nil, currency.ErrSymbolStringEmpty
	}
	params := url.Values{}
	params.Set("symbol", symbol.String())
	var resp []*OrderDetail
	// Not retried: a timed-out attempt may already have been applied, and a retry would repeat it
	return resp, e.SendHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, cancelAllOpenOrdersBySymbolEPL, http.MethodDelete, "openOrders", params, nil, &resp, true)
}

// CancelAllOpenOrders cancels every open order of the account across all symbols. The venue confirms
// with code 200 and does not name the cancelled orders.
func (e *Exchange) CancelAllOpenOrders(ctx context.Context) error {
	var resp *CancelAllOrdersResponse
	// Not retried: a timed-out attempt may already have been applied, and a retry would repeat it
	if err := e.SendHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, cancelAllOrdersEPL, http.MethodDelete, "order/all", nil, nil, &resp, true); err != nil {
		return err
	}
	if resp.Code != 200 {
		return fmt.Errorf("%w: code %d: %s", errCancelAllOrdersFailed, resp.Code, resp.Message)
	}
	return nil
}

// GetOrderByID retrieves a single order
func (e *Exchange) GetOrderByID(ctx context.Context, symbol currency.Pair, clientOrderID, orderID string) (*OrderDetail, error) {
	if symbol.IsEmpty() {
		return nil, currency.ErrSymbolStringEmpty
	}
	params := url.Values{}
	params.Set("symbol", symbol.String())
	if clientOrderID == "" && orderID == "" {
		return nil, order.ErrClientOrderIDMustBeSet
	}
	if clientOrderID != "" {
		params.Set("origClientOrderId", clientOrderID)
	}
	if orderID != "" {
		params.Set("orderId", orderID)
	}
	var resp *OrderDetail
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getOrderByIDEPL, http.MethodGet, "order", params, nil, &resp, true)
}

// GetOpenOrders retrieves all open orders on a symbol. The venue accepts up to 5 comma-separated
// symbols in one request; this method asks for a single one.
func (e *Exchange) GetOpenOrders(ctx context.Context, symbol currency.Pair) ([]*OrderDetail, error) {
	if symbol.IsEmpty() {
		return nil, currency.ErrSymbolStringEmpty
	}
	params := url.Values{}
	params.Set("symbol", symbol.String())
	var resp []*OrderDetail
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getOpenOrdersEPL, http.MethodGet, "openOrders", params, nil, &resp, true)
}

// GetAllOrders retrieves all account orders including active, cancelled or completed orders. Without a
// time window the venue returns the last 24 hours; at most the last 7 days can be queried.
func (e *Exchange) GetAllOrders(ctx context.Context, symbol currency.Pair, startTime, endTime time.Time, limit uint64) ([]*OrderDetail, error) {
	if symbol.IsEmpty() {
		return nil, currency.ErrSymbolStringEmpty
	}
	if err := common.StartEndTimeCheckSkipZero(startTime, endTime); err != nil {
		return nil, err
	}
	params := url.Values{}
	params.Set("symbol", symbol.String())
	if !startTime.IsZero() {
		params.Set("startTime", strconv.FormatInt(startTime.UnixMilli(), 10))
	}
	if !endTime.IsZero() {
		params.Set("endTime", strconv.FormatInt(endTime.UnixMilli(), 10))
	}

	if limit > 0 {
		params.Set("limit", strconv.FormatUint(limit, 10))
	}
	var resp []*OrderDetail
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, allOrdersEPL, http.MethodGet, "allOrders", params, nil, &resp, true)
}

// GetAccountTradeList retrieves trades for a specific account and symbol. Only the last month of trades
// can be queried; limit defaults to 10 and is capped at 1000.
func (e *Exchange) GetAccountTradeList(ctx context.Context, req *AccountTradeListRequest) ([]*AccountTrade, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if req.Symbol.IsEmpty() {
		return nil, currency.ErrSymbolStringEmpty
	}
	if err := common.StartEndTimeCheckSkipZero(req.StartTime, req.EndTime); err != nil {
		return nil, err
	}
	params := url.Values{}
	params.Set("symbol", req.Symbol.String())
	if req.OrderID != "" {
		params.Set("orderId", req.OrderID)
	}
	if !req.StartTime.IsZero() {
		params.Set("startTime", strconv.FormatInt(req.StartTime.UnixMilli(), 10))
	}
	if !req.EndTime.IsZero() {
		params.Set("endTime", strconv.FormatInt(req.EndTime.UnixMilli(), 10))
	}

	if req.Limit > 0 {
		params.Set("limit", strconv.FormatUint(req.Limit, 10))
	}
	var resp []*AccountTrade
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, accountTradeListEPL, http.MethodGet, "myTrades", params, nil, &resp, true)
}
