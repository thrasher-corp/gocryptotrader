package binanceus

import (
	"net/http"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/core"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	testutils "github.com/thrasher-corp/gocryptotrader/internal/testing/utils"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestGetAssetFeesAndWalletStatus(t *testing.T) {
	t.Parallel()
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetAssetFeesAndWalletStatus(t.Context())
	require.NoError(t, err, "GetAssetFeesAndWalletStatus must not error")
	if !mockTests || e.HTTPRecording {
		assert.NotEmpty(t, result, "GetAssetFeesAndWalletStatus should return the assets")
		return
	}
	memoRegex := `^[0-9A-Za-z\-_]{1,120}$`
	exp := []CoinInfoResponse{
		{
			Coin:              currency.BCH,
			DepositAllEnable:  true,
			WithdrawAllEnable: true,
			Name:              "BCH",
			Trading:           true,
			NetworkList: []CoinNetwork{
				{Network: "BCH", Coin: currency.BCH, WithdrawIntegerMultiple: 0.00000001, IsDefault: true, DepositEnable: true, WithdrawEnable: true, Name: "Bitcoin Cash", WithdrawMaximum: 9999999},
				{Network: "BNB", Coin: currency.BCH, WithdrawIntegerMultiple: 0.00000001, DepositEnable: true, WithdrawEnable: true, Name: "BEP222ee", AddressRegex: "^(bnb1)[0-9a-z]{38}$", MemoRegex: memoRegex, WithdrawMaximum: 9999999, MinimumConfirm: 15, UnlockConfirm: 3},
				{Network: "BSC", Coin: currency.BCH, WithdrawIntegerMultiple: 0.00000001, DepositEnable: true, WithdrawEnable: true, Name: "BSC (BEP20)", AddressRegex: "^(0x)[0-9A-Fa-f]{40}$", WithdrawMaximum: 9999999},
			},
		},
		{
			Coin:              currency.PAX,
			DepositAllEnable:  true,
			WithdrawAllEnable: true,
			Name:              "PAX",
			Free:              12.5,
			Locked:            1.5,
			Freeze:            0.5,
			Withdrawing:       2,
			IPOing:            0.25,
			IPOable:           0.75,
			Storage:           3,
			IsLegalMoney:      true,
			NetworkList: []CoinNetwork{{
				Network:             "BNB",
				Coin:                currency.PAX,
				DepositEnable:       true,
				WithdrawEnable:      true,
				DepositDescription:  "Deposits need a memo",
				WithdrawDescription: "Withdrawals need a memo",
				SpecialTips:         "Enter both the memo and the address",
				Name:                "BEP222ee",
				ResetAddressStatus:  true,
				AddressRegex:        "^(bnb1)[0-9a-z]{38}$",
				MemoRegex:           memoRegex,
				WithdrawFee:         0.5,
				WithdrawMinimum:     10,
				WithdrawMaximum:     9999999,
				MinimumConfirm:      15,
				UnlockConfirm:       3,
			}},
		},
	}
	assert.Equal(t, exp, result, "GetAssetFeesAndWalletStatus should decode every field")
}

