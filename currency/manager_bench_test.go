package currency

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
)

// BenchmarkStorePairs stores each asset's available pairs in turn, as updating tradable pairs does
func BenchmarkStorePairs(b *testing.B) {
	assets := asset.Items{asset.Spot, asset.Margin, asset.PerpetualSwap, asset.Futures, asset.Options, asset.Spread}
	sizes := []int{2500, 800, 300, 400, 3000, 50}
	available := make([]Pairs, len(assets))
	for i := range assets {
		available[i] = make(Pairs, sizes[i])
		for j := range available[i] {
			available[i][j] = NewPair(testCode("BENCH"+strconv.Itoa(i)+"X"+strconv.Itoa(j)), USDT)
		}
	}

	for b.Loop() {
		var p PairsManager
		for i, a := range assets {
			if err := p.StorePairs(a, available[i], false); err != nil {
				b.Fatal(err)
			}
		}
	}
}

// BenchmarkMatch matches symbols in the forms exchanges send them, and the first symbol after a store, which indexes
// the pairs
func BenchmarkMatch(b *testing.B) {
	pairs := make(Pairs, 2000)
	for i := range pairs {
		pairs[i] = NewPair(testCode("BENCH"+strconv.Itoa(i)), USDT)
	}
	p := new(PairsManager)
	cold := new(PairsManager) // Of its own, so that dropping its index leaves the other cases' manager as they found it
	for _, m := range []*PairsManager{p, cold} {
		if err := m.StorePairs(asset.Spot, pairs, false); err != nil {
			b.Fatal(err)
		}
	}
	if _, err := p.Match("bench1234usdt", asset.Spot); err != nil { // Indexes the pairs before matches are timed
		b.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		symbol     string
		match      func(string, asset.Item) (Pair, error)
		afterStore bool
	}{
		{name: "lower", symbol: "bench1234usdt", match: p.Match},
		{name: "upper", symbol: "BENCH1234USDT", match: p.Match},
		{name: "delimited", symbol: "BENCH1234-USDT", match: p.MatchDelimited},
		{name: "first after a store", symbol: "bench1234usdt", match: cold.Match, afterStore: true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			for b.Loop() {
				if tc.afterStore { // Drops the index, as storing the pairs does
					cold.mutex.Lock()
					cold.clearIndex(asset.Spot)
					cold.mutex.Unlock()
				}
				if _, err := tc.match(tc.symbol, asset.Spot); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkIsPairEnabled(b *testing.B) {
	pairs := make(Pairs, 2000)
	for i := range pairs {
		pairs[i] = NewPair(testCode("BENCH"+strconv.Itoa(i)), USDT)
	}
	for _, enabled := range []Pairs{pairs[:enabledLinearMax], pairs} {
		b.Run(strconv.Itoa(len(enabled))+" enabled", func(b *testing.B) {
			p := new(PairsManager)
			require.NoError(b, p.StorePairs(asset.Options, enabled, true), "StorePairs must not error")
			last := enabled[len(enabled)-1]
			ok, err := p.IsPairEnabled(last, asset.Options) // Indexes the pairs before checks are timed
			require.NoError(b, err, "IsPairEnabled must not error")
			require.True(b, ok, "IsPairEnabled must find an enabled pair")
			b.ReportAllocs()
			for b.Loop() {
				if _, err := p.IsPairEnabled(last, asset.Options); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
