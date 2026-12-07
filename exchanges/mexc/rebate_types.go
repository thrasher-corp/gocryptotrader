package mexc

import (
	"time"

	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// RebateHistory holds rebate transactions related to a user's trading activity
type RebateHistory struct {
	Page            uint64          `json:"page"`
	TotalRecords    uint64          `json:"totalRecords"`
	TotalPageNumber uint64          `json:"totalPageNum"`
	Data            []InviteeRebate `json:"data"`
}

// InviteeRebate holds the rebates earned from an invited user
type InviteeRebate struct {
	Spot       string       `json:"spot"`
	Futures    string       `json:"futures"`
	Total      types.Number `json:"total"`
	UID        string       `json:"uid"`
	Account    string       `json:"account"`
	InviteTime types.Time   `json:"inviteTime"`
}

// RebateRecordDetail holds rebate records detail
type RebateRecordDetail struct {
	Page            uint64         `json:"page"`
	TotalRecords    uint64         `json:"totalRecords"`
	TotalPageNumber uint64         `json:"totalPageNum"`
	Data            []RebateRecord `json:"data"`
}

// RebateRecord holds a rebate earned on an invited user's trade
type RebateRecord struct {
	Asset      currency.Code `json:"asset"`
	Type       string        `json:"type"`
	Rate       types.Number  `json:"rate"`
	Amount     types.Number  `json:"amount"`
	UID        string        `json:"uid"`
	Account    string        `json:"account"`
	TradeTime  types.Time    `json:"tradeTime"`
	UpdateTime types.Time    `json:"updateTime"`
}

// ReferCode holds a refer code
type ReferCode struct {
	ReferCode string `json:"referCode"`
}

// AffiliateCommissionRecord holds an affiliate commission records as a list
type AffiliateCommissionRecord struct {
	Success bool `json:"success"`
	// signed: the venue's status codes include negatives, e.g. -1121 for an invalid symbol
	Code    int64                   `json:"code"`
	Message string                  `json:"message"`
	Data    AffiliateCommissionPage `json:"data"`
}

// AffiliateCommissionPage holds a page of affiliate commission records and their totals
type AffiliateCommissionPage struct {
	PageSize                  uint64                `json:"pageSize"`
	TotalCount                uint64                `json:"totalCount"`
	TotalPage                 uint64                `json:"totalPage"`
	CurrentPage               uint64                `json:"currentPage"`
	USDTAmount                types.Number          `json:"usdtAmount"`
	TotalCommissionUSDTAmount types.Number          `json:"totalCommissionUsdtAmount"`
	TotalTradeUSDTAmount      types.Number          `json:"totalTradeUsdtAmount"`
	Finished                  types.Number          `json:"finished"`
	ResultList                []AffiliateCommission `json:"resultList"`
}

// AffiliateCommission holds the commission earned from an invited user
type AffiliateCommission struct {
	UID              string       `json:"uid"`
	Account          string       `json:"account"`
	InviteCode       string       `json:"inviteCode"`
	InviteTime       types.Time   `json:"inviteTime"`
	Spot             string       `json:"spot"`
	ETF              string       `json:"etf"`
	Futures          string       `json:"futures"`
	Total            types.Number `json:"total"`
	Deposit          types.Number `json:"deposit"`
	FirstDepositTime string       `json:"firstDepositTime"`
}

// AffiliateWithdrawRecords holds a list of withdrawal records
type AffiliateWithdrawRecords struct {
	Success bool `json:"success"`
	// signed: the venue's status codes include negatives, e.g. -1121 for an invalid symbol
	Code    int64                 `json:"code"`
	Message string                `json:"message"`
	Data    AffiliateWithdrawPage `json:"data"`
}

// AffiliateWithdrawPage holds a page of affiliate withdrawal records
type AffiliateWithdrawPage struct {
	PageSize    uint64                `json:"pageSize"`
	TotalCount  uint64                `json:"totalCount"`
	TotalPage   uint64                `json:"totalPage"`
	CurrentPage uint64                `json:"currentPage"`
	ResultList  []AffiliateWithdrawal `json:"resultList"`
}

// AffiliateWithdrawal holds an affiliate commission withdrawal
type AffiliateWithdrawal struct {
	WithdrawTime types.Time    `json:"withdrawTime"`
	Asset        currency.Code `json:"asset"`
	Amount       types.Number  `json:"amount"`
}

// RebateAffiliateCommissionDetail holds a rebate affiliate commission detail
type RebateAffiliateCommissionDetail struct {
	Success bool `json:"success"`
	// signed: the venue's status codes include negatives, e.g. -1121 for an invalid symbol
	Code    int64                         `json:"code"`
	Message string                        `json:"message"`
	Data    AffiliateCommissionDetailPage `json:"data"`
}

// AffiliateCommissionDetailPage holds a page of affiliate commission details and their totals
type AffiliateCommissionDetailPage struct {
	PageSize                  uint64                      `json:"pageSize"`
	TotalCount                uint64                      `json:"totalCount"`
	TotalPage                 uint64                      `json:"totalPage"`
	CurrentPage               uint64                      `json:"currentPage"`
	TotalCommissionUSDTAmount types.Number                `json:"totalCommissionUsdtAmount"`
	TotalTradeUSDTAmount      types.Number                `json:"totalTradeUsdtAmount"`
	ResultList                []AffiliateCommissionDetail `json:"resultList"`
}

// AffiliateCommissionDetail holds the commission earned on one trade or deposit
type AffiliateCommissionDetail struct {
	Type           uint8         `json:"type"`
	SourceType     uint8         `json:"sourceType"`
	State          uint8         `json:"state"`
	Date           types.Time    `json:"date"`
	UID            string        `json:"uid"`
	Rate           types.Number  `json:"rate"`
	Symbol         string        `json:"symbol"`
	TakerAmount    types.Number  `json:"takerAmount"`
	MakerAmount    types.Number  `json:"makerAmount"`
	AmountCurrency currency.Code `json:"amountCurrency"`
	USDTAmount     types.Number  `json:"usdtAmount"`
	Commission     types.Number  `json:"commission"`
	Currency       currency.Code `json:"currency"`
}

// AffiliateCampaignData holds an affiliate campaign data
type AffiliateCampaignData struct {
	Success bool `json:"success"`
	// signed: the venue's status codes include negatives, e.g. -1121 for an invalid symbol
	Code    int64                 `json:"code"`
	Message string                `json:"message"`
	Data    AffiliateCampaignPage `json:"data"`
}

// AffiliateCampaignPage holds a page of affiliate campaigns
type AffiliateCampaignPage struct {
	PageSize    uint64          `json:"pageSize"`
	TotalCount  uint64          `json:"totalCount"`
	TotalPage   uint64          `json:"totalPage"`
	CurrentPage uint64          `json:"currentPage"`
	ResultList  []*CampaignData `json:"resultList"`
}

// CampaignData represents a campaign data
type CampaignData struct {
	Campaign      string       `json:"campaign"`
	InviteCode    string       `json:"inviteCode"`
	ClickCount    uint64       `json:"clickTime"`
	CreateTime    types.Time   `json:"createTime"`
	Signup        uint64       `json:"signup"`
	Traded        uint64       `json:"traded"`
	Deposited     uint64       `json:"deposited"`
	DepositAmount types.Number `json:"depositAmount"`
	TradingAmount types.Number `json:"tradingAmount"`
	Commission    types.Number `json:"commission"`
}

// AffiliateReferralData holds an affiliate referral data
type AffiliateReferralData struct {
	Success bool `json:"success"`
	// signed: the venue's status codes include negatives, e.g. -1121 for an invalid symbol
	Code    int64                 `json:"code"`
	Message string                `json:"message"`
	Data    AffiliateReferralPage `json:"data"`
}

// AffiliateReferralPage holds a page of affiliate referrals
type AffiliateReferralPage struct {
	PageSize    uint64          `json:"pageSize"`
	TotalCount  uint64          `json:"totalCount"`
	TotalPage   uint64          `json:"totalPage"`
	CurrentPage uint64          `json:"currentPage"`
	ResultList  []*ReferralData `json:"resultList"`
}

// ReferralData holds a referral detail
type ReferralData struct {
	UID              string       `json:"uid"`
	NickName         string       `json:"nickName"`
	Email            string       `json:"email"`
	RegisterTime     types.Time   `json:"registerTime"`
	InviteCode       string       `json:"inviteCode"`
	DepositAmount    types.Number `json:"depositAmount"`
	TradingAmount    types.Number `json:"tradingAmount"`
	Commission       types.Number `json:"commission"`
	FirstDepositTime types.Time   `json:"firstDepositTime"`
	FirstTradeTime   types.Time   `json:"firstTradeTime"`
	LastDepositTime  types.Time   `json:"lastDepositTime"`
	LastTradeTime    types.Time   `json:"lastTradeTime"`
	WithdrawAmount   types.Number `json:"withdrawAmount"`
	Asset            string       `json:"asset"`
	Identification   uint8        `json:"identification"`
}

// SubAffiliateData represents a sub-affiliate details
type SubAffiliateData struct {
	Success bool `json:"success"`
	// signed: the venue's status codes include negatives, e.g. -1121 for an invalid symbol
	Code    int64            `json:"code"`
	Message string           `json:"message"`
	Data    SubAffiliatePage `json:"data"`
}

// SubAffiliatePage holds a page of sub-affiliates
type SubAffiliatePage struct {
	PageSize    uint64         `json:"pageSize"`
	TotalCount  uint64         `json:"totalCount"`
	TotalPage   uint64         `json:"totalPage"`
	CurrentPage uint64         `json:"currentPage"`
	ResultList  []SubAffiliate `json:"resultList"`
}

// SubAffiliate holds a sub-affiliate and its activity
type SubAffiliate struct {
	SubaffiliateName string       `json:"subaffiliateName"`
	SubaffiliateMail string       `json:"subaffiliateMail"`
	Campaign         string       `json:"campaign"`
	InviteCode       string       `json:"inviteCode"`
	ActivationTime   types.Time   `json:"activationTime"`
	Registered       uint64       `json:"registered"`
	Deposited        uint64       `json:"deposited"`
	DepositAmount    types.Number `json:"depositAmount"`
	Commission       types.Number `json:"commission"`
}

// AffiliateCommissionRecordRequest holds the parameters of an affiliate commission record request
type AffiliateCommissionRecordRequest struct {
	StartTime  time.Time
	EndTime    time.Time
	UID        string
	InviteCode string
	Page       uint64
	PageSize   uint64
}

// AffiliateCommissionDetailRecordRequest holds the parameters of an affiliate commission detail record request
type AffiliateCommissionDetailRecordRequest struct {
	StartTime  time.Time
	EndTime    time.Time
	UID        string
	InviteCode string
	// Type is the commission type: 1 for spot, 2 for futures or 3 for ETF; 0 asks for every type
	Type     uint64
	Page     uint64
	PageSize uint64
}

// AffiliateReferralDataRequest holds the parameters of an affiliate referral data request
type AffiliateReferralDataRequest struct {
	StartTime  time.Time
	EndTime    time.Time
	UID        string
	InviteCode string
	Page       uint64
	PageSize   uint64
}

// SubAffiliateDataRequest holds the parameters of a sub-affiliate data request
type SubAffiliateDataRequest struct {
	StartTime  time.Time
	EndTime    time.Time
	UID        string
	InviteCode string
	Page       uint64
	PageSize   uint64
}
