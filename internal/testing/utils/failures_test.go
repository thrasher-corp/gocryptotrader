package path

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestFailureRecorder(t *testing.T) {
	t.Parallel()
	var calls int
	r := &FailureRecorder{TB: t, OnFailure: func() { calls++ }}
	assert.Fail(r, "first")
	assert.Fail(r, "second")
	require.Len(t, r.Failures, 2, "Errorf must record each failure")
	assert.Contains(t, r.Failures[0], "first", "Errorf should record failures in order")
	assert.Contains(t, r.Failures[1], "second", "Errorf should record failures in order")
	assert.Equal(t, 2, calls, "Errorf should call OnFailure after each failure")
	assert.False(t, t.Failed(), "Errorf should not fail the embedded test")
}

func TestRecordFailures(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name string
		fn   func(testing.TB)
		exp  []string
	}{
		{name: "no failures", fn: func(testing.TB) {}},
		{name: "assert failures", fn: func(tb testing.TB) {
			tb.Helper()
			assert.Fail(tb, "first")
			assert.Fail(tb, "second")
		}, exp: []string{"first", "second"}},
		{name: "require failure ends fn", fn: func(tb testing.TB) {
			tb.Helper()
			require.FailNow(tb, "stop")
			assert.Fail(tb, "unreached")
		}, exp: []string{"stop"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			failures := RecordFailures(t, tc.fn)
			require.Len(t, failures, len(tc.exp), "RecordFailures must return each failure fn reported")
			for i, exp := range tc.exp {
				assert.Containsf(t, failures[i], exp, "RecordFailures should return failure %d in order", i)
			}
		})
	}

	t.Run("fn past its deadline", func(t *testing.T) {
		t.Parallel()
		release := make(chan struct{})
		t.Cleanup(func() { close(release) })
		failures := RecordFailures(t, func(tb testing.TB) {
			tb.Helper()
			recordFailures(tb, func(testing.TB) { <-release }, time.Millisecond)
		})
		require.Len(t, failures, 1, "recordFailures must report fn missing its deadline once")
		assert.Contains(t, failures[0], "fn return before its deadline", "recordFailures should report the missed deadline")
	})
}
