package orderbook

import (
	"testing"

	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

func BenchmarkLevelsCalculateExecution(b *testing.B) {
	levels := Levels{
		{Price: 100, Amount: 2},
		{Price: 110, Amount: 3},
		{Price: 120, Amount: 5},
	}
	amount := decimal.NewFromInt(4)
	multiplier := decimal.MustFromFloat(0.5)
	b.ReportAllocs()
	for b.Loop() {
		_, _ = levels.CalculateExecution(amount, multiplier)
	}
}
