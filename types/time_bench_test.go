package types

import (
	"testing"
	"time"

	"github.com/thrasher-corp/gocryptotrader/encoding/json"
)

func BenchmarkUnmarshalJSON(b *testing.B) {
	for _, tc := range []struct {
		name  string
		input string
		want  time.Time
	}{
		{"seconds", `"1628736847"`, time.Unix(1628736847, 0)},
		{"padded_width", `"16287368473"`, time.UnixMilli(1628736847300)},
		{"fractional", `"1691122380942.173000"`, time.Unix(0, 1691122380942173000)},
		{"date", `"20200325"`, time.Date(2020, 3, 25, 0, 0, 0, 0, time.UTC)},
	} {
		data := []byte(tc.input)
		b.Run("direct/"+tc.name, func(b *testing.B) {
			b.StopTimer()
			var testTime Time
			if err := testTime.UnmarshalJSON(data); err != nil {
				b.Fatal(err)
			}
			if got := testTime.Time(); !got.Equal(tc.want) {
				b.Fatalf("UnmarshalJSON returned %v, want %v", got, tc.want)
			}
			b.ReportAllocs()
			b.StartTimer()
			for b.Loop() {
				if err := testTime.UnmarshalJSON(data); err != nil {
					b.Fatal(err)
				}
			}
		})
		b.Run("decoder/"+tc.name, func(b *testing.B) {
			b.StopTimer()
			var testTime Time
			if err := json.Unmarshal(data, &testTime); err != nil {
				b.Fatal(err)
			}
			if got := testTime.Time(); !got.Equal(tc.want) {
				b.Fatalf("json.Unmarshal returned %v, want %v", got, tc.want)
			}
			b.ReportAllocs()
			b.StartTimer()
			for b.Loop() {
				if err := json.Unmarshal(data, &testTime); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
