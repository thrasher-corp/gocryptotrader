package mexc

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/core"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// The replies below are the venue's documented examples, as no credentials were available to record live ones. Some
// values are changed from the examples' zeros, nulls and empty strings, so that more fields' decoding is checked

func TestGetCurrencyInformation(t *testing.T) {
	t.Parallel()
	t.Run("coin decodes as a code", func(t *testing.T) {
		t.Parallel()
		var info CurrencyInformation
		require.NoError(t, json.Unmarshal([]byte(`{"coin":"usdt","networkList":[{"coin":"USDT","netWork":"TRX"}]}`), &info), "Unmarshal must not error")
		assert.True(t, info.Coin.Equal(currency.USDT), "Coin should match regardless of case")
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "capital/config/getall",
		reply: `[{"coin":"CATCHOLD","name":"SpaceCatch","networkList":[{"coin":"CATCHOLD","depositDesc":"Deposit is prohibited (forced ` +
			`deposit may result in asset loss)","depositEnable":false,"minConfirm":3360,"depositPreConfirms":120,"name":"SpaceCatch",` +
			`"network":"Arbitrum One(ARB)","withdrawEnable":true,"withdrawFee":"0","withdrawIntegerMultiple":"18","withdrawMax":"100000",` +
			`"withdrawMin":"1","sameAddress":false,"contract":"0xf0a479C9c3378638EC603b8B6B0d75903902550B","withdrawTips":null,` +
			`"depositTips":null,"netWork":"ARB"}]},{"coin":"BBC","name":"ByByeCar","networkList":[{"coin":"BBC","depositDesc":"Deposit is ` +
			`prohibited (forced deposit may result in asset loss)","depositEnable":true,"minConfirm":20,"depositPreConfirms":2,` +
			`"name":"ByByeCar","network":"Tron(TRC20)","withdrawEnable":true,"withdrawFee":"1.5","withdrawIntegerMultiple":"18",` +
			`"withdrawMax":"200000","withdrawMin":"1","sameAddress":true,"contract":"TRrkeSxEypfiTn7gU3Gg3tP756cEhK493b",` +
			`"withdrawTips":"Withdrawals take about 10 minutes","depositTips":"Deposits need 20 confirmations","netWork":"TRX"}]}]`,
	}), liveReadOnly)
	result, err := ex.GetCurrencyInformation(t.Context())
	require.NoError(t, err, "GetCurrencyInformation must not error")
	if !mockTests {
		require.NotEmpty(t, result, "GetCurrencyInformation must list the venue's currencies")
		for _, c := range result {
			require.NotNil(t, c, "a currency must not be null")
			assert.False(t, c.Coin.IsEmpty(), "every currency should name its coin")
			for _, n := range c.NetworkList {
				assert.Truef(t, n.Coin.Equal(c.Coin), "%s's %s network should name the currency's coin", c.Coin, n.Network)
				assert.GreaterOrEqualf(t, n.WithdrawFee.Float64(), 0.0, "%s's %s withdrawal fee should not be negative", c.Coin, n.Network)
				assert.GreaterOrEqualf(t, n.WithdrawMin.Float64(), 0.0, "%s's %s minimum withdrawal should not be negative", c.Coin, n.Network)
			}
		}
		assert.True(t, slices.ContainsFunc(result, func(c *CurrencyInformation) bool { return c.Coin.Equal(currency.USDT) && len(c.NetworkList) > 0 }),
			"USDT should be listed with its networks")
		return
	}
	exp := []*CurrencyInformation{
		{
			Coin: currency.NewCode("CATCHOLD"),
			Name: "SpaceCatch",
			NetworkList: []CurrencyNetwork{{
				Coin:                    currency.NewCode("CATCHOLD"),
				DepositDescription:      "Deposit is prohibited (forced deposit may result in asset loss)",
				MinConfirm:              3360,
				Name:                    "SpaceCatch",
				Network:                 "Arbitrum One(ARB)",
				WithdrawEnable:          true,
				WithdrawIntegerMultiple: 18,
				WithdrawMax:             100000,
				WithdrawMin:             1,
				Contract:                "0xf0a479C9c3378638EC603b8B6B0d75903902550B",
				NetWork:                 "ARB",
			}},
		},
		{
			Coin: currency.BBC,
			Name: "ByByeCar",
			NetworkList: []CurrencyNetwork{{
				Coin:                    currency.BBC,
				DepositDescription:      "Deposit is prohibited (forced deposit may result in asset loss)",
				DepositEnable:           true,
				MinConfirm:              20,
				Name:                    "ByByeCar",
				Network:                 "Tron(TRC20)",
				WithdrawEnable:          true,
				WithdrawFee:             1.5,
				WithdrawIntegerMultiple: 18,
				WithdrawMax:             200000,
				WithdrawMin:             1,
				SameAddress:             true,
				Contract:                "TRrkeSxEypfiTn7gU3Gg3tP756cEhK493b",
				WithdrawTips:            "Withdrawals take about 10 minutes",
				DepositTips:             "Deposits need 20 confirmations",
				NetWork:                 "TRX",
			}},
		},
	}
	assert.Equal(t, exp, result, "GetCurrencyInformation should decode every field")
}

func TestWithdrawCapital(t *testing.T) {
	t.Parallel()
	t.Run("nil request is refused", func(t *testing.T) {
		t.Parallel()
		_, err := e.WithdrawCapital(t.Context(), nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "WithdrawCapital should refuse a nil request")
	})
	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			req  *WithdrawCapitalRequest
			want url.Values
		}{
			{
				name: "every field",
				req:  &WithdrawCapitalRequest{Amount: 0.12345678, Coin: currency.USDT, WithdrawOrderID: "w1", Network: "TRC20", ContractAddress: "c1", Address: "a1", Memo: "m1", Remark: "r1"},
				want: url.Values{"amount": {"0.12345678"}, "coin": {"USDT"}, "withdrawOrderId": {"w1"}, "netWork": {"TRC20"}, "contractAddress": {"c1"}, "address": {"a1"}, "memo": {"m1"}, "remark": {"r1"}},
			},
			{
				name: "the required fields",
				req:  &WithdrawCapitalRequest{Amount: 0.12345678, Coin: currency.USDT, Address: "a1"},
				want: url.Values{"amount": {"0.12345678"}, "coin": {"USDT"}, "address": {"a1"}},
			},
			{
				name: "a remark without an order ID",
				req:  &WithdrawCapitalRequest{Amount: 0.12345678, Coin: currency.USDT, Address: "a1", Remark: "r1"},
				want: url.Values{"amount": {"0.12345678"}, "coin": {"USDT"}, "address": {"a1"}, "remark": {"r1"}},
			},
			{
				name: "a withdrawal ID alone",
				req:  &WithdrawCapitalRequest{Amount: 0.12345678, Coin: currency.USDT, Address: "a1", WithdrawOrderID: "w1"},
				want: url.Values{"amount": {"0.12345678"}, "coin": {"USDT"}, "address": {"a1"}, "withdrawOrderId": {"w1"}},
			},
			{
				name: "a network alone",
				req:  &WithdrawCapitalRequest{Amount: 0.12345678, Coin: currency.USDT, Address: "a1", Network: "TRC20"},
				want: url.Values{"amount": {"0.12345678"}, "coin": {"USDT"}, "address": {"a1"}, "netWork": {"TRC20"}},
			},
			{
				name: "a contract address alone",
				req:  &WithdrawCapitalRequest{Amount: 0.12345678, Coin: currency.USDT, Address: "a1", ContractAddress: "c1"},
				want: url.Values{"amount": {"0.12345678"}, "coin": {"USDT"}, "address": {"a1"}, "contractAddress": {"c1"}},
			},
			{
				name: "a memo without a network",
				req:  &WithdrawCapitalRequest{Amount: 0.12345678, Coin: currency.USDT, Address: "a1", Memo: "m1"},
				want: url.Values{"amount": {"0.12345678"}, "coin": {"USDT"}, "address": {"a1"}, "memo": {"m1"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `{}`, func(ex *Exchange) error {
					_, err := ex.WithdrawCapital(t.Context(), tc.req)
					return err
				}, http.MethodPost, "/api/v3/capital/withdraw", tc.want)
			})
		}
	})

	for _, tc := range []struct {
		name string
		req  *WithdrawCapitalRequest
		err  error
	}{
		{"no coin", &WithdrawCapitalRequest{Amount: 1.2, Network: "BNB", ContractAddress: "1234", Address: core.BitcoinDonationAddress, Memo: "abcd"}, currency.ErrCurrencyCodeEmpty},
		{"no address", &WithdrawCapitalRequest{Amount: 1.2, Coin: currency.BTC, Network: "BNB", Memo: "abcd"}, errAddressRequired},
		{"no amount", &WithdrawCapitalRequest{Coin: currency.BTC, Network: "BNB", ContractAddress: "1234", Address: core.BitcoinDonationAddress, Memo: "abcd"}, limits.ErrAmountBelowMin},
	} {
		t.Run(tc.name+" is refused", func(t *testing.T) {
			t.Parallel()
			_, err := newUnsentTestExchange(t).WithdrawCapital(t.Context(), tc.req)
			assert.ErrorIsf(t, err, tc.err, "WithdrawCapital should refuse a withdrawal with %s before sending it", tc.name)
		})
	}

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodPost,
		path:   "capital/withdraw",
		params: url.Values{"coin": {"BTC"}, "address": {core.BitcoinDonationAddress}, "amount": {"1.2"}, "netWork": {"BNB"}, "contractAddress": {"1234"}, "memo": {"abcd"}},
		reply:  `{"id":"7213fea8e94b4a5593d507237e5a555b"}`,
	}), liveManipulatesOrders)
	result, err := ex.WithdrawCapital(t.Context(), &WithdrawCapitalRequest{Amount: 1.2, Coin: currency.BTC, Network: "BNB", ContractAddress: "1234", Address: core.BitcoinDonationAddress, Memo: "abcd"})
	require.NoError(t, err, "WithdrawCapital must not error")
	if !mockTests {
		require.NotNil(t, result, "WithdrawCapital must return the withdrawal")
		withdrawals, err := ex.GetWithdrawalHistory(t.Context(), &WithdrawalHistoryRequest{Coin: currency.BTC})
		require.NoError(t, err, "GetWithdrawalHistory must list the withdrawal")
		i := slices.IndexFunc(withdrawals, func(w *WithdrawalInfo) bool { return w != nil && w.ID == result.ID })
		require.NotEqualf(t, -1, i, "withdrawal %s must be listed", result.ID)
		assert.Equalf(t, []string{"BTC", core.BitcoinDonationAddress, "abcd"}, []string{withdrawals[i].Coin.String(), withdrawals[i].Address, withdrawals[i].Memo},
			"withdrawal %s should carry the coin, address and memo sent", result.ID)
		return
	}
	assert.Equal(t, &IDResponse{ID: "7213fea8e94b4a5593d507237e5a555b"}, result, "WithdrawCapital should decode the withdrawal's ID")
}

