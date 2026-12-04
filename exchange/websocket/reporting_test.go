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
	messages  []string
	closed    bool
}

func (r *readerReporter) New(Connection) ProcessReporter {
	return r
}

func (r *readerReporter) Report(startedAt time.Time, data []byte, _ error) {
	r.startedAt = startedAt
	r.messages = append(r.messages, string(data))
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
			assert.Empty(t, reporter.messages, "the reporter should record the message after the handler")
			return nil
		})
		assert.Equal(t, []string{"test"}, reporter.messages, "the reporter should record exactly one message")
		assert.False(t, reporter.startedAt.IsZero(), "the report should carry the start time")
		assert.True(t, reporter.closed, "the reporter should close when the connection ends")
	})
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
