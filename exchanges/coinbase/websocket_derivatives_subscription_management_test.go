package coinbase

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
)

func TestWebsocketAPISubscribe(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketAPI().Subscribe(t.Context(), nil)
	require.ErrorIs(t, err, errDerivativesChannelsRequired, "WebsocketAPI.Subscribe must refuse no channels")

	ex, _ := newDerivativesWebsocketTestExchange(t)
	channels := []string{"platform_state.public_methods_state"}
	subscribed, err := ex.WebsocketAPI().Subscribe(t.Context(), channels)
	require.NoError(t, err, "WebsocketAPI.Subscribe must not error")
	assert.Equal(t, channels, subscribed, "WebsocketAPI.Subscribe should return the channels subscribed")
	unsubscribed, err := ex.WebsocketAPI().Unsubscribe(t.Context(), channels)
	require.NoError(t, err, "WebsocketAPI.Unsubscribe must not error")
	assert.Equal(t, channels, unsubscribed, "WebsocketAPI.Unsubscribe should return the channels unsubscribed")

	_, err = newTestExchange(t).WebsocketAPI().Subscribe(t.Context(), channels)
	assert.ErrorIs(t, err, websocket.ErrNotConnected, "WebsocketAPI.Subscribe should error without the gateway's streams connected")
}

func TestWebsocketAPIUnsubscribe(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketAPI().Unsubscribe(t.Context(), nil)
	assert.ErrorIs(t, err, errDerivativesChannelsRequired, "WebsocketAPI.Unsubscribe should refuse no channels")
}

func TestWebsocketAPISubscribePrivate(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketAPI().SubscribePrivate(t.Context(), nil)
	require.ErrorIs(t, err, errDerivativesChannelsRequired, "WebsocketAPI.SubscribePrivate must refuse a nil request")
	_, err = e.WebsocketAPI().SubscribePrivate(t.Context(), &DerivativesPrivateSubscribeRequest{Channels: []string{"user.lock"}, Label: "seventeen-letters"})
	require.ErrorIs(t, err, errDerivativesSubscriptionLabelTooLong, "WebsocketAPI.SubscribePrivate must refuse a label longer than 16 characters")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ex, venue := newDerivativesWebsocketTestExchange(t)
	req := &DerivativesPrivateSubscribeRequest{Channels: []string{"user.lock"}, Label: "gct"}
	subscribed, err := ex.WebsocketAPI().SubscribePrivate(t.Context(), req)
	require.NoError(t, err, "WebsocketAPI.SubscribePrivate must not error")
	assert.Equal(t, req.Channels, subscribed, "WebsocketAPI.SubscribePrivate should return the channels subscribed")
	if mockTests {
		requests := venue.requestsFor("private/subscribe")
		require.Len(t, requests, 1, "the mock must receive the private subscription")
		assert.JSONEq(t, `{"channels":["user.lock"],"label":"gct"}`, string(requests[0].Params), "WebsocketAPI.SubscribePrivate should send the channels and label")
	}
	unsubscribed, err := ex.WebsocketAPI().UnsubscribePrivate(t.Context(), req.Channels)
	require.NoError(t, err, "WebsocketAPI.UnsubscribePrivate must not error")
	assert.Equal(t, req.Channels, unsubscribed, "WebsocketAPI.UnsubscribePrivate should return the channels unsubscribed")

	t.Run("sends a label of 16 characters", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, venue := newDerivativesWebsocketTestExchange(t)
		labelled := &DerivativesPrivateSubscribeRequest{Channels: []string{"user.lock"}, Label: "gct-sixteen-char"}
		subscribed, err := ex.WebsocketAPI().SubscribePrivate(t.Context(), labelled)
		require.NoError(t, err, "WebsocketAPI.SubscribePrivate must accept a label of 16 characters")
		assert.Equal(t, labelled.Channels, subscribed, "WebsocketAPI.SubscribePrivate should return the channels subscribed")
		if mockTests {
			requests := venue.requestsFor("private/subscribe")
			require.Len(t, requests, 1, "the mock must receive the private subscription")
			assert.JSONEq(t, `{"channels":["user.lock"],"label":"gct-sixteen-char"}`, string(requests[0].Params), "WebsocketAPI.SubscribePrivate should send the label whole")
		}
		_, err = ex.WebsocketAPI().UnsubscribePrivate(t.Context(), labelled.Channels)
		require.NoError(t, err, "WebsocketAPI.UnsubscribePrivate must not error")
	})

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	_, err = unauthenticated.WebsocketAPI().SubscribePrivate(t.Context(), req)
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.SubscribePrivate should refuse an unauthenticated connection")
}

