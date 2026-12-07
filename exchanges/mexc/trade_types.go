package mexc

import (
	"time"

	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/types"
)

const (
	typeFillOrKill        = "FILL_OR_KILL"
	typeImmediateOrCancel = "IMMEDIATE_OR_CANCEL"
	typeLimitMaker        = "LIMIT_MAKER"
	typeLimit             = "LIMIT"
	typeMarket            = "MARKET"
	typeStopLimit         = "STOP_LIMIT"
	typeStopMarketOrder   = "STOP_MARKET_ORDER"
	typePostOnly          = "POST_ONLY"
)

// OrderDetail represents an order detail
type OrderDetail struct {
	Symbol  string `json:"symbol"`
	OrderID string `json:"orderId"`
	// signed: -1 when the order is not part of an order list
	OrderListID                int64        `json:"orderListId"`
	Price                      types.Number `json:"price"`
	OriginalQuantity           types.Number `json:"origQty"`
	Type                       string       `json:"type"`
	Side                       string       `json:"side"`
	TransactTime               types.Time   `json:"transactTime"`
	ClientOrderID              string       `json:"clientOrderId"`
	ExecutedQuantity           types.Number `json:"executedQty"`
	CummulativeQuoteQuantity   types.Number `json:"cummulativeQuoteQty"`
	TimeInForce                string       `json:"timeInForce"`
	Status                     string       `json:"status"`
	OriginalClientOrderID      string       `json:"origClientOrderId"`
	StopPrice                  types.Number `json:"stopPrice"`
	IcebergQuantity            types.Number `json:"icebergQty"`
	Time                       types.Time   `json:"time"`
	UpdateTime                 types.Time   `json:"updateTime"`
	IsWorking                  bool         `json:"isWorking"`
	OriginalQuoteOrderQuantity types.Number `json:"origQuoteOrderQty"`
	// SelfTradePreventionMode is the self-trade prevention mode the order was placed with: empty (none),
	// cancel_maker, cancel_taker or cancel_both.
	SelfTradePreventionMode string `json:"stpMode"`
	// CancelReason is stp_cancel when the venue cancelled the order under its self-trade prevention mode.
	CancelReason string `json:"cancelReason"`
}

// CancelAllOrdersResponse is the acknowledgement of an account-wide cancel
type CancelAllOrdersResponse struct {
	// signed: the venue's status codes include negatives, e.g. -1121 for an invalid symbol
	Code      int64      `json:"code"`
	Message   string     `json:"msg"`
	Timestamp types.Time `json:"timestamp"`
}

// BatchOrderResult is one entry of a batch order creation response. MEXC returns a mixed array where
// a rejected order carries code and msg in place of the order fields; without them a rejected entry
// decodes to a zero-value OrderDetail a caller cannot tell from a placed order. It also carries
// newClientOrderId, the identifier the error record echoes (distinct from clientOrderId).
type BatchOrderResult struct {
	OrderDetail
	NewClientOrderID string `json:"newClientOrderId"`
	// signed: the venue's status codes include negatives, e.g. -1121 for an invalid symbol
	Code    int64  `json:"code"`
	Message string `json:"msg"`
}

// BatchOrderCreationRequest represents a batch order creation parameter
type BatchOrderCreationRequest struct {
	OrderType          string        `json:"type"`
	Price              types.Number  `json:"price,omitempty"`
	Quantity           types.Number  `json:"quantity,omitempty"`
	QuoteOrderQuantity types.Number  `json:"quoteOrderQty,omitempty"`
	Symbol             currency.Pair `json:"symbol"`
	Side               string        `json:"side,omitempty"`
	NewClientOrderID   string        `json:"newClientOrderId,omitempty"`
	// SelfTradePreventionMode selects self-trade prevention for the order: cancel_maker, cancel_taker or
	// cancel_both. Left empty the venue applies no self-trade restriction.
	SelfTradePreventionMode string `json:"stpMode,omitempty"`
}

// AccountTrade represents an account trade detail
type AccountTrade struct {
	Symbol        string `json:"symbol"`
	ID            string `json:"id"`
	ClientOrderID string `json:"clientOrderId"`
	OrderID       string `json:"orderId"`
	// signed: -1 when the order is not part of an order list
	OrderListID     int64         `json:"orderListId"`
	Commission      types.Number  `json:"commission"`
	CommissionAsset currency.Code `json:"commissionAsset"`
	IsBuyer         bool          `json:"isBuyer"`
	IsMaker         bool          `json:"isMaker"`
	IsBestMatch     bool          `json:"isBestMatch"`
	IsSelfTrade     bool          `json:"isSelfTrade"`
	Price           types.Number  `json:"price"`
	// Quantity keeps the venue's decimal so that the fills of an order sum exactly
	Quantity      types.PreciseNumber `json:"qty"`
	QuoteQuantity types.Number        `json:"quoteQty"`
	Time          types.Time          `json:"time"`
}

// NewOrderRequest holds the parameters of a new order or test order request
type NewOrderRequest struct {
	Symbol           currency.Pair
	NewClientOrderID string
	// Side is BUY or SELL
	Side string
	// OrderType is LIMIT, MARKET, LIMIT_MAKER, IMMEDIATE_OR_CANCEL or FILL_OR_KILL
	OrderType          string
	Quantity           float64
	QuoteOrderQuantity float64
	Price              float64
	// SelfTradePreventionMode selects self-trade prevention for the order: CANCEL_MAKER, CANCEL_TAKER or
	// CANCEL_BOTH. Left empty the venue applies no self-trade restriction
	SelfTradePreventionMode string
}

// AccountTradeListRequest holds the parameters of an account trade list request
type AccountTradeListRequest struct {
	Symbol    currency.Pair
	OrderID   string
	StartTime time.Time
	EndTime   time.Time
	Limit     uint64
}
