package request

import (
	"context"
	"math"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"golang.org/x/time/rate"
)

// hookedContext runs a hook before each of its methods.
type hookedContext struct {
	context.Context //nolint:containedctx // Wraps a context to observe calls to its methods
	hook            func(method string)
}

func (c *hookedContext) Deadline() (time.Time, bool) {
	c.hook("Deadline")
	return c.Context.Deadline()
}

func (c *hookedContext) Done() <-chan struct{} {
	c.hook("Done")
	return c.Context.Done()
}

func (c *hookedContext) Err() error {
	c.hook("Err")
	return c.Context.Err()
}

func (c *hookedContext) Value(key any) any {
	c.hook("Value")
	return c.Context.Value(key)
}

func TestRateLimit(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) { //nolint:thelper,nolintlint // false positive
		err := (*RateLimiterWithWeight)(nil).RateLimit(t.Context())
		assert.ErrorContains(t, err, "nil pointer: *request.RateLimiterWithWeight")

		r := &RateLimiterWithWeight{limiter: rate.NewLimiter(rate.Limit(1), 1)}
		err = r.RateLimit(t.Context())
		assert.ErrorIs(t, err, errInvalidWeight, "should return errInvalidWeightCount for zero weight")

		r = NewRateLimitWithWeight(time.Second, 10, 1)
		start := time.Now()
		err = r.RateLimit(t.Context())
		elapsed := time.Since(start)
		require.NoError(t, err, "rate limit must not error")
		assert.Zero(t, elapsed, "first call should be immediate")

		r = NewRateLimitWithWeight(time.Second, 10, 5)
		start = time.Now()
		err = r.RateLimit(t.Context())
		elapsed = time.Since(start)
		require.NoError(t, err, "rate limit must not error")
		assert.Equal(t, 400*time.Millisecond, elapsed, "should wait 400ms (4 intervals) for weight 5")

		r = NewRateLimitWithWeight(100*time.Millisecond, 1, 1)
		start = time.Now()
		err = r.RateLimit(WithDelayNotAllowed(t.Context()))
		synctest.Wait()
		elapsed = time.Since(start)
		require.NoError(t, err, "first rate limit call must not error and must be immediate")
		assert.Zero(t, elapsed, "first call should be immediate")

		start = time.Now()
		err = r.RateLimit(t.Context())
		elapsed = time.Since(start)
		require.NoError(t, err, "second rate limit call must not error")
		assert.Equal(t, 100*time.Millisecond, elapsed, "second call should be delayed by exactly 100ms")

		err = r.RateLimit(WithDelayNotAllowed(t.Context()))
		assert.ErrorIs(t, err, ErrDelayNotAllowed, "should return correct error")

		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err = r.RateLimit(ctx)
		assert.ErrorIs(t, err, context.Canceled, "should return correct error when context is cancelled")

		// Rate limit is 100ms. Set deadline for 50ms.
		ctx, cancel = context.WithTimeout(t.Context(), 50*time.Millisecond)
		defer cancel()
		err = r.RateLimit(ctx)
		assert.ErrorIs(t, err, context.DeadlineExceeded, "should return correct error when context deadline exceeded")
	})

	t.Run("deadline refusal preserves capacity and admission waits", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			limiter := NewRateLimit(time.Second, 60)
			weighted := GetRateLimiterWithWeight(limiter, 3)
			single := GetRateLimiterWithWeight(limiter, 1)
			at := time.Now()

			deadlineCtx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
			defer cancel()
			require.ErrorIs(t, weighted.RateLimit(deadlineCtx), context.DeadlineExceeded,
				"a request requiring more than 25ms must be refused")
			assert.InDelta(t, 1, limiter.TokensAt(at), 1e-9,
				"deadline refusal should leave capacity untouched")

			require.NoError(t, single.RateLimit(WithDelayNotAllowed(t.Context())),
				"the untouched token must be available immediately")
			waitCtx, cancelWait := context.WithTimeout(t.Context(), time.Minute)
			defer cancelWait()
			start := time.Now()
			require.NoError(t, single.RateLimit(waitCtx),
				"a deadline allowing the delay must admit the request")
			assert.Equal(t, 16_666_666*time.Nanosecond, time.Since(start),
				"admission with a deadline should wait for one token")
		})
	})

	t.Run("cancelled wait releases its reservations", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			shared := NewRateLimit(time.Second, 1)
			single, triple := GetRateLimiterWithWeight(shared, 1), GetRateLimiterWithWeight(shared, 3)
			start := time.Now()
			require.NoError(t, single.RateLimit(t.Context()), "initial call must not error")

			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			errs := make(chan error, 1)
			go func() { errs <- triple.RateLimit(ctx) }()
			synctest.Wait()
			// Off a whole millisecond, so that a cancel time rounded to one is caught below.
			time.Sleep(730*time.Millisecond + 400*time.Microsecond)

			// A later waiter's reservation moves the limiter's clock past the weighted call's reservation time (tn in
			// RateLimit). Cancelling it first leaves the weighted call's reservations last in line, so cancelling those
			// at tn would wind the clock back.
			laterCtx, cancelLater := context.WithCancel(t.Context())
			defer cancelLater()
			laterErrs := make(chan error, 1)
			go func() { laterErrs <- single.RateLimit(laterCtx) }()
			synctest.Wait()
			cancelLater()
			select {
			case err := <-laterErrs:
				require.ErrorIs(t, err, context.Canceled, "cancelled later call must report cancellation")
			case <-time.After(time.Minute):
				require.FailNow(t, "cancelled later call must return within a minute")
			}
			cancel()
			select {
			case err := <-errs:
				require.ErrorIs(t, err, context.Canceled, "cancelled call must report cancellation")
			case <-time.After(time.Minute):
				require.FailNow(t, "cancelled call must return within a minute")
			}

			require.NoError(t, single.RateLimit(t.Context()), "follow-up call must not error")
			assert.InDelta(t, time.Second, time.Since(start), float64(time.Microsecond),
				"follow-up call should be admitted one token period after the initial call")
		})
	})

	for _, tc := range []struct {
		name string
		end  func(context.Context) (context.Context, context.CancelFunc)
		err  error
	}{
		{name: "cancelled context is refused without spending a free token", end: context.WithCancel, err: context.Canceled},
		{
			name: "expired context is refused without spending a free token",
			end: func(ctx context.Context) (context.Context, context.CancelFunc) {
				return context.WithTimeout(ctx, 0)
			},
			err: context.DeadlineExceeded,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := NewRateLimitWithWeight(time.Hour, 1, 1)
			ctx, cancel := tc.end(t.Context())
			cancel()
			require.ErrorIs(t, r.RateLimit(ctx), tc.err, "RateLimit must return the context's error")
			assert.NoError(t, r.RateLimit(WithDelayNotAllowed(t.Context())), "the free token should still be available")
		})
	}

	t.Run("time spent after reserving does not delay admission", func(t *testing.T) {
		t.Parallel()

		synctest.Test(t, func(t *testing.T) {
			r := NewRateLimitWithWeight(time.Second, 1, 1)
			start := time.Now()
			require.NoError(t, r.RateLimit(t.Context()), "initial call must not error")

			// The last Done call is the one made to wait for the reserved slot.
			doneCalls := 0
			ctx := &hookedContext{Context: t.Context(), hook: func(method string) {
				if method == "Done" {
					doneCalls++
				}
				if doneCalls == 2 {
					time.Sleep(250 * time.Millisecond)
				}
			}}
			require.NoError(t, r.RateLimit(ctx), "delayed call must not error")
			require.Equal(t, 2, doneCalls, "Done must be called before reserving and again to wait")
			assert.Equal(t, time.Second, time.Since(start), "delayed call should be admitted at its reserved slot")
		})
	})

	t.Run("nil limiter is refused without holding its locks", func(t *testing.T) {
		t.Parallel()

		r := GetRateLimiterWithWeight(nil, 1)
		require.ErrorIs(t, r.RateLimit(t.Context()), common.ErrNilPointer, "RateLimit must refuse a nil limiter")
		require.True(t, r.m.TryLock(), "a refused request must release its limiter")
		r.m.Unlock()

		contexts, err := NewRateLimitBarrierContexts(t.Context(), 2)
		require.NoError(t, err, "NewRateLimitBarrierContexts must not error")
		require.ErrorIs(t, r.RateLimit(contexts[0]), common.ErrNilPointer, "RateLimit must refuse a nil limiter in a barrier")
		assert.ErrorIs(t, WaitForRateLimitBarrier(contexts[1]), ErrRateLimitBarrierRejected, "the peer should not be left waiting")
	})

	for _, tc := range []struct {
		name     string
		interval time.Duration
		queued   Weight
		weight   Weight
		startAt  time.Duration
		cancelAt time.Duration
		deadline time.Duration
		cause    error
		admitAt  time.Duration
	}{
		{
			name:     "cancelled wait releases the reservations still pending",
			interval: time.Second, weight: 3, cancelAt: 1500 * time.Millisecond,
			admitAt: 2 * time.Second,
		},
		{
			name:     "cancelled wait with more reservations pending than spent releases them all",
			interval: time.Second, weight: 6, cancelAt: 1500 * time.Millisecond,
			admitAt: 2 * time.Second,
		},
		{
			name:     "cancelled wait queued behind another caller releases all its reservations",
			interval: time.Second, queued: 2, weight: 2, cancelAt: 1500 * time.Millisecond,
			admitAt: 2 * time.Second,
		},
		{
			name:     "cancelled wait on a faster limiter releases the reservations still pending",
			interval: 500 * time.Millisecond, weight: 6, cancelAt: 750 * time.Millisecond,
			admitAt: time.Second,
		},
		{
			name:     "wait cancelled shortly before its last reservation is due releases it",
			interval: time.Second, weight: 3, cancelAt: 1750 * time.Millisecond,
			admitAt: 2 * time.Second,
		},
		{
			name:     "wait cancelled before its deadline releases the reservations still pending",
			interval: time.Second, weight: 3, cancelAt: 1500 * time.Millisecond, deadline: 2 * time.Second,
			admitAt: 2 * time.Second,
		},
		{
			name:     "wait cancelled with a timeout cause releases the reservations still pending",
			interval: time.Second, weight: 3, cancelAt: 1500 * time.Millisecond, cause: context.DeadlineExceeded,
			admitAt: 2 * time.Second,
		},
		{
			name:     "wait cancelled with a timeout cause before its deadline releases the reservations still pending",
			interval: time.Second, weight: 3, cancelAt: 1500 * time.Millisecond, deadline: 2500 * time.Millisecond,
			cause: context.DeadlineExceeded, admitAt: 2 * time.Second,
		},
		{
			name:     "wait cancelled with another cause releases the reservations still pending",
			interval: time.Second, weight: 3, cancelAt: 1500 * time.Millisecond, cause: assert.AnError,
			admitAt: 2 * time.Second,
		},
		{
			name:     "cancelled wait shorter than one token interval releases its reservation",
			interval: time.Second, queued: 1, weight: 1, startAt: 250 * time.Millisecond, cancelAt: 500 * time.Millisecond,
			admitAt: time.Second,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			synctest.Test(t, func(t *testing.T) {
				shared := NewRateLimit(tc.interval, 1)
				single, weighted := GetRateLimiterWithWeight(shared, 1), GetRateLimiterWithWeight(shared, tc.weight)
				start := time.Now()
				for range tc.queued {
					shared.ReserveN(start, 1)
				}

				ctx, cancel := context.WithCancelCause(t.Context())
				defer cancel(nil)
				if tc.deadline != 0 {
					var cancelDeadline context.CancelFunc
					ctx, cancelDeadline = context.WithTimeout(ctx, tc.deadline)
					defer cancelDeadline()
				}
				// The weighted call reserves one token per interval after any queued ones, and every row cancels it
				// while at least one of them is still pending.
				time.AfterFunc(tc.cancelAt, func() { cancel(tc.cause) })
				time.Sleep(tc.startAt)
				errs := make(chan error, 1)
				go func() { errs <- weighted.RateLimit(ctx) }()
				select {
				case err := <-errs:
					require.ErrorIs(t, err, context.Canceled, "cancelled call must report cancellation")
					assert.Equal(t, tc.cancelAt, time.Since(start), "call should return when cancelled")
				case <-time.After(time.Minute):
					require.FailNow(t, "cancelled call must return within a minute")
				}

				require.NoError(t, single.RateLimit(t.Context()), "follow-up call must not error")
				assert.Equal(t, tc.admitAt, time.Since(start),
					"follow-up call should be admitted when the cancelled call's first pending reservation was due")
			})
		})
	}
}

