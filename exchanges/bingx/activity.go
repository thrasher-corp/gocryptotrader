package bingx

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/thrasher-corp/gocryptotrader/common"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
)

// GetActivityList returns a page of the activities the account can see, from Query Activity List
func (e *Exchange) GetActivityList(ctx context.Context, arg *ActivityListRequest) (*ActivityListResponse, error) {
	if err := common.NilGuard(arg); err != nil {
		return nil, err
	}
	var resp *ActivityListResponse
	return resp, e.SendAuthHTTPRequest(ctx, exchange.RestSpot, http.MethodGet, "/openApi/activity/v1/getActivityList", arg.Params(), activityListRate, &resp)
}

// GetPublicActivityList returns a page of the public activities, from Query Public Activity List
func (e *Exchange) GetPublicActivityList(ctx context.Context, arg *ActivityListRequest) (*ActivityListResponse, error) {
	if err := common.NilGuard(arg); err != nil {
		return nil, err
	}
	var resp *ActivityListResponse
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, common.EncodeURLValues("/openApi/activity/v1/getPublicActivityList", arg.Params()), publicActivityListRate, &resp)
}

// Params returns the query parameters of the activity list queries
func (r *ActivityListRequest) Params() url.Values {
	params := url.Values{}
	if r == nil {
		return params
	}
	if r.ActivityName != "" {
		params.Set("activityName", r.ActivityName)
	}
	if r.Status > 0 {
		params.Set("status", strconv.FormatUint(uint64(r.Status), 10))
	}
	if r.TagURLKey != "" {
		params.Set("tagUrlKey", r.TagURLKey)
	}
	if r.PageIndex > 0 {
		params.Set("pageIndex", strconv.FormatUint(r.PageIndex, 10))
	}
	if r.PageSize > 0 {
		params.Set("pageSize", strconv.FormatUint(r.PageSize, 10))
	}
	return params
}
