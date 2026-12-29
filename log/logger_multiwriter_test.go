package log

import (
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestLoggerWorker(t *testing.T) {
	t.Parallel()

	logFile := filepath.Join(tempDir, "worker.txt")
	require.NoError(t, os.WriteFile(logFile, make([]byte, megabyte), 0o600), "WriteFile must not error")
	r := &Rotate{FileName: "worker.txt", Rotate: new(true), MaxSize: 1}

	mu.Lock() // CloseLogger holds mu until the worker has written every queued line
	defer mu.Unlock()
	done := make(chan struct{}, 1)
	jobsChannel <- &job{Writers: []io.Writer{r}, fn: func() string { return "last line" }}
	jobsChannel <- &job{Passback: done}
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		require.Fail(t, "loggerWorker must rotate a full log file while mu is held")
	}

	require.NoError(t, r.Close(), "Close must not error")
	contents, err := os.ReadFile(logFile)
	require.NoError(t, err, "ReadFile must not error")
	assert.Equal(t, "last line\n", string(contents), "loggerWorker should write the line to a new log file")
}
