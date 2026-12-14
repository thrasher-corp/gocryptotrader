package cryptodotcom

import (
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fill"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
)

// The channels Crypto.com names for GoCryptoTrader's myOrders, myTrades and myAccount channels, and in their pushes
const (
	channelUserOrder   = "user.order"
	channelUserTrade   = "user.trade"
	channelUserBalance = "user.balance"
	// channelUserAdvancedOrder is the name some of Crypto.com's docs give the advanced order channel, whose subscriptions,
	// pushes and channel listings name it user.advance.order; a push naming it so is taken as an advanced order's
	channelUserAdvancedOrder = "user.advanced.order"
)

// userChannel returns the channel Crypto.com names for a user subscription's channel, erring for a channel Crypto.com
// does not serve, and for Crypto.com's names of the order, trade and balance channels, which are subscribed by
// GoCryptoTrader's
func userChannel(s *subscription.Subscription) (string, error) {
	switch s.Channel {
	case subscription.MyOrdersChannel:
		return channelUserOrder, nil
	case subscription.MyTradesChannel:
		return channelUserTrade, nil
	case subscription.MyAccountChannel:
		return channelUserBalance, nil
	case AdvancedOrdersChannel, TransactionsChannel, PositionsChannel, AccountRiskChannel, PositionBalanceChannel, OTCQuoteRequestsChannel, OTCQuotesChannel, OTCDealsChannel:
		return s.Channel, nil
	case channelUserOrder, channelUserTrade, channelUserBalance:
		return "", fmt.Errorf("%w: %q", subscription.ErrUseConstChannelName, s.Channel)
	default:
		return "", fmt.Errorf("%w: %q", subscription.ErrNotSupported, s.Channel)
	}
}

// userChannelByInstrument reports whether a user subscription names a channel for each instrument: an order or trade
// subscription for an asset's pairs does, and every other names one channel for the whole account
func userChannelByInstrument(s *subscription.Subscription, a asset.Item) (bool, error) {
	if _, err := userChannel(s); err != nil {
		return false, err
	}
	switch s.Channel {
	case subscription.MyOrdersChannel, AdvancedOrdersChannel, subscription.MyTradesChannel:
		return a != asset.Empty, nil
	default:
		return false, nil
	}
}

// userInstrumentChannel returns the channel Crypto.com names for a user subscription's channel of a pair of an asset
func (e *Exchange) userInstrumentChannel(s *subscription.Subscription, a asset.Item, p currency.Pair) (string, error) {
	channel, err := userChannel(s)
	if err != nil {
		return "", err
	}
	instrument, err := e.FormatSymbol(p, a)
	if err != nil {
		return "", err
	}
	return channel + "." + instrument, nil
}

// wsHandleUserOrders relays the account's orders, from the order and advanced order channels, as order details:
// subscribing returns the open orders, and later pushes carry orders as they change. An order whose detail cannot be
// told is reported, and the others relayed
func (e *Exchange) wsHandleUserOrders(ctx context.Context, push *websocketChannelPush) error {
	var orders []OrderResponse
	if err := decodePushData(push, &orders); err != nil {
		return err
	}
	details := make([]order.Detail, 0, len(orders))
	var errs error
	for i := range orders {
		d, err := e.userOrderDetail(&orders[i])
		if err != nil {
			errs = common.AppendError(errs, fmt.Errorf("%s order %s: %w", push.Channel, orders[i].OrderID, err))
			continue
		}
		details = append(details, *d)
	}
	if len(details) == 0 {
		return errs
	}
	return common.AppendError(errs, e.Websocket.DataHandler.Send(ctx, details))
}

// userOrderDetail returns an order as the detail of the asset it trades as, which a spot instrument's order names in its
// execution instructions when it trades on margin, and tracks it as a margin order or not for its trades, by its order
// ID and by the exchange order ID of an advanced order's accepted leg
func (e *Exchange) userOrderDetail(o *OrderResponse) (*order.Detail, error) {
	a := orderAsset(o.InstrumentName, o.ExecutionInstructions)
	// A client order ID is tracked only until the submission that sent it learns its outcome, as another order sharing
	// the ID may be in flight
	e.trackMarginOrder(a, o.OrderID)
	// An accepted leg's trades may name the exchange order ID Crypto.com assigns it rather than the leg's order ID
	e.trackMarginOrder(a, o.ExchangeOrderID)
	p, err := pairFromInstrument(a, o.InstrumentName)
	if err != nil {
		return nil, err
	}
	return e.orderDetail(o, a, p)
}

