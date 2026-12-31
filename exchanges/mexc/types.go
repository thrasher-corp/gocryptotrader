package mexc

import (
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// UniversalTransferHistoryData represents a universal asset transfer history detail
type UniversalTransferHistoryData struct {
	TransactionID       string        `json:"tranId"`
	ClientTransactionID string        `json:"clientTranId"`
	Asset               currency.Code `json:"asset"`
	Amount              types.Number  `json:"amount"`
	FromAccountType     string        `json:"fromAccountType"`
	ToAccountType       string        `json:"toAccountType"`
	FromSymbol          string        `json:"fromSymbol"`
	ToSymbol            string        `json:"toSymbol"`
	Status              string        `json:"status"`
	Timestamp           types.Time    `json:"timestamp"`

	// Used with sub-account universal asset transfers
	FromAccount string `json:"fromAccount"`
	ToAccount   string `json:"toAccount"`
}

// AccountBalanceInfo represents an account balance information
type AccountBalanceInfo struct {
	Asset     currency.Code `json:"asset"`
	Free      types.Number  `json:"free"`
	Locked    types.Number  `json:"locked"`
	Available types.Number  `json:"available"`
}
