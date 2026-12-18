package mexc

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
)

// CreateSubAccount create a sub-account from the master account.
func (e *Exchange) CreateSubAccount(ctx context.Context, subAccountName, note string) (*SubAccountCreationResponse, error) {
	if subAccountName == "" {
		return nil, errInvalidSubAccountName
	}
	if note == "" {
		return nil, errInvalidSubAccountNote
	}
	params := url.Values{}
	params.Set("subAccount", subAccountName)
	params.Set("note", note)
	var resp *SubAccountCreationResponse
	// Not retried: a timed-out attempt may already have been applied, and a retry would repeat it
	return resp, e.SendHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, createSubAccountEPL, http.MethodPost, "sub-account/virtualSubAccount", params, nil, &resp, true)
}

// GetSubAccountList get details of the sub-account list
func (e *Exchange) GetSubAccountList(ctx context.Context, subAccountName string, isFreeze bool, page, limit uint64) (*SubAccounts, error) {
	params := url.Values{}
	if subAccountName != "" {
		params.Set("subAccount", subAccountName)
	}
	if isFreeze {
		params.Set("isFreeze", "true")
	}
	if page > 0 {
		params.Set("page", strconv.FormatUint(page, 10))
	}
	if limit > 0 {
		params.Set("limit", strconv.FormatUint(limit, 10))
	}
	var resp *SubAccounts
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, subAccountListEPL, http.MethodGet, "sub-account/list", params, nil, &resp, true)
}

// CreateAPIKeyForSubAccount creates an API key for sub-account
// Permission of APIKey: SPOT_ACCOUNT_READ, SPOT_ACCOUNT_WRITE, SPOT_DEAL_READ, SPOT_DEAL_WRITE, CONTRACT_ACCOUNT_READ, CONTRACT_ACCOUNT_WRITE, CONTRACT_DEAL_READ,
// CONTRACT_DEAL_WRITE, SPOT_TRANSFER_READ, SPOT_TRANSFER_WRITE
func (e *Exchange) CreateAPIKeyForSubAccount(ctx context.Context, subAccountName, note, permissions, ip string) (*SubAccountAPIDetail, error) {
	if subAccountName == "" {
		return nil, errInvalidSubAccountName
	}
	if note == "" {
		return nil, errInvalidSubAccountNote
	}
	if permissions == "" {
		return nil, errUnsupportedPermissionValue
	}
	params := url.Values{}
	params.Set("subAccount", subAccountName)
	params.Set("note", note)
	params.Set("permissions", permissions)
	if ip != "" {
		params.Set("ip", ip)
	}
	var resp *SubAccountAPIDetail
	// Not retried: a timed-out attempt may already have been applied, and a retry would repeat it
	return resp, e.SendHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, createAPIKeyForSubAccountEPL, http.MethodPost, "sub-account/apiKey", params, nil, &resp, true)
}

// GetSubAccountAPIKey applies to master accounts only
func (e *Exchange) GetSubAccountAPIKey(ctx context.Context, subAccountName string) (*SubAccountsAPIs, error) {
	if subAccountName == "" {
		return nil, errInvalidSubAccountName
	}
	params := url.Values{}
	params.Set("subAccount", subAccountName)
	var resp *SubAccountsAPIs
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getSubAccountAPIKeyEPL, http.MethodGet, "sub-account/apiKey", params, nil, &resp, true)
}

// DeleteAPIKeySubAccount delete the API Key of a sub-account
func (e *Exchange) DeleteAPIKeySubAccount(ctx context.Context, subAccountName, apiKey string) (string, error) {
	if subAccountName == "" {
		return "", errInvalidSubAccountName
	}
	if apiKey == "" {
		return "", errAPIKeyMissing
	}
	params := url.Values{}
	params.Set("subAccount", subAccountName)
	params.Set("apiKey", apiKey)
	var resp struct {
		SubAccount string `json:"subAccount"`
	}
	// Not retried: a timed-out attempt may already have been applied, and a retry would repeat it
	return resp.SubAccount, e.SendHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, deleteSubAccountAPIKeyEPL, http.MethodDelete, "sub-account/apiKey", params, nil, &resp, true)
}

