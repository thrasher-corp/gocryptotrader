package portfolio

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/core"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/livetest"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/standin"
)

const (
	testInvalidBTCAddress = "0x1D01TH0R53"
	testLTCAddress        = "LX2LMYXtuv5tiYEMztSSoEZcafFPYJFRK1"
	testBTCAddress        = "1A1zP1eP5QGefi2DMPTfTL5SLmv7DivfNa"
	testETHAddress        = "0xb794f5ea0ba39494ce839613fffba74279579268"
	testXRPAddress        = "rs8ZPbYqgecRcDzQpJYAMhSxSi5htsjnza"
	testXNOAddress        = "nano_3t6k35gi95xu6tergt6p69ck76ogmitsa8mnijtpxm9fkcm736xtoncuohr3"
	// testUnopenedXNOAddress is a valid address whose account has never been opened
	testUnopenedXNOAddress = "nano_1xr6p7hphzt6mg1wt5fr9wu4rphkccp7unmmeio1hsbzpeug7ndzmqboc6rd"
	// testMistypedXNOAddress has a wrong checksum, which only the node checks
	testMistypedXNOAddress = "nano_1xr6p7hphzt6mg1wt5fr9wu4rphkccp7unmmeio1hsbzpeug7ndzmqboc6r1"
	cryptoIDAPIKey         = ""
)

func TestMain(m *testing.M) {
	if livetest.Mock {
		ethplorer, err := os.ReadFile("testdata/ethplorer_address.json")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		xrpscan, err := os.ReadFile("testdata/xrpscan_account.json")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		nanoNode, err := os.ReadFile("testdata/nano_accounts_balances.json")
		if err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		if err := common.SetHTTPClient(standin.Client(explorerReplies(ethplorer, xrpscan, nanoNode))); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	os.Exit(m.Run())
}

// explorerReplies answers the blockchain explorer requests for the test addresses with replies captured live
func explorerReplies(ethplorer, xrpscan, nanoNode []byte) standin.Transport {
	return func(r *http.Request) (standin.Reply, error) {
		switch r.URL.Host + r.URL.Path {
		case "rainstorm.city/api":
			var request struct {
				Action   string   `json:"action"`
				Accounts []string `json:"accounts"`
			}
			if err := json.NewDecoder(r.Body).Decode(&request); err != nil {
				return standin.Reply{}, err
			}
			// There is no reply for testUnopenedXNOAddress alone, so asking for the addresses one at a time fails
			switch r.Method + " " + r.Header.Get("Content-Type") + " " + request.Action + " " + strings.Join(request.Accounts, ",") {
			case "POST application/json accounts_balances " + testXNOAddress,
				"POST application/json accounts_balances " + testXNOAddress + "," + testUnopenedXNOAddress,
				"POST application/json accounts_balances " + testMistypedXNOAddress + "," + testXNOAddress:
				return standin.Reply{Status: http.StatusOK, Body: string(nanoNode)}, nil
			}
		case "api.ethplorer.io/getAddressInfo/" + testETHAddress:
			return standin.Reply{Status: http.StatusOK, Body: string(ethplorer)}, nil
		case "api.xrpscan.com/api/v1/account/" + testXRPAddress:
			return standin.Reply{Status: http.StatusOK, Body: string(xrpscan)}, nil
		}
		return standin.Reply{}, fmt.Errorf("%w for %s%s", standin.ErrNoReply, r.URL.Host, r.URL.Path)
	}
}

func TestGetEthereumAddressBalance(t *testing.T) {
	t.Parallel()
	b := Base{}

	_, err := b.GetEthereumAddressBalance(t.Context(), testBTCAddress)
	assert.ErrorIs(t, err, common.ErrAddressIsEmptyOrInvalid)

	_, err = b.GetEthereumAddressBalance(t.Context(), testETHAddress)
	assert.NoError(t, err, "GetEthereumAddressBalance should not error")
}

func TestGetCryptoIDAddressBalance(t *testing.T) {
	t.Parallel()
	b := Base{}

	_, err := b.GetCryptoIDAddressBalance(t.Context(), testInvalidBTCAddress, currency.BTC)
	assert.ErrorIs(t, err, common.ErrAddressIsEmptyOrInvalid)

	_, err = b.GetCryptoIDAddressBalance(t.Context(), testLTCAddress, currency.LTC)
	assert.ErrorIs(t, err, errProviderNotFound)

	b.Providers = providers{{Name: "CryptoID"}}
	_, err = b.GetCryptoIDAddressBalance(t.Context(), testLTCAddress, currency.LTC)
	assert.ErrorIs(t, err, errProviderAPIKeyNotSet)

	b.Providers[0].APIKey = "bob"
	ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(time.Nanosecond))
	defer cancel()
	// On Windows two clock reads can fall within one tick and leave the one-nanosecond deadline pending, so wait for it
	<-ctx.Done()
	_, err = b.GetCryptoIDAddressBalance(ctx, testLTCAddress, currency.LTC)
	assert.True(t, errors.Is(err, context.DeadlineExceeded) || strings.Contains(err.Error(), "rate limiter wait error"),
		"GetCryptoIDAddressBalance should return DeadlineExceeded or rate limiter wait error")

	if cryptoIDAPIKey == "" {
		t.Skip("Skipping test as CryptoID API key is not set")
	}

	b.Providers[0].APIKey = cryptoIDAPIKey
	_, err = b.GetCryptoIDAddressBalance(t.Context(), testLTCAddress, currency.LTC)
	assert.NoError(t, err, "GetCryptoIDAddressBalance should not error")
}

