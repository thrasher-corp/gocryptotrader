package mexc

import (
	"time"

	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// SubAccountCreationResponse represents a sub-account creation response.
type SubAccountCreationResponse struct {
	SubAccount string `json:"subAccount"`
	Note       string `json:"note"`
}

// SubAccounts represents list of sub-accounts and sub-account detail
type SubAccounts struct {
	SubAccounts []SubAccountDetail `json:"subAccounts"`
}

// SubAccountDetail holds a sub-account and whether it is frozen
type SubAccountDetail struct {
	SubAccount string     `json:"subAccount"`
	IsFreeze   bool       `json:"isFreeze"`
	CreateTime types.Time `json:"createTime"`
	UID        string     `json:"uid"`
}

// SubAccountAPIDetail represents a sub-account API key detail
type SubAccountAPIDetail struct {
	SubAccount  string     `json:"subAccount"`
	Note        string     `json:"note"`
	APIKey      string     `json:"apiKey"`
	SecretKey   string     `json:"secretKey"`
	Permissions string     `json:"permissions"`
	IP          string     `json:"ip"`
	CreateTime  types.Time `json:"createTime"`
}

// SubAccountsAPIs represents a sub-account API keys detail
type SubAccountsAPIs struct {
	SubAccount []*SubAccountAPIDetail `json:"subAccount"`
}

// AssetTransferResponse holds the id of a sub-account universal transfer
type AssetTransferResponse struct {
	TransferID string `json:"tranId"`
}

// UnmarshalJSON decodes an AssetTransferResponse. The field table documents tranId as a string while the example
// sends a bare number, so both are read; a bare number keeps its digits as sent.
func (a *AssetTransferResponse) UnmarshalJSON(data []byte) error {
	var resp struct {
		TransferID json.RawMessage `json:"tranId"`
	}
	if err := json.Unmarshal(data, &resp); err != nil {
		return err
	}
	a.TransferID = ""
	if len(resp.TransferID) == 0 || string(resp.TransferID) == json.Null {
		return nil
	}
	if resp.TransferID[0] == '"' {
		return json.Unmarshal(resp.TransferID, &a.TransferID)
	}
	var id uint64
	if err := json.Unmarshal(resp.TransferID, &id); err != nil {
		return err
	}
	a.TransferID = string(resp.TransferID)
	return nil
}

// SubAccountAssetBalances represents a sub-account asset balances
type SubAccountAssetBalances struct {
	Balances []AccountBalanceInfo `json:"balances"`
}

// SubAccountUniversalTransferRequest holds the parameters of a sub-account universal transfer request
type SubAccountUniversalTransferRequest struct {
	ClientTransactionID string
	FromAccount         string
	ToAccount           string
	FromAccountType     asset.Item
	ToAccountType       asset.Item
	Currency            currency.Code
	Amount              float64
}

// SubAccountUniversalTransferHistoryRequest holds the parameters of a sub-account universal transfer history request
type SubAccountUniversalTransferHistoryRequest struct {
	ClientTransactionID string
	FromAccount         string
	ToAccount           string
	FromAccountType     asset.Item
	ToAccountType       asset.Item
	StartTime           time.Time
	EndTime             time.Time
	Page                uint64
	Limit               uint64
}
