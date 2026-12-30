package websocket

import (
	"bytes"
	"compress/gzip"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func BenchmarkParseBinaryResponse(b *testing.B) {
	b.Run("gzip", func(b *testing.B) {
		payload := []byte(`{"ch":"market.btcusdt.depth.step0","ts":1700000000000,"tick":{"bids":[` + strings.Repeat(`[50000.12,1.2345],`, 64) + `[49900.0,0.5]]}}`)
		var compressed bytes.Buffer
		gw := gzip.NewWriter(&compressed)
		_, err := gw.Write(payload)
		require.NoError(b, err, "gzip Write must not error")
		require.NoError(b, gw.Close(), "gzip Close must not error")
		frame := compressed.Bytes()
		b.ReportAllocs()
		for b.Loop() {
			if _, err := parseBinaryResponse(frame); err != nil {
				b.Fatal(err)
			}
		}
	})
}

func BenchmarkReadAll(b *testing.B) {
	message := bytes.Repeat([]byte("x"), 4096)
	r := bytes.NewReader(nil)
	b.ReportAllocs()
	for b.Loop() {
		r.Reset(message)
		if got, err := readAll(r); err != nil || len(got) != len(message) {
			b.Fatal("readAll must return the whole message", err)
		}
	}
}
