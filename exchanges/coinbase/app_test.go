package coinbase

import (
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// testAppLiveUnknownID is the nil UUID, which RFC 9562 sets apart from every generated UUID, so no payment method or
// transfer has it and a live request naming it is refused
const testAppLiveUnknownID = "00000000-0000-0000-0000-000000000000"

// appRequestRefusalIDs are the ids of the Coinbase App's errors that refuse or fail a request itself rather than answer
// what it asks for, by the App API's error reference: a missing parameter or a malformed request, refused credentials
// or scopes, an account verification not completed, a rate limit or an outage. Any other error is an answer, such as
// not_found for a resource no account holds, validation_error for a value the App refuses, or two_factor_required for
// a transfer over the account's limit
var appRequestRefusalIDs = []string{
	"param_required", "invalid_request", "personal_details_required", "identity_verification_required",
	"jumio_verification_required", "jumio_face_match_verification_required", "unverified_email", "authentication_error",
	"invalid_token", "revoked_token", "expired_token", "invalid_scope", "unauthorized", "rate_limit_exceeded",
	"resource_exhausted", "internal_server_error",
}

// requireAppRefusedOnMerits fails a live case built to be refused unless the Coinbase App refused its request with
// errors that answer it on its merits
func requireAppRefusedOnMerits(t *testing.T, err error, method string) {
	t.Helper()
	require.Errorf(t, err, "%s must be refused, as its request is built to be refused", method)
	appErrs, ok := errors.AsType[AppErrors](err)
	require.Truef(t, ok, "%s must return the Coinbase App's errors, not %v", method, err)
	require.NotEmptyf(t, appErrs, "%s must return the Coinbase App's errors", method)
	for i := range appErrs {
		require.NotContainsf(t, appRequestRefusalIDs, appErrs[i].ID, "%s must be refused on its merits rather than as a request", method)
	}
}

func TestApp(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	assert.Same(t, ex, ex.App().e, "App should return methods calling the API through the exchange")
}

func TestAppPageRequestParams(t *testing.T) {
	t.Parallel()
	params, err := (*AppPageRequest)(nil).params()
	require.NoError(t, err, "params must not error for a nil request")
	assert.Empty(t, params, "params should select the first page for a nil request")
	params, err = (&AppPageRequest{Limit: 100, Order: AppOrderAscending, StartingAfter: "a"}).params()
	require.NoError(t, err, "params must not error")
	assert.Equal(t, "limit=100&order=asc&starting_after=a", params.Encode(), "params should send every field")
	params, err = (&AppPageRequest{EndingBefore: "b"}).params()
	require.NoError(t, err, "params must not error")
	assert.Equal(t, "ending_before=b", params.Encode(), "params should send the ending cursor")

	_, err = (&AppPageRequest{Limit: appMaximumPageLimit + 1}).params()
	assert.ErrorIs(t, err, errInvalidLimit, "params should refuse a limit above the maximum")
	_, err = (&AppPageRequest{StartingAfter: "a", EndingBefore: "b"}).params()
	assert.ErrorIs(t, err, errAppPageCursors, "params should refuse both cursors")
	_, err = (&AppPageRequest{Order: "up"}).params()
	assert.ErrorIs(t, err, errInvalidAppOrder, "params should refuse an unknown order")
}

func TestListResponse(t *testing.T) {
	t.Parallel()
	page := listResponse(&AppResponse[[]string]{Data: []string{"a"}, Pagination: &AppPagination{NextURI: "/v2/accounts?starting_after=a"}, Warnings: []AppWarning{{ID: "deprecated"}}})
	assert.Equal(t, &AppListResponse[string]{Data: []string{"a"}, Pagination: AppPagination{NextURI: "/v2/accounts?starting_after=a"}, Warnings: []AppWarning{{ID: "deprecated"}}}, page, "listResponse should keep the data, cursor and warnings")
	assert.Equal(t, &AppListResponse[string]{Data: []string{"a"}}, listResponse(&AppResponse[[]string]{Data: []string{"a"}}), "listResponse should leave the cursor empty without pagination")
}

func TestSendPublicAppRequest(t *testing.T) {
	t.Parallel()
	t.Run("returns a public endpoint's response", func(t *testing.T) {
		t.Parallel()
		resp, err := sendPublicAppRequest[*AppServerTimeResponse](t.Context(), e.App(), "time", nil)
		require.NoError(t, err, "sendPublicAppRequest must not error")
		require.NotNil(t, resp.Data, "sendPublicAppRequest must return the response's data")
		if mockTests && !e.HTTPRecording {
			assert.Equal(t, types.Time(time.Unix(1792371725, 0)), resp.Data.Epoch, "sendPublicAppRequest should decode the response's data")
		} else if !mockTests {
			assert.WithinDuration(t, time.Now(), resp.Data.Epoch.Time(), time.Minute, "sendPublicAppRequest should return the current time")
		}
	})

	t.Run("sends the path and params without authentication", func(t *testing.T) {
		t.Parallel()
		limits := newRateLimits()
		limit, admitted := newCountingRateLimit()
		limits[appEPL] = limit
		ex := newRateLimitedServerExchange(t, limits, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, http.MethodGet, r.Method, "sendPublicAppRequest should send a GET request")
			assert.Equal(t, "/v2/prices/BTC-USD/spot?date=2026-10-19", r.URL.RequestURI(), "sendPublicAppRequest should request the path under the App API's with its params")
			assert.Empty(t, r.Header.Get("Authorization"), "sendPublicAppRequest should not authenticate")
			_, err := w.Write([]byte(`{"data":"a","pagination":{"limit":25},"warnings":[{"id":"deprecated"}]}`))
			assert.NoError(t, err, "Writing the response should not error")
		})
		// A request sent to the Exchange API's URL would reach the server under another path
		endpoint, err := ex.API.Endpoints.GetURL(exchange.RestSpotSupplementary)
		require.NoError(t, err, "GetURL must not error")
		require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpotSupplementary.String(), endpoint+"/exchange"), "SetRunningURL must not error")
		resp, err := sendPublicAppRequest[string](t.Context(), ex.App(), "prices/BTC-USD/spot", url.Values{"date": {"2026-10-19"}})
		require.NoError(t, err, "sendPublicAppRequest must not error")
		assert.Equal(t, &AppResponse[string]{Data: "a", Pagination: &AppPagination{Limit: 25}, Warnings: []AppWarning{{ID: "deprecated"}}}, resp, "sendPublicAppRequest should return the whole response")
		assert.Equal(t, 1, admitted(), "sendPublicAppRequest should wait on the App API's limit")
	})

	t.Run("returns the request failure without a response", func(t *testing.T) {
		t.Parallel()
		resp, err := sendPublicAppRequest[string](t.Context(), newUnavailableServerExchange(t).App(), "time", nil)
		assert.ErrorIs(t, err, request.ErrBadStatus, "sendPublicAppRequest should return the request failure")
		assert.Nil(t, resp, "sendPublicAppRequest should return no response with a failure")
	})

	t.Run("returns the API's error", func(t *testing.T) {
		t.Parallel()
		ex := newStatusServerExchange(t, http.StatusBadRequest, `{"error":"NOT_FOUND","message":"missing"}`)
		resp, err := sendPublicAppRequest[string](t.Context(), ex.App(), "prices/BTC-USD/spot", nil)
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "sendPublicAppRequest must return the API's error")
		assert.Equal(t, &APIError{ErrorType: "NOT_FOUND", Message: "missing"}, apiErr, "sendPublicAppRequest should return the error the API answered with")
		assert.Nil(t, resp, "sendPublicAppRequest should return no response with an error")
	})

	for name, status := range map[string]int{
		"returns no response for a null body": http.StatusOK,
		"returns no response for no content":  http.StatusNoContent,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := sendPublicAppRequest[[]string](t.Context(), newNoResponseServerExchange(t, status).App(), "currencies", nil)
			assert.ErrorIs(t, err, common.ErrNoResponse, "sendPublicAppRequest should return no response")
		})
	}
}

