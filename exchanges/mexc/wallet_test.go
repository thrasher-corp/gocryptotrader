package mexc

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/core"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
)

func TestGetCurrencyInformation(t *testing.T) {
	t.Parallel()
	t.Run("coin decodes as a code", func(t *testing.T) {
		t.Parallel()
		var info CurrencyInformation
		require.NoError(t, json.Unmarshal([]byte(`{"coin":"usdt","networkList":[{"coin":"USDT","netWork":"TRX"}]}`), &info), "Unmarshal must not error")
		assert.True(t, info.Coin.Equal(currency.USDT), "Coin should match regardless of case")
	})

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetCurrencyInformation(t.Context())
		require.NoError(t, err, "GetCurrencyInformation must not error")
		assert.NotNil(t, result, "GetCurrencyInformation should return a result")
	})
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

	_, err := e.WithdrawCapital(t.Context(), &WithdrawCapitalRequest{Amount: 1.2, Network: "BNB", ContractAddress: "1234", Address: core.BitcoinDonationAddress, Memo: "abcd"})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)
	_, err = e.WithdrawCapital(t.Context(), &WithdrawCapitalRequest{Amount: 1.2, Coin: currency.BTC, Network: "BNB", Memo: "abcd"})
	require.ErrorIs(t, err, errAddressRequired)
	_, err = e.WithdrawCapital(t.Context(), &WithdrawCapitalRequest{Coin: currency.BTC, Network: "BNB", ContractAddress: "1234", Address: core.BitcoinDonationAddress, Memo: "abcd"})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		result, err := e.WithdrawCapital(t.Context(), &WithdrawCapitalRequest{Amount: 1.2, Coin: currency.BTC, Network: "BNB", ContractAddress: "1234", Address: core.BitcoinDonationAddress, Memo: "abcd"})
		require.NoError(t, err, "WithdrawCapital must not error")
		assert.NotNil(t, result, "WithdrawCapital should return a result")
	})
}

func TestCancelWithdrawal(t *testing.T) {
	t.Parallel()
	_, err := e.CancelWithdrawal(t.Context(), "")
	require.ErrorIs(t, err, order.ErrOrderIDNotSet)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.CancelWithdrawal(t.Context(), "1231212")
	require.NoError(t, err)
	assert.NotNil(t, result)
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
	_, err := e.GetFundDepositHistory(t.Context(), &FundDepositHistoryRequest{Coin: currency.BTC, StartTime: endTime, EndTime: startTime, Limit: 10})
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetFundDepositHistory(t.Context(), &FundDepositHistoryRequest{Coin: currency.BTC, StartTime: startTime, EndTime: endTime, Limit: 10})
		require.NoError(t, err, "GetFundDepositHistory must not error")
		assert.NotNil(t, result, "GetFundDepositHistory should return a result")
	})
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
	_, err := e.GetWithdrawalHistory(t.Context(), &WithdrawalHistoryRequest{Coin: currency.USDT, StartTime: endTime, EndTime: startTime, Limit: 10})
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetWithdrawalHistory(t.Context(), &WithdrawalHistoryRequest{Coin: currency.USDT, StartTime: startTime, EndTime: endTime, Status: 1, Limit: 100})
		require.NoError(t, err, "GetWithdrawalHistory must not error")
		assert.NotNil(t, result, "GetWithdrawalHistory should return a result")
	})
}

