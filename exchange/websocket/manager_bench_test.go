package websocket

import (
	"context"
	"testing"
)

type benchmarkReaderConnection struct {
	Connection
	remaining int
	message   []byte
	tb        testing.TB
	eof       bool
}

func (c *benchmarkReaderConnection) ReadMessage() Response {
	if c.remaining == 0 {
		if c.eof {
			c.tb.Fatal("Reader must stop reading after EOF")
		}
		c.eof = true
		return Response{}
	}
	c.remaining--
	return Response{Raw: c.message}
}

type benchmarkReaderReporter struct {
	defaultProcessReporter
}

func (r *benchmarkReaderReporter) New(Connection) ProcessReporter {
	// Keep the default per-message aggregation without starting a wall-clock logging timer.
	return &r.defaultProcessReporter
}

func BenchmarkReader(b *testing.B) {
	for _, tc := range []struct {
		name      string
		reporting bool
	}{
		{name: "reporting=off"},
		{name: "reporting=on", reporting: true},
	} {
		b.Run(tc.name, func(b *testing.B) {
			manager := new(Manager)
			reporter := new(benchmarkReaderReporter)
			if tc.reporting {
				reporter.ch = make(chan struct{})
				manager.SetProcessReporterManager(reporter)
			}
			conn := &benchmarkReaderConnection{remaining: b.N, message: []byte("message"), tb: b}
			ctx := b.Context()
			handler := func(context.Context, Connection, []byte) error { return nil }
			manager.Wg.Add(1)
			b.ReportAllocs()
			b.ResetTimer()
			manager.Reader(ctx, conn, handler)
			b.StopTimer()
			if conn.remaining != 0 {
				b.Fatalf("reader left %d messages unprocessed", conn.remaining)
			}
			if tc.reporting && reporter.operations != int64(b.N) {
				b.Fatalf("reported %d messages, want %d", reporter.operations, b.N)
			}
		})
	}
}
