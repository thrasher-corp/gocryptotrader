package bingx

import (
	"context"
	"io"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// testAgentPage checks a query for a page of an agent's records. Null data stands for a page without records only in the
// reply to a successful query, so a failed query and a reply that is null itself must still return an error
func testAgentPage[T any](t *testing.T, query func(ctx context.Context, ex *Exchange, page uint64) (*T, error)) {
	t.Helper()
	for _, tc := range []struct {
		name, body string
		page       uint64
		exp        *T
		err        error
	}{
		{name: "null data", body: `{"code":0,"msg":"","data":null}`, page: 1, exp: new(T)},
		{name: "null data for a later page", body: `{"code":0,"msg":"","data":null}`, page: 2, exp: new(T)},
		{name: "failed query", body: `{"code":100400,"msg":"query failed","data":null}`, page: 1, err: errAPIResponse},
		{name: "failed query for a later page", body: `{"code":100400,"msg":"query failed"}`, page: 2, err: errAPIResponse},
		{name: "null reply", body: `null`, page: 1, err: common.ErrNoResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, tc.body) })
			result, err := query(t.Context(), ex, tc.page)
			require.ErrorIsf(t, err, tc.err, "the query must return the expected error for %s", tc.name)
			assert.Equalf(t, tc.exp, result, "the query should return the expected page for %s", tc.name)
		})
	}
}