func TestWithdrawFiat(t *testing.T) {
	t.Parallel()
	_, err := e.WithdrawFiat(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WithdrawFiat must reject a nil request")
	for _, tc := range []struct {
		name string
		req  *WithdrawFiatRequest
		err  error
	}{
		{name: "no payment method", req: &WithdrawFiatRequest{PaymentAccount: "4a992541-c12d-4cca-bbd6-df637f801526", Amount: 100}, err: errPaymentMethodRequired},
		{name: "no payment account", req: &WithdrawFiatRequest{PaymentMethod: PaymentMethodBitGo, Amount: 100}, err: errPaymentAccountRequired},
		{name: "no amount", req: &WithdrawFiatRequest{PaymentMethod: PaymentMethodBitGo, PaymentAccount: "4a992541-c12d-4cca-bbd6-df637f801526"}, err: order.ErrAmountIsInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := e.WithdrawFiat(t.Context(), tc.req)
			require.ErrorIs(t, err, tc.err, "WithdrawFiat must reject an incomplete request")
		})
	}

	t.Run("posts the documented parameters", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			req  *WithdrawFiatRequest
			exp  url.Values
		}{
			{
				name: "every parameter",
				req:  &WithdrawFiatRequest{PaymentMethod: PaymentMethodWire, PaymentAccount: "9448807b1b024302befcea94b3f271f6", FiatCurrency: currency.NewCode("usd"), Amount: 100.25},
				exp:  url.Values{"paymentMethod": {"WIRE"}, "paymentAccount": {"9448807b1b024302befcea94b3f271f6"}, "fiatCurrency": {"USD"}, "amount": {"100.25"}},
			},
			{
				name: "required parameters only",
				req:  &WithdrawFiatRequest{PaymentMethod: PaymentMethodIntrabankTransfer, PaymentAccount: "external-account-id", Amount: 0.5},
				exp:  url.Values{"paymentMethod": {"INTRABANK_TRANSFER"}, "paymentAccount": {"external-account-id"}, "amount": {"0.5"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := signedRequestExchange(t, http.MethodPost, "/sapi/v1/fiatpayment/withdraw/apply", tc.exp, `{}`)
				_, err := ex.WithdrawFiat(t.Context(), tc.req)
				require.NoError(t, err, "WithdrawFiat must not error")
			})
		}
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.WithdrawFiat(t.Context(), &WithdrawFiatRequest{PaymentMethod: PaymentMethodBitGo, PaymentAccount: "4a992541-c12d-4cca-bbd6-df637f801526", FiatCurrency: currency.USD, Amount: 100})
	require.NoError(t, err, "WithdrawFiat must not error")
	require.NotNil(t, result, "WithdrawFiat must return the withdrawal")
	if mockTests && !e.HTTPRecording {
		exp := &WithdrawFiatResponse{OrderID: "6c2ff984890145fdac2b7160299062f0", ChannelCode: "BITGO", CurrencyCode: currency.USD, Amount: 100, OrderStatus: "INIT"}
		assert.Equal(t, exp, result, "WithdrawFiat should decode every field")
		return
	}
	assert.NotEmpty(t, result.OrderID, "WithdrawFiat should return an order ID")
}

func TestWithdrawCrypto(t *testing.T) {
	t.Parallel()
	_, err := e.WithdrawCrypto(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WithdrawCrypto must reject a nil request")
	for _, tc := range []struct {
		name string
		req  *WithdrawRequest
		err  error
	}{
		{name: "no coin", req: &WithdrawRequest{Network: "BTC", Address: core.BitcoinDonationAddress, Amount: 0.001}, err: currency.ErrCurrencyCodeEmpty},
		{name: "no network", req: &WithdrawRequest{Coin: currency.BTC, Address: core.BitcoinDonationAddress, Amount: 0.001}, err: errNetworkRequired},
		{name: "no address", req: &WithdrawRequest{Coin: currency.BTC, Network: "BTC", Amount: 0.001}, err: errAddressRequired},
		{name: "no amount", req: &WithdrawRequest{Coin: currency.BTC, Network: "BTC", Address: core.BitcoinDonationAddress}, err: order.ErrAmountIsInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := e.WithdrawCrypto(t.Context(), tc.req)
			require.ErrorIs(t, err, tc.err, "WithdrawCrypto must reject an incomplete request")
		})
	}

	t.Run("posts every parameter", func(t *testing.T) {
		t.Parallel()
		exp := url.Values{"coin": {"XRP"}, "network": {"XRP"}, "withdrawOrderId": {"gct-withdrawal-1"}, "address": {"test-address"}, "addressTag": {"100345"}, "amount": {"25.5"}}
		ex := signedRequestExchange(t, http.MethodPost, "/sapi/v1/capital/withdraw/apply", exp, `{}`)
		_, err := ex.WithdrawCrypto(t.Context(), &WithdrawRequest{Coin: currency.NewCode("xrp"), Network: "XRP", WithdrawOrderID: "gct-withdrawal-1", Address: "test-address", AddressTag: "100345", Amount: 25.5})
		require.NoError(t, err, "WithdrawCrypto must not error")
	})

	t.Run("sends the amount in full", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			amount float64
			exp    string
		}{
			{name: "fraction", amount: 1.9, exp: "1.9"},
			{name: "small fraction", amount: 0.00001234, exp: "0.00001234"},
			{name: "whole amount", amount: 2, exp: "2"},
			{name: "seventeen significant digits", amount: 0.12345678912345678, exp: "0.12345678912345678"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				exp := url.Values{"coin": {"BTC"}, "network": {"BTC"}, "address": {"test-address"}, "amount": {tc.exp}}
				ex := signedRequestExchange(t, http.MethodPost, "/sapi/v1/capital/withdraw/apply", exp, `{"id":"withdrawal-id"}`)
				result, err := ex.WithdrawCrypto(t.Context(), &WithdrawRequest{Coin: currency.BTC, Network: "BTC", Address: "test-address", Amount: tc.amount})
				require.NoError(t, err, "WithdrawCrypto must not error")
				assert.Equal(t, &WithdrawResponse{ID: "withdrawal-id"}, result, "WithdrawCrypto should decode the withdrawal ID")
			})
		}
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := e.WithdrawCrypto(t.Context(), &WithdrawRequest{Coin: currency.BTC, Network: "BTC", Address: core.BitcoinDonationAddress, Amount: 0.001})
	require.NoError(t, err, "WithdrawCrypto must not error")
	require.NotNil(t, result, "WithdrawCrypto must return the withdrawal")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, &WithdrawResponse{ID: "4e7f4f31560041ee880b5386f06d4053"}, result, "WithdrawCrypto should decode the withdrawal ID")
		return
	}
	assert.NotEmpty(t, result.ID, "WithdrawCrypto should return a withdrawal ID")
}

