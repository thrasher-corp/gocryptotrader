package mexc

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
)

// GetCurrencyInformation get currency information
func (e *Exchange) GetCurrencyInformation(ctx context.Context) ([]*CurrencyInformation, error) {
	var resp []*CurrencyInformation
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getCurrencyInformationEPL, http.MethodGet, "capital/config/getall", nil, nil, &resp, true)
}

// WithdrawCapital withdraws an asset through chains. network is sent as netWork, the parameter the
// current withdraw endpoint takes; the values are the netWork field of GetCurrencyInformation.
func (e *Exchange) WithdrawCapital(ctx context.Context, req *WithdrawCapitalRequest) (*IDResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if req.Coin.IsEmpty() {
		return nil, currency.ErrCurrencyCodeEmpty
	}
	if req.Address == "" {
		return nil, fmt.Errorf("%w, withdrawal address 'address' is unset", errAddressRequired)
	}
	if req.Amount <= 0 {
		return nil, limits.ErrAmountBelowMin
	}
	params := url.Values{}
	params.Set("coin", req.Coin.String())
	params.Set("address", req.Address)
	params.Set("amount", strconv.FormatFloat(req.Amount, 'f', -1, 64))
	if req.WithdrawOrderID != "" {
		params.Set("withdrawOrderId", req.WithdrawOrderID)
	}
	if req.Network != "" {
		params.Set("netWork", req.Network)
	}
	if req.ContractAddress != "" {
		params.Set("contractAddress", req.ContractAddress)
	}
	if req.Memo != "" {
		params.Set("memo", req.Memo)
	}
	if req.Remark != "" {
		params.Set("remark", req.Remark)
	}
	var resp *IDResponse
	// Not retried: a timed-out attempt may already have been applied, and a retry would repeat it
	return resp, e.SendHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, withdrawCapitalEPL, http.MethodPost, "capital/withdraw", params, nil, &resp, true)
}

// CancelWithdrawal cancels an pending withdrawal order
func (e *Exchange) CancelWithdrawal(ctx context.Context, id string) (*IDResponse, error) {
	if id == "" {
		return nil, order.ErrOrderIDNotSet
	}
	params := url.Values{}
	params.Set("id", id)
	var resp *IDResponse
	// Not retried: a timed-out attempt may already have been applied, and a retry would repeat it
	return resp, e.SendHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, cancelWithdrawalEPL, http.MethodDelete, "capital/withdraw", params, nil, &resp, true)
}

// GetFundDepositHistory retrieves a list of fund deposit transaction details
func (e *Exchange) GetFundDepositHistory(ctx context.Context, req *FundDepositHistoryRequest) ([]*FundDepositInfo, error) {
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
	var resp []*FundDepositInfo
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getFundDepositHistoryEPL, http.MethodGet, "capital/deposit/hisrec", params, nil, &resp, true)
}

// GetWithdrawalHistory represents currency withdrawal history possible values of withdraw status
// 1:APPLY,2:AUDITING,3:WAIT,4:PROCESSING,5:WAIT_PACKAGING,6:WAIT_CONFIRM,7:SUCCESS,8:FAILED,9:CANCEL,10:MANUAL
func (e *Exchange) GetWithdrawalHistory(ctx context.Context, req *WithdrawalHistoryRequest) ([]*WithdrawalInfo, error) {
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
	if req.Status != 0 {
		params.Set("status", strconv.FormatUint(req.Status, 10))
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
	var resp []*WithdrawalInfo
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getWithdrawalHistoryEPL, http.MethodGet, "capital/withdraw/history", params, nil, &resp, true)
}

// GenerateDepositAddress generates a deposit address given the currency code and network name
func (e *Exchange) GenerateDepositAddress(ctx context.Context, coin currency.Code, network string) ([]*DepositAddressInfo, error) {
	if coin.IsEmpty() {
		return nil, currency.ErrCurrencyCodeEmpty
	}
	if network == "" {
		return nil, errNetworkNameRequired
	}
	params := url.Values{}
	params.Set("coin", coin.String())
	params.Set("network", network)
	var resp []*DepositAddressInfo
	// Not retried: a timed-out attempt may already have been applied, and a retry would repeat it
	return resp, e.SendHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, generateDepositAddressEPL, http.MethodPost, "capital/deposit/address", params, nil, &resp, true)
}

// GetDepositAddressOfCoin retrieves a deposit address detail of an asset
func (e *Exchange) GetDepositAddressOfCoin(ctx context.Context, coin currency.Code, network string) ([]*DepositAddressInfo, error) {
	if coin.IsEmpty() {
		return nil, currency.ErrCurrencyCodeEmpty
	}
	params := url.Values{}
	params.Set("coin", coin.String())
	if network != "" {
		params.Set("network", network)
	}
	var resp []*DepositAddressInfo
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getDepositAddressEPL, http.MethodGet, "capital/deposit/address", params, nil, &resp, true)
}

