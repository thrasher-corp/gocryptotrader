package deribit

import (
	"context"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
)

// testCancelOnDisconnectSetter checks that set, a REST cancel on disconnect setter named name, sends method with the
// account scope, rejects a result other than ok and returns a failed request's error; its live case calls set only
// when GetCancelOnDisconnect reports the account scope's setting already equal to enabled
func testCancelOnDisconnectSetter(t *testing.T, name, method string, enabled bool, set func(*Exchange, context.Context) error) {
	t.Helper()
	ex := newWrapperServerExchange(t, func(sent string, params json.RawMessage) string {
		assert.Equalf(t, method, sent, "%s should call %s", name, method)
		assert.JSONEqf(t, `{"scope":"account"}`, string(params), "%s should send the account scope, the only one Deribit accepts over HTTP", name)
		return `{"jsonrpc":"2.0","result":"ok"}`
	})
	assert.NoErrorf(t, set(ex, t.Context()), "%s should not error", name)

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the mock replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		setting, err := e.GetCancelOnDisconnect(t.Context())
		require.NoError(t, err, "GetCancelOnDisconnect must not error")
		require.Equal(t, CancelOnDisconnectScopeAccount, setting.Scope, "GetCancelOnDisconnect must report the account scope's setting")
		if setting.Enabled != enabled {
			t.Skipf("%s would change the account's setting", name)
		}
		assert.NoErrorf(t, set(e, t.Context()), "%s should not error", name)
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the mock replies are checked in mock mode")
		}
		assert.NoErrorf(t, set(e, t.Context()), "%s should not error", name)
	})

	err := set(newResponseServerExchange(t, `{"jsonrpc":"2.0","result":"failed"}`), t.Context())
	assert.ErrorIsf(t, err, errUnexpectedResult, "%s should reject a result other than ok", name)
	err = set(newUnavailableServerExchange(t), t.Context())
	assert.ErrorIsf(t, err, request.ErrBadStatus, "%s should return the request failure", name)
}

func TestEnableCancelOnDisconnect(t *testing.T) {
	t.Parallel()
	testCancelOnDisconnectSetter(t, "EnableCancelOnDisconnect", "private/enable_cancel_on_disconnect", true, (*Exchange).EnableCancelOnDisconnect)
}

func TestDisableCancelOnDisconnect(t *testing.T) {
	t.Parallel()
	testCancelOnDisconnectSetter(t, "DisableCancelOnDisconnect", "private/disable_cancel_on_disconnect", false, (*Exchange).DisableCancelOnDisconnect)
}

func TestGetCancelOnDisconnect(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]CancelOnDisconnectResponse{
		`"enabled":true`: {Enabled: true},
	})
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