func TestGetRippleAddressBalance(t *testing.T) {
	t.Parallel()
	b := Base{}

	_, err := b.GetRippleAddressBalance(t.Context(), testXRPAddress)
	assert.NoError(t, err, "GetRippleAddressBalance should not error")
}

func TestGetNanoAddressBalances(t *testing.T) {
	t.Parallel()

	t.Run("daily allowance", func(t *testing.T) {
		t.Parallel()
		if !livetest.Mock {
			t.Skip("Skipping thousands of requests that need a simulated clock")
		}
		synctest.Test(t, func(t *testing.T) {
			var b Base
			start := time.Now()
			for range 5001 {
				_, err := b.GetNanoAddressBalances(t.Context(), []string{testXNOAddress, testUnopenedXNOAddress})
				require.NoError(t, err, "GetNanoAddressBalances must not error")
			}
			assert.Greater(t, time.Since(start), 24*time.Hour, "GetNanoAddressBalances should not send more than 5,000 requests in a day")
			assert.Less(t, time.Since(start), 26*time.Hour, "GetNanoAddressBalances should wait once for all its addresses")

			start = time.Now()
			ctx, cancel := context.WithCancel(t.Context())
			time.AfterFunc(time.Second, cancel)
			// The stand-in has no reply for this address, so its error would show that a request was sent before the wait
			_, err := b.GetNanoAddressBalances(ctx, []string{"nano_1111111111111111111111111111111111111111111111111111hifc8npp"})
			assert.ErrorIs(t, err, context.Canceled, "GetNanoAddressBalances should return the context's error")
			assert.Equal(t, time.Second, time.Since(start), "GetNanoAddressBalances should stop waiting when its context is cancelled")
		})
	})

	b := Base{}

	_, err := b.GetNanoAddressBalances(t.Context(), []string{testETHAddress})
	assert.ErrorIs(t, err, common.ErrAddressIsEmptyOrInvalid)
	assert.NotErrorIs(t, err, standin.ErrNoReply, "GetNanoAddressBalances should not send a request without a valid address")

	balances, err := b.GetNanoAddressBalances(t.Context(), []string{testXNOAddress, testUnopenedXNOAddress})
	require.NoError(t, err, "GetNanoAddressBalances must not error")
	assert.Len(t, balances, 2, "GetNanoAddressBalances should return both balances")
	assert.Positive(t, balances[testXNOAddress], "GetNanoAddressBalances should return the account's balance")
	if livetest.Mock {
		// 325586539664609129644855132177 raw, and 2309418301431779301202604311183361 raw to receive
		assert.InDelta(t, 2309.743887971444, balances[testXNOAddress], 1e-12, "GetNanoAddressBalances should convert raw to XNO")
		// Anyone can send funds to the live account
		assert.Zero(t, balances[testUnopenedXNOAddress], "GetNanoAddressBalances should return zero for an account with no funds")

		_, err = b.GetNanoAddressBalances(t.Context(), []string{testUnopenedXNOAddress})
		assert.ErrorIs(t, err, standin.ErrNoReply, "GetNanoAddressBalances should return a failed request's error")
	}
}