func TestRateLimit_Concurrent_WithFailure(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) { //nolint:thelper,nolintlint // false positive
		r := NewRateLimitWithWeight(time.Second, 10, 1)
		tn := time.Now()
		errs := common.ErrorCollector{}
		for i := range 10 {
			ctx := t.Context()
			if i%2 == 0 {
				ctx = WithDelayNotAllowed(ctx)
			}
			errs.Go(func() error { return r.RateLimit(ctx) })
		}

		require.ErrorContains(t, errs.Collect(), "delay not allowed, delay not allowed, delay not allowed, delay not allowed", "must return correct error")
		assert.Less(t, time.Since(tn), time.Millisecond*600, "should complete within reasonable time")
	})
}

func TestRateLimit_Concurrent(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) { //nolint:thelper,nolintlint // false positive
		r := NewRateLimitWithWeight(time.Second, 10, 1)
		tn := time.Now()
		errs := common.ErrorCollector{}
		for range 10 {
			errs.Go(func() error { return r.RateLimit(t.Context()) })
		}
		require.NoError(t, errs.Collect(), "rate limit must not error")
		assert.Less(t, time.Since(tn), time.Second, "should complete within reasonable time")
	})
}

func TestRateLimitBarrier(t *testing.T) {
	t.Parallel()

	t.Run("both immediate", func(t *testing.T) {
		t.Parallel()
		contexts, err := NewRateLimitBarrierContexts(t.Context(), 2)
		require.NoError(t, err)
		left := NewRateLimitWithWeight(time.Second, 1, 1)
		right := NewRateLimitWithWeight(time.Second, 1, 1)
		errs := make(chan error, 2)
		go func() { errs <- left.RateLimit(contexts[0]) }()
		go func() { errs <- right.RateLimit(contexts[1]) }()
		require.NoError(t, <-errs)
		require.NoError(t, <-errs)
	})

	t.Run("acceptance retains final reservations", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) { //nolint:thelper,nolintlint // false positive
			contexts, err := NewRateLimitBarrierContexts(WithDelayNotAllowed(t.Context()), 2)
			require.NoError(t, err)
			left := NewRateLimitWithWeight(time.Hour, 1, 1)
			right := NewRateLimitWithWeight(time.Hour, 1, 1)
			errs := make(chan error, 2)
			go func() { errs <- left.RateLimit(contexts[0]) }()
			go func() { errs <- right.RateLimit(contexts[1]) }()
			for range 2 {
				select {
				case err := <-errs:
					require.NoError(t, err, "barrier participant must be admitted")
				case <-time.After(time.Minute):
					require.FailNow(t, "barrier participant must return within a minute")
				}
			}
			// On the fake clock, a call that waits out the hour instead of being
			// refused fails at once rather than hanging until go test times out.
			require.ErrorIs(t, left.RateLimit(WithDelayNotAllowed(t.Context())), ErrDelayNotAllowed,
				"accepted participant must retain its reservation")
			require.ErrorIs(t, right.RateLimit(WithDelayNotAllowed(t.Context())), ErrDelayNotAllowed,
				"accepted participant must retain its reservation")
		})
	})

	t.Run("one delayed rejects both and restores reservations", func(t *testing.T) {
		t.Parallel()
		contexts, err := NewRateLimitBarrierContexts(t.Context(), 2)
		require.NoError(t, err)
		left := NewRateLimitWithWeight(time.Hour, 1, 1)
		right := NewRateLimitWithWeight(time.Hour, 1, 1)
		require.NoError(t, right.RateLimit(t.Context()))
		errs := make(chan error, 2)
		go func() { errs <- left.RateLimit(contexts[0]) }()
		go func() { errs <- right.RateLimit(contexts[1]) }()
		require.ErrorIs(t, <-errs, ErrDelayNotAllowed)
		require.ErrorIs(t, <-errs, ErrDelayNotAllowed)
		require.NoError(t, left.RateLimit(WithDelayNotAllowed(t.Context())))
	})

	t.Run("participant reuse", func(t *testing.T) {
		t.Parallel()
		contexts, err := NewRateLimitBarrierContexts(t.Context(), 2)
		require.NoError(t, err)
		left := NewRateLimitWithWeight(time.Second, 1, 1)
		right := NewRateLimitWithWeight(time.Second, 1, 1)
		errs := make(chan error, 2)
		go func() { errs <- left.RateLimit(contexts[0]) }()
		go func() { errs <- right.RateLimit(contexts[1]) }()
		require.NoError(t, <-errs)
		require.NoError(t, <-errs)
		require.NoError(t, left.RateLimit(contexts[0]), "post-acceptance calls must use ordinary rate limiting")
	})

	t.Run("cancellation rejects peer without consuming capacity", func(t *testing.T) {
		t.Parallel()
		parent, cancel := context.WithCancel(t.Context())
		contexts, err := NewRateLimitBarrierContexts(parent, 2)
		require.NoError(t, err)
		left := NewRateLimitWithWeight(time.Hour, 1, 1)
		errCh := make(chan error, 1)
		go func() { errCh <- left.RateLimit(contexts[0]) }()
		cancel()
		require.ErrorIs(t, <-errCh, context.Canceled)
		require.ErrorIs(t, WaitForRateLimitBarrier(contexts[1]), ErrRateLimitBarrierRejected)
		require.NoError(t, left.RateLimit(WithDelayNotAllowed(t.Context())))
	})

	t.Run("shared limiter without group burst rejects all participants", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) { //nolint:thelper,nolintlint // false positive
			contexts, err := NewRateLimitBarrierContexts(t.Context(), 2)
			require.NoError(t, err)
			limiter := NewRateLimitWithWeight(100*time.Millisecond, 1, 1)
			errs := make(chan error, 2)
			go func() { errs <- limiter.RateLimit(contexts[0]) }()
			synctest.Wait()
			go func() { errs <- limiter.RateLimit(contexts[1]) }()

			require.ErrorIs(t, <-errs, ErrDelayNotAllowed)
			require.ErrorIs(t, <-errs, ErrDelayNotAllowed)
			assert.InDelta(t, 1, limiter.limiter.Tokens(), 0.001,
				"rejected group should restore shared limiter capacity")
		})
	})

	t.Run("contention before final arrival rejects group atomically", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) { //nolint:thelper,nolintlint // false positive
			contexts, err := NewRateLimitBarrierContexts(t.Context(), 2)
			require.NoError(t, err)
			left := NewRateLimitWithWeight(200*time.Millisecond, 1, 1)
			right := NewRateLimitWithWeight(200*time.Millisecond, 1, 1)
			errs := make(chan error, 2)
			go func() { errs <- left.RateLimit(contexts[0]) }()
			synctest.Wait()
			require.NoError(t, left.RateLimit(t.Context()), "competitor must consume left capacity")
			go func() { errs <- right.RateLimit(contexts[1]) }()

			require.ErrorIs(t, <-errs, ErrDelayNotAllowed)
			require.ErrorIs(t, <-errs, ErrDelayNotAllowed)
			assert.InDelta(t, 1, right.limiter.Tokens(), 0.001,
				"atomic rejection should restore the other participant's capacity")
		})
	})

	t.Run("weight exceeding burst rejects group", func(t *testing.T) {
		t.Parallel()
		contexts, err := NewRateLimitBarrierContexts(t.Context(), 2)
		require.NoError(t, err)
		weighted := NewRateLimitWithWeight(time.Second, 1, 2)
		peer := NewRateLimitWithWeight(time.Second, 1, 1)
		errs := make(chan error, 2)
		go func() { errs <- weighted.RateLimit(contexts[0]) }()
		go func() { errs <- peer.RateLimit(contexts[1]) }()
		require.ErrorIs(t, <-errs, ErrDelayNotAllowed)
		require.ErrorIs(t, <-errs, ErrDelayNotAllowed)
	})

	t.Run("parked participant holds no capacity", func(t *testing.T) {
		synctest.Test(t, func(t *testing.T) { //nolint:thelper,nolintlint // false positive
			contexts, err := NewRateLimitBarrierContexts(t.Context(), 2)
			require.NoError(t, err)
			limiter := NewRateLimitWithWeight(200*time.Millisecond, 1, 1)
			errCh := make(chan error, 1)
			go func() { errCh <- limiter.RateLimit(contexts[0]) }()
			synctest.Wait()

			require.NoError(t, limiter.RateLimit(WithDelayNotAllowed(t.Context())),
				"competitor must receive capacity unused by the parked participant")
			AbortRateLimitBarrier(contexts[1])
			require.ErrorIs(t, <-errCh, ErrRateLimitBarrierRejected)
			assert.InDelta(t, 0, limiter.limiter.Tokens(), 0.001,
				"rejected barrier should not consume capacity")
		})
	})
}