func TestCancelWithdrawal(t *testing.T) {
	t.Parallel()
	_, err := newUnsentTestExchange(t).CancelWithdrawal(t.Context(), "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CancelWithdrawal must refuse an empty withdrawal ID before sending it")

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveManipulatesOrders)
		const applied = 1
		withdrawals, err := ex.GetWithdrawalHistory(t.Context(), &WithdrawalHistoryRequest{Status: applied})
		require.NoError(t, err, "GetWithdrawalHistory must list the account's applied withdrawals")
		i := slices.IndexFunc(withdrawals, func(w *WithdrawalInfo) bool { return w != nil && w.Status == applied })
		if i == -1 {
			t.Skip("the account holds no applied withdrawal to cancel")
		}
		result, err := ex.CancelWithdrawal(t.Context(), withdrawals[i].ID)
		require.NoError(t, err, "CancelWithdrawal must not error")
		assert.Equal(t, &IDResponse{ID: withdrawals[i].ID}, result, "CancelWithdrawal should return the ID of the withdrawal cancelled")
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodDelete,
		path:   "capital/withdraw",
		params: url.Values{"id": {"ca7bd51895134fb5bd749f1cf875b8af"}},
		reply:  `{"id":"ca7bd51895134fb5bd749f1cf875b8af"}`,
	}), liveUnavailable)
	result, err := ex.CancelWithdrawal(t.Context(), "ca7bd51895134fb5bd749f1cf875b8af")
	require.NoError(t, err, "CancelWithdrawal must not error")
	assert.Equal(t, &IDResponse{ID: "ca7bd51895134fb5bd749f1cf875b8af"}, result, "CancelWithdrawal should decode the cancelled withdrawal's ID")
}

func TestGetFundDepositHistory(t *testing.T) {
	t.Parallel()
	t.Run("nil request is refused", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetFundDepositHistory(t.Context(), nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "GetFundDepositHistory should refuse a nil request")
	})
	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			req  *FundDepositHistoryRequest
			want url.Values
		}{
			{
				name: "every field",
				req:  &FundDepositHistoryRequest{Coin: currency.USDT, Status: "5", StartTime: requestFieldsStart, EndTime: requestFieldsEnd, Limit: 50},
				want: url.Values{"coin": {"USDT"}, "status": {"5"}, "startTime": {"1793491200123"}, "endTime": {"1793577600456"}, "limit": {"50"}},
			},
			{
				name: "every field but the window",
				req:  &FundDepositHistoryRequest{Coin: currency.USDT, Status: "5", Limit: 50},
				want: url.Values{"coin": {"USDT"}, "status": {"5"}, "limit": {"50"}},
			},
			{
				name: "a start without an end",
				req:  &FundDepositHistoryRequest{StartTime: requestFieldsStart},
				want: url.Values{"startTime": {"1793491200123"}},
			},
			{
				name: "an end without a start",
				req:  &FundDepositHistoryRequest{EndTime: requestFieldsEnd},
				want: url.Values{"endTime": {"1793577600456"}},
			},
			{name: "a coin alone", req: &FundDepositHistoryRequest{Coin: currency.USDT}, want: url.Values{"coin": {"USDT"}}},
			{name: "a status alone", req: &FundDepositHistoryRequest{Status: "5"}, want: url.Values{"status": {"5"}}},
			{name: "a limit alone", req: &FundDepositHistoryRequest{Limit: 1}, want: url.Values{"limit": {"1"}}},
			{
				name: "a limit at or above 2^63",
				req:  &FundDepositHistoryRequest{Limit: math.MaxUint64},
				want: url.Values{"limit": {"18446744073709551615"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `[]`, func(ex *Exchange) error {
					_, err := ex.GetFundDepositHistory(t.Context(), tc.req)
					return err
				}, http.MethodGet, "/api/v3/capital/deposit/hisrec", tc.want)
			})
		}
	})

	startTime, endTime := recentWindow()
	_, err := newUnsentTestExchange(t).GetFundDepositHistory(t.Context(), &FundDepositHistoryRequest{Coin: currency.BTC, StartTime: endTime, EndTime: startTime, Limit: 10})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetFundDepositHistory must refuse a start after the end before sending it")
	testTimeOutOfRangeRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetFundDepositHistory(ctx, &FundDepositHistoryRequest{StartTime: start, EndTime: end})
		return err
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "capital/deposit/hisrec",
		params: url.Values{"coin": {"BTC"}, "startTime": {strconv.FormatInt(startTime.UnixMilli(), 10)}, "endTime": {strconv.FormatInt(endTime.UnixMilli(), 10)}, "limit": {"10"}},
		reply: `[{"amount":"50000","coin":"EOS","network":"EOS","status":5,"address":"0x20b7cf77db93d6ef1ab979c49142ec168427fdee",` +
			`"txId":"01391d1c1397ef0a3cbb3c7f99a90846f7c8c2a8dddcdcf84f46b530dede203e1bc804","insertTime":1659513342000,` +
			`"unlockConfirm":"10","confirmTimes":"241","memo":"xxyy1122"}]`,
	}), liveReadOnly)
	result, err := ex.GetFundDepositHistory(t.Context(), &FundDepositHistoryRequest{Coin: currency.BTC, StartTime: startTime, EndTime: endTime, Limit: 10})
	require.NoError(t, err, "GetFundDepositHistory must not error")
	if !mockTests {
		assert.LessOrEqual(t, len(result), 10, "GetFundDepositHistory should return no more deposits than the limit")
		for _, d := range result {
			require.NotNil(t, d, "a deposit must not be null")
			assert.Truef(t, d.Coin.Equal(currency.BTC), "deposit %s should be of the coin asked for", d.TransactionID)
			assert.WithinRangef(t, d.InsertTime.Time(), startTime, endTime, "deposit %s should be inside the requested window", d.TransactionID)
			assert.Containsf(t, []uint8{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12}, d.Status, "deposit %s should have a documented status", d.TransactionID)
			assert.Positivef(t, d.Amount.Float64(), "deposit %s should carry its amount", d.TransactionID)
		}
		return
	}
	exp := []*FundDepositInfo{{
		Amount:        50000,
		Coin:          currency.EOS,
		Network:       "EOS",
		Status:        5,
		Address:       "0x20b7cf77db93d6ef1ab979c49142ec168427fdee",
		TransactionID: "01391d1c1397ef0a3cbb3c7f99a90846f7c8c2a8dddcdcf84f46b530dede203e1bc804",
		UnlockConfirm: "10",
		Memo:          "xxyy1122",
		InsertTime:    types.Time(time.UnixMilli(1659513342000)),
		ConfirmTimes:  "241",
	}}
	assert.Equal(t, exp, result, "GetFundDepositHistory should decode every field")
}