func TestSendAppRequest(t *testing.T) {
	t.Parallel()
	t.Run("returns a private endpoint's response", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		resp, err := sendAppRequest[*AppUserResponse](t.Context(), e.App(), http.MethodGet, "user", nil, nil)
		require.NoError(t, err, "sendAppRequest must not error")
		require.NotNil(t, resp.Data, "sendAppRequest must return the response's data")
		if mockTests && !e.HTTPRecording {
			assert.Equal(t, "9bd290f2-beed-52e5-84b7-2c36d961a161", resp.Data.ID, "sendAppRequest should decode the response's data")
		} else if !mockTests {
			assert.NotEmpty(t, resp.Data.ID, "sendAppRequest should return the user's ID")
		}
	})

	t.Run("sends the method, path, params and body with a JWT", func(t *testing.T) {
		t.Parallel()
		limits := newRateLimits()
		limit, admitted := newCountingRateLimit()
		limits[appEPL] = limit
		ex := newRateLimitedServerExchange(t, limits, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, http.MethodPost, r.Method, "sendAppRequest should send the method")
			assert.Equal(t, "/v2/accounts/a/addresses?limit=1", r.URL.RequestURI(), "sendAppRequest should request the path under the App API's with its params")
			token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
			if assert.True(t, ok, "sendAppRequest should send a bearer JWT") {
				jwt, err := parseTestJWT(token)
				assert.NoError(t, err, "sendAppRequest should sign the JWT with the signing key")
				uri, ok := jwt.Claims["uri"].(string)
				assert.True(t, ok, "sendAppRequest should bind the JWT to the request")
				assert.True(t, strings.HasSuffix(uri, "/v2/accounts/a/addresses"), "sendAppRequest should sign the JWT for the path it requests")
			}
			body, err := io.ReadAll(r.Body)
			assert.NoError(t, err, "Reading the request body should not error")
			assert.JSONEq(t, `{"name":"x"}`, string(body), "sendAppRequest should send the body")
			_, err = w.Write([]byte(`{"data":"a","pagination":{"limit":25},"warnings":[{"id":"deprecated"}]}`))
			assert.NoError(t, err, "Writing the response should not error")
		})
		resp, err := sendAppRequest[string](t.Context(), ex.App(), http.MethodPost, "accounts/a/addresses", url.Values{"limit": {"1"}}, map[string]string{"name": "x"})
		require.NoError(t, err, "sendAppRequest must not error")
		assert.Equal(t, &AppResponse[string]{Data: "a", Pagination: &AppPagination{Limit: 25}, Warnings: []AppWarning{{ID: "deprecated"}}}, resp, "sendAppRequest should return the whole response")
		assert.Equal(t, 1, admitted(), "sendAppRequest should wait on the App API's limit")
	})

	t.Run("returns the request failure without a response", func(t *testing.T) {
		t.Parallel()
		resp, err := sendAppRequest[string](t.Context(), newUnavailableServerExchange(t).App(), http.MethodGet, "user", nil, nil)
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "sendAppRequest should return the request failure as an authenticated request's")
		assert.Nil(t, resp, "sendAppRequest should return no response with a failure")
	})

	t.Run("returns the API's errors", func(t *testing.T) {
		t.Parallel()
		ex := newStatusServerExchange(t, http.StatusBadRequest, `{"errors":[{"id":"not_found","message":"missing"}]}`)
		resp, err := sendAppRequest[string](t.Context(), ex.App(), http.MethodGet, "accounts/a", nil, nil)
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "sendAppRequest should return the errors as an authenticated request's")
		var appErrs AppErrors
		require.ErrorAs(t, err, &appErrs, "sendAppRequest must return the API's errors")
		assert.Equal(t, AppErrors{{ID: "not_found", Message: "missing"}}, appErrs, "sendAppRequest should return the errors the API answered with")
		assert.Nil(t, resp, "sendAppRequest should return no response with an error")
	})

	for name, status := range map[string]int{
		"returns no response for a null body": http.StatusOK,
		"returns no response for no content":  http.StatusNoContent,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := sendAppRequest[[]string](t.Context(), newNoResponseServerExchange(t, status).App(), http.MethodGet, "accounts", nil, nil)
			assert.ErrorIs(t, err, common.ErrNoResponse, "sendAppRequest should return no response")
		})
	}
}
