package coinbase

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
)

func TestGetAPIKeyPermissions(t *testing.T) { //nolint:tparallel // the live case runs before the cases on local servers
	t.Parallel()
	// The live case runs first, as the cases on local servers after it call the same method
	t.Run("returns the key's permissions", func(t *testing.T) {
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		resp, err := e.GetAPIKeyPermissions(t.Context())
		require.NoError(t, err, "GetAPIKeyPermissions must not error")
		if mockTests && !e.HTTPRecording {
			exp := &APIKeyPermissionsResponse{
				CanView:       true,
				CanTrade:      true,
				PortfolioUUID: "b87a2d3f-8a1e-49b3-a4ea-402d8c389aca",
				PortfolioType: "DEFAULT",
			}
			assert.Equal(t, exp, resp, "GetAPIKeyPermissions should decode every field")
		} else if !mockTests {
			assert.NotEmpty(t, resp.PortfolioUUID, "GetAPIKeyPermissions should return the key's portfolio")
		}
	})

	_, err := newJWTCheckingServerExchange(t, `null`).GetAPIKeyPermissions(t.Context())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetAPIKeyPermissions should error for a null response")
	_, err = newUnavailableServerExchange(t).GetAPIKeyPermissions(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetAPIKeyPermissions should return the request failure")
}
