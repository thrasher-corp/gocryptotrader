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

// rebateParams returns the query of a rebate request, leaving out whatever req doesn't set
func rebateParams(req *AffiliateCommissionRecordRequest) (url.Values, error) {
	params := url.Values{}
	if err := common.SetTimeWindowParams(params, "startTime", req.StartTime, "endTime", req.EndTime, common.UnixMilliParam); err != nil {
		return nil, err
	}
	if req.UID != "" {
		params.Set("uid", req.UID)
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
	return params, nil
}

// GetRebateHistoryRecords retrieves a rebate history record
func (e *Exchange) GetRebateHistoryRecords(ctx context.Context, startTime, endTime time.Time, page uint64) (*RebateHistory, error) {
	params, err := rebateParams(&AffiliateCommissionRecordRequest{StartTime: startTime, EndTime: endTime, Page: page})
	if err != nil {
		return nil, err
	}
	var resp *RebateHistory
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getUserRebateHistoryEPL, http.MethodGet, "rebate/taxQuery", params, nil, &resp, true)
}

// GetRebateRecordsDetail retrieves a rebate record detail
func (e *Exchange) GetRebateRecordsDetail(ctx context.Context, startTime, endTime time.Time, page uint64) (*RebateRecordDetail, error) {
	params, err := rebateParams(&AffiliateCommissionRecordRequest{StartTime: startTime, EndTime: endTime, Page: page})
	if err != nil {
		return nil, err
	}
	var resp *RebateRecordDetail
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getRebateRecordsDetailEPL, http.MethodGet, "rebate/detail", params, nil, &resp, true)
}

// GetSelfRebateRecordsDetail retrieves self rebate records details
func (e *Exchange) GetSelfRebateRecordsDetail(ctx context.Context, startTime, endTime time.Time, page uint64) (*RebateRecordDetail, error) {
	params, err := rebateParams(&AffiliateCommissionRecordRequest{StartTime: startTime, EndTime: endTime, Page: page})
	if err != nil {
		return nil, err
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
	params, err := rebateParams(req)
	if err != nil {
		return nil, err
	}
	var resp *AffiliateCommissionRecord
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getAffiliateCommissionRecordEPL, http.MethodGet, "rebate/affiliate/commission", params, nil, &resp, true)
}

// GetAffiliateWithdrawRecord retrieves affiliate withdrawal records
func (e *Exchange) GetAffiliateWithdrawRecord(ctx context.Context, startTime, endTime time.Time, page, pageSize uint64) (*AffiliateWithdrawRecords, error) {
	params, err := rebateParams(&AffiliateCommissionRecordRequest{StartTime: startTime, EndTime: endTime, Page: page, PageSize: pageSize})
	if err != nil {
		return nil, err
	}
	var resp *AffiliateWithdrawRecords
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getAffiliateWithdrawRecordEPL, http.MethodGet, "rebate/affiliate/withdraw", params, nil, &resp, true)
}

// GetAffiliateCommissionDetailRecord retrieves an affiliate commission detail record
func (e *Exchange) GetAffiliateCommissionDetailRecord(ctx context.Context, req *AffiliateCommissionDetailRecordRequest) (*RebateAffiliateCommissionDetail, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	params, err := rebateParams(&AffiliateCommissionRecordRequest{
		StartTime: req.StartTime, EndTime: req.EndTime, UID: req.UID, InviteCode: req.InviteCode, Page: req.Page, PageSize: req.PageSize,
	})
	if err != nil {
		return nil, err
	}
	if req.Type != 0 {
		params.Set("type", strconv.FormatUint(req.Type, 10))
	}
	var resp *RebateAffiliateCommissionDetail
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getAffiliateCommissionDetailEPL, http.MethodGet, "rebate/affiliate/commission/detail", params, nil, &resp, true)
}

// GetAffiliateCampaignData retrieves an affiliate campaign data
func (e *Exchange) GetAffiliateCampaignData(ctx context.Context, startTime, endTime time.Time, page, pageSize uint64) (*AffiliateCampaignData, error) {
	params, err := rebateParams(&AffiliateCommissionRecordRequest{StartTime: startTime, EndTime: endTime, Page: page, PageSize: pageSize})
	if err != nil {
		return nil, err
	}
	var resp *AffiliateCampaignData
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, affiliateCampaignDataEPL, http.MethodGet, "rebate/affiliate/campaign", params, nil, &resp, true)
}

// GetAffiliateReferralData retrieves an affiliate referral data
func (e *Exchange) GetAffiliateReferralData(ctx context.Context, req *AffiliateReferralDataRequest) (*AffiliateReferralData, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	params, err := rebateParams((*AffiliateCommissionRecordRequest)(req))
	if err != nil {
		return nil, err
	}
	var resp *AffiliateReferralData
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, affiliateReferralDataEPL, http.MethodGet, "rebate/affiliate/referral", params, nil, &resp, true)
}

// GetSubAffiliateData retrieve a sub-affiliate data
func (e *Exchange) GetSubAffiliateData(ctx context.Context, req *SubAffiliateDataRequest) (*SubAffiliateData, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	params, err := rebateParams((*AffiliateCommissionRecordRequest)(req))
	if err != nil {
		return nil, err
	}
	var resp *SubAffiliateData
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, subAffiliateDataEPL, http.MethodGet, "rebate/affiliate/subaffiliates", params, nil, &resp, true)
}
