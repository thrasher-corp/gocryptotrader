package mexc

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/thrasher-corp/gocryptotrader/currency"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
)

// GetKYCStatus retrieves accounts KYC(know your customer) status
func (e *Exchange) GetKYCStatus(ctx context.Context) (*KYCStatusInfo, error) {
	var resp *KYCStatusInfo
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getKYCStatusEPL, http.MethodGet, "kyc/status", nil, nil, &resp, true)
}

// GetUID retrieves the account uid
func (e *Exchange) GetUID(ctx context.Context) (string, error) {
	var resp struct {
		UID string `json:"uid"`
	}
	return resp.UID, e.SendHTTPRequest(ctx, exchange.RestSpot, getUIDEPL, http.MethodGet, "uid", nil, nil, &resp, true)
}

// GetAPIKeyInfo retrieves the status, permissions, IP whitelist and remaining validity of an API key
func (e *Exchange) GetAPIKeyInfo(ctx context.Context, accessKey string) (*APIKeyInfo, error) {
	if accessKey == "" {
		return nil, errAccessKeyRequired
	}
	params := url.Values{}
	params.Set("accessKey", accessKey)
	var resp *APIKeyInfo
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getAPIKeyInfoEPL, http.MethodGet, "apiKeyInfo", params, nil, &resp, true)
}

// SetAPIKeyInfo links up to 20 IP addresses to an API key, replacing its current whitelist, and
// optionally sets its note
func (e *Exchange) SetAPIKeyInfo(ctx context.Context, apiKey string, ipWhiteList []string, note string) (*APIKeyInfo, error) {
	if apiKey == "" {
		return nil, errAPIKeyMissing
	}
	if len(ipWhiteList) == 0 {
		return nil, errIPWhiteListRequired
	}
	if len(ipWhiteList) > 20 {
		return nil, fmt.Errorf("%w: %d, at most 20", errTooManyIPAddresses, len(ipWhiteList))
	}
	params := url.Values{}
	params.Set("apiKey", apiKey)
	params.Set("ipWhiteList", strings.Join(ipWhiteList, ","))
	if note != "" {
		params.Set("note", note)
	}
	var resp *APIKeyInfo
	// Not retried: a timed-out attempt may already have been applied, and a retry would repeat it
	return resp, e.SendHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, setAPIKeyInfoEPL, http.MethodPost, "apiKeyInfo", params, nil, &resp, true)
}

// UseAPIDefaultSymbols retrieves a default user API symbols
func (e *Exchange) UseAPIDefaultSymbols(ctx context.Context) ([]string, error) {
	var resp struct {
		Data []string `json:"data"`
	}
	return resp.Data, e.SendHTTPRequest(ctx, exchange.RestSpot, selfSymbolsEPL, http.MethodGet, "selfSymbols", nil, nil, &resp, true)
}

// GetAccountInformation retrieves current account information,rate limit:2 times/s.
func (e *Exchange) GetAccountInformation(ctx context.Context) (*AccountDetail, error) {
	var resp *AccountDetail
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, accountInformationEPL, http.MethodGet, "account", nil, nil, &resp, true)
}

// EnableMXDeduct enable or disable MX deduct for spot commission fee
func (e *Exchange) EnableMXDeduct(ctx context.Context, mxDeductEnable bool) (*MXDeductResponse, error) {
	params := url.Values{}
	if mxDeductEnable {
		params.Set("mxDeductEnable", "true")
	} else {
		params.Set("mxDeductEnable", "false")
	}
	var resp *MXDeductResponse
	// Not retried: a timed-out attempt may already have been applied, and a retry would repeat it
	return resp, e.SendHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, enableMXDeductEPL, http.MethodPost, "mxDeduct/enable", params, nil, &resp, true)
}

// GetMXDeductStatus retrieves MX deduct status detail
func (e *Exchange) GetMXDeductStatus(ctx context.Context) (*MXDeductResponse, error) {
	var resp *MXDeductResponse
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getMXDeductStatusEPL, http.MethodGet, "mxDeduct/enable", nil, nil, &resp, true)
}

// GetSymbolTradingFee retrieves symbol commissions
func (e *Exchange) GetSymbolTradingFee(ctx context.Context, symbol currency.Pair) (*SymbolCommissionFee, error) {
	if symbol.IsEmpty() {
		return nil, currency.ErrSymbolStringEmpty
	}
	params := url.Values{}
	params.Set("symbol", symbol.String())
	var resp *SymbolCommissionFee
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getSymbolTradingFeeEPL, http.MethodGet, "tradeFee", params, nil, &resp, true)
}

