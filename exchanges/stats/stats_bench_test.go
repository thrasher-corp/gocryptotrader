package stats

import (
	"strconv"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
)

func BenchmarkAdd(b *testing.B) {
	b.Cleanup(func() {
		items = nil
		clear(itemIndex)
	})
	pairs := make(currency.Pairs, 1000)
	for i := range pairs {
		pairs[i] = currency.NewPair(currency.NewCode("BENCH"+strconv.Itoa(i)), currency.USDT)
		require.NoError(b, Add(testExchange, pairs[i], asset.Spot, 1, 1), "Add must not error")
	}
	b.ReportAllocs()
	for i := 0; b.Loop(); i++ {
		if err := Add(testExchange, pairs[i%len(pairs)], asset.Spot, 2, 2); err != nil {
			b.Fatal(err)
		}
	}
}
