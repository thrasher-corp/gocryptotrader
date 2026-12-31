package types

import "testing"

// BenchmarkNumberUnmarshalJSON provides a barebones benchmark of Unmarshaling a string value
func BenchmarkNumberUnmarshalJSON(b *testing.B) {
	var n Number
	for b.Loop() {
		_ = n.UnmarshalJSON([]byte(`"0.04200074"`))
	}
}

// BenchmarkNumberMarshalJSON provides a barebones benchmark of Marshaling a string value
func BenchmarkNumberMarshalJSON(b *testing.B) {
	for b.Loop() {
		_, _ = Number(1337.1337).MarshalJSON()
	}
}
