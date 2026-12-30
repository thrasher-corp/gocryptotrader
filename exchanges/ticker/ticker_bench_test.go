package ticker

import (
	"strconv"
	"testing"
	"time"
	"uuid"

	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/dispatch"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
)

// BenchmarkProcessBatch updates 50 tickers of one exchange in a batch, as a websocket message carrying many tickers does
func BenchmarkProcessBatch(b *testing.B) {
	// A service of its own keeps the batch's tickers out of the package's service, and its dispatcher, which is not
	// running, publishes nothing, so that subscribers earlier tests leave on the package's dispatcher can neither fill its
	// job queue nor allocate in its workers while the batch is measured
	saved := service
	service = &Service{
		Tickers:  make(map[key.ExchangeAssetPair]*Ticker),
		Exchange: make(map[string]uuid.UUID),
		mux:      dispatch.GetNewMux(dispatch.NewDispatcher()),
	}
	b.Cleanup(func() { service = saved })
	var codes currency.BaseCodes // Keeps the batch's currencies out of the shared currency storage
	batch := make([]Price, 50)
	for i := range batch {
		batch[i] = Price{
			ExchangeName: "BenchmarkProcessBatch",
			Pair:         currency.NewPair(codes.Register("PB"+strconv.Itoa(i), currency.Unset), currency.USDT),
			AssetType:    asset.Spot,
			Bid:          1,
			Ask:          2,
			Last:         1.5,
			LastUpdated:  time.Unix(1, 0),
		}
	}
	processed, err := ProcessBatch(batch)
	require.NoError(b, err, "ProcessBatch must store the batch's tickers")
	require.Len(b, processed, len(batch), "ProcessBatch must process every ticker in the batch")
	for b.Loop() {
		if _, err := ProcessBatch(batch); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkProcessTicker(b *testing.B) {
	s := &Service{
		Tickers:  make(map[key.ExchangeAssetPair]*Ticker),
		Exchange: make(map[string]uuid.UUID),
		mux:      dispatch.GetNewMux(dispatch.NewDispatcher()),
	}
	p := &Price{
		ExchangeName: "Binance",
		Pair:         currency.NewBTCUSDT(),
		AssetType:    asset.Spot,
		Bid:          50000,
		Ask:          50001,
		Last:         50000.5,
		LastUpdated:  time.Unix(1, 0),
	}
	require.NoError(b, s.update(p), "update must create a ticker")
	b.ReportAllocs()
	for b.Loop() {
		if err := validateTicker(p); err != nil {
			b.Fatal(err)
		}
		if err := s.update(p); err != nil {
			b.Fatal(err)
		}
	}
}
