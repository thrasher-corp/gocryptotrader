package coinbase

import (
	"context"
	"math"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"golang.org/x/time/rate"
)

// liftRateLimits has each of an exchange's rate limits admit every request at once, for an exchange connected to a mock
// websocket, which has no limits to keep to
func liftRateLimits(ex *Exchange) {
	for epl := range ex.rateLimits {
		ex.rateLimits[epl] = request.NewRateLimitWithWeight(0, 0, 1)
	}
}

// newCountingRateLimit returns a rate limit that admits more requests at once than a test sends, so a request taking it
// too often fails its count rather than waits, and a func returning how many requests it has admitted
func newCountingRateLimit() (limit *request.RateLimiterWithWeight, admitted func() int) {
	const burst = 100
	limiter := rate.NewLimiter(rate.Every(time.Hour), burst)
	return request.GetRateLimiterWithWeight(limiter, 1), func() int {
		return int(math.Round(burst - limiter.Tokens()))
	}
}

// newCountingDerivativesRateLimits returns a rate limit for each of the exchange's endpoint limits, each as
// newCountingRateLimit returns, and a func returning how many requests the gateway's non-matching limit, its ticker and
// order book limit and all the other limits together have admitted, in that order
func newCountingDerivativesRateLimits() (limits request.RateLimitDefinitions, admitted func() [3]int) {
	limits = newRateLimits()
	counts := make(map[any]func() int, len(limits))
	for epl := range limits {
		limits[epl], counts[epl] = newCountingRateLimit()
	}
	return limits, func() [3]int {
		var n [3]int
		for epl, count := range counts {
			switch epl {
			case derivativesNonMatchingEPL:
				n[0] += count()
			case derivativesTickerOrderBookEPL:
				n[1] += count()
			default:
				n[2] += count()
			}
		}
		return n
	}
}

// admittedSince returns what the limits admitted counts have admitted since they had admitted before
func admittedSince(admitted func() [3]int, before [3]int) [3]int {
	now := admitted()
	return [3]int{now[0] - before[0], now[1] - before[1], now[2] - before[2]}
}

// drainRateLimit takes every request a rate limit admits at once, so it admits no more without a wait
func drainRateLimit(t *testing.T, limit *request.RateLimiterWithWeight) {
	t.Helper()
	ctx := request.WithDelayNotAllowed(t.Context())
	// The bound fails a limit that never refuses rather than loop forever
	for range 1000 {
		if err := limit.RateLimit(ctx); err != nil {
			require.ErrorIs(t, err, request.ErrDelayNotAllowed, "the rate limit must refuse a request it cannot admit at once")
			return
		}
	}
	require.Fail(t, "the rate limit must stop admitting requests at once")
}

// derivativesRateLimitRefusal is a way one of the limits a ticker or order book request waits on refuses it: limit
// admits nothing more at once and either the context returned by context allows no wait or the wait would outlast the
// deadline the test gives the request. admitted is what the limits have admitted for the request once it is refused
type derivativesRateLimitRefusal struct {
	name     string
	limit    request.EndpointLimit
	admitted [3]int
	context  func(context.Context) context.Context
	err      error
}

// derivativesRateLimitRefusals returns the refusals of the non-matching limit and of the ticker and order book limit,
// each of a request that may not wait and of one whose wait would pass its deadline
func derivativesRateLimitRefusals() []derivativesRateLimitRefusal {
	limits := []struct {
		name     string
		limit    request.EndpointLimit
		admitted [3]int
	}{
		{"the non-matching limit", derivativesNonMatchingEPL, [3]int{0, 0, 0}},
		{"the ticker and order book limit", derivativesTickerOrderBookEPL, [3]int{1, 0, 0}},
	}
	refusals := make([]derivativesRateLimitRefusal, 0, 2*len(limits))
	for _, limit := range limits {
		refusals = append(refusals,
			derivativesRateLimitRefusal{limit.name + " cannot admit at once", limit.limit, limit.admitted, request.WithDelayNotAllowed, request.ErrDelayNotAllowed},
			derivativesRateLimitRefusal{limit.name + " cannot admit before the deadline", limit.limit, limit.admitted, func(ctx context.Context) context.Context { return ctx }, context.DeadlineExceeded},
		)
	}
	return refusals
}

