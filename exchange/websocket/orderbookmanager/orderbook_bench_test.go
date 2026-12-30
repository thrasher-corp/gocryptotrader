package orderbookmanager

import (
	"math/rand/v2"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/stream"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
)

// BenchmarkLoadSnapshotExistingDepth guards the shared-lock fast path against accidental serialisation.
func BenchmarkLoadSnapshotExistingDepth(b *testing.B) {
	relay := stream.NewRelay(1)
	pair := currency.NewBTCUSD()
	book := &orderbook.Book{
		Exchange:    "BenchmarkLoadSnapshotExistingDepth",
		Pair:        pair,
		Asset:       asset.Spot,
		LastUpdated: time.Unix(1, 0),
	}
	ob := &Orderbook{
		exchangeName: book.Exchange,
		ob:           make(map[key.PairAsset]*orderbook.Depth),
		dataHandler:  relay,
	}
	if err := ob.LoadSnapshot(b.Context(), book); err != nil {
		b.Fatal(err)
	}
	if !relayed(relay, 1) {
		b.Fatal("LoadSnapshot must relay the book")
	}

	b.ReportAllocs()
	for b.Loop() {
		if err := ob.LoadSnapshot(b.Context(), book); err != nil {
			b.Fatal(err)
		}
		if !relayed(relay, 1) {
			b.Fatal("LoadSnapshot must relay the book")
		}
	}
}

// BenchmarkUpdatePerformance benchmarks applying orderbook updates directly.
func BenchmarkUpdatePerformance(b *testing.B) {
	cp, err := getExclusivePair()
	require.NoError(b, err, "getExclusivePair must not error")

	obl, asks, bids, err := createSnapshot(b.Context(), cp)
	require.NoError(b, err, "createSnapshot must not error")
	// A relay of its own, as createSnapshot's reader drains the original
	obl.dataHandler = stream.NewRelay(1)

	update := &orderbook.Update{
		Bids:       bids,
		Asks:       asks,
		Pair:       cp,
		UpdateTime: time.Now(),
		Asset:      asset.Spot,
	}

	for b.Loop() {
		randomIndex := rand.IntN(4) //nolint:gosec // no need to import crypto/rand for testing
		update.Asks = itemArray[randomIndex]
		update.Bids = itemArray[randomIndex]
		require.NoError(b, obl.Update(b.Context(), update), "Update must not error")
		if !relayed(obl.dataHandler, 1) {
			b.Fatal("Update must relay the book")
		}
	}
}
