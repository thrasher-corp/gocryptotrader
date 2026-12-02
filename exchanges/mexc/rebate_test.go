package mexc

import (
	"net/http"
	"net/url"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
)

func TestGetRebateHistoryRecords(t *testing.T) {
	t.Parallel()
	startTime, endTime := recentWindow()
	_, err := e.GetRebateHistoryRecords(t.Context(), endTime, startTime, 100)
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetRebateHistoryRecords(t.Context(), startTime, endTime, 100)
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetRebateRecordsDetail(t *testing.T) {
	t.Parallel()
	startTime, endTime := recentWindow()
	_, err := e.GetRebateRecordsDetail(t.Context(), endTime, startTime, 1000)
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetRebateRecordsDetail(t.Context(), startTime, endTime, 1000)
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetSelfRebateRecordsDetail(t *testing.T) {
	t.Parallel()
	startTime, endTime := recentWindow()
	_, err := e.GetSelfRebateRecordsDetail(t.Context(), endTime, startTime, 10)
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetSelfRebateRecordsDetail(t.Context(), startTime, endTime, 10)
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetReferCode(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetReferCode(t.Context())
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetAffiliateCommissionRecord(t *testing.T) {
	t.Parallel()
	t.Run("nil request is refused", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetAffiliateCommissionRecord(t.Context(), nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "GetAffiliateCommissionRecord should refuse a nil request")
	})
	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			req  *AffiliateCommissionRecordRequest
			want url.Values
		}{
			{
				name: "every field",
				req:  &AffiliateCommissionRecordRequest{StartTime: requestFieldsStart, EndTime: requestFieldsEnd, InviteCode: "inv1", Page: 2, PageSize: 20},
				want: url.Values{"startTime": {"1793491200123"}, "endTime": {"1793577600456"}, "inviteCode": {"inv1"}, "page": {"2"}, "pageSize": {"20"}},
			},
			{
				name: "every field but the window",
				req:  &AffiliateCommissionRecordRequest{InviteCode: "inv1", Page: 2, PageSize: 20},
				want: url.Values{"inviteCode": {"inv1"}, "page": {"2"}, "pageSize": {"20"}},
			},
			{
				name: "a start without an end",
				req:  &AffiliateCommissionRecordRequest{StartTime: requestFieldsStart},
				want: url.Values{"startTime": {"1793491200123"}},
			},
			{
				name: "an end without a start",
				req:  &AffiliateCommissionRecordRequest{EndTime: requestFieldsEnd},
				want: url.Values{"endTime": {"1793577600456"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `{}`, func(ex *Exchange) error {
					_, err := ex.GetAffiliateCommissionRecord(t.Context(), tc.req)
					return err
				}, http.MethodGet, "/api/v3/rebate/affiliate/commission", tc.want)
			})
		}
	})

	// Decodes MEXC's documented affiliate commission example, whose firstDepositTime is a date or null rather than
	// a timestamp
	t.Run("documented example decodes", func(t *testing.T) {
		t.Parallel()
		var resp AffiliateCommissionRecord
		require.NoError(t, json.Unmarshal([]byte(`{"success":true,"code":0,"message":null,"data":{"pageSize":10,"totalCount":2,"totalPage":1,"currentPage":1,`+
			`"usdtAmount":null,"totalCommissionUsdtAmount":null,"totalTradeUsdtAmount":null,"finished":null,"resultList":[`+
			`{"uid":"27121050","account":"","inviteCode":"mexc-12345","inviteTime":1637145911,"spot":"0.00000000","etf":"0.21131086",`+
			`"futures":"0.74546367","total":"0.95677453","deposit":null,"firstDepositTime":null},`+
			`{"uid":"52813530","account":"","inviteCode":"mexc-12345","inviteTime":1637145478,"spot":"1.25023599","etf":"0.00000000",`+
			`"futures":"0.00000000","total":"1.25023599","deposit":"26000.00000000","firstDepositTime":"2021-11-19"}]}}`), &resp), "the documented example must decode")
		require.Len(t, resp.Data.ResultList, 2, "both records must be decoded")
		assert.Empty(t, resp.Data.ResultList[0].FirstDepositTime, "a null first deposit date should be empty")
		assert.Equal(t, "2021-11-19", resp.Data.ResultList[1].FirstDepositTime, "the first deposit date should be decoded")
	})

	startTime, endTime := recentWindow()
	_, err := e.GetAffiliateCommissionRecord(t.Context(), &AffiliateCommissionRecordRequest{StartTime: endTime, EndTime: startTime, InviteCode: "abcdef", Page: 1, PageSize: 100})
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetAffiliateCommissionRecord(t.Context(), &AffiliateCommissionRecordRequest{StartTime: startTime, EndTime: endTime, InviteCode: "abcdef", Page: 1, PageSize: 100})
		require.NoError(t, err, "GetAffiliateCommissionRecord must not error")
		assert.NotNil(t, result, "GetAffiliateCommissionRecord should return a result")
	})
}