func TestRateLimitBarrierZeroWeightReleasesParkedPeer(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { //nolint:thelper,nolintlint // false positive
		contexts, err := NewRateLimitBarrierContexts(t.Context(), 3)
		require.NoError(t, err, "barrier contexts must be created")
		defer AbortRateLimitBarrier(contexts[2])
		peer := NewRateLimitWithWeight(time.Hour, 1, 1)
		errors := make(chan error, 1)
		go func() { errors <- peer.RateLimit(contexts[0]) }()
		synctest.Wait()
		invalid := NewRateLimitWithWeight(time.Hour, 1, 0)
		require.ErrorIs(t, invalid.RateLimit(contexts[1]), errInvalidWeight, "zero weight must be rejected")
		synctest.Wait()
		select {
		case err := <-errors:
			assert.ErrorIs(t, err, ErrRateLimitBarrierRejected, "parked peer should observe rejection before the last arrival")
			assert.NotErrorIs(t, err, ErrDelayNotAllowed, "invalid peer should not report a capacity delay")
		default:
			t.Error("zero weight should release the parked peer without a final arrival")
		}
		assert.Equal(t, float64(1), peer.limiter.Tokens(), "rejected group should leave capacity untouched")
	})
}

func TestRateLimitBarrierCancellationWithoutFinalArrival(t *testing.T) {
	synctest.Test(t, func(t *testing.T) { //nolint:thelper,nolintlint // false positive
		contexts, err := NewRateLimitBarrierContexts(t.Context(), 2)
		require.NoError(t, err, "barrier contexts must be created")
		defer AbortRateLimitBarrier(contexts[1])
		parked, cancel := context.WithCancel(contexts[0])
		defer cancel()
		errors := make(chan error, 1)
		go func() { errors <- WaitForRateLimitBarrier(parked) }()
		synctest.Wait()
		cancel()
		synctest.Wait()
		select {
		case err := <-errors:
			assert.ErrorIs(t, err, context.Canceled, "parked participant should observe cancellation without a final arrival")
		default:
			t.Error("cancelled participant should return without a final arrival")
		}
		assert.ErrorIs(t, WaitForRateLimitBarrier(contexts[1]), ErrRateLimitBarrierRejected, "late peer should observe group rejection")
	})
}

