package bingx

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
)

var (
	errTransferTypeOrIDRequired = errors.New("transfer type or transaction ID is required")
	errTransferAccountRequired  = errors.New("transfer from and to accounts are required")
	errTransferFailed           = errors.New("transfer failed")
	errUserAccountTypeRequired  = errors.New("user account type is required")
	errUserAccountRequired      = errors.New("user account is required")
	errWalletTypeRequired       = errors.New("wallet type is required")
	errCallingCodeRequired      = errors.New("calling code is required for a phone number")
)

// GetSpotAccountAssets calls Query Assets, returning the spot account's balance of each asset
func (e *Exchange) GetSpotAccountAssets(ctx context.Context) (*AssetBalancesResponse, error) {
	var resp *AssetBalancesResponse
	return resp, e.SendAuthHTTPRequest(ctx, exchange.RestSpot, http.MethodGet, "/openApi/spot/v1/account/balance", nil, spotBalanceRate, &resp)
}

// GetAssetTransferRecords returns the asset transfers of a transfer type, or the transfer with a transaction ID
func (e *Exchange) GetAssetTransferRecords(ctx context.Context, req *AssetTransferRecordsRequest) (*AssetTransferRecordsResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if req.Type == "" && req.TransactionID == 0 {
		return nil, errTransferTypeOrIDRequired
	}
	params := url.Values{}
	if req.Type != "" {
		params.Set("type", string(req.Type))
	}
	if req.TransactionID != 0 {
		params.Set("tranId", strconv.FormatUint(req.TransactionID, 10))
	}
	if err := setTimeRange(params, "startTime", "endTime", req.StartTime, req.EndTime); err != nil {
		return nil, err
	}
	if req.Current != 0 {
		params.Set("current", strconv.FormatUint(req.Current, 10))
	}
	if req.Size != 0 {
		params.Set("size", strconv.FormatUint(req.Size, 10))
	}
	var resp *AssetTransferRecordsResponse
	return resp, e.SendAuthHTTPRequest(ctx, exchange.RestSpot, http.MethodGet, "/openApi/api/v3/asset/transfer", params, assetTransferRecordsRate, &resp)
}

// MainAccountInternalTransfer transfers a coin from the main account to another main account or to one of its
// sub-accounts. The API key needs the withdraw permission
func (e *Exchange) MainAccountInternalTransfer(ctx context.Context, req *InternalTransferRequest) (*InternalTransferResponse, error) {
	body, err := req.Body()
	if err != nil {
		return nil, err
	}
	var resp *InternalTransferResponse
	// Sent once: a timed-out request may have moved the funds, and a resend could move them again
	return resp, e.SendAuthJSONBodyHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, http.MethodPost, "/openApi/wallets/v1/capital/innerTransfer/apply", body, mainAccountInternalTransferRate, &resp)
}

// Body validates an internal transfer and returns the body to send, with its coin upper case
func (r *InternalTransferRequest) Body() (*InternalTransferRequest, error) {
	if err := common.NilGuard(r); err != nil {
		return nil, err
	}
	if r.Coin.IsEmpty() {
		return nil, currency.ErrCurrencyCodeEmpty
	}
	if r.UserAccountType == 0 {
		return nil, errUserAccountTypeRequired
	}
	if r.UserAccount == "" {
		return nil, errUserAccountRequired
	}
	if r.UserAccountType == UserAccountTypePhoneNumber && r.CallingCode == "" {
		return nil, errCallingCodeRequired
	}
	if r.Amount <= 0 {
		return nil, limits.ErrAmountBelowMin
	}
	if r.WalletType == 0 {
		return nil, errWalletTypeRequired
	}
	body := *r
	body.Coin = r.Coin.Upper()
	return &body, nil
}

// AssetTransfer calls Asset Transfer New, transferring an asset between two of the account's own accounts. The API key
// needs the universal transfer permission. BingX can answer a transfer that failed with its success code, giving the
// reason in the transfer's error message, which is returned as the error
func (e *Exchange) AssetTransfer(ctx context.Context, req *AssetTransferRequest) (*AssetTransferResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if req.FromAccount == "" || req.ToAccount == "" {
		return nil, errTransferAccountRequired
	}
	if req.Asset.IsEmpty() {
		return nil, currency.ErrCurrencyCodeEmpty
	}
	if req.Amount <= 0 {
		return nil, limits.ErrAmountBelowMin
	}
	params := url.Values{}
	params.Set("fromAccount", string(req.FromAccount))
	params.Set("toAccount", string(req.ToAccount))
	params.Set("asset", req.Asset.Upper().String())
	params.Set("amount", strconv.FormatFloat(req.Amount, 'f', -1, 64))
	var resp *AssetTransferResponse
	// Sent once: a timed-out request may have moved the funds, and a resend could move them again
	if err := e.SendAuthHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, http.MethodPost, "/openApi/api/asset/v1/transfer", params, assetTransferRate, &resp); err != nil {
		return nil, err
	}
	if resp.ErrorMessage != "" {
		return nil, fmt.Errorf("%w: transfer %q: %s", errTransferFailed, resp.TransferID, resp.ErrorMessage)
	}
	return resp, nil
}

