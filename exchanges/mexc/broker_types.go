package mexc

import (
	"strings"
	"time"

	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// BrokerUniversalTransferHistory holds a page of broker transfer records. The endpoint answers with
// an object carrying the page and its total, not with a bare array.
type BrokerUniversalTransferHistory struct {
	Result     []*BrokerAssetTransfer `json:"result"`
	TotalCount uint64                 `json:"totalCount"`
}

// BrokerAssetTransfer holds a response data after asset transfer by brokers
type BrokerAssetTransfer struct {
	TransactionID       string        `json:"tranId"`
	FromAccount         string        `json:"fromAccount"`
	ToAccount           string        `json:"toAccount"`
	ClientTransactionID string        `json:"clientTranId"`
	Asset               currency.Code `json:"asset"`
	FromAccountType     string        `json:"fromAccountType"`
	ToAccountType       string        `json:"toAccountType"`
	FromSymbol          string        `json:"fromSymbol"`
	ToSymbol            string        `json:"toSymbol"`
	Status              string        `json:"status"`
	Amount              types.Number  `json:"amount"`
	Timestamp           types.Time    `json:"timestamp"`
}

// BrokerSubAccounts represents a broker sub-accounts and their detail.
type BrokerSubAccounts struct {
	Code    string             `json:"code"`
	Message string             `json:"message"`
	Data    []BrokerSubAccount `json:"data"`
}

// BrokerSubAccount holds a broker sub-account
type BrokerSubAccount struct {
	SubAccount string     `json:"subAccount"`
	Note       string     `json:"note"`
	Timestamp  types.Time `json:"timestamp"`
}

// BrokerSubAccountStatus holds broker's subaccount status information
type BrokerSubAccountStatus struct {
	Status string `json:"status"`
}

// BrokerSubAccountAPIKey holds a broker subaccount API key
type BrokerSubAccountAPIKey struct {
	SubAccount  string     `json:"subAccount"`
	Permissions string     `json:"permissions"`
	Note        string     `json:"note"`
	APIKey      string     `json:"apikey"`
	SecretKey   string     `json:"secretKey"`
	CreateTime  types.Time `json:"createTime"`
	IP          string     `json:"ip"`
}

// UnmarshalJSON decodes a BrokerSubAccountAPIKey, reading its creation time from createTime, as the creation reply
// sends it, or creatTime, as MEXC documents the query reply
func (k *BrokerSubAccountAPIKey) UnmarshalJSON(data []byte) error {
	type alias BrokerSubAccountAPIKey
	var key struct {
		alias
		CreatTime types.Time `json:"creatTime"`
	}
	if err := json.Unmarshal(data, &key); err != nil {
		return err
	}
	*k = BrokerSubAccountAPIKey(key.alias)
	if k.CreateTime.Time().IsZero() {
		k.CreateTime = key.CreatTime
	}
	return nil
}

// BrokerSubAccountAPIKeyCreationRequest holds a broker subaccount API key creation parameters
type BrokerSubAccountAPIKeyCreationRequest struct {
	SubAccount  string     `json:"subAccount"`
	Permissions StringList `json:"permissions"`
	IP          StringList `json:"ip,omitempty"`
	Note        string     `json:"note"`
}

// StringList holds a list of string values that are returned as a single
// comma-separated string when marshaled.
type StringList []string

// MarshalJSON deserialises a list of string into a comma-separated string representation
func (sl StringList) MarshalJSON() ([]byte, error) {
	return append(append([]byte("\""), []byte(strings.Join(sl, ","))...), '"'), nil
}

// BrokerSubAccountAPIKeys holds a list of subaccount API keys
type BrokerSubAccountAPIKeys struct {
	SubAccount []*BrokerSubAccountAPIKey `json:"subAccount"`
}

// BrokerSubAccountAPIKeyDeletionRequest holds request parameters for deleting a subaccount API key
type BrokerSubAccountAPIKeyDeletionRequest struct {
	SubAccount string `json:"subAccount"`
	APIKey     string `json:"apiKey"`
}

// BrokerSubAccountCreationRequest holds request parameters for creating a broker sub-account. The
// endpoint requires the sub-account name and note; the password is optional.
type BrokerSubAccountCreationRequest struct {
	SubAccount string `json:"subAccount"`
	Note       string `json:"note"`
	Password   string `json:"password,omitempty"`
}

// BrokerSubAccountDepositAddress holds a broker sub-account deposit address
type BrokerSubAccountDepositAddress struct {
	Address string        `json:"address"`
	Coin    currency.Code `json:"coin"`
	Network string        `json:"network"`
	Memo    string        `json:"memo"`
}

// BrokerSubAccountDepositAddressCreationRequest holds sub-account deposit address creation parameter
type BrokerSubAccountDepositAddressCreationRequest struct {
	Coin    currency.Code `json:"coin"`
	Network string        `json:"network"`
}

// BrokerSubAccountDepositDetail holds a broker sub-account asset deposit history item. SubAccount is
// set by the all-sub-accounts endpoint only. Network and NetWork are declared apart because JSON keys
// match case-insensitively: with Network alone, it holds whichever of network and netWork the venue
// sends last.
type BrokerSubAccountDepositDetail struct {
	SubAccount    string        `json:"subAccount"`
	Coin          currency.Code `json:"coin"`
	Network       string        `json:"network"`
	NetWork       string        `json:"netWork"`
	Address       string        `json:"address"`
	AddressTag    string        `json:"addressTag"`
	TransactionID string        `json:"txId"`
	UnlockConfirm string        `json:"unlockConfirm"`
	Amount        types.Number  `json:"amount"`
	Status        types.Number  `json:"status"`
	ConfirmTimes  types.Number  `json:"confirmTimes"`
	InsertTime    types.Time    `json:"insertTime"`
	Memo          string        `json:"memo"`
}

// BrokerUniversalTransferHistoryRequest holds the parameters of a broker universal transfer history request
type BrokerUniversalTransferHistoryRequest struct {
	ClientTransactionID string
	FromAccountType     asset.Item
	ToAccountType       asset.Item
	FromAccount         string
	ToAccount           string
	StartTime           time.Time
	EndTime             time.Time
	Page                uint64
	Limit               uint64
}

// SubAccountDepositHistoryRequest holds the parameters of a broker sub-account deposit history request
type SubAccountDepositHistoryRequest struct {
	Coin      currency.Code
	Status    string
	StartTime time.Time
	EndTime   time.Time
	Limit     uint64
	Page      uint64
}