func TestGetCryptoWithdrawalAddressList(t *testing.T) {
	t.Parallel()

	t.Run("sends only the signing parameters", func(t *testing.T) {
		t.Parallel()
		ex := signedRequestExchange(t, http.MethodGet, "/sapi/v1/capital/withdraw/address/list", url.Values{}, `[]`)
		result, err := ex.GetCryptoWithdrawalAddressList(t.Context())
		require.NoError(t, err, "GetCryptoWithdrawalAddressList must not error")
		assert.Equal(t, []WithdrawalAddressResponse{}, result, "GetCryptoWithdrawalAddressList should decode an empty whitelist")
	})

	t.Run("draws on the documented weight", func(t *testing.T) {
		t.Parallel()
		var requests atomic.Int32
		ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			writeResponse(t, w, `[]`)
		})
		// With no other limit on the requester, a request drawing on another one errors
		request.WithLimiter(request.RateLimitDefinitions{withdrawalAddressListRate: newRateLimits()[withdrawalAddressListRate]})(ex.Requester)
		_, err := ex.GetCryptoWithdrawalAddressList(t.Context())
		require.NoError(t, err, "GetCryptoWithdrawalAddressList must draw on its own limit")
		assert.Equal(t, endpointCost{ipPool, 10}, endpointCosts[withdrawalAddressListRate], "GetCryptoWithdrawalAddressList should draw its documented weight from the IP pool")
		assert.Equal(t, int32(1), requests.Load(), "GetCryptoWithdrawalAddressList should send exactly one request")
	})

	t.Run("returns the refusal of a sub-account's API key", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusForbidden)
			writeResponse(t, w, `{"code":-71015,"msg":"This endpoint is not available to sub-account API keys."}`)
		})
		_, err := ex.GetCryptoWithdrawalAddressList(t.Context())
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "GetCryptoWithdrawalAddressList must return Binance.US's refusal")
		assert.Equal(t, &APIError{Code: -71015, Message: "This endpoint is not available to sub-account API keys."}, apiErr, "GetCryptoWithdrawalAddressList should return the refusal's code and message")
	})

	t.Run("returns the whitelist", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetCryptoWithdrawalAddressList(t.Context())
		require.NoError(t, err, "GetCryptoWithdrawalAddressList must not error")
		if mockTests && !e.HTTPRecording {
			exp := []WithdrawalAddressResponse{
				{Address: "0x5a52E96BAcdaBb82fd05763E25335261B270Efcb", Coin: currency.USDC, Name: "Treasury USDC", Network: "ETH", WhiteStatus: true},
				{Address: "0x8894E0a0c962CB723c1976a4421c95949bE2D4E3", Name: "Treasury EVM", Network: "EVM", WhiteStatus: true},
				{Address: "rHb9CJAWyB4rj91VRWn96DkukG4bwdtyTh", AddressTag: "100345", Coin: currency.XRP, Name: "Treasury XRP", Network: "XRP", Origin: "Example Exchange", OriginType: "exchange", WhiteStatus: true},
			}
			assert.Equal(t, exp, result, "GetCryptoWithdrawalAddressList should decode every field")
		}
	})
}

func TestWithdrawalHistory(t *testing.T) {
	t.Parallel()
	_, err := e.WithdrawalHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WithdrawalHistory must reject a nil request")
	_, err = e.WithdrawalHistory(t.Context(), &WithdrawalHistoryRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "WithdrawalHistory must reject a request without a coin")
	start := time.UnixMilli(1645155364000)
	_, err = e.WithdrawalHistory(t.Context(), &WithdrawalHistoryRequest{Coin: currency.BNB, StartTime: start, EndTime: start.Add(-time.Second)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "WithdrawalHistory must reject a start after the end")

	t.Run("sends the set filters", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			req  *WithdrawalHistoryRequest
			exp  url.Values
		}{
			{name: "coin only", req: &WithdrawalHistoryRequest{Coin: currency.NewCode("bnb")}, exp: url.Values{"coin": {"BNB"}}},
			{
				name: "every filter",
				req:  &WithdrawalHistoryRequest{Coin: currency.BNB, WithdrawOrderID: "gct-withdrawal-1", Status: new(uint64(0)), StartTime: start, EndTime: start.Add(time.Hour), Offset: 10, Limit: 1000},
				exp:  url.Values{"coin": {"BNB"}, "withdrawOrderId": {"gct-withdrawal-1"}, "status": {"0"}, "startTime": {"1645155364000"}, "endTime": {"1645158964000"}, "offset": {"10"}, "limit": {"1000"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := signedRequestExchange(t, http.MethodGet, "/sapi/v1/capital/withdraw/history", tc.exp, `[]`)
				_, err := ex.WithdrawalHistory(t.Context(), tc.req)
				require.NoError(t, err, "WithdrawalHistory must not error")
			})
		}
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.WithdrawalHistory(t.Context(), &WithdrawalHistoryRequest{Coin: currency.BNB})
	require.NoError(t, err, "WithdrawalHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := []WithdrawalRecordResponse{{
			ID:             "4e7f4f31560041ee880b5386f06d4053",
			Amount:         0.9,
			TransactionFee: 0.1,
			Coin:           currency.BNB,
			Status:         2,
			Address:        "0xd709f9d0bbc6b0e746a13142dfe353086edf87c2",
			ApplyTime:      types.DateTime(time.Date(2022, time.February, 18, 3, 36, 4, 0, time.UTC)),
			Network:        "BSC",
			TransferType:   1,
		}}
		assert.Equal(t, exp, result, "WithdrawalHistory should decode every field")
	}
}