func TestGetAgentInvitedUsers(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		arg  *AgentInvitedUsersRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "missing page index", arg: &AgentInvitedUsersRequest{PageSize: 2}, err: errPageIndexRequired},
		{name: "missing page size", arg: &AgentInvitedUsersRequest{PageIndex: 1}, err: errPageSizeRequired},
		{name: "reversed time range", arg: &AgentInvitedUsersRequest{StartTime: time.UnixMilli(2000), EndTime: time.UnixMilli(1000), PageIndex: 1, PageSize: 2}, err: common.ErrStartAfterEnd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := e.GetAgentInvitedUsers(t.Context(), tc.arg)
			assert.ErrorIs(t, err, tc.err, "GetAgentInvitedUsers should reject the request")
		})
	}
	t.Run("optional parameters sent", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, http.MethodGet, r.Method, "method should be GET")
			verifyQuerySignature(t, r.URL.RawQuery)
			q := r.URL.Query()
			q.Del("timestamp")
			q.Del("signature")
			exp := url.Values{
				"startTime": {"1000"}, "endTime": {"2000"}, "lastUid": {"24828902"}, "pageIndex": {"3"}, "pageSize": {"200"},
				"recvWindow": {"5000"},
			}
			assert.Equal(t, exp, q, "every parameter should be sent")
			_, _ = io.WriteString(w, `{"code":0,"data":{"list":[],"total":0}}`)
		})
		result, err := ex.GetAgentInvitedUsers(t.Context(), &AgentInvitedUsersRequest{
			StartTime: time.UnixMilli(1000),
			EndTime:   time.UnixMilli(2000),
			LastUID:   24828902,
			PageIndex: 3,
			PageSize:  200,
		})
		require.NoError(t, err, "GetAgentInvitedUsers must not error")
		assert.Equal(t, &AgentInvitedUsersResponse{List: []AgentInvitedUser{}}, result, "GetAgentInvitedUsers should decode an empty page")
	})
	t.Run("developer portal keys", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"code":0,"timestamp":1797411174317,"data":{"list":[{"inviterSid":10000001,"uid":10000001,"inviteResult":true,"registerDateTime":1797169126000,"directInvitation":true,"deposit":false,"trade":false,"userLevel":1,"commissionRatio":10,"inviteCode":"DHNUNM6H","currentBenefit":0,"benefitRatio":0,"benefitExpiration":0,"kycResult":false,"balanceVolume":"0","ownInviteCode":"RKMQJ3"},{"inviterSid":10000002,"uid":10000002,"inviteResult":true,"registerDateTime":1797333607000,"directInvitation":false,"deposit":false,"trade":false,"userLevel":1,"commissionRatio":10,"inviteCode":"DCHSCQ","currentBenefit":0,"benefitRatio":0,"benefitExpiration":0,"kycResult":false,"balanceVolume":"0","ownInviteCode":"JC8NLT"}],"total":2,"currentAgentUid":10000001}}`)
		})
		result, err := ex.GetAgentInvitedUsers(t.Context(), &AgentInvitedUsersRequest{PageIndex: 1, PageSize: 2})
		require.NoError(t, err, "GetAgentInvitedUsers must not error for the developer portal's keys")
		exp := &AgentInvitedUsersResponse{
			List: []AgentInvitedUser{
				{UID: 10000001, OwnInviteCode: "RKMQJ3", SuperiorsUID: 10000001, InvitationCode: "DHNUNM6H", InviteResult: true, RegisterDateTime: types.Time(time.UnixMilli(1797169126000)), DirectInvitation: true, UserLevel: 1, CommissionRatio: 10},
				{UID: 10000002, OwnInviteCode: "JC8NLT", SuperiorsUID: 10000002, InvitationCode: "DCHSCQ", InviteResult: true, RegisterDateTime: types.Time(time.UnixMilli(1797333607000)), UserLevel: 1, CommissionRatio: 10},
			},
			Total:           2,
			CurrentAgentUID: 10000001,
		}
		assert.Equal(t, exp, result, "GetAgentInvitedUsers should decode the developer portal's keys")
	})
	testAgentPage(t, func(ctx context.Context, ex *Exchange, page uint64) (*AgentInvitedUsersResponse, error) {
		return ex.GetAgentInvitedUsers(ctx, &AgentInvitedUsersRequest{PageIndex: page, PageSize: 2})
	})
	t.Run("valid request", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetAgentInvitedUsers(t.Context(), &AgentInvitedUsersRequest{PageIndex: 1, PageSize: 2})
		require.NoError(t, err, "GetAgentInvitedUsers must not error")
		require.NotNil(t, result, "GetAgentInvitedUsers must return a result")
		if !mockTests {
			return
		}
		exp := &AgentInvitedUsersResponse{
			List: []AgentInvitedUser{{
				UID:              24828902,
				OwnInviteCode:    "LYA1453",
				SuperiorsUID:     2293934,
				InvitationCode:   "LYA2023",
				RegisterDateTime: types.Time(time.UnixMilli(1688992720000)),
				CommissionRatio:  3,
			}},
			Total:           1,
			CurrentAgentUID: 1115195195666423800,
		}
		assert.Equal(t, exp, result, "GetAgentInvitedUsers should decode the documented example")
	})
}

func TestAgentInvitedUserUnmarshalJSON(t *testing.T) {
	t.Parallel()
	exp := AgentInvitedUser{UID: 1, SuperiorsUID: 2, InvitationCode: "A2"}
	for _, tc := range []struct {
		name string
		raw  string
		exp  AgentInvitedUser
		err  bool
	}{
		{name: "docs-v3 invited user with a quoted UID", raw: `{"uid":"24828902","ownInviteCode":"LYA1453","superiorsUid":2293934,"InvitationCode":"LYA2023","registerDateTime":1688992720000,"directInvitation":false,"kycResult":"false","deposit":false,"trade":false,"userLevel":0,"commissionRatio":3,"currentBenefit":0,"benefitRatio":0,"benefitExpiration":0}`, exp: AgentInvitedUser{UID: 24828902, OwnInviteCode: "LYA1453", SuperiorsUID: 2293934, InvitationCode: "LYA2023", RegisterDateTime: types.Time(time.UnixMilli(1688992720000)), CommissionRatio: 3}},
		{name: "docs-v3 keys", raw: `{"uid":1,"superiorsUid":2,"InvitationCode":"A2"}`, exp: exp},
		{name: "developer portal keys", raw: `{"uid":1,"inviterSid":2,"inviteCode":"A2"}`, exp: exp},
		{name: "both keys, docs-v3's first", raw: `{"uid":1,"superiorsUid":3,"inviterSid":2,"InvitationCode":"A3","inviteCode":"A2"}`, exp: exp},
		{name: "both keys, the developer portal's first", raw: `{"uid":1,"inviterSid":2,"superiorsUid":3,"inviteCode":"A2","InvitationCode":"A3"}`, exp: exp},
		{name: "developer portal keys holding zero", raw: `{"uid":1,"superiorsUid":3,"inviterSid":0,"InvitationCode":"A3","inviteCode":""}`, exp: AgentInvitedUser{UID: 1}},
		{name: "neither key", raw: `{"uid":1,"ownInviteCode":"A1"}`, exp: AgentInvitedUser{UID: 1, OwnInviteCode: "A1"}},
		{name: "docs-v3 inviter UID beyond float64's exact integers", raw: `{"uid":1,"superiorsUid":1115195195666423800}`, exp: AgentInvitedUser{UID: 1, SuperiorsUID: 1115195195666423800}},
		{name: "developer portal inviter UID beyond float64's exact integers", raw: `{"uid":1,"inviterSid":1115195195666423800}`, exp: AgentInvitedUser{UID: 1, SuperiorsUID: 1115195195666423800}},
		{name: "invalid inviter UID", raw: `{"uid":1,"inviterSid":"x"}`, err: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var u AgentInvitedUser
			var direct AgentInvitedUser
			if tc.err {
				assert.ErrorContains(t, json.Unmarshal([]byte(tc.raw), &u), "error decoding the invited user", "Unmarshal should give the decoding error context")
				assert.ErrorContains(t, direct.UnmarshalJSON([]byte(tc.raw)), "error decoding the invited user", "UnmarshalJSON should give the decoding error context")
				return
			}
			require.NoError(t, json.Unmarshal([]byte(tc.raw), &u), "Unmarshal must not error")
			assert.Equal(t, tc.exp, u, "Unmarshal should decode either key")
			require.NoError(t, direct.UnmarshalJSON([]byte(tc.raw)), "UnmarshalJSON must not error")
			assert.Equal(t, tc.exp, direct, "UnmarshalJSON should decode either key")
			reused := AgentInvitedUser{
				UID: 9, OwnInviteCode: "B9", SuperiorsUID: 8, InvitationCode: "B8", InviteResult: true, RegisterDateTime: types.Time(time.UnixMilli(1688992720000)), DirectInvitation: true, KYCResult: true, Deposit: true,
				BalanceVolume: 7, Trade: true, UserLevel: 6, CommissionRatio: 5, CurrentBenefit: AgentBenefitFeeCashback, BenefitRatio: 4, BenefitExpiration: types.Time(time.UnixMilli(1689426920000)),
			}
			require.NoError(t, json.Unmarshal([]byte(tc.raw), &reused), "Unmarshal must not error into a value that held a user")
			assert.Equal(t, u, reused, "Unmarshal into a value that held a user should match a fresh decode")
		})
	}
}

func TestAgentUserInformationResponseUnmarshalJSON(t *testing.T) {
	t.Parallel()
	exp := AgentUserInformationResponse{UID: 1, SuperiorsUID: 2}
	for _, tc := range []struct {
		name string
		raw  string
		exp  AgentUserInformationResponse
		err  bool
	}{
		{name: "developer portal confirms an inviter with the same UID", raw: `{"uid":10000001,"existInviter":true,"inviteResult":true,"registerDateTime":1656208955000.0,"directInvitation":false,"inviterSid":10000001,"deposit":true,"kycResult":false,"trade":true,"userLevel":2,"commissionRatio":20,"currentBenefit":0,"benefitRatio":0,"benefitExpiration":0}`, exp: AgentUserInformationResponse{UID: 10000001, ExistInviter: true, InviteResult: true, RegisterDateTime: types.Time(time.UnixMilli(1656208955000)), SuperiorsUID: 10000001, Deposit: true, Trade: true, UserLevel: 2, CommissionRatio: 20}},
		{name: "docs-v3 key", raw: `{"uid":1,"superiorsUid":2}`, exp: exp},
		{name: "developer portal key", raw: `{"uid":1,"inviterSid":2}`, exp: exp},
		{name: "both keys, docs-v3's first", raw: `{"uid":1,"superiorsUid":3,"inviterSid":2}`, exp: exp},
		{name: "both keys, the developer portal's first", raw: `{"uid":1,"inviterSid":2,"superiorsUid":3}`, exp: exp},
		{name: "developer portal key holding zero", raw: `{"uid":1,"superiorsUid":3,"inviterSid":0}`, exp: AgentUserInformationResponse{UID: 1}},
		{name: "neither key", raw: `{"uid":1,"inviteResult":true}`, exp: AgentUserInformationResponse{UID: 1, InviteResult: true}},
		{name: "developer portal key equal to the user's UID", raw: `{"uid":10000001,"inviterSid":10000001}`, exp: AgentUserInformationResponse{UID: 10000001, SuperiorsUID: 10000001}},
		{name: "docs-v3 inviter UID beyond float64's exact integers", raw: `{"uid":1,"superiorsUid":1115195195666423800}`, exp: AgentUserInformationResponse{UID: 1, SuperiorsUID: 1115195195666423800}},
		{name: "developer portal inviter UID beyond float64's exact integers", raw: `{"uid":1,"inviterSid":1115195195666423800}`, exp: AgentUserInformationResponse{UID: 1, SuperiorsUID: 1115195195666423800}},
		{name: "invalid inviter UID", raw: `{"uid":1,"inviterSid":"x"}`, err: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var r AgentUserInformationResponse
			var direct AgentUserInformationResponse
			if tc.err {
				assert.ErrorContains(t, json.Unmarshal([]byte(tc.raw), &r), "error decoding the invited user's information", "Unmarshal should give the decoding error context")
				assert.ErrorContains(t, direct.UnmarshalJSON([]byte(tc.raw)), "error decoding the invited user's information", "UnmarshalJSON should give the decoding error context")
				return
			}
			require.NoError(t, json.Unmarshal([]byte(tc.raw), &r), "Unmarshal must not error")
			assert.Equal(t, tc.exp, r, "Unmarshal should decode either key")
			require.NoError(t, direct.UnmarshalJSON([]byte(tc.raw)), "UnmarshalJSON must not error")
			assert.Equal(t, tc.exp, direct, "UnmarshalJSON should decode either key")
			reused := AgentUserInformationResponse{
				UID: 9, ExistInviter: true, InviteResult: true, RegisterDateTime: types.Time(time.UnixMilli(1688992720000)), DirectInvitation: true, SuperiorsUID: 8, Deposit: true, KYCResult: true,
				BalanceVolume: 7, Trade: true, UserLevel: 3, CommissionRatio: 5, CurrentBenefit: AgentBenefitFeeCashback, BenefitRatio: 4, BenefitExpiration: types.Time(time.UnixMilli(1689426920000)),
			}
			require.NoError(t, json.Unmarshal([]byte(tc.raw), &reused), "Unmarshal must not error into a value that held information")
			assert.Equal(t, r, reused, "Unmarshal into a value that held information should match a fresh decode")
		})
	}
}

func TestGetAgentDailyCommissionDetails(t *testing.T) {
	t.Parallel()
	start, end := time.UnixMilli(1688992720000), time.UnixMilli(1689426920000)
	for _, tc := range []struct {
		name string
		arg  *AgentDailyCommissionDetailsRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "missing start time", arg: &AgentDailyCommissionDetailsRequest{EndTime: end, PageIndex: 1, PageSize: 2}, err: common.ErrDateUnset},
		{name: "missing end time", arg: &AgentDailyCommissionDetailsRequest{StartTime: start, PageIndex: 1, PageSize: 2}, err: common.ErrDateUnset},
		{name: "reversed time range", arg: &AgentDailyCommissionDetailsRequest{StartTime: end, EndTime: start, PageIndex: 1, PageSize: 2}, err: common.ErrStartAfterEnd},
		{name: "missing page index", arg: &AgentDailyCommissionDetailsRequest{StartTime: start, EndTime: end, PageSize: 2}, err: errPageIndexRequired},
		{name: "missing page size", arg: &AgentDailyCommissionDetailsRequest{StartTime: start, EndTime: end, PageIndex: 1}, err: errPageSizeRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := e.GetAgentDailyCommissionDetails(t.Context(), tc.arg)
			assert.ErrorIs(t, err, tc.err, "GetAgentDailyCommissionDetails should reject the request")
		})
	}
	testAgentPage(t, func(ctx context.Context, ex *Exchange, page uint64) (*AgentDailyCommissionDetailsResponse, error) {
		return ex.GetAgentDailyCommissionDetails(ctx, &AgentDailyCommissionDetailsRequest{StartTime: start, EndTime: end, PageIndex: page, PageSize: 2})
	})
	t.Run("valid request", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetAgentDailyCommissionDetails(t.Context(), &AgentDailyCommissionDetailsRequest{
			UID:            24391361,
			InvitationCode: "LYA2025",
			BusinessType:   AgentBusinessTypeTraditionalFinance,
			DistanceType:   AgentInvitationTypeDirect,
			StartTime:      start,
			EndTime:        end,
			PageIndex:      1,
			PageSize:       2,
		})
		require.NoError(t, err, "GetAgentDailyCommissionDetails must not error")
		require.NotNil(t, result, "GetAgentDailyCommissionDetails must return a result")
		if !mockTests {
			return
		}
		exp := &AgentDailyCommissionDetailsResponse{
			List: []AgentDailyCommission{{
				UID:                  24391361,
				CommissionTime:       types.Time(time.UnixMilli(1689350400000)),
				TradingVolume:        6660.05,
				Commission:           2.37932209,
				ExpectedTradingFees:  10,
				OffsetTradingFees:    2,
				CollectedTradingFees: 8,
				RebateRatio:          0.2,
				TradingRebate:        1.6,
			}},
			Total:           43,
			CurrentAgentUID: 1115195195666423800,
		}
		assert.Equal(t, exp, result, "GetAgentDailyCommissionDetails should decode the documented example")
	})
}

func TestGetAgentUserInformation(t *testing.T) {
	t.Parallel()
	t.Run("missing UID", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetAgentUserInformation(t.Context(), 0)
		assert.ErrorIs(t, err, errUIDRequired, "GetAgentUserInformation should reject a missing UID")
	})
	t.Run("developer portal keys", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"code":0,"msg":"SUCCESS","timestamp":1689579799063,"data":{"uid":10000001,"existInviter":true,"inviteResult":true,"registerDateTime":1656208955000,"directInvitation":false,"inviterSid":10000002,"deposit":true,"kycResult":false,"trade":true,"userLevel":2,"commissionRatio":20,"currentBenefit":0,"benefitRatio":0,"benefitExpiration":0}}`)
		})
		result, err := ex.GetAgentUserInformation(t.Context(), 10000001)
		require.NoError(t, err, "GetAgentUserInformation must not error for the developer portal's keys")
		exp := &AgentUserInformationResponse{
			UID:              10000001,
			ExistInviter:     true,
			InviteResult:     true,
			RegisterDateTime: types.Time(time.UnixMilli(1656208955000)),
			SuperiorsUID:     10000002,
			Deposit:          true,
			Trade:            true,
			UserLevel:        2,
			CommissionRatio:  20,
		}
		assert.Equal(t, exp, result, "GetAgentUserInformation should decode the developer portal's keys")
	})
	t.Run("valid request", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetAgentUserInformation(t.Context(), 1645382)
		require.NoError(t, err, "GetAgentUserInformation must not error")
		require.NotNil(t, result, "GetAgentUserInformation must return a result")
		if !mockTests {
			return
		}
		exp := &AgentUserInformationResponse{
			UID:              2489544,
			ExistInviter:     true,
			InviteResult:     true,
			RegisterDateTime: types.Time(time.UnixMilli(1656208955000)),
			SuperiorsUID:     2293934,
			Deposit:          true,
			Trade:            true,
			UserLevel:        2,
			CommissionRatio:  20,
		}
		assert.Equal(t, exp, result, "GetAgentUserInformation should decode the documented example")
	})
}