func TestNanoBalances(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, body string
		expected   map[string]float64
		err        error
	}{
		{"every address", `{"balances":{"a":{"balance":"1000000000000000000000000000000","receivable":"0"},"b":{"balance":"0","receivable":"0"}}}`, map[string]float64{"a": 1, "b": 0}, nil},
		{"an address the node refuses", `{"balances":{"a":{"balance":"0","receivable":"0"}},"errors":{"b":"Bad account number"}}`, map[string]float64{"a": 0}, errNanoNodeResponse},
		{"an address left out", `{"balances":{"b":{"balance":"0","receivable":"0"}}}`, map[string]float64{"b": 0}, errNanoBalanceMissing},
		{"node error", `{"error":"Empty response"}`, nil, errNanoNodeResponse},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			balances, err := nanoBalances([]byte(tc.body), []string{"a", "b"})
			require.ErrorIs(t, err, tc.err, "nanoBalances must return the expected error")
			assert.Equal(t, tc.expected, balances, "nanoBalances should return the balances it could read")
		})
	}
}

func TestNanoBalance(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, body string
		balance    float64
		err        error
	}{
		{"raw to XNO", `{"balance":"1000000000000000000000000000000","receivable":"0"}`, 1, nil},
		{"one raw", `{"balance":"1","receivable":"0"}`, 1e-30, nil},
		{"account never opened", `{"balance":"0","pending":"0","receivable":"0"}`, 0, nil},
		{"node error", `{"error":"Bad account number"}`, 0, errNanoNodeResponse},
		{"no balance", `{"receivable":"0"}`, 0, errNanoBalanceMissing},
		{"no receivable", `{"balance":"0"}`, 0, errNanoBalanceInvalid},
		{"zero", `{"balance":"0","receivable":"0"}`, 0, nil},
		{"39 digits", `{"balance":"340282366920938463463374607431768211455","receivable":"0"}`, 340282366.920938463463374607431768211455, nil},
		{"all still to receive", `{"balance":"0","receivable":"2000000000000000000000000000000"}`, 2, nil},
		{"some still to receive", `{"balance":"1000000000000000000000000000000","receivable":"2000000000000000000000000000000"}`, 3, nil},
		{"not a number", `{"balance":"12a","receivable":"0"}`, 0, errNanoBalanceInvalid},
		{"negative", `{"balance":"-1","receivable":"0"}`, 0, errNanoBalanceInvalid},
		{"receivable not a number", `{"balance":"0","receivable":"12a"}`, 0, errNanoBalanceInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var account NanoAccountBalance
			require.NoError(t, json.Unmarshal([]byte(tc.body), &account), "Unmarshal must not error")
			balance, err := nanoBalance(account)
			if tc.err != nil {
				assert.ErrorIs(t, err, tc.err)
				return
			}
			require.NoError(t, err, "nanoBalance must not error")
			if tc.balance == 0 {
				assert.Zero(t, balance, "nanoBalance should return zero")
				return
			}
			assert.InEpsilon(t, tc.balance, balance, 1e-12, "nanoBalance should convert raw to XNO")
		})
	}
}

func TestRawToXNO(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name, raw string
		expected  float64
		err       error
	}{
		{name: "zero", raw: "0"},
		{name: "one raw", raw: "1", expected: 1e-30},
		{name: "30 digits", raw: "325586539664609129644855132177", expected: 0.325586539664609129644855132177},
		{name: "31 digits", raw: "1000000000000000000000000000000", expected: 1},
		{name: "39 digits", raw: "340282366920938463463374607431768211455", expected: 340282366.920938463463374607431768211455},
		{name: "empty", err: errNanoBalanceInvalid},
		{name: "negative", raw: "-1", err: errNanoBalanceInvalid},
		{name: "decimal point", raw: "1.5", err: errNanoBalanceInvalid},
		{name: "exponent", raw: "1e3", err: errNanoBalanceInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			balance, err := rawToXNO(tc.raw)
			require.ErrorIs(t, err, tc.err, "rawToXNO must return the expected error")
			assert.Equal(t, tc.expected, balance, "rawToXNO should return the expected balance")
		})
	}
}

