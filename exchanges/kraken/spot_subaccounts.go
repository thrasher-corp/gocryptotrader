package kraken

import (
	"context"
	"fmt"
	"strconv"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
)

// CreateSubaccount calls Create Subaccount, returning whether the trading subaccount was created. It needs a master
// account API key
func (e *Exchange) CreateSubaccount(ctx context.Context, username, email string) (bool, error) {
	if username == "" {
		return false, errSubaccountUsernameRequired
	}
	if email == "" {
		return false, errSubaccountEmailRequired
	}
	var created bool
	// Not retried: a timed-out attempt may have created the subaccount, which a retry could then report as refused
	err := e.SendAuthenticatedHTTPRequest(request.WithRetryNotAllowed(ctx), "/0/private/CreateSubaccount", nil, map[string]any{"username": username, "email": email}, &created)
	return created, err
}

// AccountTransfer calls Account Transfer, moving funds between the master account and its subaccounts. It needs a
// master account API key
func (e *Exchange) AccountTransfer(ctx context.Context, req *SubaccountTransferRequest) (*SubaccountTransferResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if req.Asset.IsEmpty() {
		return nil, currency.ErrCurrencyCodeEmpty
	}
	if !isFinitePositive(req.Amount) {
		return nil, fmt.Errorf("%w: %v", limits.ErrAmountBelowMin, req.Amount)
	}
	if req.FromAccountID == "" || req.ToAccountID == "" {
		return nil, errSubaccountAccountIDRequired
	}
	body := map[string]any{
		"asset":  req.Asset.Upper().String(),
		"amount": strconv.FormatFloat(req.Amount, 'f', -1, 64),
		"from":   req.FromAccountID,
		"to":     req.ToAccountID,
	}
	if req.AssetClass != "" {
		body["asset_class"] = req.AssetClass
	}
	var resp *SubaccountTransferResponse
	// Not retried: a timed-out attempt may have moved the funds, and a retry could move them again
	return resp, e.SendAuthenticatedHTTPRequest(request.WithRetryNotAllowed(ctx), "/0/private/AccountTransfer", nil, body, &resp)
}
