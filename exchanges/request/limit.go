package request

import (
	"context"
	"errors"
	"fmt"
	"math"
	"slices"
	"sync"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common"
	"golang.org/x/time/rate"
)

// Rate limiting errors.
var (
	ErrRateLimiterAlreadyDisabled = errors.New("rate limiter already disabled")
	ErrRateLimiterAlreadyEnabled  = errors.New("rate limiter already enabled")
	ErrDelayNotAllowed            = errors.New("delay not allowed")

	errInvalidWeight       = errors.New("weight must be equal-or-greater than 1")
	rateLimitReservationMu sync.Mutex
)

// RateLimitNotRequired is a no-op rate limiter.
var RateLimitNotRequired *RateLimiterWithWeight

// Const here define individual functionality sub types for rate limiting.
const (
	Unset EndpointLimit = iota
	Auth
	UnAuth
)

// EndpointLimit defines individual endpoint rate limits.
type EndpointLimit uint16

// Weight defines the number of reservations to be used. This is a generalised weight for rate limiting.
// e.g. n weight = n request. i.e. 50 Weight = 50 requests.
type Weight uint8

// RateLimitDefinitions is a map of endpoint limits to rate limiters.
type RateLimitDefinitions map[any]*RateLimiterWithWeight

// RateLimiterWithWeight is a rate limiter coupled with a weight which refers to the number or weighting of the request.
// This is used to define the rate limit for a specific endpoint.
type RateLimiterWithWeight struct {
	limiter *rate.Limiter
	weight  Weight
	// Redundant under rateLimitReservationMu in production, but retained so
	// TestRateLimitReservationLock and TestRateLimitBarrierCancellationDuringAdmission
	// can pause admission deterministically to verify locking and cancellation safeguards.
	m sync.Mutex
}

// NewRateLimit creates a new RateLimit based of time interval and how many actions allowed and breaks it down to an
// actions-per-second basis -- Burst rate is kept as one as this is not supported for out-bound requests.
func NewRateLimit(interval time.Duration, actions int) *rate.Limiter {
	if actions <= 0 || interval <= 0 {
		// Returns an un-restricted rate limiter
		return rate.NewLimiter(rate.Inf, 1)
	}

	i := 1 / interval.Seconds()
	rps := i * float64(actions)
	return rate.NewLimiter(rate.Limit(rps), 1)
}

// NewRateLimitWithWeight creates a new RateLimit based of time interval and how many actions allowed. This also has a
// weight count which refers to the number or weighting of the request. This is used to define the rate limit for a
// specific endpoint.
func NewRateLimitWithWeight(interval time.Duration, actions int, weight Weight) *RateLimiterWithWeight {
	return GetRateLimiterWithWeight(NewRateLimit(interval, actions), weight)
}

// NewWeightedRateLimitByDuration creates a new RateLimit based of time interval. This equates to 1 action per interval.
// The weight is set to 1.
func NewWeightedRateLimitByDuration(interval time.Duration) *RateLimiterWithWeight {
	return NewRateLimitWithWeight(interval, 1, 1)
}

// GetRateLimiterWithWeight couples a rate limiter with a weight count into an accepted defined rate limiter with weight
// struct.
func GetRateLimiterWithWeight(l *rate.Limiter, weight Weight) *RateLimiterWithWeight {
	return &RateLimiterWithWeight{limiter: l, weight: weight}
}

// Weight returns the number of reservations consumed by each request.
func (r *RateLimiterWithWeight) Weight() Weight {
	if r == nil {
		return 0
	}
	return r.weight
}

// Limit returns the limiter's budget in actions per second, which is otherwise only observable by
// timing admissions. Exposed so an exchange's tests can pin the budget its endpoints draw on. A nil
// receiver is the RateLimitNotRequired sentinel and reports 0; an unrestricted limiter reports rate.Inf.
func (r *RateLimiterWithWeight) Limit() rate.Limit {
	if r == nil {
		return 0
	}
	return r.limiter.Limit()
}

// SharesBudgetWith reports whether both endpoints draw on the same underlying limiter, which is how a
// venue's shared budget is modelled here. Two endpoints given identical but separate limiters admit
// twice the documented rate between them, which comparing rates alone cannot detect.
func (r *RateLimiterWithWeight) SharesBudgetWith(other *RateLimiterWithWeight) bool {
	if r == nil || other == nil {
		return r == other
	}
	return r.limiter == other.limiter
}