func TestGetAddressBalance(t *testing.T) {
	t.Parallel()

	const (
		description = "Description of Wallet"
		balance     = 1000.0
	)

	b := Base{}
	assert.NoError(t, b.AddAddress(testLTCAddress, description, currency.LTC, balance))

	r, ok := b.GetAddressBalance("meow", description, currency.LTC)
	assert.False(t, ok, "GetAddressBalance should return false for non-existent address")
	assert.Zero(t, r, "GetAddressBalance should return 0 for non-existent address")

	r, ok = b.GetAddressBalance(testLTCAddress, description, currency.LTC)
	assert.True(t, ok, "GetAddressBalance should return true for existing address")
	assert.Equal(t, balance, r, "GetAddressBalance should return the correct balance")
}

func TestExchangeExists(t *testing.T) {
	t.Parallel()
	b := Base{}
	assert.False(t, b.ExchangeExists("someaddress"))
	b.AddExchangeAddress("someaddress", currency.LTC, 0.02)
	assert.True(t, b.ExchangeExists("someaddress"))
}

func TestAddressExists(t *testing.T) {
	t.Parallel()
	b := Base{}
	assert.False(t, b.AddressExists("meow"))
	assert.NoError(t, b.AddAddress("someaddress", "desc", currency.NewCode("LTCWALLETTEST"), 0.02))
	assert.True(t, b.AddressExists("someaddress"))
}

func TestExchangeAddressCoinExists(t *testing.T) {
	t.Parallel()
	b := Base{}
	assert.False(t, b.ExchangeAddressCoinExists("someaddress", currency.LTC))
	b.AddExchangeAddress("someaddress", currency.LTC, 0.02)
	assert.True(t, b.ExchangeAddressCoinExists("someaddress", currency.LTC))
	assert.False(t, b.ExchangeAddressCoinExists("someaddress", currency.BTC))
}

func TestAddExchangeAddress(t *testing.T) {
	t.Parallel()
	b := Base{}
	b.AddExchangeAddress("someaddress", currency.LTC, 69)
	bal, ok := b.GetAddressBalance("someaddress", ExchangeAddress, currency.LTC)
	assert.True(t, ok, "GetAddressBalance should return true for existing address")
	assert.Equal(t, 69.0, bal, "GetAddressBalance should return the correct balance")
	b.AddExchangeAddress("someaddress", currency.LTC, 420)
	bal, ok = b.GetAddressBalance("someaddress", ExchangeAddress, currency.LTC)
	assert.True(t, ok, "GetAddressBalance should return true for existing address")
	assert.Equal(t, 420.0, bal, "GetAddressBalance should return the correct balance")
}

func TestUpdateAddressBalance(t *testing.T) {
	t.Parallel()
	b := Base{}
	assert.NoError(t, b.AddAddress("someaddress", "desc", currency.LTC, 0.02))
	b.UpdateAddressBalance("someaddress", 0.03)
	bal, ok := b.GetAddressBalance("someaddress", "desc", currency.LTC)
	assert.True(t, ok, "GetAddressBalance should return true for existing address")
	assert.Equal(t, 0.03, bal, "GetAddressBalance should return the correct balance")
}

func TestRemoveExchangeAddress(t *testing.T) {
	t.Parallel()
	b := Base{}
	b.AddExchangeAddress("BallerExchange", currency.LTC, 420)
	bal, ok := b.GetAddressBalance("BallerExchange", ExchangeAddress, currency.LTC)
	assert.True(t, ok, "GetAddressBalance should return true for existing address")
	assert.Equal(t, 420.0, bal, "GetAddressBalance should return the correct balance")
	b.RemoveExchangeAddress("BallerExchange", currency.LTC)
	bal, ok = b.GetAddressBalance("BallerExchange", ExchangeAddress, currency.LTC)
	assert.False(t, ok, "GetAddressBalance should return false for non-existent address")
	assert.Zero(t, bal, "GetAddressBalance should return 0 for non-existent address")
}

func TestUpdateExchangeAddressBalance(t *testing.T) {
	t.Parallel()
	b := Base{}
	b.AddExchangeAddress("someaddress", currency.LTC, 0.02)
	b.UpdateExchangeAddressBalance("someaddress", currency.LTC, 0.04)
	bal, ok := b.GetAddressBalance("someaddress", ExchangeAddress, currency.LTC)
	assert.True(t, ok, "GetAddressBalance should return true for existing address")
	assert.Equal(t, 0.04, bal, "GetAddressBalance should return the correct balance")
}

