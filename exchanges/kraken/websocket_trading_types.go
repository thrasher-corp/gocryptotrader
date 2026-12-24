package kraken

import (
	"time"

	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
)

// WebsocketOrder holds an order's parameters on add_order and batch_add
type WebsocketOrder struct {
	// OrderType is limit, market, iceberg, stop-loss, stop-loss-limit, take-profit, take-profit-limit, trailing-stop,
	// trailing-stop-limit or settle-position
	OrderType string
	// Side is buy or sell
	Side string
	// Quantity is in the base asset
	Quantity float64
	// LimitPrice is not sent when it is 0, unless LimitPriceType is quote or pct
	LimitPrice float64
	// LimitPriceType is static, pct for a percentage or quote for an offset in the quote currency. It defaults to static,
	// or to quote on a trailing-stop-limit order, whose limit price is an offset from the trigger price, with 0 putting the
	// limit at that price
	LimitPriceType string
	// Triggers sets a stop-loss, take-profit or trailing-stop order's trigger
	Triggers *WebsocketOrderTriggers
	// TimeInForce is gtc, the default, gtd, ioc or fok; fok is for limit orders only
	TimeInForce string
	// Margin funds the order on margin at the pair's maximum leverage
	Margin     bool
	PostOnly   bool
	ReduceOnly bool
	// EffectiveTime and ExpireTime schedule the order to the second; a gtd order expires up to a month ahead
	EffectiveTime time.Time
	ExpireTime    time.Time
	// ClientOrderID is a UUID, with or without dashes, or up to 18 characters of text. It cannot be sent with
	// UserReference
	ClientOrderID string
	// UserReference tags a group of orders; Kraken does not enforce its uniqueness. It is signed, as Kraken's user
	// references are 32-bit integers that may be negative
	UserReference int32
	// Conditional creates a close order for each fill of the order
	//
	// Deprecated: Kraken decommissions conditional orders from 1 February 2027, replacing them with add_group
	Conditional *WebsocketConditionalOrder
	// DisplayQuantity is an iceberg order's visible quantity, at least a fifteenth of Quantity
	DisplayQuantity float64
	// FeePreference is base or quote; quote is the default for buys and base for sells
	FeePreference string
	// SelfTradePrevention is cancel_newest, cancel_oldest or cancel_both
	SelfTradePrevention string
	// CashOrderQuantity is the order's quantity in the quote currency
	CashOrderQuantity float64
	// SenderSubID identifies a sub-account or trader for self trade prevention
	SenderSubID string
}

// WebsocketOrderTriggers sets a triggered order's trigger
type WebsocketOrderTriggers struct {
	// Reference is the price tracked: index or last
	Reference string `json:"reference,omitempty"`
	// Price is the trigger price, or with PriceType pct or quote a relative offset, such as -2 for 2% below the
	// reference. A trailing stop's price is its positive reversion from the peak
	Price     float64 `json:"price"`
	PriceType string  `json:"price_type,omitempty"`
}

// WebsocketConditionalOrder sets the close order each fill of an order creates, with the fill's quantity and opposite
// side
type WebsocketConditionalOrder struct {
	OrderType string `json:"order_type"`
	// LimitPrice is required on limit, stop-loss-limit and take-profit-limit close orders. It is not sent when it is 0,
	// unless LimitPriceType is quote or pct
	LimitPrice     float64 `json:"limit_price,omitempty"`
	LimitPriceType string  `json:"limit_price_type,omitempty"`
	// TriggerPrice and TriggerPriceType set a triggered close order's trigger
	TriggerPrice     float64 `json:"trigger_price,omitempty"`
	TriggerPriceType string  `json:"trigger_price_type,omitempty"`
}

