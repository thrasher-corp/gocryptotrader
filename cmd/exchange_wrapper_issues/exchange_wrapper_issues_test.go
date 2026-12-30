package main

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
)

func TestDisruptFormatting(t *testing.T) {
	_, err := disruptFormatting(currency.EMPTYPAIR)
	if err == nil {
		t.Fatal("error cannot be nil")
	}

	_, err = disruptFormatting(currency.Pair{Quote: currency.BTC})
	if err == nil {
		t.Fatal("error cannot be nil")
	}

	p := currency.NewBTCUSDT()

	badPair, err := disruptFormatting(p)
	if err != nil {
		t.Fatal(err)
	}

	if badPair.String() != "BTC-TEST-DELIM-usdt" {
		t.Fatal("incorrect disrupted pair")
	}
}

// TestTestWrappers is not parallel, as testWrappers reads the pair from a package variable
func TestTestWrappers(t *testing.T) {
	t.Cleanup(func() { currencyPairOverride = "" })

	ex := new(sharedtestvalues.CustomEx)
	require.NoError(t, ex.CurrencyPairs.Store(asset.Spot, new(currency.PairStore)), "Store must not error")
	ex.Config = &config.Exchange{CurrencyPairs: &ex.CurrencyPairs}

	for _, tc := range []struct {
		name, pair string
		exp        []string
	}{
		{name: "pair", pair: "BTC-KRW", exp: []string{"BTC-TEST-DELIM-krw"}},
		{name: "pair without a base currency", pair: "-KRW", exp: []string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			currencyPairOverride = tc.pair
			responses := testWrappers(ex, &ex.Base, new(Config))
			tested := make([]string, len(responses))
			for i := range responses {
				tested[i] = responses[i].Pair.String()
			}
			assert.Equal(t, tc.exp, tested, "wrappers should be tested only with a usable pair")
		})
	}
}
