package binance

import (
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestGetFiatDepositAndWithdrawalHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetFiatDepositAndWithdrawalHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFiatDepositAndWithdrawalHistory must reject a nil request")
	startTime, endTime := getTime()
	arg := &FiatHistoryRequest{TransactionType: 5, BeginTime: endTime, EndTime: startTime, Page: 10, Rows: 50}
	_, err = e.GetFiatDepositAndWithdrawalHistory(t.Context(), arg)
	require.ErrorIs(t, err, errInvalidTransactionType, "GetFiatDepositAndWithdrawalHistory must reject an unknown transaction type")
	arg.TransactionType = 1
	_, err = e.GetFiatDepositAndWithdrawalHistory(t.Context(), arg)
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetFiatDepositAndWithdrawalHistory must reject a reversed window")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	arg.BeginTime, arg.EndTime = startTime, endTime
	result, err := e.GetFiatDepositAndWithdrawalHistory(t.Context(), arg)
	require.NoError(t, err, "GetFiatDepositAndWithdrawalHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := &FiatOrdersResponse{
			Code:    "000000",
			Message: "success",
			Data: []FiatOrder{
				{
					OrderNumber:     "7d76d611-0568-4f43-afb6-24cac7767365",
					FiatCurrency:    currency.NewCode("BRL"),
					IndicatedAmount: 10,
					Amount:          9.5,
					TotalFee:        0.5,
					Method:          "BankAccount",
					Status:          "Successful",
					CreateTime:      types.Time(time.Unix(1744150000, 0)),
					UpdateTime:      types.Time(time.Unix(1744150900, 0)),
				},
			},
			Total:   1,
			Success: true,
		}
		assert.Equal(t, exp, result, "GetFiatDepositAndWithdrawalHistory should decode every field")
		return
	}
	assert.True(t, result.Success, "GetFiatDepositAndWithdrawalHistory should succeed")
}

func TestGetFiatPaymentHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetFiatPaymentHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFiatPaymentHistory must reject a nil request")
	startTime, endTime := getTime()
	arg := &FiatHistoryRequest{TransactionType: 2, BeginTime: endTime, EndTime: startTime, Rows: 50}
	_, err = e.GetFiatPaymentHistory(t.Context(), arg)
	require.ErrorIs(t, err, errInvalidTransactionType, "GetFiatPaymentHistory must reject an unknown transaction type")
	arg.TransactionType = 0
	_, err = e.GetFiatPaymentHistory(t.Context(), arg)
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetFiatPaymentHistory must reject a reversed window")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	arg.BeginTime, arg.EndTime = startTime, endTime
	result, err := e.GetFiatPaymentHistory(t.Context(), arg)
	require.NoError(t, err, "GetFiatPaymentHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := &FiatPaymentsResponse{
			Code:    "000000",
			Message: "success",
			Data: []FiatPayment{
				{
					OrderNumber:    "353fca443f06466db0c4dc89f94f027a",
					SourceAmount:   20,
					FiatCurrency:   currency.EUR,
					ObtainAmount:   0.0002,
					CryptoCurrency: currency.BTC,
					TotalFee:       0.2,
					Price:          99000,
					Status:         "Completed",
					PaymentMethod:  "Credit Card",
					CreateTime:     types.Time(time.Unix(1744150000, 0)),
					UpdateTime:     types.Time(time.Unix(1744150060, 0)),
				},
			},
			Total:   1,
			Success: true,
		}
		assert.Equal(t, exp, result, "GetFiatPaymentHistory should decode every field")
		return
	}
	assert.True(t, result.Success, "GetFiatPaymentHistory should succeed")
}

func TestFiatHistoryParams(t *testing.T) {
	t.Parallel()
	startTime, endTime := time.UnixMilli(1744103854944), time.UnixMilli(1744190254944)
	future := time.Now().Add(time.Hour)
	for _, tc := range []struct {
		name string
		arg  *FiatHistoryRequest
		exp  url.Values
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "unknown transaction type", arg: &FiatHistoryRequest{TransactionType: 2}, err: errInvalidTransactionType},
		{name: "begin after end", arg: &FiatHistoryRequest{TransactionType: 1, BeginTime: endTime, EndTime: startTime}, err: common.ErrStartAfterEnd},
		{name: "begin at the end", arg: &FiatHistoryRequest{BeginTime: startTime, EndTime: startTime}, err: common.ErrStartEqualsEnd},
		{name: "begin in the future", arg: &FiatHistoryRequest{BeginTime: future, EndTime: future.Add(time.Hour)}, err: common.ErrStartAfterTimeNow},
		{name: "deposits without filters", arg: &FiatHistoryRequest{}, exp: url.Values{"transactionType": {"0"}}},
		{
			name: "withdrawals with every parameter",
			arg:  &FiatHistoryRequest{TransactionType: 1, BeginTime: startTime, EndTime: endTime, Page: 10, Rows: 50},
			exp:  url.Values{"transactionType": {"1"}, "beginTime": {"1744103854944"}, "endTime": {"1744190254944"}, "page": {"10"}, "rows": {"50"}},
		},
		{name: "begin time alone", arg: &FiatHistoryRequest{BeginTime: startTime}, exp: url.Values{"transactionType": {"0"}, "beginTime": {"1744103854944"}}},
		{name: "end time alone", arg: &FiatHistoryRequest{TransactionType: 1, EndTime: endTime}, exp: url.Values{"transactionType": {"1"}, "endTime": {"1744190254944"}}},
		{name: "page alone", arg: &FiatHistoryRequest{Page: 2}, exp: url.Values{"transactionType": {"0"}, "page": {"2"}}},
		{name: "rows alone", arg: &FiatHistoryRequest{TransactionType: 1, Rows: 100}, exp: url.Values{"transactionType": {"1"}, "rows": {"100"}}},
		{name: "first page", arg: &FiatHistoryRequest{Page: 1}, exp: url.Values{"transactionType": {"0"}, "page": {"1"}}},
		{name: "one row", arg: &FiatHistoryRequest{TransactionType: 1, Rows: 1}, exp: url.Values{"transactionType": {"1"}, "rows": {"1"}}},
		{name: "one row of deposits", arg: &FiatHistoryRequest{Rows: 1}, exp: url.Values{"transactionType": {"0"}, "rows": {"1"}}},
		{name: "the most rows", arg: &FiatHistoryRequest{TransactionType: 1, Rows: 500}, exp: url.Values{"transactionType": {"1"}, "rows": {"500"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := fiatHistoryParams(tc.arg)
			require.ErrorIs(t, err, tc.err, "fiatHistoryParams must return the expected error")
			assert.Equal(t, tc.exp, params, "fiatHistoryParams should return the expected parameters")
		})
	}
}
