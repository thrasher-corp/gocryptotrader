package timedmutex

import (
	"sync"
	"time"
)

// TimedMutex is a blocking mutex which will unlock after a specified time
type TimedMutex struct {
	// primary mutex is the main lock that will be unlocked after the duration
	primary sync.Mutex
	// secondary mutex is used to protect the timer and hold
	secondary sync.Mutex
	timer     *time.Timer
	// hold counts the locks, so that only the one holding the mutex can be unlocked early
	hold     uint64
	duration time.Duration
}

// NewTimedMutex creates a new timed mutex with a specified duration
func NewTimedMutex(length time.Duration) *TimedMutex {
	return &TimedMutex{duration: length}
}

// LockForDuration locks the mutex, then allows the caller to continue. The mutex unlocks itself after its duration, unless
// UnlockHold does so first
func (t *TimedMutex) LockForDuration() {
	t.primary.Lock()
	t.secondary.Lock()
	defer t.secondary.Unlock()
	t.hold++
	if t.timer == nil {
		t.timer = time.AfterFunc(t.duration, t.primary.Unlock)
		return
	}
	// Timer C channel is not used with AfterFunc, so no need to drain.
	t.timer.Reset(t.duration)
}

// Hold returns the number of the mutex's latest lock, for UnlockHold
func (t *TimedMutex) Hold() uint64 {
	t.secondary.Lock()
	defer t.secondary.Unlock()
	return t.hold
}

// UnlockHold unlocks the mutex if the given lock still holds it, and returns whether it did. Zero is no lock
func (t *TimedMutex) UnlockHold(hold uint64) bool {
	if hold == 0 {
		return false
	}
	t.secondary.Lock()
	defer t.secondary.Unlock()
	if hold != t.hold || !t.timer.Stop() {
		// A later lock has the mutex, or the timer has fired and unlocks it
		return false
	}
	t.primary.Unlock()
	return true
}