func TestGetWithdrawalHistory(t *testing.T) {
	t.Parallel()
	t.Run("nil request is refused", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetWithdrawalHistory(t.Context(), nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "GetWithdrawalHistory should refuse a nil request")
	})
	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			req  *WithdrawalHistoryRequest
			want url.Values
		}{
			{
				name: "every field",
				req:  &WithdrawalHistoryRequest{Coin: currency.USDT, StartTime: requestFieldsStart, EndTime: requestFieldsEnd, Status: 7, Limit: 50},
				want: url.Values{"coin": {"USDT"}, "startTime": {"1793491200123"}, "endTime": {"1793577600456"}, "status": {"7"}, "limit": {"50"}},
			},
			{
				name: "every field but the window",
				req:  &WithdrawalHistoryRequest{Coin: currency.USDT, Status: 7, Limit: 50},
				want: url.Values{"coin": {"USDT"}, "status": {"7"}, "limit": {"50"}},
			},
			{
				name: "a start without an end",
				req:  &WithdrawalHistoryRequest{StartTime: requestFieldsStart},
				want: url.Values{"startTime": {"1793491200123"}},
			},
			{
				name: "an end without a start",
				req:  &WithdrawalHistoryRequest{EndTime: requestFieldsEnd},
				want: url.Values{"endTime": {"1793577600456"}},
			},
			{name: "a status alone", req: &WithdrawalHistoryRequest{Status: 7}, want: url.Values{"status": {"7"}}},
			{name: "a limit alone", req: &WithdrawalHistoryRequest{Limit: 1}, want: url.Values{"limit": {"1"}}},
			{
				name: "a limit at or above 2^63",
				req:  &WithdrawalHistoryRequest{Limit: math.MaxUint64},
				want: url.Values{"limit": {"18446744073709551615"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `[]`, func(ex *Exchange) error {
					_, err := ex.GetWithdrawalHistory(t.Context(), tc.req)
					return err
				}, http.MethodGet, "/api/v3/capital/withdraw/history", tc.want)
			})
		}
	})

	startTime, endTime := recentWindow()
	_, err := newUnsentTestExchange(t).GetWithdrawalHistory(t.Context(), &WithdrawalHistoryRequest{Coin: currency.USDT, StartTime: endTime, EndTime: startTime, Limit: 10})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetWithdrawalHistory must refuse a start after the end before sending it")
	testTimeOutOfRangeRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetWithdrawalHistory(ctx, &WithdrawalHistoryRequest{StartTime: start, EndTime: end})
		return err
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "capital/withdraw/history",
		params: url.Values{
			"coin":      {"USDT"},
			"status":    {"1"},
			"startTime": {strconv.FormatInt(startTime.UnixMilli(), 10)},
			"endTime":   {strconv.FormatInt(endTime.UnixMilli(), 10)},
			"limit":     {"100"},
		},
		reply: `[{"id":"bb17a2d452684f00a523c015d512a341","txId":"0x4e0dc7a5a7b6b1b7c3a2e5ad5b6e0f7d5c0b9f2bb3d8d6e3f7a2f0c1e9d4b6a3",` +
			`"coin":"EOS","network":"EOS","address":"zzqqqqqqqqqq","amount":"10","transferType":1,"status":3,"transactionFee":"0.1",` +
			`"confirmNo":12,"applyTime":1665300874000,"remark":"payout","memo":"MX10086",` +
			`"transHash":"0x0ced593b8b5adc9f600334d0d7335456a7ed772ea5547beda7ffc4f33a065c","updateTime":1712134082000,` +
			`"coinId":"128f589271cb495b03e71e6323eb7be","vcoinId":"af42c6414b9a46c8869ce30fd51660f"}]`,
	}), liveReadOnly)
	result, err := ex.GetWithdrawalHistory(t.Context(), &WithdrawalHistoryRequest{Coin: currency.USDT, StartTime: startTime, EndTime: endTime, Status: 1, Limit: 100})
	require.NoError(t, err, "GetWithdrawalHistory must not error")
	if !mockTests {
		assert.LessOrEqual(t, len(result), 100, "GetWithdrawalHistory should return no more withdrawals than the limit")
		for _, w := range result {
			require.NotNil(t, w, "a withdrawal must not be null")
			assert.Truef(t, w.Coin.Equal(currency.USDT), "withdrawal %s should be of the coin asked for", w.ID)
			assert.Equalf(t, uint8(1), w.Status, "withdrawal %s should have the status asked for", w.ID)
			assert.WithinRangef(t, w.ApplyTime.Time(), startTime, endTime, "withdrawal %s should be inside the requested window", w.ID)
			assert.Containsf(t, []uint8{0, 1}, w.TransferType, "withdrawal %s should be an outside or an inside transfer", w.ID)
			assert.Positivef(t, w.Amount.Float64(), "withdrawal %s should carry its amount", w.ID)
		}
		return
	}
	exp := []*WithdrawalInfo{{
		ID:              "bb17a2d452684f00a523c015d512a341",
		TransactionID:   "0x4e0dc7a5a7b6b1b7c3a2e5ad5b6e0f7d5c0b9f2bb3d8d6e3f7a2f0c1e9d4b6a3",
		Coin:            currency.EOS,
		Network:         "EOS",
		Address:         "zzqqqqqqqqqq",
		TransferType:    1,
		Status:          3,
		ConfirmNumber:   12.0,
		Remark:          "payout",
		Memo:            "MX10086",
		TransactionHash: "0x0ced593b8b5adc9f600334d0d7335456a7ed772ea5547beda7ffc4f33a065c",
		CoinID:          "128f589271cb495b03e71e6323eb7be",
		VcoinID:         "af42c6414b9a46c8869ce30fd51660f",
		TransactionFee:  0.1,
		Amount:          10,
		ApplyTime:       types.Time(time.UnixMilli(1665300874000)),
		UpdateTime:      types.Time(time.UnixMilli(1712134082000)),
	}}
	assert.Equal(t, exp, result, "GetWithdrawalHistory should decode every field")
}

func TestGenerateDepositAddress(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		coin    currency.Code
		network string
		err     error
	}{
		{"no coin", currency.EMPTYCODE, "TRC20", currency.ErrCurrencyCodeEmpty},
		{"no network", currency.USDT, "", errNetworkNameRequired},
	} {
		t.Run(tc.name+" is refused", func(t *testing.T) {
			t.Parallel()
			_, err := newUnsentTestExchange(t).GenerateDepositAddress(t.Context(), tc.coin, tc.network)
			assert.ErrorIsf(t, err, tc.err, "GenerateDepositAddress should refuse an address with %s before sending it", tc.name)
		})
	}

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodPost,
		path:   "capital/deposit/address",
		params: url.Values{"coin": {"USDT"}, "network": {"TRC20"}},
		reply: `[{"coin":"USDT","network":"TRC20","address":"TXobiKkdciupZrhdvZyTSSLjE8CmZAufS","tag":null},` +
			`{"coin":"EOS","network":"EOS","address":"zzqqqqqqqqqq","memo":"MX10068"}]`,
	}), liveManipulatesOrders)
	result, err := ex.GenerateDepositAddress(t.Context(), currency.USDT, "TRC20")
	require.NoError(t, err, "GenerateDepositAddress must not error")
	if !mockTests {
		require.NotEmpty(t, result, "GenerateDepositAddress must return the address generated")
		for _, a := range result {
			require.NotNil(t, a, "an address must not be null")
			assert.Equalf(t, []string{"USDT", "TRC20"}, []string{a.Coin.String(), a.Network}, "address %s should be of the coin and network asked for", a.Address)
			assert.NotEmpty(t, a.Address, "every address should carry the address to deposit to")
		}
		return
	}
	exp := []*DepositAddressInfo{
		{Coin: currency.USDT, Network: "TRC20", Address: "TXobiKkdciupZrhdvZyTSSLjE8CmZAufS"},
		{Coin: currency.EOS, Network: "EOS", Address: "zzqqqqqqqqqq", Memo: "MX10068"},
	}
	assert.Equal(t, exp, result, "GenerateDepositAddress should decode every address")
}

