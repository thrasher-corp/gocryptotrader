package mexc

import (
	"context"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
)

// GetRebateHistoryRecords retrieves a rebate history record
func (e *Exchange) GetRebateHistoryRecords(ctx context.Context, startTime, endTime time.Time, page int64) (*RebateHistory, error) {
	if !startTime.IsZero() && !endTime.IsZero() {
		if err := common.StartEndTimeCheck(startTime, endTime); err != nil {
			return nil, err
		}
	}
	params := url.Values{}
	if !startTime.IsZero() {
		params.Set("startTime", strconv.FormatInt(startTime.UnixMilli(), 10))
	}
	if !endTime.IsZero() {
		params.Set("endTime", strconv.FormatInt(endTime.UnixMilli(), 10))
	}

	if page > 0 {
		params.Set("page", strconv.FormatInt(page, 10))
	}
	var resp *RebateHistory
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getUserRebateHistoryEPL, http.MethodGet, "rebate/taxQuery", params, nil, &resp, true)
}

// GetRebateRecordsDetail retrieves a rebate record detail
func (e *Exchange) GetRebateRecordsDetail(ctx context.Context, startTime, endTime time.Time, page int64) (*RebateRecordDetail, error) {
	if !startTime.IsZero() && !endTime.IsZero() {
		if err := common.StartEndTimeCheck(startTime, endTime); err != nil {
			return nil, err
		}
	}
	params := url.Values{}
	if !startTime.IsZero() {
		params.Set("startTime", strconv.FormatInt(startTime.UnixMilli(), 10))
	}
	if !endTime.IsZero() {
		params.Set("endTime", strconv.FormatInt(endTime.UnixMilli(), 10))
	}

	if page > 0 {
		params.Set("page", strconv.FormatInt(page, 10))
	}
	var resp *RebateRecordDetail
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getRebateRecordsDetailEPL, http.MethodGet, "rebate/detail", params, nil, &resp, true)
}

// GetSelfRebateRecordsDetail retrieves self rebate records details
func (e *Exchange) GetSelfRebateRecordsDetail(ctx context.Context, startTime, endTime time.Time, page int64) (*RebateRecordDetail, error) {
	if !startTime.IsZero() && !endTime.IsZero() {
		if err := common.StartEndTimeCheck(startTime, endTime); err != nil {
			return nil, err
		}
	}
	params := url.Values{}
	if !startTime.IsZero() {
		params.Set("startTime", strconv.FormatInt(startTime.UnixMilli(), 10))
	}
	if !endTime.IsZero() {
		params.Set("endTime", strconv.FormatInt(endTime.UnixMilli(), 10))
	}

	if page > 0 {
		params.Set("page", strconv.FormatInt(page, 10))
	}
	var resp *RebateRecordDetail
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, selfRebateRecordsDetailsEPL, http.MethodGet, "rebate/detail/kickback", params, nil, &resp, true)
}

// GetReferCode retrieves refer code
func (e *Exchange) GetReferCode(ctx context.Context) (*ReferCode, error) {
	var resp *ReferCode
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getReferCodeEPL, http.MethodGet, "rebate/referCode", nil, nil, &resp, true)
}

// GetAffiliateCommissionRecord retrieves affiliate commission record
func (e *Exchange) GetAffiliateCommissionRecord(ctx context.Context, req *AffiliateCommissionRecordRequest) (*AffiliateCommissionRecord, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if !req.StartTime.IsZero() && !req.EndTime.IsZero() {
		if err := common.StartEndTimeCheck(req.StartTime, req.EndTime); err != nil {
			return nil, err
		}
	}
	params := url.Values{}
	if !req.StartTime.IsZero() {
		params.Set("startTime", strconv.FormatInt(req.StartTime.UnixMilli(), 10))
	}
	if !req.EndTime.IsZero() {
		params.Set("endTime", strconv.FormatInt(req.EndTime.UnixMilli(), 10))
	}

	if req.InviteCode != "" {
		params.Set("inviteCode", req.InviteCode)
	}
	if req.Page > 0 {
		params.Set("page", strconv.FormatUint(req.Page, 10))
	}
	if req.PageSize > 0 {
		params.Set("pageSize", strconv.FormatUint(req.PageSize, 10))
	}
	var resp *AffiliateCommissionRecord
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getAffiliateCommissionRecordEPL, http.MethodGet, "rebate/affiliate/commission", params, nil, &resp, true)
}

// GetAffiliateWithdrawRecord retrieves affiliate withdrawal records
func (e *Exchange) GetAffiliateWithdrawRecord(ctx context.Context, startTime, endTime time.Time, page, pageSize int64) (*AffiliateWithdrawRecords, error) {
	if !startTime.IsZero() && !endTime.IsZero() {
		if err := common.StartEndTimeCheck(startTime, endTime); err != nil {
			return nil, err
		}
	}
	params := url.Values{}
	if !startTime.IsZero() {
		params.Set("startTime", strconv.FormatInt(startTime.UnixMilli(), 10))
	}
	if !endTime.IsZero() {
		params.Set("endTime", strconv.FormatInt(endTime.UnixMilli(), 10))
	}

	if page > 0 {
		params.Set("page", strconv.FormatInt(page, 10))
	}
	if pageSize > 0 {
		params.Set("pageSize", strconv.FormatInt(pageSize, 10))
	}
	var resp *AffiliateWithdrawRecords
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getAffiliateWithdrawRecordEPL, http.MethodGet, "rebate/affiliate/withdraw", params, nil, &resp, true)
}