func TestGetAffiliateWithdrawRecord(t *testing.T) {
	t.Parallel()
	startTime, endTime := recentWindow()
	_, err := e.GetAffiliateWithdrawRecord(t.Context(), endTime, startTime, 0, 10)
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetAffiliateWithdrawRecord(t.Context(), startTime, endTime, 1, 10)
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetAffiliateCommissionDetailRecord(t *testing.T) {
	t.Parallel()
	t.Run("nil request is refused", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetAffiliateCommissionDetailRecord(t.Context(), nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "GetAffiliateCommissionDetailRecord should refuse a nil request")
	})
	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			req  *AffiliateCommissionDetailRecordRequest
			want url.Values
		}{
			{
				name: "every field",
				req:  &AffiliateCommissionDetailRecordRequest{StartTime: requestFieldsStart, EndTime: requestFieldsEnd, InviteCode: "inv1", CommissionType: "2", Page: 3, PageSize: 20},
				want: url.Values{"startTime": {"1793491200123"}, "endTime": {"1793577600456"}, "inviteCode": {"inv1"}, "type": {"2"}, "page": {"3"}, "pageSize": {"20"}},
			},
			{
				name: "every field but the window",
				req:  &AffiliateCommissionDetailRecordRequest{InviteCode: "inv1", CommissionType: "2", Page: 3, PageSize: 20},
				want: url.Values{"inviteCode": {"inv1"}, "type": {"2"}, "page": {"3"}, "pageSize": {"20"}},
			},
			{
				name: "a start without an end",
				req:  &AffiliateCommissionDetailRecordRequest{StartTime: requestFieldsStart},
				want: url.Values{"startTime": {"1793491200123"}},
			},
			{
				name: "an end without a start",
				req:  &AffiliateCommissionDetailRecordRequest{EndTime: requestFieldsEnd},
				want: url.Values{"endTime": {"1793577600456"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `{}`, func(ex *Exchange) error {
					_, err := ex.GetAffiliateCommissionDetailRecord(t.Context(), tc.req)
					return err
				}, http.MethodGet, "/api/v3/rebate/affiliate/commission/detail", tc.want)
			})
		}
	})

	// Decodes the message, which is null on success, into a string.
	t.Run("null message decodes", func(t *testing.T) {
		t.Parallel()
		var d RebateAffiliateCommissionDetail
		require.NoError(t, json.Unmarshal([]byte(`{"success":true,"code":0,"message":null}`), &d), "Unmarshal must not error")
		assert.Empty(t, d.Message, "a null message should decode to an empty string")
	})

	startTime, endTime := recentWindow()
	_, err := e.GetAffiliateCommissionDetailRecord(t.Context(), &AffiliateCommissionDetailRecordRequest{StartTime: endTime, EndTime: startTime, CommissionType: "1", PageSize: 10})
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetAffiliateCommissionDetailRecord(t.Context(), &AffiliateCommissionDetailRecordRequest{StartTime: startTime, EndTime: endTime, CommissionType: "1", PageSize: 10})
		require.NoError(t, err, "GetAffiliateCommissionDetailRecord must not error")
		assert.NotNil(t, result, "GetAffiliateCommissionDetailRecord should return a result")
	})
}

func TestGetAffiliateCampaignData(t *testing.T) {
	t.Parallel()
	// Decodes clickTime as the click count MEXC documents it to be
	t.Run("click count decodes", func(t *testing.T) {
		t.Parallel()
		var c CampaignData
		require.NoError(t, json.Unmarshal([]byte(`{"campaign":"11kd","clickTime":7,"createTime":1695125287000}`), &c), "Unmarshal must not error")
		assert.Equal(t, uint64(7), c.ClickCount, "ClickCount should carry the clickTime count")
	})

	// Decodes the message, which is null on success, into a string.
	t.Run("null message decodes", func(t *testing.T) {
		t.Parallel()
		var d AffiliateCampaignData
		require.NoError(t, json.Unmarshal([]byte(`{"success":true,"code":0,"message":null}`), &d), "Unmarshal must not error")
		assert.Empty(t, d.Message, "a null message should decode to an empty string")
	})

	startTime, endTime := recentWindow()
	_, err := e.GetAffiliateCampaignData(t.Context(), endTime, startTime, 0, 10)
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetAffiliateCampaignData(t.Context(), startTime, endTime, 0, 10)
		require.NoError(t, err, "GetAffiliateCampaignData must not error")
		assert.NotNil(t, result, "GetAffiliateCampaignData should return a result")
	})
}