func TestGetDepositAddressOfCoin(t *testing.T) {
	t.Parallel()
	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			network string
			want    url.Values
		}{
			{name: "a coin and a network", network: "ERC20", want: url.Values{"coin": {"USDT"}, "network": {"ERC20"}}},
			{name: "a coin alone", want: url.Values{"coin": {"USDT"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `[]`, func(ex *Exchange) error {
					_, err := ex.GetDepositAddressOfCoin(t.Context(), currency.USDT, tc.network)
					return err
				}, http.MethodGet, "/api/v3/capital/deposit/address", tc.want)
			})
		}
	})

	_, err := newUnsentTestExchange(t).GetDepositAddressOfCoin(t.Context(), currency.EMPTYCODE, "")
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetDepositAddressOfCoin must refuse an empty coin before sending it")

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "capital/deposit/address",
		params: url.Values{"coin": {"USDT"}, "network": {"ERC20"}},
		reply: `[{"coin":"USDT","network":"TRC20","address":"TXobiKkdciupZrhdvZyTSSLjE8CmZAufS","memo":null},` +
			`{"coin":"USDT","network":"BEP20(BSC)","address":"0xebe4804f7ecc22d5011c42e6ea1f2e6c891d89b","memo":null},` +
			`{"coin":"USDT","network":"ERC20","address":"0x3f4d1f43761b52fd594e5a77cd83cab6955e85b","memo":null}]`,
	}), liveReadOnly)
	result, err := ex.GetDepositAddressOfCoin(t.Context(), currency.USDT, "ERC20")
	require.NoError(t, err, "GetDepositAddressOfCoin must not error")
	if !mockTests {
		require.NotEmpty(t, result, "GetDepositAddressOfCoin must return the coin's address")
		for _, a := range result {
			require.NotNil(t, a, "an address must not be null")
			assert.Equalf(t, []string{"USDT", "ERC20"}, []string{a.Coin.String(), a.Network}, "address %s should be of the coin and network asked for", a.Address)
			assert.NotEmpty(t, a.Address, "every address should carry the address to deposit to")
		}
		return
	}
	exp := []*DepositAddressInfo{
		{Coin: currency.USDT, Network: "TRC20", Address: "TXobiKkdciupZrhdvZyTSSLjE8CmZAufS"},
		{Coin: currency.USDT, Network: "BEP20(BSC)", Address: "0xebe4804f7ecc22d5011c42e6ea1f2e6c891d89b"},
		{Coin: currency.USDT, Network: "ERC20", Address: "0x3f4d1f43761b52fd594e5a77cd83cab6955e85b"},
	}
	assert.Equal(t, exp, result, "GetDepositAddressOfCoin should decode every address")
}

func TestGetWithdrawalAddress(t *testing.T) {
	t.Parallel()
	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name        string
			coin        currency.Code
			page, limit uint64
			want        url.Values
		}{
			{name: "every field", coin: currency.USDT, page: 2, limit: 20, want: url.Values{"coin": {"USDT"}, "page": {"2"}, "limit": {"20"}}},
			{name: "a coin alone", coin: currency.USDT, want: url.Values{"coin": {"USDT"}}},
			{name: "a page alone", page: 1, want: url.Values{"page": {"1"}}},
			{name: "a limit alone", limit: 1, want: url.Values{"limit": {"1"}}},
			{name: "no field", want: url.Values{}},
			{name: "a page and a limit at or above 2^63", page: math.MaxUint64, limit: math.MaxUint64, want: url.Values{"page": {"18446744073709551615"}, "limit": {"18446744073709551615"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `{}`, func(ex *Exchange) error {
					_, err := ex.GetWithdrawalAddress(t.Context(), tc.coin, tc.page, tc.limit)
					return err
				}, http.MethodGet, "/api/v3/capital/withdraw/address", tc.want)
			})
		}
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "capital/withdraw/address",
		params: url.Values{"coin": {"USDT"}, "page": {"1"}, "limit": {"10"}},
		reply: `{"data":[{"coin":"USDT","network":"TRC20","address":"TArGWdTApuuZtiWMjupXqbZqQYsBTy126o","addressTag":"test",` +
			`"memo":"MX10086"},{"coin":"USDT","network":"BEP20(BSC)","address":"0xa82898C70BeB5E1b1621fdA62fD17Ba27227BBC5",` +
			`"addressTag":"usdt","memo":null}],"totalRecords":2,"page":1,"totalPageNum":1}`,
	}), liveReadOnly)
	result, err := ex.GetWithdrawalAddress(t.Context(), currency.USDT, 1, 10)
	require.NoError(t, err, "GetWithdrawalAddress must not error")
	if !mockTests {
		require.NotNil(t, result, "GetWithdrawalAddress must return a page")
		assert.Equal(t, uint64(1), result.Page, "GetWithdrawalAddress should return the page asked for")
		assert.LessOrEqual(t, len(result.Data), 10, "GetWithdrawalAddress should return no more addresses than the limit")
		assert.GreaterOrEqual(t, result.TotalRecords, uint64(len(result.Data)), "the total should count at least the addresses returned")
		for _, a := range result.Data {
			assert.Truef(t, a.Coin.Equal(currency.USDT), "address %s should be of the coin asked for", a.Address)
			assert.NotEmpty(t, a.Address, "every address should carry the address to withdraw to")
		}
		return
	}
	exp := &WithdrawalAddressesDetail{
		Data: []WithdrawalAddressTag{
			{Coin: currency.USDT, Network: "TRC20", Address: "TArGWdTApuuZtiWMjupXqbZqQYsBTy126o", AddressTag: "test", Memo: "MX10086"},
			{Coin: currency.USDT, Network: "BEP20(BSC)", Address: "0xa82898C70BeB5E1b1621fdA62fD17Ba27227BBC5", AddressTag: "usdt"},
		},
		TotalRecords:    2,
		Page:            1,
		TotalPageNumber: 1,
	}
	assert.Equal(t, exp, result, "GetWithdrawalAddress should decode the page")
}

func TestTransferAccountTypeValidate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		account TransferAccountType
		err     error
		// quoted refusals name the account refused
		quoted bool
	}{
		{name: "SPOT is accepted", account: TransferAccountSpot},
		{name: "FUTURES is accepted", account: TransferAccountFutures},
		{name: "OTC is accepted", account: TransferAccountOTC},
		{name: "an empty account is required", err: errAccountTypeRequired},
		{name: "a lower-case account is refused", account: "spot", err: errInvalidTransferAccountType, quoted: true},
		{name: "an undocumented account is refused", account: "ISOLATED_MARGIN", err: errInvalidTransferAccountType, quoted: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.account.validate()
			require.ErrorIsf(t, err, tc.err, "validate must return the expected error for %q", tc.account)
			if tc.quoted {
				assert.EqualErrorf(t, err, tc.err.Error()+": "+strconv.Quote(string(tc.account)), "the refusal of %q should quote the account", tc.account)
			}
		})
	}
}

func TestUserUniversalTransfer(t *testing.T) {
	t.Parallel()
	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name     string
			from, to TransferAccountType
			ccy      currency.Code
			amount   float64
			want     url.Values
		}{
			{
				name: "futures to spot",
				from: TransferAccountFutures, to: TransferAccountSpot, ccy: currency.USDT, amount: 1000,
				want: url.Values{"fromAccountType": {"FUTURES"}, "toAccountType": {"SPOT"}, "asset": {"USDT"}, "amount": {"1000"}},
			},
			{
				name: "spot to OTC",
				from: TransferAccountSpot, to: TransferAccountOTC, ccy: currency.USDT, amount: 0.12345678,
				want: url.Values{"fromAccountType": {"SPOT"}, "toAccountType": {"OTC"}, "asset": {"USDT"}, "amount": {"0.12345678"}},
			},
			{
				name: "OTC to futures",
				from: TransferAccountOTC, to: TransferAccountFutures, ccy: currency.BTC, amount: 0.5,
				want: url.Values{"fromAccountType": {"OTC"}, "toAccountType": {"FUTURES"}, "asset": {"BTC"}, "amount": {"0.5"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `[]`, func(ex *Exchange) error {
					_, err := ex.UserUniversalTransfer(t.Context(), tc.from, tc.to, tc.ccy, tc.amount)
					return err
				}, http.MethodPost, "/api/v3/capital/transfer", tc.want)
			})
		}
	})

	for _, tc := range []struct {
		name     string
		from, to TransferAccountType
		ccy      currency.Code
		amount   float64
		err      error
		// prefix names the side of a refused account
		prefix string
	}{
		{name: "an empty from account", to: TransferAccountSpot, ccy: currency.USDT, amount: 1000, err: errAccountTypeRequired, prefix: "fromAccountType: "},
		{name: "an empty to account", from: TransferAccountFutures, ccy: currency.USDT, amount: 1000, err: errAccountTypeRequired, prefix: "toAccountType: "},
		{name: "an undocumented from account", from: "spot", to: TransferAccountFutures, ccy: currency.USDT, amount: 1000, err: errInvalidTransferAccountType, prefix: "fromAccountType: "},
		{name: "an undocumented to account", from: TransferAccountFutures, to: "ISOLATED_MARGIN", ccy: currency.USDT, amount: 1000, err: errInvalidTransferAccountType, prefix: "toAccountType: "},
		{name: "no currency", from: TransferAccountFutures, to: TransferAccountSpot, ccy: currency.EMPTYCODE, amount: 1000, err: currency.ErrCurrencyCodeEmpty},
		{name: "no amount", from: TransferAccountFutures, to: TransferAccountSpot, ccy: currency.USDT, err: limits.ErrAmountBelowMin},
	} {
		t.Run(tc.name+" is refused", func(t *testing.T) {
			t.Parallel()
			_, err := newUnsentTestExchange(t).UserUniversalTransfer(t.Context(), tc.from, tc.to, tc.ccy, tc.amount)
			require.ErrorIsf(t, err, tc.err, "UserUniversalTransfer must refuse a transfer with %s before sending it", tc.name)
			if tc.prefix != "" {
				assert.Truef(t, strings.HasPrefix(err.Error(), tc.prefix), "the refusal %q should name the account's side", err)
			}
		})
	}

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodPost,
		path:   "capital/transfer",
		params: url.Values{"fromAccountType": {"FUTURES"}, "toAccountType": {"SPOT"}, "asset": {"USDT"}, "amount": {"1000"}},
		reply:  `[{"tranId":"c45d800a47ba4cbc876a5cd29388319"}]`,
	}), liveManipulatesOrders)
	result, err := ex.UserUniversalTransfer(t.Context(), TransferAccountFutures, TransferAccountSpot, currency.USDT, 1000)
	require.NoError(t, err, "UserUniversalTransfer must not error")
	if !mockTests {
		require.Len(t, result, 1, "UserUniversalTransfer must return the transfer")
		require.NotNil(t, result[0], "the transfer must not be null")
		transfer, err := ex.GetUniversalTransferDetailByID(t.Context(), result[0].TransactionID)
		require.NoError(t, err, "GetUniversalTransferDetailByID must read the transfer back")
		require.NotNil(t, transfer, "GetUniversalTransferDetailByID must return the transfer")
		assert.Equal(t, []any{result[0].TransactionID, "USDT", 1000.0, "FUTURES", "SPOT"},
			[]any{transfer.TransactionID, transfer.Asset.String(), transfer.Amount.Float64(), transfer.FromAccountType, transfer.ToAccountType},
			"the transfer should carry the asset, amount and accounts sent")
		return
	}
	assert.Equal(t, []*UserUniversalTransferResponse{{TransactionID: "c45d800a47ba4cbc876a5cd29388319"}}, result, "UserUniversalTransfer should decode the transfer's ID")
}

