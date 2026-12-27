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

func BenchmarkInfoDisabled(b *testing.B) {
	sl, cleanup := benchmarkLoggerState(false, Levels{Info: true}, nil, io.Discard)
	b.Cleanup(cleanup)
	b.ReportAllocs()
	b.ResetTimer()
	for b.Loop() {
		Infoln(sl, "Hello this is an info benchmark")
	}
}

// BenchmarkFormattedDisabled measures level-disabled formatted logging while
// global logging remains enabled.
func BenchmarkFormattedDisabled(b *testing.B) {
	for _, tc := range []struct {
		name string
		logf func(*SubLogger, string, ...any)
	}{
		{name: "Infof", logf: Infof},
		{name: "Debugf", logf: Debugf},
		{name: "Warnf", logf: Warnf},
		{name: "Errorf", logf: Errorf},
	} {
		b.Run(tc.name, func(b *testing.B) {
			sl, cleanup := benchmarkLoggerState(true, Levels{}, nil, io.Discard)
			b.Cleanup(cleanup)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				tc.logf(sl, "formatted %s", "message")
			}
		})
	}
}

// BenchmarkCustomLogHookBypass measures logging when a custom hook handles the
// event and bypasses the internal logging system.
func BenchmarkCustomLogHookBypass(b *testing.B) {
	for _, tc := range []struct {
		name string
		log  func(*SubLogger)
	}{
		{name: "Infoln", log: func(sl *SubLogger) { Infoln(sl, "message") }},
		{name: "Infof", log: func(sl *SubLogger) { Infof(sl, "formatted %s", "message") }},
	} {
		b.Run(tc.name, func(b *testing.B) {
			sl, cleanup := benchmarkLoggerState(true, Levels{Info: true}, func(_, _ string, _ ...any) bool {
				return true
			}, io.Discard)
			b.Cleanup(cleanup)
			b.ReportAllocs()
			b.ResetTimer()
			for b.Loop() {
				tc.log(sl)
			}
		})
	}
}

// BenchmarkCustomLogHookFallthrough measures formatted logging when a custom
// hook observes the event and the internal logger still handles it.
func BenchmarkCustomLogHookFallthrough(b *testing.B) {
	w := make(benchmarkWriter, 1)
	deadline := time.NewTimer(time.Minute)
	defer deadline.Stop()
	sl, cleanup := benchmarkLoggerState(true, Levels{Info: true}, func(_, _ string, _ ...any) bool {
		return false
	}, w)
	b.Cleanup(cleanup)
	for b.Loop() {
		Infof(sl, "formatted %s %d", "message", 1)
		if !w.wait(deadline) {
			b.Fatal("the worker must write each staged event")
		}
	}
}

func BenchmarkInfof(b *testing.B) {
	w := make(benchmarkWriter, 1)
	deadline := time.NewTimer(time.Minute)
	defer deadline.Stop()
	sl, cleanup := benchmarkLoggerState(true, Levels{Info: true}, nil, w)
	b.Cleanup(cleanup)
	// Starts at 256: the runtime boxes 0 to 255 without allocating, which left allocs/op varying with b.N
	n := 256
	for b.Loop() {
		Infof(sl, "Hello this is an infof benchmark %v %v %v\n", n, 1, 2)
		if !w.wait(deadline) {
			b.Fatal("the worker must write each staged event")
		}
		n++
	}
}

func BenchmarkInfoln(b *testing.B) {
	w := make(benchmarkWriter, 1)
	deadline := time.NewTimer(time.Minute)
	defer deadline.Stop()
	sl, cleanup := benchmarkLoggerState(true, Levels{Info: true}, nil, w)
	b.Cleanup(cleanup)
	for b.Loop() {
		Infoln(sl, "Hello this is an infoln benchmark")
		if !w.wait(deadline) {
			b.Fatal("the worker must write each staged event")
		}
	}
}