// WebsocketAddOrderRequest holds the parameters of add_order
type WebsocketAddOrderRequest struct {
	Pair currency.Pair
	// PairName sends the pair's websocket symbol as given, in place of Pair, for symbols a Pair's currency codes would
	// change, such as the xStock AAPLx/USD
	PairName string
	Order    WebsocketOrder
	// Deadline is when the engine stops trying to match the order, from 500 milliseconds to 60 seconds ahead; Kraken
	// defaults to 5 seconds
	Deadline time.Time
	// Validate validates the order without placing it
	Validate bool
}

// WebsocketAddOrderResponse holds a placed order's identifiers
type WebsocketAddOrderResponse struct {
	OrderID       string `json:"order_id"`
	ClientOrderID string `json:"cl_ord_id"`
	// OrderUserReference is signed, as Kraken's user references are 32-bit integers that may be negative
	OrderUserReference int32     `json:"order_userref"`
	Warnings           []string  `json:"warnings"`
	TimeIn             time.Time `json:"-"`
	TimeOut            time.Time `json:"-"`
}

// WebsocketEditOrderRequest holds the parameters of edit_order. Kraken cannot edit triggered stop-loss or take-profit
// orders, orders with close orders attached, or orders identified by client order ID, and rejects a quantity below the
// filled quantity
type WebsocketEditOrderRequest struct {
	OrderID string
	// Pair is the order's pair, which cannot be changed
	Pair currency.Pair
	// PairName sends the pair's websocket symbol as given, in place of Pair, for symbols a Pair's currency codes would
	// change, such as the xStock AAPLx/USD
	PairName        string
	Quantity        float64
	LimitPrice      float64
	DisplayQuantity float64
	FeePreference   string
	PostOnly        bool
	ReduceOnly      bool
	Triggers        *WebsocketOrderTriggers
	// UserReference is placed on the new order; it does not identify the edited order. It is signed, as Kraken's user
	// references are 32-bit integers that may be negative
	UserReference int32
	Validate      bool
	Deadline      time.Time
}

// WebsocketEditOrderResponse holds the new order replacing an edited one
type WebsocketEditOrderResponse struct {
	OrderID         string    `json:"order_id"`
	OriginalOrderID string    `json:"original_order_id"`
	Warnings        []string  `json:"warnings"`
	TimeIn          time.Time `json:"-"`
	TimeOut         time.Time `json:"-"`
}

// WebsocketAmendOrderRequest holds the parameters of amend_order. Either OrderID or ClientOrderID identifies the order
type WebsocketAmendOrderRequest struct {
	OrderID       string
	ClientOrderID string
	// Pair or PairName names the order's pair, which an order on a non-crypto pair, such as an xStock, requires
	Pair currency.Pair
	// PairName sends the pair's websocket symbol as given, in place of Pair, for symbols a Pair's currency codes would
	// change, such as the xStock AAPLx/USD
	PairName string
	Quantity float64
	// DisplayQuantity is at least a fifteenth of the remaining quantity
	DisplayQuantity float64
	// LimitPrice is not sent when it is 0, unless LimitPriceType is quote or pct
	LimitPrice float64
	// LimitPriceType is static, the default except on trailing-stop-limit orders, pct or quote
	LimitPriceType string
	// PostOnly rejects a limit price change that cannot rest in the book
	PostOnly         bool
	TriggerPrice     float64
	TriggerPriceType string
	Deadline         time.Time
}

// WebsocketAmendOrderResponse holds an amend transaction's identifier
type WebsocketAmendOrderResponse struct {
	AmendID       string    `json:"amend_id"`
	OrderID       string    `json:"order_id"`
	ClientOrderID string    `json:"cl_ord_id"`
	Warnings      []string  `json:"warnings"`
	TimeIn        time.Time `json:"-"`
	TimeOut       time.Time `json:"-"`
}

// WebsocketCancelOrdersRequest holds the parameters of cancel_order. Exactly one kind of identifier may be sent; to
// cancel by user reference, use CancelExistingOrder or WebsocketBatchCancelOrders
type WebsocketCancelOrdersRequest struct {
	OrderIDs       []string
	ClientOrderIDs []string
}