// CreateSelfTradePreventionGroup creates a self-trade prevention group. Only a master account can create
// one; the name must be unique under it and at most 10 groups are allowed.
func (e *Exchange) CreateSelfTradePreventionGroup(ctx context.Context, name string) (*SelfTradePreventionGroup, error) {
	if name == "" {
		return nil, errSelfTradePreventionGroupNameRequired
	}
	params := url.Values{}
	params.Set("tradeGroupName", name)
	var resp struct {
		Data *SelfTradePreventionGroup `json:"data"`
	}
	// Not retried: a timed-out attempt may already have been applied, and a retry would repeat it
	return resp.Data, e.SendHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, createSelfTradePreventionGroupEPL, http.MethodPost, "strategy/group", params, nil, &resp, true)
}

// GetSelfTradePreventionGroup retrieves the self-trade prevention groups with the given name
func (e *Exchange) GetSelfTradePreventionGroup(ctx context.Context, name string) ([]*SelfTradePreventionGroup, error) {
	if name == "" {
		return nil, errSelfTradePreventionGroupNameRequired
	}
	params := url.Values{}
	params.Set("tradeGroupName", name)
	var resp struct {
		Data []*SelfTradePreventionGroup `json:"data"`
	}
	return resp.Data, e.SendHTTPRequest(ctx, exchange.RestSpot, getSelfTradePreventionGroupEPL, http.MethodGet, "strategy/group", params, nil, &resp, true)
}

// DeleteSelfTradePreventionGroup deletes a self-trade prevention group and reports whether the venue
// deleted it
func (e *Exchange) DeleteSelfTradePreventionGroup(ctx context.Context, groupID string) (bool, error) {
	if groupID == "" {
		return false, errSelfTradePreventionGroupIDRequired
	}
	params := url.Values{}
	params.Set("tradeGroupId", groupID)
	var resp struct {
		Data bool `json:"data"`
	}
	// Not retried: a timed-out attempt may already have been applied, and a retry would repeat it
	return resp.Data, e.SendHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, deleteSelfTradePreventionGroupEPL, http.MethodDelete, "strategy/group", params, nil, &resp, true)
}

// AddSelfTradePreventionGroupUIDs adds uids to a self-trade prevention group
func (e *Exchange) AddSelfTradePreventionGroupUIDs(ctx context.Context, groupID string, uids []string) (*SelfTradePreventionGroup, error) {
	params, err := selfTradePreventionGroupUIDParams(groupID, uids)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Data *SelfTradePreventionGroup `json:"data"`
	}
	// Not retried: a timed-out attempt may already have been applied, and a retry would repeat it
	return resp.Data, e.SendHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, addSelfTradePreventionGroupUIDsEPL, http.MethodPost, "strategy/group/uid", params, nil, &resp, true)
}

// DeleteSelfTradePreventionGroupUIDs removes uids from a self-trade prevention group and reports whether
// the venue removed them
func (e *Exchange) DeleteSelfTradePreventionGroupUIDs(ctx context.Context, groupID string, uids []string) (bool, error) {
	params, err := selfTradePreventionGroupUIDParams(groupID, uids)
	if err != nil {
		return false, err
	}
	var resp struct {
		Data bool `json:"data"`
	}
	// Not retried: a timed-out attempt may already have been applied, and a retry would repeat it
	return resp.Data, e.SendHTTPRequest(request.WithRetryNotAllowed(ctx), exchange.RestSpot, deleteSelfTradePreventionGroupUIDsEPL, http.MethodDelete, "strategy/group/uid", params, nil, &resp, true)
}

// selfTradePreventionGroupUIDParams builds the group id and comma-separated uid list the self-trade
// prevention group uid endpoints take
func selfTradePreventionGroupUIDParams(groupID string, uids []string) (url.Values, error) {
	if groupID == "" {
		return nil, errSelfTradePreventionGroupIDRequired
	}
	if len(uids) == 0 {
		return nil, errUIDRequired
	}
	params := url.Values{}
	params.Set("tradeGroupId", groupID)
	params.Set("uid", strings.Join(uids, ","))
	return params, nil
}