func TestAddAddress(t *testing.T) {
	t.Parallel()
	b := Base{}
	assert.ErrorIs(t, b.AddAddress("", "desc", currency.LTC, 0.02), common.ErrAddressIsEmptyOrInvalid)
	assert.ErrorIs(t, b.AddAddress("someaddress", "", currency.EMPTYCODE, 0.02), currency.ErrCurrencyCodeEmpty)
	assert.NoError(t, b.AddAddress("okx", ExchangeAddress, currency.LTC, 0.02))
	assert.True(t, b.ExchangeAddressCoinExists("okx", currency.LTC), "ExchangeAddressCoinExists should return true for an existing address and coin")
	assert.NoError(t, b.AddAddress("someaddress", PersonalAddress, currency.LTC, 0.03))
	assert.True(t, b.AddressExists("someaddress"), "AddressExists should return true for an existing address")
	assert.NoError(t, b.AddAddress("someaddress", PersonalAddress, currency.LTC, 69))
	bal, ok := b.GetAddressBalance("someaddress", PersonalAddress, currency.LTC)
	assert.True(t, ok, "GetAddressBalance should return true for existing address")
	assert.Equal(t, 69.0, bal, "GetAddressBalance should return the correct balance")
}

func TestRemoveAddress(t *testing.T) {
	t.Parallel()
	b := Base{}
	assert.ErrorIs(t, b.RemoveAddress("", "desc", currency.LTC), common.ErrAddressIsEmptyOrInvalid)
	assert.ErrorIs(t, b.RemoveAddress("someaddress", "", currency.EMPTYCODE), currency.ErrCurrencyCodeEmpty)
	assert.ErrorIs(t, b.RemoveAddress("someaddress", "desc", currency.LTC), errPortfolioItemNotFound)
	assert.NoError(t, b.AddAddress("someaddress", "desc", currency.LTC, 0.02))
	assert.NoError(t, b.RemoveAddress("someaddress", "desc", currency.LTC))
	assert.False(t, b.AddressExists("someaddress"), "AddressExists should return false for non-existent address")
}

func TestUpdatePortfolio(t *testing.T) {
	t.Parallel()
	b := Base{
		Providers: providers{
			{
				Name:    "XRPScan",
				Enabled: true,
			},
			{
				Name:    "Ethplorer",
				Enabled: true,
			},
		},
	}

	assert.NoError(t, b.UpdatePortfolio(t.Context(), []string{PersonalAddress, ExchangeAddress}, currency.LTC))
	assert.NoError(t, b.UpdatePortfolio(t.Context(), []string{testETHAddress}, currency.ETH))
	assert.NoError(t, b.UpdatePortfolio(t.Context(), []string{testXRPAddress}, currency.XRP))
	assert.ErrorIs(t, b.UpdatePortfolio(t.Context(), []string{testXNOAddress}, currency.XNO), errProviderNotFound)
	assert.ErrorIs(t, b.UpdatePortfolio(t.Context(), []string{testETHAddress}, currency.ADA), currency.ErrCurrencyNotSupported)
	assert.ErrorIs(t, b.UpdatePortfolio(t.Context(), []string{testBTCAddress}, currency.BTC), errProviderNotFound)

	b.Providers = append(b.Providers, provider{
		Name: "CryptoID",
	})

	assert.ErrorIs(t, b.UpdatePortfolio(t.Context(), []string{testLTCAddress}, currency.LTC), errProviderNotEnabled)
	b.Providers[2].Enabled = true
	assert.ErrorIs(t, b.UpdatePortfolio(t.Context(), []string{testLTCAddress}, currency.LTC), errProviderAPIKeyNotSet)

	t.Run("Nano", func(t *testing.T) {
		t.Parallel()
		nb := Base{Providers: providers{{Name: "NanoNode"}}}

		assert.ErrorIs(t, nb.UpdatePortfolio(t.Context(), []string{testXNOAddress}, currency.XNO), errProviderNotEnabled)

		nb.Providers[0].Enabled = true
		require.NoError(t, nb.UpdatePortfolio(t.Context(), []string{testXNOAddress, testUnopenedXNOAddress}, currency.XNO), "UpdatePortfolio must not error")
		balance, ok := nb.GetAddressBalance(testXNOAddress, PersonalAddress, currency.XNO)
		require.True(t, ok, "GetAddressBalance must find the Nano address")
		assert.Positive(t, balance, "UpdatePortfolio should store the Nano address balance")
		_, ok = nb.GetAddressBalance(testUnopenedXNOAddress, PersonalAddress, currency.XNO)
		assert.True(t, ok, "UpdatePortfolio should store an account that was never opened")

		require.NoError(t, nb.UpdatePortfolio(t.Context(), []string{testXNOAddress}, currency.NANO), "UpdatePortfolio must accept the NANO code")
		assert.ErrorIs(t, nb.UpdatePortfolio(t.Context(), []string{testETHAddress}, currency.XNO), common.ErrAddressIsEmptyOrInvalid)
	})

	t.Run("Nano balances that can't be read", func(t *testing.T) {
		t.Parallel()
		base := Base{
			Providers: providers{{Name: "nanonode", Enabled: true}},
			Addresses: []Address{
				{Address: testETHAddress, CoinType: currency.NANO, Balance: 42},
				{Address: testMistypedXNOAddress, CoinType: currency.NANO, Balance: 42},
			},
		}
		err := base.UpdatePortfolio(t.Context(), []string{testETHAddress, testMistypedXNOAddress, testXNOAddress}, currency.NANO)
		assert.ErrorIs(t, err, common.ErrAddressIsEmptyOrInvalid, "UpdatePortfolio should report the invalid address")
		assert.ErrorContains(t, err, testMistypedXNOAddress, "UpdatePortfolio should report the address the node refuses")
		require.Len(t, base.Addresses, 3, "UpdatePortfolio must store the other address")
		assert.Equal(t, 42.0, base.Addresses[0].Balance, "UpdatePortfolio should keep the invalid address's balance")
		assert.Equal(t, 42.0, base.Addresses[1].Balance, "UpdatePortfolio should keep the refused address's balance")
		assert.Positive(t, base.Addresses[2].Balance, "UpdatePortfolio should store the other address's balance")
	})

	if cryptoIDAPIKey == "" {
		t.Skip("Skipping test as CryptoID API key is not set")
	}
	b.Providers[2].APIKey = cryptoIDAPIKey
	assert.NoError(t, b.UpdatePortfolio(t.Context(), []string{testLTCAddress}, currency.LTC))
	assert.NoError(t, b.UpdatePortfolio(t.Context(), []string{testBTCAddress}, currency.BTC))
}

