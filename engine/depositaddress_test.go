package engine

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/deposit"
)

const (
	address  = "1F1tAaz5x1HUXrCNLbtMDqcw6o5GNn4xqX"
	bitStamp = "BITSTAMP"
	btc      = "BTC"
)

func TestIsSynced(t *testing.T) {
	t.Parallel()
	var d DepositAddressManager
	if d.IsSynced() {
		t.Error("should be false")
	}
	m := SetupDepositAddressManager()
	err := m.Sync(map[string]ExchangeDepositAddresses{
		bitStamp: {
			btc: []deposit.Address{
				{
					Address: address,
				},
			},
		},
	})
	if err != nil {
		t.Error(err)
	}
	if !m.IsSynced() {
		t.Error("should be synced")
	}
}

func TestSetupDepositAddressManager(t *testing.T) {
	t.Parallel()
	m := SetupDepositAddressManager()
	if m.store == nil {
		t.Fatal("expected store")
	}
}

func TestSync(t *testing.T) {
	t.Parallel()
	m := SetupDepositAddressManager()
	err := m.Sync(map[string]ExchangeDepositAddresses{
		bitStamp: {
			btc: []deposit.Address{
				{
					Address: address,
				},
			},
		},
	})
	if err != nil {
		t.Error(err)
	}
	r, err := m.GetDepositAddressByExchangeAndCurrency(bitStamp, "", currency.BTC)
	if err != nil {
		t.Error("unexpected result")
	}
	if r.Address != address {
		t.Error("unexpected result")
	}

	m.store = nil
	err = m.Sync(map[string]ExchangeDepositAddresses{
		bitStamp: {
			btc: []deposit.Address{
				{
					Address: address,
				},
			},
		},
	})
	assert.ErrorIs(t, err, ErrDepositAddressStoreIsNil)

	m = nil
	err = m.Sync(map[string]ExchangeDepositAddresses{
		bitStamp: {
			btc: []deposit.Address{
				{
					Address: address,
				},
			},
		},
	})
	assert.ErrorIs(t, err, ErrNilSubsystem)
}

