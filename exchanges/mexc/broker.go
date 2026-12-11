package mexc

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
)

// CreateBrokerSubAccount creates a virtual sub-account under the broker account
func (e *Exchange) CreateBrokerSubAccount(ctx context.Context, arg *BrokerSubAccountCreationRequest) (*BrokerSubAccounts, error) {
	if err := common.NilGuard(arg); err != nil {
		return nil, err
	}
	if arg.SubAccount == "" {
		return nil, errInvalidSubAccountName
	}
	if arg.Note == "" {
		return nil, errInvalidSubAccountNote
	}
	var resp *BrokerSubAccounts
	// Not retried: a timed-out attempt may already have been applied, and a retry would repeat it
	return resp, e.SendHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, brokerEPL, http.MethodPost, "broker/sub-account/virtualSubAccount", nil, arg, &resp, true)
}

// GetBrokerAccountSubAccountList represents a list of broker sub-accounts and their details of the broker account
func (e *Exchange) GetBrokerAccountSubAccountList(ctx context.Context, subAccount string, page, limit uint64) (*BrokerSubAccounts, error) {
	params := url.Values{}
	if subAccount != "" {
		params.Set("subAccount", subAccount)
	}
	if page > 0 {
		params.Set("page", strconv.FormatUint(page, 10))
	}
	if limit > 0 {
		params.Set("limit", strconv.FormatUint(limit, 10))
	}
	var resp *BrokerSubAccounts
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, brokerEPL, http.MethodGet, "broker/sub-account/list", params, nil, &resp, true)
}

// GetSubAccountStatus retrieves broker sub-account status information
func (e *Exchange) GetSubAccountStatus(ctx context.Context, subAccount string) (*BrokerSubAccountStatus, error) {
	if subAccount == "" {
		return nil, errInvalidSubAccountName
	}
	params := url.Values{}
	params.Set("subAccount", subAccount)
	var resp *BrokerSubAccountStatus
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, brokerEPL, http.MethodGet, "broker/sub-account/status", params, nil, &resp, true)
}

// CreateBrokerSubAccountAPIKey creates a new sub-account api-key for the broker account
func (e *Exchange) CreateBrokerSubAccountAPIKey(ctx context.Context, arg *BrokerSubAccountAPIKeyCreationRequest) (*BrokerSubAccountAPIKey, error) {
	if err := common.NilGuard(arg); err != nil {
		return nil, err
	}
	if arg.SubAccount == "" {
		return nil, errInvalidSubAccountName
	}
	if len(arg.Permissions) == 0 {
		return nil, errUnsupportedPermissionValue
	}
	if arg.Note == "" {
		return nil, errInvalidSubAccountNote
	}
	var resp *BrokerSubAccountAPIKey
	// Not retried: a timed-out attempt may already have been applied, and a retry would repeat it
	return resp, e.SendHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, brokerEPL, http.MethodPost, "broker/sub-account/apiKey", nil, arg, &resp, true)
}

// GetBrokerSubAccountAPIKey holds a subaccount API Key information
func (e *Exchange) GetBrokerSubAccountAPIKey(ctx context.Context, subAccount string) (*BrokerSubAccountAPIKeys, error) {
	if subAccount == "" {
		return nil, errInvalidSubAccountName
	}
	params := url.Values{}
	params.Set("subAccount", subAccount)
	var resp *BrokerSubAccountAPIKeys
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, brokerEPL, http.MethodGet, "broker/sub-account/apiKey", params, nil, &resp, true)
}

// DeleteBrokerAPIKeySubAccount deletes broker's sub-account API key
func (e *Exchange) DeleteBrokerAPIKeySubAccount(ctx context.Context, arg *BrokerSubAccountAPIKeyDeletionRequest) (string, error) {
	if err := common.NilGuard(arg); err != nil {
		return "", err
	}
	if arg.SubAccount == "" {
		return "", errInvalidSubAccountName
	}
	if arg.APIKey == "" {
		return "", errAPIKeyMissing
	}
	var resp struct {
		SubAccount string `json:"subAccount"`
	}
	// Not retried: a timed-out attempt may already have been applied, and a retry would repeat it
	return resp.SubAccount, e.SendHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, brokerEPL, http.MethodDelete, "broker/sub-account/apiKey", nil, &arg, &resp, true)
}

