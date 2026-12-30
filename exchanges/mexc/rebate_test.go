package mexc

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// The replies below are the venue's documented examples, without the records an example elides, as no affiliate
// account was available to record live ones. Some values are changed from the examples' zeros and nulls, so that more
// fields' decoding is checked

// rebateMEXCOpened precedes every record MEXC holds, the venue having opened in 2018, so a live record timed before it
// was left out of the reply or read in the wrong unit
var rebateMEXCOpened = time.Date(2018, time.January, 1, 0, 0, 0, 0, time.UTC)

func TestRebateParams(t *testing.T) {
	t.Parallel()
	start, end := time.UnixMilli(1767204283384), time.UnixMilli(1767204403384)
	for _, tc := range []struct {
		name string
		req  *AffiliateCommissionRecordRequest
		exp  url.Values
		err  error
	}{
		{name: "nothing set", req: &AffiliateCommissionRecordRequest{}, exp: url.Values{}},
		{
			name: "everything set",
			req:  &AffiliateCommissionRecordRequest{StartTime: start, EndTime: end, UID: "350882", InviteCode: "abc", Page: 2, PageSize: 10},
			exp: url.Values{
				"startTime": {"1767204283384"}, "endTime": {"1767204403384"}, "uid": {"350882"}, "inviteCode": {"abc"}, "page": {"2"}, "pageSize": {"10"},
			},
		},
		{name: "a page of one record", req: &AffiliateCommissionRecordRequest{Page: 1, PageSize: 1}, exp: url.Values{"page": {"1"}, "pageSize": {"1"}}},
		{name: "a page size alone", req: &AffiliateCommissionRecordRequest{PageSize: 1}, exp: url.Values{"pageSize": {"1"}}},
		{name: "start after the end", req: &AffiliateCommissionRecordRequest{StartTime: end, EndTime: start}, err: common.ErrStartAfterEnd},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := rebateParams(tc.req)
			require.ErrorIs(t, err, tc.err, "rebateParams must return the expected error")
			assert.Equal(t, tc.exp, params, "only what the request sets should be sent")
		})
	}
}

func TestGetRebateHistoryRecords(t *testing.T) {
	t.Parallel()
	startTime, endTime := recentWindow()
	_, err := e.GetRebateHistoryRecords(t.Context(), endTime, startTime, 100)
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetRebateHistoryRecords must refuse a start after the end")
	testTimeOutOfRangeRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetRebateHistoryRecords(ctx, start, end, 1)
		return err
	})

	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		testRebatePageRequestFields(t, "/api/v3/rebate/taxQuery", func(ctx context.Context, ex *Exchange, start, end time.Time, page uint64) error {
			_, err := ex.GetRebateHistoryRecords(ctx, start, end, page)
			return err
		})
	})
	t.Run("venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		testRebateVenueRefusal(t, func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetRebateHistoryRecords(ctx, startTime, endTime, 1)
			return err
		})
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "rebate/taxQuery",
		params: url.Values{"startTime": {"1767204283384"}, "endTime": {"1767204403384"}, "page": {"1"}},
		reply: `{"page":1,"totalRecords":1,"totalPageNum":1,"data":[{"spot":"0.00082273","futures":"0.00022487",` +
			`"total":"0.00012126","uid":"221827","account":"154****291@qq.com","inviteTime":1637651320000},` +
			`{"spot":"0.00082273","futures":"0.00022487","total":"0.00012126","uid":"82937","account":"338****291@qq.com",` +
			`"inviteTime":1637651320000}]}`,
	}), liveReadOnly)
	result, err := ex.GetRebateHistoryRecords(t.Context(), startTime, endTime, 1)
	require.NoError(t, err, "GetRebateHistoryRecords must not error")
	if !mockTests {
		require.NotNil(t, result, "GetRebateHistoryRecords must return a result")
		assert.EqualValues(t, 1, result.Page, "the page asked for should be returned")
		for _, r := range result.Data {
			assert.NotEmpty(t, r.UID, "every rebate should name its invitee")
			assert.GreaterOrEqual(t, r.Total.Float64(), 0.0, "a rebate total should not be negative")
			assert.WithinRange(t, r.InviteTime.Time(), rebateMEXCOpened, time.Now(), "every invitee should be invited after MEXC opened and before the call")
		}
		return
	}
	exp := &RebateHistory{
		Page:            1,
		TotalRecords:    1,
		TotalPageNumber: 1,
		Data: []InviteeRebate{
			{Spot: "0.00082273", Futures: "0.00022487", Total: 0.00012126, UID: "221827", Account: "154****291@qq.com", InviteTime: types.Time(time.UnixMilli(1637651320000))},
			{Spot: "0.00082273", Futures: "0.00022487", Total: 0.00012126, UID: "82937", Account: "338****291@qq.com", InviteTime: types.Time(time.UnixMilli(1637651320000))},
		},
	}
	assert.Equal(t, exp, result, "GetRebateHistoryRecords should decode every field")
}