func TestGetPortfolioByExchange(t *testing.T) {
	t.Parallel()
	b := Base{}
	b.AddExchangeAddress("Okx", currency.LTC, 0.07)
	b.AddExchangeAddress("Bitfinex", currency.LTC, 0.05)
	assert.NoError(t, b.AddAddress("someaddress", "LTC", currency.NewCode(PersonalAddress), 0.03))
	assert.Equal(t, 0.07, b.GetPortfolioByExchange("Okx")[currency.LTC], "GetPortfolioByExchange should return the correct balance")
	assert.Equal(t, 0.05, b.GetPortfolioByExchange("Bitfinex")[currency.LTC], "GetPortfolioByExchange should return the correct balance")

	t.Run("exact exchange name and address type", func(t *testing.T) {
		t.Parallel()
		b := Base{}
		require.NoError(t, b.AddAddress("Binance", PersonalAddress, currency.LTC, 4), "personal address must be added")
		b.AddExchangeAddress("Binanceus", currency.ETH, 2)
		b.AddExchangeAddress("Binance", currency.BTC, 1)

		assert.Equal(t, map[currency.Code]float64{currency.BTC: 1}, b.GetPortfolioByExchange("Binance"), "only Binance exchange holdings should be returned")
	})
}

func TestGetExchangePortfolio(t *testing.T) {
	t.Parallel()
	b := Base{}
	assert.NoError(t, b.AddAddress("Okx", ExchangeAddress, currency.LTC, 0.03))
	assert.NoError(t, b.AddAddress("Bitfinex", ExchangeAddress, currency.LTC, 0.05))
	assert.NoError(t, b.AddAddress("someaddress", PersonalAddress, currency.LTC, 0.03))
	assert.Equal(t, 0.08, b.GetExchangePortfolio()[currency.LTC], "GetExchangePortfolio should return the correct balance")
}