func TestRateLimitReservationLock(t *testing.T) {
	for _, coordinated := range []bool{false, true} {
		name := "ordinary reservation"
		if coordinated {
			name = "group admission"
		}
		t.Run(name, func(t *testing.T) {
			limiter := NewRateLimitWithWeight(time.Hour, 1, 1)
			limiter.m.Lock()
			ctx := t.Context()
			if coordinated {
				contexts, err := NewRateLimitBarrierContexts(ctx, 2)
				if !assert.NoError(t, err, "barrier contexts should be created") {
					limiter.m.Unlock()
					return
				}
				ctx = contexts[0]
				peerErrors := make(chan error, 1)
				go func() { peerErrors <- WaitForRateLimitBarrier(contexts[1]) }()
				defer func() { assert.NoError(t, <-peerErrors, "unlimited peer should be admitted") }()
			}
			errors := make(chan error, 1)
			go func() { errors <- limiter.RateLimit(ctx) }()
			assert.Eventually(t, func() bool {
				if !rateLimitReservationMu.TryLock() {
					return true
				}
				rateLimitReservationMu.Unlock()
				return false
			}, time.Second, time.Millisecond, "reservation should hold the accounting lock while waiting for the limiter")
			limiter.m.Unlock()
			assert.NoError(t, <-errors, "reservation should complete after the limiter unlocks")
		})
	}

	t.Run("context ending while waiting for the lock is refused without spending a token", func(t *testing.T) {
		limiter := NewRateLimitWithWeight(time.Hour, 1, 1)
		limiter.m.Lock()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		errs := make(chan error, 1)
		go func() { errs <- limiter.RateLimit(ctx) }()
		assert.Eventually(t, func() bool {
			if !rateLimitReservationMu.TryLock() {
				return true
			}
			rateLimitReservationMu.Unlock()
			return false
		}, time.Second, time.Millisecond, "reservation should hold the accounting lock while waiting for the limiter")
		cancel()
		limiter.m.Unlock()
		require.ErrorIs(t, <-errs, context.Canceled, "RateLimit must return the context's error")
		assert.NoError(t, limiter.RateLimit(WithDelayNotAllowed(t.Context())), "the free token should still be available")
	})

	t.Run("context methods are called without the locks held", func(t *testing.T) {
		limiter := NewRateLimitWithWeight(time.Hour, 1, 1)
		parent, cancel := context.WithCancel(t.Context())
		defer cancel()
		var called []string
		newContext := func(parent context.Context) context.Context {
			return &hookedContext{Context: parent, hook: func(method string) {
				called = append(called, method)
				if assert.Truef(t, rateLimitReservationMu.TryLock(), "%s should be called without the accounting lock held", method) {
					rateLimitReservationMu.Unlock()
				}
				if assert.Truef(t, limiter.m.TryLock(), "%s should be called without the limiter locked", method) {
					limiter.m.Unlock()
				}
			}}
		}
		require.NoError(t, limiter.RateLimit(newContext(parent)), "first call must use the free token")
		require.ErrorIs(t, limiter.RateLimit(newContext(WithDelayNotAllowed(parent))), ErrDelayNotAllowed, "call refusing a delay must be refused")
		deadlineCtx, cancelDeadline := context.WithTimeout(parent, time.Minute)
		defer cancelDeadline()
		require.ErrorIs(t, limiter.RateLimit(newContext(deadlineCtx)), context.DeadlineExceeded, "call with a deadline before its slot must be refused")
		time.AfterFunc(10*time.Millisecond, cancel)
		require.ErrorIs(t, limiter.RateLimit(newContext(parent)), context.Canceled, "cancelled wait must return the context's error")
		require.ErrorIs(t, limiter.RateLimit(newContext(parent)), context.Canceled, "call with an ended context must return its error")
		assert.Subset(t, called, []string{"Deadline", "Done", "Err", "Value"}, "every context method should be checked")
	})
}

