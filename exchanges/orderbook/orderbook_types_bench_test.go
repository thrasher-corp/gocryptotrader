package orderbook

import (
	"strings"
	"testing"
)

func BenchmarkLevelsFormatDecode(b *testing.B) {
	data := []byte("[" + strings.Repeat(`["95000.5","0.2513","3"],`, 19) + `["95000.5","0.2513","3"]]`)
	b.ReportAllocs()
	for b.Loop() {
		if levels, ok := levelArrays.Decode(data, 3); !ok || len(levels) != 20 {
			b.Fatal("Decode must return every level")
		}
	}
}
