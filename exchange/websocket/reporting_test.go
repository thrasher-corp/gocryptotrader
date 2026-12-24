package websocket

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/log"
)

type DummyConnection struct {
	Connection
	ch  chan []byte
	u   string
	tb  testing.TB
	eof bool
}

func (d *DummyConnection) ReadMessage() Response {
	if d.eof {
		d.tb.Fatal("Reader must stop reading after EOF")
	}
	raw := <-d.ch
	d.eof = raw == nil
	return Response{Raw: raw}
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
	conn      Connection
	durations []time.Duration
	errs      []error
}

func (r *readerReporter) New(conn Connection) ProcessReporter {
	r.conn = conn
	return r
}

func (r *readerReporter) Report(startedAt time.Time, err error) {
	r.startedAt = startedAt
	r.reports++
	r.durations = append(r.durations, time.Since(startedAt))
	r.errs = append(r.errs, err)
}

func (r *readerReporter) Close() { r.closed = true }

func TestReader(t *testing.T) {
	t.Parallel()
	t.Run("reports only handled messages and closes reporter", func(t *testing.T) {
		t.Parallel()
		manager := new(Manager)
		reporter := new(readerReporter)
		manager.SetProcessReporterManager(reporter)
		conn := &DummyConnection{ch: make(chan []byte, 2), tb: t}
		conn.ch <- []byte("test")
		close(conn.ch)
		manager.Wg.Add(1)
		manager.Reader(t.Context(), conn, func(_ context.Context, _ Connection, message []byte) error {
			assert.Equal(t, "test", string(message), "the handler should receive the message")
			assert.Zero(t, reporter.reports, "the reporter should record the message after the handler")
			assert.False(t, reporter.closed, "the reporter should stay open while the connection is read")
			return nil
		})
		assert.Equal(t, 1, reporter.reports, "the reporter should record exactly one message")
		assert.False(t, reporter.startedAt.IsZero(), "the report should carry the start time")
		assert.True(t, reporter.closed, "the reporter should close when the connection ends")
	})

	t.Run("reports each handler's processing time and error", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			// Start between microseconds so truncating the read time inflates the reported duration.
			time.Sleep(123_456_789 * time.Nanosecond)
			manager := NewManager()
			reporter := new(readerReporter)
			manager.SetProcessReporterManager(reporter)
			conn := &DummyConnection{ch: make(chan []byte), tb: t}
			go func() {
				for _, message := range []string{"ok", "bad", "ok"} {
					time.Sleep(time.Second)
					conn.ch <- []byte(message)
				}
				close(conn.ch)
			}()
			errBadMessage := errors.New("bad message")
			manager.Wg.Add(1)
			manager.Reader(t.Context(), conn, func(_ context.Context, _ Connection, message []byte) error {
				time.Sleep(2 * time.Second)
				if string(message) == "bad" {
					return errBadMessage
				}
				return nil
			})
			assert.Same(t, conn, reporter.conn, "the reporter manager should receive the reader's connection")
			assert.Equal(t, []time.Duration{2 * time.Second, 2 * time.Second, 2 * time.Second}, reporter.durations, "each report should time its message from when it was read")
			require.Len(t, reporter.errs, 3, "each handled message must be reported")
			assert.NoError(t, reporter.errs[0], "the first report should carry no error")
			assert.ErrorIs(t, reporter.errs[1], errBadMessage, "the second report should carry the handler's error")
			assert.NoError(t, reporter.errs[2], "a message after a failed one should be handled and reported without an error")
		})
	})

	for _, tc := range []struct {
		name    string
		manager ProcessReporterManager
	}{
		{name: "nil manager"},
		{name: "typed-nil manager returning no reporter", manager: (*noReporterManager)(nil)},
	} {
		t.Run(tc.name+" handles messages without reporting", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				manager := new(Manager)
				manager.SetProcessReporterManager(tc.manager)
				conn := &DummyConnection{ch: make(chan []byte, 2), tb: t}
				conn.ch <- []byte("test")
				conn.ch <- nil
				var handled int
				manager.Wg.Add(1)
				manager.Reader(t.Context(), conn, func(context.Context, Connection, []byte) error {
					handled++
					return nil
				})
				assert.Equal(t, 1, handled, "the handler should receive the message")
			})
		})
	}
}

type noReporterManager struct{}

func (*noReporterManager) New(Connection) ProcessReporter { return nil }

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