func TestRateLimitBarrierCancellationDuringAdmission(t *testing.T) {
	contexts, err := NewRateLimitBarrierContexts(t.Context(), 2)
	require.NoError(t, err, "barrier contexts must be created")
	first, cancel := context.WithCancel(contexts[0])
	defer cancel()
	left := NewRateLimitWithWeight(time.Hour, 1, 1)
	right := NewRateLimitWithWeight(time.Hour, 1, 1)
	right.m.Lock()
	leftErrors, rightErrors := make(chan error, 1), make(chan error, 1)
	go func() { leftErrors <- left.RateLimit(first) }()
	go func() { rightErrors <- right.RateLimit(contexts[1]) }()
	assert.Eventually(t, func() bool {
		return left.limiter.Tokens() < 0.5
	}, time.Second, time.Millisecond, "admission should reserve the first participant before blocking on the second")
	cancel()
	right.m.Unlock()
	assert.ErrorIs(t, <-leftErrors, context.Canceled, "first participant should observe cancellation during admission")
	assert.ErrorIs(t, <-rightErrors, ErrRateLimitBarrierRejected, "peer should observe post-reservation rejection")
	assert.InDelta(t, 1, left.limiter.Tokens(), 0.001, "cancelled admission should restore the first reservation")
	assert.InDelta(t, 1, right.limiter.Tokens(), 0.001, "cancelled admission should restore the second reservation")
}

func TestRateLimit_Linear_WithFailure(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) { //nolint:thelper,nolintlint // false positive
		r := NewRateLimitWithWeight(time.Second, 10, 1)
		tn := time.Now()
		for i := range 10 {
			ctx := t.Context()
			if i%2 == 0 {
				ctx = WithDelayNotAllowed(ctx)
			}
			if err := r.RateLimit(ctx); err != nil {
				require.ErrorIs(t, err, ErrDelayNotAllowed, "must return correct error")
			}
		}
		assert.Less(t, time.Since(tn), time.Millisecond*600, "should complete within reasonable time")
	})
}

