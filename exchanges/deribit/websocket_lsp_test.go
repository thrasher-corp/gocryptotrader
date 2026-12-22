package deribit

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestWebsocketAPIGetLiquiditySupportProgramParticipantConfig(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetLiquiditySupportProgramParticipantConfig(t.Context())
		if requireAnsweredOnMerits(t, err, "WebsocketAPI.GetLiquiditySupportProgramParticipantConfig") {
			assert.NotNil(t, result, "WebsocketAPI.GetLiquiditySupportProgramParticipantConfig should return the participant's configuration")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetLiquiditySupportProgramParticipantConfig(t.Context())
		require.NoError(t, err, "WebsocketAPI.GetLiquiditySupportProgramParticipantConfig must not error")
		assert.Equal(t, testLiquiditySupportProgramParticipantConfigResponse(), result, "WebsocketAPI.GetLiquiditySupportProgramParticipantConfig should decode every field")
	})

	_, err := newTestExchange(t).WebsocketAPI().GetLiquiditySupportProgramParticipantConfig(t.Context())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.GetLiquiditySupportProgramParticipantConfig should error without an authenticated connection")
}

func TestWebsocketAPIGetLiquiditySupportProgramParticipants(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t)
		_, err := ex.WebsocketAPI().GetLiquiditySupportProgramParticipants(t.Context(), false)
		require.NoError(t, err, "WebsocketAPI.GetLiquiditySupportProgramParticipants must not error")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetLiquiditySupportProgramParticipants(t.Context(), false)
		require.NoError(t, err, "WebsocketAPI.GetLiquiditySupportProgramParticipants must not error")
		assert.Equal(t, testLiquiditySupportProgramParticipantsResponse(), result, "WebsocketAPI.GetLiquiditySupportProgramParticipants should decode every field")
	})

	t.Run("each participant's configuration requested", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("only the mock websocket lists the requests it receives")
		}
		ex, venue := newWebsocketTestExchange(t)
		venue.answerNext("private/get_lsp_participants", `{"result":{"participants":[]}}`)
		before := venue.requestCount()
		_, err := ex.WebsocketAPI().GetLiquiditySupportProgramParticipants(t.Context(), true)
		require.NoError(t, err, "WebsocketAPI.GetLiquiditySupportProgramParticipants must not error")
		assert.Equal(t, []string{`private/get_lsp_participants {"detailed":true}`}, venue.sentSince(before), "WebsocketAPI.GetLiquiditySupportProgramParticipants should ask for each participant's configuration")
	})

	_, err := newTestExchange(t).WebsocketAPI().GetLiquiditySupportProgramParticipants(t.Context(), false)
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.GetLiquiditySupportProgramParticipants should error without an authenticated connection")
}

func TestWebsocketAPIGetLiquiditySupportProgramParticipantsUsage(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetLiquiditySupportProgramParticipantsUsage(t.Context(), 0)
		require.NoError(t, err, "WebsocketAPI.GetLiquiditySupportProgramParticipantsUsage must not error")
		assert.NotZero(t, result.CooldownPeriod, "WebsocketAPI.GetLiquiditySupportProgramParticipantsUsage should return the cooldown period")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetLiquiditySupportProgramParticipantsUsage(t.Context(), mockLiquiditySupportProgramParticipantUserID)
		require.NoError(t, err, "WebsocketAPI.GetLiquiditySupportProgramParticipantsUsage must not error")
		assert.Equal(t, testLiquiditySupportProgramParticipantsUsageResponse(), result, "WebsocketAPI.GetLiquiditySupportProgramParticipantsUsage should decode every field")
	})

	_, err := newTestExchange(t).WebsocketAPI().GetLiquiditySupportProgramParticipantsUsage(t.Context(), mockLiquiditySupportProgramParticipantUserID)
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.GetLiquiditySupportProgramParticipantsUsage should error without an authenticated connection")
}

func TestWebsocketAPIGetLiquiditySupportProgramUsage(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetLiquiditySupportProgramUsage(t.Context())
		if requireAnsweredOnMerits(t, err, "WebsocketAPI.GetLiquiditySupportProgramUsage") {
			assert.NotNil(t, result, "WebsocketAPI.GetLiquiditySupportProgramUsage should return the participant's usage")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().GetLiquiditySupportProgramUsage(t.Context())
		require.NoError(t, err, "WebsocketAPI.GetLiquiditySupportProgramUsage must not error")
		assert.Equal(t, &LiquiditySupportProgramUsageResponse{CooldownPeriod: types.DurationMilliseconds(300000 * time.Millisecond), Groups: testLiquiditySupportProgramGroupUsage()}, result, "WebsocketAPI.GetLiquiditySupportProgramUsage should decode every field")
	})

	_, err := newTestExchange(t).WebsocketAPI().GetLiquiditySupportProgramUsage(t.Context())
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.GetLiquiditySupportProgramUsage should error without an authenticated connection")
}
