// Package logtest captures the process-wide logger's lines for tests
package logtest

import (
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/log"
)

// Line is a line captured from the process-wide logger
type Line struct {
	Header    string
	SubLogger string
	Message   string
}

// Capture sends the process-wide logger's lines to the returned function until the test ends, when logging is
// disabled again. The logger is process-wide, so a test calling Capture cannot run in parallel, and only one capture
// can be active at a time. Goroutines that other tests leave running can still log, so Capture keeps a line only if a
// frame on the logging goroutine has the same name as Capture's immediate caller, or that name followed by a dot or
// "-range" and no slash, the forms Go usually gives the names of the function literals and range-over-func loop bodies
// declared in a function. A subtest written as such a literal can then count as the caller, which is the loop body
// when Capture is called in a range-over-func loop. Other goroutines' lines are dropped, including those of goroutines
// that the code under test starts, unless such a frame is on their stack when they log
func Capture(tb testing.TB) func() []Line {
	tb.Helper()
	pcs := make([]uintptr, 1)
	caller, _ := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)]).Next()
	require.NotEmpty(tb, caller.Function, "Capture must find its caller")
	var mu sync.Mutex
	var logged []Line
	require.NoError(tb, log.SetGlobalLogConfig(log.GenDefaultSettings()), "SetGlobalLogConfig must not error")
	require.NoError(tb, log.SetupGlobalLogger(tb.Name(), false), "SetupGlobalLogger must not error")
	log.SetCustomLogHook(func(header, subLogger string, a ...any) bool {
		if !running(caller.Function) {
			return true
		}
		mu.Lock()
		logged = append(logged, Line{Header: header, SubLogger: subLogger, Message: fmt.Sprint(a...)})
		mu.Unlock()
		return true
	})
	tb.Cleanup(func() {
		log.SetCustomLogHook(nil)
		assert.NoError(tb, log.SetGlobalLogConfig(&log.Config{}), "SetGlobalLogConfig should not error")
	})
	return func() []Line {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(logged)
	}
}

// running reports whether a frame of one of running's callers on the current goroutine belongs to the named function
func running(function string) bool {
	pcs := make([]uintptr, 64)
	n := runtime.Callers(2, pcs)
	for n == len(pcs) {
		pcs = make([]uintptr, 2*len(pcs))
		n = runtime.Callers(2, pcs)
	}
	frames := runtime.CallersFrames(pcs[:n])
	for {
		frame, more := frames.Next()
		if belongsTo(frame.Function, function) {
			return true
		}
		if !more {
			return false
		}
	}
}

// belongsTo reports whether a frame named name has the given function's name, or that name followed by a dot or
// "-range" and no slash, so that a subtest written as a function literal in the function, which t.Run runs on a
// goroutine of its own, can count as that function, while a frame whose name continues the function's name into a
// package path does not
func belongsTo(name, function string) bool {
	rest, found := strings.CutPrefix(name, function)
	return found && !strings.Contains(rest, "/") && (rest == "" || rest[0] == '.' || strings.HasPrefix(rest, "-range"))
}