func TestGetPersonalPortfolio(t *testing.T) {
	t.Parallel()
	b := Base{}
	assert.NoError(t, b.AddAddress("someaddress", PersonalAddress, currency.WIF, 0.02))
	assert.NoError(t, b.AddAddress("anotheraddress", PersonalAddress, currency.WIF, 0.03))
	assert.NoError(t, b.AddAddress("Exchange", ExchangeAddress, currency.WIF, 0.01))
	assert.Equal(t, 0.05, b.GetPersonalPortfolio()[currency.WIF], "GetPersonalPortfolio should return the correct balance")
}

func TestGetPortfolioSummary(t *testing.T) {
	t.Parallel()
	b := Base{}
	// Personal holdings
	assert.NoError(t, b.AddAddress("someaddress", PersonalAddress, currency.LTC, 1))
	assert.NoError(t, b.AddAddress("someaddress2", PersonalAddress, currency.LTC, 2))
	assert.NoError(t, b.AddAddress("someaddress3", PersonalAddress, currency.BTC, 100))
	assert.NoError(t, b.AddAddress("0xde0b295669a9fd93d5f28d9ec85e40f4cb697bae", PersonalAddress, currency.ETH, 69))
	assert.NoError(t, b.AddAddress("0x9edc81c813b26165f607a8d1b8db87a02f34307f", PersonalAddress, currency.ETH, 420))

	// Exchange holdings
	b.AddExchangeAddress("Bitfinex", currency.LTC, 20)
	b.AddExchangeAddress("Bitfinex", currency.BTC, 100)
	b.AddExchangeAddress("Okx", currency.ETH, 42)

	value := b.GetPortfolioSummary()

	getTotalsVal := func(c currency.Code) Coin {
		for x := range value.Totals {
			if value.Totals[x].Coin.Equal(c) {
				return value.Totals[x]
			}
		}
		return Coin{}
	}

	assert.Equal(t, currency.LTC, getTotalsVal(currency.LTC).Coin, "Coin should be LTC")
	assert.Equal(t, 23.0, getTotalsVal(currency.LTC).Balance, "LTC balance should be correct")
	assert.Equal(t, 200.0, getTotalsVal(currency.BTC).Balance, "BTC balance should be correct")
	assert.Equal(t, 69.0+420.0+42, getTotalsVal(currency.ETH).Balance, "ETH balance should be correct")

	t.Run("overlapping exchange names", func(t *testing.T) {
		t.Parallel()
		b := Base{}
		b.AddExchangeAddress("Binance", currency.BTC, 1)
		b.AddExchangeAddress("Binanceus", currency.BTC, 3)
		b.AddExchangeAddress("Binanceus", currency.ETH, 2)

		summary := b.GetPortfolioSummary()
		assert.ElementsMatch(t, []Coin{
			{Coin: currency.BTC, Balance: 4},
			{Coin: currency.ETH, Balance: 2},
		}, summary.Totals, "totals should include each holding once")
		assert.Equal(t, map[string]map[currency.Code]OnlineCoinSummary{
			"Binance": {
				currency.BTC: {Balance: 1, Percentage: 25},
			},
			"Binanceus": {
				currency.BTC: {Balance: 3, Percentage: 75},
				currency.ETH: {Balance: 2, Percentage: 100},
			},
		}, summary.OnlineSummary, "each exchange should report only its own balances and percentages")
	})
}

func TestGetPortfolioAddressesGroupedByCoin(t *testing.T) {
	t.Parallel()
	b := Base{}
	assert.NoError(t, b.AddAddress(testLTCAddress, PersonalAddress, currency.LTC, 0.02))
	assert.NoError(t, b.AddAddress("Exchange", ExchangeAddress, currency.LTC, 0.03))
	assert.Len(t, b.GetPortfolioAddressesGroupedByCoin(), 1, "GetPortfolioAddressesGroupedByCoin should return the correct number of addresses")
	assert.Equal(t, testLTCAddress, b.GetPortfolioAddressesGroupedByCoin()[currency.LTC][0], "GetPortfolioAddressesGroupedByCoin should return the correct address")
}

func TestIsExchangeSupported(t *testing.T) {
	t.Parallel()
	b := Base{
		Addresses: []Address{
			{
				Address:            core.BitcoinDonationAddress,
				SupportedExchanges: "Binance, BTC Markets",
			},
		},
	}
	assert.True(t, b.IsExchangeSupported("Binance", core.BitcoinDonationAddress), "IsExchangeSupported should return true for supported exchange")
	assert.False(t, b.IsExchangeSupported("Coinbase", core.BitcoinDonationAddress), "IsExchangeSupported should return false for unsupported exchange")
	assert.False(t, b.IsExchangeSupported("Binance", testBTCAddress), "IsExchangeSupported should return false for non-existent address")
}

