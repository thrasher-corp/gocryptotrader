package currency

import "testing"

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
