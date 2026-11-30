package path

import (
	"fmt"
	"runtime"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

const recordFailuresTimeout = 10 * time.Second

// FailureRecorder is a testing.TB that records the failures reported through it instead of failing its test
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

// FailNow ends the calling goroutine, as testing.T's FailNow does, without failing the embedded test
func (r *FailureRecorder) FailNow() {
	runtime.Goexit()
}

// RecordFailures runs fn on its own goroutine, which a FailNow through it ends, and returns the failures fn reported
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