func TestDefaultProcessReporterManagerNew(t *testing.T) {
	t.Parallel()

	reporterManager := &defaultProcessReporterManager{period: time.Millisecond * 10}
	first := reporterManager.New(&DummyConnection{u: "ws://same"})
	second := reporterManager.New(&DummyConnection{u: "ws://same"})
	third := reporterManager.New(&DummyConnection{u: "ws://other"})

	firstReporter, ok := first.(*defaultProcessReporter)
	require.True(t, ok, "first reporter must be a *defaultProcessReporter")
	secondReporter, ok := second.(*defaultProcessReporter)
	require.True(t, ok, "second reporter must be a *defaultProcessReporter")
	thirdReporter, ok := third.(*defaultProcessReporter)
	require.True(t, ok, "third reporter must be a *defaultProcessReporter")
	assert.Equal(t, int64(1), firstReporter.connectionID, "first reporter should have connection ID 1")
	assert.Equal(t, int64(2), secondReporter.connectionID, "second reporter should have connection ID 2")
	assert.Equal(t, int64(3), thirdReporter.connectionID, "third reporter should have connection ID 3")

	requireCloseReturns(t, first.Close)
	requireCloseReturns(t, second.Close)
	requireCloseReturns(t, third.Close)
}

// requireCloseReturns runs closeReporter on another goroutine and fails if it has not returned within 5 s on the test's
// clock: a Close that waits for its collector before stopping it would otherwise hang until go test's timeout, even in a
// bubble, where the collector's timer keeps the clock moving
func requireCloseReturns(t *testing.T, closeReporter func()) {
	t.Helper()
	returned := make(chan struct{})
	go func() {
		closeReporter()
		close(returned)
	}()
	select {
	case <-returned:
	case <-time.After(5 * time.Second):
		require.FailNow(t, "Close must return once the collector stops")
	}
}

func TestSetProcessReporterManager(t *testing.T) {
	t.Parallel()

	manager := NewManager()
	first, second := new(readerReporter), new(readerReporter)
	manager.SetProcessReporterManager(first)
	assert.Same(t, first, manager.processReporterManager, "the first reporter manager should be installed")
	manager.SetProcessReporterManager(second)
	assert.Same(t, second, manager.processReporterManager, "the second reporter manager should replace the first")
	manager.SetProcessReporterManager(nil)
	assert.Nil(t, manager.processReporterManager, "nil should clear the reporter manager")
}

func TestNewDefaultProcessReporterManager(t *testing.T) {
	t.Parallel()

	manager, ok := NewDefaultProcessReporterManager().(*defaultProcessReporterManager)
	require.True(t, ok, "the constructor must return a default process reporter manager")
	assert.Equal(t, time.Minute, manager.period, "the default reporting period should be one minute")
	assert.NotSame(t, manager, NewDefaultProcessReporterManager(), "each call should return a distinct manager")
}

func TestDefaultProcessReporter(t *testing.T) {
	t.Parallel()

	t.Run("Report", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var reporter defaultProcessReporter
			now := time.Now()
			reporter.Report(now.Add(-time.Millisecond), nil)
			reporter.Report(now.Add(-5*time.Millisecond), assert.AnError)
			reporter.Report(now.Add(-2*time.Millisecond), nil)
			reporter.Report(now, nil)

			assert.Equal(t, int64(4), reporter.operations, "zero-duration operations should count too")
			assert.Equal(t, int64(1), reporter.errors, "only failed operations should count as errors")
			assert.Equal(t, 8*time.Millisecond, reporter.totalProcessingTime, "total time should include all operations")
			assert.Equal(t, 5*time.Millisecond, reporter.peakProcessingTime, "peak time should retain the longest duration")
		})
	})

	t.Run("Close", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			reporter := &defaultProcessReporter{ch: make(chan struct{})}
			reporter.collector.Go(func() {
				<-reporter.ch
				time.Sleep(time.Second)
			})
			start := time.Now()
			requireCloseReturns(t, reporter.Close)
			assert.Equal(t, time.Second, time.Since(start), "Close should wait for the collector to stop")
		})
	})
}

func TestOperationsPerSecond(t *testing.T) {
	t.Parallel()

	start := time.Unix(0, 0)
	assert.InDelta(t, 100, operationsPerSecond(3000, start, start.Add(30*time.Second)), 0.0001, "partial-window rate should use elapsed time")
	assert.Zero(t, operationsPerSecond(3000, start, start), "zero-length window should return zero")
}

