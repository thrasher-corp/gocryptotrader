package exchange

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/exchanges/binance"
)

func BenchmarkSetup(b *testing.B) {
	b.ReportAllocs()
	// Loaded first, so that the one-off load is not shared out over however many calls the run makes
	_, err := testConfig()
	require.NoError(b, err, "testConfig must not error")
	for b.Loop() {
		require.NoError(b, Setup(new(binance.Exchange)), "Setup must not error")
	}
}
