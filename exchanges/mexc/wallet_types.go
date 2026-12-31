package mexc

import (
	"fmt"
	"time"

	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// InternalTransferResponse holds the id of an internal transfer, which the venue sends as a string
type InternalTransferResponse struct {
	TransferID string `json:"tranId"`
}

// UniversalTransferHistoryResponse represents a universal transfer history response detail
type UniversalTransferHistoryResponse struct {
	Rows  []*UniversalTransferHistoryData `json:"rows"`
	Total uint64                          `json:"total"`
}

// CurrencyInformation represents a exchange's currency item details
type CurrencyInformation struct {
	Coin        currency.Code     `json:"coin"`
	Name        string            `json:"Name"`
	NetworkList []CurrencyNetwork `json:"networkList"`
}

// CurrencyNetwork holds a currency's deposit and withdrawal details on one network
type CurrencyNetwork struct {
	Coin                    currency.Code `json:"coin"`
	DepositDescription      string        `json:"depositDesc"`
	DepositEnable           bool          `json:"depositEnable"`
	MinConfirm              uint64        `json:"minConfirm"`
	Name                    string        `json:"Name"`
	Network                 string        `json:"network"`
	WithdrawEnable          bool          `json:"withdrawEnable"`
	WithdrawFee             types.Number  `json:"withdrawFee"`
	WithdrawIntegerMultiple types.Number  `json:"withdrawIntegerMultiple"`
	WithdrawMax             types.Number  `json:"withdrawMax"`
	WithdrawMin             types.Number  `json:"withdrawMin"`
	SameAddress             bool          `json:"sameAddress"`
	Contract                string        `json:"contract"`
	WithdrawTips            string        `json:"withdrawTips"`
	DepositTips             string        `json:"depositTips"`
	NetWork                 string        `json:"netWork,omitempty"`
}

// IDResponse represents response data which specify id of an order or related
type IDResponse struct {
	ID string `json:"id"`
}

// FundDepositInfo represents a fund deposit detailed information
type FundDepositInfo struct {
	Amount        types.Number  `json:"amount"`
	Coin          currency.Code `json:"coin"`
	Network       string        `json:"network"`
	Status        uint8         `json:"status"`
	Address       string        `json:"address"`
	TransactionID string        `json:"txId"`
	UnlockConfirm string        `json:"unlockConfirm"`
	Memo          string        `json:"memo"`
	InsertTime    types.Time    `json:"insertTime"`
	// ConfirmTimes is a network-confirmation counter (e.g. "241" or "1/1"), NOT a timestamp. It was
	// previously decoded as types.Time, which made a plain count such as "241" fail with
	// "invalid timestamp" and, when it did decode, stamped the record at the zero time. The deposit's real
	// time is insertTime.
	ConfirmTimes string `json:"confirmTimes"`
}

// WithdrawalInfo represents an asset withdrawal detailed information
type WithdrawalInfo struct {
	ID              string        `json:"id"`
	TransactionID   string        `json:"txId"`
	Coin            currency.Code `json:"coin"`
	Network         string        `json:"network"`
	Address         string        `json:"address"`
	TransferType    uint8         `json:"transferType"`
	Status          uint8         `json:"status"`
	ConfirmNumber   any           `json:"confirmNo"`
	Remark          string        `json:"remark"`
	Memo            string        `json:"memo"`
	TransactionHash string        `json:"transHash"`
	CoinID          string        `json:"coinId"`
	VcoinID         string        `json:"vcoinId"`
	TransactionFee  types.Number  `json:"transactionFee"`
	Amount          types.Number  `json:"amount"`
	ApplyTime       types.Time    `json:"applyTime"`
	UpdateTime      types.Time    `json:"updateTime"`
}

// DepositAddressInfo represents a deposit address information
type DepositAddressInfo struct {
	Coin    currency.Code `json:"coin"`
	Network string        `json:"network"`
	Address string        `json:"address"`
	Tag     string        `json:"tag,omitempty"`
	Memo    string        `json:"memo,omitempty"`
}

// WithdrawalAddressTag represents an asset withdrawal address detail
type WithdrawalAddressTag struct {
	Coin       currency.Code `json:"coin"`
	Network    string        `json:"network"`
	Address    string        `json:"address"`
	AddressTag string        `json:"addressTag"`
	Memo       string        `json:"memo"`
}

// WithdrawalAddressesDetail represents a detailed list of previously used withdrawal addresses
type WithdrawalAddressesDetail struct {
	Data            []WithdrawalAddressTag `json:"data"`
	TotalRecords    uint64                 `json:"totalRecords"`
	Page            uint64                 `json:"page"`
	TotalPageNumber uint64                 `json:"totalPageNum"`
}

// UserUniversalTransferResponse represents a user account asset transfer response
type UserUniversalTransferResponse struct {
	TransactionID string `json:"tranId"`
}

// AssetConvertableToMX represents assets that can be converted to MX token
type AssetConvertableToMX struct {
	CommissionFeeMX   types.Number  `json:"convertMx"`
	CommissionFeeUSDT types.Number  `json:"convertUsdt"`
	Balance           types.Number  `json:"balance"`
	Asset             currency.Code `json:"asset"`
	Code              string        `json:"code"`
	Message           string        `json:"message"`
}

// DustConvertResponse holds a dust asset conversion response
type DustConvertResponse struct {
	SuccessList  []currency.Code                   `json:"successList"`
	FailedList   []DustAssetConversionFailResponse `json:"failedList"`
	TotalConvert types.Number                      `json:"totalConvert"`
	ConvertFee   types.Number                      `json:"convertFee"`
}

// DustAssetConversionFailResponse represents a dust asset conversion failure message for each asset.
type DustAssetConversionFailResponse struct {
	Asset   currency.Code `json:"asset"`
	Message string        `json:"message"`
	// signed: the venue's status codes include negatives, e.g. -1121 for an invalid symbol
	Code int64 `json:"code"`
}

// DustLogDetail represents a dust log detail
type DustLogDetail struct {
	Data            []DustConversion `json:"data"`
	Page            uint64           `json:"page"`
	TotalRecords    uint64           `json:"totalRecords"`
	TotalPageNumber uint64           `json:"totalPageNum"`
}

// DustConversion holds one dust conversion and the assets it converted
type DustConversion struct {
	TotalConvert   types.Number        `json:"totalConvert"`
	TotalFee       types.Number        `json:"totalFee"`
	ConvertTime    types.Time          `json:"convertTime"`
	ConvertDetails []DustConvertDetail `json:"convertDetails"`
}

// DustConvertDetail holds the conversion of one asset within a dust conversion
type DustConvertDetail struct {
	ID      string        `json:"id"`
	Convert types.Number  `json:"convert"`
	Fee     types.Number  `json:"fee"`
	Amount  types.Number  `json:"amount"`
	Time    types.Time    `json:"time"`
	Asset   currency.Code `json:"asset"`
}

// InternalTransferDetail represents an internal asset transfer list
type InternalTransferDetail struct {
	Page            uint64                   `json:"page"`
	TotalRecords    uint64                   `json:"totalRecords"`
	TotalPageNumber uint64                   `json:"totalPageNum"`
	Data            []InternalTransferRecord `json:"data"`
}

// InternalTransferRecord holds an internal asset transfer
type InternalTransferRecord struct {
	TransferID    string        `json:"tranId"`
	Asset         currency.Code `json:"asset"`
	Amount        types.Number  `json:"amount"`
	ToAccountType string        `json:"toAccountType"`
	ToAccount     string        `json:"toAccount"`
	FromAccount   string        `json:"fromAccount"`
	Status        string        `json:"status"`
	Timestamp     types.Time    `json:"timestamp"`
}

// WithdrawCapitalRequest holds the parameters of a withdrawal request
type WithdrawCapitalRequest struct {
	Amount          float64
	Coin            currency.Code
	WithdrawOrderID string
	// Network takes the netWork values of GetCurrencyInformation
	Network         string
	ContractAddress string
	Address         string
	Memo            string
	Remark          string
}

// FundDepositHistoryRequest holds the parameters of a fund deposit history request
type FundDepositHistoryRequest struct {
	Coin      currency.Code
	Status    string
	StartTime time.Time
	EndTime   time.Time
	Limit     uint64
}

// WithdrawalHistoryRequest holds the parameters of a withdrawal history request
type WithdrawalHistoryRequest struct {
	Coin      currency.Code
	StartTime time.Time
	EndTime   time.Time
	// Status is 1 APPLY, 2 AUDITING, 3 WAIT, 4 PROCESSING, 5 WAIT_PACKAGING, 6 WAIT_CONFIRM, 7 SUCCESS, 8 FAILED,
	// 9 CANCEL or 10 MANUAL
	Status uint64
	Limit  uint64
}

// TransferAccountType is an account a user universal transfer moves funds from or to
type TransferAccountType string

// The accounts MEXC documents for user universal transfers and their history
const (
	TransferAccountSpot    TransferAccountType = "SPOT"
	TransferAccountFutures TransferAccountType = "FUTURES"
	TransferAccountOTC     TransferAccountType = "OTC"
)

// validate refuses an account other than the three, spelt in upper case, the user universal transfer endpoints document
func (a TransferAccountType) validate() error {
	switch a {
	case TransferAccountSpot, TransferAccountFutures, TransferAccountOTC:
		return nil
	case "":
		return errAccountTypeRequired
	}
	return fmt.Errorf("%w: %q", errInvalidTransferAccountType, a)
}

// UniversalTransferHistoryRequest holds the parameters of a universal transfer history request
type UniversalTransferHistoryRequest struct {
	FromAccountType TransferAccountType
	ToAccountType   TransferAccountType
	StartTime       time.Time
	EndTime         time.Time
	Page            uint64
	Size            uint64
}

// InternalTransferRequest holds the parameters of an internal transfer request
type InternalTransferRequest struct {
	// ToAccountType is EMAIL, UID or MOBILE
	ToAccountType string
	ToAccount     string
	AreaCode      string
	Currency      currency.Code
	Amount        float64
}

// InternalTransferHistoryRequest holds the parameters of an internal transfer history request
type InternalTransferHistoryRequest struct {
	TransferID string
	StartTime  time.Time
	EndTime    time.Time
	Page       uint64
	Limit      uint64
}
