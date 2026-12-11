package bybit

import (
	"context"
	"net/http"
	"net/url"
	"strconv"

	"github.com/thrasher-corp/gocryptotrader/common"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
)

// GetInstitutionConnectionLimit returns how many websocket connections each of the account's dedicated hosts allows
// and holds open, for the JSON and SBE spot and derivatives streams (Get Institution Connection Limit). It needs a main
// account API key
func (e *Exchange) GetInstitutionConnectionLimit(ctx context.Context) ([]InstitutionConnectionLimitResponse, error) {
	var resp []InstitutionConnectionLimitResponse
	return resp, e.SendAuthHTTPRequest(ctx, exchange.RestSpot, http.MethodGet, "/v5/ins/connection-limit", nil, nil, &resp, getInstitutionConnectionLimitEPL)
}

// GetInstitutionWhitelistIP returns the account's dedicated institution hostnames and the IP addresses whitelisted for
// them (Get Institution Whitelist IP). It needs a main account API key
func (e *Exchange) GetInstitutionWhitelistIP(ctx context.Context) ([]InstitutionWhitelistIPResponse, error) {
	var resp []InstitutionWhitelistIPResponse
	return resp, e.SendAuthHTTPRequest(ctx, exchange.RestSpot, http.MethodGet, "/v5/ins/whitelist/ip", nil, nil, &resp, defaultEPL)
}

// GetInstitutionIPChangeLog returns changes to the IP addresses whitelisted for the account's dedicated institution
// hostnames (Get Institution IP Change Log). It needs a main account API key
func (e *Exchange) GetInstitutionIPChangeLog(ctx context.Context, req *InstitutionIPChangeLogRequest) (*InstitutionIPChangeLogResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if err := common.StartEndTimeCheckSkipZero(req.StartTime, req.EndTime); err != nil {
		return nil, err
	}
	params := url.Values{}
	if !req.StartTime.IsZero() {
		params.Set("startTime", strconv.FormatInt(req.StartTime.UnixMilli(), 10))
	}
	if !req.EndTime.IsZero() {
		params.Set("endTime", strconv.FormatInt(req.EndTime.UnixMilli(), 10))
	}
	if req.Limit > 0 {
		params.Set("limit", strconv.FormatUint(req.Limit, 10))
	}
	if req.Cursor != "" {
		params.Set("cursor", req.Cursor)
	}
	var resp *InstitutionIPChangeLogResponse
	return resp, e.SendAuthHTTPRequest(ctx, exchange.RestSpot, http.MethodGet, "/v5/ins/ip/changelog", params, nil, &resp, defaultEPL)
}