func TestGetAgentInvitedUserDepositDetails(t *testing.T) {
	t.Parallel()
	start, end := time.UnixMilli(1699183026000), time.UnixMilli(1699269426000)
	valid := AgentInvitedUserDepositDetailsRequest{
		UID:          1645382,
		BusinessType: AgentDepositBusinessTypeCryptoDeposit,
		StartTime:    start,
		EndTime:      end,
		PageIndex:    1,
		PageSize:     10,
	}
	for _, tc := range []struct {
		name   string
		modify func(*AgentInvitedUserDepositDetailsRequest)
		err    error
	}{
		{name: "missing UID", modify: func(r *AgentInvitedUserDepositDetailsRequest) { r.UID = 0 }, err: errUIDRequired},
		{name: "missing business type", modify: func(r *AgentInvitedUserDepositDetailsRequest) { r.BusinessType = 0 }, err: errAgentDepositBusinessTypeRequired},
		{name: "missing start time", modify: func(r *AgentInvitedUserDepositDetailsRequest) { r.StartTime = time.Time{} }, err: common.ErrDateUnset},
		{name: "missing end time", modify: func(r *AgentInvitedUserDepositDetailsRequest) { r.EndTime = time.Time{} }, err: common.ErrDateUnset},
		{name: "reversed time range", modify: func(r *AgentInvitedUserDepositDetailsRequest) { r.StartTime, r.EndTime = end, start }, err: common.ErrStartAfterEnd},
		{name: "missing page index", modify: func(r *AgentInvitedUserDepositDetailsRequest) { r.PageIndex = 0 }, err: errPageIndexRequired},
		{name: "missing page size", modify: func(r *AgentInvitedUserDepositDetailsRequest) { r.PageSize = 0 }, err: errPageSizeRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			arg := valid
			tc.modify(&arg)
			_, err := e.GetAgentInvitedUserDepositDetails(t.Context(), &arg)
			assert.ErrorIs(t, err, tc.err, "GetAgentInvitedUserDepositDetails should reject the request")
		})
	}
	t.Run("nil request", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetAgentInvitedUserDepositDetails(t.Context(), nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "GetAgentInvitedUserDepositDetails should reject a nil request")
	})
	testAgentPage(t, func(ctx context.Context, ex *Exchange, page uint64) (*AgentInvitedUserDepositDetailsResponse, error) {
		req := valid
		req.PageIndex = page
		return ex.GetAgentInvitedUserDepositDetails(ctx, &req)
	})
	t.Run("valid request", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		arg := valid
		result, err := e.GetAgentInvitedUserDepositDetails(t.Context(), &arg)
		require.NoError(t, err, "GetAgentInvitedUserDepositDetails must not error")
		require.NotNil(t, result, "GetAgentInvitedUserDepositDetails must return a result")
		if !mockTests {
			return
		}
		exp := &AgentInvitedUserDepositDetailsResponse{
			List: []AgentInvitedUserDeposit{{
				UID:                  2489544,
				InviteResult:         true,
				DirectInvitation:     true,
				BusinessType:         AgentDepositBusinessTypeCryptoDeposit,
				BusinessTime:         types.Time(time.UnixMilli(1673674073000)),
				AssetType:            30,
				AssetTypeName:        "Deposit",
				CurrencyName:         currency.USDT,
				CurrencyAmountVolume: 1000,
			}},
			Total: 1,
		}
		assert.Equal(t, exp, result, "GetAgentInvitedUserDepositDetails should decode the documented example")
	})
}