func TestFiatWithdrawalHistory(t *testing.T) {
	t.Parallel()
	_, err := e.FiatWithdrawalHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "FiatWithdrawalHistory must reject a nil request")

	t.Run("sends a past end time", func(t *testing.T) {
		t.Parallel()
		past := time.Now().Add(-time.Hour)
		ex := signedRequestExchange(t, http.MethodGet, "/sapi/v1/fiatpayment/query/withdraw/history", url.Values{"endTime": {strconv.FormatInt(past.UnixMilli(), 10)}}, `{}`)
		_, err := ex.FiatWithdrawalHistory(t.Context(), &FiatHistoryRequest{EndTime: past})
		require.NoError(t, err, "FiatWithdrawalHistory must not error")
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.FiatWithdrawalHistory(t.Context(), &FiatHistoryRequest{})
	require.NoError(t, err, "FiatWithdrawalHistory must not error")
	require.NotNil(t, result, "FiatWithdrawalHistory must return the withdrawals")
	if mockTests && !e.HTTPRecording {
		exp := &FiatHistoryResponse{AssetLogRecordList: []FiatAssetLogRecord{{
			OrderID:        "6c2ff984890145fdac2b7160299062f0",
			PaymentAccount: "4a992541-c12d-4cca-bbd6-df637f801526",
			PaymentChannel: "PRIMETRUST",
			PaymentMethod:  "WIRE_INTERNATIONAL",
			OrderStatus:    "Processing",
			Amount:         65,
			TransactionFee: 20,
			PlatformFee:    0.5,
		}}}
		assert.Equal(t, exp, result, "FiatWithdrawalHistory should decode every field")
	}
}

func TestFiatHistory(t *testing.T) {
	t.Parallel()
	const path = "/sapi/v1/fiatpayment/query/withdraw/history"
	_, err := e.fiatHistory(t.Context(), path, nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "fiatHistory must reject a nil request")
	now := time.Now()
	start, past, future := now.Add(-48*time.Hour), now.Add(-time.Hour), now.Add(time.Hour)
	_, err = e.fiatHistory(t.Context(), path, &FiatHistoryRequest{StartTime: past, EndTime: start})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "fiatHistory must reject a start after the end")

	startMilli, pastMilli, futureMilli := strconv.FormatInt(start.UnixMilli(), 10), strconv.FormatInt(past.UnixMilli(), 10), strconv.FormatInt(future.UnixMilli(), 10)
	for _, tc := range []struct {
		name string
		req  *FiatHistoryRequest
		exp  url.Values
	}{
		{name: "no filters", req: &FiatHistoryRequest{}, exp: url.Values{}},
		{name: "numeric order ID", req: &FiatHistoryRequest{FiatCurrency: currency.USD, OrderID: "1337"}, exp: url.Values{"fiatCurrency": {"USD"}, "orderId": {"1337"}}},
		{name: "hexadecimal order ID", req: &FiatHistoryRequest{FiatCurrency: currency.USD, OrderID: "6c2ff984890145fdac2b7160299062f0"}, exp: url.Values{"fiatCurrency": {"USD"}, "orderId": {"6c2ff984890145fdac2b7160299062f0"}}},
		{name: "no order ID", req: &FiatHistoryRequest{FiatCurrency: currency.USD}, exp: url.Values{"fiatCurrency": {"USD"}}},
		{name: "past end time", req: &FiatHistoryRequest{EndTime: past}, exp: url.Values{"endTime": {pastMilli}}},
		// Binance.US clamps a future time to the present, so it is sent as set
		{name: "future end time", req: &FiatHistoryRequest{EndTime: future}, exp: url.Values{"endTime": {futureMilli}}},
		{name: "past start time", req: &FiatHistoryRequest{StartTime: start}, exp: url.Values{"startTime": {startMilli}}},
		{name: "past start and end times", req: &FiatHistoryRequest{StartTime: start, EndTime: past}, exp: url.Values{"startTime": {startMilli}, "endTime": {pastMilli}}},
		{name: "past start time and future end time", req: &FiatHistoryRequest{StartTime: start, EndTime: future}, exp: url.Values{"startTime": {startMilli}, "endTime": {futureMilli}}},
		{
			name: "every filter",
			req:  &FiatHistoryRequest{FiatCurrency: currency.NewCode("usd"), OrderID: "6c2ff984890145fdac2b7160299062f0", Offset: 10, PaymentChannel: "WAB", PaymentMethod: PaymentMethodIntrabankTransfer, StartTime: start, EndTime: past},
			exp:  url.Values{"fiatCurrency": {"USD"}, "orderId": {"6c2ff984890145fdac2b7160299062f0"}, "offset": {"10"}, "paymentChannel": {"WAB"}, "paymentMethod": {"INTRABANK_TRANSFER"}, "startTime": {startMilli}, "endTime": {pastMilli}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := signedRequestExchange(t, http.MethodGet, path, tc.exp, `{"assetLogRecordList":[]}`)
			result, err := ex.fiatHistory(t.Context(), path, tc.req)
			require.NoError(t, err, "fiatHistory must not error")
			assert.Equal(t, &FiatHistoryResponse{AssetLogRecordList: []FiatAssetLogRecord{}}, result, "fiatHistory should decode an empty history")
		})
	}
}

