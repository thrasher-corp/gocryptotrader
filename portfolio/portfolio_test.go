package portfolio

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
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
	"github.com/thrasher-corp/gocryptotrader/internal/testing/livetest"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/standin"
)

const (
	testInvalidBTCAddress = "0x1D01TH0R53"
	testLTCAddress        = "LX2LMYXtuv5tiYEMztSSoEZcafFPYJFRK1"
	testBTCAddress        = "1A1zP1eP5QGefi2DMPTfTL5SLmv7DivfNa"
	testETHAddress        = "0xb794f5ea0ba39494ce839613fffba74279579268"
	testXRPAddress        = "rs8ZPbYqgecRcDzQpJYAMhSxSi5htsjnza"
	cryptoIDAPIKey        = ""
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
		if err := common.SetHTTPClient(standin.Client(explorerReplies(ethplorer, xrpscan))); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
	}
	os.Exit(m.Run())
}

// explorerReplies answers the blockchain explorer requests for the test addresses with replies captured live
func explorerReplies(ethplorer, xrpscan []byte) standin.Transport {
	return func(r *http.Request) (standin.Reply, error) {
		switch r.URL.Host + r.URL.Path {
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

func TestIsExchange(t *testing.T) {
	t.Parallel()
	for description, expected := range map[string]bool{
		ExchangeAddress:    true,
		"exchange":         true,
		"EXCHANGE":         true,
		PersonalAddress:    false,
		"Exchange savings": false,
		"":                 false,
		"Exchange ":        false,
		"my exchange":      false,
	} {
		t.Run(strconv.Quote(description), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, expected, isExchange(description), "isExchange should match the whole description in any case")
		})
	}
}

func TestMatches(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		entry       Address
		address     string
		description string
		expected    bool
	}{
		{name: "exchange", entry: Address{Address: "Binance", Description: ExchangeAddress}, address: "Binance", description: ExchangeAddress, expected: true},
		{name: "exchange in another case", entry: Address{Address: "BINANCE", Description: "exchange"}, address: "Binance", description: ExchangeAddress, expected: true},
		{name: "exchange asked for in another case", entry: Address{Address: "Binance", Description: ExchangeAddress}, address: "BINANCE", description: "exchange", expected: true},
		{name: "start of an exchange's name", entry: Address{Address: "Binanceus", Description: ExchangeAddress}, address: "Binance", description: ExchangeAddress},
		{name: "exchange looked up as a wallet", entry: Address{Address: "Binance", Description: ExchangeAddress}, address: "Binance", description: PersonalAddress},
		{name: "wallet", entry: Address{Address: testBTCAddress, Description: "cold"}, address: testBTCAddress, description: "cold", expected: true},
		{name: "wallet address in another case", entry: Address{Address: testBTCAddress, Description: "cold"}, address: strings.ToLower(testBTCAddress), description: "cold"},
		{name: "wallet description in another case", entry: Address{Address: testBTCAddress, Description: "cold"}, address: testBTCAddress, description: "Cold"},
		{name: "wallet looked up as an exchange", entry: Address{Address: "Binance", Description: PersonalAddress}, address: "Binance", description: ExchangeAddress},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.expected, tc.entry.matches(tc.address, tc.description), "matches should ignore the case of an exchange's entry only")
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

	t.Run("exchange saved in two cases", func(t *testing.T) {
		t.Parallel()
		b := Base{Addresses: []Address{
			{Address: "Binance", Description: ExchangeAddress, CoinType: currency.BTC, Balance: 1},
			{Address: "binance", Description: "exchange", CoinType: currency.BTC.Lower(), Balance: 2},
			{Address: "Binanceus", Description: ExchangeAddress, CoinType: currency.BTC, Balance: 3},
			{Address: "Binance", Description: "Exchange savings", CoinType: currency.BTC, Balance: 4},
		}}
		balance, ok := b.GetAddressBalance("BINANCE", ExchangeAddress, currency.BTC)
		assert.True(t, ok, "GetAddressBalance should find the exchange")
		assert.Equal(t, 2.0, balance, "GetAddressBalance should return the balance that the totals count")
		balance, _ = b.GetAddressBalance("Binance", ExchangeAddress, currency.BTC)
		assert.Equal(t, 2.0, balance, "GetAddressBalance should not prefer the entry spelt as asked")
		balance, _ = b.GetAddressBalance("Binance", "EXCHANGE", currency.BTC)
		assert.Equal(t, 2.0, balance, "GetAddressBalance should find a type asked for in another case")
		_, ok = b.GetAddressBalance("BINANCE", "Exchange savings", currency.BTC)
		assert.False(t, ok, "GetAddressBalance should find neither the exchange nor a wallet spelt another way")
		b.Addresses[1].Balance = 0
		balance, ok = b.GetAddressBalance("Binance", ExchangeAddress, currency.BTC)
		assert.True(t, ok, "GetAddressBalance should find an exchange whose last balance is zero")
		assert.Zero(t, balance, "GetAddressBalance should return the last balance even when an earlier one is larger")
	})
}

