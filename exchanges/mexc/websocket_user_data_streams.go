package mexc

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fill"
	"github.com/thrasher-corp/gocryptotrader/exchanges/mexc/mexc_proto_types"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/log"
)

// GenerateListenKey starts a new data stream. The stream will close 60 minutes after creation unless a keepalive is sent.
func (e *Exchange) GenerateListenKey(ctx context.Context) (string, error) {
	var resp struct {
		ListenKey string `json:"listenKey"`
	}
	// Not retried: a timed-out attempt may already have been applied, and a retry would repeat it
	return resp.ListenKey, e.SendHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, listenKeyEPL, http.MethodPost, "userDataStream", nil, nil, &resp, true)
}

// GetListenKeys retrieves the account's valid listen keys, their total and how many more can be made
func (e *Exchange) GetListenKeys(ctx context.Context) (*ListenKeys, error) {
	var resp *ListenKeys
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, listenKeyEPL, http.MethodGet, "userDataStream", nil, nil, &resp, true)
}

// ExtendListenKey renews the user data stream so it stays open past its 60-minute expiry. The stream
// closes 60 minutes after creation unless a keepalive PUT is sent; wsConnectPrivate creates the key once,
// so without this the private stream silently dies after an hour.
func (e *Exchange) ExtendListenKey(ctx context.Context, listenKey string) error {
	if listenKey == "" {
		return errListenKeyRequired
	}
	values := url.Values{}
	values.Set("listenKey", listenKey)
	// Retried, unlike the other writes: a keepalive applied twice only sets the key's expiry 60 minutes after the
	// second, while one MEXC never applied would leave the key to expire as the renewer's next keepalive falls due
	return e.SendHTTPRequest(ctx, exchange.RestSpot, listenKeyEPL, http.MethodPut, "userDataStream", values, nil, nil, true)
}

// CloseListenKey closes a user data stream, releasing its listen key
func (e *Exchange) CloseListenKey(ctx context.Context, listenKey string) error {
	if listenKey == "" {
		return errListenKeyRequired
	}
	values := url.Values{}
	values.Set("listenKey", listenKey)
	// Not retried: a timed-out attempt may already have been applied, and a retry would repeat it
	return e.SendHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, listenKeyEPL, http.MethodDelete, "userDataStream", values, nil, nil, true)
}

// listenKeyKeepAliveInterval renews the user data stream well within its 60-minute expiry. A variable
// rather than a constant so tests can shorten it.
var listenKeyKeepAliveInterval = 30 * time.Minute

// listenKeyCloseTimeout bounds the request that releases a listen key once its renewer stops. A variable rather than a
// constant so tests can lengthen it.
var listenKeyCloseTimeout = 5 * time.Second

// keepListenKeyAlive renews one connection's user data stream on a timer for as long as the connection
// lives. Each authenticated connection mints its own listen key, so the renewer is handed that key and
// renews it: once subscriptions span more than one connection, a single shared slot would hold only
// the last key minted and leave every other stream to expire after an hour, silently stopping the
// private updates on it. The stream closes 60 minutes after creation unless a keepalive PUT is sent;
// the PING handler keeps the socket open but does not touch the key. When the renewer stops it closes
// the key, since the venue caps the listen keys an account may hold and every reconnect mints a new
// one. The renewer stops when the manager shuts down or its context is cancelled; a connection lost on
// its own is only noticed at the next renewal tick, so its key is released up to one interval later.
// The caller counts the renewer in the manager's wait group.
func (e *Exchange) keepListenKeyAlive(ctx context.Context, conn websocket.Connection, listenKey string) {
	defer e.releaseListenKey(ctx, listenKey)
	renew := time.NewTicker(listenKeyKeepAliveInterval)
	defer renew.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-e.Websocket.ShutdownC:
			return
		case <-renew.C:
			// The manager can close one connection without closing ShutdownC: it rolls back the
			// connections already made when a later one fails. Stop renewing a key whose socket is gone,
			// so a rolled-back connection does not go on burning one of the account's listen keys.
			if !conn.IsConnected() {
				return
			}
			if err := e.ExtendListenKey(ctx, listenKey); err != nil {
				_ = e.Websocket.DataHandler.Send(ctx, err)
			}
		}
	}
}

