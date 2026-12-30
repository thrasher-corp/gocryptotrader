package bitfinex

import (
	"errors"
	"net/http"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// testThalexCurrency is USDt on Ethereum, which the docs' Thalex examples transfer
var testThalexCurrency = currency.NewCode("USE")

// testThalexTwoFactorToken returns the docs' example one time password, which the recorded Thalex requests hold
func testThalexTwoFactorToken() *TwoFactorToken {
	return &TwoFactorToken{Method: TwoFactorMethodOneTimePassword, Token: "123456"}
}

// testThalexPasskeyTransfer returns a transfer with every field of a passkey the Thalex transfers use, which
// testThalexPasskeyTransferBody requests
func testThalexPasskeyTransfer() *ThalexTransferRequest {
	return &ThalexTransferRequest{Currency: currency.NewCode("eth"), Amount: 0.5, TwoFactorToken: &TwoFactorToken{
		Method: TwoFactorMethodU2F,
		Response: &WebAuthnAssertion{
			ID:       "id1",
			RawID:    "raw1",
			Response: &WebAuthnAssertionResponse{ClientDataJSON: "client", AttestationObject: "attestation", Signature: "signature", UserHandle: "user"},
		},
	}}
}

const testThalexPasskeyTransferBody = `{"provider":"thalex","amount":"0.5","ccy":"ETH","tfaToken":{"method":"u2f","response":{"id":"id1","rawId":"raw1","response":{"attestationObject":"attestation","clientDataJSON":"client","signature":"signature","userHandle":"user"}}}}`

// liveOneTimePasswordSent records that a live Thalex transfer has sent the credentials' one time password, which
// Bitfinex may take only once
var liveOneTimePasswordSent atomic.Bool

// liveThalexTransfer returns a transfer of more bitcoin than will ever exist, so Bitfinex refuses it without moving funds,
// carrying the one time password the credentials hold, as a Thalex transfer needs a live one. It skips a live test when
// they hold none, or when another live transfer has sent it
func liveThalexTransfer(t *testing.T) *ThalexTransferRequest {
	t.Helper()
	creds, err := e.GetCredentials(t.Context())
	require.NoError(t, err, "GetCredentials must not error")
	if creds.OneTimePassword == "" {
		t.Skip("A Thalex transfer needs a live one time password, which apiCredentials' OneTimePassword supplies")
	}
	if !liveOneTimePasswordSent.CompareAndSwap(false, true) {
		t.Skip("Another live Thalex transfer has sent the one time password, so run this test alone with a fresh one")
	}
	return &ThalexTransferRequest{
		Currency:       currency.BTC,
		Amount:         liveUnaffordableBitcoin,
		TwoFactorToken: &TwoFactorToken{Method: TwoFactorMethodOneTimePassword, Token: creds.OneTimePassword},
	}
}

// skipWithoutThalexOnboarding skips a live test whose request Bitfinex refused as the account has not completed Thalex
// onboarding, with the errors the Thalex docs give for it
func skipWithoutThalexOnboarding(t *testing.T, err error) {
	t.Helper()
	var apiErr *APIError
	if !mockTests && errors.As(err, &apiErr) && (apiErr.Message == "ERR_NOT_FOUND_USER" || apiErr.Message == "ERR_NOT_ALLOWED") {
		t.Skip("The account has not completed Thalex onboarding")
	}
}

// requireThalexAmountRefused requires a live Thalex transfer of more bitcoin than will ever exist to be refused with
// ERR_WRONG_AMOUNT, the Thalex docs' error for an amount that has not passed validation, skipping when the account has
// not completed Thalex onboarding. Bitfinex's answer to it is unrecorded, so the refusal is logged
func requireThalexAmountRefused(t *testing.T, err error, method string) {
	t.Helper()
	skipWithoutThalexOnboarding(t, err)
	require.Errorf(t, err, "%s must be refused, as its live transfer is built to be refused", method)
	t.Logf("%s was refused: %v", method, err)
	var apiErr *APIError
	require.ErrorAsf(t, err, &apiErr, "%s must be refused by Bitfinex rather than fail without its answer", method)
	assert.Equalf(t, "ERR_WRONG_AMOUNT", apiErr.Message, "%s should be refused for its amount", method)
}

// newThalexErrorServerExchange returns an exchange whose requests Bitfinex refuses as the Thalex docs show, with an
// error array and an internal server error status
func newThalexErrorServerExchange(t *testing.T) *Exchange {
	t.Helper()
	return newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, err := w.Write([]byte(`["error",null,"ERR_WRONG_AMOUNT"]`))
		assert.NoError(t, err, "Writing the response should not error")
	}))
}