func TestDefaultProcessReporterCollectMetrics(t *testing.T) {
	// Not parallel: the log hook, log config and global logger are process-wide, and cleanup removes the hook and disables logging
	var mu sync.Mutex
	var lines []string
	require.NoError(t, log.SetGlobalLogConfig(log.GenDefaultSettings()), "SetGlobalLogConfig must not error")
	require.NoError(t, log.SetupGlobalLogger(t.Name(), false), "SetupGlobalLogger must not error")
	log.SetCustomLogHook(func(header, subLoggerName string, a ...any) bool {
		if line := fmt.Sprint(a...); strings.Contains(line, "stream.example.test") {
			mu.Lock()
			lines = append(lines, header+" "+subLoggerName+" "+line)
			mu.Unlock()
		}
		return true
	})
	t.Cleanup(func() {
		log.SetCustomLogHook(nil)
		assert.NoError(t, log.SetGlobalLogConfig(&log.Config{}), "SetGlobalLogConfig should not error")
	})

	for _, tc := range []struct {
		name     string
		report   func(ProcessReporter)
		expected []string
	}{
		{
			name: "logs each window with operations and starts the next afresh",
			report: func(r ProcessReporter) {
				time.Sleep(10 * time.Second)
				r.Report(time.Now().Add(-5*time.Millisecond), assert.AnError)
				r.Report(time.Now().Add(-1500*time.Microsecond), assert.AnError)
				for range 3 {
					r.Report(time.Now().Add(-time.Millisecond), nil)
				}
				// The window from 1m to 2m has no operations
				time.Sleep(105 * time.Second)
				for range 2 {
					r.Report(time.Now().Add(-3*time.Millisecond), nil)
				}
				time.Sleep(time.Minute)
			},
			expected: []string{
				"[DEBUG] WEBSOCKET Connection: stream.example.test:443 #1 Operations/Second: 0.11, Avg Processing/Operation: 1.9ms, Errors: 2 Peak: 5ms",
				"[DEBUG] WEBSOCKET Connection: stream.example.test:443 #1 Operations/Second: 0.03, Avg Processing/Operation: 3ms, Errors: 0 Peak: 3ms",
			},
		},
		{
			name:   "logs nothing for windows without operations",
			report: func(ProcessReporter) { time.Sleep(3 * time.Minute) },
		},
		{
			name: "logs a window with a single operation",
			report: func(r ProcessReporter) {
				time.Sleep(time.Minute)
				r.Report(time.Now().Add(-7*time.Millisecond), assert.AnError)
				time.Sleep(time.Minute)
			},
			expected: []string{"[DEBUG] WEBSOCKET Connection: stream.example.test:443 #1 Operations/Second: 0.02, Avg Processing/Operation: 7ms, Errors: 1 Peak: 7ms"},
		},
		{
			name: "logs a connection that closes before its first period ends",
			report: func(r ProcessReporter) {
				time.Sleep(10 * time.Second)
				for range 3 {
					r.Report(time.Now().Add(-2*time.Millisecond), nil)
				}
				time.Sleep(5 * time.Second)
			},
			expected: []string{"[DEBUG] WEBSOCKET Connection: stream.example.test:443 #1 Operations/Second: 0.20, Avg Processing/Operation: 2ms, Errors: 0 Peak: 2ms"},
		},
		{
			name: "logs the operations since the last period when the reporter closes",
			report: func(r ProcessReporter) {
				time.Sleep(10 * time.Second)
				for range 2 {
					r.Report(time.Now().Add(-3*time.Millisecond), nil)
				}
				time.Sleep(45 * time.Second)
				r.Report(time.Now().Add(-4*time.Millisecond), assert.AnError)
				r.Report(time.Now().Add(-time.Millisecond), nil)
				time.Sleep(10 * time.Second)
			},
			expected: []string{
				"[DEBUG] WEBSOCKET Connection: stream.example.test:443 #1 Operations/Second: 0.04, Avg Processing/Operation: 3ms, Errors: 0 Peak: 3ms",
				"[DEBUG] WEBSOCKET Connection: stream.example.test:443 #1 Operations/Second: 0.10, Avg Processing/Operation: 2.5ms, Errors: 1 Peak: 4ms",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			mu.Lock()
			lines = nil
			mu.Unlock()
			synctest.Test(t, func(t *testing.T) {
				// The bubble starts on a minute boundary, so starting 15 seconds in makes the first window shorter than the period
				time.Sleep(15 * time.Second)
				reporter := (&defaultProcessReporterManager{period: time.Minute}).New(&DummyConnection{u: "wss://stream.example.test:443/path/segment?query=value"})
				tc.report(reporter)
				var logged []string
				requireCloseReturns(t, func() {
					reporter.Close()
					mu.Lock()
					logged = slices.Clone(lines)
					mu.Unlock()
				})
				assert.Equal(t, tc.expected, logged, "collectMetrics should log each window's rate, average, errors and peak against the connection's host by the time Close returns")
			})
		})
	}
}