func TestGetAgentAPITransactionCommission(t *testing.T) {
	t.Parallel()
	start, end := time.UnixMilli(1699183026000), time.UnixMilli(1699269426000)
	valid := AgentAPITransactionCommissionRequest{
		UID:                    1645382,
		CommissionBusinessType: AgentCommissionBusinessTypePerpetualFutures,
		StartTime:              start,
		EndTime:                end,
		PageIndex:              1,
		PageSize:               10,
	}
	for _, tc := range []struct {
		name   string
		modify func(*AgentAPITransactionCommissionRequest)
		err    error
	}{
		{name: "missing commission business type", modify: func(r *AgentAPITransactionCommissionRequest) { r.CommissionBusinessType = 0 }, err: errAgentCommissionBusinessTypeRequired},
		{name: "missing start time", modify: func(r *AgentAPITransactionCommissionRequest) { r.StartTime = time.Time{} }, err: common.ErrDateUnset},
		{name: "missing end time", modify: func(r *AgentAPITransactionCommissionRequest) { r.EndTime = time.Time{} }, err: common.ErrDateUnset},
		{name: "reversed time range", modify: func(r *AgentAPITransactionCommissionRequest) { r.StartTime, r.EndTime = end, start }, err: common.ErrStartAfterEnd},
		{name: "missing page index", modify: func(r *AgentAPITransactionCommissionRequest) { r.PageIndex = 0 }, err: errPageIndexRequired},
		{name: "missing page size", modify: func(r *AgentAPITransactionCommissionRequest) { r.PageSize = 0 }, err: errPageSizeRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			arg := valid
			tc.modify(&arg)
			_, err := e.GetAgentAPITransactionCommission(t.Context(), &arg)
			assert.ErrorIs(t, err, tc.err, "GetAgentAPITransactionCommission should reject the request")
		})
	}
	t.Run("nil request", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetAgentAPITransactionCommission(t.Context(), nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "GetAgentAPITransactionCommission should reject a nil request")
	})
	testAgentPage(t, func(ctx context.Context, ex *Exchange, page uint64) (*AgentAPITransactionCommissionResponse, error) {
		req := valid
		req.PageIndex = page
		return ex.GetAgentAPITransactionCommission(ctx, &req)
	})
	t.Run("valid request", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		arg := valid
		result, err := e.GetAgentAPITransactionCommission(t.Context(), &arg)
		require.NoError(t, err, "GetAgentAPITransactionCommission must not error")
		require.NotNil(t, result, "GetAgentAPITransactionCommission must return a result")
		if !mockTests {
			return
		}
		exp := &AgentAPITransactionCommissionResponse{
			List: []AgentAPITransactionCommission{{
				UID:                    25053735,
				CommissionTime:         types.Time(time.UnixMilli(1700759104737)),
				TradeVolume:            10.234,
				CommissionVolume:       0.02663866,
				CommissionBusinessType: AgentCommissionBusinessTypePerpetualFutures,
			}},
			Total: 3,
		}
		assert.Equal(t, exp, result, "GetAgentAPITransactionCommission should decode the documented example")
	})
}