func TestGetRebateRecordsDetail(t *testing.T) {
	t.Parallel()
	startTime, endTime := recentWindow()
	_, err := e.GetRebateRecordsDetail(t.Context(), endTime, startTime, 1000)
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetRebateRecordsDetail must refuse a start after the end")
	testTimeOutOfRangeRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetRebateRecordsDetail(ctx, start, end, 1)
		return err
	})

	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		testRebatePageRequestFields(t, "/api/v3/rebate/detail", func(ctx context.Context, ex *Exchange, start, end time.Time, page uint64) error {
			_, err := ex.GetRebateRecordsDetail(ctx, start, end, page)
			return err
		})
	})
	t.Run("venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		testRebateVenueRefusal(t, func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetRebateRecordsDetail(ctx, startTime, endTime, 1)
			return err
		})
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "rebate/detail",
		params: url.Values{"startTime": {"1767204283384"}, "endTime": {"1767204403384"}, "page": {"1"}},
		reply: `{"page":1,"totalRecords":1,"totalPageNum":1,"data":[{"asset":"USDT","type":"spot","rate":"0.3",` +
			`"amount":"0.0001126","uid":"2293729101827","account":"154****291@qq.com","tradeTime":1637651320000,` +
			`"updateTime":1637651320000},{"asset":"ETH","type":"spot","rate":"0.3","amount":"0.00000056",` +
			`"uid":"22937291018263","account":"154****291@qq.com","tradeTime":1637651320000,"updateTime":1637928379000}]}`,
	}), liveReadOnly)
	result, err := ex.GetRebateRecordsDetail(t.Context(), startTime, endTime, 1)
	require.NoError(t, err, "GetRebateRecordsDetail must not error")
	if !mockTests {
		assertLiveRebateRecords(t, result)
		return
	}
	exp := &RebateRecordDetail{
		Page:            1,
		TotalRecords:    1,
		TotalPageNumber: 1,
		Data: []RebateRecord{
			{
				Asset:      currency.USDT,
				Type:       "spot",
				Rate:       0.3,
				Amount:     0.0001126,
				UID:        "2293729101827",
				Account:    "154****291@qq.com",
				TradeTime:  types.Time(time.UnixMilli(1637651320000)),
				UpdateTime: types.Time(time.UnixMilli(1637651320000)),
			},
			{
				Asset:      currency.ETH,
				Type:       "spot",
				Rate:       0.3,
				Amount:     0.00000056,
				UID:        "22937291018263",
				Account:    "154****291@qq.com",
				TradeTime:  types.Time(time.UnixMilli(1637651320000)),
				UpdateTime: types.Time(time.UnixMilli(1637928379000)),
			},
		},
	}
	assert.Equal(t, exp, result, "GetRebateRecordsDetail should decode every field")
}

func TestGetSelfRebateRecordsDetail(t *testing.T) {
	t.Parallel()
	startTime, endTime := recentWindow()
	_, err := e.GetSelfRebateRecordsDetail(t.Context(), endTime, startTime, 10)
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetSelfRebateRecordsDetail must refuse a start after the end")
	testTimeOutOfRangeRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetSelfRebateRecordsDetail(ctx, start, end, 1)
		return err
	})

	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		testRebatePageRequestFields(t, "/api/v3/rebate/detail/kickback", func(ctx context.Context, ex *Exchange, start, end time.Time, page uint64) error {
			_, err := ex.GetSelfRebateRecordsDetail(ctx, start, end, page)
			return err
		})
	})
	t.Run("venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		testRebateVenueRefusal(t, func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetSelfRebateRecordsDetail(ctx, startTime, endTime, 1)
			return err
		})
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "rebate/detail/kickback",
		params: url.Values{"startTime": {"1767204283384"}, "endTime": {"1767204403384"}, "page": {"1"}},
		reply: `{"page":1,"totalRecords":27,"totalPageNum":3,"data":[{"asset":"USDT","type":"spot","rate":"0.3",` +
			`"amount":"0.0001126","uid":"2293729101827","account":"154****291@qq.com","tradeTime":1637651320000,` +
			`"updateTime":1637651320000},{"asset":"ETH","type":"spot","rate":"0.3","amount":"0.00000056",` +
			`"uid":"22937291018263","account":"154****291@qq.com","tradeTime":1637651320000,"updateTime":1637928379000}]}`,
	}), liveReadOnly)
	result, err := ex.GetSelfRebateRecordsDetail(t.Context(), startTime, endTime, 1)
	require.NoError(t, err, "GetSelfRebateRecordsDetail must not error")
	if !mockTests {
		assertLiveRebateRecords(t, result)
		return
	}
	exp := &RebateRecordDetail{
		Page:            1,
		TotalRecords:    27,
		TotalPageNumber: 3,
		Data: []RebateRecord{
			{
				Asset:      currency.USDT,
				Type:       "spot",
				Rate:       0.3,
				Amount:     0.0001126,
				UID:        "2293729101827",
				Account:    "154****291@qq.com",
				TradeTime:  types.Time(time.UnixMilli(1637651320000)),
				UpdateTime: types.Time(time.UnixMilli(1637651320000)),
			},
			{
				Asset:      currency.ETH,
				Type:       "spot",
				Rate:       0.3,
				Amount:     0.00000056,
				UID:        "22937291018263",
				Account:    "154****291@qq.com",
				TradeTime:  types.Time(time.UnixMilli(1637651320000)),
				UpdateTime: types.Time(time.UnixMilli(1637928379000)),
			},
		},
	}
	assert.Equal(t, exp, result, "GetSelfRebateRecordsDetail should decode every field")
}

