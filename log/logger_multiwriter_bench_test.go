package log

import (
	"io"
	"testing"
	"time"
)

// BenchmarkNewLogEvent waits for each event to be written, so the jobs channel never fills and warns
// into the benchmark output
func BenchmarkNewLogEvent(b *testing.B) {
	w := make(benchmarkWriter, 1)
	deadline := time.NewTimer(time.Minute)
	defer deadline.Stop()
	mw := &multiWriterHolder{writers: []io.Writer{w}}
	for b.Loop() {
		mw.StageLogEvent(func() string { return "somedata" }, "header", "sublog", "||", time.RFC3339, "", "", true, false, false, nil)
		if !w.wait(deadline) {
			b.Fatal("the worker must write each staged event")
		}
	}
}