func TestGetAgentPartnerInformation(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		arg  *AgentPartnerInformationRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "reversed time range", arg: &AgentPartnerInformationRequest{StartTime: time.UnixMilli(2000), EndTime: time.UnixMilli(1000)}, err: common.ErrStartAfterEnd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := e.GetAgentPartnerInformation(t.Context(), tc.arg)
			assert.ErrorIs(t, err, tc.err, "GetAgentPartnerInformation should reject the request")
		})
	}
	t.Run("valid request", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetAgentPartnerInformation(t.Context(), &AgentPartnerInformationRequest{
			UID:       25414560,
			StartTime: time.UnixMilli(1699183026000),
			EndTime:   time.UnixMilli(1699269426000),
			PageIndex: 1,
			PageSize:  100,
		})
		require.NoError(t, err, "GetAgentPartnerInformation must not error")
		require.NotNil(t, result, "GetAgentPartnerInformation must return a result")
		if !mockTests {
			return
		}
		exp := &AgentPartnerInformationResponse{
			List: []AgentPartner{{
				UID:                 25414560,
				Email:               "jo***@gmail.com",
				Phone:               "*******7294",
				ReferralType:        AgentInvitationTypeDirect,
				Remarks:             "123",
				ReferrerUID:         24186664,
				Language:            "en",
				BranchDeposits:      24534.446799999998,
				BranchTrading:       4,
				BranchTradingVolume: 98434310.99579316,
				CommissionRatio:     0.04,
			}},
			Total: 1,
		}
		assert.Equal(t, exp, result, "GetAgentPartnerInformation should decode the documented example")
	})
}

