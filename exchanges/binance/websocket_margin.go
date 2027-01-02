package binance

import (
	"context"
	"fmt"

	"github.com/buger/jsonparser"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
)

const marginPrivateFilter = "margin-private"

// generateMarginUserDataSubscriptions returns the margin user data stream subscription when it can be used
func (e *Exchange) generateMarginUserDataSubscriptions(ctx context.Context) (subscription.List, error) {
	return e.generateUserDataSubscriptions(ctx, asset.Margin)
}

// wsHandleMarginUserData routes margin user data stream frames, which carry the cross and isolated margin accounts'
// events. Their stream name is the listen key, so frames are routed on their event type and errors never quote the frame
func (e *Exchange) wsHandleMarginUserData(ctx context.Context, conn websocket.Connection, respRaw []byte) error {
	ctx = e.configuredAccountContext(ctx)
	if id, err := jsonparser.GetInt(respRaw, "id"); err == nil {
		return conn.RequireMatchWithData(id, respRaw)
	}
	data, _, _, err := jsonparser.Get(respRaw, "data")
	if err != nil {
		return fmt.Errorf("%w: margin user data frame without data: %w", errUnhandledStreamEvent, err)
	}
	event, err := jsonparser.GetString(data, "e")
	if err != nil {
		return fmt.Errorf("%w: margin user data frame without an event type: %w", errUnhandledStreamEvent, err)
	}
	switch event {
	case "outboundAccountPosition":
		return e.processAccountPosition(ctx, asset.Margin, data)
	case "balanceUpdate":
		return sendDecoded[MarginBalanceUpdate](ctx, e, data)
	case "executionReport":
		return e.processExecutionReport(ctx, asset.Margin, data)
	case "listStatus":
		return e.processListStatus(ctx, asset.Margin, data)
	case "marginLevelChange":
		return sendDecoded[MarginLevelChange](ctx, e, data)
	case "liabilityChange":
		return sendDecoded[MarginLiabilityChange](ctx, e, data)
	// Closing the listen key ends the stream as its expiry does, so both are relayed as ListenKeyExpired and renewed alike
	case "listenKeyExpired", "eventStreamTerminated":
		return e.processListenKeyExpired(ctx, conn, respRaw, asset.Margin)
	default:
		return fmt.Errorf("%w %q on the %s user data stream", errUnhandledStreamEvent, event, asset.Margin)
	}
}
