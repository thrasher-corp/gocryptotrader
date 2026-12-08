package deribit

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
)

func TestGetCancelOnDisconnect(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetCancelOnDisconnect(t.Context())
		require.NoError(t, err, "GetCancelOnDisconnect must not error")
		assert.Equal(t, CancelOnDisconnectScopeAccount, result.Scope, "GetCancelOnDisconnect should return the account scope")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.GetCancelOnDisconnect(t.Context())
		require.NoError(t, err, "GetCancelOnDisconnect must not error")
		if e.HTTPRecording {
			return
		}
		assert.Equal(t, &CancelOnDisconnectResponse{Scope: CancelOnDisconnectScopeAccount}, result, "GetCancelOnDisconnect should decode the account's setting")
	})

	_, err := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GetCancelOnDisconnect(t.Context())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetCancelOnDisconnect should reject a null result")
	_, err = newUnavailableServerExchange(t).GetCancelOnDisconnect(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetCancelOnDisconnect should return the request failure")
}

func TestValidateCancelOnDisconnectScope(t *testing.T) {
	t.Parallel()
	for _, scope := range []string{"", CancelOnDisconnectScopeConnection, CancelOnDisconnectScopeAccount} {
		t.Run(subtestName(scope), func(t *testing.T) {
			t.Parallel()
			assert.NoErrorf(t, validateCancelOnDisconnectScope(scope), "validateCancelOnDisconnectScope should accept scope %q", scope)
		})
	}
	assert.ErrorIs(t, validateCancelOnDisconnectScope("Account"), errInvalidCancelOnDisconnectScope, "validateCancelOnDisconnectScope should reject a scope Deribit does not document")
}
