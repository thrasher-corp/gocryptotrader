package currency

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// BenchmarkNewPairFromString parses a pair of registered codes with each delimiter NewPairFromString has a constant for,
// and with other punctuation
func BenchmarkNewPairFromString(b *testing.B) {
	for _, tc := range []struct {
		name, symbol, delimiter string
	}{
		{name: "dash", symbol: "BTC-USD", delimiter: DashDelimiter},
		{name: "underscore", symbol: "BTC_USD", delimiter: UnderscoreDelimiter},
		{name: "forward slash", symbol: "BTC/USD", delimiter: ForwardSlashDelimiter},
		{name: "colon", symbol: "BTC:USD", delimiter: ColonDelimiter},
		{name: "other punctuation", symbol: "BTC.USD", delimiter: "."},
	} {
		b.Run(tc.name, func(b *testing.B) {
			p, err := NewPairFromString(tc.symbol)
			require.NoError(b, err, "NewPairFromString must not error")
			require.Equal(b, tc.delimiter, p.Delimiter, "NewPairFromString must return the symbol's delimiter")
			for b.Loop() {
				if _, err := NewPairFromString(tc.symbol); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func BenchmarkPairUnmarshalJSON(b *testing.B) {
	data := []byte(`"BTC_USDT"`)
	b.ReportAllocs()
	for b.Loop() {
		var p Pair
		if err := p.UnmarshalJSON(data); err != nil {
			b.Fatal(err)
		}
	}
}