func TestGetReferCode(t *testing.T) {
	t.Parallel()
	t.Run("venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		testRebateVenueRefusal(t, func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetReferCode(ctx)
			return err
		})
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "rebate/referCode",
		reply:  `{"referCode":"in3jd"}`,
	}), liveReadOnly)
	result, err := ex.GetReferCode(t.Context())
	require.NoError(t, err, "GetReferCode must not error")
	if !mockTests {
		require.NotNil(t, result, "GetReferCode must return a result")
		assert.Regexp(t, `^[0-9A-Za-z-]+$`, result.ReferCode, "the refer code should be a code of letters and digits")
		return
	}
	assert.Equal(t, &ReferCode{ReferCode: "in3jd"}, result, "GetReferCode should decode the refer code")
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
				req:  &AffiliateCommissionRecordRequest{StartTime: requestFieldsStart, EndTime: requestFieldsEnd, UID: "27121050", InviteCode: "inv1", Page: 2, PageSize: 20},
				want: url.Values{"startTime": {"1793491200123"}, "endTime": {"1793577600456"}, "uid": {"27121050"}, "inviteCode": {"inv1"}, "page": {"2"}, "pageSize": {"20"}},
			},
			{
				name: "every field but the window",
				req:  &AffiliateCommissionRecordRequest{UID: "27121050", InviteCode: "inv1", Page: 2, PageSize: 20},
				want: url.Values{"uid": {"27121050"}, "inviteCode": {"inv1"}, "page": {"2"}, "pageSize": {"20"}},
			},
			{
				name: "a UID alone",
				req:  &AffiliateCommissionRecordRequest{UID: "27121050"},
				want: url.Values{"uid": {"27121050"}},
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
			{
				name: "a page and page size beyond the largest int64",
				req:  &AffiliateCommissionRecordRequest{Page: math.MaxUint64, PageSize: 1 << 63},
				want: url.Values{"page": {"18446744073709551615"}, "pageSize": {"9223372036854775808"}},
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
		exp := AffiliateCommissionRecord{
			Success: true,
			Data: AffiliateCommissionPage{
				PageSize:    10,
				TotalCount:  2,
				TotalPage:   1,
				CurrentPage: 1,
				ResultList: []AffiliateCommission{
					{
						UID:        "27121050",
						InviteCode: "mexc-12345",
						InviteTime: types.Time(time.Unix(1637145911, 0)),
						Spot:       "0.00000000",
						ETF:        "0.21131086",
						Futures:    "0.74546367",
						Total:      0.95677453,
					},
					{
						UID:              "52813530",
						InviteCode:       "mexc-12345",
						InviteTime:       types.Time(time.Unix(1637145478, 0)),
						Spot:             "1.25023599",
						ETF:              "0.00000000",
						Futures:          "0.00000000",
						Total:            1.25023599,
						Deposit:          26000,
						FirstDepositTime: "2021-11-19",
					},
				},
			},
		}
		assert.Equal(t, exp, resp, "the documented example should decode every field, a null first deposit date as empty")
	})

	t.Run("venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		testRebateVenueRefusal(t, func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetAffiliateCommissionRecord(ctx, &AffiliateCommissionRecordRequest{InviteCode: "mexc-12345"})
			return err
		})
	})

	startTime, endTime := recentWindow()
	_, err := e.GetAffiliateCommissionRecord(t.Context(), &AffiliateCommissionRecordRequest{StartTime: endTime, EndTime: startTime, InviteCode: "abcdef", Page: 1, PageSize: 100})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetAffiliateCommissionRecord must refuse a start after the end")
	testTimeOutOfRangeRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetAffiliateCommissionRecord(ctx, &AffiliateCommissionRecordRequest{StartTime: start, EndTime: end})
		return err
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		result, err := ex.GetAffiliateCommissionRecord(t.Context(), &AffiliateCommissionRecordRequest{StartTime: startTime, EndTime: endTime, InviteCode: "abcdef", Page: 1, PageSize: 100})
		require.NoError(t, err, "GetAffiliateCommissionRecord must not error")
		require.NotNil(t, result, "GetAffiliateCommissionRecord must return a result")
		assert.True(t, result.Success, "the venue should report success")
		assert.Zero(t, result.Code, "the venue should answer code 0")
		assert.EqualValues(t, 1, result.Data.CurrentPage, "the page asked for should be returned")
		assert.EqualValues(t, 100, result.Data.PageSize, "the page size asked for should be returned")
		assert.GreaterOrEqual(t, result.Data.TotalCount, uint64(len(result.Data.ResultList)), "the total should count at least the records returned")
		for _, c := range result.Data.ResultList {
			assert.Equal(t, "abcdef", c.InviteCode, "every record should carry the invite code asked for")
			assert.WithinRange(t, c.InviteTime.Time(), rebateMEXCOpened, time.Now(), "every invitee should be invited after MEXC opened and before the call")
			assert.GreaterOrEqual(t, c.Total.Float64(), 0.0, "a commission total should not be negative")
		}
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "rebate/affiliate/commission",
		params: url.Values{"startTime": {"1767204283384"}, "endTime": {"1767204403384"}, "inviteCode": {"mexc-12345"}, "page": {"1"}, "pageSize": {"10"}},
		reply: `{"success":true,"code":0,"message":null,"data":{"pageSize":10,"totalCount":2,"totalPage":1,"currentPage":1,` +
			`"usdtAmount":"26000","totalCommissionUsdtAmount":"2.20701052","totalTradeUsdtAmount":"4407.1196","finished":null,` +
			`"resultList":[{"uid":"27121050","account":"271****50@qq.com","inviteCode":"mexc-12345","inviteTime":1637145911,` +
			`"spot":"0.00000000","etf":"0.21131086","futures":"0.74546367","total":"0.95677453","deposit":null,"firstDepositTime":null},` +
			`{"uid":"52813530","account":"528****30@qq.com","inviteCode":"mexc-12345","inviteTime":1637145478,"spot":"1.25023599",` +
			`"etf":"0.00000000","futures":"0.00000000","total":"1.25023599","deposit":"26000.00000000","firstDepositTime":"2021-11-19"}]}}`,
	}), liveUnavailable)
	result, err := ex.GetAffiliateCommissionRecord(t.Context(), &AffiliateCommissionRecordRequest{StartTime: startTime, EndTime: endTime, InviteCode: "mexc-12345", Page: 1, PageSize: 10})
	require.NoError(t, err, "GetAffiliateCommissionRecord must not error")
	exp := &AffiliateCommissionRecord{
		Success: true,
		Data: AffiliateCommissionPage{
			PageSize:                  10,
			TotalCount:                2,
			TotalPage:                 1,
			CurrentPage:               1,
			USDTAmount:                26000,
			TotalCommissionUSDTAmount: 2.20701052,
			TotalTradeUSDTAmount:      4407.1196,
			ResultList: []AffiliateCommission{
				{
					UID:        "27121050",
					Account:    "271****50@qq.com",
					InviteCode: "mexc-12345",
					InviteTime: types.Time(time.Unix(1637145911, 0)),
					Spot:       "0.00000000",
					ETF:        "0.21131086",
					Futures:    "0.74546367",
					Total:      0.95677453,
				},
				{
					UID:              "52813530",
					Account:          "528****30@qq.com",
					InviteCode:       "mexc-12345",
					InviteTime:       types.Time(time.Unix(1637145478, 0)),
					Spot:             "1.25023599",
					ETF:              "0.00000000",
					Futures:          "0.00000000",
					Total:            1.25023599,
					Deposit:          26000,
					FirstDepositTime: "2021-11-19",
				},
			},
		},
	}
	assert.Equal(t, exp, result, "GetAffiliateCommissionRecord should decode every field")
}