// SubAccountUniversalTransfer requires SPOT_TRANSFER_WRITE permission
func (e *Exchange) SubAccountUniversalTransfer(ctx context.Context, req *SubAccountUniversalTransferRequest) (*AssetTransferResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if !e.SupportsAsset(req.FromAccountType) {
		return nil, fmt.Errorf("%w fromAccountType %v", asset.ErrNotSupported, req.FromAccountType)
	}
	if !e.SupportsAsset(req.ToAccountType) {
		return nil, fmt.Errorf("%w toAccountType %v", asset.ErrNotSupported, req.ToAccountType)
	}
	if req.Currency.IsEmpty() {
		return nil, fmt.Errorf("%w, asset %v", currency.ErrCurrencyCodeEmpty, req.Currency)
	}
	if req.Amount <= 0 {
		return nil, limits.ErrAmountBelowMin
	}
	params := url.Values{}
	if req.ClientTransactionID != "" {
		params.Set("clientTranId", req.ClientTransactionID)
	}
	params.Set("fromAccountType", accountTypeParam(req.FromAccountType))
	params.Set("toAccountType", accountTypeParam(req.ToAccountType))
	params.Set("asset", req.Currency.String())
	params.Set("amount", strconv.FormatFloat(req.Amount, 'f', -1, 64))
	if req.FromAccount != "" {
		params.Set("fromAccount", req.FromAccount)
	}
	if req.ToAccount != "" {
		params.Set("toAccount", req.ToAccount)
	}
	var resp *AssetTransferResponse
	// Not retried: a timed-out attempt may already have been applied, and a retry would repeat it
	return resp, e.SendHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, subAccountUniversalTransferEPL, http.MethodPost, "capital/sub-account/universalTransfer", params, nil, &resp, true)
}

// GetSubAccountUniversalTransferHistory retrieves universal assets transfer history of master account
func (e *Exchange) GetSubAccountUniversalTransferHistory(ctx context.Context, req *SubAccountUniversalTransferHistoryRequest) (*UniversalTransferHistoryData, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if !e.SupportsAsset(req.FromAccountType) {
		return nil, fmt.Errorf("%w fromAccountType %v", asset.ErrNotSupported, req.FromAccountType)
	}
	if !e.SupportsAsset(req.ToAccountType) {
		return nil, fmt.Errorf("%w toAccountType %v", asset.ErrNotSupported, req.ToAccountType)
	}
	if err := common.StartEndTimeCheckSkipZero(req.StartTime, req.EndTime); err != nil {
		return nil, err
	}
	params := url.Values{}
	if !req.StartTime.IsZero() {
		params.Set("startTime", strconv.FormatInt(req.StartTime.UnixMilli(), 10))
	}
	if !req.EndTime.IsZero() {
		params.Set("endTime", strconv.FormatInt(req.EndTime.UnixMilli(), 10))
	}

	if req.ClientTransactionID != "" {
		params.Set("clientTranId", req.ClientTransactionID)
	}
	params.Set("fromAccountType", accountTypeParam(req.FromAccountType))
	params.Set("toAccountType", accountTypeParam(req.ToAccountType))
	if req.FromAccount != "" {
		params.Set("fromAccount", req.FromAccount)
	}
	if req.ToAccount != "" {
		params.Set("toAccount", req.ToAccount)
	}
	if req.Page > 0 {
		params.Set("page", strconv.FormatUint(req.Page, 10))
	}
	if req.Limit > 0 {
		params.Set("limit", strconv.FormatUint(req.Limit, 10))
	}
	var resp *UniversalTransferHistoryData
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getSubAccountUniversalTransfersEPL, http.MethodGet, "capital/sub-account/universalTransfer", params, nil, &resp, true)
}

// GetSubAccountAsset represents a sub-account asset balance detail
func (e *Exchange) GetSubAccountAsset(ctx context.Context, subAccount string, accountType asset.Item) (*SubAccountAssetBalances, error) {
	if subAccount == "" {
		return nil, errInvalidSubAccountName
	}
	if accountType == asset.Empty {
		return nil, asset.ErrNotSupported
	}
	params := url.Values{}
	params.Set("subAccount", subAccount)
	params.Set("accountType", accountTypeParam(accountType))
	var resp *SubAccountAssetBalances
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getSubAccountAssetEPL, http.MethodGet, "sub-account/asset", params, nil, &resp, true)
}
