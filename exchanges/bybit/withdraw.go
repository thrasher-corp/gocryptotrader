package bybit

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
)

const (
	// forceChainOnChain is the forceChain value that withdraws on-chain, even to a Bybit address
	forceChainOnChain = 1
	// forceChainUID is the forceChain value that withdraws to a Bybit UID, the only mode that needs no chain
	forceChainUID = 2
)

// questionnaireEndpoint is the endpoint a Travel Rule questionnaire is sent to
type questionnaireEndpoint uint8

const (
	depositQuestionnaire questionnaireEndpoint = iota
	withdrawalQuestionnaire
)

var (
	errLegalTypeRequired  = errors.New("legal type required")
	errWalletTypeRequired = errors.New("wallet type required")
)

// GetWithdrawalAddressList returns the withdrawal addresses in the address book; the API key needs the withdrawal
// permission (Get Withdrawal Address List)
func (e *Exchange) GetWithdrawalAddressList(ctx context.Context, arg *WithdrawalAddressListRequest) (*WithdrawalAddressListResponse, error) {
	if err := common.NilGuard(arg); err != nil {
		return nil, err
	}
	params := url.Values{}
	if arg.Coin != "" {
		params.Set("coin", arg.Coin)
	}
	if arg.Chain != "" {
		params.Set("chain", arg.Chain)
	}
	if arg.AddressType > 0 {
		params.Set("addressType", strconv.FormatUint(arg.AddressType, 10))
	}
	if arg.Limit > 0 {
		params.Set("limit", strconv.FormatUint(arg.Limit, 10))
	}
	if arg.Cursor != "" {
		params.Set("cursor", arg.Cursor)
	}
	var resp *WithdrawalAddressListResponse
	return resp, e.SendAuthHTTPRequest(ctx, exchange.RestSpot, http.MethodGet, "/v5/asset/withdraw/query-address", params, nil, &resp, getWithdrawalAddressListEPL)
}

// GetWithdrawalRecords returns withdrawals, using the master UID's API key only. Without a window the API returns the
// last 30 days, and a window spans less than 30 days (Get Withdrawal Records)
func (e *Exchange) GetWithdrawalRecords(ctx context.Context, arg *WithdrawalRecordsRequest) (*WithdrawalRecordsResponse, error) {
	if err := common.NilGuard(arg); err != nil {
		return nil, err
	}
	if err := common.StartEndTimeCheckSkipZero(arg.StartTime, arg.EndTime); err != nil {
		return nil, err
	}
	params := url.Values{}
	if arg.WithdrawID != "" {
		params.Set("withdrawID", arg.WithdrawID)
	}
	if arg.TransactionID != "" {
		params.Set("txID", arg.TransactionID)
	}
	if !arg.Coin.IsEmpty() {
		params.Set("coin", arg.Coin.Upper().String())
	}
	if arg.WithdrawType > 0 {
		params.Set("withdrawType", strconv.FormatUint(arg.WithdrawType, 10))
	}
	if !arg.StartTime.IsZero() {
		params.Set("startTime", strconv.FormatInt(arg.StartTime.UnixMilli(), 10))
	}
	if !arg.EndTime.IsZero() {
		params.Set("endTime", strconv.FormatInt(arg.EndTime.UnixMilli(), 10))
	}
	if arg.Limit > 0 {
		params.Set("limit", strconv.FormatUint(arg.Limit, 10))
	}
	if arg.Cursor != "" {
		params.Set("cursor", arg.Cursor)
	}
	var resp *WithdrawalRecordsResponse
	return resp, e.SendAuthHTTPRequest(ctx, exchange.RestSpot, http.MethodGet, "/v5/asset/withdraw/query-record", params, nil, &resp, getWithdrawalRecordsEPL)
}