func TestGetAgentReferralCodeCommission(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		arg  *AgentReferralCodeCommissionRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "reversed time range", arg: &AgentReferralCodeCommissionRequest{StartTime: time.UnixMilli(2000), EndTime: time.UnixMilli(1000)}, err: common.ErrStartAfterEnd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := e.GetAgentReferralCodeCommission(t.Context(), tc.arg)
			assert.ErrorIs(t, err, tc.err, "GetAgentReferralCodeCommission should reject the request")
		})
	}
	t.Run("valid request", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetAgentReferralCodeCommission(t.Context(), &AgentReferralCodeCommissionRequest{
			ReferralCode:     "LYA2025",
			DirectInvitation: true,
			StartTime:        time.UnixMilli(1699183026000),
			EndTime:          time.UnixMilli(1699269426000),
			PageIndex:        1,
			PageSize:         100,
		})
		require.NoError(t, err, "GetAgentReferralCodeCommission must not error")
		require.NotNil(t, result, "GetAgentReferralCodeCommission must return a result")
		if !mockTests {
			return
		}
		exp := &AgentReferralCodeCommissionResponse{
			List: []AgentReferralCodeCommission{{
				ReferralCode:       "LYA2025",
				CommissionRatio:    50,
				FriendEarn:         45,
				SwapFeeDiscount:    30,
				ReferralNumber:     8,
				Deposited:          3,
				Traded:             6,
				TradingVolume:      24534.446799999998,
				Fee:                120.492,
				OffsetTradingFees:  120.492,
				PayableTradingFees: 120.492,
				Commission:         10.04,
			}},
		}
		assert.Equal(t, exp, result, "GetAgentReferralCodeCommission should decode the documented example")
	})
	t.Run("amounts over a thousand", func(t *testing.T) {
		t.Parallel()
		ex, _ := wrapperTestServer(t, map[string][]string{
			"GET /openApi/agent/v1/commissionDataList/referralCode": {`{"code":0,"timestamp":1797411730986,"data":{"list":[{"referralCode":"KPYVLGD2","commissionRatio":"50.00000000000000000000","friendEarn":"0.0000","swapFeeDiscount":"0.0000","referralNum":"3","deposited":"0","traded":"0","tradingVolume":"4,103,269.16","fee":"3,648.97741863","offsetTradingFees":"1,000","payableTradingFees":"2,648.97741863","commission":"1,324.48870931"}]}}`},
		})
		result, err := ex.GetAgentReferralCodeCommission(t.Context(), &AgentReferralCodeCommissionRequest{ReferralCode: "KPYVLGD2", DirectInvitation: true})
		require.NoError(t, err, "GetAgentReferralCodeCommission must not error")
		assert.Equal(t, &AgentReferralCodeCommissionResponse{
			List: []AgentReferralCodeCommission{{
				ReferralCode:       "KPYVLGD2",
				CommissionRatio:    50,
				ReferralNumber:     3,
				TradingVolume:      4103269.16,
				Fee:                3648.97741863,
				OffsetTradingFees:  1000,
				PayableTradingFees: 2648.97741863,
				Commission:         1324.48870931,
			}},
		}, result, "GetAgentReferralCodeCommission should decode amounts with commas between their thousands")
	})
}

