package orderbook

import (
	"strconv"
	"testing"

	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
)

// BenchmarkSummary summarises a depth of 1,000 levels a side, as the engine does for each websocket orderbook update
func BenchmarkSummary(b *testing.B) {
	bids := make(Levels, 1000)
	asks := make(Levels, 1000)
	for i := range 1000 {
		bids[i] = Level{Price: 50000 - float64(i), Amount: 1}
		asks[i] = Level{Price: 50001 + float64(i), Amount: 1}
	}
	d := NewDepth(id)
	d.options = options{exchange: "Binance", pair: currency.NewBTCUSDT(), asset: asset.Spot}
	d.bidLevels.load(bids)
	d.askLevels.load(asks)
	for _, includeTotals := range []bool{false, true} {
		b.Run("includeTotals="+strconv.FormatBool(includeTotals), func(b *testing.B) {
			for b.Loop() {
				if _, err := d.Summary(includeTotals); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