// marginOrdersCapacity is how many order IDs and client order IDs the margin order cache tracks before it forgets those
// least recently used
const marginOrdersCapacity = 10000

// marginOrderKey is an order's key in the margin order cache: its order ID, or its client order ID when client is set
type marginOrderKey struct {
	id     string
	client bool
}

// clientOrderSend is an order sent with a client order ID on an instrument and side, which the margin order cache
// tracks under the ID, in the order sent, until the order's outcome is known; seq is 0 for an order the cache does not
// track
type clientOrderSend struct {
	clientOrderID string
	instrument    string
	side          string
	seq           uint64
	margin        bool
}

// trackMarginOrder tracks whether an order on a spot instrument trades on margin by its order ID, for its trades, which
// name no asset, to be filled as the asset it trades as; an empty order ID is not tracked
func (e *Exchange) trackMarginOrder(a asset.Item, orderID string) {
	if e.marginOrders == nil || orderID == "" || (a != asset.Spot && a != asset.Margin) {
		return
	}
	e.marginOrders.Add(marginOrderKey{id: orderID}, a == asset.Margin)
}

// trackClientOrderID tracks an order about to be sent on a spot instrument with a client order ID, for its trades,
// which can arrive before its order ID does, until untrackClientOrderID is given the send it returns. Orders can share
// a client order ID, so each sent with one is tracked under it with its instrument and side, and the latest still
// awaiting its outcome on a trade's instrument and side tells whether the trade is a margin order's. An order trading
// as spot is tracked only behind a margin order, as the ID's trades are otherwise filled as spot already
func (e *Exchange) trackClientOrderID(a asset.Item, clientOrderID, instrument, side string) clientOrderSend {
	if e.marginOrders == nil || clientOrderID == "" || (a != asset.Spot && a != asset.Margin) {
		return clientOrderSend{}
	}
	key := marginOrderKey{id: clientOrderID, client: true}
	e.clientOrderIDsMu.Lock()
	defer e.clientOrderIDsMu.Unlock()
	sends, _ := e.marginOrders.Get(key).([]clientOrderSend)
	if a == asset.Spot && len(sends) == 0 {
		return clientOrderSend{}
	}
	e.clientOrderSends++
	send := clientOrderSend{clientOrderID: clientOrderID, instrument: instrument, side: side, seq: e.clientOrderSends, margin: a == asset.Margin}
	// The tracked sends are replaced rather than changed, as isMarginOrder reads them without the lock
	e.marginOrders.Add(key, append(slices.Clip(sends), send))
	return send
}

// untrackClientOrderID stops tracking an order sent with a client order ID once its outcome is known, as when
// Crypto.com placed or refused it, and stops tracking the ID once no margin order sent with it awaits its outcome. The
// outcome of an order no longer tracked under the ID leaves the ID's place in the cache as it was
func (e *Exchange) untrackClientOrderID(send clientOrderSend) {
	if e.marginOrders == nil || send.seq == 0 {
		return
	}
	key := marginOrderKey{id: send.clientOrderID, client: true}
	e.clientOrderIDsMu.Lock()
	defer e.clientOrderIDsMu.Unlock()
	sends, _ := e.marginOrders.Peek(key).([]clientOrderSend)
	i := slices.IndexFunc(sends, func(s clientOrderSend) bool { return s.seq == send.seq })
	if i == -1 {
		return
	}
	sends = slices.Delete(slices.Clone(sends), i, i+1)
	if !slices.ContainsFunc(sends, func(s clientOrderSend) bool { return s.margin }) {
		e.marginOrders.Remove(key)
		return
	}
	e.marginOrders.Add(key, sends)
}

// isMarginOrder reports whether an order on an instrument and side is tracked as a margin order: by its order ID when
// that is tracked, else by its client order ID, as the latest order sent with it on the same instrument and side,
// ignoring letter case, that awaits its outcome is, and otherwise not
func (e *Exchange) isMarginOrder(orderID, clientOrderID, instrument, side string) bool {
	if e.marginOrders == nil {
		return false
	}
	// The client order ID is read before the order ID, as an answer tracks the order ID before it stops tracking the order
	// by its client order ID, so a read during the answer finds the order by one or the other. The order ID is marked as
	// used in the cache when it tells the order, else the client order ID, whether or not one of the orders sent with it is
	// on the instrument and side, as they still await their outcomes
	key := marginOrderKey{id: clientOrderID, client: true}
	sends, _ := e.marginOrders.Peek(key).([]clientOrderSend)
	isMargin, ok := e.marginOrders.Get(marginOrderKey{id: orderID}).(bool)
	if ok || len(sends) == 0 {
		return isMargin
	}
	e.marginOrders.Get(key)
	for _, s := range slices.Backward(sends) {
		if strings.EqualFold(s.instrument, instrument) && strings.EqualFold(s.side, side) {
			return s.margin
		}
	}
	return false
}

