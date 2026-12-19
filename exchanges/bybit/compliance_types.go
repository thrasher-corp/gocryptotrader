package bybit

import "github.com/thrasher-corp/gocryptotrader/types"

// ComplianceAppealListResponse holds a page of TM Onchain appeals
type ComplianceAppealListResponse struct {
	Total    types.Number       `json:"total"`
	Page     types.Number       `json:"page"`
	PageSize types.Number       `json:"pageSize"`
	Cases    []ComplianceAppeal `json:"cases"`
}

// ComplianceAppeal is a TM Onchain appeal
type ComplianceAppeal struct {
	AppealID string `json:"appealId"`
	// AppealType is TM_Onchain or TM_Onchain_KYB
	AppealType string `json:"appealType"`
	// TriggerType is Auto-approve, Auto-create-Initial or Manual
	TriggerType string `json:"triggerType"`
	// UID is the master account's, and TriggerUID the account's whose transaction raised the appeal
	UID        string     `json:"uid"`
	TriggerUID string     `json:"triggerUid"`
	CreatedAt  types.Time `json:"createdAt"`
	// Direction is deposit or withdraw
	Direction          string                       `json:"direction"`
	AccountRestriction ComplianceAccountRestriction `json:"accountRestriction"`
	// FundStatus is empty when no action was taken on the funds, or Deposit Intercepted, Refund, Guilty or Recharge
	FundStatus string `json:"fundStatus"`
	// ResultStatus is PENDING, COMMITTED, REJECTED, PASS, REFUSE or DISUSED
	ResultStatus string `json:"resultStatus"`
}

// ComplianceAccountRestriction lists, in English, the restrictions an appeal placed on the account and those it lifted
type ComplianceAccountRestriction struct {
	Ban   []string `json:"ban"`
	Unban []string `json:"unban"`
}

// ComplianceAppealDetailResponse holds the materials a TM Onchain appeal needs
type ComplianceAppealDetailResponse struct {
	AppealID   string `json:"appealId"`
	AppealType string `json:"appealType"`
	// Status is PENDING, COMMITTED, REJECTED, PASS, REFUSE or DISUSED
	Status        string                     `json:"status"`
	CreatedAt     types.Time                 `json:"createdAt"`
	Documents     []ComplianceAppealDocument `json:"documents"`
	RelatedOrders []ComplianceAppealOrder    `json:"relatedOrder"`
}

// ComplianceAppealDocument is a material an appeal needs
type ComplianceAppealDocument struct {
	// DocumentCode identifies the material in ComplianceAppealItem
	DocumentCode string `json:"documentCode"`
	// StyleBox is the material's form type, which decides the ComplianceAppealItem field that carries it: Resources
	// for UPLOAD and MIXUPLOAD, MultipleContent for CHECKBOX and Content for INPUT, SINGLEINPUT, SELECT, RADIO,
	// COUNTRYNAME and DATEPICKER. A COMMENT material is only shown
	StyleBox string `json:"styleBox"`
	Title    string `json:"title"`
}

// ComplianceAppealOrder is an order an appeal concerns
type ComplianceAppealOrder struct {
	OrderID string `json:"orderId"`
	// Amount includes the currency
	Amount        string `json:"amount"`
	BusinessType  string `json:"bizType"`
	PaymentMethod string `json:"paymentMethod"`
	// Date is when the order was created, in UTC
	Date         string `json:"date"`
	MerchantName string `json:"merchantName"`
	GoodsName    string `json:"goodsName"`
	RequestID    string `json:"requestId"`
}

// CommitComplianceAppealRequest holds the materials submitted for a TM Onchain appeal
type CommitComplianceAppealRequest struct {
	AppealID string
	// DecisionType is 0 to submit the materials, or 1 to refuse, which disuses the appeal
	DecisionType uint64
	// Items holds one entry per material
	Items []ComplianceAppealItem
}

// ComplianceAppealItem is the submission for one of an appeal's materials, in the field its StyleBox decides
type ComplianceAppealItem struct {
	// DocumentCode is the material's code from GetComplianceAppealDetail
	DocumentCode string
	Resources    []ComplianceAppealResource
	// Content is text or a selected option's value
	Content         string
	MultipleContent []string
	// DetailContent explains the selected option, where the option asks for more detail
	DetailContent string
}

// ComplianceAppealResource is an uploaded file submitted as an appeal material
type ComplianceAppealResource struct {
	// ResourceID is from GetFileUploadSign, once ReportFileUpload has reported the upload
	ResourceID string
	// FileType is fiat-image, fiat-pdf or fiat-video
	FileType string
}
