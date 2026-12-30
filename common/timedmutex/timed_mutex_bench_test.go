package timedmutex

import "testing"

func BenchmarkTimedMutexTime(b *testing.B) {
	tm := NewTimedMutex(0)
	for b.Loop() {
		tm.LockForDuration()
	}
}

func BenchmarkTimedMutexTimeUnlockNotPrimed(b *testing.B) {
	tm := NewTimedMutex(0)
	for b.Loop() {
		tm.UnlockIfLocked()
	}
}

func BenchmarkTimedMutexTimeUnlockPrimed(b *testing.B) {
	tm := NewTimedMutex(0)
	tm.LockForDuration()
	for b.Loop() {
		tm.UnlockIfLocked()
	}
}

func BenchmarkTimedMutexTimeLinearInteraction(b *testing.B) {
	tm := NewTimedMutex(0)
	for b.Loop() {
		tm.LockForDuration()
		tm.UnlockIfLocked()
	}
}