func TestGetAgentSuperiorVerification(t *testing.T) {
	t.Parallel()
	t.Run("missing UID", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetAgentSuperiorVerification(t.Context(), 0)
		assert.ErrorIs(t, err, errUIDRequired, "GetAgentSuperiorVerification should reject a missing UID")
	})
	t.Run("valid request", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetAgentSuperiorVerification(t.Context(), 1645382)
		require.NoError(t, err, "GetAgentSuperiorVerification must not error")
		require.NotNil(t, result, "GetAgentSuperiorVerification must return a result")
		if !mockTests {
			return
		}
		assert.Equal(t, &AgentSuperiorVerificationResponse{InviteResult: true}, result, "GetAgentSuperiorVerification should decode the documented example")
	})
}

func TestGetAgentChannelCommissionDetails(t *testing.T) {
	t.Parallel()
	start, end := time.UnixMilli(1791820800000), time.UnixMilli(1792425600000)
	for _, tc := range []struct {
		name string
		arg  *AgentChannelCommissionDetailsRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "missing start time", arg: &AgentChannelCommissionDetailsRequest{EndTime: end, PageIndex: 1, PageSize: 20}, err: common.ErrDateUnset},
		{name: "missing end time", arg: &AgentChannelCommissionDetailsRequest{StartTime: start, PageIndex: 1, PageSize: 20}, err: common.ErrDateUnset},
		{name: "reversed time range", arg: &AgentChannelCommissionDetailsRequest{StartTime: end, EndTime: start, PageIndex: 1, PageSize: 20}, err: common.ErrStartAfterEnd},
		{name: "missing page index", arg: &AgentChannelCommissionDetailsRequest{StartTime: start, EndTime: end, PageSize: 20}, err: errPageIndexRequired},
		{name: "missing page size", arg: &AgentChannelCommissionDetailsRequest{StartTime: start, EndTime: end, PageIndex: 1}, err: errPageSizeRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := e.GetAgentChannelCommissionDetails(t.Context(), tc.arg)
			assert.ErrorIs(t, err, tc.err, "GetAgentChannelCommissionDetails should reject the request")
		})
	}
	t.Run("valid request", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetAgentChannelCommissionDetails(t.Context(), &AgentChannelCommissionDetailsRequest{
			UID:          24391361,
			BusinessType: AgentBusinessTypePerpetualFutures,
			AssetType:    AgentAssetTypeCrypto,
			StartTime:    start,
			EndTime:      end,
			PageIndex:    1,
			PageSize:     20,
		})
		require.NoError(t, err, "GetAgentChannelCommissionDetails must not error")
		require.NotNil(t, result, "GetAgentChannelCommissionDetails must return a result")
		if !mockTests {
			return
		}
		exp := &AgentChannelCommissionDetailsResponse{
			List: []AgentChannelCommission{{
				UID:                   24391361,
				TradingVolume:         10000,
				ExpectedTradingFees:   10,
				OffsetTradingFees:     2,
				CollectedTradingFees:  8,
				Commission:            1.6,
				PartnerCommissionRate: 0.2,
			}},
			Total:           1,
			CurrentAgentUID: 12345678,
		}
		assert.Equal(t, exp, result, "GetAgentChannelCommissionDetails should decode the documented example")
	})
}

