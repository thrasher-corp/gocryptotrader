package math

import (
	"testing"

	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

func BenchmarkPercentageDifference(b *testing.B) {
	for b.Loop() {
		PercentageDifference(1.469, 1.471)
	}
}

func BenchmarkDecimalPercentageDifference(b *testing.B) {
	d1, d2 := decimal.MustFromFloat(1.469), decimal.MustFromFloat(1.471)
	for b.Loop() {
		PercentageDifferenceDecimal(d1, d2)
	}
}

func BenchmarkCompareSignedPercentageDifferenceDecimal(b *testing.B) {
	x := decimal.MustFromFloat(1.471)
	y := decimal.MustFromFloat(1.469)
	target := decimal.MustFromFloat(0.1)
	b.ReportAllocs()
	for b.Loop() {
		CompareSignedPercentageDifferenceDecimal(x, y, target)
	}
}

func BenchmarkCompareSignedPercentageDifferenceDecimalPrecisionFallback(b *testing.B) {
	x := decimal.MustFromString("1.0000000000000000001")
	y := decimal.NewFromInt(1)
	target := decimal.MustFromString("0.00000000000000001")
	b.ReportAllocs()
	for b.Loop() {
		CompareSignedPercentageDifferenceDecimal(x, y, target)
	}
}
