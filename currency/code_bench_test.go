package currency

import "testing"

func BenchmarkNewCode(b *testing.B) {
	b.ReportAllocs()
	for b.Loop() {
		_ = NewCode("someCode")
	}
}