// GetWithdrawalAddress retrieves a list of previously used deposit addresses
func (e *Exchange) GetWithdrawalAddress(ctx context.Context, coin currency.Code, page, limit uint64) (*WithdrawalAddressesDetail, error) {
	params := url.Values{}
	if !coin.IsEmpty() {
		params.Set("coin", coin.String())
	}
	if page > 0 {
		params.Set("page", strconv.FormatUint(page, 10))
	}
	if limit > 0 {
		params.Set("limit", strconv.FormatUint(limit, 10))
	}
	var resp *WithdrawalAddressesDetail
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getWithdrawalAddressEPL, http.MethodGet, "capital/withdraw/address", params, nil, &resp, true)
}

// UserUniversalTransfer transfers an asset transfer between account types of same account
func (e *Exchange) UserUniversalTransfer(ctx context.Context, fromAccountType, toAccountType TransferAccountType, ccy currency.Code, amount float64) ([]*UserUniversalTransferResponse, error) {
	if err := fromAccountType.validate(); err != nil {
		return nil, fmt.Errorf("fromAccountType: %w", err)
	}
	if err := toAccountType.validate(); err != nil {
		return nil, fmt.Errorf("toAccountType: %w", err)
	}
	if ccy.IsEmpty() {
		return nil, currency.ErrCurrencyCodeEmpty
	}
	if amount <= 0 {
		return nil, limits.ErrAmountBelowMin
	}
	params := url.Values{}
	params.Set("amount", strconv.FormatFloat(amount, 'f', -1, 64))
	params.Set("fromAccountType", string(fromAccountType))
	params.Set("toAccountType", string(toAccountType))
	params.Set("asset", ccy.String())
	var resp []*UserUniversalTransferResponse
	// Not retried: a timed-out attempt may already have been applied, and a retry would repeat it
	return resp, e.SendHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, userUniversalTransferEPL, http.MethodPost, "capital/transfer", params, nil, &resp, true)
}

// GetUniversalTransferHistory retrieves users universal asset transfer history
func (e *Exchange) GetUniversalTransferHistory(ctx context.Context, req *UniversalTransferHistoryRequest) (*UniversalTransferHistoryResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if err := req.FromAccountType.validate(); err != nil {
		return nil, fmt.Errorf("fromAccountType: %w", err)
	}
	if err := req.ToAccountType.validate(); err != nil {
		return nil, fmt.Errorf("toAccountType: %w", err)
	}
	if err := common.StartEndTimeCheckSkipZero(req.StartTime, req.EndTime); err != nil {
		return nil, err
	}
	params := url.Values{}
	params.Set("fromAccountType", string(req.FromAccountType))
	params.Set("toAccountType", string(req.ToAccountType))
	if !req.StartTime.IsZero() {
		params.Set("startTime", strconv.FormatInt(req.StartTime.UnixMilli(), 10))
	}
	if !req.EndTime.IsZero() {
		params.Set("endTime", strconv.FormatInt(req.EndTime.UnixMilli(), 10))
	}

	if req.Page > 0 {
		params.Set("page", strconv.FormatUint(req.Page, 10))
	}
	if req.Size > 0 {
		params.Set("size", strconv.FormatUint(req.Size, 10))
	}

	var resp *UniversalTransferHistoryResponse
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getUniversalTransferHistoryEPL, http.MethodGet, "capital/transfer", params, nil, &resp, true)
}

// GetUniversalTransferDetailByID retrieves a universal asset transfer history item detail
func (e *Exchange) GetUniversalTransferDetailByID(ctx context.Context, transactionID string) (*UniversalTransferHistoryData, error) {
	if transactionID == "" {
		return nil, errTransactionIDRequired
	}
	params := url.Values{}
	params.Set("tranId", transactionID)
	var resp *UniversalTransferHistoryData
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getUniversalTransferDetailByIDEPL, http.MethodGet, "capital/transfer/tranId", params, nil, &resp, true)
}

// GetAssetThatCanBeConvertedintoMX represents an asset that can be converted into an MX asset
func (e *Exchange) GetAssetThatCanBeConvertedintoMX(ctx context.Context) ([]*AssetConvertableToMX, error) {
	var resp []*AssetConvertableToMX
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getAssetConvertedMXEPL, http.MethodGet, "capital/convert/list", nil, nil, &resp, true)
}

