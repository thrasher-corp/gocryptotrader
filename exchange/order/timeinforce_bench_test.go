package order

import "testing"

func BenchmarkStringToTimeInForce(b *testing.B) {
	for b.Loop() {
		for k := range timeInForceStringToValueMap {
			_, _ = StringToTimeInForce(k)
		}
	}
}
