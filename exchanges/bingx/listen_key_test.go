package bingx

import (
	"context"
	"io"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
)

func TestGenerateListenKey(t *testing.T) {
	t.Parallel()
	ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method, "method should be POST")
		assert.Equal(t, testAPIKey, r.Header.Get(keyHeader), "API key header should be sent")
		_, _ = io.WriteString(w, `{"listenKey":""}`)
	})
	_, err := ex.GenerateListenKey(t.Context())
	assert.ErrorIs(t, err, errListenKeyEmpty, "GenerateListenKey should reject an empty key")

	ex = newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"code":100413,"msg":"Incorrect apiKey"}`)
	})
	_, err = ex.GenerateListenKey(t.Context())
	assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "GenerateListenKey should return a refused key's error")

	t.Run("reply without a body", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, func(http.ResponseWriter, *http.Request) {})
		key, err := ex.GenerateListenKey(t.Context())
		require.ErrorIs(t, err, common.ErrNoResponse, "GenerateListenKey must error for a reply without a key")
		assert.Empty(t, key, "GenerateListenKey should return no key")
	})

	testListenKeyBudget(t, generateListenKeyRate, func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GenerateListenKey(ctx)
		return err
	})

	if e.HTTPRecording {
		t.Skip("the recorded replies are checked in mock mode")
	}
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	key, err := e.GenerateListenKey(t.Context())
	if mockTests {
		require.NoError(t, err, "GenerateListenKey must not error")
		assert.Equal(t, "YOUR_LISTEN_KEY", key, "GenerateListenKey should return the documented key")
	} else {
		requireNoErrorWithoutReplyData(t, err, "GenerateListenKey must not error")
		assert.NotEmpty(t, key, "GenerateListenKey should return a key")
	}
}

func Test_generateListenKey(t *testing.T) {
	t.Parallel()
	spot := newTestListenKeyServer(t)
	coinMargined := newTestListenKeyServer(t)
	ex := newWebsocketTestExchange(t, testWebsocketAuthenticated)
	require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
	testRESTEndpoints(t, ex, spot.URL)
	require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestCoinMargined.String(), coinMargined.URL), "SetRunningURL must not error")

	key, err := ex.generateListenKey(t.Context(), exchange.RestCoinMargined)
	require.NoError(t, err, "generateListenKey must not error")
	assert.Equal(t, testListenKey+"-1", key, "generateListenKey should return the key the product's REST host created")
	created, _ := coinMargined.counts()
	assert.Equal(t, 1, created, "generateListenKey should create the key through the product's REST host")
	created, _ = spot.counts()
	assert.Zero(t, created, "generateListenKey should create no key through another REST host")

	coinMargined.setReplies(`{"code":0,"msg":"","data":{"listenKey":"enveloped"}}`, "")
	key, err = ex.generateListenKey(t.Context(), exchange.RestCoinMargined)
	require.NoError(t, err, "generateListenKey must not error for a key in a data member")
	assert.Equal(t, "enveloped", key, "generateListenKey should return a key sent in a data member")

	coinMargined.setReplies(`{"listenKey":""}`, "")
	_, err = ex.generateListenKey(t.Context(), exchange.RestCoinMargined)
	assert.ErrorIs(t, err, errListenKeyEmpty, "generateListenKey should reject an empty key")

	_, err = ex.generateListenKey(t.Context(), exchange.RestFutures)
	assert.ErrorIs(t, err, exchange.ErrEndpointPathNotFound, "generateListenKey should error for an unset endpoint")
}

// testListenKeyReplies are replies to extending or closing a listen key, with the error each gives. BingX documents a
// code 0 or an empty HTTP 200 as a success
var testListenKeyReplies = []struct {
	name   string
	status int
	body   string
	err    error
}{
	{name: "success", status: http.StatusOK, body: `{"code":0,"msg":"","data":{}}`},
	{name: "success with null data", status: http.StatusOK, body: `{"code":0,"msg":"","data":null}`},
	{name: "success without a body", status: http.StatusOK},
	{name: "no request parameters", status: http.StatusNoContent, err: common.ErrNoResponse},
	{name: "key that does not exist", status: http.StatusNotFound, err: request.ErrBadStatus},
	{name: "error code", status: http.StatusOK, body: `{"code":100413,"msg":"Incorrect apiKey"}`, err: errAPIResponse},
}

// testListenKeyBudget checks that a listen key request takes its own endpoint's budget and no other's, as BingX counts
// each endpoint's requests apart
func testListenKeyBudget(t *testing.T, own request.EndpointLimit, send func(context.Context, *Exchange) error) {
	t.Helper()
	for _, tc := range []struct {
		name  string
		limit request.EndpointLimit
	}{
		{name: "creations", limit: generateListenKeyRate},
		{name: "extensions", limit: extendListenKeyRate},
		{name: "closings", limit: closeListenKeyRate},
	} {
		t.Run("budget of "+tc.name+" spent", func(t *testing.T) {
			t.Parallel()
			ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = io.WriteString(w, `{"code":0,"msg":"","data":{"listenKey":"k"}}`)
			})
			err := send(wrapperRefuseByRateLimit(t, ex, tc.limit), ex)
			if tc.limit == own {
				assert.ErrorIs(t, err, errRequestNotSent, "a request should wait for its own endpoint's budget")
				return
			}
			assert.NoError(t, err, "a request should not wait for another endpoint's budget")
		})
	}
}

func TestExtendListenKey(t *testing.T) {
	t.Parallel()
	assert.ErrorIs(t, e.ExtendListenKey(t.Context(), ""), errListenKeyEmpty, "ExtendListenKey should reject an empty key")

	for _, tc := range testListenKeyReplies {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodPut, r.Method, "method should be PUT")
				assert.Equal(t, "listenKey=k", r.URL.RawQuery, "the listen key should be sent")
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			assert.ErrorIs(t, ex.ExtendListenKey(t.Context(), "k"), tc.err, "ExtendListenKey should succeed for the replies BingX documents as a success alone")
		})
	}

	testListenKeyBudget(t, extendListenKeyRate, func(ctx context.Context, ex *Exchange) error { return ex.ExtendListenKey(ctx, "k") })

	t.Run("ended context", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		ex := newTestServerExchange(t, func(http.ResponseWriter, *http.Request) {})
		assert.ErrorIs(t, ex.ExtendListenKey(ctx, "k"), context.Canceled, "ExtendListenKey should end with its caller's context")
	})

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	if !mockTests || e.HTTPRecording {
		t.Skip("extending a listen key live needs a key from GenerateListenKey; TestGenerateListenKey covers it")
	}
	require.NoError(t, e.ExtendListenKey(t.Context(), "YOUR_LISTEN_KEY"), "ExtendListenKey must not error")
}

func Test_extendListenKey(t *testing.T) {
	t.Parallel()
	spot := newTestListenKeyServer(t)
	swap := newTestListenKeyServer(t)
	ex := newWebsocketTestExchange(t, testWebsocketAuthenticated)
	require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
	testRESTEndpoints(t, ex, spot.URL)
	require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestUSDTMargined.String(), swap.URL), "SetRunningURL must not error")

	require.NoError(t, ex.extendListenKey(t.Context(), exchange.RestUSDTMargined, testListenKey), "extendListenKey must not error")
	_, extended := swap.counts()
	assert.Equal(t, 1, extended, "extendListenKey should extend the key through the product's REST host")
	_, extended = spot.counts()
	assert.Zero(t, extended, "extendListenKey should extend no key through another REST host")

	swap.setReplies("", `{"code":100400,"msg":"listen key does not exist"}`)
	assert.ErrorIs(t, ex.extendListenKey(t.Context(), exchange.RestUSDTMargined, testListenKey), errAPIResponse, "extendListenKey should return a refused extension's error")
	assert.ErrorIs(t, ex.extendListenKey(t.Context(), exchange.RestUSDTMargined, ""), errListenKeyEmpty, "extendListenKey should reject an empty key")
	assert.ErrorIs(t, ex.extendListenKey(t.Context(), exchange.RestFutures, testListenKey), exchange.ErrEndpointPathNotFound, "extendListenKey should error for an unset endpoint")
	_, extended = swap.counts()
	assert.Equal(t, 2, extended, "extendListenKey should send nothing for an empty key or an unset endpoint")

	for _, ePath := range []exchange.URL{exchange.RestUSDTMargined, exchange.RestCoinMargined} {
		t.Run("reply without a body from "+ePath.String(), func(t *testing.T) {
			t.Parallel()
			ex := newTestServerExchange(t, func(http.ResponseWriter, *http.Request) {})
			assert.NoError(t, ex.extendListenKey(t.Context(), ePath, testListenKey), "extendListenKey should take an empty HTTP 200 as a success from each REST host")
		})
	}
}

func TestCloseListenKey(t *testing.T) {
	t.Parallel()
	assert.ErrorIs(t, e.CloseListenKey(t.Context(), ""), errListenKeyEmpty, "CloseListenKey should reject an empty key")

	for _, tc := range testListenKeyReplies {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodDelete, r.Method, "method should be DELETE")
				assert.Equal(t, "listenKey=k", r.URL.RawQuery, "the listen key should be sent")
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			assert.ErrorIs(t, ex.CloseListenKey(t.Context(), "k"), tc.err, "CloseListenKey should succeed for the replies BingX documents as a success alone")
		})
	}

	testListenKeyBudget(t, closeListenKeyRate, func(ctx context.Context, ex *Exchange) error { return ex.CloseListenKey(ctx, "k") })

	t.Run("ended context", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		ex := newTestServerExchange(t, func(http.ResponseWriter, *http.Request) {})
		assert.ErrorIs(t, ex.CloseListenKey(ctx, "k"), context.Canceled, "CloseListenKey should end with its caller's context")
	})

	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	if !mockTests || e.HTTPRecording {
		t.Skip("closing a live listen key would end other clients' account streams")
	}
	require.NoError(t, e.CloseListenKey(t.Context(), "YOUR_LISTEN_KEY"), "CloseListenKey must not error")
}