func TestGetUniversalTransferHistory(t *testing.T) {
	t.Parallel()
	t.Run("nil request is refused", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetUniversalTransferHistory(t.Context(), nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "GetUniversalTransferHistory should refuse a nil request")
	})
	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			req  *UniversalTransferHistoryRequest
			want url.Values
		}{
			{
				name: "every field",
				req:  &UniversalTransferHistoryRequest{FromAccountType: TransferAccountSpot, ToAccountType: TransferAccountFutures, StartTime: requestFieldsStart, EndTime: requestFieldsEnd, Page: 2, Size: 20},
				want: url.Values{"fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "startTime": {"1793491200123"}, "endTime": {"1793577600456"}, "page": {"2"}, "size": {"20"}},
			},
			{
				name: "every field but the window",
				req:  &UniversalTransferHistoryRequest{FromAccountType: TransferAccountSpot, ToAccountType: TransferAccountFutures, Page: 2, Size: 20},
				want: url.Values{"fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "page": {"2"}, "size": {"20"}},
			},
			{
				name: "a start without an end",
				req:  &UniversalTransferHistoryRequest{FromAccountType: TransferAccountSpot, ToAccountType: TransferAccountFutures, StartTime: requestFieldsStart},
				want: url.Values{"fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "startTime": {"1793491200123"}},
			},
			{
				name: "an end without a start",
				req:  &UniversalTransferHistoryRequest{FromAccountType: TransferAccountSpot, ToAccountType: TransferAccountFutures, EndTime: requestFieldsEnd},
				want: url.Values{"fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "endTime": {"1793577600456"}},
			},
			{
				name: "OTC to spot",
				req:  &UniversalTransferHistoryRequest{FromAccountType: TransferAccountOTC, ToAccountType: TransferAccountSpot},
				want: url.Values{"fromAccountType": {"OTC"}, "toAccountType": {"SPOT"}},
			},
			{
				name: "futures to OTC",
				req:  &UniversalTransferHistoryRequest{FromAccountType: TransferAccountFutures, ToAccountType: TransferAccountOTC},
				want: url.Values{"fromAccountType": {"FUTURES"}, "toAccountType": {"OTC"}},
			},
			{
				name: "a page alone",
				req:  &UniversalTransferHistoryRequest{FromAccountType: TransferAccountSpot, ToAccountType: TransferAccountFutures, Page: 1},
				want: url.Values{"fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "page": {"1"}},
			},
			{
				name: "a size alone",
				req:  &UniversalTransferHistoryRequest{FromAccountType: TransferAccountSpot, ToAccountType: TransferAccountFutures, Size: 1},
				want: url.Values{"fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "size": {"1"}},
			},
			{
				name: "a page and a size at or above 2^63",
				req:  &UniversalTransferHistoryRequest{FromAccountType: TransferAccountSpot, ToAccountType: TransferAccountFutures, Page: math.MaxUint64, Size: math.MaxUint64},
				want: url.Values{"fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "page": {"18446744073709551615"}, "size": {"18446744073709551615"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `{}`, func(ex *Exchange) error {
					_, err := ex.GetUniversalTransferHistory(t.Context(), tc.req)
					return err
				}, http.MethodGet, "/api/v3/capital/transfer", tc.want)
			})
		}
	})

	startTime, endTime := recentWindow()
	for _, tc := range []struct {
		name string
		req  *UniversalTransferHistoryRequest
		err  error
		// prefix names the side of a refused account
		prefix string
	}{
		{
			name:   "an empty from account",
			req:    &UniversalTransferHistoryRequest{ToAccountType: TransferAccountFutures, StartTime: startTime, EndTime: endTime, Size: 10},
			err:    errAccountTypeRequired,
			prefix: "fromAccountType: ",
		},
		{
			name:   "an empty to account",
			req:    &UniversalTransferHistoryRequest{FromAccountType: TransferAccountSpot, StartTime: startTime, EndTime: endTime, Size: 10},
			err:    errAccountTypeRequired,
			prefix: "toAccountType: ",
		},
		{
			name:   "an undocumented from account",
			req:    &UniversalTransferHistoryRequest{FromAccountType: "spot", ToAccountType: TransferAccountFutures, StartTime: startTime, EndTime: endTime, Size: 10},
			err:    errInvalidTransferAccountType,
			prefix: "fromAccountType: ",
		},
		{
			name:   "an undocumented to account",
			req:    &UniversalTransferHistoryRequest{FromAccountType: TransferAccountSpot, ToAccountType: "ISOLATED_MARGIN", StartTime: startTime, EndTime: endTime, Size: 10},
			err:    errInvalidTransferAccountType,
			prefix: "toAccountType: ",
		},
		{
			name: "a start after the end",
			req:  &UniversalTransferHistoryRequest{FromAccountType: TransferAccountSpot, ToAccountType: TransferAccountFutures, StartTime: endTime, EndTime: startTime, Size: 10},
			err:  common.ErrStartAfterEnd,
		},
	} {
		t.Run(tc.name+" is refused", func(t *testing.T) {
			t.Parallel()
			_, err := newUnsentTestExchange(t).GetUniversalTransferHistory(t.Context(), tc.req)
			require.ErrorIsf(t, err, tc.err, "GetUniversalTransferHistory must refuse a request with %s before sending it", tc.name)
			if tc.prefix != "" {
				assert.Truef(t, strings.HasPrefix(err.Error(), tc.prefix), "the refusal %q should name the account's side", err)
			}
		})
	}
	testTimeOutOfRangeRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetUniversalTransferHistory(ctx, &UniversalTransferHistoryRequest{FromAccountType: TransferAccountSpot, ToAccountType: TransferAccountFutures, StartTime: start, EndTime: end})
		return err
	})

	// The documented example wraps the page in an array; the method decodes the page alone, the shape of ccxt's example
	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "capital/transfer",
		params: url.Values{
			"fromAccountType": {"SPOT"},
			"toAccountType":   {"FUTURES"},
			"startTime":       {strconv.FormatInt(startTime.UnixMilli(), 10)},
			"endTime":         {strconv.FormatInt(endTime.UnixMilli(), 10)},
			"page":            {"1"},
			"size":            {"100"},
		},
		reply: `{"rows":[{"tranId":"11945860693","clientTranId":"test","asset":"BTC","amount":"0.1","fromAccountType":"SPOT",` +
			`"toAccountType":"FUTURE","fromSymbol":"SPOT","toSymbol":"FUTURE","status":"SUCCESS","timestamp":1544433325000},` +
			`{"tranId":"11945860693","clientTranId":"test","asset":"BTC","amount":"0.1","fromAccountType":"SPOT",` +
			`"toAccountType":"FUTURE","fromSymbol":"SPOT","toSymbol":"FUTURE","status":"SUCCESS","timestamp":1544433325000}],"total":2}`,
	}), liveReadOnly)
	result, err := ex.GetUniversalTransferHistory(t.Context(), &UniversalTransferHistoryRequest{FromAccountType: TransferAccountSpot, ToAccountType: TransferAccountFutures, StartTime: startTime, EndTime: endTime, Page: 1, Size: 100})
	require.NoError(t, err, "GetUniversalTransferHistory must not error")
	if !mockTests {
		require.NotNil(t, result, "GetUniversalTransferHistory must return a page")
		assert.LessOrEqual(t, len(result.Rows), 100, "GetUniversalTransferHistory should return no more transfers than the size")
		assert.GreaterOrEqual(t, result.Total, uint64(len(result.Rows)), "the total should count at least the transfers returned")
		for _, r := range result.Rows {
			require.NotNil(t, r, "a transfer must not be null")
			assert.Equalf(t, "SPOT", r.FromAccountType, "transfer %s should be from the account asked for", r.TransactionID)
			// The documented history names the futures account FUTURE, where a transfer read by its ID names it FUTURES
			assert.Containsf(t, []string{"FUTURES", "FUTURE"}, r.ToAccountType, "transfer %s should be to the account asked for", r.TransactionID)
			assert.WithinRangef(t, r.Timestamp.Time(), startTime, endTime, "transfer %s should be inside the requested window", r.TransactionID)
		}
		return
	}
	documented := &UniversalTransferHistoryData{
		TransactionID:       "11945860693",
		ClientTransactionID: "test",
		Asset:               currency.BTC,
		Amount:              0.1,
		FromAccountType:     "SPOT",
		ToAccountType:       "FUTURE",
		FromSymbol:          "SPOT",
		ToSymbol:            "FUTURE",
		Status:              "SUCCESS",
		Timestamp:           types.Time(time.UnixMilli(1544433325000)),
	}
	exp := &UniversalTransferHistoryResponse{Rows: []*UniversalTransferHistoryData{documented, documented}, Total: 2}
	assert.Equal(t, exp, result, "GetUniversalTransferHistory should decode the page")
}