func TestRequestThalexDeposit(t *testing.T) {
	t.Parallel()
	_, err := e.RequestThalexDeposit(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "RequestThalexDeposit must reject a nil request")
	_, err = e.RequestThalexDeposit(t.Context(), &ThalexTransferRequest{Currency: currency.USDT, Amount: 1, TwoFactorToken: testThalexTwoFactorToken()})
	require.ErrorIs(t, err, errInvalidThalexCurrency, "RequestThalexDeposit must refuse a currency Thalex does not take")

	req := &ThalexTransferRequest{Currency: testThalexCurrency, Amount: 1000, TwoFactorToken: testThalexTwoFactorToken()}
	_, err = newResponseServerExchange(t, `null`).RequestThalexDeposit(t.Context(), req)
	assert.ErrorIs(t, err, common.ErrNoResponse, "RequestThalexDeposit should error for a null response")
	_, err = newUnavailableServerExchange(t).RequestThalexDeposit(t.Context(), req)
	assert.ErrorIs(t, err, request.ErrBadStatus, "RequestThalexDeposit should return the request failure")
	_, err = newThalexErrorServerExchange(t).RequestThalexDeposit(t.Context(), req)
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr, "RequestThalexDeposit must return the error Bitfinex reports")
	assert.Equal(t, &APIError{Message: "ERR_WRONG_AMOUNT"}, apiErr, "RequestThalexDeposit should decode the reported error")

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("The mock records no reply to a request built to be refused")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.RequestThalexDeposit(t.Context(), liveThalexTransfer(t))
		requireThalexAmountRefused(t, err, "RequestThalexDeposit")
	})

	if mockTests && !e.HTTPRecording {
		result, err := e.RequestThalexDeposit(t.Context(), req)
		require.NoError(t, err, "RequestThalexDeposit must not error")
		exp := &ThalexTransferResponse{
			Type:               "deposit",
			DestinationAddress: "0x1d341cR1512C6s1984da95C15BfF2B9F3A29345e1",
			Amount:             1000,
			Currency:           testThalexCurrency,
			CreatedAt:          types.Time(time.UnixMilli(1732125293487)),
			UpdatedAt:          types.Time(time.UnixMilli(1732125295060)),
			ID:                 "f1e86378-d5fb-420f-b429-716b88c64c23",
			Status:             "PENDING",
		}
		assert.Equal(t, exp, result, "RequestThalexDeposit should decode every field")
	}

	t.Run("a passkey", func(t *testing.T) {
		t.Parallel()
		ex := newRequestCheckExchange(t, http.StatusOK, `{"type":"deposit","status":"PENDING"}`, "POST /v2/auth/w/ext/wallets/deposits/request "+testThalexPasskeyTransferBody)
		_, err := ex.RequestThalexDeposit(t.Context(), testThalexPasskeyTransfer())
		assert.NoError(t, err, "RequestThalexDeposit should not error with a passkey")
	})
}