func TestGetAffiliateWithdrawRecord(t *testing.T) {
	t.Parallel()
	startTime, endTime := recentWindow()
	_, err := e.GetAffiliateWithdrawRecord(t.Context(), endTime, startTime, 0, 10)
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetAffiliateWithdrawRecord must refuse a start after the end")
	testTimeOutOfRangeRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetAffiliateWithdrawRecord(ctx, start, end, 1, 10)
		return err
	})

	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		testRebatePagesRequestFields(t, "/api/v3/rebate/affiliate/withdraw", func(ctx context.Context, ex *Exchange, start, end time.Time, page, pageSize uint64) error {
			_, err := ex.GetAffiliateWithdrawRecord(ctx, start, end, page, pageSize)
			return err
		})
	})
	t.Run("venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		testRebateVenueRefusal(t, func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetAffiliateWithdrawRecord(ctx, startTime, endTime, 1, 10)
			return err
		})
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "rebate/affiliate/withdraw",
		params: url.Values{"startTime": {"1767204283384"}, "endTime": {"1767204403384"}, "page": {"1"}, "pageSize": {"10"}},
		reply: `{"success":true,"code":0,"message":null,"data":{"pageSize":10,"totalCount":15,"totalPage":2,"currentPage":1,` +
			`"resultList":[{"withdrawTime":1682321417000,"asset":"USDT","amount":"0.00001000"},` +
			`{"withdrawTime":1682321405000,"asset":"USDC","amount":"0.00001000"}]}}`,
	}), liveReadOnly)
	result, err := ex.GetAffiliateWithdrawRecord(t.Context(), startTime, endTime, 1, 10)
	require.NoError(t, err, "GetAffiliateWithdrawRecord must not error")
	if !mockTests {
		require.NotNil(t, result, "GetAffiliateWithdrawRecord must return a result")
		assert.True(t, result.Success, "the venue should report success")
		assert.Zero(t, result.Code, "the venue should answer code 0")
		assert.EqualValues(t, 1, result.Data.CurrentPage, "the page asked for should be returned")
		assert.EqualValues(t, 10, result.Data.PageSize, "the page size asked for should be returned")
		assert.GreaterOrEqual(t, result.Data.TotalCount, uint64(len(result.Data.ResultList)), "the total should count at least the records returned")
		for _, w := range result.Data.ResultList {
			assert.WithinRange(t, w.WithdrawTime.Time(), startTime, endTime, "every withdrawal should fall inside the window asked for")
			assert.False(t, w.Asset.IsEmpty(), "every withdrawal should name its asset")
			assert.Positive(t, w.Amount.Float64(), "every withdrawal should carry an amount")
		}
		return
	}
	exp := &AffiliateWithdrawRecords{
		Success: true,
		Data: AffiliateWithdrawPage{
			PageSize:    10,
			TotalCount:  15,
			TotalPage:   2,
			CurrentPage: 1,
			ResultList: []AffiliateWithdrawal{
				{WithdrawTime: types.Time(time.UnixMilli(1682321417000)), Asset: currency.USDT, Amount: 0.00001},
				{WithdrawTime: types.Time(time.UnixMilli(1682321405000)), Asset: currency.USDC, Amount: 0.00001},
			},
		},
	}
	assert.Equal(t, exp, result, "GetAffiliateWithdrawRecord should decode every field")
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
				req:  &AffiliateCommissionDetailRecordRequest{StartTime: requestFieldsStart, EndTime: requestFieldsEnd, UID: "uid1", InviteCode: "inv1", Type: 2, Page: 3, PageSize: 20},
				want: url.Values{"startTime": {"1793491200123"}, "endTime": {"1793577600456"}, "uid": {"uid1"}, "inviteCode": {"inv1"}, "type": {"2"}, "page": {"3"}, "pageSize": {"20"}},
			},
			{
				name: "every field but the window",
				req:  &AffiliateCommissionDetailRecordRequest{UID: "uid1", InviteCode: "inv1", Type: 2, Page: 3, PageSize: 20},
				want: url.Values{"uid": {"uid1"}, "inviteCode": {"inv1"}, "type": {"2"}, "page": {"3"}, "pageSize": {"20"}},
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
			{
				name: "a UID alone",
				req:  &AffiliateCommissionDetailRecordRequest{UID: "uid1"},
				want: url.Values{"uid": {"uid1"}},
			},
			{
				name: "commission type 0 sends no type",
				req:  &AffiliateCommissionDetailRecordRequest{InviteCode: "inv1", Type: 0},
				want: url.Values{"inviteCode": {"inv1"}},
			},
			{
				name: "spot commissions",
				req:  &AffiliateCommissionDetailRecordRequest{Type: 1},
				want: url.Values{"type": {"1"}},
			},
			{
				name: "ETF commissions",
				req:  &AffiliateCommissionDetailRecordRequest{Type: 3},
				want: url.Values{"type": {"3"}},
			},
			{
				name: "a page and page size beyond the largest int64",
				req:  &AffiliateCommissionDetailRecordRequest{Page: math.MaxUint64, PageSize: 1 << 63},
				want: url.Values{"page": {"18446744073709551615"}, "pageSize": {"9223372036854775808"}},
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
		assertEmptyAffiliateMessage(t, d.Message)
	})

	t.Run("venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		testRebateVenueRefusal(t, func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetAffiliateCommissionDetailRecord(ctx, &AffiliateCommissionDetailRecordRequest{Type: 2})
			return err
		})
	})

	startTime, endTime := recentWindow()
	_, err := e.GetAffiliateCommissionDetailRecord(t.Context(), &AffiliateCommissionDetailRecordRequest{StartTime: endTime, EndTime: startTime, Type: 1, PageSize: 10})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetAffiliateCommissionDetailRecord must refuse a start after the end")
	testTimeOutOfRangeRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetAffiliateCommissionDetailRecord(ctx, &AffiliateCommissionDetailRecordRequest{StartTime: start, EndTime: end})
		return err
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		result, err := ex.GetAffiliateCommissionDetailRecord(t.Context(), &AffiliateCommissionDetailRecordRequest{StartTime: startTime, EndTime: endTime, Type: 1, PageSize: 10})
		require.NoError(t, err, "GetAffiliateCommissionDetailRecord must not error")
		require.NotNil(t, result, "GetAffiliateCommissionDetailRecord must return a result")
		assert.True(t, result.Success, "the venue should report success")
		assert.Zero(t, result.Code, "the venue should answer code 0")
		assert.EqualValues(t, 10, result.Data.PageSize, "the page size asked for should be returned")
		assert.GreaterOrEqual(t, result.Data.TotalCount, uint64(len(result.Data.ResultList)), "the total should count at least the records returned")
		for _, d := range result.Data.ResultList {
			assert.EqualValues(t, 1, d.Type, "every commission should be of the spot type asked for")
			assert.Contains(t, []uint8{1, 2}, d.SourceType, "every commission should come from a source MEXC documents")
			assert.Contains(t, []uint8{0, 1, 2}, d.State, "every commission should be in a state MEXC documents")
			assert.GreaterOrEqual(t, d.Commission.Float64(), 0.0, "a commission should not be negative")
			assert.WithinRange(t, d.Date.Time(), rebateMEXCOpened, time.Now(), "every commission should be dated after MEXC opened and before the call")
		}
	})

	// MEXC's field table types rate as a string, while its example sends a number
	t.Run("a quoted rate decodes", func(t *testing.T) {
		t.Parallel()
		var d AffiliateCommissionDetail
		require.NoError(t, json.Unmarshal([]byte(`{"rate":"0.1","symbol":"USDT"}`), &d), "Unmarshal must not error")
		assert.Equal(t, AffiliateCommissionDetail{Rate: 0.1, Symbol: "USDT"}, d, "a quoted rate should decode as the number it holds")
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "rebate/affiliate/commission/detail",
		params: url.Values{"startTime": {"1767204283384"}, "endTime": {"1767204403384"}, "uid": {"17875073"}, "type": {"2"}, "page": {"1"}, "pageSize": {"10"}},
		reply: `{"success":true,"code":0,"message":null,"data":{"pageSize":10,"totalCount":5,"totalPage":1,"currentPage":1,` +
			`"totalCommissionUsdtAmount":"0.0011","totalTradeUsdtAmount":"281.8096","resultList":[{"type":2,"sourceType":2,` +
			`"state":2,"date":1689264000000,"uid":"17875073","rate":0.1,"symbol":"USDT","takerAmount":"170.49326",` +
			`"makerAmount":"11.31634","amountCurrency":"USDT","usdtAmount":"170.49326","commission":"0.00085246","currency":"USDT"}]}}`,
	}), liveUnavailable)
	result, err := ex.GetAffiliateCommissionDetailRecord(t.Context(), &AffiliateCommissionDetailRecordRequest{StartTime: startTime, EndTime: endTime, UID: "17875073", Type: 2, Page: 1, PageSize: 10})
	require.NoError(t, err, "GetAffiliateCommissionDetailRecord must not error")
	exp := &RebateAffiliateCommissionDetail{
		Success: true,
		Data: AffiliateCommissionDetailPage{
			PageSize:                  10,
			TotalCount:                5,
			TotalPage:                 1,
			CurrentPage:               1,
			TotalCommissionUSDTAmount: 0.0011,
			TotalTradeUSDTAmount:      281.8096,
			ResultList: []AffiliateCommissionDetail{{
				Type:           2,
				SourceType:     2,
				State:          2,
				Date:           types.Time(time.UnixMilli(1689264000000)),
				UID:            "17875073",
				Rate:           0.1,
				Symbol:         "USDT",
				TakerAmount:    170.49326,
				MakerAmount:    11.31634,
				AmountCurrency: currency.USDT,
				USDTAmount:     170.49326,
				Commission:     0.00085246,
				Currency:       currency.USDT,
			}},
		},
	}
	assert.Equal(t, exp, result, "GetAffiliateCommissionDetailRecord should decode every field")
}