func TestRateLimit_Linear(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) { //nolint:thelper,nolintlint // false positive
		r := NewRateLimitWithWeight(time.Second, 10, 1)
		tn := time.Now()
		for range 10 {
			require.NoError(t, r.RateLimit(t.Context()))
		}
		assert.Less(t, time.Since(tn), time.Second, "should complete within reasonable time")
	})
}

func TestNewRateLimit(t *testing.T) {
	t.Parallel()

	r := NewRateLimit(time.Second, 10)
	require.NotNil(t, r, "limiter must not be nil")
	assert.Equal(t, rate.Limit(10), r.Limit(), "limit should be 10 per second")

	r = NewRateLimit(time.Second, 0)
	require.NotNil(t, r, "limiter must not be nil")
	assert.Equal(t, rate.Inf, r.Limit(), "limit should be infinite on zero actions")

	r = NewRateLimit(time.Second, -1)
	require.NotNil(t, r, "limiter must not be nil")
	assert.Equal(t, rate.Inf, r.Limit(), "limit should be infinite on negative actions")

	r = NewRateLimit(0, 10)
	require.NotNil(t, r, "limiter must not be nil")
	assert.Equal(t, rate.Inf, r.Limit(), "limit should be infinite on zero interval")

	r = NewRateLimit(-time.Second, 10)
	require.NotNil(t, r, "limiter must not be nil")
	assert.Equal(t, rate.Inf, r.Limit(), "limit should be infinite on negative interval")
}

func TestRateLimiterWithWeightLimit(t *testing.T) {
	t.Parallel()
	assert.Zero(t, RateLimitNotRequired.Limit(), "the no-op limiter should report no budget")
	for _, tc := range []struct {
		name    string
		limiter *RateLimiterWithWeight
		want    rate.Limit
	}{
		{"10 per second at weight 1", NewRateLimitWithWeight(time.Second, 10, 1), 10},
		{"10 per second at weight 5", NewRateLimitWithWeight(time.Second, 10, 5), 10},
		{"one per 3 seconds", NewRateLimitWithWeight(3*time.Second, 1, 5), rate.Every(3 * time.Second)},
		{"3 per 2 seconds", NewRateLimitWithWeight(2*time.Second, 3, 1), 1.5},
		{"3 set on the limiter", GetRateLimiterWithWeight(rate.NewLimiter(3, 1), 1), 3},
		{"1.1 set on the limiter", GetRateLimiterWithWeight(rate.NewLimiter(1.1, 1), 1), 1.1},
		{"0.9 set on the limiter", GetRateLimiterWithWeight(rate.NewLimiter(0.9, 1), 3), 0.9},
		{"0.1 set on the limiter", GetRateLimiterWithWeight(rate.NewLimiter(0.1, 1), 3), 0.1},
		{"unrestricted", NewRateLimitWithWeight(time.Second, 0, 1), rate.Inf},
	} {
		assert.Equalf(t, tc.want, tc.limiter.Limit(), "Limit should report the budget of %s exactly", tc.name)
	}
}

func TestRateLimiterWithWeightSharesBudgetWith(t *testing.T) {
	t.Parallel()
	shared, unrestricted := NewRateLimit(time.Second, 10), NewRateLimit(time.Second, 0)
	// Each group holds the endpoints drawing on one limiter: an endpoint shares a budget with every endpoint
	// of its own group, itself included, and with no other.
	groups := [][]*RateLimiterWithWeight{
		{GetRateLimiterWithWeight(shared, 1), GetRateLimiterWithWeight(shared, 1), GetRateLimiterWithWeight(shared, 5), GetRateLimiterWithWeight(shared, 5)},
		{GetRateLimiterWithWeight(unrestricted, 1), GetRateLimiterWithWeight(unrestricted, 5)},
		{NewRateLimitWithWeight(time.Second, 10, 1)},
		{NewRateLimitWithWeight(time.Second, 10, 5)},
		{NewRateLimitWithWeight(time.Second, 3, 5)},
		{NewRateLimitWithWeight(time.Second, 20, 1)},
		{NewRateLimitWithWeight(time.Second, 20, 5)},
		{NewRateLimitWithWeight(time.Second, 0, 1)},
	}
	for i, group := range groups {
		for x, endpoint := range group {
			for j, others := range groups {
				for y, other := range others {
					assert.Equalf(t, i == j, endpoint.SharesBudgetWith(other), "endpoint %d of group %d sharing with endpoint %d of group %d should be %t", x, i, y, j, i == j)
				}
			}
		}
	}
	assert.False(t, groups[0][0].SharesBudgetWith(RateLimitNotRequired), "a limiter should not share a budget with the no-op limiter")
	assert.False(t, RateLimitNotRequired.SharesBudgetWith(groups[0][0]), "the no-op limiter should not share a budget with a limiter")
	assert.True(t, RateLimitNotRequired.SharesBudgetWith(RateLimitNotRequired), "the no-op limiter should share its absent budget with itself")
}

func TestRateLimiterWithWeightReadsLeaveTheBudget(t *testing.T) {
	t.Parallel()
	l := rate.NewLimiter(rate.Every(time.Hour), 1)
	r := GetRateLimiterWithWeight(l, 5)
	r.Limit()
	r.SharesBudgetWith(r)
	assert.Equal(t, rate.Every(time.Hour), l.Limit(), "reading the budget should not change its rate")
	assert.Equal(t, 1, l.Burst(), "reading the budget should not change its burst")
	assert.True(t, l.Allow(), "reading the budget should not spend it")
}

func TestNewRateLimitWithWeight(t *testing.T) {
	t.Parallel()

	r := NewRateLimitWithWeight(time.Second, 10, 5)
	require.NotNil(t, r, "limiter must not be nil")
	assert.Equal(t, Weight(5), r.weight, "weight should be 5")
	assert.Equal(t, rate.Limit(10), r.limiter.Limit(), "limit should be 10 per second")
}

