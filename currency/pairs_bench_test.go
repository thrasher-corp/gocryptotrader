package currency

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
)

// BenchmarkContainsAll checks 1,000 available pairs for the most pairs ContainsAll searches for in turn, and for one
// more, which it counts in a map
func BenchmarkContainsAll(b *testing.B) {
	available := make(Pairs, 1000)
	for i := range available {
		available[i] = NewPair(testCode("CA"+strconv.Itoa(i)), USDT)
	}
	for _, tc := range []struct {
		name string
		n    int
	}{
		{name: "linear search", n: containsAllLinearMax},
		{name: "map", n: containsAllLinearMax + 1},
	} {
		check := make(Pairs, tc.n)
		for i := range check {
			check[i] = available[i*len(available)/tc.n] // Spread out, so that the search does not find each near the start
		}
		for _, exact := range []bool{true, false} {
			b.Run(tc.name+"/exact="+strconv.FormatBool(exact), func(b *testing.B) {
				for b.Loop() {
					if err := available.ContainsAll(check, exact); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}

func BenchmarkGetCrypto(b *testing.B) {
	pairs := Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(USD, NZD),
		NewPair(LTC, USDT),
	}

	for b.Loop() {
		_ = pairs.GetCrypto()
	}
}

func BenchmarkPairsString(b *testing.B) {
	pairs := Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(USD, NZD),
		NewPair(LTC, USDT),
		NewPair(LTC, DAI),
		NewPair(USDT, XRP),
		NewPair(DAI, XRP),
	}

	for b.Loop() {
		_ = pairs.Strings()
	}
}

func BenchmarkPairsJoin(b *testing.B) {
	pairs := Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(USD, NZD),
		NewPair(LTC, USDT),
		NewPair(LTC, DAI),
		NewPair(USDT, XRP),
		NewPair(DAI, XRP),
	}

	for b.Loop() {
		_ = pairs.Join()
	}
}

func BenchmarkPairsFormat(b *testing.B) {
	pairs := Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(USD, NZD),
		NewPair(LTC, USDT),
		NewPair(LTC, DAI),
		NewPair(USDT, XRP),
		NewPair(DAI, XRP),
	}

	formatting := PairFormat{Delimiter: "/", Uppercase: false}

	for b.Loop() {
		_ = pairs.Format(formatting)
	}
}

func BenchmarkRemovePairsByFilter(b *testing.B) {
	pairs := Pairs{
		NewBTCUSD(),
		NewPair(LTC, USD),
		NewPair(USD, NZD),
		NewPair(LTC, USDT),
		NewPair(LTC, DAI),
		NewPair(USDT, XRP),
		NewPair(DAI, XRP),
	}

	for b.Loop() {
		_ = pairs.RemovePairsByFilter(USD)
	}
}

func BenchmarkFindDifferences(b *testing.B) {
	original, err := NewPairsFromStrings([]string{"ETH-USD", "LTC-USD", "ETH-USD"})
	require.NoError(b, err)

	compare, err := NewPairsFromStrings([]string{"ETH-123", "LTC-123", "MEOW-123"})
	require.NoError(b, err)

	for b.Loop() {
		_, err = original.FindDifferences(compare, EMPTYFORMAT)
		require.NoError(b, err)
	}
}