func TestGetAffiliateCampaignData(t *testing.T) {
	t.Parallel()
	// Decodes clickTime as the click count MEXC documents it to be
	t.Run("click count decodes", func(t *testing.T) {
		t.Parallel()
		var c CampaignData
		require.NoError(t, json.Unmarshal([]byte(`{"campaign":"11kd","clickTime":7,"createTime":1695125287000}`), &c), "Unmarshal must not error")
		exp := CampaignData{Campaign: "11kd", ClickCount: 7, CreateTime: types.Time(time.UnixMilli(1695125287000))}
		assert.Equal(t, exp, c, "ClickCount should carry the clickTime count")
	})

	// Decodes the message, which is null on success, into a string.
	t.Run("null message decodes", func(t *testing.T) {
		t.Parallel()
		var d AffiliateCampaignData
		require.NoError(t, json.Unmarshal([]byte(`{"success":true,"code":0,"message":null}`), &d), "Unmarshal must not error")
		assertEmptyAffiliateMessage(t, d.Message)
	})

	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		testRebatePagesRequestFields(t, "/api/v3/rebate/affiliate/campaign", func(ctx context.Context, ex *Exchange, start, end time.Time, page, pageSize uint64) error {
			_, err := ex.GetAffiliateCampaignData(ctx, start, end, page, pageSize)
			return err
		})
	})

	startTime, endTime := recentWindow()
	t.Run("venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		testRebateVenueRefusal(t, func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetAffiliateCampaignData(ctx, startTime, endTime, 1, 10)
			return err
		})
	})

	_, err := e.GetAffiliateCampaignData(t.Context(), endTime, startTime, 0, 10)
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetAffiliateCampaignData must refuse a start after the end")
	testTimeOutOfRangeRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetAffiliateCampaignData(ctx, start, end, 1, 10)
		return err
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		result, err := ex.GetAffiliateCampaignData(t.Context(), startTime, endTime, 0, 10)
		require.NoError(t, err, "GetAffiliateCampaignData must not error")
		require.NotNil(t, result, "GetAffiliateCampaignData must return a result")
		assert.True(t, result.Success, "the venue should report success")
		assert.Zero(t, result.Code, "the venue should answer code 0")
		assert.EqualValues(t, 1, result.Data.CurrentPage, "the first page should be returned when none is asked for")
		assert.EqualValues(t, 10, result.Data.PageSize, "the page size asked for should be returned")
		assert.GreaterOrEqual(t, result.Data.TotalCount, uint64(len(result.Data.ResultList)), "the total should count at least the records returned")
		for _, c := range result.Data.ResultList {
			require.NotNil(t, c, "a campaign must not be null")
			assert.NotEmpty(t, c.Campaign, "every campaign should be named")
			assert.WithinRange(t, c.CreateTime.Time(), rebateMEXCOpened, time.Now(), "every campaign should be created after MEXC opened and before the call")
			assert.GreaterOrEqual(t, c.Commission.Float64(), 0.0, "a campaign's commission should not be negative")
		}
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "rebate/affiliate/campaign",
		params: url.Values{"startTime": {"1767204283384"}, "endTime": {"1767204403384"}, "page": {"1"}, "pageSize": {"10"}},
		reply: `{"success":true,"code":0,"message":null,"data":{"pageSize":10,"totalCount":15,"totalPage":2,"currentPage":1,` +
			`"resultList":[{"campaign":"11kd","inviteCode":"mexc-11Kd","clickTime":0,"createTime":1695125287000,"signup":0,` +
			`"traded":0,"deposited":0,"depositAmount":"0","tradingAmount":"0","commission":"0"},{"campaign":"New10",` +
			`"inviteCode":"mexc-newcode","clickTime":7,"createTime":1693152531000,"signup":3,"traded":2,"deposited":1,` +
			`"depositAmount":"21.15318","tradingAmount":"1203.5","commission":"0.5161221"}]}}`,
	}), liveUnavailable)
	result, err := ex.GetAffiliateCampaignData(t.Context(), startTime, endTime, 1, 10)
	require.NoError(t, err, "GetAffiliateCampaignData must not error")
	exp := &AffiliateCampaignData{
		Success: true,
		Data: AffiliateCampaignPage{
			PageSize:    10,
			TotalCount:  15,
			TotalPage:   2,
			CurrentPage: 1,
			ResultList: []*CampaignData{
				{Campaign: "11kd", InviteCode: "mexc-11Kd", CreateTime: types.Time(time.UnixMilli(1695125287000))},
				{
					Campaign:      "New10",
					InviteCode:    "mexc-newcode",
					ClickCount:    7,
					CreateTime:    types.Time(time.UnixMilli(1693152531000)),
					Signup:        3,
					Traded:        2,
					Deposited:     1,
					DepositAmount: 21.15318,
					TradingAmount: 1203.5,
					Commission:    0.5161221,
				},
			},
		},
	}
	assert.Equal(t, exp, result, "GetAffiliateCampaignData should decode every field")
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
			{
				name: "a page and page size beyond the largest int64",
				req:  &AffiliateReferralDataRequest{Page: math.MaxUint64, PageSize: 1 << 63},
				want: url.Values{"page": {"18446744073709551615"}, "pageSize": {"9223372036854775808"}},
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
		assertEmptyAffiliateMessage(t, d.Message)
	})

	// Decodes a referral's asset as the balance bracket MEXC documents it to be
	t.Run("asset is a bracket", func(t *testing.T) {
		t.Parallel()
		var referral ReferralData
		require.NoError(t, json.Unmarshal([]byte(`{"uid":"42469975","asset":"1-1,000 USDT","identification":1}`), &referral), "Unmarshal must not error")
		exp := ReferralData{UID: "42469975", Asset: "1-1,000 USDT", Identification: 1}
		assert.Equal(t, exp, referral, "Asset should be the bracket label")
	})

	t.Run("venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		testRebateVenueRefusal(t, func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetAffiliateReferralData(ctx, &AffiliateReferralDataRequest{UID: "42469975"})
			return err
		})
	})

	startTime, endTime := recentWindow()
	_, err := e.GetAffiliateReferralData(t.Context(), &AffiliateReferralDataRequest{StartTime: endTime, EndTime: startTime, Page: 1, PageSize: 10})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetAffiliateReferralData must refuse a start after the end")
	testTimeOutOfRangeRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetAffiliateReferralData(ctx, &AffiliateReferralDataRequest{StartTime: start, EndTime: end})
		return err
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		result, err := ex.GetAffiliateReferralData(t.Context(), &AffiliateReferralDataRequest{StartTime: startTime, EndTime: endTime, UID: "350882", InviteCode: "abc", Page: 1, PageSize: 10})
		require.NoError(t, err, "GetAffiliateReferralData must not error")
		require.NotNil(t, result, "GetAffiliateReferralData must return a result")
		assert.True(t, result.Success, "the venue should report success")
		assert.Zero(t, result.Code, "the venue should answer code 0")
		assert.EqualValues(t, 1, result.Data.CurrentPage, "the page asked for should be returned")
		assert.EqualValues(t, 10, result.Data.PageSize, "the page size asked for should be returned")
		assert.GreaterOrEqual(t, result.Data.TotalCount, uint64(len(result.Data.ResultList)), "the total should count at least the records returned")
		for _, r := range result.Data.ResultList {
			require.NotNil(t, r, "a referral must not be null")
			assert.Equal(t, "350882", r.UID, "every referral should be the UID asked for")
			assert.Equal(t, "abc", r.InviteCode, "every referral should carry the invite code asked for")
			assert.WithinRange(t, r.RegisterTime.Time(), rebateMEXCOpened, time.Now(), "every referral should register after MEXC opened and before the call")
			assert.Contains(t, []uint8{1, 2, 3, 4}, r.Identification, "every referral should carry an identification MEXC documents")
		}
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "rebate/affiliate/referral",
		params: url.Values{"startTime": {"1767204283384"}, "endTime": {"1767204403384"}, "uid": {"42469975"}, "inviteCode": {"mexc-12201950"}, "page": {"1"}, "pageSize": {"10"}},
		reply: `{"success":true,"code":0,"message":null,"data":{"pageSize":10,"totalCount":15,"totalPage":2,"currentPage":1,` +
			`"resultList":[{"uid":"42469975","nickName":"trader42","email":"424****75@qq.com","registerTime":1640275818000,` +
			`"inviteCode":"mexc-12201950","depositAmount":"1200.00000000","tradingAmount":"35000.12000000","commission":"4.37500000",` +
			`"firstDepositTime":1640276000000,"firstTradeTime":1640277000000,"lastDepositTime":1640278000000,` +
			`"lastTradeTime":1640279000000,"withdrawAmount":"100.00000000","asset":"0 USDT","identification":1}]}}`,
	}), liveUnavailable)
	result, err := ex.GetAffiliateReferralData(t.Context(), &AffiliateReferralDataRequest{StartTime: startTime, EndTime: endTime, UID: "42469975", InviteCode: "mexc-12201950", Page: 1, PageSize: 10})
	require.NoError(t, err, "GetAffiliateReferralData must not error")
	exp := &AffiliateReferralData{
		Success: true,
		Data: AffiliateReferralPage{
			PageSize:    10,
			TotalCount:  15,
			TotalPage:   2,
			CurrentPage: 1,
			ResultList: []*ReferralData{{
				UID:              "42469975",
				NickName:         "trader42",
				Email:            "424****75@qq.com",
				RegisterTime:     types.Time(time.UnixMilli(1640275818000)),
				InviteCode:       "mexc-12201950",
				DepositAmount:    1200,
				TradingAmount:    35000.12,
				Commission:       4.375,
				FirstDepositTime: types.Time(time.UnixMilli(1640276000000)),
				FirstTradeTime:   types.Time(time.UnixMilli(1640277000000)),
				LastDepositTime:  types.Time(time.UnixMilli(1640278000000)),
				LastTradeTime:    types.Time(time.UnixMilli(1640279000000)),
				WithdrawAmount:   100,
				Asset:            "0 USDT",
				Identification:   1,
			}},
		},
	}
	assert.Equal(t, exp, result, "GetAffiliateReferralData should decode every field")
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
				req:  &SubAffiliateDataRequest{StartTime: requestFieldsStart, EndTime: requestFieldsEnd, UID: "27121050", InviteCode: "inv1", Page: 2, PageSize: 20},
				want: url.Values{"startTime": {"1793491200123"}, "endTime": {"1793577600456"}, "uid": {"27121050"}, "inviteCode": {"inv1"}, "page": {"2"}, "pageSize": {"20"}},
			},
			{
				name: "every field but the window",
				req:  &SubAffiliateDataRequest{UID: "27121050", InviteCode: "inv1", Page: 2, PageSize: 20},
				want: url.Values{"uid": {"27121050"}, "inviteCode": {"inv1"}, "page": {"2"}, "pageSize": {"20"}},
			},
			{
				name: "a UID alone",
				req:  &SubAffiliateDataRequest{UID: "27121050"},
				want: url.Values{"uid": {"27121050"}},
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
			{
				name: "a page and page size beyond the largest int64",
				req:  &SubAffiliateDataRequest{Page: math.MaxUint64, PageSize: 1 << 63},
				want: url.Values{"page": {"18446744073709551615"}, "pageSize": {"9223372036854775808"}},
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
		assertEmptyAffiliateMessage(t, d.Message)
	})

	t.Run("venue refusal is returned", func(t *testing.T) {
		t.Parallel()
		testRebateVenueRefusal(t, func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetSubAffiliateData(ctx, &SubAffiliateDataRequest{InviteCode: "1KMyk"})
			return err
		})
	})

	startTime, endTime := recentWindow()
	_, err := e.GetSubAffiliateData(t.Context(), &SubAffiliateDataRequest{StartTime: endTime, EndTime: startTime, Page: 1, PageSize: 10})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetSubAffiliateData must refuse a start after the end")
	testTimeOutOfRangeRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetSubAffiliateData(ctx, &SubAffiliateDataRequest{StartTime: start, EndTime: end})
		return err
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		result, err := ex.GetSubAffiliateData(t.Context(), &SubAffiliateDataRequest{StartTime: startTime, EndTime: endTime, Page: 1, PageSize: 10})
		require.NoError(t, err, "GetSubAffiliateData must not error")
		require.NotNil(t, result, "GetSubAffiliateData must return a result")
		assert.True(t, result.Success, "the venue should report success")
		assert.Zero(t, result.Code, "the venue should answer code 0")
		assert.EqualValues(t, 1, result.Data.CurrentPage, "the page asked for should be returned")
		assert.EqualValues(t, 10, result.Data.PageSize, "the page size asked for should be returned")
		assert.GreaterOrEqual(t, result.Data.TotalCount, uint64(len(result.Data.ResultList)), "the total should count at least the records returned")
		for _, s := range result.Data.ResultList {
			assert.NotEmpty(t, s.InviteCode, "every sub-affiliate should carry its invite code")
			assert.WithinRange(t, s.ActivationTime.Time(), rebateMEXCOpened, time.Now(), "every sub-affiliate should be activated after MEXC opened and before the call")
			assert.GreaterOrEqual(t, s.Commission.Float64(), 0.0, "a sub-affiliate's commission should not be negative")
		}
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "rebate/affiliate/subaffiliates",
		params: url.Values{"startTime": {"1767204283384"}, "endTime": {"1767204403384"}, "page": {"1"}, "pageSize": {"10"}},
		reply: `{"success":true,"code":0,"message":null,"data":{"pageSize":10,"totalCount":15,"totalPage":2,"currentPage":1,` +
			`"resultList":[{"subaffiliateName":"ada176@mailtemp.top ada176","subaffiliateMail":"ad*****6@mailtemp.top",` +
			`"campaign":"new1","inviteCode":"mexc-12181621","activationTime":1639834136000,"registered":0,"deposited":0,` +
			`"depositAmount":"0","commission":"0"},{"subaffiliateName":"ada165@mailtemp.top ada165",` +
			`"subaffiliateMail":"ad*****5@mailtemp.top","campaign":null,"inviteCode":"1KMyk","activationTime":1639831541000,` +
			`"registered":4,"deposited":1,"depositAmount":"21.15318","commission":"0.5161221"}]}}`,
	}), liveUnavailable)
	result, err := ex.GetSubAffiliateData(t.Context(), &SubAffiliateDataRequest{StartTime: startTime, EndTime: endTime, Page: 1, PageSize: 10})
	require.NoError(t, err, "GetSubAffiliateData must not error")
	exp := &SubAffiliateData{
		Success: true,
		Data: SubAffiliatePage{
			PageSize:    10,
			TotalCount:  15,
			TotalPage:   2,
			CurrentPage: 1,
			ResultList: []SubAffiliate{
				{
					SubaffiliateName: "ada176@mailtemp.top ada176",
					SubaffiliateMail: "ad*****6@mailtemp.top",
					Campaign:         "new1",
					InviteCode:       "mexc-12181621",
					ActivationTime:   types.Time(time.UnixMilli(1639834136000)),
				},
				{
					SubaffiliateName: "ada165@mailtemp.top ada165",
					SubaffiliateMail: "ad*****5@mailtemp.top",
					InviteCode:       "1KMyk",
					ActivationTime:   types.Time(time.UnixMilli(1639831541000)),
					Registered:       4,
					Deposited:        1,
					DepositAmount:    21.15318,
					Commission:       0.5161221,
				},
			},
		},
	}
	assert.Equal(t, exp, result, "GetSubAffiliateData should decode every field")
}