// WebsocketCancelOrderResponse holds the outcome of cancelling one order; Error is set when it failed
type WebsocketCancelOrderResponse struct {
	OrderID       string    `json:"order_id"`
	ClientOrderID string    `json:"cl_ord_id"`
	Warnings      []string  `json:"warnings"`
	Error         error     `json:"-"`
	TimeIn        time.Time `json:"-"`
	TimeOut       time.Time `json:"-"`
}

// WebsocketCancelAllOpenOrdersResponse holds the number of orders cancel_all cancelled
type WebsocketCancelAllOpenOrdersResponse struct {
	Count    uint64    `json:"count"`
	Warnings []string  `json:"warnings"`
	TimeIn   time.Time `json:"-"`
	TimeOut  time.Time `json:"-"`
}

// WebsocketCancelAllOrdersAfterResponse holds the engine's time and when it will cancel every order
type WebsocketCancelAllOrdersAfterResponse struct {
	CurrentTime time.Time `json:"currentTime"`
	TriggerTime time.Time `json:"triggerTime"`
	TimeIn      time.Time `json:"-"`
	TimeOut     time.Time `json:"-"`
}

// UnmarshalJSON decodes the timer's times as CancelAllOrdersAfterResponse does, reading the trigger time Kraken sends as
// "0" once the timer is disabled as a zero time
func (c *WebsocketCancelAllOrdersAfterResponse) UnmarshalJSON(data []byte) error {
	var times CancelAllOrdersAfterResponse
	if err := json.Unmarshal(data, &times); err != nil {
		return err
	}
	c.CurrentTime, c.TriggerTime = times.CurrentTime, times.TriggerTime
	return nil
}

// WebsocketBatchAddOrdersRequest holds the parameters of batch_add
type WebsocketBatchAddOrdersRequest struct {
	Pair currency.Pair
	// PairName sends the pair's websocket symbol as given, in place of Pair, for symbols a Pair's currency codes would
	// change, such as the xStock AAPLx/USD
	PairName string
	Orders   []WebsocketOrder
	Deadline time.Time
	Validate bool
}

// WebsocketBatchCancelOrdersRequest holds the parameters of batch_cancel
type WebsocketBatchCancelOrdersRequest struct {
	// Orders holds order IDs or user references
	Orders         []string
	ClientOrderIDs []string
}

// WebsocketBatchCancelOrdersResponse holds the number of orders batch_cancel cancelled
type WebsocketBatchCancelOrdersResponse struct {
	Count    uint64    `json:"count"`
	Warnings []string  `json:"warnings"`
	TimeIn   time.Time `json:"-"`
	TimeOut  time.Time `json:"-"`
}

// wsTokenSetter is a private request's parameters, which carry the websocket token
type wsTokenSetter interface {
	setToken(string)
}

// wsTokenParams holds the websocket token of a private request
type wsTokenParams struct {
	Token string `json:"token"`
}

func (p *wsTokenParams) setToken(token string) {
	p.Token = token
}

// wsOrderParams holds an order's parameters as add_order and batch_add take them
type wsOrderParams struct {
	OrderType      string                  `json:"order_type"`
	Side           string                  `json:"side"`
	OrderQuantity  float64                 `json:"order_qty"`
	LimitPrice     *float64                `json:"limit_price,omitempty"`
	LimitPriceType string                  `json:"limit_price_type,omitempty"`
	Triggers       *WebsocketOrderTriggers `json:"triggers,omitempty"`
	TimeInForce    string                  `json:"time_in_force,omitempty"`
	Margin         bool                    `json:"margin,omitempty"`
	PostOnly       bool                    `json:"post_only,omitempty"`
	ReduceOnly     bool                    `json:"reduce_only,omitempty"`
	EffectiveTime  string                  `json:"effective_time,omitempty"`
	ExpireTime     string                  `json:"expire_time,omitempty"`
	ClientOrderID  string                  `json:"cl_ord_id,omitempty"`
	// OrderUserReference is signed, as Kraken's user references are 32-bit integers that may be negative
	OrderUserReference  int32               `json:"order_userref,omitempty"`
	Conditional         *wsConditionalOrder `json:"conditional,omitempty"`
	DisplayQuantity     float64             `json:"display_qty,omitempty"`
	FeePreference       string              `json:"fee_preference,omitempty"`
	SelfTradePrevention string              `json:"stp_type,omitempty"`
	CashOrderQuantity   float64             `json:"cash_order_qty,omitempty"`
	SenderSubID         string              `json:"sender_sub_id,omitempty"`
}