func TestExchangeExists(t *testing.T) {
	t.Parallel()
	b := Base{}
	assert.False(t, b.ExchangeExists("someaddress"))
	b.AddExchangeAddress("someaddress", currency.LTC, 0.02)
	assert.True(t, b.ExchangeExists("someaddress"))
	assert.True(t, b.ExchangeExists("SomeAddress"), "ExchangeExists should match the name in any case")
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
	for _, balance := range []float64{69, 420, 12, 0, 3} {
		b.AddExchangeAddress("someaddress", currency.LTC, balance)
		assert.Equalf(t, []Address{{Address: "someaddress", Description: ExchangeAddress, CoinType: currency.LTC, Balance: balance}}, b.Addresses, "AddExchangeAddress should keep one entry and set its balance to %v", balance)
	}
}

func TestUpdateAddressBalance(t *testing.T) {
	t.Parallel()
	b := Base{Addresses: []Address{
		{Address: "someaddress", CoinType: currency.LTC, AddressTag: "1", Balance: 0.02},
		{Address: "someaddress", CoinType: currency.LTC, AddressTag: "2", Balance: 0.02},
		{Address: "someaddress", CoinType: currency.BTC, Balance: 1},
		{Address: "anotheraddress", CoinType: currency.LTC, Balance: 2},
	}}
	assert.True(t, b.UpdateAddressBalance("someaddress", currency.LTC, 0.03), "UpdateAddressBalance should find the address and coin")
	assert.False(t, b.UpdateAddressBalance("someaddress", currency.ETH, 5), "UpdateAddressBalance should not find another coin")
	assert.False(t, b.UpdateAddressBalance("missingaddress", currency.LTC, 5), "UpdateAddressBalance should not find another address")
	balances := make([]float64, len(b.Addresses))
	for i := range b.Addresses {
		balances[i] = b.Addresses[i].Balance
	}
	assert.Equal(t, []float64{0.03, 0.03, 1, 2}, balances, "UpdateAddressBalance should only change the address and coin")

	t.Run("the balance it already has", func(t *testing.T) {
		t.Parallel()
		b := Base{Addresses: []Address{{Address: "someaddress", CoinType: currency.LTC, Balance: 0.03}}}
		assert.True(t, b.UpdateAddressBalance("someaddress", currency.LTC, 0.03), "UpdateAddressBalance should find the address and coin")
	})

	t.Run("only the balance changes", func(t *testing.T) {
		t.Parallel()
		b := Base{Addresses: []Address{
			{Address: "someaddress", CoinType: currency.LTC},
			{Address: "someaddress", CoinType: currency.NewCode("ltc"), AddressTag: "1", Description: "cold", WhiteListed: true, ColdStorage: true, SupportedExchanges: "Binance"},
			{Address: "SOMEADDRESS", CoinType: currency.LTC},
			{Address: "someaddress", CoinType: currency.LTC, Description: "exchange"},
			{Address: "someaddress", CoinType: currency.LTC, Description: "Exchange savings"},
		}}
		expected := b.GetAddresses()
		expected[0].Balance, expected[1].Balance = 0.03, 0.03
		expected[4].Balance = 0.03
		assert.True(t, b.UpdateAddressBalance("someaddress", currency.LTC, 0.03), "UpdateAddressBalance should find the address and coin")
		assert.False(t, b.UpdateAddressBalance("some", currency.LTC, 5), "UpdateAddressBalance should not find an address by its start")
		assert.Equal(t, expected, b.Addresses, "UpdateAddressBalance should only change the balances of the address and coin")
		expected[0].Balance, expected[1].Balance, expected[4].Balance = 0.01, 0.01, 0.01
		assert.True(t, b.UpdateAddressBalance("someaddress", currency.LTC.Lower(), 0.01), "UpdateAddressBalance should find a coin asked for in lower case")
		assert.Equal(t, expected, b.Addresses, "UpdateAddressBalance should change the same balances for a coin asked for in lower case")
	})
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

	t.Run("in any case", func(t *testing.T) {
		t.Parallel()
		others := []Address{
			{Address: "Binance", Description: ExchangeAddress, CoinType: currency.ETH, Balance: 1},
			{Address: "Binance", Description: PersonalAddress, CoinType: currency.BTC, Balance: 2},
			{Address: "Binanceus", Description: ExchangeAddress, CoinType: currency.BTC, Balance: 5},
		}
		b := Base{Addresses: append([]Address{{Address: "binance", Description: "exchange", CoinType: currency.BTC, Balance: 3}}, others...)}
		b.Addresses = append(b.Addresses,
			Address{Address: "Binance", Description: ExchangeAddress, CoinType: currency.BTC.Lower(), Balance: 4},
			Address{Address: "BINANCE", Description: ExchangeAddress, CoinType: currency.BTC, Balance: 6})
		b.RemoveExchangeAddress("Binance", currency.BTC)
		assert.Equal(t, others, b.Addresses, "RemoveExchangeAddress should only remove the exchange's balance of the coin")
		wallet := Address{Address: "Binanceus", Description: "Exchange savings", CoinType: currency.BTC, Balance: 7}
		b.Addresses = append(b.Addresses, wallet)
		b.RemoveExchangeAddress("Binanceus", currency.ETH)
		b.RemoveExchangeAddress("Binanceus", currency.BTC.Lower())
		assert.Equal(t, []Address{others[0], others[1], wallet}, b.Addresses, "RemoveExchangeAddress should only remove what Binanceus holds of a coin asked for in lower case")
	})
}