// GetAvailableVirtualAssetServiceProviders returns the virtual asset service providers a Travel Rule withdrawal can
// name, for the compliance zone of the API key's UID (Get available VASPs)
func (e *Exchange) GetAvailableVirtualAssetServiceProviders(ctx context.Context) (*AvailableVirtualAssetServiceProvidersResponse, error) {
	var resp *AvailableVirtualAssetServiceProvidersResponse
	return resp, e.SendAuthHTTPRequest(ctx, exchange.RestSpot, http.MethodGet, "/v5/asset/withdraw/vasp/list", nil, nil, &resp, getAvailableVirtualAssetServiceProvidersEPL)
}

// WithdrawCurrency withdraws a coin to an address in the address book, or to a Bybit UID; a Bybit address is paid
// off-chain without a blockchain fee. It needs the master UID's API key, and a chain and coin pair can withdraw once
// every 10 seconds (Withdraw)
func (e *Exchange) WithdrawCurrency(ctx context.Context, arg *WithdrawalRequest) (*WithdrawalResponse, error) {
	if err := common.NilGuard(arg); err != nil {
		return nil, err
	}
	if arg.Coin.IsEmpty() {
		return nil, currency.ErrCurrencyCodeEmpty
	}
	if arg.Chain == "" && arg.ForceChain != forceChainUID {
		return nil, errMissingChainInformation
	}
	if arg.Address == "" {
		return nil, errMissingAddressInfo
	}
	if arg.Amount <= 0 {
		return nil, order.ErrAmountIsInvalid
	}
	if arg.AccountType == "" {
		return nil, errMissingAccountType
	}
	timestamp := arg.Timestamp
	if timestamp.IsZero() {
		timestamp = time.Now()
	}
	body := make(map[string]any)
	body["coin"] = arg.Coin.Upper().String()
	body["address"] = arg.Address
	body["amount"] = strconv.FormatFloat(arg.Amount, 'f', -1, 64)
	body["timestamp"] = timestamp.UnixMilli()
	body["accountType"] = arg.AccountType
	if arg.Chain != "" {
		body["chain"] = arg.Chain
	}
	if arg.Tag != "" {
		body["tag"] = arg.Tag
	}
	if arg.ForceChain != 0 {
		body["forceChain"] = arg.ForceChain
	}
	if arg.FeeType != 0 {
		body["feeType"] = arg.FeeType
	}
	if arg.RequestID != "" {
		body["requestId"] = arg.RequestID
	}
	if arg.Questionnaire != nil {
		if arg.ForceChain == forceChainOnChain && arg.Questionnaire.internalTransfer() {
			return nil, fmt.Errorf("%w: an on-chain withdrawal takes no internal transfer questionnaire", errWalletTypeRequired)
		}
		questionnaire, err := arg.Questionnaire.encode(withdrawalQuestionnaire)
		if err != nil {
			return nil, err
		}
		body["questionnaire"] = questionnaire
	}
	var resp *WithdrawalResponse
	return resp, e.SendAuthHTTPRequest(ctx, exchange.RestSpot, http.MethodPost, "/v5/asset/withdraw/create", nil, body, &resp, withdrawCurrencyEPL)
}

// CancelWithdrawal cancels a withdrawal (Cancel Withdrawal)
func (e *Exchange) CancelWithdrawal(ctx context.Context, id string) (*StatusResponse, error) {
	if id == "" {
		return nil, errMissingWithdrawalID
	}
	body := map[string]any{"id": id}
	var resp *StatusResponse
	return resp, e.SendAuthHTTPRequest(ctx, exchange.RestSpot, http.MethodPost, "/v5/asset/withdraw/cancel", nil, body, &resp, cancelWithdrawalEPL)
}