func TestWebsocketAPIUnsubscribePrivate(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketAPI().UnsubscribePrivate(t.Context(), nil)
	assert.ErrorIs(t, err, errDerivativesChannelsRequired, "WebsocketAPI.UnsubscribePrivate should refuse no channels")
}

func TestWebsocketAPIUnsubscribeAll(t *testing.T) {
	t.Parallel()
	t.Run("sends on the gateway's streams", func(t *testing.T) {
		t.Parallel()
		ex, venue := newDedicatedDerivativesWebsocketTestExchange(t)
		require.NoError(t, ex.WebsocketAPI().UnsubscribeAll(t.Context()), "WebsocketAPI.UnsubscribeAll must not error")
		if mockTests {
			assert.Len(t, venue.requestsFor("public/unsubscribe_all"), 1, "WebsocketAPI.UnsubscribeAll should be sent on the gateway's streams")
			assert.Empty(t, venue.requestsFor("private/unsubscribe_all"), "WebsocketAPI.UnsubscribeAll should leave the gateway's private connection alone")
		}
	})
	t.Run("errors for a result other than ok", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock gateway websocket answers with the result this test needs")
		}
		ex, venue := newDerivativesWebsocketTestExchange(t)
		venue.override("public/unsubscribe_all", json.RawMessage(`{"result":"not ok"}`))
		assert.ErrorIs(t, ex.WebsocketAPI().UnsubscribeAll(t.Context()), errDerivativesUnexpectedResult, "WebsocketAPI.UnsubscribeAll should error for a result other than ok")
	})
}

func TestWebsocketAPIUnsubscribeAllPrivate(t *testing.T) {
	t.Parallel()
	t.Run("sends on the gateway's private connection", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, venue := newDedicatedDerivativesWebsocketTestExchange(t)
		require.NoError(t, ex.WebsocketAPI().UnsubscribeAllPrivate(t.Context()), "WebsocketAPI.UnsubscribeAllPrivate must not error")
		if mockTests {
			assert.Len(t, venue.requestsFor("private/unsubscribe_all"), 1, "WebsocketAPI.UnsubscribeAllPrivate should be sent on the gateway's private connection")
			assert.Empty(t, venue.requestsFor("public/unsubscribe_all"), "WebsocketAPI.UnsubscribeAllPrivate should leave the gateway's streams alone")
		}
	})
	t.Run("errors for a result other than ok", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock gateway websocket answers with the result this test needs")
		}
		ex, venue := newDerivativesWebsocketTestExchange(t)
		venue.override("private/unsubscribe_all", json.RawMessage(`{"result":"not ok"}`))
		assert.ErrorIs(t, ex.WebsocketAPI().UnsubscribeAllPrivate(t.Context()), errDerivativesUnexpectedResult, "WebsocketAPI.UnsubscribeAllPrivate should error for a result other than ok")
	})
	t.Run("refuses an unauthenticated connection", func(t *testing.T) {
		t.Parallel()
		unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
		assert.ErrorIs(t, unauthenticated.WebsocketAPI().UnsubscribeAllPrivate(t.Context()), errDerivativesWebsocketNotAuthenticated, "WebsocketAPI.UnsubscribeAllPrivate should refuse an unauthenticated connection")
	})
}