func TestUpdateExchangeAddressBalance(t *testing.T) {
	t.Parallel()
	b := Base{}
	b.AddExchangeAddress("someaddress", currency.LTC, 0.02)
	b.UpdateExchangeAddressBalance("someaddress", currency.LTC, 0.04)
	bal, ok := b.GetAddressBalance("someaddress", ExchangeAddress, currency.LTC)
	assert.True(t, ok, "GetAddressBalance should return true for existing address")
	assert.Equal(t, 0.04, bal, "GetAddressBalance should return the correct balance")

	t.Run("in any case", func(t *testing.T) {
		t.Parallel()
		b := Base{Addresses: []Address{
			{Address: "Binance", Description: PersonalAddress, CoinType: currency.BTC, Balance: 1},
			{Address: "binance", Description: "exchange", CoinType: currency.BTC.Lower(), Balance: 2, WhiteListed: true},
			{Address: "Binance", Description: ExchangeAddress, CoinType: currency.ETH, Balance: 3},
			{Address: "Binanceus", Description: ExchangeAddress, CoinType: currency.BTC, Balance: 5},
			{Address: "BINANCE", Description: ExchangeAddress, CoinType: currency.BTC, Balance: 6},
			{Address: "Binance", Description: ExchangeAddress, CoinType: currency.BTC, Balance: 4},
			{Address: "Binance", Description: "Exchange savings", CoinType: currency.BTC, Balance: 7},
		}}
		expected := b.GetAddresses()
		expected[1].Balance = 6
		expected[5].Balance = 6
		b.UpdateExchangeAddressBalance("Binance", currency.BTC, 6)
		assert.Equal(t, expected, b.Addresses, "UpdateExchangeAddressBalance should only change the exchange's balance of the coin")
		b.UpdateExchangeAddressBalance("Binanceus", currency.ETH, 8)
		assert.Equal(t, expected, b.Addresses, "UpdateExchangeAddressBalance should not take Binance for Binanceus")
		expected[3].Balance = 0
		b.UpdateExchangeAddressBalance("BINANCEUS", currency.BTC, 0)
		assert.Equal(t, expected, b.Addresses, "UpdateExchangeAddressBalance should store a balance of zero")
	})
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
	assert.NoError(t, b.AddAddress("someaddress", PersonalAddress, currency.BTC, 1))
	for coinType, expected := range map[currency.Code]float64{currency.LTC: 69, currency.BTC: 1} {
		bal, ok := b.GetAddressBalance("someaddress", PersonalAddress, coinType)
		assert.Truef(t, ok, "GetAddressBalance should return true for an existing address and %s", coinType)
		assert.Equalf(t, expected, bal, "GetAddressBalance should return the correct %s balance", coinType)
	}
	assert.Len(t, b.Addresses, 3, "AddAddress should add one entry for each address and coin")

	t.Run("existing address and coin", func(t *testing.T) {
		t.Parallel()
		b := Base{}
		assert.NoError(t, b.AddAddress("someaddress", PersonalAddress, currency.LTC, 5), "AddAddress should not error")
		assert.NoError(t, b.AddAddress("someaddress", "another description", currency.LTC, 0), "AddAddress should not error")
		assert.Equal(t, []Address{{Address: "someaddress", CoinType: currency.LTC, Description: PersonalAddress}}, b.Addresses, "AddAddress should only update the balance")
	})

	t.Run("exchange in any case beside a wallet with its name", func(t *testing.T) {
		t.Parallel()
		b := Base{}
		assert.NoError(t, b.AddAddress("Binance", "exchange", currency.BTC, 1), "AddAddress should not error")
		assert.NoError(t, b.AddAddress("Binance", "Earn wallet", currency.BTC, 4), "AddAddress should not error")
		assert.NoError(t, b.AddAddress("BINANCE", "EXCHANGE", currency.BTC.Lower(), 2), "AddAddress should not error")
		assert.Equal(t, []Address{
			{Address: "Binance", CoinType: currency.BTC, Balance: 2, Description: ExchangeAddress},
			{Address: "Binance", CoinType: currency.BTC, Balance: 4, Description: "Earn wallet"},
		}, b.Addresses, "AddAddress should keep one entry for the exchange and one for the wallet")
	})

	t.Run("exchange added after a wallet with its name", func(t *testing.T) {
		t.Parallel()
		wallet := Address{Address: "Binance", Description: "Earn wallet", CoinType: currency.BTC, Balance: 4}
		b := Base{Addresses: []Address{wallet}}
		assert.NoError(t, b.AddAddress("Binance", ExchangeAddress, currency.BTC, 1), "AddAddress should not error")
		assert.Equal(t, []Address{wallet, {Address: "Binance", Description: ExchangeAddress, CoinType: currency.BTC, Balance: 1}}, b.Addresses, "AddAddress should add the exchange's balance and leave the wallet's")
	})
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

	t.Run("exchange saved in two cases", func(t *testing.T) {
		t.Parallel()
		wallet := Address{Address: "Binance", Description: "Earn wallet", CoinType: currency.BTC, Balance: 4}
		b := Base{Addresses: []Address{
			{Address: "binance", Description: "exchange", CoinType: currency.BTC, Balance: 1},
			wallet,
			{Address: "Binance", Description: ExchangeAddress, CoinType: currency.BTC, Balance: 2},
		}}
		assert.NoError(t, b.RemoveAddress("BINANCE", "exchange", currency.BTC), "RemoveAddress should find the exchange in any case")
		assert.Equal(t, []Address{wallet}, b.Addresses, "RemoveAddress should remove all that the exchange holds of the coin")
		assert.ErrorIs(t, b.RemoveAddress("Binance", "exchange", currency.BTC), errPortfolioItemNotFound, "RemoveAddress should leave a wallet with the exchange's name")
	})

	t.Run("wallet with an exchange's name", func(t *testing.T) {
		t.Parallel()
		b := Base{Addresses: []Address{
			{Address: "binance", Description: "Exchange savings", CoinType: currency.BTC, Balance: 1},
			{Address: "Binance", Description: "exchange savings", CoinType: currency.BTC, Balance: 2},
			{Address: "Binance", Description: "Exchange savings", CoinType: currency.ETH, Balance: 3},
			{Address: "Binance", Description: "Exchange savings", CoinType: currency.BTC.Lower(), Balance: 4},
			{Address: "Binance", Description: ExchangeAddress, CoinType: currency.BTC, Balance: 5},
		}}
		expected := slices.Delete(b.GetAddresses(), 3, 4)
		assert.NoError(t, b.RemoveAddress("Binance", "Exchange savings", currency.BTC), "RemoveAddress should find the wallet")
		assert.Equal(t, expected, b.Addresses, "RemoveAddress should leave the exchange's balance and the other wallets'")
		assert.ErrorIs(t, b.RemoveAddress("Binance", ExchangeAddress, currency.ETH), errPortfolioItemNotFound, "RemoveAddress should leave the wallet when the exchange holds no ETH")
		assert.NoError(t, b.RemoveAddress("Binance", "Exchange savings", currency.ETH.Lower()), "RemoveAddress should find a coin asked for in lower case")
	})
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
	assert.ErrorIs(t, b.UpdatePortfolio(t.Context(), []string{testETHAddress}, currency.ADA), currency.ErrCurrencyNotSupported)
	assert.ErrorIs(t, b.UpdatePortfolio(t.Context(), []string{testBTCAddress}, currency.BTC), errProviderNotFound)

	b.Providers = append(b.Providers, provider{
		Name: "CryptoID",
	})

	assert.ErrorIs(t, b.UpdatePortfolio(t.Context(), []string{testLTCAddress}, currency.LTC), errProviderNotEnabled)
	b.Providers[2].Enabled = true
	assert.ErrorIs(t, b.UpdatePortfolio(t.Context(), []string{testLTCAddress}, currency.LTC), errProviderAPIKeyNotSet)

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
		b.AddExchangeAddress("Binance US", currency.ETH, 3)

		assert.Equal(t, map[currency.Code]float64{currency.BTC: 1}, b.GetPortfolioByExchange("Binance"), "only Binance exchange holdings should be returned")
		assert.Equal(t, map[currency.Code]float64{currency.ETH: 2}, b.GetPortfolioByExchange("Binanceus"), "only Binanceus exchange holdings should be returned")
	})

	t.Run("exchange saved in two cases", func(t *testing.T) {
		t.Parallel()
		b := Base{Addresses: []Address{
			{Address: "Binance", Description: ExchangeAddress, CoinType: currency.BTC, Balance: 1},
			{Address: "binance", Description: ExchangeAddress, CoinType: currency.BTC},
		}}
		assert.Equal(t, map[currency.Code]float64{currency.BTC: 0}, b.GetPortfolioByExchange("Binance"), "GetPortfolioByExchange should return the last balance even when an earlier one is larger")
	})
}