func TestNewWeightedRateLimitByDuration(t *testing.T) {
	t.Parallel()

	r := NewWeightedRateLimitByDuration(time.Second)
	require.NotNil(t, r, "limiter must not be nil")
	assert.Equal(t, Weight(1), r.weight, "weight should be 1")
	assert.Equal(t, rate.Limit(1), r.limiter.Limit(), "limit should be 1 per second")
}

func TestGetRateLimiterWithWeight(t *testing.T) {
	t.Parallel()

	r := rate.NewLimiter(rate.Limit(10), 1)
	weighted := GetRateLimiterWithWeight(r, 5)
	require.NotNil(t, weighted, "weighted limiter must not be nil")
	assert.Equal(t, Weight(5), weighted.weight, "weight should be 5")
	assert.Equal(t, r, weighted.limiter, "should reference same limiter")
	assert.Equal(t, Weight(5), weighted.Weight(), "weight should match the configured request cost")
	assert.Zero(t, (*RateLimiterWithWeight)(nil).Weight(), "nil limiter weight should be zero")
}

func TestNewBasicRateLimit(t *testing.T) {
	t.Parallel()

	defs := NewBasicRateLimit(time.Second, 10, 5)
	require.NotNil(t, defs, "definitions must not be nil")
	require.Len(t, defs, 3, "must have 3 definitions")

	for _, key := range []EndpointLimit{Unset, Auth, UnAuth} {
		r, ok := defs[key]
		require.Truef(t, ok, "must have definition for %v", key)
		assert.Equalf(t, Weight(5), r.weight, "weight should be 5 for %v", key)
		assert.Equalf(t, rate.Limit(10), r.limiter.Limit(), "limit should be 10 per second for %v", key)
	}

	assert.Same(t, defs[Unset], defs[Auth], "Unset and Auth should be same instance")
	assert.Same(t, defs[Auth], defs[UnAuth], "Auth and UnAuth should be same instance")
}

func TestCancelAll(t *testing.T) {
	t.Parallel()

	reservations := make([]*rate.Reservation, 0, 2)
	cancelAll(reservations, time.Now())

	r := rate.NewLimiter(rate.Limit(1), 1)
	tn := time.Now()
	reservations = append(reservations, r.ReserveN(tn, 1))
	require.Equal(t, 0.0, r.TokensAt(tn), "must have zero tokens remaining")
	reservations = append(reservations, r.ReserveN(tn, 1))
	require.Equal(t, time.Second, reservations[1].DelayFrom(tn), "second reservation must have 1 second delay")
	require.Equal(t, -1.0, r.TokensAt(tn), "must have negative tokens remaining")
	cancelAll(reservations, tn)
	require.Equal(t, 1.0, r.TokensAt(tn), "must have 1 token remaining after cancellation")
}

func TestDurationFromTokens(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		tokens float64
		limit  rate.Limit
		want   time.Duration
	}{
		{
			name:   "no deficit",
			tokens: 0,
			limit:  60,
			want:   0,
		},
		{
			name:   "fraction of a token",
			tokens: 0.5,
			limit:  1,
			want:   500 * time.Millisecond,
		},
		{
			name:   "one token at sixty per second",
			tokens: 1,
			limit:  60,
			want:   16666666 * time.Nanosecond,
		},
		{
			name:   "two tokens at sixty per second",
			tokens: 2,
			limit:  60,
			want:   33333333 * time.Nanosecond,
		},
		{
			name:   "duration beyond a second",
			tokens: 200,
			limit:  60,
			want:   3333333333 * time.Nanosecond,
		},
		{
			name:   "unlimited limiter needs no time",
			tokens: 5,
			limit:  rate.Inf,
			want:   0,
		},
		{
			name:   "zero limit is unbounded",
			tokens: 1,
			limit:  0,
			want:   time.Duration(math.MaxInt64),
		},
		{
			name:   "negative limit is unbounded",
			tokens: 1,
			limit:  -1,
			want:   time.Duration(math.MaxInt64),
		},
		{
			name:   "overflow clamps to the maximum duration",
			tokens: 1e19,
			limit:  1,
			want:   time.Duration(math.MaxInt64),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			assert.Equal(t, tc.want, durationFromTokens(tc.tokens, tc.limit),
				"delay should match the token deficit at the configured limit")
		})
	}
}

func TestPendingDelayLocked(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name   string
		limit  rate.Limit
		burst  int
		weight Weight
		want   time.Duration
	}{
		{
			name:   "weight matches available tokens",
			limit:  1,
			burst:  1,
			weight: 1,
			want:   0,
		},
		{
			name:   "surplus tokens need no delay",
			limit:  1,
			burst:  5,
			weight: 1,
			want:   0,
		},
		{
			name:   "two missing tokens at one per second",
			limit:  1,
			burst:  1,
			weight: 3,
			want:   2 * time.Second,
		},
		{
			name:   "two missing tokens at sixty per second",
			limit:  60,
			burst:  1,
			weight: 3,
			want:   33333333 * time.Nanosecond,
		},
		{
			name:   "extreme rate truncates to zero",
			limit:  1.08e10,
			burst:  1,
			weight: 11,
			want:   0,
		},
		{
			name:   "unlimited limiter needs no delay",
			limit:  rate.Inf,
			burst:  1,
			weight: 5,
			want:   0,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			r := GetRateLimiterWithWeight(rate.NewLimiter(tc.limit, tc.burst), tc.weight)
			assert.Equal(t, tc.want, r.pendingDelayLocked(time.Now()),
				"pending delay should match the missing capacity at the configured limit")
		})
	}
}