// mintListenKey mints a listen key for the private spot connection, or returns why it couldn't, such as a reply without
// a key. A failure leaves the key out of the connect asking for it only, as MEXC refuses a key for reasons that pass,
// such as the cap on an account's listen keys, and a request can fail without MEXC refusing it
func (e *Exchange) mintListenKey(ctx context.Context) (string, error) {
	listenKey, err := e.GenerateListenKey(ctx)
	if err == nil && listenKey == "" {
		err = errEmptyListenKey
	}
	if err != nil {
		return "", fmt.Errorf("%w: %w", errNoListenKey, err)
	}
	return listenKey, nil
}

// releaseListenKey closes a connection's listen key. The connection's context is usually done by then,
// so the request runs on a detached one.
func (e *Exchange) releaseListenKey(ctx context.Context, listenKey string) {
	closeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), listenKeyCloseTimeout)
	defer cancel()
	if err := e.CloseListenKey(closeCtx, listenKey); err != nil {
		log.Warnf(log.WebsocketMgr, "%s: closing listen key: %v", e.Name, err)
	}
}

// privateOrderNumbers holds the decoded numeric fields of a private order push
type privateOrderNumbers struct {
	price, averagePrice        float64
	quantity, remainQuantity   float64
	amount, cumulativeQuantity float64
	cumulativeAmount           float64
	triggerPrice               float64
}

// parse decodes the numeric fields of a private order push, which the exchange sends as strings and
// omits when they do not apply
func (n *privateOrderNumbers) parse(body *mexc_proto_types.PrivateOrdersV3Api) error {
	for _, f := range []struct {
		name string
		raw  string
		dst  *float64
	}{
		{"price", body.Price, &n.price},
		{"avgPrice", body.AvgPrice, &n.averagePrice},
		{"quantity", body.Quantity, &n.quantity},
		{"remainQuantity", body.RemainQuantity, &n.remainQuantity},
		{"amount", body.Amount, &n.amount},
		{"cumulativeQuantity", body.CumulativeQuantity, &n.cumulativeQuantity},
		{"cumulativeAmount", body.CumulativeAmount, &n.cumulativeAmount},
		// The stop trigger price is only present on stop orders; the REST order carries it as
		// stopPrice, so a stop order pushed over the socket reports the same trigger the REST side does.
		{"triggerPrice", body.GetTriggerPrice(), &n.triggerPrice},
	} {
		v, err := parseOptionalFloat(f.raw)
		if err != nil {
			return fmt.Errorf("private order field %s: %w", f.name, err)
		}
		*f.dst = v
	}
	return nil
}

// wsHandlePrivateAccount updates and relays the balance of a spot account push
func (e *Exchange) wsHandlePrivateAccount(ctx context.Context, respRaw []byte, result *mexc_proto_types.PushDataV3ApiWrapper) error {
	body := result.GetPrivateAccount()
	if body == nil {
		return e.wsUnhandled(ctx, respRaw)
	}
	balanceAmount, err := strconv.ParseFloat(body.BalanceAmount, 64)
	if err != nil {
		return err
	}
	frozenAmount, err := strconv.ParseFloat(body.FrozenAmount, 64)
	if err != nil {
		return err
	}
	code := currency.NewCode(body.VcoinName)
	// balanceAmount is available and frozenAmount is frozen; total is their sum. This matches
	// UpdateAccountBalances over REST (Total = free + locked).
	balance, err := e.Accounts.UpdateBalance(ctx, "", asset.Spot, code, func(b *accounts.Balance) {
		b.Total = balanceAmount + frozenAmount
		b.Hold = frozenAmount
		b.Free = balanceAmount
	})
	if err != nil {
		return err
	}
	subAccount := accounts.NewSubAccount(asset.Spot, "")
	subAccount.Balances.Set(code, balance)
	return e.Websocket.DataHandler.Send(ctx, accounts.SubAccounts{subAccount})
}

// wsHandlePrivateDeals relays the account's own fill from a private deals push
func (e *Exchange) wsHandlePrivateDeals(ctx context.Context, respRaw []byte, result *mexc_proto_types.PushDataV3ApiWrapper) error {
	cp, err := e.MatchSymbolWithAvailablePairs(result.GetSymbol(), asset.Spot, false)
	if err != nil {
		return err
	}
	body := result.GetPrivateDeals()
	if body == nil {
		return e.wsUnhandled(ctx, respRaw)
	}
	price, err := strconv.ParseFloat(body.Price, 64)
	if err != nil {
		return err
	}
	// The fill's base size is quantity; amount is the quote value (price*quantity). fill.Data.Amount
	// is base terms, so it must come from quantity. The trade id is tradeId - orderId identifies the
	// order, not the individual fill, and would collide across a partially filled order's fills.
	quantity, err := strconv.ParseFloat(body.Quantity, 64)
	if err != nil {
		return err
	}
	// The account's own fills are published as fill.Data, as bybit and gate do, so that they are not
	// mistaken for the market's trades and keep the order they belong to.
	side := order.Sell
	if body.TradeType == 1 {
		side = order.Buy
	}
	return e.Websocket.DataHandler.Send(ctx, []fill.Data{{
		ID:            body.TradeId,
		TradeID:       body.TradeId,
		Timestamp:     time.UnixMilli(body.Time),
		Exchange:      e.Name,
		AssetType:     asset.Spot,
		CurrencyPair:  cp,
		Side:          side,
		OrderID:       body.OrderId,
		ClientOrderID: body.ClientOrderId,
		Price:         price,
		Amount:        quantity,
	}})
}