func TestExchangeNames(t *testing.T) {
	t.Parallel()
	b := Base{Addresses: []Address{
		{Address: "kraken", Description: "exchange"},
		{Address: "someaddress", Description: PersonalAddress},
		{Address: "Kraken", Description: ExchangeAddress},
		{Address: "Binance", Description: ExchangeAddress},
		{Address: "anotheraddress", Description: "Exchange savings"},
		{Address: "Binanceus", Description: ExchangeAddress},
	}}
	assert.Equal(t, []string{"kraken", "Binance", "Binanceus"}, b.exchangeNames(), "exchangeNames should return each exchange once whatever its case")

	t.Run("name that is part of an earlier one", func(t *testing.T) {
		t.Parallel()
		b := Base{Addresses: []Address{{Address: "Binanceus", Description: ExchangeAddress}, {Address: "Binance", Description: ExchangeAddress}}}
		assert.ElementsMatch(t, []string{"Binanceus", "Binance"}, b.exchangeNames(), "exchangeNames should return both exchanges")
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

func TestGetPercentageSpecific(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		input float64
		total float64
		exp   float64
	}{
		{name: "part of the total", input: 1, total: 4, exp: 25},
		{name: "part of a total below zero", input: -1, total: -4, exp: 25},
		{name: "more than the total", input: 3, total: 2, exp: 150},
		{name: "below zero", input: -1, total: 2, exp: -50},
		{name: "a total of one satoshi", input: 1e-8, total: 1e-8, exp: 100},
		{name: "a total of zero", input: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			totals := map[currency.Code]float64{currency.BTC: tc.total, currency.ETH: 8}
			assert.Equal(t, tc.exp, getPercentageSpecific(tc.input, currency.BTC, totals), "getPercentageSpecific should return the share of the coin's total")
		})
	}
}

func TestGetPortfolioSummary(t *testing.T) {
	t.Parallel()

	t.Run("a coin nobody holds", func(t *testing.T) {
		t.Parallel()
		b := Base{}
		assert.NoError(t, b.AddAddress("someaddress", PersonalAddress, currency.BTC, 1), "AddAddress should not error")
		assert.NoError(t, b.AddAddress("anotheraddress", PersonalAddress, currency.BTC, 2), "AddAddress should not error")
		assert.NoError(t, b.AddAddress("someaddress", PersonalAddress, currency.USDT, 0), "AddAddress should not error")
		assert.NoError(t, b.AddAddress("someaddress", PersonalAddress, currency.LTC, 2), "AddAddress should not error")
		b.AddExchangeAddress("Okx", currency.BTC, 4)
		b.AddExchangeAddress("Gate", currency.BTC, 1)
		b.AddExchangeAddress("Okx", currency.USDT, 0)
		b.AddExchangeAddress("Gate", currency.ETH, 4)
		summary := b.GetPortfolioSummary()
		assert.ElementsMatch(t, []Coin{{Coin: currency.BTC, Balance: 8}, {Coin: currency.USDT}, {Coin: currency.LTC, Balance: 2}, {Coin: currency.ETH, Balance: 4}}, summary.Totals, "GetPortfolioSummary should return each coin's total")
		assert.ElementsMatch(t, []Coin{{Coin: currency.BTC, Balance: 3, Percentage: 37.5}, {Coin: currency.USDT}, {Coin: currency.LTC, Balance: 2, Percentage: 100}}, summary.Offline, "GetPortfolioSummary should return each coin's offline share")
		assert.ElementsMatch(t, []Coin{{Coin: currency.BTC, Balance: 5, Percentage: 62.5}, {Coin: currency.USDT}, {Coin: currency.ETH, Balance: 4, Percentage: 100}}, summary.Online, "GetPortfolioSummary should return each coin's online share")
		assert.Equal(t, map[currency.Code][]OfflineCoinSummary{
			currency.BTC:  {{Address: "someaddress", Balance: 1, Percentage: 12.5}, {Address: "anotheraddress", Balance: 2, Percentage: 25}},
			currency.USDT: {{Address: "someaddress"}},
			currency.LTC:  {{Address: "someaddress", Balance: 2, Percentage: 100}},
		}, summary.OfflineSummary, "GetPortfolioSummary should return each address's share")
		assert.Equal(t, map[string]map[currency.Code]OnlineCoinSummary{
			"Okx":  {currency.BTC: {Balance: 4, Percentage: 50}, currency.USDT: {}},
			"Gate": {currency.BTC: {Balance: 1, Percentage: 12.5}, currency.ETH: {Balance: 4, Percentage: 100}},
		}, summary.OnlineSummary, "GetPortfolioSummary should return each exchange's share")
	})

	t.Run("names, types and coins in any case", func(t *testing.T) {
		t.Parallel()
		b := Base{Addresses: []Address{
			{Address: "kraken", Description: "exchange", CoinType: currency.BTC.Lower(), Balance: 1},
			{Address: "Kraken", Description: ExchangeAddress, CoinType: currency.BTC, Balance: 3},
			{Address: "Kraken", Description: ExchangeAddress, CoinType: currency.ETH, Balance: 4},
			{Address: "Binance", Description: "EXCHANGE", CoinType: currency.BTC, Balance: 1},
			{Address: "someaddress", CoinType: currency.BTC.Lower(), Balance: 1},
			{Address: "SOMEADDRESS", CoinType: currency.BTC, Balance: 3},
		}}
		summary := b.GetPortfolioSummary()
		assert.ElementsMatch(t, []Coin{{Coin: currency.BTC, Balance: 8}, {Coin: currency.ETH, Balance: 4}}, summary.Totals, "GetPortfolioSummary should count every balance once")
		assert.ElementsMatch(t, []Coin{{Coin: currency.BTC, Balance: 4, Percentage: 50}, {Coin: currency.ETH, Balance: 4, Percentage: 100}}, summary.Online, "GetPortfolioSummary should count every exchange balance as online")
		assert.Equal(t, []Coin{{Coin: currency.BTC, Balance: 4, Percentage: 50}}, summary.Offline, "GetPortfolioSummary should count every other balance as offline")
		assert.Equal(t, map[string]map[currency.Code]OnlineCoinSummary{
			"kraken":  {currency.BTC: {Balance: 3, Percentage: 37.5}, currency.ETH: {Balance: 4, Percentage: 100}},
			"Binance": {currency.BTC: {Balance: 1, Percentage: 12.5}},
		}, summary.OnlineSummary, "GetPortfolioSummary should list each exchange once, with its last balance of each coin")
		assert.Equal(t, map[currency.Code][]OfflineCoinSummary{
			currency.BTC: {{Address: "someaddress", Balance: 1, Percentage: 12.5}, {Address: "SOMEADDRESS", Balance: 3, Percentage: 37.5}},
		}, summary.OfflineSummary, "GetPortfolioSummary should keep wallet addresses apart by case")
	})

	t.Run("a coin whose symbol has no case", func(t *testing.T) {
		t.Parallel()
		coin := currency.NewCode("42")
		b := Base{Addresses: []Address{
			{Address: "Gate", Description: ExchangeAddress, CoinType: coin, Balance: 3},
			{Address: "someaddress", CoinType: coin, Balance: 1},
		}}
		assert.Equal(t, Summary{
			Totals:         []Coin{{Coin: coin, Balance: 4}},
			Offline:        []Coin{{Coin: coin, Balance: 1, Percentage: 25}},
			OfflineSummary: map[currency.Code][]OfflineCoinSummary{coin: {{Address: "someaddress", Balance: 1, Percentage: 25}}},
			Online:         []Coin{{Coin: coin, Balance: 3, Percentage: 75}},
			OnlineSummary:  map[string]map[currency.Code]OnlineCoinSummary{"Gate": {coin: {Balance: 3, Percentage: 75}}},
		}, b.GetPortfolioSummary(), "GetPortfolioSummary should list the coin under its own code")
	})

	t.Run("a balance that changes meanwhile", func(t *testing.T) {
		t.Parallel()
		b := Base{Addresses: []Address{{Address: "someaddress", CoinType: currency.BTC, Balance: 1}}}
		go func() {
			for balance := 2.0; t.Context().Err() == nil; balance++ {
				b.UpdateAddressBalance("someaddress", currency.BTC, balance)
			}
		}()
		for range 1000 {
			summary := b.GetPortfolioSummary()
			require.Len(t, summary.Totals, 1, "the summary must have one total")
			total := summary.Totals[0].Balance
			require.Equal(t, []Coin{{Coin: currency.BTC, Balance: total, Percentage: 100}}, summary.Offline, "every part of a summary must describe the same balance")
			require.Equal(t, []OfflineCoinSummary{{Address: "someaddress", Balance: total, Percentage: 100}}, summary.OfflineSummary[currency.BTC], "every part of a summary must describe the same balance")
		}
	})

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

		assert.NoError(t, b.AddAddress("Binance", "Exchange savings", currency.LTC, 5), "AddAddress should not error")
		withWallet := b.GetPortfolioSummary()
		assert.Equal(t, summary.OnlineSummary, withWallet.OnlineSummary, "a wallet with an exchange's name should not change the exchanges' balances")
		assert.Equal(t, map[currency.Code][]OfflineCoinSummary{currency.LTC: {{Address: "Binance", Balance: 5, Percentage: 100}}}, withWallet.OfflineSummary, "the wallet should hold all the LTC")
	})
}

