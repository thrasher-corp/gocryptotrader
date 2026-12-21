package bybit

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"
	"uuid"

	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
)

// ErrOrderOutcomeUnknown indicates that the trade request reached write admission but could not be confirmed.
var ErrOrderOutcomeUnknown = errors.New("websocket order outcome is unknown")

// Websocket request operation types
const (
	OutboundTradeConnection  = "PRIVATE_TRADE"
	InboundPrivateConnection = "PRIVATE"
)

// WSCreateOrder creates an order through the websocket connection
func (e *Exchange) WSCreateOrder(ctx context.Context, r *PlaceOrderRequest) (*WebsocketOrderDetails, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	epl, err := getWSRateLimitEPLByCategory(r.Category)
	if err != nil {
		return nil, err
	}
	if r.OrderLinkID == "" {
		r.OrderLinkID = uuid.NewV7().String()
	}
	return e.sendWebsocketTradeRequest(ctx, "order.create", r.OrderLinkID, r, epl)
}

// WSAmendOrder amends an order through the websocket connection
func (e *Exchange) WSAmendOrder(ctx context.Context, r *AmendOrderRequest) (*WebsocketOrderDetails, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	epl, err := getWSRateLimitEPLByCategory(r.Category)
	if err != nil {
		return nil, err
	}
	if r.OrderLinkID == "" {
		r.OrderLinkID = uuid.NewV7().String()
	}
	return e.sendWebsocketTradeRequest(ctx, "order.amend", r.OrderLinkID, r, epl)
}

// WSCancelOrder cancels an order through the websocket connection
func (e *Exchange) WSCancelOrder(ctx context.Context, r *CancelOrderRequest) (*WebsocketOrderDetails, error) {
	if err := r.Validate(); err != nil {
		return nil, err
	}
	epl, err := getWSRateLimitEPLByCategory(r.Category)
	if err != nil {
		return nil, err
	}
	if r.OrderLinkID == "" {
		r.OrderLinkID = uuid.NewV7().String()
	}
	return e.sendWebsocketTradeRequest(ctx, "order.cancel", r.OrderLinkID, r, epl)
}

// sendWebsocketTradeRequest sends a trade request to the exchange through the websocket connection
func (e *Exchange) sendWebsocketTradeRequest(ctx context.Context, op, orderLinkID string, payload any, limit request.EndpointLimit) (*WebsocketOrderDetails, error) {
	outbound, err := e.Websocket.GetConnection(OutboundTradeConnection)
	if err != nil {
		return nil, err
	}
	inbound, err := e.Websocket.GetConnection(InboundPrivateConnection)
	if err != nil {
		return nil, err
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	privateReply := make(chan websocket.MatchedResponse, 1)
	var admitted bool
	// A private update can precede the trade acknowledgement. Register its match at write admission so a
	// private connection retired while rate limiting cannot strand an order on the still-live trade socket.
	writeCtx := websocket.WithWriteAdmission(ctx, func() error {
		if err := ctx.Err(); err != nil {
			return err
		}
		ch, err := inbound.MatchReturnResponses(ctx, orderLinkID, 1)
		if err != nil {
			return err
		}
		admitted = true
		go func() {
			reply := <-ch
			if reply.Err != nil {
				cancel(reply.Err) // Release a pending trade acknowledgement as soon as confirmation is lost.
			}
			privateReply <- reply
		}()
		return nil
	})

	requestID := e.MessageID()
	outResp, err := outbound.SendMessageReturnResponse(writeCtx, limit, requestID, WebsocketGeneralPayload{
		RequestID: requestID,
		Header:    map[string]string{"X-BAPI-TIMESTAMP": strconv.FormatInt(time.Now().UnixMilli(), 10)},
		Operation: op,
		Arguments: []any{payload},
	})
	if err != nil {
		if admitted {
			if cause := context.Cause(ctx); cause != nil {
				err = cause
			}
			return nil, fmt.Errorf("%w for order link ID %s: %w", ErrOrderOutcomeUnknown, orderLinkID, err)
		}
		return nil, err
	}

	var confirmation WebsocketConfirmation
	if err := json.Unmarshal(outResp, &confirmation); err != nil {
		return nil, err
	}

	if confirmation.RetCode != 0 {
		return nil, fmt.Errorf("code:%d, info:%v message:%s", confirmation.RetCode, retCode[confirmation.RetCode], confirmation.RetMsg)
	}

	inResp := <-privateReply
	if inResp.Err != nil {
		return nil, fmt.Errorf("%w for order link ID %s: %w", ErrOrderOutcomeUnknown, orderLinkID, inResp.Err)
	}

	if len(inResp.Responses) != 1 {
		return nil, fmt.Errorf("expected 1 response, received %d", len(inResp.Responses))
	}

	var ret WebsocketOrderResponse
	if err := json.Unmarshal(inResp.Responses[0], &ret); err != nil {
		return nil, err
	}

	if len(ret.OrderDetails) != 1 {
		return nil, fmt.Errorf("expected 1 response, received %d", len(ret.OrderDetails))
	}

	if ret.OrderDetails[0].RejectReason != "EC_NoError" {
		return nil, fmt.Errorf("order rejected: %s", ret.OrderDetails[0].RejectReason)
	}

	return &ret.OrderDetails[0], nil
}

var retCode = map[int64]string{
	10404: "either op type is not found or category is not correct/supported",
	10429: "request exceeds rate limit",
	20006: "reqId is duplicated",
	10016: "internal server error",
	10019: "ws trade service is restarting, please reconnect",
	20003: "too frequent requests under the same session",
	10403: "exceed IP rate limit. 3000 requests per second per IP",
}
