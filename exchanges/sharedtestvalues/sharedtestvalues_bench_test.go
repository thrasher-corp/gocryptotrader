package sharedtestvalues

import "testing"

// BenchmarkNewTestWebsocket guards against the manager allocating a default DataHandler that NewTestWebsocket discards,
// which every test exchange set up through testexch.Setup pays for
func BenchmarkNewTestWebsocket(b *testing.B) {
	for b.Loop() {
		_ = NewTestWebsocket()
	}
}
