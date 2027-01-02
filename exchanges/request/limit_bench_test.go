package request

import (
	"testing"
	"time"
)

// BenchmarkRateLimitWithSharedSaturated times a request planned, booked and given back on a budget booked full from a
// window before now to three windows ahead, which it has to search past to find room
func BenchmarkRateLimitWithSharedSaturated(b *testing.B) {
	now := time.Now()
	budget := NewWindowBudget(5*time.Second, 600)
	spacing := 5 * time.Second / 600
	rateLimitReservationMu.Lock()
	defer rateLimitReservationMu.Unlock()
	for i := range 2400 {
		budget.bookLocked(now.Add(-5*time.Second+time.Duration(i)*spacing), 1)
	}
	endpoint := sharedOnly(budget)
	b.ReportAllocs()
	for b.Loop() {
		delay, plan := endpoint.planLocked(now, 1)
		if delay < 14*time.Second {
			b.Fatalf("a request must search past the bookings to find room, found it after %s", delay)
		}
		plan.reserveLocked(now).cancelLocked(now)
	}
}
