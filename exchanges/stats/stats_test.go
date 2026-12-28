package stats

import (
	"cmp"
	"strconv"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
)

const (
	testExchange = "Okx"
)

// TestAdd is not parallel, as its cases share the package's items
func TestAdd(t *testing.T) {
	items = items[:0]
	clear(itemIndex)
	p, err := currency.NewPairFromStrings("BTC", "USD")
	if err != nil {
		t.Fatal(err)
	}
	err = Add(testExchange, p, asset.Spot, 1200, 42)
	if err != nil {
		t.Fatal(err)
	}

	if len(items) < 1 {
		t.Error("stats Add did not add exchange info.")
	}

	err = Add("", p, asset.Empty, 0, 0)
	if err == nil {
		t.Fatal("error cannot be nil")
	}

	if len(items) != 1 {
		t.Error("stats Add did not add exchange info.")
	}

	p.Base = currency.XBT
	err = Add(testExchange, p, asset.Spot, 1201, 43)
	if err != nil {
		t.Fatal(err)
	}

	if items[1].Pair.String() != "XBTUSD" {
		t.Fatal("stats Add did not add exchange info.")
	}
	assert.Equal(t, 1201.0, items[0].Price, "Add should update the BTC item with an XBT pair's price")

	p, err = currency.NewPairFromStrings("ETH", "USDT")
	if err != nil {
		t.Fatal(err)
	}

	err = Add(testExchange, p, asset.Spot, 300, 1000)
	if err != nil {
		t.Fatal(err)
	}

	if items[2].Pair.String() != "ETHUSD" {
		t.Fatal("stats Add did not add exchange info.")
	}

	t.Run("a pair either way around is one item", func(t *testing.T) {
		held := len(items)
		require.NoError(t, Add(testExchange, currency.NewPair(currency.USD, currency.BTC), asset.Spot, 1202, 44), "Add must not error")
		require.Len(t, items, held, "Add must update the item held")
		assert.Equal(t, Item{Exchange: testExchange, Pair: currency.NewBTCUSD(), AssetType: asset.Spot, Price: 1202, Volume: 44}, items[0], "Add should update the item's price and volume alone")
	})

	t.Run("another asset or exchange is another item", func(t *testing.T) {
		held, first := len(items), items[0]
		for range 2 {
			require.NoError(t, Add(testExchange, currency.NewBTCUSD(), asset.Margin, 1, 1), "Add must not error")
			require.NoError(t, Add("another", currency.NewBTCUSD(), asset.Margin, 1, 1), "Add must not error")
		}
		require.Len(t, items, held+2, "Add must add one item for each")
		assert.Equal(t, first, items[0], "Add should leave the first item as it was")
	})
}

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

func TestAppend(t *testing.T) {
	p, err := currency.NewPairFromStrings("BTC", "USD")
	if err != nil {
		t.Fatal(err)
	}
	Append("sillyexchange", p, asset.Spot, 1234, 45)
	if len(items) < 2 {
		t.Error("stats AppendResults did not add exchange values.")
	}

	Append("sillyexchange", p, asset.Spot, 1234, 45)
	if len(items) == 3 {
		t.Error("stats AppendResults added exchange values")
	}
}

func TestAlreadyExists(t *testing.T) {
	p, err := currency.NewPairFromStrings("BTC", "USD")
	if err != nil {
		t.Fatal(err)
	}
	if !AlreadyExists(testExchange, p, asset.Spot, 1200, 42) {
		t.Error("stats AlreadyExists exchange does not exist.")
	}
	p.Base = currency.NewCode("dii")
	if AlreadyExists("bla", p, asset.Spot, 1234, 123) {
		t.Error("stats AlreadyExists found incorrect exchange.")
	}
}

func TestSortExchangesByVolume(t *testing.T) {
	p, err := currency.NewPairFromStrings("BTC", "USD")
	if err != nil {
		t.Fatal(err)
	}
	topVolume := SortExchangesByVolume(p, asset.Spot, true)
	if topVolume[0].Exchange != "sillyexchange" {
		t.Error("stats SortExchangesByVolume incorrectly sorted values.")
	}

	topVolume = SortExchangesByVolume(p, asset.Spot, false)
	if topVolume[0].Exchange != testExchange {
		t.Error("stats SortExchangesByVolume incorrectly sorted values.")
	}
}

func TestSortExchangesByPrice(t *testing.T) {
	p, err := currency.NewPairFromStrings("BTC", "USD")
	if err != nil {
		t.Fatal(err)
	}
	topPrice := SortExchangesByPrice(p, asset.Spot, true)
	if topPrice[0].Exchange != "sillyexchange" {
		t.Error("stats SortExchangesByPrice incorrectly sorted values.")
	}

	topPrice = SortExchangesByPrice(p, asset.Spot, false)
	if topPrice[0].Exchange != testExchange {
		t.Error("stats SortExchangesByPrice incorrectly sorted values.")
	}
}

func TestSortItems(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		reverse bool
		want    []float64
	}{
		{
			name: "ascending",
			want: []float64{1, 2, 2, 3},
		},
		{
			name:    "descending",
			reverse: true,
			want:    []float64{3, 2, 2, 1},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			items := []Item{
				{Price: 2},
				{Price: 3},
				{Price: 1},
				{Price: 2},
			}
			sortItems(items, tc.reverse, func(a, b Item) int { return cmp.Compare(a.Price, b.Price) })

			got := make([]float64, len(items))
			for i := range items {
				got[i] = items[i].Price
			}
			assert.Equal(t, tc.want, got, "sortItems should order the prices")
		})
	}

	assert.NotPanics(t, func() { sortItems(nil, true, func(a, b Item) int { return cmp.Compare(a.Price, b.Price) }) },
		"sortItems should accept a nil slice")
}