// NewBasicRateLimit returns an object that implements the limiter interface for basic rate limit.
func NewBasicRateLimit(interval time.Duration, actions int, weight Weight) RateLimitDefinitions {
	rl := NewRateLimitWithWeight(interval, actions, weight)
	return RateLimitDefinitions{Unset: rl, Auth: rl, UnAuth: rl}
}

// InitiateRateLimit sleeps for designated end point rate limits.
func (r *Requester) InitiateRateLimit(ctx context.Context, e EndpointLimit) error {
	if r == nil {
		return ErrRequestSystemIsNil
	}
	if r.disableRateLimiter.Load() {
		// Disabling the limiter skips the wait, not the check that the endpoint has a limiter
		if r.limiter != nil {
			if err := common.NilGuard(r.limiter[e]); err != nil {
				return fmt.Errorf("cannot rate limit request %w for endpoint %d", err, e)
			}
		}
		return WaitForRateLimitBarrier(ctx)
	}
	if err := common.NilGuard(r.limiter); err != nil {
		return err
	}
	if err := r.limiter[e].RateLimit(ctx); err != nil {
		return fmt.Errorf("cannot rate limit request %w for endpoint %d", err, e)
	}
	return nil
}

// GetRateLimiterDefinitions returns the rate limiter definitions for the requester.
func (r *Requester) GetRateLimiterDefinitions() RateLimitDefinitions {
	if r == nil {
		return nil
	}
	return r.limiter
}

// RateLimit throttles a request based on weight, delaying the request.
// Errors if no delay is permitted via the context and a delay is required.
func (r *RateLimiterWithWeight) RateLimit(ctx context.Context) error {
	if err := common.NilGuard(r); err != nil {
		return err
	}

	if r.weight == 0 {
		AbortRateLimitBarrier(ctx)
		return errInvalidWeight
	}

	if err := common.NilGuard(r.limiter); err != nil {
		AbortRateLimitBarrier(ctx)
		return err
	}

	if participant := rateLimitBarrierParticipantFromContext(ctx); participant != nil {
		admitted, err := participant.wait(ctx, r)
		if err != nil || admitted {
			return err
		}
	}

	// These are the caller's methods, so read them before locking: a slow one
	// would otherwise hold up requests on every limiter.
	done := ctx.Done()
	deadline, hasDeadline := ctx.Deadline()
	delayNotAllowed := hasDelayNotAllowed(ctx)

	rateLimitReservationMu.Lock()
	r.m.Lock()
	// Checked under the locks as the context can end while waiting for them.
	if contextDone(done) {
		r.m.Unlock()
		rateLimitReservationMu.Unlock()
		return ctx.Err()
	}
	tn := time.Now()
	// Derive the delay before reserving so a refusal never consumes capacity. Cancelling
	// reservations afterwards cannot restore it exactly because rate.Reservation.CancelAt
	// rewinds through truncated timestamps.
	requiredDelay := r.pendingDelayLocked(tn)
	if requiredDelay != 0 && delayNotAllowed {
		r.m.Unlock()
		rateLimitReservationMu.Unlock()
		return ErrDelayNotAllowed
	}

	if hasDeadline && requiredDelay != 0 && deadline.Before(tn.Add(requiredDelay)) {
		r.m.Unlock()
		rateLimitReservationMu.Unlock()
		return fmt.Errorf("rate limit delay of %s will exceed deadline: %w", requiredDelay, context.DeadlineExceeded)
	}
	reserved, finalDelay := r.reserveLocked(tn)
	r.m.Unlock()
	rateLimitReservationMu.Unlock()

	if finalDelay == 0 {
		return nil
	}

	select {
	case <-ctx.Done():
		// The caller is abandoning the request, so give back what CancelAt can
		// return rather than make later requests wait for it. That is not always
		// everything: reservations whose time has passed, and capacity later
		// reservations were scheduled against, stay spent, and rounding between
		// a weighted request's per-token reservation times can hold some back
		// even when nothing else is pending. Cancel at the current time: once
		// another request has advanced the limiter past tn, CancelAt(tn) can wind
		// its clock back so the next refill counts that time again.
		rateLimitReservationMu.Lock()
		r.m.Lock()
		cancelAll(reserved, time.Now())
		r.m.Unlock()
		rateLimitReservationMu.Unlock()
		return ctx.Err()
	case <-time.After(time.Until(tn.Add(finalDelay))):
		// Measured from tn, which the slot was reserved against, so that time
		// spent since does not delay admission past it.
		return nil
	}
}