func TestGetDepositAddressByExchangeAndCurrency(t *testing.T) {
	t.Parallel()
	m := SetupDepositAddressManager()
	_, err := m.GetDepositAddressByExchangeAndCurrency("", "", currency.BTC)
	assert.ErrorIs(t, err, ErrDepositAddressStoreIsNil)

	m.store = map[string]ExchangeDepositAddresses{
		bitStamp: {
			btc: []deposit.Address{
				{
					Address: address,
				},
			},
			"USDT": []deposit.Address{
				{
					Address: "ABsdZ",
					Chain:   "SOL",
				},
				{
					Address: "0x1b",
					Chain:   "ERC20",
				},
				{
					Address: "1asdad",
					Chain:   "USDT",
				},
			},
			"BNB": nil,
		},
	}
	_, err = m.GetDepositAddressByExchangeAndCurrency("asdf", "", currency.BTC)
	assert.ErrorIs(t, err, ErrExchangeNotFound)

	_, err = m.GetDepositAddressByExchangeAndCurrency(bitStamp, "", currency.LTC)
	assert.ErrorIs(t, err, ErrDepositAddressNotFound)

	_, err = m.GetDepositAddressByExchangeAndCurrency(bitStamp, "", currency.BNB)
	assert.ErrorIs(t, err, errNoDepositAddressesRetrieved)

	_, err = m.GetDepositAddressByExchangeAndCurrency(bitStamp, "NON-EXISTENT-CHAIN", currency.USDT)
	assert.ErrorIs(t, err, errDepositAddressChainNotFound)

	if r, _ := m.GetDepositAddressByExchangeAndCurrency(bitStamp, "ErC20", currency.USDT); r.Address != "0x1b" && r.Chain != "ERC20" {
		t.Error("unexpected values")
	}
	if r, _ := m.GetDepositAddressByExchangeAndCurrency(bitStamp, "sOl", currency.USDT); r.Address != "ABsdZ" && r.Chain != "SOL" {
		t.Error("unexpected values")
	}
	if r, _ := m.GetDepositAddressByExchangeAndCurrency(bitStamp, "", currency.USDT); r.Address != "1asdad" && r.Chain != "USDT" {
		t.Error("unexpected values")
	}
	_, err = m.GetDepositAddressByExchangeAndCurrency(bitStamp, "", currency.BTC)
	assert.NoError(t, err)

	ethereum := deposit.Address{Address: "0x742d35Cc6634C0532925a3b844Bc454e4438f44e", Chain: "networks/ethereum-mainnet"}
	arbitrum := deposit.Address{Address: "0x4aa0753d798d668056920094d65321a8e8913e26", Chain: "networks/arbitrum-mainnet"}
	base := deposit.Address{Address: "0x833589fCD6eDb6E08f4c7C32D4f71b54bdA02913", Chain: "networks/base-mainnet"}
	daiDefault := deposit.Address{Address: "0x6B175474E89094C44Da98b954EedeAC495271d0F", Chain: "DAI"}
	linkDefault := deposit.Address{Address: "0x514910771AF9Ca656af840dff83E8264EcF986CA", Chain: "LINK"}
	xrp := deposit.Address{Address: "rEb8TK3gBgk5auZkwc6sHnwrGVJH8DuaLh", Tag: "104582"}
	chains := SetupDepositAddressManager()
	chains.store = map[string]ExchangeDepositAddresses{
		bitStamp: {
			"USDC": []deposit.Address{ethereum},
			"USDT": []deposit.Address{arbitrum, ethereum},
			"ETH":  []deposit.Address{ethereum, arbitrum, base},
			"DAI":  []deposit.Address{ethereum, daiDefault},
			"EURC": []deposit.Address{ethereum, {Address: ethereum.Address, Chain: base.Chain}},
			"LINK": []deposit.Address{linkDefault, ethereum},
			"XRP":  []deposit.Address{xrp},
		},
		"OKX": {
			"USDT": []deposit.Address{{Address: "0xdac17f958d2ee523a2206206994597c13d831ec7", Chain: "USDT-ERC20"}, {Address: "TR7NHqjeKQxGTCi8q8ZY4pL8otSzgjLj6t", Chain: "USDT-TRC20"}},
		},
	}
	for _, tc := range []struct {
		name     string
		exchange string
		chain    string
		code     currency.Code
		exp      deposit.Address
		err      error
	}{
		{name: "the only address held", exchange: bitStamp, code: currency.USDC, exp: ethereum},
		{name: "the only address held, with a tag and no chain", exchange: bitStamp, code: currency.XRP, exp: xrp},
		{name: "a chain given beside the only address held, which names no chain", exchange: bitStamp, chain: "networks/ethereum-mainnet", code: currency.XRP, err: errDepositAddressChainNotFound},
		{name: "a chain not held beside the only address held", exchange: bitStamp, chain: "networks/arbitrum-mainnet", code: currency.USDC, err: errDepositAddressChainNotFound},
		{name: "the currency given as the chain beside the only address held", exchange: bitStamp, chain: "USDC", code: currency.USDC, err: errDepositAddressChainNotFound},
		{name: "two addresses on chains not named after the currency", exchange: bitStamp, code: currency.USDT, err: errDepositAddressChainRequired},
		{name: "a chain given among addresses on chains not named after the currency", exchange: bitStamp, chain: "networks/ethereum-mainnet", code: currency.USDT, exp: ethereum},
		{name: "a chain not held among addresses on chains not named after the currency", exchange: bitStamp, chain: "networks/base-mainnet", code: currency.USDT, err: errDepositAddressChainNotFound},
		{name: "a chain given beside the address on the chain named after the currency", exchange: bitStamp, chain: "networks/ethereum-mainnet", code: currency.LINK, exp: ethereum},
		{name: "a chain named without the currency's prefix", exchange: "OKX", chain: "ERC20", code: currency.USDT, err: errDepositAddressChainNotFound},
		{name: "three addresses on chains not named after the currency", exchange: bitStamp, code: currency.ETH, err: errDepositAddressChainRequired},
		{name: "the same address on two chains not named after the currency", exchange: bitStamp, code: currency.EURC, err: errDepositAddressChainRequired},
		{name: "addresses on chains whose names begin with the currency", exchange: "OKX", code: currency.USDT, err: errDepositAddressChainRequired},
		{name: "a lower-case currency with an address on the chain named after it", exchange: bitStamp, code: currency.NewCode("dai"), exp: daiDefault},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r, err := chains.GetDepositAddressByExchangeAndCurrency(tc.exchange, tc.chain, tc.code)
			require.ErrorIsf(t, err, tc.err, "GetDepositAddressByExchangeAndCurrency must return the expected error for %s", tc.name)
			assert.Equalf(t, tc.exp, r, "GetDepositAddressByExchangeAndCurrency should return the expected address for %s", tc.name)
		})
	}
}

func TestGetDepositAddressesByExchange(t *testing.T) {
	t.Parallel()
	m := SetupDepositAddressManager()
	_, err := m.GetDepositAddressesByExchange("")
	assert.ErrorIs(t, err, ErrDepositAddressStoreIsNil)

	m.store = map[string]ExchangeDepositAddresses{
		bitStamp: {
			btc: []deposit.Address{
				{
					Address: address,
				},
			},
		},
	}
	_, err = m.GetDepositAddressesByExchange("non-existent")
	assert.ErrorIs(t, err, ErrDepositAddressNotFound)

	_, err = m.GetDepositAddressesByExchange(bitStamp)
	assert.NoError(t, err)
}