// encode returns the questionnaire as the JSON string the Withdraw and Submit Deposit Originator Info endpoints take
// (Questionnaire), refusing one without the legal type or wallet type its zone and endpoint require
func (q *TravelRuleQuestionnaire) encode(endpoint questionnaireEndpoint) (string, error) {
	internal := q.internalTransfer()
	if q.LegalType == "" && !internal && !q.ownNonCustodialWallet(endpoint) {
		return "", errLegalTypeRequired
	}
	if q.WalletType == nil && !internal {
		return "", errWalletTypeRequired
	}
	fields := make(map[string]any)
	for key, value := range map[string]string{
		"legalType":                  q.LegalType,
		"vaspCode":                   q.VirtualAssetServiceProviderCode,
		"firstName":                  q.FirstName,
		"lastName":                   q.LastName,
		"companyName":                q.CompanyName,
		"country":                    q.Country,
		"transactionPurpose":         q.TransactionPurpose,
		"transactionPurposeCategory": q.TransactionPurposeCategory,
		"transactionPurposeDetail":   q.TransactionPurposeDetail,
		"transactionPurposeText":     q.TransactionPurposeText,
		"poiType":                    q.ProofOfIdentityType,
		"poiNumber":                  q.ProofOfIdentityNumber,
		"poiIssuingCountry":          q.ProofOfIdentityIssuingCountry,
		"representativeFirstName":    q.RepresentativeFirstName,
		"representativeLastName":     q.RepresentativeLastName,
	} {
		if value != "" {
			fields[key] = value
		}
	}
	if q.WalletType != nil {
		fields["walletType"] = *q.WalletType
	}
	if q.IsSelfWallet != nil {
		fields["isSelfWallet"] = *q.IsSelfWallet
	}
	if q.UnhostedWalletType != nil {
		fields["unhostWalletType"] = *q.UnhostedWalletType
	}
	if q.SameEconomicGroup != nil {
		// Bybit documents yes or no here, not a boolean
		fields["sameEconomicGroup"] = "no"
		if *q.SameEconomicGroup {
			fields["sameEconomicGroup"] = "yes"
		}
	}
	if !q.ProofOfIdentityExpiredDate.IsZero() {
		fields["poiExpiredDate"] = q.ProofOfIdentityExpiredDate.Format(time.DateOnly)
	}
	encoded, err := json.Marshal(fields)
	return string(encoded), err
}

// internalTransfer reports whether q is Brazil's internal transfer questionnaire, which gives the economic group and a
// purpose category, and nothing but the purpose detail or text besides. Any other field belongs to an on-chain
// questionnaire or another zone's, which needs a wallet type. The expiry date counts as given only when encode sends it,
// as comparing it would also compare its location
func (q *TravelRuleQuestionnaire) internalTransfer() bool {
	return q.TransactionPurposeCategory != "" && q.SameEconomicGroup != nil && q.ProofOfIdentityExpiredDate.IsZero() &&
		*q == TravelRuleQuestionnaire{
			SameEconomicGroup:          q.SameEconomicGroup,
			TransactionPurposeCategory: q.TransactionPurposeCategory,
			TransactionPurposeDetail:   q.TransactionPurposeDetail,
			TransactionPurposeText:     q.TransactionPurposeText,
			ProofOfIdentityExpiredDate: q.ProofOfIdentityExpiredDate,
		}
}

// ownNonCustodialWallet reports whether q says, as Brazil's questionnaire for the user's own non-custodial wallet does,
// that the wallet is the user's: a purpose category, wallet type 1, and isSelfWallet true on a deposit or
// unhostWalletType 0 on a withdrawal. encode asks only when q gives no legal type, as that questionnaire gives none. A
// wallet type left out counts, so that its absence is what encode reports
func (q *TravelRuleQuestionnaire) ownNonCustodialWallet(endpoint questionnaireEndpoint) bool {
	if q.TransactionPurposeCategory == "" || q.WalletType != nil && *q.WalletType != 1 {
		return false
	}
	if endpoint == withdrawalQuestionnaire {
		return q.UnhostedWalletType != nil && *q.UnhostedWalletType == 0
	}
	return q.IsSelfWallet != nil && *q.IsSelfWallet
}