// wsConditionalOrder holds a conditional close order's parameters, with its limit price as wsLimitPrice returns it
type wsConditionalOrder struct {
	*WebsocketConditionalOrder
	LimitPrice *float64 `json:"limit_price,omitempty"`
}

// wsAddOrderParams holds the parameters of add_order
type wsAddOrderParams struct {
	wsOrderParams
	Symbol   string `json:"symbol"`
	Deadline string `json:"deadline,omitempty"`
	Validate bool   `json:"validate,omitempty"`
	wsTokenParams
}

// wsEditOrderParams holds the parameters of edit_order
type wsEditOrderParams struct {
	OrderID         string                  `json:"order_id"`
	Symbol          string                  `json:"symbol"`
	OrderQuantity   float64                 `json:"order_qty,omitempty"`
	LimitPrice      float64                 `json:"limit_price,omitempty"`
	DisplayQuantity float64                 `json:"display_qty,omitempty"`
	FeePreference   string                  `json:"fee_preference,omitempty"`
	PostOnly        bool                    `json:"post_only,omitempty"`
	ReduceOnly      bool                    `json:"reduce_only,omitempty"`
	Triggers        *WebsocketOrderTriggers `json:"triggers,omitempty"`
	// OrderUserReference is signed, as Kraken's user references are 32-bit integers that may be negative
	OrderUserReference int32  `json:"order_userref,omitempty"`
	Validate           bool   `json:"validate,omitempty"`
	Deadline           string `json:"deadline,omitempty"`
	wsTokenParams
}

// wsAmendOrderParams holds the parameters of amend_order
type wsAmendOrderParams struct {
	OrderID          string   `json:"order_id,omitempty"`
	ClientOrderID    string   `json:"cl_ord_id,omitempty"`
	Symbol           string   `json:"symbol,omitempty"`
	OrderQuantity    float64  `json:"order_qty,omitempty"`
	DisplayQuantity  float64  `json:"display_qty,omitempty"`
	LimitPrice       *float64 `json:"limit_price,omitempty"`
	LimitPriceType   string   `json:"limit_price_type,omitempty"`
	PostOnly         bool     `json:"post_only,omitempty"`
	TriggerPrice     float64  `json:"trigger_price,omitempty"`
	TriggerPriceType string   `json:"trigger_price_type,omitempty"`
	Deadline         string   `json:"deadline,omitempty"`
	wsTokenParams
}

// wsCancelOrderParams holds the parameters of cancel_order
type wsCancelOrderParams struct {
	OrderIDs       []string `json:"order_id,omitempty"`
	ClientOrderIDs []string `json:"cl_ord_id,omitempty"`
	wsTokenParams
}

// wsCancelAfterParams holds the parameters of cancel_all_orders_after
type wsCancelAfterParams struct {
	Timeout uint64 `json:"timeout"`
	wsTokenParams
}

// wsBatchAddParams holds the parameters of batch_add
type wsBatchAddParams struct {
	Symbol   string          `json:"symbol"`
	Orders   []wsOrderParams `json:"orders"`
	Deadline string          `json:"deadline,omitempty"`
	Validate bool            `json:"validate,omitempty"`
	wsTokenParams
}

// wsBatchCancelParams holds the parameters of batch_cancel
type wsBatchCancelParams struct {
	Orders         []string `json:"orders"`
	ClientOrderIDs []string `json:"cl_ord_id,omitempty"`
	wsTokenParams
}
