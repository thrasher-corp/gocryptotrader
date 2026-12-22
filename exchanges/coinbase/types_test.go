package coinbase

import (
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
)

func TestAliasKey(t *testing.T) {
	t.Parallel()
	aliases := map[currency.Pair]string{aliasKey(currency.NewBTCUSD()): "BTC-USD"}
	for name, p := range map[string]currency.Pair{
		"another delimiter": currency.NewPairWithDelimiter("BTC", "USD", "_"),
		"lower case":        currency.NewPairWithDelimiter("btc", "usd", "-"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, currency.Pair{Base: currency.BTC, Quote: currency.USD}, aliasKey(p), "aliasKey should return the pair in upper case without its delimiter")
			assert.Equal(t, "BTC-USD", aliases[aliasKey(p)], "aliasKey should return the key the pair's aliases are held under")
		})
	}
	t.Run("another pair", func(t *testing.T) {
		t.Parallel()
		assert.NotContains(t, aliases, aliasKey(currency.NewPair(currency.BTC, currency.USDC)), "aliasKey should tell pairs apart by their quote currency")
		assert.NotContains(t, aliases, aliasKey(testETHUSD), "aliasKey should tell pairs apart by their base currency")
	})
}

func TestPairAliasesGetAlias(t *testing.T) {
	t.Parallel()
	btcUSDC := currency.NewPairWithDelimiter("BTC", "USDC", "-")
	aliases := &pairAliases{associatedAliases: map[currency.Pair]currency.Pairs{aliasKey(currency.NewBTCUSD()): {currency.NewBTCUSD(), btcUSDC}}}
	t.Run("before product data loads", func(t *testing.T) {
		t.Parallel()
		assert.Empty(t, new(pairAliases).GetAlias(currency.NewBTCUSD()), "GetAlias should return no aliases before product data loads")
	})
	t.Run("a pair product data lacks", func(t *testing.T) {
		t.Parallel()
		assert.Empty(t, aliases.GetAlias(testETHUSD), "GetAlias should return no aliases for a pair product data lacks")
	})
	for name, p := range map[string]currency.Pair{"a pair": currency.NewBTCUSD(), "a pair in another format": currency.NewPairWithDelimiter("btc", "usd", "_")} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// Each call returns a copy, so changing one leaves the aliases held as they were
			for range 2 {
				got := aliases.GetAlias(p)
				assert.Equalf(t, currency.Pairs{currency.NewBTCUSD(), btcUSDC}, got, "GetAlias should return the pairs that are the same product as %s", p)
				clear(got)
			}
		})
	}
}

func TestPairAliasesLoad(t *testing.T) {
	t.Parallel()
	btcUSDC := currency.NewPairWithDelimiter("BTC", "USDC", "-")
	t.Run("adds to the aliases each pair already has", func(t *testing.T) {
		t.Parallel()
		var aliases pairAliases
		aliases.Load(map[currency.Pair]currency.Pairs{currency.NewBTCUSD(): {currency.NewBTCUSD()}, testETHUSD: {testETHUSD}})
		aliases.Load(map[currency.Pair]currency.Pairs{currency.NewPairWithDelimiter("btc", "usd", "_"): {currency.NewBTCUSD(), btcUSDC}})
		aliases.Load(map[currency.Pair]currency.Pairs{currency.NewBTCUSD(): {currency.NewBTCUSD()}})
		assert.Equal(t, map[currency.Pair]currency.Pairs{
			{Base: currency.BTC, Quote: currency.USD}: {currency.NewBTCUSD(), btcUSDC},
			{Base: currency.ETH, Quote: currency.USD}: {testETHUSD},
		}, aliases.associatedAliases, "Load should add to the aliases each pair already has, once each, whatever the pair's format")
	})
	t.Run("while the aliases are read", func(t *testing.T) {
		t.Parallel()
		var aliases pairAliases
		var wg sync.WaitGroup
		for range 10 {
			wg.Go(func() { aliases.Load(map[currency.Pair]currency.Pairs{currency.NewBTCUSD(): {btcUSDC}}) })
			wg.Go(func() { aliases.GetAlias(currency.NewBTCUSD()) })
			wg.Go(func() { aliases.canonical(btcUSDC) })
		}
		done := make(chan struct{})
		go func() {
			wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-time.After(30 * time.Second):
			require.FailNow(t, "every load and read of the aliases must return")
		}
		assert.Equal(t, currency.Pairs{btcUSDC}, aliases.GetAlias(currency.NewBTCUSD()), "Load should add an alias loaded at the same time by several callers once")
	})
}

func TestPairAliasesCanonical(t *testing.T) {
	t.Parallel()
	btcUSDC := currency.NewPairWithDelimiter("BTC", "USDC", "-")
	solUSD, usdcBTC := currency.NewPairWithDelimiter("SOL", "USD", "-"), currency.NewPairWithDelimiter("USDC", "BTC", "-")
	tgbpUSDC := currency.NewPairWithDelimiter("TGBP", "USDC", "-")
	var loaded, withoutAliases, withoutProduct pairAliases
	withoutAliases.Load(nil)
	withoutProduct.Load(map[currency.Pair]currency.Pairs{currency.NewBTCUSD(): {btcUSDC}, btcUSDC: {btcUSDC}})
	loaded.Load(map[currency.Pair]currency.Pairs{
		currency.NewBTCUSD(): {currency.NewBTCUSD(), btcUSDC},
		btcUSDC:              {btcUSDC},
		testETHUSD:           {testETHUSDC, testETHUSD},
		testETHUSDC:          {testETHUSDC},
		solUSD:               {solUSD},
		tgbpUSDC:             {tgbpUSDC},
	})
	for name, tc := range map[string]struct {
		aliases *pairAliases
		pair    currency.Pair
		exp     currency.Pair
		ok      bool
	}{
		"before product data loads":  {new(pairAliases), btcUSDC, btcUSDC, false},
		"after no aliases load":      {&withoutAliases, btcUSDC, btcUSDC, false},
		"an alias":                   {&loaded, btcUSDC, currency.NewBTCUSD(), true},
		"an alias listed alone":      {&withoutProduct, btcUSDC, currency.NewBTCUSD(), true},
		"an alias in another format": {&loaded, currency.NewPairWithDelimiter("btc", "usdc", "_"), currency.NewBTCUSD(), true},
		"another alias":              {&loaded, testETHUSDC, testETHUSD, true},
		"an alias's reverse":         {&loaded, usdcBTC, usdcBTC, true},
		"a product with an alias":    {&loaded, currency.NewBTCUSD(), currency.NewBTCUSD(), true},
		"a product without an alias": {&loaded, solUSD, solUSD, true},
		"a USDC product of its own":  {&loaded, tgbpUSDC, tgbpUSDC, true},
		"a pair product data lacks":  {&loaded, testFuturesPair, testFuturesPair, true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, ok := tc.aliases.canonical(tc.pair)
			assert.Equal(t, tc.ok, ok, "canonical should report whether product data has loaded the aliases")
			assert.Truef(t, got.Equal(tc.exp), "canonical should return the pair %s streams as, %s, got %s", tc.pair, tc.exp, got)
		})
	}
}
