package bybit

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"

	"github.com/thrasher-corp/gocryptotrader/common"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
)

// Compliance errors
var (
	errAppealIDNotSet            = errors.New("appeal ID not set")
	errInvalidAppealDecisionType = errors.New("appeal decision type must be 0 or 1")
	errAppealItemsNotSet         = errors.New("appeal items not set")
	errDocumentCodeNotSet        = errors.New("document code not set")
	errResourceIDNotSet          = errors.New("resource ID not set")
	errFileTypeNotSet            = errors.New("file type not set")
)

// GetComplianceAppealList returns a page of the master account's TM Onchain appeals of the last 180 days, newest
// first (Get Appeal List). appealType TM_Onchain or TM_Onchain_KYB returns only appeals of that type, and an empty
// one returns both; page counts from 1 and pageSize may be up to 100, and Bybit defaults them to 1 and 20
func (e *Exchange) GetComplianceAppealList(ctx context.Context, appealType string, page, pageSize uint64) (*ComplianceAppealListResponse, error) {
	params := url.Values{}
	if appealType != "" {
		params.Set("appealTypes", appealType)
	}
	if page != 0 {
		params.Set("page", strconv.FormatUint(page, 10))
	}
	if pageSize != 0 {
		params.Set("pageSize", strconv.FormatUint(pageSize, 10))
	}
	var resp *ComplianceAppealListResponse
	return resp, e.SendAuthHTTPRequest(ctx, exchange.RestSpot, http.MethodGet, "/v5/compliance/appeal/list", params, nil, &resp, getComplianceAppealListEPL)
}

// GetComplianceAppealDetail returns the materials a TM Onchain appeal needs, in the order Bybit suggests filling them
// (Get Appeal Detail)
func (e *Exchange) GetComplianceAppealDetail(ctx context.Context, appealID string) (*ComplianceAppealDetailResponse, error) {
	if appealID == "" {
		return nil, errAppealIDNotSet
	}
	params := url.Values{}
	params.Set("appealId", appealID)
	var resp *ComplianceAppealDetailResponse
	return resp, e.SendAuthHTTPRequest(ctx, exchange.RestSpot, http.MethodGet, "/v5/compliance/appeal/detail", params, nil, &resp, getComplianceAppealDetailEPL)
}

// CommitComplianceAppeal submits a pending or rejected TM Onchain appeal's materials for review; a committed appeal
// cannot be committed again until Bybit rejects its materials (Commit Appeal)
func (e *Exchange) CommitComplianceAppeal(ctx context.Context, req *CommitComplianceAppealRequest) error {
	if err := common.NilGuard(req); err != nil {
		return err
	}
	if req.AppealID == "" {
		return errAppealIDNotSet
	}
	if req.DecisionType > 1 {
		return fmt.Errorf("%w: %d", errInvalidAppealDecisionType, req.DecisionType)
	}
	if len(req.Items) == 0 {
		return errAppealItemsNotSet
	}
	items := make([]map[string]any, len(req.Items))
	for i := range req.Items {
		item := &req.Items[i]
		if item.DocumentCode == "" {
			return fmt.Errorf("item %d: %w", i, errDocumentCodeNotSet)
		}
		data := map[string]any{"documentCode": item.DocumentCode}
		if len(item.Resources) != 0 {
			resources := make([]map[string]any, len(item.Resources))
			for j := range item.Resources {
				switch {
				case item.Resources[j].ResourceID == "":
					return fmt.Errorf("item %d resource %d: %w", i, j, errResourceIDNotSet)
				case item.Resources[j].FileType == "":
					return fmt.Errorf("item %d resource %d: %w", i, j, errFileTypeNotSet)
				}
				resources[j] = map[string]any{"resourceId": item.Resources[j].ResourceID, "fileType": item.Resources[j].FileType}
			}
			data["resources"] = resources
		}
		if item.Content != "" {
			data["content"] = item.Content
		}
		if len(item.MultipleContent) != 0 {
			data["mulContent"] = item.MultipleContent
		}
		if item.DetailContent != "" {
			data["detailContent"] = item.DetailContent
		}
		items[i] = data
	}
	body := map[string]any{
		"appealId":     req.AppealID,
		"decisionType": req.DecisionType,
		"itemsData":    items,
	}
	return e.SendAuthHTTPRequest(ctx, exchange.RestSpot, http.MethodPost, "/v5/compliance/appeal/commit", nil, body, nil, commitComplianceAppealEPL)
}