func TestGenerateDepositAddress(t *testing.T) {
	t.Parallel()
	_, err := e.GenerateDepositAddress(t.Context(), currency.EMPTYCODE, "TRC20")
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)
	_, err = e.GenerateDepositAddress(t.Context(), currency.USDT, "")
	require.ErrorIs(t, err, errNetworkNameRequired)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.GenerateDepositAddress(t.Context(), currency.USDT, "TRC20")
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetDepositAddressOfCoin(t *testing.T) {
	t.Parallel()
	_, err := e.GetDepositAddressOfCoin(t.Context(), currency.EMPTYCODE, "")
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetDepositAddressOfCoin(t.Context(), currency.USDT, "ERC20")
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetWithdrawalAddress(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetWithdrawalAddress(t.Context(), currency.USDT, 1, 10)
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestUserUniversalTransfer(t *testing.T) {
	t.Parallel()
	_, err := e.UserUniversalTransfer(t.Context(), asset.Empty, asset.Spot, currency.USDT, 1000)
	require.ErrorIs(t, err, asset.ErrInvalidAsset)
	_, err = e.UserUniversalTransfer(t.Context(), asset.Futures, asset.Empty, currency.USDT, 1000)
	require.ErrorIs(t, err, asset.ErrInvalidAsset)
	_, err = e.UserUniversalTransfer(t.Context(), asset.Futures, asset.Spot, currency.EMPTYCODE, 1000)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)
	_, err = e.UserUniversalTransfer(t.Context(), asset.Futures, asset.Spot, currency.USDT, 0)
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
	result, err := e.UserUniversalTransfer(t.Context(), asset.Futures, asset.Spot, currency.USDT, 1000)
	require.NoError(t, err)
	assert.NotNil(t, result)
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
				req:  &UniversalTransferHistoryRequest{FromAccountType: asset.Spot, ToAccountType: asset.Futures, StartTime: requestFieldsStart, EndTime: requestFieldsEnd, Page: 2, Size: 20},
				want: url.Values{"fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "startTime": {"1793491200123"}, "endTime": {"1793577600456"}, "page": {"2"}, "size": {"20"}},
			},
			{
				name: "every field but the window",
				req:  &UniversalTransferHistoryRequest{FromAccountType: asset.Spot, ToAccountType: asset.Futures, Page: 2, Size: 20},
				want: url.Values{"fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "page": {"2"}, "size": {"20"}},
			},
			{
				name: "a start without an end",
				req:  &UniversalTransferHistoryRequest{FromAccountType: asset.Spot, ToAccountType: asset.Futures, StartTime: requestFieldsStart},
				want: url.Values{"fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "startTime": {"1793491200123"}},
			},
			{
				name: "an end without a start",
				req:  &UniversalTransferHistoryRequest{FromAccountType: asset.Spot, ToAccountType: asset.Futures, EndTime: requestFieldsEnd},
				want: url.Values{"fromAccountType": {"SPOT"}, "toAccountType": {"FUTURES"}, "endTime": {"1793577600456"}},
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
	_, err := e.GetUniversalTransferHistory(t.Context(), &UniversalTransferHistoryRequest{ToAccountType: asset.Futures, StartTime: startTime, EndTime: endTime, Size: 10})
	require.ErrorIs(t, err, asset.ErrInvalidAsset)
	_, err = e.GetUniversalTransferHistory(t.Context(), &UniversalTransferHistoryRequest{FromAccountType: asset.Spot, StartTime: startTime, EndTime: endTime, Size: 10})
	require.ErrorIs(t, err, asset.ErrInvalidAsset)
	_, err = e.GetUniversalTransferHistory(t.Context(), &UniversalTransferHistoryRequest{FromAccountType: asset.Spot, ToAccountType: asset.Futures, StartTime: endTime, EndTime: startTime, Size: 10})
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetUniversalTransferHistory(t.Context(), &UniversalTransferHistoryRequest{FromAccountType: asset.Spot, ToAccountType: asset.Futures, StartTime: startTime, EndTime: endTime, Page: 1, Size: 100})
		require.NoError(t, err, "GetUniversalTransferHistory must not error")
		assert.NotNil(t, result, "GetUniversalTransferHistory should return a result")
	})
}

func TestGetUniversalTransferDetailByID(t *testing.T) {
	t.Parallel()
	_, err := e.GetUniversalTransferDetailByID(t.Context(), "")
	require.ErrorIs(t, err, errTransactionIDRequired)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetUniversalTransferDetailByID(t.Context(), "12345678")
	skipIfAccountCannot(t, err)
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetAssetThatCanBeConvertedintoMX(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.GetAssetThatCanBeConvertedintoMX(t.Context())
	require.NoError(t, err)
	assert.NotNil(t, result)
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
		fifteen := make([]currency.Code, dustConvertMaxAssets)
		codes := make([]string, dustConvertMaxAssets)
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

	_, err := e.DustConvert(t.Context(), []currency.Code{})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)
	_, err = e.DustConvert(t.Context(), []currency.Code{currency.EMPTYCODE, currency.ETH})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)
	_, err = e.DustConvert(t.Context(), make([]currency.Code, dustConvertMaxAssets+1))
	require.ErrorIs(t, err, errTooManyDustAssets)

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.DustConvert(t.Context(), []currency.Code{currency.BTC, currency.ETH})
		require.NoError(t, err, "DustConvert must not error")
		assert.NotNil(t, result, "DustConvert should return a result")
	})
}

func TestDustLog(t *testing.T) {
	t.Parallel()
	startTime, endTime := recentWindow()
	_, err := e.DustLog(t.Context(), endTime, startTime, 0, 0)
	require.ErrorIs(t, err, common.ErrStartAfterEnd)
	_, err = e.DustLog(t.Context(), startTime, endTime, 0, 0)
	require.ErrorIs(t, err, errPaginationLimitIsRequired)

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	result, err := e.DustLog(t.Context(), startTime, endTime, 0, 10)
	require.NoError(t, err)
	assert.NotNil(t, result)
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
		assert.Equal(t, "c45d800a47ba4cbc876a5cd29388319", resp.TransferID, "TransferID should be decoded")
	})

	_, err := e.InternalTransfer(t.Context(), &InternalTransferRequest{ToAccount: "someone@example.com", AreaCode: "+251", Currency: currency.USDT, Amount: 1.2})
	require.ErrorIs(t, err, errAccountTypeRequired)
	_, err = e.InternalTransfer(t.Context(), &InternalTransferRequest{ToAccountType: "EMAIL", AreaCode: "+251", Currency: currency.USDT, Amount: 1.2})
	require.ErrorIs(t, err, errAddressRequired)
	_, err = e.InternalTransfer(t.Context(), &InternalTransferRequest{ToAccountType: "EMAIL", ToAccount: "someone@example.com", AreaCode: "+251", Amount: 1.2})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty)
	_, err = e.InternalTransfer(t.Context(), &InternalTransferRequest{ToAccountType: "EMAIL", ToAccount: "someone@example.com", AreaCode: "+251", Currency: currency.USDT})
	require.ErrorIs(t, err, limits.ErrAmountBelowMin)

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		result, err := e.InternalTransfer(t.Context(), &InternalTransferRequest{ToAccountType: "EMAIL", ToAccount: "someone@example.com", AreaCode: "+251", Currency: currency.USDT, Amount: 1.2})
		require.NoError(t, err, "InternalTransfer must not error")
		assert.NotNil(t, result, "InternalTransfer should return a result")
	})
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
	_, err := e.GetInternalTransferHistory(t.Context(), &InternalTransferHistoryRequest{TransferID: "11945860693", StartTime: endTime, EndTime: startTime, Limit: 10})
	require.ErrorIs(t, err, common.ErrStartAfterEnd)

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
		result, err := e.GetInternalTransferHistory(t.Context(), &InternalTransferHistoryRequest{TransferID: "11945860693", StartTime: startTime, EndTime: endTime, Limit: 10})
		require.NoError(t, err, "GetInternalTransferHistory must not error")
		assert.NotNil(t, result, "GetInternalTransferHistory should return a result")
	})
}