// testRebatePageRequestFields checks the fields a rebate endpoint taking an optional window and a page sends
func testRebatePageRequestFields(t *testing.T, path string, call func(ctx context.Context, ex *Exchange, start, end time.Time, page uint64) error) {
	t.Helper()
	for _, tc := range []struct {
		name       string
		start, end time.Time
		page       uint64
		want       url.Values
	}{
		{name: "every field", start: requestFieldsStart, end: requestFieldsEnd, page: 2, want: url.Values{"startTime": {"1793491200123"}, "endTime": {"1793577600456"}, "page": {"2"}}},
		{name: "no field", want: url.Values{}},
		{name: "a start without an end", start: requestFieldsStart, want: url.Values{"startTime": {"1793491200123"}}},
		{name: "an end without a start", end: requestFieldsEnd, want: url.Values{"endTime": {"1793577600456"}}},
		{name: "a page beyond the largest int64", page: math.MaxUint64, want: url.Values{"page": {"18446744073709551615"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testSentRequest(t, `{}`, func(ex *Exchange) error {
				return call(t.Context(), ex, tc.start, tc.end, tc.page)
			}, http.MethodGet, path, tc.want)
		})
	}
}

// testRebatePagesRequestFields checks the fields an affiliate endpoint taking an optional window, a page and a page
// size sends
func testRebatePagesRequestFields(t *testing.T, path string, call func(ctx context.Context, ex *Exchange, start, end time.Time, page, pageSize uint64) error) {
	t.Helper()
	for _, tc := range []struct {
		name           string
		start, end     time.Time
		page, pageSize uint64
		want           url.Values
	}{
		{
			name:  "every field",
			start: requestFieldsStart, end: requestFieldsEnd, page: 2, pageSize: 20,
			want: url.Values{"startTime": {"1793491200123"}, "endTime": {"1793577600456"}, "page": {"2"}, "pageSize": {"20"}},
		},
		{name: "no field", want: url.Values{}},
		{name: "a start without an end", start: requestFieldsStart, want: url.Values{"startTime": {"1793491200123"}}},
		{name: "an end without a start", end: requestFieldsEnd, want: url.Values{"endTime": {"1793577600456"}}},
		{
			name: "a page and page size beyond the largest int64",
			page: math.MaxUint64, pageSize: 1 << 63,
			want: url.Values{"page": {"18446744073709551615"}, "pageSize": {"9223372036854775808"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			testSentRequest(t, `{}`, func(ex *Exchange) error {
				return call(t.Context(), ex, tc.start, tc.end, tc.page, tc.pageSize)
			}, http.MethodGet, path, tc.want)
		})
	}
}

// testRebateVenueRefusal checks that call returns the venue's refusal of its request, answered as MEXC refuses a key
// without the endpoint's permission
func testRebateVenueRefusal(t *testing.T, call func(ctx context.Context, ex *Exchange) error) {
	t.Helper()
	const refusal = `{"code":700007,"msg":"No permission to access the endpoint"}`
	ex := newPrivateTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(refusal))
	})
	err := call(t.Context(), ex)
	require.ErrorIs(t, err, request.ErrBadStatus, "the venue's refusal must be returned")
	assert.ErrorContains(t, err, refusal, "the error should carry the venue's code and message")
}

