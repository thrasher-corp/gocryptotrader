package bitfinex

import (
	"context"
	"encoding/base64"
	"encoding/hex"
	"net/http"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/crypto"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/portfolio/banking"
	"github.com/thrasher-corp/gocryptotrader/portfolio/withdraw"
)

// testWireReply is Bitfinex's reply to a wire withdrawal it takes
const testWireReply = `[{"status":"success","message":"Your withdrawal request has been successfully submitted.","withdrawal_id":586829}]`

// testWireWithdrawal returns the wire withdrawal the recorded replies answer
func testWireWithdrawal() *withdraw.Request {
	return &withdraw.Request{
		Exchange: e.Name, Currency: currency.USD, Amount: 1000, Description: "test", Type: withdraw.Fiat,
		Fiat: withdraw.FiatRequest{Bank: banking.Account{
			Enabled: true, AccountName: "Satoshi Nakamoto", AccountNumber: "12345", BankName: "Federal Reserve Bank", BankAddress: "33 Liberty Street",
			BankPostalCity: "New York", BankCountry: "United States", SWIFTCode: "FRNYUS33", SupportedCurrencies: "USD", SupportedExchanges: e.Name,
		}},
	}
}

// newTestWire returns testWireWithdrawal, with every detail v1 takes when full, and the payload it is sent as but for its
// nonce
func newTestWire(full bool) (w *withdraw.Request, payload map[string]any) {
	w = testWireWithdrawal()
	payload = map[string]any{
		"request": "/v1/withdraw", "withdraw_type": "wire", "walletselected": "exchange", "amount": "1000", "currency": "USD",
		"account_name": "Satoshi Nakamoto", "account_number": "12345", "swift": "FRNYUS33", "detail_payment": "test",
		"bank_name": "Federal Reserve Bank", "bank_address": "33 Liberty Street", "bank_city": "New York", "bank_country": "United States",
	}
	if full {
		w.Fiat.IsExpressWire, w.Fiat.RequiresIntermediaryBank, payload["expressWire"] = true, true, 1.0
		w.Fiat.IntermediaryBankName, payload["intermediary_bank_name"] = "Intermediary Bank", "Intermediary Bank"
		w.Fiat.IntermediaryBankAddress, payload["intermediary_bank_address"] = "1 Bank Street", "1 Bank Street"
		w.Fiat.IntermediaryBankCity, payload["intermediary_bank_city"] = "London", "London"
		w.Fiat.IntermediaryBankCountry, payload["intermediary_bank_country"] = "United Kingdom", "United Kingdom"
		w.Fiat.IntermediaryBankAccountNumber, payload["intermediary_bank_account"] = 123456789, "123456789"
		w.Fiat.IntermediarySwiftCode, payload["intermediary_bank_swift"] = "INTRGB2L", "INTRGB2L"
	}
	return w, payload
}

// liveWireWithdrawal returns a wire withdrawal of more dollars than any account holds, to a placeholder bank account, for
// live cases built to be refused
func liveWireWithdrawal() *withdraw.Request {
	return &withdraw.Request{
		Exchange: e.Name, Currency: currency.USD, Amount: liveUnaffordableDollars, Description: "GCT live test", Type: withdraw.Fiat,
		Fiat: withdraw.FiatRequest{Bank: banking.Account{
			Enabled: true, AccountName: "GCT live test", AccountNumber: "0", BankName: "GCT live test", BankAddress: "GCT live test",
			BankPostalCity: "GCT live test", BankCountry: "GCT live test", SWIFTCode: "GCTTESTXXXX", SupportedCurrencies: "USD", SupportedExchanges: e.Name,
		}},
	}
}