func TestIsColdStorage(t *testing.T) {
	t.Parallel()
	b := Base{
		Addresses: []Address{
			{
				Address:     core.BitcoinDonationAddress,
				ColdStorage: true,
			},
			{
				Address: testBTCAddress,
			},
		},
	}
	assert.True(t, b.IsColdStorage(core.BitcoinDonationAddress), "IsColdStorage should return true for cold storage address")
	assert.False(t, b.IsColdStorage(testBTCAddress), "IsColdStorage should return false for non-cold storage address")
}

func TestIsWhiteListed(t *testing.T) {
	t.Parallel()
	b := Base{
		Addresses: []Address{
			{
				Address:     core.BitcoinDonationAddress,
				WhiteListed: true,
			},
			{
				Address: testBTCAddress,
			},
		},
	}
	assert.True(t, b.IsWhiteListed(core.BitcoinDonationAddress), "IsWhiteListed should return true for whitelisted address")
	assert.False(t, b.IsWhiteListed(testBTCAddress), "IsWhiteListed should return false for non-whitelisted address")
}

func TestStartPortfolioWatcher(t *testing.T) {
	t.Parallel()
	b := Base{}
	assert.ErrorIs(t, b.StartPortfolioWatcher(t.Context(), time.Second), errNoPortfolioItemsToWatch)

	assert.NoError(t, b.AddAddress(testXRPAddress, PersonalAddress, currency.XRP, 0.02))

	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	assert.ErrorIs(t, b.StartPortfolioWatcher(ctx, 0), context.Canceled, "StartPortfolioWatcher should return context.Canceled")

	b.Providers = append(b.Providers, provider{
		Name:    "XRPScan",
		Enabled: true,
	})

	ctx2, cancel2 := context.WithCancel(t.Context())

	doneCh := make(chan error)
	go func() {
		doneCh <- b.StartPortfolioWatcher(ctx2, time.Second)
	}()

	assert.Eventually(t, func() bool {
		portfolio := b.GetPersonalPortfolio()
		xrpBalance, ok := portfolio[currency.XRP]
		return ok && xrpBalance > 0.02
	}, 10*time.Second, time.Second, "GetPersonalPortfolio should return a balance greater than 0.02")

	cancel2()
	assert.ErrorIs(t, <-doneCh, context.Canceled, "StartPortfolioWatcher should return a context cancelled error")
}

func TestGetProvider(t *testing.T) {
	t.Parallel()
	b := Base{
		Providers: providers{
			{
				Name:    "XRPScan",
				Enabled: true,
			},
		},
	}
	p, ok := b.Providers.GetProvider("XrPSCaN")
	assert.True(t, ok, "GetProvider should return true for existing provider")
	assert.Equal(t, "XRPScan", p.Name, "GetProvider should return the correct provider name")
	assert.True(t, p.Enabled, "GetProvider should return the correct provider enabled status")
	p, ok = b.Providers.GetProvider("NonExistent")
	assert.False(t, ok, "GetProvider should return false for non-existent provider")
	assert.Equal(t, provider{}, p, "GetProvider should return an empty provider for non-existent provider")
}

func TestGetAddresses(t *testing.T) {
	t.Parallel()
	b := &Base{Addresses: []Address{{Address: "one"}, {Address: "two"}}}
	got := b.GetAddresses()
	require.Len(t, got, 2, "GetAddresses must return every address")
	got[0].Address = "changed"
	assert.Equal(t, "one", b.Addresses[0].Address, "GetAddresses should return a copy")

	t.Run("concurrent with writers", func(t *testing.T) {
		t.Parallel()
		b := &Base{}
		var wg sync.WaitGroup
		for i := range 20 {
			wg.Go(func() {
				assert.NoError(t, b.AddAddress("address-"+strconv.Itoa(i), "", currency.BTC, 1), "AddAddress should not error")
			})
			wg.Go(func() { b.GetAddresses() })
		}
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(time.Minute):
			require.FailNow(t, "AddAddress and GetAddresses must finish within a minute")
		}
		assert.Len(t, b.GetAddresses(), 20, "GetAddresses should return every added address")
	})
}