// wsHandlePrivateOrders relays the order of a private orders push
func (e *Exchange) wsHandlePrivateOrders(ctx context.Context, respRaw []byte, result *mexc_proto_types.PushDataV3ApiWrapper) error {
	var oType order.Type
	var tif order.TimeInForce
	body := result.GetPrivateOrders()
	if body == nil {
		return e.wsUnhandled(ctx, respRaw)
	}
	switch body.OrderType {
	case 1:
		tif = order.GoodTillCancel
		oType = order.Limit
	case 2:
		tif = order.PostOnly
		oType = order.Limit
	case 3:
		tif = order.ImmediateOrCancel
		oType = order.Limit
	case 4:
		oType = order.Limit
		tif = order.FillOrKill
	case 5:
		oType = order.Market
	case 100:
		// Documented only as "Stop loss/take profit". The docs do not state whether the trigger
		// executes at market or at a limit, so StopMarket is an assumption, not a documented mapping.
		oType = order.StopMarket
	default:
		// An unrecognised order type must not sink the frame: report it as unknown, log the raw
		// value for diagnosis and still publish the order.
		oType = order.UnknownType
		log.Warnf(log.ExchangeSys, "%s: unhandled private order type %d", e.Name, body.OrderType)
	}
	var oStatus order.Status
	switch body.Status {
	case 1:
		oStatus = order.New
	case 2:
		oStatus = order.Filled
	case 3:
		oStatus = order.PartiallyFilled
	case 4:
		oStatus = order.Cancelled
	case 5:
		oStatus = order.PartiallyCancelled
	default:
		oStatus = order.UnknownStatus
		log.Warnf(log.ExchangeSys, "%s: unhandled private order status %d", e.Name, body.Status)
	}
	cp, err := e.MatchSymbolWithAvailablePairs(result.GetSymbol(), asset.Spot, false)
	if err != nil {
		return err
	}
	// MEXC reports two parallel sets of figures: quantity/remainQuantity/cumulativeQuantity are
	// base terms and amount/remainAmount/cumulativeAmount are quote terms. order.Detail.Amount,
	// ExecutedAmount and RemainingAmount are base terms, so they must come from the quantity
	// fields; mixing the two reported the same order in different units depending on the source,
	// the same defect GetOrderInfo carried on the REST side.
	var nums privateOrderNumbers
	if err := nums.parse(body); err != nil {
		return err
	}
	// MEXC's documented push carries no id, and its clientId, which the field table calls the order ID, holds the ID
	// the deals push gives as orderId
	orderID, clientOrderID := body.Id, body.ClientId
	if orderID == "" {
		orderID, clientOrderID = body.ClientId, ""
	}
	return e.Websocket.DataHandler.Send(ctx, &order.Detail{
		Exchange:             e.Name,
		Price:                nums.price,
		Amount:               nums.quantity,
		AverageExecutedPrice: nums.averagePrice,
		TriggerPrice:         nums.triggerPrice,
		QuoteAmount:          nums.amount,
		// cumulativeAmount is the quote actually spent; without it a filled order reports a zero cost.
		Cost:            nums.cumulativeAmount,
		CostAsset:       cp.Quote,
		ExecutedAmount:  nums.cumulativeQuantity,
		RemainingAmount: nums.remainQuantity,
		OrderID:         orderID,
		// clientId on a push carrying an id is the caller's own client order id; ClientID is the
		// account-level identifier and does not belong here.
		ClientOrderID: clientOrderID,
		Type:          oType,
		Side: func() order.Side {
			if body.TradeType == 1 {
				return order.Buy
			}
			return order.Sell
		}(),
		Status:      oStatus,
		AssetType:   asset.Spot,
		Date:        time.UnixMilli(body.CreateTime),
		LastUpdated: wsSendTime(result),
		Pair:        cp,
		TimeInForce: tif,
	})
}