func TestRequestThalexWithdrawal(t *testing.T) {
	t.Parallel()
	_, err := e.RequestThalexWithdrawal(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "RequestThalexWithdrawal must reject a nil request")
	_, err = e.RequestThalexWithdrawal(t.Context(), &ThalexTransferRequest{Currency: testThalexCurrency, Amount: 90})
	require.ErrorIs(t, err, errTwoFactorTokenRequired, "RequestThalexWithdrawal must require a two factor token")

	req := &ThalexTransferRequest{Currency: testThalexCurrency, Amount: 90, TwoFactorToken: testThalexTwoFactorToken()}
	_, err = newResponseServerExchange(t, `null`).RequestThalexWithdrawal(t.Context(), req)
	assert.ErrorIs(t, err, common.ErrNoResponse, "RequestThalexWithdrawal should error for a null response")
	_, err = newUnavailableServerExchange(t).RequestThalexWithdrawal(t.Context(), req)
	assert.ErrorIs(t, err, request.ErrBadStatus, "RequestThalexWithdrawal should return the request failure")
	_, err = newThalexErrorServerExchange(t).RequestThalexWithdrawal(t.Context(), req)
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr, "RequestThalexWithdrawal must return the error Bitfinex reports")
	assert.Equal(t, &APIError{Message: "ERR_WRONG_AMOUNT"}, apiErr, "RequestThalexWithdrawal should decode the reported error")

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("The mock records no reply to a request built to be refused")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.RequestThalexWithdrawal(t.Context(), liveThalexTransfer(t))
		requireThalexAmountRefused(t, err, "RequestThalexWithdrawal")
	})

	if mockTests && !e.HTTPRecording {
		result, err := e.RequestThalexWithdrawal(t.Context(), req)
		require.NoError(t, err, "RequestThalexWithdrawal must not error")
		exp := &ThalexTransferResponse{
			Type:               "withdraw",
			DestinationAddress: "0x1d341cR1512C6s1984da95C15BfF2B9F3A29345e1",
			Amount:             90,
			Currency:           testThalexCurrency,
			CreatedAt:          types.Time(time.UnixMilli(1732126385718)),
			UpdatedAt:          types.Time(time.UnixMilli(1732126385718)),
			ID:                 "f70a4286-6f7c-4af8-931f-3e89f74ebdf3",
			Status:             "PENDING",
		}
		assert.Equal(t, exp, result, "RequestThalexWithdrawal should decode every field")
	}

	t.Run("a fee", func(t *testing.T) {
		t.Parallel()
		result, err := newResponseServerExchange(t, `{"type":"withdraw","addressDest":"0x1d341cR1512C6s1984da95C15BfF2B9F3A29345e1","amount":"90","ccy":"USE",`+
			`"createdAt":1732126385718,"updatedAt":1732126385718,"id":"f70a4286-6f7c-4af8-931f-3e89f74ebdf3","status":"PENDING","fee":"1.5"}`).RequestThalexWithdrawal(t.Context(), req)
		require.NoError(t, err, "RequestThalexWithdrawal must not error")
		assert.Equal(t, types.Number(1.5), result.Fee, "RequestThalexWithdrawal should decode the fee")
	})

	t.Run("a passkey", func(t *testing.T) {
		t.Parallel()
		ex := newRequestCheckExchange(t, http.StatusOK, `{"type":"withdraw","status":"PENDING"}`, "POST /v2/auth/w/ext/wallets/withdrawals/request "+testThalexPasskeyTransferBody)
		_, err := ex.RequestThalexWithdrawal(t.Context(), testThalexPasskeyTransfer())
		assert.NoError(t, err, "RequestThalexWithdrawal should not error with a passkey")
	})
}