func TestGetUniversalTransferDetailByID(t *testing.T) {
	t.Parallel()
	_, err := newUnsentTestExchange(t).GetUniversalTransferDetailByID(t.Context(), "")
	require.ErrorIs(t, err, errTransactionIDRequired, "GetUniversalTransferDetailByID must refuse an empty transfer ID before sending it")

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		ex := liveExchange(t, liveReadOnly)
		var listed *UniversalTransferHistoryData
		for _, accounts := range [][2]TransferAccountType{{TransferAccountSpot, TransferAccountFutures}, {TransferAccountFutures, TransferAccountSpot}} {
			// Without a window the venue lists the last seven days' transfers
			page, err := ex.GetUniversalTransferHistory(t.Context(), &UniversalTransferHistoryRequest{FromAccountType: accounts[0], ToAccountType: accounts[1], Size: 1})
			skipIfAccountCannot(t, err)
			require.NoError(t, err, "GetUniversalTransferHistory must list the account's transfers")
			require.NotNil(t, page, "GetUniversalTransferHistory must return a page")
			if len(page.Rows) > 0 && page.Rows[0] != nil {
				listed = page.Rows[0]
				break
			}
		}
		if listed == nil {
			t.Skip("the account made no transfer between spot and futures in the last seven days to read back")
		}
		result, err := ex.GetUniversalTransferDetailByID(t.Context(), listed.TransactionID)
		skipIfAccountCannot(t, err)
		require.NoError(t, err, "GetUniversalTransferDetailByID must not error")
		require.NotNil(t, result, "GetUniversalTransferDetailByID must return the transfer")
		assert.Equal(t, []any{listed.TransactionID, listed.Asset, listed.Amount, listed.Timestamp.Time()}, []any{result.TransactionID, result.Asset, result.Amount, result.Timestamp.Time()},
			"the transfer read by its ID should be the one listed")
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "capital/transfer/tranId",
		params: url.Values{"tranId": {"cb28c88cd20c42819e4d5148d5fb5742"}},
		reply: `{"tranId":"cb28c88cd20c42819e4d5148d5fb5742","clientTranId":"test","asset":"USDT","amount":"10","fromAccountType":"SPOT",` +
			`"toAccountType":"FUTURES","symbol":null,"status":"SUCCESS","timestamp":1678603205000}`,
	}), liveUnavailable)
	result, err := ex.GetUniversalTransferDetailByID(t.Context(), "cb28c88cd20c42819e4d5148d5fb5742")
	require.NoError(t, err, "GetUniversalTransferDetailByID must not error")
	exp := &UniversalTransferHistoryData{
		TransactionID:       "cb28c88cd20c42819e4d5148d5fb5742",
		ClientTransactionID: "test",
		Asset:               currency.USDT,
		Amount:              10,
		FromAccountType:     "SPOT",
		ToAccountType:       "FUTURES",
		Status:              "SUCCESS",
		Timestamp:           types.Time(time.UnixMilli(1678603205000)),
	}
	assert.Equal(t, exp, result, "GetUniversalTransferDetailByID should decode every field")
}

func TestGetAssetThatCanBeConvertedintoMX(t *testing.T) {
	t.Parallel()
	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "capital/convert/list",
		reply: `[{"convertMx":"0.000009","convertUsdt":"0.000009","balance":"0.000441","asset":"USDT","code":"30021","message":"xxxxxxx"},` +
			`{"convertMx":"0.000009","convertUsdt":"0.000009","balance":"0.000441","asset":"BTC","code":"30021","message":"xxxxxxx"}]`,
	}), liveReadOnly)
	result, err := ex.GetAssetThatCanBeConvertedintoMX(t.Context())
	require.NoError(t, err, "GetAssetThatCanBeConvertedintoMX must not error")
	if !mockTests {
		for _, a := range result {
			require.NotNil(t, a, "an asset must not be null")
			assert.False(t, a.Asset.IsEmpty(), "every asset should be named")
			assert.GreaterOrEqualf(t, a.Balance.Float64(), 0.0, "%s's convertible balance should not be negative", a.Asset)
			assert.GreaterOrEqualf(t, a.CommissionFeeMX.Float64(), 0.0, "%s's MX amount should not be negative", a.Asset)
			assert.GreaterOrEqualf(t, a.CommissionFeeUSDT.Float64(), 0.0, "%s's USDT amount should not be negative", a.Asset)
		}
		return
	}
	exp := []*AssetConvertableToMX{
		{CommissionFeeMX: 0.000009, CommissionFeeUSDT: 0.000009, Balance: 0.000441, Asset: currency.USDT, Code: "30021", Message: "xxxxxxx"},
		{CommissionFeeMX: 0.000009, CommissionFeeUSDT: 0.000009, Balance: 0.000441, Asset: currency.BTC, Code: "30021", Message: "xxxxxxx"},
	}
	assert.Equal(t, exp, result, "GetAssetThatCanBeConvertedintoMX should decode every asset")
}

func TestDustConvert(t *testing.T) {
	t.Parallel()
	// Sends the assets to convert as one comma separated list, as the venue takes them, for up to the 15 assets it
	// accepts in one call.
	t.Run("assets are joined", func(t *testing.T) {
		t.Parallel()
		var got []string
		var mu sync.Mutex
		ex := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mu.Lock()
			got = append(got, r.URL.Query().Get("asset"))
			mu.Unlock()
			_, _ = w.Write([]byte(`{"successList":[],"failedList":[],"totalConvert":"0","convertFee":"0"}`))
		}))
		fifteen := make([]currency.Code, 15)
		codes := make([]string, 15)
		for i := range fifteen {
			codes[i] = "C" + strconv.Itoa(i)
			fifteen[i] = currency.NewCode(codes[i])
		}
		want := make([]string, 0, 3)
		for _, tc := range []struct {
			assets []currency.Code
			want   string
		}{
			{[]currency.Code{currency.BTC}, "BTC"},
			{[]currency.Code{currency.BTC, currency.ETH}, "BTC,ETH"},
			{fifteen, strings.Join(codes, ",")},
		} {
			_, err := ex.DustConvert(t.Context(), tc.assets)
			require.NoErrorf(t, err, "DustConvert must not error for %s", tc.want)
			want = append(want, tc.want)
		}
		assert.Equal(t, want, got, "the assets should be sent as one comma separated list")
	})

	for _, tc := range []struct {
		name   string
		assets []currency.Code
		err    error
	}{
		{"no asset", []currency.Code{}, currency.ErrCurrencyCodeEmpty},
		{"an empty asset", []currency.Code{currency.EMPTYCODE, currency.ETH}, currency.ErrCurrencyCodeEmpty},
		{"an empty asset after another", []currency.Code{currency.BTC, currency.EMPTYCODE}, currency.ErrCurrencyCodeEmpty},
		{"a 16th asset", make([]currency.Code, 16), errTooManyDustAssets},
	} {
		t.Run(tc.name+" is refused", func(t *testing.T) {
			t.Parallel()
			_, err := newUnsentTestExchange(t).DustConvert(t.Context(), tc.assets)
			assert.ErrorIsf(t, err, tc.err, "DustConvert should refuse a conversion with %s before sending it", tc.name)
		})
	}

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodPost,
		path:   "capital/convert",
		params: url.Values{"asset": {"BTC,ETH"}},
		reply:  `{"successList":["ALGO","OMG"],"failedList":[],"totalConvert":"0.07085578","convertFee":"0.00071571"}`,
	}), liveManipulatesOrders)
	result, err := ex.DustConvert(t.Context(), []currency.Code{currency.BTC, currency.ETH})
	require.NoError(t, err, "DustConvert must not error")
	if !mockTests {
		require.NotNil(t, result, "DustConvert must return the conversion")
		asked := []currency.Code{currency.BTC, currency.ETH}
		for _, converted := range result.SuccessList {
			assert.Containsf(t, asked, converted, "converted asset %s should be one asked for", converted)
		}
		for _, failed := range result.FailedList {
			assert.Containsf(t, asked, failed.Asset, "unconverted asset %s should be one asked for", failed.Asset)
		}
		assert.GreaterOrEqual(t, result.TotalConvert.Float64(), 0.0, "the MX converted should not be negative")
		assert.GreaterOrEqual(t, result.ConvertFee.Float64(), 0.0, "the conversion fee should not be negative")
		return
	}
	exp := &DustConvertResponse{
		SuccessList:  []currency.Code{currency.ALGO, currency.OMG},
		FailedList:   []DustAssetConversionFailResponse{},
		TotalConvert: 0.07085578,
		ConvertFee:   0.00071571,
	}
	assert.Equal(t, exp, result, "DustConvert should decode every field")
}

