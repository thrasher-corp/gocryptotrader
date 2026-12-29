package cryptodotcom

import (
	"context"
	"errors"
	"fmt"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
)

const (
	// maxDailyBalanceHistoryLimit and maxHourlyBalanceHistoryLimit are the most points of each timeframe a balance
	// history request returns
	maxDailyBalanceHistoryLimit  = 30
	maxHourlyBalanceHistoryLimit = 120
)

var (
	errFromAccountRequired            = errors.New("account to transfer from required")
	errToAccountRequired              = errors.New("account to transfer to required")
	errInvalidBalanceHistoryTimeframe = errors.New("invalid balance history timeframe")
)

// GetUserBalance returns the account's balance: its margin totals, its balance of each collateral and the balances of
// its isolated positions
func (e *Exchange) GetUserBalance(ctx context.Context) ([]UserBalanceResponse, error) {
	var resp dataResponse[UserBalanceResponse]
	return resp.Data, e.SendAuthenticatedHTTPRequest(ctx, privateEPL, "private/user-balance", nil, &resp)
}

// GetUserBalanceHistory returns the account's total cash balance over time, which may for a while differ from what
// Crypto.com's website shows
func (e *Exchange) GetUserBalanceHistory(ctx context.Context, req *UserBalanceHistoryRequest) (*UserBalanceHistoryResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	maxLimit := uint64(maxDailyBalanceHistoryLimit)
	switch req.Timeframe {
	case "", BalanceHistoryTimeframeDaily:
	case BalanceHistoryTimeframeHourly:
		maxLimit = maxHourlyBalanceHistoryLimit
	default:
		return nil, fmt.Errorf("%w: %q", errInvalidBalanceHistoryTimeframe, req.Timeframe)
	}
	if req.Limit > maxLimit {
		return nil, fmt.Errorf("%w: %d above %d", errInvalidCount, req.Limit, maxLimit)
	}
	endTime, err := common.UnixNanoParam(req.EndTime)
	if err != nil {
		return nil, err
	}
	params := &userBalanceHistoryParams{Timeframe: req.Timeframe, EndTime: endTime, Limit: req.Limit}
	var resp *UserBalanceHistoryResponse
	return resp, e.SendAuthenticatedHTTPRequest(ctx, privateEPL, "private/user-balance-history", params, &resp)
}

// GetAccounts returns the API key's account, its master account and a page of the master account's sub-accounts
func (e *Exchange) GetAccounts(ctx context.Context, req *AccountsRequest) (*AccountsResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	var resp *AccountsResponse
	return resp, e.SendAuthenticatedHTTPRequest(ctx, privateEPL, "private/get-accounts", req, &resp)
}

// CreateSubAccountTransfer moves funds between the master account and a sub-account, or between two sub-accounts
func (e *Exchange) CreateSubAccountTransfer(ctx context.Context, req *SubAccountTransferRequest) error {
	if err := common.NilGuard(req); err != nil {
		return err
	}
	if req.FromAccountUUID == "" {
		return errFromAccountRequired
	}
	if req.ToAccountUUID == "" {
		return errToAccountRequired
	}
	if req.Currency.IsEmpty() {
		return currency.ErrCurrencyCodeEmpty
	}
	if req.Amount <= 0 {
		return errInvalidAmount
	}
	params := *req
	params.Currency = req.Currency.Upper()
	// Not retried: a timed-out attempt may have moved the funds, and a retry could move them again
	return e.SendAuthenticatedHTTPRequest(request.WithRetryNotAllowed(ctx), privateEPL, "private/create-subaccount-transfer", &params, nil)
}

// GetSubAccountBalances returns the balance of each of the master account's sub-accounts
func (e *Exchange) GetSubAccountBalances(ctx context.Context) ([]UserBalanceResponse, error) {
	var resp dataResponse[UserBalanceResponse]
	return resp.Data, e.SendAuthenticatedHTTPRequest(ctx, privateEPL, "private/get-subaccount-balances", nil, &resp)
}

// GetPositions returns the account's open derivatives positions; the user.positions channel also reports their mark
// and liquidation prices and margins
func (e *Exchange) GetPositions(ctx context.Context, req *PositionsRequest) ([]PositionResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	var resp dataResponse[PositionResponse]
	return resp.Data, e.SendAuthenticatedHTTPRequest(ctx, privateEPL, "private/get-positions", req, &resp)
}

// GetFeeCreditBalances returns a page of the account's fee credits, by expiry date in ascending order
func (e *Exchange) GetFeeCreditBalances(ctx context.Context, req *FeeCreditBalancesRequest) ([]FeeCreditResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	var resp feeCreditBalancesResponse
	return resp.FeeCredits, e.SendAuthenticatedHTTPRequest(ctx, privateEPL, "private/get-fee-credit-balances", req, &resp)
}