func TestNewRateLimits(t *testing.T) {
	t.Parallel()
	first, second := newRateLimits(), newRateLimits()
	require.Len(t, first, len(rateLimits), "newRateLimits must cover every endpoint limit")
	for epl, limiter := range first {
		require.Containsf(t, second, epl, "newRateLimits must define endpoint limit %v each time", epl)
		require.Containsf(t, rateLimits, epl, "the shared rate limits must define endpoint limit %v", epl)
		assert.Falsef(t, limiter.SharesBudgetWith(second[epl]), "endpoint limit %v should have a budget of its own each time", epl)
		assert.Falsef(t, limiter.SharesBudgetWith(rateLimits[epl]), "endpoint limit %v should not draw on the budget every instance shares", epl)
		assert.Equalf(t, rateLimits[epl].Limit(), limiter.Limit(), "endpoint limit %v should keep the shared rate", epl)
		assert.Equalf(t, rateLimits[epl].Weight(), limiter.Weight(), "endpoint limit %v should keep the shared weight", epl)
	}

	t.Run("gives the gateway's ticker and order book methods one request a second of their own", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			limits := newRateLimits()
			tickerOrderBook := limits[derivativesTickerOrderBookEPL]
			require.NotNil(t, tickerOrderBook, "newRateLimits must define the ticker and order book limit")
			assert.Equal(t, rate.Limit(1), tickerOrderBook.Limit(), "the ticker and order book limit should admit one request a second")
			assert.Equal(t, request.Weight(1), tickerOrderBook.Weight(), "a ticker or order book request should take one request of the limit")
			for epl, limiter := range limits {
				if epl != derivativesTickerOrderBookEPL {
					assert.Falsef(t, tickerOrderBook.SharesBudgetWith(limiter), "the ticker and order book limit should not draw on endpoint limit %v's budget", epl)
					assert.Falsef(t, rateLimits[derivativesTickerOrderBookEPL].SharesBudgetWith(rateLimits[epl]), "the shared ticker and order book limit should not draw on the shared endpoint limit %v's budget", epl)
				}
			}
			ctx := request.WithDelayNotAllowed(t.Context())
			require.NoError(t, tickerOrderBook.RateLimit(ctx), "the ticker and order book limit must admit a first request at once")
			assert.ErrorIs(t, tickerOrderBook.RateLimit(ctx), request.ErrDelayNotAllowed, "the ticker and order book limit should admit no second request within the second")
			time.Sleep(time.Second)
			assert.NoError(t, tickerOrderBook.RateLimit(ctx), "the ticker and order book limit should admit another request a second later")
		})
	})
}

func TestDerivativesAttemptRateLimits(t *testing.T) {
	t.Parallel()
	t.Run("a ticker or order book request waits on the non-matching limit, then on their shared one", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, []request.EndpointLimit{derivativesNonMatchingEPL, derivativesTickerOrderBookEPL}, derivativesAttemptRateLimits(derivativesTickerOrderBookEPL), "derivativesAttemptRateLimits should return both limits, the shared one last")
	})
	t.Run("any other request waits on its own limit alone", func(t *testing.T) {
		t.Parallel()
		for epl := range newRateLimits() {
			if epl == derivativesTickerOrderBookEPL {
				continue
			}
			limit, ok := epl.(request.EndpointLimit)
			require.Truef(t, ok, "endpoint limit %v must be a request.EndpointLimit", epl)
			assert.Equalf(t, []request.EndpointLimit{limit}, derivativesAttemptRateLimits(limit), "derivativesAttemptRateLimits should return endpoint limit %v alone", epl)
		}
	})
}
