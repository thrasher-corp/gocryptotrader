package types

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// BenchmarkPreciseNumberUnmarshalJSON measures the cost of UnmarshalJSON for
// a typical exchange string value.
func BenchmarkPreciseNumberUnmarshalJSON(b *testing.B) {
	var p PreciseNumber
	for b.Loop() {
		if err := p.UnmarshalJSON([]byte(`"0.04200074"`)); err != nil {
			require.NoError(b, err, "UnmarshalJSON must not error")
		}
	}
}

// BenchmarkPreciseNumberDecimal measures the cost of Decimal().
func BenchmarkPreciseNumberDecimal(b *testing.B) {
	p, err := NewPreciseNumberFromString("0.04200074")
	require.NoError(b, err, "NewPreciseNumberFromString must not error")
	for b.Loop() {
		if !p.Decimal().IsPositive() {
			b.Fatal("unexpected non-positive decimal")
		}
	}
}