func TestDustLog(t *testing.T) {
	t.Parallel()
	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name        string
			start, end  time.Time
			page, limit uint64
			want        url.Values
		}{
			{
				name:  "every field",
				start: requestFieldsStart, end: requestFieldsEnd, page: 2, limit: 20,
				want: url.Values{"startTime": {"1793491200123"}, "endTime": {"1793577600456"}, "page": {"2"}, "limit": {"20"}},
			},
			{name: "the limit alone", limit: 20, want: url.Values{"limit": {"20"}}},
			{name: "the first page of one record", page: 1, limit: 1, want: url.Values{"page": {"1"}, "limit": {"1"}}},
			{name: "a start without an end", start: requestFieldsStart, limit: 20, want: url.Values{"startTime": {"1793491200123"}, "limit": {"20"}}},
			{name: "an end without a start", end: requestFieldsEnd, limit: 20, want: url.Values{"endTime": {"1793577600456"}, "limit": {"20"}}},
			{
				name: "a page and a limit at or above 2^63",
				page: math.MaxUint64, limit: math.MaxUint64,
				want: url.Values{"page": {"18446744073709551615"}, "limit": {"18446744073709551615"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `{}`, func(ex *Exchange) error {
					_, err := ex.DustLog(t.Context(), tc.start, tc.end, tc.page, tc.limit)
					return err
				}, http.MethodGet, "/api/v3/capital/convert", tc.want)
			})
		}
	})

	startTime, endTime := recentWindow()
	for _, tc := range []struct {
		name       string
		start, end time.Time
		err        error
	}{
		{"a start after the end", endTime, startTime, common.ErrStartAfterEnd},
		{"no limit", startTime, endTime, errPaginationLimitIsRequired},
	} {
		t.Run(tc.name+" is refused", func(t *testing.T) {
			t.Parallel()
			_, err := newUnsentTestExchange(t).DustLog(t.Context(), tc.start, tc.end, 0, 0)
			assert.ErrorIsf(t, err, tc.err, "DustLog should refuse a request with %s before sending it", tc.name)
		})
	}
	testTimeOutOfRangeRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.DustLog(ctx, start, end, 0, 10)
		return err
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "capital/convert",
		params: url.Values{"startTime": {strconv.FormatInt(startTime.UnixMilli(), 10)}, "endTime": {strconv.FormatInt(endTime.UnixMilli(), 10)}, "limit": {"10"}},
		reply: `{"data":[{"totalConvert":"0.00885018","totalFee":"0.000177","convertTime":1665360563000,"convertDetails":[` +
			`{"id":"3e52a99c5c3447b2af2163cd829dca28","convert":"0.00885018","fee":"0.000177","amount":"0.007130464601986065",` +
			`"time":1665360563000,"asset":"ETHF"}]},{"totalConvert":"0.026782","totalFee":"0.00053562","convertTime":1663631477000,` +
			`"convertDetails":[{"id":"6483bfb1766d41d8a4b6b6315ded6e99","convert":"0.02098255","fee":"0.00041965",` +
			`"amount":"0.00000098","time":1663631477000,"asset":"BTC"},{"id":"f9e886f28c454f5dae45eec6a11f6c6a",` +
			`"convert":"0.00084019","fee":"0.0000168","amount":"2","time":1663631477000,"asset":"JAM"}]}],` +
			`"totalRecords":4,"page":1,"totalPageNum":1}`,
	}), liveReadOnly)
	result, err := ex.DustLog(t.Context(), startTime, endTime, 0, 10)
	require.NoError(t, err, "DustLog must not error")
	if !mockTests {
		require.NotNil(t, result, "DustLog must return a page")
		assert.LessOrEqual(t, len(result.Data), 10, "DustLog should return no more conversions than the limit")
		assert.GreaterOrEqual(t, result.TotalRecords, uint64(len(result.Data)), "the total should count at least the conversions returned")
		for _, c := range result.Data {
			assert.WithinRangef(t, c.ConvertTime.Time(), startTime, endTime, "the conversion at %s should be inside the requested window", c.ConvertTime)
			for _, d := range c.ConvertDetails {
				assert.Falsef(t, d.Asset.IsEmpty(), "conversion %s should name the asset converted", d.ID)
				assert.Positivef(t, d.Amount.Float64(), "conversion %s should carry the amount converted", d.ID)
			}
		}
		return
	}
	exp := &DustLogDetail{
		Data: []DustConversion{
			{
				TotalConvert: 0.00885018,
				TotalFee:     0.000177,
				ConvertTime:  types.Time(time.UnixMilli(1665360563000)),
				ConvertDetails: []DustConvertDetail{
					{
						ID:      "3e52a99c5c3447b2af2163cd829dca28",
						Convert: 0.00885018,
						Fee:     0.000177,
						Amount:  0.007130464601986065,
						Time:    types.Time(time.UnixMilli(1665360563000)),
						Asset:   currency.NewCode("ETHF"),
					},
				},
			},
			{
				TotalConvert: 0.026782,
				TotalFee:     0.00053562,
				ConvertTime:  types.Time(time.UnixMilli(1663631477000)),
				ConvertDetails: []DustConvertDetail{
					{
						ID:      "6483bfb1766d41d8a4b6b6315ded6e99",
						Convert: 0.02098255,
						Fee:     0.00041965,
						Amount:  0.00000098,
						Time:    types.Time(time.UnixMilli(1663631477000)),
						Asset:   currency.BTC,
					},
					{
						ID:      "f9e886f28c454f5dae45eec6a11f6c6a",
						Convert: 0.00084019,
						Fee:     0.0000168,
						Amount:  2,
						Time:    types.Time(time.UnixMilli(1663631477000)),
						Asset:   currency.NewCode("JAM"),
					},
				},
			},
		},
		Page:            1,
		TotalRecords:    4,
		TotalPageNumber: 1,
	}
	assert.Equal(t, exp, result, "DustLog should decode the page")
}