func TestGetPortfolioAddressesGroupedByCoin(t *testing.T) {
	t.Parallel()
	b := Base{}
	assert.NoError(t, b.AddAddress(testLTCAddress, PersonalAddress, currency.LTC, 0.02))
	assert.NoError(t, b.AddAddress("Exchange", ExchangeAddress, currency.LTC, 0.03))
	assert.Equal(t, map[currency.Code][]string{currency.LTC: {testLTCAddress}}, b.GetPortfolioAddressesGroupedByCoin(), "GetPortfolioAddressesGroupedByCoin should return the wallet's address alone")

	t.Run("coins in any case", func(t *testing.T) {
		t.Parallel()
		b := Base{Addresses: []Address{{Address: "one", CoinType: currency.ETH.Lower()}, {Address: "two", CoinType: currency.ETH}, {Address: "three", CoinType: currency.NewCode("42")}}}
		assert.Equal(t, map[currency.Code][]string{currency.ETH: {"one", "two"}, currency.NewCode("42"): {"three"}}, b.GetPortfolioAddressesGroupedByCoin(), "GetPortfolioAddressesGroupedByCoin should group a coin once, under the code that NewCode gives for it")
	})

	t.Run("exchange in another case", func(t *testing.T) {
		t.Parallel()
		b := Base{Addresses: []Address{{Address: "Binance", Description: "exchange", CoinType: currency.ETH}}}
		assert.Empty(t, b.GetPortfolioAddressesGroupedByCoin(), "GetPortfolioAddressesGroupedByCoin should leave out an exchange")
		assert.NoError(t, b.AddAddress("Binance", "Exchange savings", currency.ETH, 1), "AddAddress should not error")
		assert.Equal(t, map[currency.Code][]string{currency.ETH: {"Binance"}}, b.GetPortfolioAddressesGroupedByCoin(), "GetPortfolioAddressesGroupedByCoin should keep a wallet with an exchange's name")
	})
}