// dustConvertMaxAssets is the most assets the venue converts in one dust transfer
const dustConvertMaxAssets = 15

// DustConvert converts near-worthless crypto assets, whose value is smaller than the transaction fees, into MX
func (e *Exchange) DustConvert(ctx context.Context, assets []currency.Code) (*DustConvertResponse, error) {
	if len(assets) == 0 {
		return nil, fmt.Errorf("%w: at least one asset must be specified", currency.ErrCurrencyCodeEmpty)
	}
	if len(assets) > dustConvertMaxAssets {
		return nil, fmt.Errorf("%w: %d assets given", errTooManyDustAssets, len(assets))
	}
	codes := make([]string, len(assets))
	for a := range assets {
		if assets[a].IsEmpty() {
			return nil, currency.ErrCurrencyCodeEmpty
		}
		codes[a] = assets[a].String()
	}
	params := url.Values{}
	params.Set("asset", strings.Join(codes, ","))
	var resp *DustConvertResponse
	// Not retried: a timed-out attempt may already have been applied, and a retry would repeat it
	return resp, e.SendHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, dustConvertEPL, http.MethodPost, "capital/convert", params, nil, &resp, true)
}

// DustLog retrieves a dust conversion history
func (e *Exchange) DustLog(ctx context.Context, startTime, endTime time.Time, page, limit uint64) (*DustLogDetail, error) {
	if err := common.StartEndTimeCheckSkipZero(startTime, endTime); err != nil {
		return nil, err
	}
	// MEXC documents limit as optional (default 1), but this wrapper requires the caller to state it
	// rather than lean on a server-side default that the venue can change, so a zero limit is rejected
	// here.
	if limit == 0 {
		return nil, errPaginationLimitIsRequired
	}
	params := url.Values{}
	if !startTime.IsZero() {
		params.Set("startTime", strconv.FormatInt(startTime.UnixMilli(), 10))
	}
	if !endTime.IsZero() {
		params.Set("endTime", strconv.FormatInt(endTime.UnixMilli(), 10))
	}

	if page > 0 {
		params.Set("page", strconv.FormatUint(page, 10))
	}
	params.Set("limit", strconv.FormatUint(limit, 10))
	var resp *DustLogDetail
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, dustLogEPL, http.MethodGet, "capital/convert", params, nil, &resp, true)
}

// InternalTransfer allows an internal asset transfer between assets.
func (e *Exchange) InternalTransfer(ctx context.Context, req *InternalTransferRequest) (*InternalTransferResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if req.ToAccountType == "" {
		return nil, fmt.Errorf("%w: toAccountType is required", errAccountTypeRequired)
	}
	if req.ToAccount == "" {
		return nil, fmt.Errorf("%w: toAccount is required", errAddressRequired)
	}
	if req.Currency.IsEmpty() {
		return nil, currency.ErrCurrencyCodeEmpty
	}
	if req.Amount <= 0 {
		return nil, limits.ErrAmountBelowMin
	}
	params := url.Values{}
	params.Set("toAccountType", req.ToAccountType)
	params.Set("toAccount", req.ToAccount)
	params.Set("asset", req.Currency.String())
	params.Set("amount", strconv.FormatFloat(req.Amount, 'f', -1, 64))
	if req.AreaCode != "" {
		params.Set("areaCode", req.AreaCode)
	}
	var resp *InternalTransferResponse
	// Not retried: a timed-out attempt may already have been applied, and a retry would repeat it
	return resp, e.SendHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, internalTransferEPL, http.MethodPost, "capital/transfer/internal", params, nil, &resp, true)
}

// GetInternalTransferHistory retrieves an internal asset transfer history
func (e *Exchange) GetInternalTransferHistory(ctx context.Context, req *InternalTransferHistoryRequest) (*InternalTransferDetail, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if err := common.StartEndTimeCheckSkipZero(req.StartTime, req.EndTime); err != nil {
		return nil, err
	}
	params := url.Values{}
	if req.TransferID != "" {
		params.Set("tranId", req.TransferID)
	}
	if req.Page > 0 {
		params.Set("page", strconv.FormatUint(req.Page, 10))
	}
	if req.Limit > 0 {
		params.Set("limit", strconv.FormatUint(req.Limit, 10))
	}
	if !req.StartTime.IsZero() {
		params.Set("startTime", strconv.FormatInt(req.StartTime.UnixMilli(), 10))
	}
	if !req.EndTime.IsZero() {
		params.Set("endTime", strconv.FormatInt(req.EndTime.UnixMilli(), 10))
	}

	var resp *InternalTransferDetail
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getInternalTransferHistoryEPL, http.MethodGet, "capital/transfer/internal", params, nil, &resp, true)
}