func TestInternalTransfer(t *testing.T) {
	t.Parallel()
	t.Run("nil request is refused", func(t *testing.T) {
		t.Parallel()
		_, err := e.InternalTransfer(t.Context(), nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "InternalTransfer should refuse a nil request")
	})
	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			req  *InternalTransferRequest
			want url.Values
		}{
			{
				name: "every field",
				req:  &InternalTransferRequest{ToAccountType: "EMAIL", ToAccount: "user@example.com", AreaCode: "61", Currency: currency.USDT, Amount: 0.12345678},
				want: url.Values{"toAccountType": {"EMAIL"}, "toAccount": {"user@example.com"}, "areaCode": {"61"}, "asset": {"USDT"}, "amount": {"0.12345678"}},
			},
			{
				name: "the required fields",
				req:  &InternalTransferRequest{ToAccountType: "EMAIL", ToAccount: "user@example.com", Currency: currency.USDT, Amount: 0.12345678},
				want: url.Values{"toAccountType": {"EMAIL"}, "toAccount": {"user@example.com"}, "asset": {"USDT"}, "amount": {"0.12345678"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `{}`, func(ex *Exchange) error {
					_, err := ex.InternalTransfer(t.Context(), tc.req)
					return err
				}, http.MethodPost, "/api/v3/capital/transfer/internal", tc.want)
			})
		}
	})

	// Decodes the documented response, whose tranId is a string
	t.Run("transfer ID decodes", func(t *testing.T) {
		t.Parallel()
		ex := newSignedTestExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(`{"tranId":"c45d800a47ba4cbc876a5cd29388319"}`))
		}))
		resp, err := ex.InternalTransfer(t.Context(), &InternalTransferRequest{ToAccountType: "EMAIL", ToAccount: "someone@example.com", Currency: currency.USDT, Amount: 1})
		require.NoError(t, err, "InternalTransfer must not error")
		assert.Equal(t, &InternalTransferResponse{TransferID: "c45d800a47ba4cbc876a5cd29388319"}, resp, "InternalTransfer should decode the transfer ID")
	})

	for _, tc := range []struct {
		name string
		req  *InternalTransferRequest
		err  error
	}{
		{"no account type", &InternalTransferRequest{ToAccount: "someone@example.com", AreaCode: "+251", Currency: currency.USDT, Amount: 1.2}, errAccountTypeRequired},
		{"no account", &InternalTransferRequest{ToAccountType: "EMAIL", AreaCode: "+251", Currency: currency.USDT, Amount: 1.2}, errAddressRequired},
		{"no currency", &InternalTransferRequest{ToAccountType: "EMAIL", ToAccount: "someone@example.com", AreaCode: "+251", Amount: 1.2}, currency.ErrCurrencyCodeEmpty},
		{"no amount", &InternalTransferRequest{ToAccountType: "EMAIL", ToAccount: "someone@example.com", AreaCode: "+251", Currency: currency.USDT}, limits.ErrAmountBelowMin},
	} {
		t.Run(tc.name+" is refused", func(t *testing.T) {
			t.Parallel()
			_, err := newUnsentTestExchange(t).InternalTransfer(t.Context(), tc.req)
			assert.ErrorIsf(t, err, tc.err, "InternalTransfer should refuse a transfer with %s before sending it", tc.name)
		})
	}

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodPost,
		path:   "capital/transfer/internal",
		params: url.Values{"toAccountType": {"EMAIL"}, "toAccount": {"someone@example.com"}, "areaCode": {"+251"}, "asset": {"USDT"}, "amount": {"1.2"}},
		reply:  `{"tranId":"c45d800a47ba4cbc876a5cd29388319"}`,
	}), liveManipulatesOrders)
	result, err := ex.InternalTransfer(t.Context(), &InternalTransferRequest{ToAccountType: "EMAIL", ToAccount: "someone@example.com", AreaCode: "+251", Currency: currency.USDT, Amount: 1.2})
	require.NoError(t, err, "InternalTransfer must not error")
	if !mockTests {
		require.NotNil(t, result, "InternalTransfer must return the transfer")
		history, err := ex.GetInternalTransferHistory(t.Context(), &InternalTransferHistoryRequest{TransferID: result.TransferID})
		require.NoError(t, err, "GetInternalTransferHistory must list the transfer")
		require.NotNil(t, history, "GetInternalTransferHistory must return a page")
		i := slices.IndexFunc(history.Data, func(r InternalTransferRecord) bool { return r.TransferID == result.TransferID })
		require.NotEqualf(t, -1, i, "transfer %s must be listed", result.TransferID)
		assert.Equalf(t, []any{"USDT", 1.2, "EMAIL", "someone@example.com"},
			[]any{history.Data[i].Asset.String(), history.Data[i].Amount.Float64(), history.Data[i].ToAccountType, history.Data[i].ToAccount},
			"transfer %s should carry the asset, amount and recipient sent", result.TransferID)
		return
	}
	assert.Equal(t, &InternalTransferResponse{TransferID: "c45d800a47ba4cbc876a5cd29388319"}, result, "InternalTransfer should decode the transfer ID")
}

func TestGetInternalTransferHistory(t *testing.T) {
	t.Parallel()
	t.Run("nil request is refused", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetInternalTransferHistory(t.Context(), nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "GetInternalTransferHistory should refuse a nil request")
	})
	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			req  *InternalTransferHistoryRequest
			want url.Values
		}{
			{
				name: "every field",
				req:  &InternalTransferHistoryRequest{TransferID: "t1", StartTime: requestFieldsStart, EndTime: requestFieldsEnd, Page: 2, Limit: 20},
				want: url.Values{"tranId": {"t1"}, "startTime": {"1793491200123"}, "endTime": {"1793577600456"}, "page": {"2"}, "limit": {"20"}},
			},
			{
				name: "every field but the window",
				req:  &InternalTransferHistoryRequest{TransferID: "t1", Page: 2, Limit: 20},
				want: url.Values{"tranId": {"t1"}, "page": {"2"}, "limit": {"20"}},
			},
			{
				name: "a start without an end",
				req:  &InternalTransferHistoryRequest{StartTime: requestFieldsStart},
				want: url.Values{"startTime": {"1793491200123"}},
			},
			{
				name: "an end without a start",
				req:  &InternalTransferHistoryRequest{EndTime: requestFieldsEnd},
				want: url.Values{"endTime": {"1793577600456"}},
			},
			{name: "a transfer ID alone", req: &InternalTransferHistoryRequest{TransferID: "t1"}, want: url.Values{"tranId": {"t1"}}},
			{name: "a page alone", req: &InternalTransferHistoryRequest{Page: 1}, want: url.Values{"page": {"1"}}},
			{name: "a limit alone", req: &InternalTransferHistoryRequest{Limit: 1}, want: url.Values{"limit": {"1"}}},
			{
				name: "a page and a limit at or above 2^63",
				req:  &InternalTransferHistoryRequest{Page: math.MaxUint64, Limit: math.MaxUint64},
				want: url.Values{"page": {"18446744073709551615"}, "limit": {"18446744073709551615"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testSentRequest(t, `{}`, func(ex *Exchange) error {
					_, err := ex.GetInternalTransferHistory(t.Context(), tc.req)
					return err
				}, http.MethodGet, "/api/v3/capital/transfer/internal", tc.want)
			})
		}
	})

	startTime, endTime := recentWindow()
	_, err := newUnsentTestExchange(t).GetInternalTransferHistory(t.Context(), &InternalTransferHistoryRequest{TransferID: "11945860693", StartTime: endTime, EndTime: startTime, Limit: 10})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetInternalTransferHistory must refuse a start after the end before sending it")
	testTimeOutOfRangeRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetInternalTransferHistory(ctx, &InternalTransferHistoryRequest{StartTime: start, EndTime: end})
		return err
	})

	ex := testExchangeFor(t, spotHandler(t, spotRoute{
		method: http.MethodGet,
		path:   "capital/transfer/internal",
		params: url.Values{"tranId": {"11945860693"}, "startTime": {strconv.FormatInt(startTime.UnixMilli(), 10)}, "endTime": {strconv.FormatInt(endTime.UnixMilli(), 10)}, "limit": {"10"}},
		reply: `{"page":1,"totalRecords":1,"totalPageNum":1,"data":[{"tranId":"11945860693","asset":"BTC","amount":"0.1",` +
			`"toAccountType":"EMAIL","toAccount":"156283619@outlook.com","fromAccount":"156283618@outlook.com","status":"SUCCESS",` +
			`"timestamp":1544433325000},{"tranId":"","asset":"BTC","amount":"0.8","toAccountType":"UID","fromAccount":"156283619@outlook.com",` +
			`"toAccount":"87658765","status":"SUCCESS","timestamp":1544433325000}]}`,
	}), liveReadOnly)
	result, err := ex.GetInternalTransferHistory(t.Context(), &InternalTransferHistoryRequest{TransferID: "11945860693", StartTime: startTime, EndTime: endTime, Limit: 10})
	require.NoError(t, err, "GetInternalTransferHistory must not error")
	if !mockTests {
		require.NotNil(t, result, "GetInternalTransferHistory must return a page")
		assert.LessOrEqual(t, len(result.Data), 10, "GetInternalTransferHistory should return no more transfers than the limit")
		assert.GreaterOrEqual(t, result.TotalRecords, uint64(len(result.Data)), "the total should count at least the transfers returned")
		for _, r := range result.Data {
			assert.Equal(t, "11945860693", r.TransferID, "every transfer should be the one asked for")
			assert.WithinRangef(t, r.Timestamp.Time(), startTime, endTime, "transfer %s should be inside the requested window", r.TransferID)
			assert.Containsf(t, []string{"EMAIL", "UID", "MOBILE"}, r.ToAccountType, "transfer %s should be to a documented account type", r.TransferID)
			assert.Containsf(t, []string{"SUCCESS", "FAILED", "WAIT"}, r.Status, "transfer %s should have a documented status", r.TransferID)
		}
		return
	}
	exp := &InternalTransferDetail{
		Page:            1,
		TotalRecords:    1,
		TotalPageNumber: 1,
		Data: []InternalTransferRecord{
			{
				TransferID:    "11945860693",
				Asset:         currency.BTC,
				Amount:        0.1,
				ToAccountType: "EMAIL",
				ToAccount:     "156283619@outlook.com",
				FromAccount:   "156283618@outlook.com",
				Status:        "SUCCESS",
				Timestamp:     types.Time(time.UnixMilli(1544433325000)),
			},
			{
				Asset:         currency.BTC,
				Amount:        0.8,
				ToAccountType: "UID",
				ToAccount:     "87658765",
				FromAccount:   "156283619@outlook.com",
				Status:        "SUCCESS",
				Timestamp:     types.Time(time.UnixMilli(1544433325000)),
			},
		},
	}
	assert.Equal(t, exp, result, "GetInternalTransferHistory should decode the page")
}