func TestSupportsExchange(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name         string
		supported    string
		exchangeName string
		expected     bool
	}{
		{name: "listed", supported: "Binance, BTC Markets", exchangeName: "Binance", expected: true},
		{name: "listed after a space", supported: "Binance, BTC Markets", exchangeName: "BTC Markets", expected: true},
		{name: "listed between white space after an empty entry", supported: "Binance,,\tBTC Markets ", exchangeName: "BTC Markets", expected: true},
		{name: "listed in another case", supported: "Binance, BTC Markets", exchangeName: "btc markets", expected: true},
		{name: "not listed", supported: "Binance, BTC Markets", exchangeName: "Coinbase"},
		{name: "start of a listed name", supported: "BinanceUS", exchangeName: "Binance"},
		{name: "end of a listed name", supported: "Binance, BTC Markets", exchangeName: "Markets"},
		{name: "longer than a listed name", supported: "Binance", exchangeName: "BinanceUS"},
		{name: "nothing listed", exchangeName: "Binance"},
		{name: "no name with nothing listed"},
		{name: "no name with an empty entry", supported: "Binance,,"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a := Address{SupportedExchanges: tc.supported}
			assert.Equal(t, tc.expected, a.SupportsExchange(tc.exchangeName), "SupportsExchange should match whole names")
		})
	}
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

