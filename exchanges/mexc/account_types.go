package mexc

import (
	"fmt"
	"strings"
	"time"

	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// KYCStatusInfo represents a KYC status information
type KYCStatusInfo struct {
	Status string `json:"status"`
}

// APIKeyInfo represents an API key's details
type APIKeyInfo struct {
	Note string `json:"note"`
	// AccessKey is the public key: the GET response sends it as accessKey, the documented POST response as
	// apikey, so both are read.
	AccessKey string `json:"accessKey"`
	// Status is VALID, DELETE or FROZEN
	Status string `json:"status"`
	// Permissions is the comma-separated list of the key's permissions
	Permissions string `json:"permissions"`
	// IPWhiteList is the comma-separated list of IP addresses linked to the key
	IPWhiteList string `json:"ipWhiteList"`
	// CreateTime is sent as an RFC 3339 timestamp with milliseconds and an offset
	// (2026-09-14T18:53:36.000+00:00); the published example gives epoch milliseconds, so both are read.
	CreateTime time.Time `json:"createTime"`
	// RemainingValidity is the days left: -999 for a permanent key, 0 once expired
	RemainingValidity types.Number `json:"remainingValidity"`
}

// UnmarshalJSON decodes an APIKeyInfo, reading the key from accessKey or apikey and createTime as either
// an RFC 3339 timestamp or epoch milliseconds
func (a *APIKeyInfo) UnmarshalJSON(data []byte) error {
	type Alias APIKeyInfo
	chil := &struct {
		*Alias
		CreateTime json.RawMessage `json:"createTime"`
		// APIKey is where the POST response puts the key, per its documented example
		APIKey string `json:"apikey"`
	}{Alias: (*Alias)(a)}
	if err := json.Unmarshal(data, chil); err != nil {
		return err
	}
	if chil.APIKey != "" {
		a.AccessKey = chil.APIKey
	}
	a.CreateTime = time.Time{}
	if len(chil.CreateTime) == 0 || string(chil.CreateTime) == json.Null {
		return nil
	}
	var s string
	if err := json.Unmarshal(chil.CreateTime, &s); err == nil && strings.Contains(s, "T") {
		t, err := time.Parse(time.RFC3339, s)
		if err != nil {
			return fmt.Errorf("createTime: %w", err)
		}
		a.CreateTime = t
		return nil
	}
	var ms types.Time
	if err := json.Unmarshal(chil.CreateTime, &ms); err != nil {
		return fmt.Errorf("createTime: %w", err)
	}
	a.CreateTime = ms.Time()
	return nil
}

// SelfTradePreventionGroup represents a self-trade prevention group
type SelfTradePreventionGroup struct {
	TradeGroupName string       `json:"tradeGroupName"`
	TradeGroupID   types.Number `json:"tradeGroupId"`
	// TradeGroupUID is the comma-separated list of uids in the group
	TradeGroupUID string     `json:"tradeGroupUid"`
	CreateTime    types.Time `json:"createTime"`
	UpdateTime    types.Time `json:"updateTime"`
}

// AccountDetail represents an account detail information
type AccountDetail struct {
	CanTrade    bool                 `json:"canTrade"`
	CanWithdraw bool                 `json:"canWithdraw"`
	CanDeposit  bool                 `json:"canDeposit"`
	UpdateTime  types.Time           `json:"updateTime"`
	AccountType string               `json:"accountType"`
	Permissions []string             `json:"permissions"`
	Balances    []AccountBalanceInfo `json:"balances"`
}

// MXDeductResponse represents an MX deduct response from spot commissions.
type MXDeductResponse struct {
	Data MXDeductStatus `json:"data"`
	// signed: the venue's status codes include negatives, e.g. -1121 for an invalid symbol
	Code      int64      `json:"code"`
	Message   string     `json:"msg"`
	Timestamp types.Time `json:"timestamp"`
}

// MXDeductStatus holds whether MX deduction of spot commission is enabled
type MXDeductStatus struct {
	MXDeductEnable bool `json:"mxDeductEnable"`
}

// SymbolCommissionFee represents a symbol trading fee
type SymbolCommissionFee struct {
	Data CommissionRate `json:"data"`
	// signed: the venue's status codes include negatives, e.g. -1121 for an invalid symbol
	Code      int64      `json:"code"`
	Message   string     `json:"msg"`
	Timestamp types.Time `json:"timestamp"`
}

// CommissionRate holds a symbol's maker and taker commission rates
type CommissionRate struct {
	MakerCommission                       float64 `json:"makerCommission"`
	TakerCommission                       float64 `json:"takerCommission"`
	RetailPriceImprovementMakerCommission float64 `json:"rpiMakerCommission"`
}
