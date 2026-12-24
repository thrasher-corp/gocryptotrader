package bybit

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// complianceTestAppealID is the appeal of the fixtures, from Bybit's examples
const complianceTestAppealID = "01K599X8PGM0HYJCWFR6CSN3ZD"

func TestGetComplianceAppealList(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetComplianceAppealList(t.Context(), "TM_Onchain", 1, 20)
	require.NoError(t, err, "GetComplianceAppealList must not error")
	if mockTests && !e.HTTPRecording {
		exp := &ComplianceAppealListResponse{
			Total:    1,
			Page:     1,
			PageSize: 20,
			Cases: []ComplianceAppeal{
				{
					AppealID:    complianceTestAppealID,
					AppealType:  "TM_Onchain",
					TriggerType: "Auto-create-Initial",
					UID:         "305461592",
					TriggerUID:  "100669644",
					CreatedAt:   types.Time(time.Unix(1787053595, 0)),
					Direction:   "withdraw",
					AccountRestriction: ComplianceAccountRestriction{
						Ban:   []string{"Withdraw Ban", "Trading Ban (Allow to Close Position)"},
						Unban: []string{},
					},
					FundStatus:   "Deposit Intercepted",
					ResultStatus: "PENDING",
				},
			},
		}
		assert.Equal(t, exp, result, "GetComplianceAppealList should decode every field")
		return
	}
	assert.NotNil(t, result, "GetComplianceAppealList should return a page")
}

func TestGetComplianceAppealDetail(t *testing.T) {
	t.Parallel()
	_, err := e.GetComplianceAppealDetail(t.Context(), "")
	require.ErrorIs(t, err, errAppealIDNotSet, "GetComplianceAppealDetail must reject an empty appeal ID")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	appealID := complianceTestAppealID
	if !sendsReplayInputs(e) {
		appeals, err := e.GetComplianceAppealList(t.Context(), "", 0, 1)
		require.NoError(t, err, "GetComplianceAppealList must not error")
		if len(appeals.Cases) == 0 {
			t.Skip("the account has no appeal to look up")
		}
		appealID = appeals.Cases[0].AppealID
	}
	result, err := e.GetComplianceAppealDetail(t.Context(), appealID)
	require.NoError(t, err, "GetComplianceAppealDetail must not error")
	if mockTests && !e.HTTPRecording {
		exp := &ComplianceAppealDetailResponse{
			AppealID:   complianceTestAppealID,
			AppealType: "TM_Onchain",
			Status:     "PENDING",
			CreatedAt:  types.Time(time.Unix(1787053595, 0)),
			Documents: []ComplianceAppealDocument{
				{DocumentCode: "OnchainAttachScreenshot", StyleBox: "UPLOAD", Title: "Please upload screenshots of your withdrawal transaction"},
				{DocumentCode: "OnchainTransactionPurpose", StyleBox: "SELECT", Title: "Purpose of the transaction"},
			},
			RelatedOrders: []ComplianceAppealOrder{
				{
					OrderID:       "1951463729150617344",
					Amount:        "1500 USDT",
					BusinessType:  "WITHDRAW",
					PaymentMethod: "On-chain",
					Date:          "2026-08-28 06:26:35",
					MerchantName:  "Example Merchant",
					GoodsName:     "Example Goods",
					RequestID:     "d54a802dfc364921a68684389a2c72bd",
				},
			},
		}
		assert.Equal(t, exp, result, "GetComplianceAppealDetail should decode every field")
		return
	}
	assert.Equal(t, appealID, result.AppealID, "GetComplianceAppealDetail should return the appeal asked for")
}

func TestCommitComplianceAppeal(t *testing.T) {
	t.Parallel()
	upload := ComplianceAppealItem{DocumentCode: "OnchainAttachScreenshot", Resources: []ComplianceAppealResource{{ResourceID: "1234567890", FileType: "fiat-image"}}}
	for _, tc := range []struct {
		name string
		req  *CommitComplianceAppealRequest
		err  error
	}{
		{name: "nil", err: common.ErrNilPointer},
		{name: "no appeal ID", req: &CommitComplianceAppealRequest{}, err: errAppealIDNotSet},
		{name: "unknown decision type", req: &CommitComplianceAppealRequest{AppealID: complianceTestAppealID, DecisionType: 2, Items: []ComplianceAppealItem{upload}}, err: errInvalidAppealDecisionType},
		{name: "no items", req: &CommitComplianceAppealRequest{AppealID: complianceTestAppealID}, err: errAppealItemsNotSet},
		{name: "no document code", req: &CommitComplianceAppealRequest{AppealID: complianceTestAppealID, Items: []ComplianceAppealItem{upload, {Content: "investment"}}}, err: errDocumentCodeNotSet},
		{name: "no resource ID", req: &CommitComplianceAppealRequest{AppealID: complianceTestAppealID, Items: []ComplianceAppealItem{{DocumentCode: "OnchainAttachScreenshot", Resources: []ComplianceAppealResource{{FileType: "fiat-image"}}}}}, err: errResourceIDNotSet},
		{name: "no file type", req: &CommitComplianceAppealRequest{AppealID: complianceTestAppealID, Items: []ComplianceAppealItem{{DocumentCode: "OnchainAttachScreenshot", Resources: []ComplianceAppealResource{{ResourceID: "1234567890"}}}}}, err: errFileTypeNotSet},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIs(t, e.CommitComplianceAppeal(t.Context(), tc.req), tc.err, "CommitComplianceAppeal should return the expected error")
		})
	}

	for _, tc := range []struct {
		name string
		req  *CommitComplianceAppealRequest
	}{
		{
			name: "uploaded and text materials",
			req: &CommitComplianceAppealRequest{
				AppealID: complianceTestAppealID,
				Items: []ComplianceAppealItem{
					upload,
					{DocumentCode: "OnchainWithdrawPurpose", Content: "investment"},
					{DocumentCode: "OnchainTransactionDescription", Content: "Regular withdrawal to my personal cold wallet for long-term holding."},
				},
			},
		},
		{
			name: "selected options refused",
			req: &CommitComplianceAppealRequest{
				AppealID:     complianceTestAppealID,
				DecisionType: 1,
				Items: []ComplianceAppealItem{
					{DocumentCode: "OnchainFundSource", MultipleContent: []string{"salary", "other"}, DetailContent: "Proceeds from the sale of a car"},
				},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			requireRefusal(t, func(ex *Exchange) error { return ex.CommitComplianceAppeal(t.Context(), tc.req) })
			sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
			switch {
			case sendsReplayInputs(e):
				assert.NoError(t, e.CommitComplianceAppeal(t.Context(), tc.req), "CommitComplianceAppeal should send each item's materials and not error")
			case mockTests:
				t.Skip("a recording would save Bybit's refusal of the fixtures' appeal over the reply replay reads")
			default:
				// The fixtures' appeal is Bybit's example, expected not to be the account's, so Bybit should refuse the
				// appeal itself
				err := e.CommitComplianceAppeal(t.Context(), tc.req)
				var apiErr *APIError
				require.ErrorAs(t, err, &apiErr, "CommitComplianceAppeal must return Bybit's refusal of the example appeal")
				assert.NotErrorIs(t, err, request.ErrBadStatus, "Bybit should refuse the appeal in its reply, not with an HTTP error status")
				assert.NotContains(t, genericRefusalCodes, apiErr.Code, "Bybit should refuse the appeal rather than the request")
			}
		})
	}
}
