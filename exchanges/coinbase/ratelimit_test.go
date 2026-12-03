package coinbase

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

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
}
