package path

import (
	"fmt"
	"os"
	"runtime"
	"runtime/pprof"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const recordFailuresTimeout = 10 * time.Second

// FailureRecorder is a testing.TB whose Errorf records failures instead of failing its test. Unlike testing.T's, its
// Errorf is not safe for concurrent use.
type FailureRecorder struct {
	testing.TB
	Failures []string
	// OnFailure runs after each recorded failure when set
	OnFailure func()
}

// Errorf records a failure instead of failing the embedded test
func (r *FailureRecorder) Errorf(format string, args ...any) {
	r.Failures = append(r.Failures, fmt.Sprintf(format, args...))
	if r.OnFailure != nil {
		r.OnFailure()
	}
}

// FailNow ends the calling goroutine without failing the embedded test. Ending a test's goroutine this way can abort
// the test binary, so require through a FailureRecorder belongs on a goroutine that runs no test, such as the one
// RecordFailures starts.
func (r *FailureRecorder) FailNow() {
	runtime.Goexit()
}

// RecordFailures runs fn in a separate goroutine and returns any failure messages from assert or require.
// Inside fn, use assert or require with the supplied testing.TB. Calling tb.Error
// or tb.Fatal directly will fail the parent test.
// Report from one goroutine at a time, as the supplied testing.TB's Errorf is not safe for concurrent use.
func RecordFailures(tb testing.TB, fn func(testing.TB)) []string {
	tb.Helper()
	return recordFailures(tb, fn, recordFailuresTimeout)
}

func recordFailures(tb testing.TB, fn func(testing.TB), timeout time.Duration) []string {
	tb.Helper()
	r := &FailureRecorder{TB: tb}
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn(r)
	}()
	select {
	case <-done:
		return r.Failures
	case <-time.After(timeout):
		require.FailNow(tb, "RecordFailures must see fn return before its deadline")
		return nil
	}
}

// EndWithin ends the test run, printing the goroutines' stacks, if the test has not ended within limit, as go test
// does at its own limit for a package's tests, ten minutes by default. Use it where a test waits for goroutines that
// could get stuck. Call it after t.Parallel, so that waiting for a turn to run does not count, and before registering
// any cleanup it should cover.
func EndWithin(tb testing.TB, limit time.Duration) {
	tb.Helper()
	timer := time.AfterFunc(limit, func() {
		fmt.Fprintf(os.Stderr, "%s did not end within %s\n\n", tb.Name(), limit)
		_ = pprof.Lookup("goroutine").WriteTo(os.Stderr, 2) // The run fails whether or not this is written
		os.Exit(1)
	})
	tb.Cleanup(func() { timer.Stop() })
}