// pendingDelayLocked returns the delay a reservation of the limiter's weight would incur at the
// given time, without consuming any of the limiter's capacity.
// Does not provide locking protection, so callers can maintain a single lock throughout.
func (r *RateLimiterWithWeight) pendingDelayLocked(at time.Time) time.Duration {
	missing := float64(r.weight) - r.limiter.TokensAt(at)
	if missing <= 0 {
		return 0
	}
	return durationFromTokens(missing, r.limiter.Limit())
}

// durationFromTokens converts a token deficit into the delay it takes to accumulate, mirroring
// rate.Limit.durationFromTokens so a delay can be derived without holding a reservation.
func durationFromTokens(tokens float64, limit rate.Limit) time.Duration {
	if limit <= 0 {
		return time.Duration(math.MaxInt64)
	}
	duration := (tokens / float64(limit)) * float64(time.Second)
	if duration > float64(math.MaxInt64) {
		return time.Duration(math.MaxInt64)
	}
	return time.Duration(duration)
}

func (r *RateLimiterWithWeight) reserveLocked(at time.Time) ([]*rate.Reservation, time.Duration) {
	reserved := make([]*rate.Reservation, 0, r.weight)
	for range r.weight {
		// This avoids needing burst capacity in the limiter, which would otherwise allow the rate limit to be exceeded over short periods
		reserved = append(reserved, r.limiter.ReserveN(at, 1))
	}
	return reserved, reserved[len(reserved)-1].DelayFrom(at)
}

// admitLocked reserves every participant's capacity as one transaction. The barrier lock must be held by the caller.
func (b *rateLimitBarrier) admitLocked() error {
	rateLimitReservationMu.Lock()
	defer rateLimitReservationMu.Unlock()

	at := time.Now()
	reservations := make([]*rate.Reservation, 0, len(b.participants))
	for _, participant := range b.participants {
		if contextDone(participant.done) {
			cancelAll(reservations, at)
			return ErrRateLimitBarrierRejected
		}
		if participant.limiter == nil {
			continue
		}
		participant.limiter.m.Lock()
		if participant.limiter.pendingDelayLocked(at) != 0 {
			participant.limiter.m.Unlock()
			cancelAll(reservations, at)
			return ErrDelayNotAllowed
		}
		reserved, delay := participant.limiter.reserveLocked(at)
		participant.limiter.m.Unlock()
		reservations = append(reservations, reserved...)
		if delay != 0 {
			// Rounding or a rate.Limiter change made outside rateLimitReservationMu can still leave a delay here.
			cancelAll(reservations, at)
			return ErrDelayNotAllowed
		}
	}
	for _, participant := range b.participants {
		if contextDone(participant.done) {
			cancelAll(reservations, at)
			return ErrRateLimitBarrierRejected
		}
	}
	return nil
}

func contextDone(done <-chan struct{}) bool {
	select {
	case <-done:
		return true
	default:
		return false
	}
}

// cancelAll cancels all reservations at a specific time.
// Does not provide locking protection, so callers can maintain a single lock throughout.
func cancelAll(reservations []*rate.Reservation, at time.Time) {
	slices.Reverse(reservations) // cancel in reverse order for correct token reimbursement
	for _, r := range reservations {
		r.CancelAt(at)
	}
}

// DisableRateLimiter disables the rate limiting system for the exchange.
func (r *Requester) DisableRateLimiter() error {
	if r == nil {
		return ErrRequestSystemIsNil
	}
	if !r.disableRateLimiter.CompareAndSwap(false, true) {
		return fmt.Errorf("%s %w", r.name, ErrRateLimiterAlreadyDisabled)
	}
	return nil
}

// EnableRateLimiter enables the rate limiting system for the exchange.
func (r *Requester) EnableRateLimiter() error {
	if r == nil {
		return ErrRequestSystemIsNil
	}
	if !r.disableRateLimiter.CompareAndSwap(true, false) {
		return fmt.Errorf("%s %w", r.name, ErrRateLimiterAlreadyEnabled)
	}
	return nil
}