// wsHandleUserTrades relays the account's trades through the fills feed when it is enabled, else to the data handler as
// Crypto.com reports them. A trade carries no execution instructions, so a trade on a spot instrument is filled as margin
// when its order is tracked as a margin order, from the order and advanced order channels or from placing it, and
// otherwise as spot; a trade whose fill cannot be told is reported, and the others filled
func (e *Exchange) wsHandleUserTrades(ctx context.Context, push *websocketChannelPush) error {
	var trades []WebsocketUserTrade
	if err := decodePushData(push, &trades); err != nil {
		return err
	}
	if len(trades) == 0 {
		return nil
	}
	if !e.IsFillsFeedEnabled() {
		return e.Websocket.DataHandler.Send(ctx, trades)
	}
	fills := make([]fill.Data, 0, len(trades))
	var errs error
	for i := range trades {
		f, err := e.userTradeFill(&trades[i])
		if err != nil {
			errs = common.AppendError(errs, fmt.Errorf("%s trade %s: %w", push.Channel, trades[i].TradeID, err))
			continue
		}
		fills = append(fills, f)
	}
	return common.AppendError(errs, e.Websocket.Fills.Update(fills...))
}

// userTradeFill returns a trade as a fill of the asset its order trades as, timed to the nanosecond where Crypto.com
// sends the time so
func (e *Exchange) userTradeFill(t *WebsocketUserTrade) (fill.Data, error) {
	a := orderAsset(t.InstrumentName, nil)
	if a == asset.Spot && e.isMarginOrder(t.OrderID, t.ClientOrderID, t.InstrumentName, t.Side) {
		a = asset.Margin
	}
	p, err := pairFromInstrument(a, t.InstrumentName)
	if err != nil {
		return fill.Data{}, err
	}
	side, err := orderSideFromString(t.Side)
	if err != nil {
		return fill.Data{}, err
	}
	at := t.CreateTimeNano.Time()
	if at.IsZero() {
		at = t.CreateTime.Time()
	}
	return fill.Data{
		Timestamp:     at,
		Exchange:      e.Name,
		AssetType:     a,
		CurrencyPair:  p,
		Side:          side,
		OrderID:       t.OrderID,
		ClientOrderID: t.ClientOrderID,
		TradeID:       t.TradeID,
		Price:         t.TradedPrice.Float64(),
		Amount:        t.TradedQuantity.Float64(),
	}, nil
}

// wsHandleUserBalance saves the account's balances to the account store and relays them. Crypto.com keeps one wallet
// for spot, margin and derivatives, which is saved once, under spot, as UpdateAccountBalances saves it whichever asset
// asks, since the account store adds up every asset's balances. Crypto.com's docs leave out whether a push holds every
// currency, so the currencies a push leaves out are kept
func (e *Exchange) wsHandleUserBalance(ctx context.Context, push *websocketChannelPush) error {
	var balances []UserBalanceResponse
	if err := decodePushData(push, &balances); err != nil {
		return err
	}
	if len(balances) == 0 {
		return nil
	}
	creds, err := e.GetCredentials(ctx)
	if err != nil {
		return err
	}
	subAccts := accounts.SubAccounts{balanceSubAccount(asset.Spot, balances)}
	e.walletMu.Lock()
	err = e.Accounts.Save(ctx, subAccts, false)
	e.countWalletSave(creds)
	e.walletMu.Unlock()
	if err != nil {
		return err
	}
	return e.Websocket.DataHandler.Send(ctx, subAccts)
}

// wsHandleAccountRisk relays the account's risk, with the account the push names
func (e *Exchange) wsHandleAccountRisk(ctx context.Context, push *websocketChannelPush) error {
	var risks []WebsocketAccountRisk
	if err := decodePushData(push, &risks); err != nil {
		return err
	}
	if len(risks) == 0 {
		return nil
	}
	for i := range risks {
		risks[i].AccountID = push.AccountID
	}
	return e.Websocket.DataHandler.Send(ctx, risks)
}

// relayUserData relays the data a user channel's push holds, unless it holds none
func relayUserData[T any](ctx context.Context, e *Exchange, push *websocketChannelPush) error {
	var data []T
	if err := decodePushData(push, &data); err != nil {
		return err
	}
	if len(data) == 0 {
		return nil
	}
	return e.Websocket.DataHandler.Send(ctx, data)
}
