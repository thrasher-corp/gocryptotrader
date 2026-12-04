package websocket

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

type DummyConnection struct {
	Connection
	ch chan []byte
	u  string
}

func (d *DummyConnection) ReadMessage() Response {
	return Response{Raw: <-d.ch}
}

func (d *DummyConnection) GetURL() string {
	if d.u != "" {
		return d.u
	}
	return "ws://test"
}

type readerReporter struct {
	startedAt time.Time
	reports   int
	closed    bool
}

func (r *readerReporter) New(Connection) ProcessReporter {
	return r
}

func (r *readerReporter) Report(startedAt time.Time, _ error) {
	r.startedAt = startedAt
	r.reports++
}

func (r *readerReporter) Close() { r.closed = true }

func TestReader(t *testing.T) {
	t.Parallel()
	t.Run("reports only handled messages and closes reporter", func(t *testing.T) {
		t.Parallel()
		manager := new(Manager)
		reporter := new(readerReporter)
		manager.SetProcessReportManager(reporter)
		conn := &DummyConnection{ch: make(chan []byte, 2)}
		conn.ch <- []byte("test")
		close(conn.ch)
		manager.Wg.Add(1)
		manager.Reader(t.Context(), conn, func(_ context.Context, _ Connection, message []byte) error {
			assert.Equal(t, "test", string(message), "the handler should receive the message")
			assert.Zero(t, reporter.reports, "the reporter should record the message after the handler")
			return nil
		})
		assert.Equal(t, 1, reporter.reports, "the reporter should record exactly one message")
		assert.False(t, reporter.startedAt.IsZero(), "the report should carry the start time")
		assert.True(t, reporter.closed, "the reporter should close when the connection ends")
	})
}

type benchmarkReaderConnection struct {
	Connection
	remaining int
	message   []byte
}

func (c *benchmarkReaderConnection) ReadMessage() Response {
	if c.remaining == 0 {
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
				manager.SetProcessReportManager(reporter)
			}
			conn := &benchmarkReaderConnection{remaining: b.N, message: []byte("message")}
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

func TestDefaultProcessReporterManagerConnectionIDs(t *testing.T) {
	t.Parallel()

	reporterManager := &defaultProcessReporterManager{period: time.Millisecond * 10}
	first := reporterManager.New(&DummyConnection{u: "ws://same"})
	second := reporterManager.New(&DummyConnection{u: "ws://same"})
	third := reporterManager.New(&DummyConnection{u: "ws://other"})

	firstReporter, ok := first.(*defaultProcessReporter)
	require.True(t, ok, "first reporter type assertion failed")
	secondReporter, ok := second.(*defaultProcessReporter)
	require.True(t, ok, "second reporter type assertion failed")
	thirdReporter, ok := third.(*defaultProcessReporter)
	require.True(t, ok, "third reporter type assertion failed")
	require.Equal(t, int64(1), firstReporter.connectionID, "unexpected first reporter connection id")
	require.Equal(t, int64(2), secondReporter.connectionID, "unexpected second reporter connection id")
	require.Equal(t, int64(3), thirdReporter.connectionID, "unexpected third reporter connection id")

	first.Close()
	second.Close()
	third.Close()
}

func TestOperationsPerSecond(t *testing.T) {
	t.Parallel()

	start := time.Unix(0, 0)
	assert.InDelta(t, 100, operationsPerSecond(3000, start, start.Add(30*time.Second)), 0.0001, "partial-window rate should use elapsed time")
	assert.Zero(t, operationsPerSecond(3000, start, start), "zero-length window should return zero")
}
