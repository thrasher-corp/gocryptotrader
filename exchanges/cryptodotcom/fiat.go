package cryptodotcom

import (
	"context"
	"errors"
	"strings"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
)

var (
	errPageSizeRequired         = errors.New("page size required")
	errBankAccountIDRequired    = errors.New("bank account ID required")
	errPlaidAccountIDRequired   = errors.New("account ID from Plaid required")
	errPlaidPublicTokenRequired = errors.New("public token from Plaid required")
)

// GetFiatAccess returns whether each currency can be deposited and withdrawn on each payment network, which a broker
// checks for the user whose account UUID it gives as onBehalfOfAccountUUID, which is left unsent when empty
func (e *Exchange) GetFiatAccess(ctx context.Context, onBehalfOfAccountUUID string) ([]FiatAccessResponse, error) {
	var resp fiatAccessesResponse
	return resp.Accesses, e.sendAuthenticatedRequest(ctx, privateEPL, "private/fiat/fiat-access", onBehalfOfAccountUUID, nil, &resp)
}

// GetFiatDepositInfo returns the bank accounts to deposit fiat to, one for each payment network
func (e *Exchange) GetFiatDepositInfo(ctx context.Context, req *FiatPaymentNetworksRequest) ([]FiatDepositInfoResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	params := &fiatPaymentNetworksParams{PaymentNetworks: strings.Join(req.PaymentNetworks, ", ")}
	var resp fiatDepositInfoListResponse
	return resp.DepositInfo, e.SendAuthenticatedHTTPRequest(ctx, privateEPL, "private/fiat/fiat-deposit-info", params, &resp)
}

// GetFiatDepositHistory returns a page of the account's fiat deposits
func (e *Exchange) GetFiatDepositHistory(ctx context.Context, req *FiatHistoryRequest) (*FiatTransactionHistoryResponse, error) {
	params, err := newFiatHistoryParams(req)
	if err != nil {
		return nil, err
	}
	var resp *FiatTransactionHistoryResponse
	return resp, e.SendAuthenticatedHTTPRequest(ctx, privateEPL, "private/fiat/fiat-deposit-history", params, &resp)
}

// GetFiatWithdrawHistory returns a page of the account's fiat withdrawals
func (e *Exchange) GetFiatWithdrawHistory(ctx context.Context, req *FiatHistoryRequest) (*FiatTransactionHistoryResponse, error) {
	params, err := newFiatHistoryParams(req)
	if err != nil {
		return nil, err
	}
	var resp *FiatTransactionHistoryResponse
	return resp, e.SendAuthenticatedHTTPRequest(ctx, privateEPL, "private/fiat/fiat-withdraw-history", params, &resp)
}

// CreateFiatWithdrawal withdraws fiat to a linked bank account; the API key needs the withdrawal permission
func (e *Exchange) CreateFiatWithdrawal(ctx context.Context, req *FiatWithdrawalRequest) (*FiatWithdrawalResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if req.BankAccountID == "" {
		return nil, errBankAccountIDRequired
	}
	if req.Amount <= 0 {
		return nil, errInvalidAmount
	}
	if req.Currency.IsEmpty() {
		return nil, currency.ErrCurrencyCodeEmpty
	}
	if req.PaymentNetwork == "" {
		return nil, errPaymentNetworkRequired
	}
	params := *req
	params.Currency = req.Currency.Upper()
	var resp *FiatWithdrawalResponse
	// Not retried: a timed-out attempt may have withdrawn, and a retry could withdraw again
	return resp, e.SendAuthenticatedHTTPRequest(request.WithRetryNotAllowed(ctx), privateEPL, "private/fiat/fiat-create-withdraw", &params, &resp)
}

// GetFiatTransactionQuota returns how much can be withdrawn on a payment network each day and month, and how much of
// that is used
func (e *Exchange) GetFiatTransactionQuota(ctx context.Context, paymentNetwork string) (*FiatTransactionQuotaResponse, error) {
	if paymentNetwork == "" {
		return nil, errPaymentNetworkRequired
	}
	var resp *fiatTransactionQuotaDetailsResponse
	if err := e.SendAuthenticatedHTTPRequest(ctx, privateEPL, "private/fiat/fiat-transaction-quota", &fiatPaymentNetworkParams{PaymentNetwork: paymentNetwork}, &resp); err != nil {
		return nil, err
	}
	if resp.Details == nil {
		return nil, common.ErrNoResponse
	}
	return resp.Details, nil
}

// GetFiatTransactionLimit returns the limits of deposits and payments on a payment network
func (e *Exchange) GetFiatTransactionLimit(ctx context.Context, paymentNetwork string) (*FiatTransactionLimitResponse, error) {
	if paymentNetwork == "" {
		return nil, errPaymentNetworkRequired
	}
	var resp *FiatTransactionLimitResponse
	return resp, e.SendAuthenticatedHTTPRequest(ctx, privateEPL, "private/fiat/fiat-transaction-limit", &fiatPaymentNetworkParams{PaymentNetwork: paymentNetwork}, &resp)
}

// CreateFiatBankAccount links a bank account for fiat withdrawals through Plaid, and returns the account's bank
// accounts, the new one among them
func (e *Exchange) CreateFiatBankAccount(ctx context.Context, req *FiatBankAccountRequest) ([]FiatBankAccountResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if req.PlaidAccountID == "" {
		return nil, errPlaidAccountIDRequired
	}
	if req.PlaidPublicToken == "" {
		return nil, errPlaidPublicTokenRequired
	}
	if req.Currency.IsEmpty() {
		return nil, currency.ErrCurrencyCodeEmpty
	}
	params := *req
	params.Currency = req.Currency.Upper()
	var resp fiatBankAccountsResponse
	// Not retried: a timed-out attempt may have linked the account, and a retry could link it again
	return resp.BankAccounts, e.sendAuthenticatedRequest(request.WithRetryNotAllowed(ctx), privateEPL, "private/fiat/fiat-create-bank-account", req.OnBehalfOfAccountUUID, &params, &resp)
}

// GetFiatBankAccounts returns the bank accounts linked for fiat withdrawals
func (e *Exchange) GetFiatBankAccounts(ctx context.Context, req *FiatPaymentNetworksRequest) ([]FiatBankAccountResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	params := &fiatPaymentNetworksParams{PaymentNetworks: strings.Join(req.PaymentNetworks, ", ")}
	var resp fiatBankAccountsResponse
	return resp.BankAccounts, e.SendAuthenticatedHTTPRequest(ctx, privateEPL, "private/fiat/fiat-get-bank-accounts", params, &resp)
}

// newFiatHistoryParams validates a fiat deposit or withdrawal history request and returns its params
func newFiatHistoryParams(req *FiatHistoryRequest) (*fiatHistoryParams, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if req.PageSize == 0 {
		return nil, errPageSizeRequired
	}
	// Crypto.com needs a start time with an end time, which the check reports as unset
	if !req.EndTime.IsZero() {
		if err := common.StartEndTimeCheck(req.StartTime, req.EndTime); err != nil {
			return nil, err
		}
	}
	startTime, err := common.UnixMilliParam(req.StartTime)
	if err != nil {
		return nil, err
	}
	endTime, err := common.UnixMilliParam(req.EndTime)
	if err != nil {
		return nil, err
	}
	return &fiatHistoryParams{
		Page:            req.Page,
		PageSize:        req.PageSize,
		StartTime:       startTime,
		EndTime:         endTime,
		PaymentNetworks: strings.Join(req.PaymentNetworks, ", "),
	}, nil
}