func TestRequestFiatWithdrawal(t *testing.T) {
	t.Parallel()
	_, err := e.RequestFiatWithdrawal(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "RequestFiatWithdrawal must reject a nil request")
	_, err = e.RequestFiatWithdrawal(t.Context(), &FiatWithdrawalRequest{Wallet: "novel", Withdrawal: &withdraw.Request{}})
	require.ErrorIs(t, err, errInvalidAccountWallet, "RequestFiatWithdrawal must need a wallet")
	_, err = e.RequestFiatWithdrawal(t.Context(), &FiatWithdrawalRequest{Wallet: WalletTypeExchange, Withdrawal: &withdraw.Request{}})
	require.ErrorIs(t, err, errInvalidAmount, "RequestFiatWithdrawal must need an amount")
	t.Run("a negative amount", func(t *testing.T) {
		t.Parallel()
		_, err := newRefusingTestExchange(t).RequestFiatWithdrawal(t.Context(), &FiatWithdrawalRequest{Wallet: WalletTypeExchange, Withdrawal: &withdraw.Request{Amount: -1}})
		assert.ErrorIs(t, err, errInvalidAmount, "RequestFiatWithdrawal should refuse a negative amount")
	})
	for name, id := range map[string]string{"an ID of 0": `,"withdrawal_id":0`, "a null ID": `,"withdrawal_id":null`, "no ID": ""} {
		t.Run("a refusal sent as success with "+name, func(t *testing.T) {
			t.Parallel()
			ex := newResponseServerExchange(t, `[{"status":"success","message":"Settlement / Transfer in progress, please try again in few seconds"`+id+`}]`)
			resp, err := ex.RequestFiatWithdrawal(t.Context(), &FiatWithdrawalRequest{Wallet: WalletTypeExchange, Withdrawal: testWireWithdrawal()})
			require.ErrorIs(t, err, errFiatWithdrawalFailed, "RequestFiatWithdrawal must error for a withdrawal without an ID")
			assert.EqualError(t, err, errFiatWithdrawalFailed.Error()+": success without a withdrawal ID: Settlement / Transfer in progress, please try again in few seconds", "RequestFiatWithdrawal should return the reply's status and Bitfinex's reason")
			assert.Nil(t, resp, "RequestFiatWithdrawal should return no withdrawal")
		})
	}

	var payload map[string]any
	account := &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret}
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/v1/withdraw", r.URL.Path, "a wire should be sent to v1's withdraw endpoint")
		assert.Equal(t, account.Key, r.Header.Get("X-BFX-APIKEY"), "a v1 request should send its account's API key")
		encoded := r.Header.Get("X-BFX-PAYLOAD")
		signature, err := crypto.GetHMAC(crypto.HashSHA512_384, []byte(encoded), []byte(account.Secret))
		if assert.NoError(t, err, "GetHMAC should not error") {
			assert.Equal(t, hex.EncodeToString(signature), r.Header.Get("X-BFX-SIGNATURE"), "a v1 request should sign its base64 encoded payload")
		}
		decoded, err := base64.StdEncoding.DecodeString(encoded)
		assert.NoError(t, err, "a v1 request's payload should be base64 encoded")
		payload = nil
		assert.NoError(t, json.Unmarshal(decoded, &payload), "a v1 request's payload should be JSON")
		assert.Equal(t, "/v1/withdraw", payload["request"], "a v1 request's payload should name its path")
		nonceText, _ := payload["nonce"].(string)
		nonce, err := strconv.ParseInt(nonceText, 10, 64)
		// v1 and v2 requests take their nonces from one counter, started at the time in nanoseconds
		if assert.NoError(t, err, "a v1 request's nonce should be an integer") {
			assert.Greater(t, nonce, time.Now().Add(-time.Hour).UnixNano(), "a v1 request should send a nanosecond nonce")
		}
		_, err = w.Write([]byte(testWireReply))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	newWithdrawal := func() *withdraw.Request {
		w := testWireWithdrawal()
		w.Exchange, w.Fiat.Bank.SupportedExchanges, w.Description = ex.Name, ex.Name, ""
		w.Fiat.IsExpressWire, w.Fiat.RequiresIntermediaryBank = true, true
		w.Fiat.IntermediaryBankName, w.Fiat.IntermediaryBankAccountNumber = "Intermediary Bank", 123456789
		return w
	}
	w := newWithdrawal()
	_, err = ex.RequestFiatWithdrawal(t.Context(), &FiatWithdrawalRequest{Wallet: WalletTypeExchange, Withdrawal: w})
	require.NoError(t, err, "RequestFiatWithdrawal must not error")
	assert.NotContains(t, payload, "account_address", "a wire should send no account holder's address, which GCT does not hold")
	assert.Equal(t, "33 Liberty Street", payload["bank_address"], "a wire should send the bank's address")
	assert.Equal(t, 1.0, payload["expressWire"], "an express wire should be flagged 1, as the docs ask")
	assert.Equal(t, "123456789", payload["intermediary_bank_account"], "a wire should send its intermediary bank's account number exactly")
	assert.Equal(t, WalletTypeExchange, payload["walletselected"], "a wire should name the exchange wallet as v1 does")
	// The cases share ex and the payload it records, so each also checks that a call keeps nothing from the last
	for wallet, exp := range map[string]string{WalletTypeMargin: "trading", WalletTypeFunding: "deposit"} {
		t.Run(wallet, func(t *testing.T) {
			_, err = ex.RequestFiatWithdrawal(t.Context(), &FiatWithdrawalRequest{Wallet: wallet, Withdrawal: newWithdrawal()})
			require.NoErrorf(t, err, "RequestFiatWithdrawal must not error for the %s wallet", wallet)
			assert.Equalf(t, exp, payload["walletselected"], "a wire should name the %s wallet as v1 does", wallet)
		})
	}

	for _, tc := range []struct {
		name, iban string
		express    bool
	}{
		{name: "an express wire without an intermediary bank", express: true},
		{name: "an express wire without an intermediary bank but with an IBAN for one", iban: "DE89370400440532013000", express: true},
		{name: "a wire of its bank's details and a description alone"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			direct := newWithdrawal()
			direct.Fiat.RequiresIntermediaryBank, direct.Fiat.IntermediaryIBAN = false, tc.iban
			if !tc.express {
				direct.Description, direct.Fiat = "test", withdraw.FiatRequest{Bank: direct.Fiat.Bank}
			}
			payload = nil // Otherwise a call that sends nothing would pass on the last case's payload
			_, err := ex.RequestFiatWithdrawal(t.Context(), &FiatWithdrawalRequest{Wallet: WalletTypeExchange, Withdrawal: direct})
			require.NoError(t, err, "RequestFiatWithdrawal must not error")
			_, exp := newTestWire(false)
			exp["nonce"] = payload["nonce"]
			if tc.express {
				exp["expressWire"] = 1.0
				delete(exp, "detail_payment")
			}
			assert.Equal(t, exp, payload, "a wire should send its bank's details without an intermediary bank, and name one or flag itself express only when it needs to")
		})
	}

	w = newWithdrawal()
	w.Fiat.IsExpressWire = false
	w.Fiat.IntermediaryIBAN = "DE89370400440532013000"
	_, err = ex.RequestFiatWithdrawal(t.Context(), &FiatWithdrawalRequest{Wallet: WalletTypeExchange, Withdrawal: w})
	require.NoError(t, err, "RequestFiatWithdrawal must not error")
	assert.NotContains(t, payload, "expressWire", "a normal wire should leave the express flag out")
	assert.Equal(t, "DE89370400440532013000", payload["intermediary_bank_account"], "a wire should send its intermediary bank's IBAN as its account")

	// The cases share ex in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		account float64
		err     error
	}{
		{account: 0, err: errIntermediaryBankAccountRequired},
		{account: 123456789012345678, err: errIntermediaryBankAccountInexact},
		{account: 1 << 53, err: errIntermediaryBankAccountInexact},
		{account: 1.5, err: errIntermediaryBankAccountInexact},
		{account: -1, err: errIntermediaryBankAccountInexact},
	} {
		t.Run(strconv.FormatFloat(tc.account, 'f', -1, 64), func(t *testing.T) {
			w = newWithdrawal()
			w.Fiat.IntermediaryBankAccountNumber = tc.account
			_, err = ex.RequestFiatWithdrawal(t.Context(), &FiatWithdrawalRequest{Wallet: WalletTypeExchange, Withdrawal: w})
			assert.ErrorIsf(t, err, tc.err, "RequestFiatWithdrawal should refuse intermediary account number %v", tc.account)
		})
	}

	for _, tc := range []struct {
		c             currency.Code
		iban, account string
	}{
		{c: currency.USD, account: "123456789"},
		{c: currency.USD.Lower(), account: "123456789"},
		{c: currency.EUR, account: "123456789"},
		{c: currency.USD, iban: "DE89370400440532013000", account: "DE89370400440532013000"},
	} {
		t.Run("all wire details of "+tc.c.String()+" to account "+tc.account, func(t *testing.T) {
			w, exp := newTestWire(true)
			w.Currency, w.Amount, w.Fiat.IntermediaryIBAN = tc.c, 1000.5, tc.iban
			w.Fiat.Bank.SupportedCurrencies = tc.c.Upper().String()
			payload = nil
			_, err := ex.RequestFiatWithdrawal(t.Context(), &FiatWithdrawalRequest{Wallet: WalletTypeExchange, Withdrawal: w})
			require.NoError(t, err, "RequestFiatWithdrawal must not error")
			exp["nonce"], exp["currency"], exp["amount"], exp["intermediary_bank_account"] = payload["nonce"], tc.c.Upper().String(), "1000.5", tc.account
			assert.Equal(t, exp, payload, "a wire should send each detail in the field v1 takes it in, its currency in upper case")
		})
	}

	// Serial, as it shares ex and the payload it records
	t.Run("every digit of an amount", func(t *testing.T) {
		w := newWithdrawal()
		w.Amount, payload = 1234567.1234567892, nil
		_, err := ex.RequestFiatWithdrawal(t.Context(), &FiatWithdrawalRequest{Wallet: WalletTypeExchange, Withdrawal: w})
		require.NoError(t, err, "RequestFiatWithdrawal must not error")
		assert.Equal(t, "1234567.1234567892", payload["amount"], "a wire should send the amount exactly")
	})

	// Serial, as it changes the account the server expects
	t.Run("an account in the context", func(t *testing.T) {
		account = &accounts.Credentials{Key: "other", Secret: "other-secret"}
		_, err := ex.RequestFiatWithdrawal(accounts.DeployCredentialsToContext(t.Context(), account), &FiatWithdrawalRequest{Wallet: WalletTypeExchange, Withdrawal: newWithdrawal()})
		assert.NoError(t, err, "RequestFiatWithdrawal should not error for an account in its context")
	})

	// A withdrawal cannot be undone, so the live case asks for more than any account holds
	t.Run("live", func(t *testing.T) {
		if mockTests {
			t.Skip("The mock records no reply to a request built to be refused")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err := e.RequestFiatWithdrawal(t.Context(), &FiatWithdrawalRequest{Wallet: WalletTypeExchange, Withdrawal: liveWireWithdrawal()})
		requireRefusedOnMerits(t, err, "RequestFiatWithdrawal")
	})
}