// GenerateBrokerSubAccountDepositAddress creates a new deposit address for a broker sub-account
func (e *Exchange) GenerateBrokerSubAccountDepositAddress(ctx context.Context, arg *BrokerSubAccountDepositAddressCreationRequest) (*BrokerSubAccountDepositAddress, error) {
	if err := common.NilGuard(arg); err != nil {
		return nil, err
	}
	if arg.Coin.IsEmpty() {
		return nil, currency.ErrCurrencyCodeEmpty
	}
	if arg.Network == "" {
		return nil, errNetworkNameRequired
	}
	var resp *BrokerSubAccountDepositAddress
	// Not retried: a timed-out attempt may already have been applied, and a retry would repeat it
	return resp, e.SendHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, brokerEPL, http.MethodPost, "broker/capital/deposit/subAddress", nil, &arg, &resp, true)
}

// GetBrokerSubAccountDepositAddress retrieves a broker sub-account deposit address
func (e *Exchange) GetBrokerSubAccountDepositAddress(ctx context.Context, coin currency.Code) ([]*BrokerSubAccountDepositAddress, error) {
	if coin.IsEmpty() {
		return nil, currency.ErrCurrencyCodeEmpty
	}
	params := url.Values{}
	params.Set("coin", coin.String())
	var resp []*BrokerSubAccountDepositAddress
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, brokerEPL, http.MethodGet, "broker/capital/deposit/subAddress", params, nil, &resp, true)
}

// GetSubAccountDepositHistory retrieves a broker sub-account deposit history
func (e *Exchange) GetSubAccountDepositHistory(ctx context.Context, req *SubAccountDepositHistoryRequest) ([]*BrokerSubAccountDepositDetail, error) {
	return e.getSubAccountDepositList(ctx, req, "broker/capital/deposit/subHisrec")
}

// GetAllRecentSubAccountDepositHistory retrieves a recent (3-days) broker sub-account deposit history
func (e *Exchange) GetAllRecentSubAccountDepositHistory(ctx context.Context, req *SubAccountDepositHistoryRequest) ([]*BrokerSubAccountDepositDetail, error) {
	return e.getSubAccountDepositList(ctx, req, "broker/capital/deposit/subHisrec/getall")
}

func (e *Exchange) getSubAccountDepositList(ctx context.Context, req *SubAccountDepositHistoryRequest, path string) ([]*BrokerSubAccountDepositDetail, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if err := common.StartEndTimeCheckSkipZero(req.StartTime, req.EndTime); err != nil {
		return nil, err
	}
	params := url.Values{}
	if !req.Coin.IsEmpty() {
		params.Set("coin", req.Coin.String())
	}
	if req.Status != "" {
		params.Set("status", req.Status)
	}
	if !req.StartTime.IsZero() {
		params.Set("startTime", strconv.FormatInt(req.StartTime.UnixMilli(), 10))
	}
	if !req.EndTime.IsZero() {
		params.Set("endTime", strconv.FormatInt(req.EndTime.UnixMilli(), 10))
	}
	if req.Limit > 0 {
		params.Set("limit", strconv.FormatUint(req.Limit, 10))
	}
	if req.Page > 0 {
		params.Set("page", strconv.FormatUint(req.Page, 10))
	}
	var resp []*BrokerSubAccountDepositDetail
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, brokerEPL, http.MethodGet, path, params, nil, &resp, true)
}

// GetBrokerUniversalTransferHistory retrieves universal transfer history for broker users
func (e *Exchange) GetBrokerUniversalTransferHistory(ctx context.Context, req *BrokerUniversalTransferHistoryRequest) (*BrokerUniversalTransferHistory, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if !req.FromAccountType.IsValid() {
		return nil, fmt.Errorf("%w, fromAccountType is required", asset.ErrInvalidAsset)
	}
	if !req.ToAccountType.IsValid() {
		return nil, fmt.Errorf("%w, toAccountType is required", asset.ErrInvalidAsset)
	}
	if err := common.StartEndTimeCheckSkipZero(req.StartTime, req.EndTime); err != nil {
		return nil, err
	}
	params := url.Values{}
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
	if !req.StartTime.IsZero() {
		params.Set("startTime", strconv.FormatInt(req.StartTime.UnixMilli(), 10))
	}
	if !req.EndTime.IsZero() {
		params.Set("endTime", strconv.FormatInt(req.EndTime.UnixMilli(), 10))
	}
	if req.Page > 0 {
		params.Set("page", strconv.FormatUint(req.Page, 10))
	}
	if req.Limit > 0 {
		params.Set("limit", strconv.FormatUint(req.Limit, 10))
	}
	var resp *BrokerUniversalTransferHistory
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, brokerEPL, http.MethodGet, "broker/sub-account/universalTransfer", params, nil, &resp, true)
}