// GetTransferableCurrencies returns the coins that can be transferred from one of the account's own accounts to
// another, with the amount of each
func (e *Exchange) GetTransferableCurrencies(ctx context.Context, fromAccount, toAccount TransferAccount) (*TransferableCurrenciesResponse, error) {
	if fromAccount == "" || toAccount == "" {
		return nil, errTransferAccountRequired
	}
	params := url.Values{}
	params.Set("fromAccount", string(fromAccount))
	params.Set("toAccount", string(toAccount))
	var resp *TransferableCurrenciesResponse
	return resp, e.SendAuthHTTPRequest(ctx, exchange.RestSpot, http.MethodGet, "/openApi/api/asset/v1/transfer/supportCoins", params, transferableCurrenciesRate, &resp)
}

// GetAssetTransferRecordsNew returns the transfers from one of the account's own accounts to another, or the transfer
// with a transaction ID
func (e *Exchange) GetAssetTransferRecordsNew(ctx context.Context, req *AssetTransferRecordsNewRequest) (*AssetTransferRecordsNewResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if req.TransactionID == "" && (req.FromAccount == "" || req.ToAccount == "") {
		return nil, fmt.Errorf("%w without a transaction ID", errTransferAccountRequired)
	}
	params := url.Values{}
	if req.FromAccount != "" {
		params.Set("fromAccount", string(req.FromAccount))
	}
	if req.ToAccount != "" {
		params.Set("toAccount", string(req.ToAccount))
	}
	if req.TransactionID != "" {
		params.Set("tranId", req.TransactionID)
	}
	if err := setTimeRange(params, "startTime", "endTime", req.StartTime, req.EndTime); err != nil {
		return nil, err
	}
	if req.PageIndex != 0 {
		params.Set("pageIndex", strconv.FormatUint(req.PageIndex, 10))
	}
	if req.PageSize != 0 {
		params.Set("pageSize", strconv.FormatUint(req.PageSize, 10))
	}
	var resp *AssetTransferRecordsNewResponse
	return resp, e.SendAuthHTTPRequest(ctx, exchange.RestSpot, http.MethodGet, "/openApi/api/v3/asset/transferRecord", params, assetTransferRecordsNewRate, &resp)
}

// GetFundAccountAssets returns the fund account's balance of each asset, or of ccy when it is set
func (e *Exchange) GetFundAccountAssets(ctx context.Context, ccy currency.Code) (*FundAccountAssetsResponse, error) {
	params := url.Values{}
	if !ccy.IsEmpty() {
		params.Set("asset", ccy.Upper().String())
	}
	var resp *FundAccountAssetsResponse
	return resp, e.SendAuthHTTPRequest(ctx, exchange.RestSpot, http.MethodGet, "/openApi/fund/v1/account/balance", params, fundAccountBalanceRate, &resp)
}

// GetMainAccountInternalTransferRecords returns the main account's internal transfers of a coin
func (e *Exchange) GetMainAccountInternalTransferRecords(ctx context.Context, req *InternalTransferRecordsRequest) (*InternalTransferRecordsResponse, error) {
	params, err := req.Params()
	if err != nil {
		return nil, err
	}
	var resp *InternalTransferRecordsResponse
	return resp, e.SendAuthHTTPRequest(ctx, exchange.RestSpot, http.MethodGet, "/openApi/wallets/v1/capital/innerTransfer/records", params, mainAccountInternalTransferRecordsRate, &resp)
}

// Params validates the request and returns the parameters of the main account and sub-account internal transfer record
// queries
func (r *InternalTransferRecordsRequest) Params() (url.Values, error) {
	if err := common.NilGuard(r); err != nil {
		return nil, err
	}
	if r.Coin.IsEmpty() {
		return nil, currency.ErrCurrencyCodeEmpty
	}
	params := url.Values{}
	params.Set("coin", r.Coin.Upper().String())
	if r.ID != "" {
		params.Set("id", r.ID)
	}
	if r.TransferClientID != "" {
		params.Set("transferClientId", r.TransferClientID)
	}
	if err := setTimeRange(params, "startTime", "endTime", r.StartTime, r.EndTime); err != nil {
		return nil, err
	}
	if r.Offset != 0 {
		params.Set("offset", strconv.FormatUint(r.Offset, 10))
	}
	if r.Limit != 0 {
		params.Set("limit", strconv.FormatUint(r.Limit, 10))
	}
	return params, nil
}

// GetAssetOverview returns the USDT value of each of the account's accounts, or of the accountType account when it is
// set
func (e *Exchange) GetAssetOverview(ctx context.Context, accountType AccountType) (*AssetOverviewResponse, error) {
	params := url.Values{}
	if accountType != "" {
		params.Set("accountType", string(accountType))
	}
	var resp *AssetOverviewResponse
	return resp, e.SendAuthHTTPRequest(ctx, exchange.RestSpot, http.MethodGet, "/openApi/account/v1/allAccountBalance", params, assetOverviewRate, &resp)
}