func TestGetAffiliateReferralData(t *testing.T) {
	t.Parallel()
	t.Run("nil request is refused", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetAffiliateReferralData(t.Context(), nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "GetAffiliateReferralData should refuse a nil request")
	})
	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			req  *AffiliateReferralDataRequest
			want url.Values
		}{
			{
				name: "every field",
				req:  &AffiliateReferralDataRequest{StartTime: requestFieldsStart, EndTime: requestFieldsEnd, UID: "uid1", InviteCode: "inv1", Page: 2, PageSize: 20},
				want: url.Values{"startTime": {"1793491200123"}, "endTime": {"1793577600456"}, "uid": {"uid1"}, "inviteCode": {"inv1"}, "page": {"2"}, "pageSize": {"20"}},
			},
			{
				name: "every field but the window",
				req:  &AffiliateReferralDataRequest{UID: "uid1", InviteCode: "inv1", Page: 2, PageSize: 20},
				want: url.Values{"uid": {"uid1"}, "inviteCode": {"inv1"}, "page": {"2"}, "pageSize": {"20"}},
			},
			{
				name: "a start without an end",
				req:  &AffiliateReferralDataRequest{StartTime: requestFieldsStart},
				want: url.Values{"startTime": {"1793491200123"}},
			},
			{
				name: "an end without a start",
				req:  &AffiliateReferralDataRequest{EndTime: requestFieldsEnd},
				want: url.Values{"endTime": {"1793577600456"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `{}`, func(ex *Exchange) error {
					_, err := ex.GetAffiliateReferralData(t.Context(), tc.req)
					return err
				}, http.MethodGet, "/api/v3/rebate/affiliate/referral", tc.want)
			})
		}
	})

	// Decodes the message, which is null on success, into a string.
	t.Run("null message decodes", func(t *testing.T) {
		t.Parallel()
		var d AffiliateReferralData
		require.NoError(t, json.Unmarshal([]byte(`{"success":true,"code":0,"message":null}`), &d), "Unmarshal must not error")
		assert.Empty(t, d.Message, "a null message should decode to an empty string")
	})

	// Decodes a referral's asset as the balance bracket MEXC documents it to be
	t.Run("asset is a bracket", func(t *testing.T) {
		t.Parallel()
		var referral ReferralData
		require.NoError(t, json.Unmarshal([]byte(`{"uid":"42469975","asset":"1-1,000 USDT","identification":1}`), &referral), "Unmarshal must not error")
		assert.Equal(t, "1-1,000 USDT", referral.Asset, "Asset should be the bracket label")
	})

	startTime, endTime := recentWindow()
	_, err := e.GetAffiliateReferralData(t.Context(), &AffiliateReferralDataRequest{StartTime: endTime, EndTime: startTime, Page: 1, PageSize: 10})
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetAffiliateReferralData(t.Context(), &AffiliateReferralDataRequest{StartTime: startTime, EndTime: endTime, UID: "350882", InviteCode: "abc", Page: 1, PageSize: 10})
		require.NoError(t, err, "GetAffiliateReferralData must not error")
		assert.NotNil(t, result, "GetAffiliateReferralData should return a result")
	})
}

func TestGetSubAffiliateData(t *testing.T) {
	t.Parallel()
	t.Run("nil request is refused", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetSubAffiliateData(t.Context(), nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "GetSubAffiliateData should refuse a nil request")
	})
	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			req  *SubAffiliateDataRequest
			want url.Values
		}{
			{
				name: "every field",
				req:  &SubAffiliateDataRequest{StartTime: requestFieldsStart, EndTime: requestFieldsEnd, InviteCode: "inv1", Page: 2, PageSize: 20},
				want: url.Values{"startTime": {"1793491200123"}, "endTime": {"1793577600456"}, "inviteCode": {"inv1"}, "page": {"2"}, "pageSize": {"20"}},
			},
			{
				name: "every field but the window",
				req:  &SubAffiliateDataRequest{InviteCode: "inv1", Page: 2, PageSize: 20},
				want: url.Values{"inviteCode": {"inv1"}, "page": {"2"}, "pageSize": {"20"}},
			},
			{
				name: "a start without an end",
				req:  &SubAffiliateDataRequest{StartTime: requestFieldsStart},
				want: url.Values{"startTime": {"1793491200123"}},
			},
			{
				name: "an end without a start",
				req:  &SubAffiliateDataRequest{EndTime: requestFieldsEnd},
				want: url.Values{"endTime": {"1793577600456"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `{}`, func(ex *Exchange) error {
					_, err := ex.GetSubAffiliateData(t.Context(), tc.req)
					return err
				}, http.MethodGet, "/api/v3/rebate/affiliate/subaffiliates", tc.want)
			})
		}
	})

	// Decodes the message, which is null on success, into a string.
	t.Run("null message decodes", func(t *testing.T) {
		t.Parallel()
		var d SubAffiliateData
		require.NoError(t, json.Unmarshal([]byte(`{"success":true,"code":0,"message":null}`), &d), "Unmarshal must not error")
		assert.Empty(t, d.Message, "a null message should decode to an empty string")
	})

	startTime, endTime := recentWindow()
	_, err := e.GetSubAffiliateData(t.Context(), &SubAffiliateDataRequest{StartTime: endTime, EndTime: startTime, Page: 1, PageSize: 10})
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetSubAffiliateData(t.Context(), &SubAffiliateDataRequest{StartTime: startTime, EndTime: endTime, Page: 1, PageSize: 10})
		require.NoError(t, err, "GetSubAffiliateData must not error")
		assert.NotNil(t, result, "GetSubAffiliateData should return a result")
	})
}
