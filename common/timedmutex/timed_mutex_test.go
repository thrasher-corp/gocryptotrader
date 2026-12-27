package timedmutex

import (
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func BenchmarkTimedMutexTime(b *testing.B) {
	tm := NewTimedMutex(0)
	for b.Loop() {
		tm.LockForDuration()
	}
}

func BenchmarkTimedMutexTimeUnlockNotPrimed(b *testing.B) {
	tm := NewTimedMutex(0)
	for b.Loop() {
		tm.UnlockHold(tm.Hold())
	}
}

func BenchmarkTimedMutexTimeUnlockPrimed(b *testing.B) {
	tm := NewTimedMutex(0)
	tm.LockForDuration()
	for b.Loop() {
		tm.UnlockHold(tm.Hold())
	}
}

func BenchmarkTimedMutexTimeLinearInteraction(b *testing.B) {
	tm := NewTimedMutex(0)
	for b.Loop() {
		tm.LockForDuration()
		tm.UnlockHold(tm.Hold())
	}
}

func TestConsistencyOfPanicFreeUnlock(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(*testing.T) {
		duration := 20 * time.Microsecond
		tm := NewTimedMutex(duration)
		for i := 1; i <= 50; i++ {
			testUnlockTime := time.Duration(i) * time.Microsecond
			tm.LockForDuration()
			// sweeps either side of duration, so both the timer and the call get to unlock
			synctest.Sleep(testUnlockTime)
			tm.UnlockHold(tm.Hold())
		}
	})
}

func TestUnlockAfterTimeout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) { //nolint:thelper,nolintlint // false positive
		tm := NewTimedMutex(time.Nanosecond)
		tm.LockForDuration()
		synctest.Sleep(time.Millisecond)
		assert.False(t, tm.UnlockHold(tm.Hold()), "UnlockHold should report the timeout unlocked the mutex, not the call")
	})
}

// TestUnlockAtSameTimeAsTimeout this test ensures
// that even if the timeout and the command occur at
// the same time, no panics occur. The result of the
// 'who' unlocking this doesn't matter, so long as
// the unlock occurs without this test panicking
func TestUnlockAtSameTimeAsTimeout(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(*testing.T) {
		duration := time.Millisecond
		tm := NewTimedMutex(duration)
		tm.LockForDuration()
		synctest.Sleep(duration)
		tm.UnlockHold(tm.Hold())
	})
}

func TestJustWaitItOut(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(*testing.T) {
		tm := NewTimedMutex(1 * time.Millisecond)
		tm.LockForDuration()
		synctest.Sleep(2 * time.Millisecond)
	})
}

func TestLockForDuration(t *testing.T) {
	t.Parallel()
	tm := NewTimedMutex(time.Minute)
	for range 2 {
		tm.LockForDuration()
		assert.False(t, tm.primary.TryLock(), "LockForDuration should leave the mutex locked")
		require.True(t, tm.UnlockHold(tm.Hold()), "UnlockHold must unlock the mutex")
	}
	tm.duration = time.Nanosecond
	tm.LockForDuration()
	assert.Eventually(t, tm.primary.TryLock, 10*time.Second, time.Millisecond, "LockForDuration should unlock the mutex after its duration, however often it was locked before")
}

func TestHold(t *testing.T) {
	t.Parallel()
	tm := NewTimedMutex(time.Nanosecond)
	for locks := range uint64(3) {
		assert.Equal(t, locks, tm.Hold(), "Hold should return the number of the latest lock")
		tm.LockForDuration()
	}
}

func TestUnlockHold(t *testing.T) {
	t.Parallel()
	t.Run("only for the lock that holds the mutex", func(t *testing.T) {
		t.Parallel()
		tm := NewTimedMutex(time.Nanosecond)
		assert.False(t, tm.UnlockHold(tm.Hold()), "UnlockHold should do nothing before the first lock")
		tm.LockForDuration()
		first := tm.Hold()
		tm.duration = time.Minute
		tm.LockForDuration()
		assert.False(t, tm.UnlockHold(first), "UnlockHold should leave the mutex to a later lock")
		assert.True(t, tm.UnlockHold(tm.Hold()), "UnlockHold should unlock the mutex for the lock that holds it")
		assert.False(t, tm.UnlockHold(tm.Hold()), "UnlockHold should unlock the mutex once")
		assert.True(t, tm.primary.TryLock(), "UnlockHold should leave the mutex unlocked")
	})
	t.Run("while another goroutine takes the first lock", func(t *testing.T) {
		t.Parallel()
		for range 2000 {
			tm := NewTimedMutex(time.Minute)
			go tm.LockForDuration()
			assert.Eventually(t, func() bool { return tm.UnlockHold(tm.Hold()) }, 10*time.Second, time.Nanosecond, "UnlockHold should unlock the mutex once it is locked")
		}
	})
}