func TestRateLimitRejectedRequestRestoresCapacity(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name    string
		actions int
		weight  Weight
	}{
		{name: "sixty per second", actions: 60, weight: 3},
		{name: "large weight", actions: 60, weight: 200},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			limiter := NewRateLimit(time.Second, tc.actions)
			weighted := GetRateLimiterWithWeight(limiter, tc.weight)
			single := GetRateLimiterWithWeight(limiter, 1)
			ctx := WithDelayNotAllowed(t.Context())
			at := time.Now()

			require.ErrorIs(t, weighted.RateLimit(ctx), ErrDelayNotAllowed,
				"a request that needs a delay must be refused when delays are not allowed")
			assert.InDelta(t, 1, limiter.TokensAt(at), 1e-9,
				"a refused request should leave the limiter's capacity untouched")
			// Long enough for one token's delay but not for the whole request's.
			deadlineCtx, cancel := context.WithTimeout(t.Context(), 25*time.Millisecond)
			defer cancel()
			require.ErrorIs(t, weighted.RateLimit(deadlineCtx), context.DeadlineExceeded,
				"a request whose delay exceeds its deadline must be refused")
			assert.InDelta(t, 1, limiter.TokensAt(at), 1e-9,
				"a request refused for its deadline should leave the limiter's capacity untouched")
			require.NoError(t, single.RateLimit(ctx),
				"an unrelated weight-1 request must still be admitted without delay")
			waitCtx, cancelWait := context.WithTimeout(t.Context(), time.Minute)
			defer cancelWait()
			require.NoError(t, single.RateLimit(waitCtx),
				"a request whose deadline allows its delay must wait and be admitted")
		})
	}
}

func TestRateLimitAdmittedRequestConsumesCapacity(t *testing.T) {
	t.Parallel()

	synctest.Test(t, func(t *testing.T) { //nolint:thelper,nolintlint // false positive
		limiter := NewRateLimit(time.Hour, 1)
		weighted := GetRateLimiterWithWeight(limiter, 1)
		ctx := WithDelayNotAllowed(t.Context())
		require.NoError(t, weighted.RateLimit(ctx), "first request must be admitted without delay")
		require.ErrorIs(t, weighted.RateLimit(ctx), ErrDelayNotAllowed,
			"an admitted request must retain its reservation")
	})
}

func TestRateLimitBarrierRejectedAdmissionRestoresCapacity(t *testing.T) {
	t.Parallel()

	contexts, err := NewRateLimitBarrierContexts(t.Context(), 2)
	require.NoError(t, err, "barrier contexts must be created")

	// Weight exceeds the burst, so the group cannot be admitted and the peer's reservation must be
	// fully restored instead of leaving its capacity consumed.
	peer := NewRateLimitWithWeight(time.Second, 60, 1)
	weighted := NewRateLimitWithWeight(time.Second, 60, 3)
	at := time.Now()
	errs := make(chan error, 2)
	go func() { errs <- peer.RateLimit(contexts[0]) }()
	go func() { errs <- weighted.RateLimit(contexts[1]) }()
	require.ErrorIs(t, <-errs, ErrDelayNotAllowed, "group admission must be refused")
	require.ErrorIs(t, <-errs, ErrDelayNotAllowed, "group admission must be refused")
	assert.InDelta(t, 1, peer.limiter.TokensAt(at), 1e-9,
		"a refused group admission should leave the peer's capacity untouched")
	assert.InDelta(t, 1, weighted.limiter.TokensAt(at), 1e-9,
		"a refused group admission should leave the weighted participant's capacity untouched")
	require.True(t, weighted.m.TryLock(), "a refused group admission must release the weighted participant's limiter")
	weighted.m.Unlock()
}

func TestInitiateRateLimit(t *testing.T) {
	t.Parallel()

	var r *Requester
	err := r.InitiateRateLimit(t.Context(), Unset)
	assert.ErrorIs(t, err, ErrRequestSystemIsNil, "should return correct error")

	r = &Requester{}
	r.disableRateLimiter.Store(true)
	err = r.InitiateRateLimit(t.Context(), Unset)
	assert.NoError(t, err, "should not error when rate limiter is disabled")
	contexts, err := NewRateLimitBarrierContexts(t.Context(), 2)
	require.NoError(t, err)
	errs := make(chan error, 2)
	go func() { errs <- r.InitiateRateLimit(contexts[0], Unset) }()
	require.Never(t, func() bool { return len(errs) != 0 }, 10*time.Millisecond, time.Millisecond,
		"disabled limiter participant must wait for its peer")
	go func() { errs <- r.InitiateRateLimit(contexts[1], Unset) }()
	require.NoError(t, <-errs, "disabled limiter barrier participant must not error")
	require.NoError(t, <-errs, "disabled limiter barrier participant must not error")

	r.disableRateLimiter.Store(false)
	err = r.InitiateRateLimit(t.Context(), Unset)
	assert.ErrorContains(t, err, "nil pointer: request.RateLimitDefinitions", "should return correct error when limiter is nil")

	r.limiter = NewBasicRateLimit(time.Second, 10, 1)
	err = r.InitiateRateLimit(t.Context(), Unset)
	assert.NoError(t, err, "should not error on valid rate limit initiation")

	t.Run("disabled limiter refuses an endpoint without a limiter", func(t *testing.T) {
		t.Parallel()
		r := &Requester{limiter: RateLimitDefinitions{Unset: NewRateLimitWithWeight(time.Second, 10, 1), Auth: nil}}
		r.disableRateLimiter.Store(true)
		require.NoError(t, r.InitiateRateLimit(t.Context(), Unset), "InitiateRateLimit must not error for an endpoint with a limiter")
		assert.ErrorIs(t, r.InitiateRateLimit(t.Context(), Auth), common.ErrNilPointer, "InitiateRateLimit should refuse an endpoint whose limiter is nil")
		ctx, cancel := context.WithTimeout(t.Context(), time.Second)
		defer cancel()
		contexts, err := NewRateLimitBarrierContexts(ctx, 2)
		require.NoError(t, err, "NewRateLimitBarrierContexts must not error")
		assert.ErrorIs(t, r.InitiateRateLimit(contexts[0], EndpointLimit(99)), common.ErrNilPointer, "InitiateRateLimit should refuse an endpoint without a limiter before joining its barrier")
	})
}
