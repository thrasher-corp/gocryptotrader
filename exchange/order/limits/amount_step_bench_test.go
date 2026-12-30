package limits

import (
	"testing"

	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

func BenchmarkAmountStepCommonBaseIncrement(b *testing.B) {
	first := AmountStep{Increment: decimal.MustFromString("0.2"), ContractMultiplier: decimal.NewFromInt(1)}
	second := AmountStep{Increment: decimal.MustFromString("0.03"), ContractMultiplier: decimal.NewFromInt(1)}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := first.CommonBaseIncrement(second); err != nil {
			b.Fatal(err)
		}
	}
}
