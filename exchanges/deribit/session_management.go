package deribit

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// Cancel on disconnect scopes; the connection scope can only be used over the websocket
const (
	CancelOnDisconnectScopeConnection = "connection"
	CancelOnDisconnectScopeAccount    = "account"
)

// minimumHeartbeatInterval is the shortest heartbeat interval Deribit accepts
const minimumHeartbeatInterval = 10 * time.Second

var (
	errHeartbeatIntervalTooShort        = errors.New("heartbeat interval must be at least 10 seconds")
	errHeartbeatIntervalNotWholeSeconds = errors.New("heartbeat interval must be whole seconds")
	errInvalidCancelOnDisconnectScope   = errors.New("invalid cancel on disconnect scope")
)

// EnableCancelOnDisconnect makes each connection opened afterwards start with cancel on disconnect on, so that Deribit
// cancels the orders it placed once it closes, other than by WebsocketAPI.Logout; over HTTP only the account scope
// can be set
func (e *Exchange) EnableCancelOnDisconnect(ctx context.Context) error {
	return e.sendRequestMatchOKResponse(ctx, false, "private/enable_cancel_on_disconnect", &CancelOnDisconnectRequest{Scope: CancelOnDisconnectScopeAccount})
}

// DisableCancelOnDisconnect makes each connection opened afterwards start with cancel on disconnect off; over HTTP
// only the account scope can be set
func (e *Exchange) DisableCancelOnDisconnect(ctx context.Context) error {
	return e.sendRequestMatchOKResponse(ctx, false, "private/disable_cancel_on_disconnect", &CancelOnDisconnectRequest{Scope: CancelOnDisconnectScopeAccount})
}

// GetCancelOnDisconnect returns whether the account cancels a connection's orders once it closes; over HTTP only the
// account scope can be read
func (e *Exchange) GetCancelOnDisconnect(ctx context.Context) (*CancelOnDisconnectResponse, error) {
	return e.getCancelOnDisconnect(ctx, CancelOnDisconnectScopeAccount, false)
}

func (e *Exchange) getCancelOnDisconnect(ctx context.Context, scope string, overWebsocket bool) (*CancelOnDisconnectResponse, error) {
	if err := validateCancelOnDisconnectScope(scope); err != nil {
		return nil, err
	}
	var resp *CancelOnDisconnectResponse
	return resp, e.sendRequest(ctx, overWebsocket, nonMatchingEPL, "private/get_cancel_on_disconnect", &CancelOnDisconnectRequest{Scope: scope}, &resp)
}

// validateCancelOnDisconnectScope checks a cancel on disconnect scope is empty, which Deribit defaults to the
// connection scope, or a valid scope
func validateCancelOnDisconnectScope(scope string) error {
	switch scope {
	case "", CancelOnDisconnectScopeConnection, CancelOnDisconnectScopeAccount:
		return nil
	default:
		return fmt.Errorf("%w: %q", errInvalidCancelOnDisconnectScope, scope)
	}
}