func TestGetDepositAddressForCurrency(t *testing.T) {
	t.Parallel()
	_, err := e.GetDepositAddressForCurrency(t.Context(), currency.EMPTYCODE, "BSC")
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetDepositAddressForCurrency must reject an empty coin")

	t.Run("sends the coin and the set network", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			network string
			exp     url.Values
		}{
			{name: "default network", exp: url.Values{"coin": {"BNB"}}},
			{name: "network", network: "BSC", exp: url.Values{"coin": {"BNB"}, "network": {"BSC"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := signedRequestExchange(t, http.MethodGet, "/sapi/v1/capital/deposit/address", tc.exp, `{}`)
				_, err := ex.GetDepositAddressForCurrency(t.Context(), currency.NewCode("bnb"), tc.network)
				require.NoError(t, err, "GetDepositAddressForCurrency must not error")
			})
		}
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.GetDepositAddressForCurrency(t.Context(), currency.BNB, "")
	require.NoError(t, err, "GetDepositAddressForCurrency must not error")
	require.NotNil(t, result, "GetDepositAddressForCurrency must return an address")
	if mockTests && !e.HTTPRecording {
		exp := &DepositAddressResponse{Coin: currency.BNB, Address: "0xcf1988d27e402086941284313b632466fdf28a22", Tag: "100345", URL: "0xcf1988d27e402086941284313b632466fdf28a22"}
		assert.Equal(t, exp, result, "GetDepositAddressForCurrency should decode every field")
		return
	}
	assert.NotEmpty(t, result.Address, "GetDepositAddressForCurrency should return an address")
}

func TestDepositHistory(t *testing.T) {
	t.Parallel()
	_, err := e.DepositHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "DepositHistory must reject a nil request")
	_, err = e.DepositHistory(t.Context(), &DepositHistoryRequest{})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "DepositHistory must reject a request without a coin")
	start := time.UnixMilli(1638342348000)
	_, err = e.DepositHistory(t.Context(), &DepositHistoryRequest{Coin: currency.BNB, StartTime: start, EndTime: start.Add(-time.Second)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "DepositHistory must reject a start after the end")

	t.Run("sends the set filters", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			req  *DepositHistoryRequest
			exp  url.Values
		}{
			{name: "coin only", req: &DepositHistoryRequest{Coin: currency.NewCode("bnb")}, exp: url.Values{"coin": {"BNB"}}},
			{
				name: "every filter",
				req:  &DepositHistoryRequest{Coin: currency.BNB, Status: new(uint64(0)), StartTime: start, EndTime: start.Add(time.Hour), Offset: 10, Limit: 1000},
				exp:  url.Values{"coin": {"BNB"}, "status": {"0"}, "startTime": {"1638342348000"}, "endTime": {"1638345948000"}, "offset": {"10"}, "limit": {"1000"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := signedRequestExchange(t, http.MethodGet, "/sapi/v1/capital/deposit/hisrec", tc.exp, `[]`)
				_, err := ex.DepositHistory(t.Context(), tc.req)
				require.NoError(t, err, "DepositHistory must not error")
			})
		}
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.DepositHistory(t.Context(), &DepositHistoryRequest{Coin: currency.BNB})
	require.NoError(t, err, "DepositHistory must not error")
	if mockTests && !e.HTTPRecording {
		exp := []DepositRecordResponse{{
			Amount:        8.73234,
			Coin:          currency.BNB,
			Network:       "BSC",
			Status:        1,
			Address:       "0xd709f9d0bbc6b0e746a13142dfe353086edf87c2",
			AddressTag:    "100345",
			TransactionID: "0xa9ebf3f4f60bc18bd6bdf4616ff8ffa14ef93a08fe79cad40519b31ea1044290",
			InsertTime:    types.Time(time.UnixMilli(1638342348000)),
			TransferType:  1,
			ConfirmTimes:  "0/0",
		}}
		assert.Equal(t, exp, result, "DepositHistory should decode every field")
	}
}

func TestFiatDepositHistory(t *testing.T) {
	t.Parallel()
	_, err := e.FiatDepositHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "FiatDepositHistory must reject a nil request")

	t.Run("sends a past end time", func(t *testing.T) {
		t.Parallel()
		past := time.Now().Add(-time.Hour)
		ex := signedRequestExchange(t, http.MethodGet, "/sapi/v1/fiatpayment/query/deposit/history", url.Values{"endTime": {strconv.FormatInt(past.UnixMilli(), 10)}}, `{}`)
		_, err := ex.FiatDepositHistory(t.Context(), &FiatHistoryRequest{EndTime: past})
		require.NoError(t, err, "FiatDepositHistory must not error")
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	result, err := e.FiatDepositHistory(t.Context(), &FiatHistoryRequest{})
	require.NoError(t, err, "FiatDepositHistory must not error")
	require.NotNil(t, result, "FiatDepositHistory must return the deposits")
	if mockTests && !e.HTTPRecording {
		exp := &FiatHistoryResponse{AssetLogRecordList: []FiatAssetLogRecord{{
			OrderID:        "c3415d574fa747df88a75c66c037f890",
			PaymentAccount: "ab13f629-b074-470a-bc80-b830e169691f",
			PaymentChannel: "MODERNTREASURY",
			PaymentMethod:  "ACH",
			OrderStatus:    "Successful",
			FiatCurrency:   currency.USD,
			Amount:         0.99,
			TransactionFee: 0.01,
		}}}
		assert.Equal(t, exp, result, "FiatDepositHistory should decode every field")
	}
}

func TestGetSubAccountDepositAddress(t *testing.T) {
	t.Parallel()
	_, err := e.GetSubAccountDepositAddress(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetSubAccountDepositAddress must reject a nil request")
	_, err = e.GetSubAccountDepositAddress(t.Context(), &SubAccountDepositAddressRequest{Coin: currency.BNB})
	require.ErrorIs(t, err, errEmailRequired, "GetSubAccountDepositAddress must reject a request without an email")
	_, err = e.GetSubAccountDepositAddress(t.Context(), &SubAccountDepositAddressRequest{Email: "sub@test.com"})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetSubAccountDepositAddress must reject a request without a coin")

	t.Run("sends the set network", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			network string
			exp     url.Values
		}{
			{name: "default network", exp: url.Values{"email": {"sub@test.com"}, "coin": {"BNB"}}},
			{name: "network", network: "BSC", exp: url.Values{"email": {"sub@test.com"}, "coin": {"BNB"}, "network": {"BSC"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := signedRequestExchange(t, http.MethodGet, "/sapi/v1/capital/sub-account/deposit/address", tc.exp, `{}`)
				_, err := ex.GetSubAccountDepositAddress(t.Context(), &SubAccountDepositAddressRequest{Email: "sub@test.com", Coin: currency.NewCode("bnb"), Network: tc.network})
				require.NoError(t, err, "GetSubAccountDepositAddress must not error")
			})
		}
	})

	// depositAddressAs gets a sub-account's deposit address as a run of the given mode: live runs ask about the first
	// sub-account listed, while replays and recordings ask about the fixture's and only replays check the recorded reply
	depositAddressAs := func(tb testing.TB, ex *Exchange, mocked, recording bool) {
		tb.Helper()
		email := "sub@test.com"
		if !mocked {
			subAccounts, err := ex.GetSubAccountInformation(tb.Context(), nil)
			require.NoError(tb, err, "GetSubAccountInformation must not error")
			require.NotNil(tb, subAccounts, "GetSubAccountInformation must return the sub-accounts")
			if len(subAccounts.SubAccounts) == 0 {
				tb.Skip("the account has no sub-accounts")
			}
			email = subAccounts.SubAccounts[0].Email
		}
		result, err := ex.GetSubAccountDepositAddress(tb.Context(), &SubAccountDepositAddressRequest{Email: email, Coin: currency.BNB})
		require.NoError(tb, err, "GetSubAccountDepositAddress must not error")
		require.NotNil(tb, result, "GetSubAccountDepositAddress must return an address")
		if mocked && !recording {
			exp := &DepositAddressResponse{Coin: currency.BNB, Address: "0xf79b6274f18425441b8f05c0a711d171c0fe119f", URL: "https://etherscan.io/address/0xf79b6274f18425441b8f05c0a711d171c0fe119f"}
			assert.Equal(tb, exp, result, "GetSubAccountDepositAddress should decode every field")
			return
		}
		assert.NotEmpty(tb, result.Address, "GetSubAccountDepositAddress should return an address")
	}
	// depositAddress gets a sub-account's deposit address as this run's mode and ex's recording require
	depositAddress := func(tb testing.TB, ex *Exchange) {
		tb.Helper()
		depositAddressAs(tb, ex, mockTests, ex.HTTPRecording)
	}

	t.Run("a recording asks about the fixture's sub-account without checking the reply", func(t *testing.T) {
		// Not parallel, as it swaps depositAddressAs, which the parallel subtests and the call for e use, for a spy
		if !mockTests {
			t.Skip("recordings run in the mock build")
		}
		body := depositAddressAs
		t.Cleanup(func() { depositAddressAs = body })
		var called, mocked, recording bool
		depositAddressAs = func(_ testing.TB, _ *Exchange, m, r bool) { called, mocked, recording = true, m, r }
		require.Empty(t, requestsWhileRecording(t, depositAddress), "the spy must send no request")
		require.True(t, called, "the call for e must pass its modes to the spy")
		// The reply differs from the fixture's, which only replays compare against
		ex := routedTestExchange(t, map[string]http.HandlerFunc{
			http.MethodGet + " /sapi/v1/capital/sub-account/deposit/address": reply(t, url.Values{"email": {"sub@test.com"}, "coin": {"BNB"}}, `{"coin":"BNB","address":"recorded-address"}`),
		})
		body(t, ex, mocked, recording)
	})

	t.Run("a recording sends the replay's request", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("recordings run in the mock build")
		}
		var failures []string
		sent := requestsWhileRecording(t, func(tb testing.TB, ex *Exchange) {
			tb.Helper()
			failures = testutils.RecordFailures(tb, func(tb testing.TB) {
				tb.Helper()
				depositAddress(tb, ex)
			})
		})
		assert.Equal(t, []string{http.MethodGet + " /sapi/v1/capital/sub-account/deposit/address"}, sent, "a recording should send the deposit address request without listing the sub-accounts first")
		require.Len(t, failures, 1, "the refused request must be the only failure")
		assert.Contains(t, failures[0], url.Values{"email": {"sub@test.com"}, "coin": {"BNB"}}.Encode(), "a recording should ask about the fixture's sub-account and coin")
	})

	t.Run("a replay compares the reply with the fixture's", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("replays run in the mock build")
		}
		ex := routedTestExchange(t, map[string]http.HandlerFunc{
			http.MethodGet + " /sapi/v1/capital/sub-account/deposit/address": reply(t, url.Values{"email": {"sub@test.com"}, "coin": {"BNB"}}, `{"coin":"BNB","address":"another-address"}`),
		})
		failures := testutils.RecordFailures(t, func(tb testing.TB) {
			tb.Helper()
			depositAddress(tb, ex)
		})
		require.Len(t, failures, 1, "a reply unlike the fixture's must fail one check")
		assert.Contains(t, failures[0], "GetSubAccountDepositAddress should decode every field", "a replay should compare the reply with the fixture's")
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	depositAddress(t, e)
}

func TestGetSubAccountDepositHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetSubAccountDepositHistory(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetSubAccountDepositHistory must reject a nil request")
	_, err = e.GetSubAccountDepositHistory(t.Context(), &SubAccountDepositHistoryRequest{Coin: currency.BTC})
	require.ErrorIs(t, err, errEmailRequired, "GetSubAccountDepositHistory must reject a request without an email")
	start := time.UnixMilli(1652942429211)
	_, err = e.GetSubAccountDepositHistory(t.Context(), &SubAccountDepositHistoryRequest{Email: "sub@test.com", StartTime: start, EndTime: start.Add(-time.Second)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetSubAccountDepositHistory must reject a start after the end")

	t.Run("sends the set filters", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			req  *SubAccountDepositHistoryRequest
			exp  url.Values
		}{
			{name: "email only", req: &SubAccountDepositHistoryRequest{Email: "sub@test.com"}, exp: url.Values{"email": {"sub@test.com"}}},
			{
				name: "every filter",
				req:  &SubAccountDepositHistoryRequest{Email: "sub@test.com", Coin: currency.NewCode("btc"), Status: new(uint64(0)), StartTime: start, EndTime: start.Add(time.Hour), Limit: 500, Offset: 10},
				exp:  url.Values{"email": {"sub@test.com"}, "coin": {"BTC"}, "status": {"0"}, "startTime": {"1652942429211"}, "endTime": {"1652946029211"}, "limit": {"500"}, "offset": {"10"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := signedRequestExchange(t, http.MethodGet, "/sapi/v1/capital/sub-account/deposit/history", tc.exp, `[]`)
				_, err := ex.GetSubAccountDepositHistory(t.Context(), tc.req)
				require.NoError(t, err, "GetSubAccountDepositHistory must not error")
			})
		}
	})

	// depositHistoryAs gets a sub-account's deposits as a run of the given mode: live runs ask about the first sub-account
	// listed, while replays and recordings ask about the fixture's and only replays check the recorded reply
	depositHistoryAs := func(tb testing.TB, ex *Exchange, mocked, recording bool) {
		tb.Helper()
		email := "sub@test.com"
		if !mocked {
			subAccounts, err := ex.GetSubAccountInformation(tb.Context(), nil)
			require.NoError(tb, err, "GetSubAccountInformation must not error")
			require.NotNil(tb, subAccounts, "GetSubAccountInformation must return the sub-accounts")
			if len(subAccounts.SubAccounts) == 0 {
				tb.Skip("the account has no sub-accounts")
			}
			email = subAccounts.SubAccounts[0].Email
		}
		result, err := ex.GetSubAccountDepositHistory(tb.Context(), &SubAccountDepositHistoryRequest{Email: email})
		require.NoError(tb, err, "GetSubAccountDepositHistory must not error")
		if mocked && !recording {
			exp := []DepositRecordResponse{{
				Amount:        9.9749,
				Coin:          currency.BTC,
				Network:       "btc",
				Status:        4,
				Address:       "bc1qxurvdd7tzn09agdvg3j8xpm3f7e978y07wg83s",
				TransactionID: "0x1b4b8c8090d15e3c1b0476b1c19118b1f00066e01de567cd7bc5b6e9c100193f",
				InsertTime:    types.Time(time.UnixMilli(1652942429211)),
				ConfirmTimes:  "0/0",
			}}
			assert.Equal(tb, exp, result, "GetSubAccountDepositHistory should decode every field")
		}
	}
	// depositHistory gets a sub-account's deposits as this run's mode and ex's recording require
	depositHistory := func(tb testing.TB, ex *Exchange) {
		tb.Helper()
		depositHistoryAs(tb, ex, mockTests, ex.HTTPRecording)
	}

	t.Run("a recording asks about the fixture's sub-account without checking the reply", func(t *testing.T) {
		// Not parallel, as it swaps depositHistoryAs, which the parallel subtests and the call for e use, for a spy
		if !mockTests {
			t.Skip("recordings run in the mock build")
		}
		body := depositHistoryAs
		t.Cleanup(func() { depositHistoryAs = body })
		var called, mocked, recording bool
		depositHistoryAs = func(_ testing.TB, _ *Exchange, m, r bool) { called, mocked, recording = true, m, r }
		require.Empty(t, requestsWhileRecording(t, depositHistory), "the spy must send no request")
		require.True(t, called, "the call for e must pass its modes to the spy")
		// The reply differs from the fixture's, which only replays compare against
		ex := routedTestExchange(t, map[string]http.HandlerFunc{
			http.MethodGet + " /sapi/v1/capital/sub-account/deposit/history": reply(t, url.Values{"email": {"sub@test.com"}}, `[{"amount":"1","coin":"BTC"}]`),
		})
		body(t, ex, mocked, recording)
	})

	t.Run("a recording sends the replay's request", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("recordings run in the mock build")
		}
		var failures []string
		sent := requestsWhileRecording(t, func(tb testing.TB, ex *Exchange) {
			tb.Helper()
			failures = testutils.RecordFailures(tb, func(tb testing.TB) {
				tb.Helper()
				depositHistory(tb, ex)
			})
		})
		assert.Equal(t, []string{http.MethodGet + " /sapi/v1/capital/sub-account/deposit/history"}, sent, "a recording should send the deposit history request without listing the sub-accounts first")
		require.Len(t, failures, 1, "the refused request must be the only failure")
		assert.Contains(t, failures[0], url.Values{"email": {"sub@test.com"}}.Encode(), "a recording should ask about the fixture's sub-account")
	})

	t.Run("a replay compares the reply with the fixture's", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("replays run in the mock build")
		}
		ex := routedTestExchange(t, map[string]http.HandlerFunc{
			http.MethodGet + " /sapi/v1/capital/sub-account/deposit/history": reply(t, url.Values{"email": {"sub@test.com"}}, `[{"amount":"2","coin":"ETH"}]`),
		})
		failures := testutils.RecordFailures(t, func(tb testing.TB) {
			tb.Helper()
			depositHistory(tb, ex)
		})
		require.Len(t, failures, 1, "a reply unlike the fixture's must fail one check")
		assert.Contains(t, failures[0], "GetSubAccountDepositHistory should decode every field", "a replay should compare the reply with the fixture's")
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	depositHistory(t, e)
}