func TestLegacyWallet(t *testing.T) {
	t.Parallel()
	for wallet, exp := range map[string]string{WalletTypeExchange: "exchange", WalletTypeMargin: "trading", WalletTypeFunding: "deposit"} {
		t.Run(wallet, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, legacyWallet(wallet), "legacyWallet should name the %s wallet as v1 does", wallet)
		})
	}
}

func TestIntermediaryBankAccount(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		f    withdraw.FiatRequest
		exp  string
		err  error
	}{
		{name: "an IBAN", f: withdraw.FiatRequest{IntermediaryIBAN: "DE89370400440532013000"}, exp: "DE89370400440532013000"},
		{name: "an IBAN and an account number", f: withdraw.FiatRequest{IntermediaryIBAN: "DE89370400440532013000", IntermediaryBankAccountNumber: 123456789}, exp: "DE89370400440532013000"},
		{name: "an account number", f: withdraw.FiatRequest{IntermediaryBankAccountNumber: 123456789}, exp: "123456789"},
		{name: "2 to the 53 less 1", f: withdraw.FiatRequest{IntermediaryBankAccountNumber: 1<<53 - 1}, exp: "9007199254740991"},
		// 2^53+1 rounds to 2^53, so neither is taken
		{name: "2 to the 53", f: withdraw.FiatRequest{IntermediaryBankAccountNumber: 1 << 53}, err: errIntermediaryBankAccountInexact},
		{name: "2 to the 53 plus 1", f: withdraw.FiatRequest{IntermediaryBankAccountNumber: 9007199254740993}, err: errIntermediaryBankAccountInexact},
		{name: "a fraction", f: withdraw.FiatRequest{IntermediaryBankAccountNumber: 1.5}, err: errIntermediaryBankAccountInexact},
		{name: "a negative number", f: withdraw.FiatRequest{IntermediaryBankAccountNumber: -1}, err: errIntermediaryBankAccountInexact},
		{name: "none", f: withdraw.FiatRequest{}, err: errIntermediaryBankAccountRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := intermediaryBankAccount(&tc.f)
			require.ErrorIsf(t, err, tc.err, "intermediaryBankAccount must return the expected error for %+v", tc.f)
			assert.Equalf(t, tc.exp, got, "intermediaryBankAccount should return the account a wire goes through for %+v", tc.f)
		})
	}
}

func TestSendLegacyAuthenticatedRequest(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	testSender(t, "sendLegacyAuthenticatedRequest", func(ctx context.Context, ex *Exchange, result any) error {
		return ex.sendLegacyAuthenticatedRequest(ctx, fiatWithdrawalEPL, "withdraw", new(fiatWithdrawalBody), result)
	})
}