// assertLiveRebateRecords checks a live page of rebate records is the first page and holds plausible records
func assertLiveRebateRecords(t *testing.T, result *RebateRecordDetail) {
	t.Helper()
	require.NotNil(t, result, "the rebate records must be returned")
	assert.EqualValues(t, 1, result.Page, "the page asked for should be returned")
	for i := range result.Data {
		r := &result.Data[i]
		assert.False(t, r.Asset.IsEmpty(), "every rebate should name its asset")
		assert.Contains(t, []string{"spot", "futures"}, r.Type, "every rebate should be of a type MEXC documents")
		assert.GreaterOrEqual(t, r.Rate.Float64(), 0.0, "a rebate rate should not be negative")
		assert.LessOrEqual(t, r.Rate.Float64(), 1.0, "a rebate rate should not exceed the whole fee")
		assert.GreaterOrEqual(t, r.Amount.Float64(), 0.0, "a rebate should not be negative")
		assert.NotEmpty(t, r.UID, "every rebate should name its invitee")
		assert.WithinRange(t, r.TradeTime.Time(), rebateMEXCOpened, time.Now(), "every rebated trade should be made after MEXC opened and before the call")
		assert.False(t, r.UpdateTime.Time().Before(r.TradeTime.Time()), "a rebate should be updated no earlier than its trade")
	}
}

// assertEmptyAffiliateMessage takes the message as a string, so the build fails if a Message field changes type
func assertEmptyAffiliateMessage(t *testing.T, message string) {
	t.Helper()
	assert.Empty(t, message, "a null message should decode to an empty string")
}