func TestGetThalexFreeTransferCount(t *testing.T) {
	t.Parallel()
	t.Run("the account's free transfer count", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetThalexFreeTransferCount(t.Context())
		skipWithoutThalexOnboarding(t, err)
		require.NoError(t, err, "GetThalexFreeTransferCount must not error")
		if mockTests {
			exp := &ThalexFreeTransferCountResponse{
				Deposits:    ThalexFreeTransfers{Available: 1, ResetsAt: types.Time(time.UnixMilli(1732147200000))},
				Withdrawals: ThalexFreeTransfers{},
			}
			assert.Equal(t, exp, result, "GetThalexFreeTransferCount should decode every field")
		}
	})

	t.Run("free withdrawals", func(t *testing.T) {
		t.Parallel()
		result, err := newResponseServerExchange(t, `{"deposits":{"available":0,"resetsAt":null},"withdrawals":{"available":2,"resetsAt":1732147200000}}`).GetThalexFreeTransferCount(t.Context())
		require.NoError(t, err, "GetThalexFreeTransferCount must not error")
		assert.Equal(t, &ThalexFreeTransferCountResponse{Withdrawals: ThalexFreeTransfers{Available: 2, ResetsAt: types.Time(time.UnixMilli(1732147200000))}}, result, "GetThalexFreeTransferCount should decode the free withdrawals")
	})

	_, err := newResponseServerExchange(t, `null`).GetThalexFreeTransferCount(t.Context())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetThalexFreeTransferCount should error for a null response")
	_, err = newUnavailableServerExchange(t).GetThalexFreeTransferCount(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetThalexFreeTransferCount should return the request failure")
}

func TestNewThalexTransferBody(t *testing.T) {
	t.Parallel()
	t.Run("every digit of an amount", func(t *testing.T) {
		t.Parallel()
		body, err := newThalexTransferBody(&ThalexTransferRequest{Currency: currency.BTC, Amount: 1234567.1234567892, TwoFactorToken: testThalexTwoFactorToken()})
		require.NoError(t, err, "newThalexTransferBody must not error")
		assert.Equal(t, "1234567.1234567892", body.Amount, "newThalexTransferBody should send the amount exactly")
	})

	// Serial, as newThalexTransferBody is called again after these cases
	for _, tc := range []struct {
		name string
		req  *ThalexTransferRequest
		err  error
	}{
		{"no currency", &ThalexTransferRequest{Amount: 1, TwoFactorToken: testThalexTwoFactorToken()}, currency.ErrCurrencyCodeEmpty},
		{"USDT, which Thalex takes as USE", &ThalexTransferRequest{Currency: currency.USDT, Amount: 1, TwoFactorToken: testThalexTwoFactorToken()}, errInvalidThalexCurrency},
		{"no amount", &ThalexTransferRequest{Currency: currency.BTC, TwoFactorToken: testThalexTwoFactorToken()}, errInvalidAmount},
		{"a negative amount", &ThalexTransferRequest{Currency: currency.BTC, Amount: -1, TwoFactorToken: testThalexTwoFactorToken()}, errInvalidAmount},
		{"no two factor token", &ThalexTransferRequest{Currency: currency.BTC, Amount: 1}, errTwoFactorTokenRequired},
		{"an invalid two factor token", &ThalexTransferRequest{Currency: currency.BTC, Amount: 1, TwoFactorToken: &TwoFactorToken{Method: TwoFactorMethodU2F}}, errTwoFactorAssertionRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := newThalexTransferBody(tc.req)
			assert.ErrorIsf(t, err, tc.err, "newThalexTransferBody should refuse %s", tc.name)
		})
	}

	req := testThalexPasskeyTransfer()
	body, err := newThalexTransferBody(req)
	require.NoError(t, err, "newThalexTransferBody must not error")
	assert.Equal(t, &thalexTransferBody{Provider: thalexProvider, Amount: "0.5", Currency: "ETH", TwoFactorToken: req.TwoFactorToken}, body, "newThalexTransferBody should send the currency in upper case")
	encoded, err := json.Marshal(body)
	require.NoError(t, err, "Marshal must not error")
	assert.JSONEq(t, testThalexPasskeyTransferBody, string(encoded), "A Thalex transfer body should hold the docs' keys")
}