func TestAgentPageParams(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                string
		pageIndex, pageSize uint64
		err                 error
		exp                 url.Values
	}{
		{name: "missing page index", pageSize: 10, err: errPageIndexRequired},
		{name: "missing page size", pageIndex: 1, err: errPageSizeRequired},
		{name: "both set", pageIndex: 2, pageSize: 10, exp: url.Values{"pageIndex": {"2"}, "pageSize": {"10"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params := url.Values{}
			err := agentPageParams(params, tc.pageIndex, tc.pageSize)
			if tc.err != nil {
				assert.ErrorIs(t, err, tc.err, "agentPageParams should return the expected error")
				assert.Empty(t, params, "agentPageParams should set nothing when it errors")
				return
			}
			require.NoError(t, err, "agentPageParams must not error")
			assert.Equal(t, tc.exp, params, "agentPageParams should set both page parameters")
		})
	}
}

func TestAgentRequiredTimeRange(t *testing.T) {
	t.Parallel()
	start, end := time.UnixMilli(1000), time.UnixMilli(2000)
	for _, tc := range []struct {
		name       string
		start, end time.Time
		err        error
		exp        url.Values
	}{
		{name: "missing start time", end: end, err: common.ErrDateUnset},
		{name: "missing end time", start: start, err: common.ErrDateUnset},
		{name: "reversed", start: end, end: start, err: common.ErrStartAfterEnd},
		{name: "both set", start: start, end: end, exp: url.Values{"startTime": {"1000"}, "endTime": {"2000"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params := url.Values{}
			err := agentRequiredTimeRange(params, tc.start, tc.end)
			if tc.err != nil {
				assert.ErrorIs(t, err, tc.err, "agentRequiredTimeRange should return the expected error")
				assert.Empty(t, params, "agentRequiredTimeRange should set nothing when it errors")
				return
			}
			require.NoError(t, err, "agentRequiredTimeRange must not error")
			assert.Equal(t, tc.exp, params, "agentRequiredTimeRange should set both bounds in milliseconds")
		})
	}
}