func TestGetWhitelistedAddresses(t *testing.T) {
	t.Parallel()
	b := Base{
		Addresses: []Address{
			{Address: core.BitcoinDonationAddress, CoinType: currency.BTC, WhiteListed: true, SupportedExchanges: "Binance"},
			{Address: core.BitcoinDonationAddress, CoinType: currency.BTC, WhiteListed: true, ColdStorage: true, SupportedExchanges: "BTC Markets"},
			{Address: testBTCAddress, CoinType: currency.BTC},
			{Address: testXRPAddress, AddressTag: "1337", CoinType: currency.XRP, WhiteListed: true},
			{Address: testXRPAddress, AddressTag: "1338", CoinType: currency.XRP},
			{Address: testXRPAddress, AddressTag: "Memo", CoinType: currency.XRP, WhiteListed: true},
			{Address: testETHAddress, CoinType: currency.ETH.Lower(), WhiteListed: true},
		},
	}
	for _, tc := range []struct {
		name     string
		coinType currency.Code
		address  string
		tag      string
		expected []Address
	}{
		{name: "every match", coinType: currency.BTC, address: core.BitcoinDonationAddress, expected: b.Addresses[:2]},
		{name: "coin in another case", coinType: currency.NewCode("btc"), address: core.BitcoinDonationAddress, expected: b.Addresses[:2]},
		{name: "tagged", coinType: currency.XRP, address: testXRPAddress, tag: "1337", expected: b.Addresses[3:4]},
		{name: "address in another case", coinType: currency.XRP, address: strings.ToLower(testXRPAddress), tag: "1337"},
		{name: "address with a space", coinType: currency.XRP, address: testXRPAddress + " ", tag: "1337"},
		{name: "tag in another case", coinType: currency.XRP, address: testXRPAddress, tag: "memo"},
		{name: "another tag", coinType: currency.XRP, address: testXRPAddress, tag: "1339"},
		{name: "tag with a space", coinType: currency.XRP, address: testXRPAddress, tag: "1337 "},
		{name: "without its tag", coinType: currency.XRP, address: testXRPAddress},
		{name: "a tag on an address without one", coinType: currency.BTC, address: core.BitcoinDonationAddress, tag: "1337"},
		{name: "another coin", coinType: currency.LTC, address: core.BitcoinDonationAddress},
		{name: "no coin", address: core.BitcoinDonationAddress},
		{name: "not whitelisted", coinType: currency.BTC, address: testBTCAddress},
		{name: "tag that is not whitelisted", coinType: currency.XRP, address: testXRPAddress, tag: "1338"},
		{name: "unknown address", coinType: currency.LTC, address: testLTCAddress},
		{name: "start of an address", coinType: currency.BTC, address: core.BitcoinDonationAddress[:8]},
		{name: "coin saved in another case", coinType: currency.ETH, address: testETHAddress, expected: b.Addresses[6:]},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.expected, b.GetWhitelistedAddresses(tc.coinType, tc.address, tc.tag), "GetWhitelistedAddresses should return the matching addresses")
		})
	}

	// Serial, so that the table's cases run after it and can show what it changes in b
	t.Run("the result is a copy", func(t *testing.T) {
		got := b.GetWhitelistedAddresses(currency.XRP, testXRPAddress, "1337")
		require.Len(t, got, 1, "GetWhitelistedAddresses must return the address")
		got[0].WhiteListed = false
		assert.True(t, b.Addresses[3].WhiteListed, "GetWhitelistedAddresses should return a copy")
	})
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

	stopped, stop := context.WithCancel(t.Context())
	stop()
	for name, read := range map[string]func(*Base){
		"GetAddresses":            func(b *Base) { b.GetAddresses() },
		"GetWhitelistedAddresses": func(b *Base) { b.GetWhitelistedAddresses(currency.BTC, "", "") },
		"GetPortfolioSummary":     func(b *Base) { b.GetPortfolioSummary() },
		"StartPortfolioWatcher":   func(b *Base) { _ = b.StartPortfolioWatcher(stopped, 0) },
	} {
		// each reader runs alone against the writers, as others beside it can hide its missing lock from the race detector
		t.Run(name+" concurrent with writers", func(t *testing.T) {
			t.Parallel()
			b := &Base{}
			var wg sync.WaitGroup
			for i := range 20 {
				wg.Go(func() {
					assert.NoError(t, b.AddAddress("address-"+strconv.Itoa(i), "", currency.BTC, 1), "AddAddress should not error")
				})
				wg.Go(func() { read(b) })
			}
			done := make(chan struct{})
			go func() {
				wg.Wait()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(time.Minute):
				require.FailNow(t, "AddAddress and "+name+" must finish within a minute")
			}
			assert.Len(t, b.GetAddresses(), 20, "GetAddresses should return every added address")
		})
	}
}