// GetAffiliateCommissionDetailRecord retrieves an affiliate commission detail record
// Commission type possible values: '1':spot,'2':futures, and '3':ETF
func (e *Exchange) GetAffiliateCommissionDetailRecord(ctx context.Context, req *AffiliateCommissionDetailRecordRequest) (*RebateAffiliateCommissionDetail, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if !req.StartTime.IsZero() && !req.EndTime.IsZero() {
		if err := common.StartEndTimeCheck(req.StartTime, req.EndTime); err != nil {
			return nil, err
		}
	}
	params := url.Values{}
	if !req.StartTime.IsZero() {
		params.Set("startTime", strconv.FormatInt(req.StartTime.UnixMilli(), 10))
	}
	if !req.EndTime.IsZero() {
		params.Set("endTime", strconv.FormatInt(req.EndTime.UnixMilli(), 10))
	}

	if req.InviteCode != "" {
		params.Set("inviteCode", req.InviteCode)
	}
	if req.CommissionType != "" {
		// MEXC documents this optional filter under "type" (1 spot, 2 futures, 3 ETF); the venue ignores
		// any other key, so sending "commissionType" dropped the filter and returned every category.
		params.Set("type", req.CommissionType)
	}
	if req.Page > 0 {
		params.Set("page", strconv.FormatUint(req.Page, 10))
	}
	if req.PageSize > 0 {
		params.Set("pageSize", strconv.FormatUint(req.PageSize, 10))
	}
	var resp *RebateAffiliateCommissionDetail
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getAffiliateCommissionDetailEPL, http.MethodGet, "rebate/affiliate/commission/detail", params, nil, &resp, true)
}

// GetAffiliateCampaignData retrieves an affiliate campaign data
func (e *Exchange) GetAffiliateCampaignData(ctx context.Context, startTime, endTime time.Time, page, pageSize int64) (*AffiliateCampaignData, error) {
	if !startTime.IsZero() && !endTime.IsZero() {
		if err := common.StartEndTimeCheck(startTime, endTime); err != nil {
			return nil, err
		}
	}
	params := url.Values{}
	if !startTime.IsZero() {
		params.Set("startTime", strconv.FormatInt(startTime.UnixMilli(), 10))
	}
	if !endTime.IsZero() {
		params.Set("endTime", strconv.FormatInt(endTime.UnixMilli(), 10))
	}

	if page > 0 {
		params.Set("page", strconv.FormatInt(page, 10))
	}
	if pageSize > 0 {
		params.Set("pageSize", strconv.FormatInt(pageSize, 10))
	}
	var resp *AffiliateCampaignData
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, affiliateCampaignDataEPL, http.MethodGet, "rebate/affiliate/campaign", params, nil, &resp, true)
}

// GetAffiliateReferralData retrieves an affiliate referral data
func (e *Exchange) GetAffiliateReferralData(ctx context.Context, req *AffiliateReferralDataRequest) (*AffiliateReferralData, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if !req.StartTime.IsZero() && !req.EndTime.IsZero() {
		if err := common.StartEndTimeCheck(req.StartTime, req.EndTime); err != nil {
			return nil, err
		}
	}
	params := url.Values{}
	if !req.StartTime.IsZero() {
		params.Set("startTime", strconv.FormatInt(req.StartTime.UnixMilli(), 10))
	}
	if !req.EndTime.IsZero() {
		params.Set("endTime", strconv.FormatInt(req.EndTime.UnixMilli(), 10))
	}

	if req.InviteCode != "" {
		params.Set("inviteCode", req.InviteCode)
	}
	if req.UID != "" {
		params.Set("uid", req.UID)
	}
	if req.Page > 0 {
		params.Set("page", strconv.FormatUint(req.Page, 10))
	}
	if req.PageSize > 0 {
		params.Set("pageSize", strconv.FormatUint(req.PageSize, 10))
	}
	var resp *AffiliateReferralData
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, affiliateReferralDataEPL, http.MethodGet, "rebate/affiliate/referral", params, nil, &resp, true)
}

// GetSubAffiliateData retrieve a sub-affiliate data
func (e *Exchange) GetSubAffiliateData(ctx context.Context, req *SubAffiliateDataRequest) (*SubAffiliateData, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if !req.StartTime.IsZero() && !req.EndTime.IsZero() {
		if err := common.StartEndTimeCheck(req.StartTime, req.EndTime); err != nil {
			return nil, err
		}
	}
	params := url.Values{}
	if !req.StartTime.IsZero() {
		params.Set("startTime", strconv.FormatInt(req.StartTime.UnixMilli(), 10))
	}
	if !req.EndTime.IsZero() {
		params.Set("endTime", strconv.FormatInt(req.EndTime.UnixMilli(), 10))
	}

	if req.InviteCode != "" {
		params.Set("inviteCode", req.InviteCode)
	}
	if req.Page > 0 {
		params.Set("page", strconv.FormatUint(req.Page, 10))
	}
	if req.PageSize > 0 {
		params.Set("pageSize", strconv.FormatUint(req.PageSize, 10))
	}
	var resp *SubAffiliateData
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, subAffiliateDataEPL, http.MethodGet, "rebate/affiliate/subaffiliates", params, nil, &resp, true)
}
