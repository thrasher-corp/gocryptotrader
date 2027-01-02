package bitfinex

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/crypto"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/nonce"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/types"
)

const (
	// canManipulateRealOrders lets live and recording runs with credentials send requests needing write permission. They
	// place orders and submit funding offers, priced to rest away from the market, then cancel them; cancel every open
	// BTC/USD spot order, including any the tests did not place, and send a cancellation of every USD funding offer only
	// after finding the account holds none; update and cancel orders, and cancel funding offers, by IDs assumed unused, so
	// an order or offer of the account's with one would be updated or cancelled: liveForeignID, 2^52, and beside it, in
	// batch cancellations, 2^52+1; write settings and alerts, toggle whether taken funding is kept and transfer between
	// wallets, then send requests meant to reverse those changes, some of them even when the change failed; set a
	// position's funding type and collateral to their current values; and request deposit addresses, invoices and tokens.
	// Withdrawals, Thalex transfers, funding returns and position claims and increases are sent only as requests built to
	// be refused, as is auto-renewal, which is turned off again if it is accepted
	canManipulateRealOrders = false
	// testAPIKey and testAPISecret are placeholder credentials, which the mock responses and the test servers accept
	testAPIKey    = "mock-api-key"
	testAPISecret = "mock-api-secret"
	// testServerRequestLimit is the most requests a test server answers, more than any test sends one, so a pager no
	// longer advancing fails its test rather than hangs it
	testServerRequestLimit = 200
	// mockRequestTimeout bounds a paging call the recorded mock serves, for the same reason, as the tests share that
	// mock and so cannot count one test's requests
	mockRequestTimeout = 30 * time.Second
)

var e *Exchange

// newTestServerExchange returns an exchange, with placeholder credentials, whose REST requests the handler serves, for
// responses the mock recording cannot express, such as malformed payloads and errors
func newTestServerExchange(t *testing.T, handler http.Handler) *Exchange {
	t.Helper()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
	ex.Name = t.Name()
	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret})
	ex.SkipAuthCheck = true
	var requests atomic.Int64
	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if n := requests.Add(1); n > testServerRequestLimit {
			// Reported once, as a client that keeps sending would otherwise fill the test's log
			if n == testServerRequestLimit+1 {
				assert.Failf(t, "the test server should receive no more requests than its limit", "at most %d, not %s %s", testServerRequestLimit, r.Method, r.URL.Path)
			}
			http.Error(w, "too many requests", http.StatusBadRequest)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	require.NoError(t, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
	require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), server.URL), "SetRunningURL must not error")
	return ex
}

// newResponseServerExchange returns an exchange whose REST requests all receive one fixed response body
func newResponseServerExchange(t *testing.T, body string) *Exchange {
	t.Helper()
	return newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, err := w.Write([]byte(body))
		assert.NoError(t, err, "Writing the response should not error")
	}))
}

// newRefusingServerExchange returns an exchange whose first REST request receives a fixed response body and later
// ones an empty list, so a pager retrying the body's error returns without it rather than hangs its test
func newRefusingServerExchange(t *testing.T, body string) *Exchange {
	t.Helper()
	var requests atomic.Int64
	return newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reply := `[]`
		if requests.Add(1) == 1 {
			reply = body
		}
		_, err := w.Write([]byte(reply))
		assert.NoError(t, err, "Writing the response should not error")
	}))
}

// newUnavailableServerExchange returns an exchange whose REST requests all fail without a body Bitfinex would send
func newUnavailableServerExchange(t *testing.T) *Exchange {
	t.Helper()
	return newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
}

// mockRequestContext returns the test's context, ending after mockRequestTimeout when the recorded mock serves the test,
// so a pager no longer advancing fails rather than hangs it; live calls are left as long as Bitfinex's rate limits need
func mockRequestContext(t *testing.T) context.Context {
	t.Helper()
	if !mockTests {
		return t.Context()
	}
	ctx, cancel := context.WithTimeout(t.Context(), mockRequestTimeout)
	t.Cleanup(cancel)
	return ctx
}

// Live requests built to be refused hold one of these, so Bitfinex can refuse them without changing the account
const (
	// liveForeignID is meant to be no account's ID: it is far beyond the IDs in the recorded replies, and within the
	// integers JavaScript holds exactly
	liveForeignID uint64 = 1 << 52
	// liveInvalidAddress is not an address on any network
	liveInvalidAddress = "gct-live-test-invalid-address"
	// liveUnaffordableBitcoin is more bitcoin than will ever exist
	liveUnaffordableBitcoin = 21_000_001
	// liveUnaffordableDollars is a trillion US dollars, far more than any account holds
	liveUnaffordableDollars = 1e12
)

// liveUnlistedCurrency names no currency Bitfinex lists
var liveUnlistedCurrency = currency.NewCode("GCTLIVETEST")

// requestRefusalCodes are the codes Bitfinex's glossary gives for unknown, concurrency and configuration errors, failed
// authentication and a server not ready, and the maintenance error's 20060, none of which answers what a request asks
var requestRefusalCodes = []uint64{10000, 10008, 10050, 10100, 10111, 10112, 10113, 10114, 10200, 11000, 20060}

// requestRefusalNames name the same refusals as the glossary does, for an error reported without its code, beside the
// rate limit's name and an outage's
var requestRefusalNames = []string{
	"ERR_UNK", "ERR_CONCURRENCY", "ERR_CONF_FAIL", "ERR_AUTH_FAIL", "ERR_AUTH_PAYLOAD", "ERR_AUTH_SIG", "ERR_AUTH_HMAC",
	"ERR_AUTH_NONCE", "ERR_UNAUTH_FAIL", "ERR_READY", "ERR_RATE_LIMIT", "temporarily_unavailable",
}

// requestRefusalWords are words, in lower case, of the reasons Bitfinex gives for refusing a request's API key,
// permissions, nonce or rate, such as "apikey: digest invalid", "ratelimit: error" and its v1 endpoints' "Nonce is too
// small.", or for putting a request off, such as "Momentary balance check. Please wait few seconds and try the transfer
// again." and "Cannot evaluate your available balance, please try again"
var requestRefusalWords = []string{
	"apikey", "api key", "permission", "nonce", "ratelimit", "rate limit", "too many requests", "momentary balance check",
	"cannot evaluate your available balance", "transfer in progress",
}

// requireRefusedOnMerits requires the error a live request built to be refused returns to be Bitfinex refusing what the
// request asks. The error's text must hold none of requestRefusalWords, and the error must be a notification or wire
// reply reporting the request failed, which only the endpoint reading the request sends, or an error Bitfinex reports
// with a message, whose code is not one of requestRefusalCodes and no part of whose message between colons is one of
// requestRefusalNames. Bitfinex's answers to these requests are unrecorded, so the refusal is logged
func requireRefusedOnMerits(t *testing.T, err error, method string) {
	t.Helper()
	require.Errorf(t, err, "%s must be refused, as its live request is built to be refused", method)
	t.Logf("%s was refused: %v", method, err)
	reason := strings.ToLower(err.Error())
	for _, word := range requestRefusalWords {
		require.NotContainsf(t, reason, word, "%s must be refused for what it asks, not with one of requestRefusalWords", method)
	}
	if errors.Is(err, errNotificationFailed) || errors.Is(err, errFiatWithdrawalFailed) {
		return
	}
	var apiErr *APIError
	require.ErrorAsf(t, err, &apiErr, "%s must be refused by Bitfinex rather than fail without its answer", method)
	require.NotEmptyf(t, apiErr.Message, "%s must be refused with Bitfinex's reason", method)
	require.NotContainsf(t, requestRefusalCodes, apiErr.Code, "%s must be refused for what it asks, not with one of requestRefusalCodes", method)
	for part := range strings.SplitSeq(apiErr.Message, ":") {
		require.NotContainsf(t, requestRefusalNames, strings.TrimSpace(part), "%s must be refused for what it asks, not with one of requestRefusalNames", method)
	}
}

// requireRefusedAsUnknownOrder requires err, from a request naming an order by an ID assumed unused, to be Bitfinex
// refusing it on its merits as an order it does not know. Bitfinex's pages for cancelling and updating orders give no
// reply for one, so the words checked for, "Order not found", are taken from ccxt, which matches them as an unknown
// order; they are not verified live
func requireRefusedAsUnknownOrder(t *testing.T, err error, method string) {
	t.Helper()
	requireRefusedOnMerits(t, err, method)
	require.Containsf(t, strings.ToLower(err.Error()), "order not found", "%s must be refused as an order Bitfinex does not know", method)
}

// Replies a test server standing in for Bitfinex gives requests naming orders or offers it does not know, for which
// Bitfinex's pages for these endpoints give no reply; none is verified live. A refusal takes Bitfinex's error array,
// sent with HTTP 500, in the words ccxt matches as an unknown order, and the offer's mirrors them; a batch cancellation
// succeeds naming no order, as Cancel Orders (multiple) documents its data as the orders it cancelled
const (
	unknownOrderRefusal = `["error",10001,"Order not found."]`
	unknownOfferRefusal = `["error",10001,"Offer not found."]`
	noOrdersCancelled   = `[1568711312683,"oc_multi-req",null,null,[],null,"SUCCESS",null]`
)

// subtestName names a subtest after its case's string, which may be empty
func subtestName(s string) string {
	if s == "" {
		return "empty"
	}
	return s
}

// testSender checks what each REST sender does whatever it requests. It errors without an endpoint and waits for the lock
// another request's nonce holds, but not for one of its own. For a reply of null with HTTP 200, or an empty one
// with HTTP 204, it returns common.ErrNoResponse for an object result, leaves a list empty without an error and returns
// no error without a result
func testSender(t *testing.T, sender string, send func(ctx context.Context, ex *Exchange, result any) error) {
	t.Helper()
	t.Run("no endpoint", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		ex.API.Endpoints = ex.NewEndpoints()
		ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret})
		list := []float64{1.5}
		assert.ErrorIsf(t, send(ctx, ex, &list), exchange.ErrEndpointPathNotFound, "%s should error without an endpoint", sender)
	})
	t.Run("the lock a nonce takes", func(t *testing.T) {
		t.Parallel()
		ex := newResponseServerExchange(t, `[1.5]`)
		// A sender waiting for its own nonce's lock is late every time, as one on a slow host is not
		assert.Eventuallyf(t, func() bool {
			var list []float64
			start := time.Now()
			return send(t.Context(), ex, &list) == nil && len(list) == 1 && list[0] == 1.5 && time.Since(start) < request.DefaultMutexLockTimeout
		}, 5*time.Second, time.Millisecond, "%s should not wait for a lock of its own to run out, as another request could then send a later nonce first", sender)
		// More than once, as one slow send alone looks like one that waits
		for range 3 {
			start := time.Now()
			ex.Requester.GetNonce(nonce.UnixNano)
			require.NoErrorf(t, send(t.Context(), ex, nil), "%s must not error while another nonce holds the lock", sender)
			assert.GreaterOrEqualf(t, time.Since(start), request.DefaultMutexLockTimeout, "%s should wait for the lock another nonce holds", sender)
		}
	})
	for _, payload := range []struct {
		name   string
		status int
		body   string
	}{
		{name: "null", status: http.StatusOK, body: `null`},
		{name: "empty", status: http.StatusNoContent},
	} {
		t.Run(payload.name+" payload", func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int64
			ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				w.WriteHeader(payload.status)
				_, err := w.Write([]byte(payload.body))
				assert.NoError(t, err, "Writing the response should not error")
			}))
			var object *PlatformStatusResponse
			assert.ErrorIsf(t, send(t.Context(), ex, &object), common.ErrNoResponse, "%s should error for an object when the payload is %s", sender, payload.name)
			assert.Equalf(t, int64(1), requests.Load(), "%s should send a request for an object once", sender)
			var list []float64
			assert.NoErrorf(t, send(t.Context(), ex, &list), "%s should not error for a list when the payload is %s", sender, payload.name)
			assert.Emptyf(t, list, "%s should leave a list empty when the payload is %s", sender, payload.name)
			assert.Equalf(t, int64(2), requests.Load(), "%s should send a request for a list once", sender)
			assert.NoErrorf(t, send(t.Context(), ex, nil), "%s should not error without a result when the payload is %s", sender, payload.name)
			assert.Equalf(t, int64(3), requests.Load(), "%s should send a request without a result once", sender)
		})
	}
}

func TestSendHTTPRequest(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	for name, refusals := range map[string]int64{"requests with and without a body": 0, "a request with a body, refused once for its rate": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var posts atomic.Int64
			ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.Method {
				case http.MethodGet:
					assert.Equal(t, "/v2/ticker/tBTCUSD", r.URL.Path, "SendHTTPRequest should request the path under the version path")
					assert.Equal(t, "a=1", r.URL.RawQuery, "SendHTTPRequest should send the query string")
					assert.Empty(t, r.Header.Get("Content-Type"), "SendHTTPRequest should not send a content type without a body")
					assert.Empty(t, r.Header.Get("bfx-apikey"), "SendHTTPRequest should not sign the request")
				case http.MethodPost:
					assert.Equal(t, "/v2/calc/fx", r.URL.Path, "SendHTTPRequest should request the path under the version path")
					assert.Equal(t, "application/json", r.Header.Get("Content-Type"), "SendHTTPRequest should send a body as JSON")
					body, err := io.ReadAll(r.Body)
					if assert.NoError(t, err, "Reading the request body should not error") {
						assert.JSONEq(t, `{"ccy1":"BTC","ccy2":"USD"}`, string(body), "SendHTTPRequest should send the body, with a retry too")
					}
					if posts.Add(1) <= refusals {
						w.WriteHeader(http.StatusTooManyRequests)
						return
					}
				}
				_, err := w.Write([]byte(`[1.5]`))
				assert.NoError(t, err, "Writing the response should not error")
			}))
			var result []float64
			require.NoError(t, ex.SendHTTPRequest(t.Context(), tickerEPL, http.MethodGet, "ticker/tBTCUSD?a=1", nil, &result), "SendHTTPRequest must not error")
			assert.Equal(t, []float64{1.5}, result, "SendHTTPRequest should decode the response")
			require.NoError(t, ex.SendHTTPRequest(t.Context(), foreignExchangeRateEPL, http.MethodPost, "calc/fx", map[string]string{"ccy1": "BTC", "ccy2": "USD"}, &result), "SendHTTPRequest must not error with a body")
			assert.Equal(t, refusals+1, posts.Load(), "SendHTTPRequest should send a request once, and again only when it is refused for its rate")
		})
	}

	var result []float64
	err := newResponseServerExchange(t, `["error",10020,"symbol: invalid"]`).SendHTTPRequest(t.Context(), tickerEPL, http.MethodGet, "ticker/tBTCUSD", nil, &result)
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr, "SendHTTPRequest must return the error Bitfinex reports")
	assert.Equal(t, &APIError{Code: 10020, Message: "symbol: invalid"}, apiErr, "SendHTTPRequest should decode the reported error")
	err = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
		_, err := w.Write([]byte(`["error",10020,"symbol: invalid"]`))
		assert.NoError(t, err, "Writing the response should not error")
	})).SendHTTPRequest(t.Context(), tickerEPL, http.MethodGet, "ticker/tBTCUSD", nil, &result)
	require.ErrorAs(t, err, &apiErr, "SendHTTPRequest must return the error Bitfinex reports with an error status")
	assert.Equal(t, uint64(10020), apiErr.Code, "SendHTTPRequest should decode the error code reported with an error status")
	assert.NotErrorIs(t, err, request.ErrAuthRequestFailed, "SendHTTPRequest should not mark a public request's error as a signed one's")

	err = newUnavailableServerExchange(t).SendHTTPRequest(t.Context(), tickerEPL, http.MethodGet, "ticker/tBTCUSD", nil, &result)
	assert.ErrorIs(t, err, request.ErrBadStatus, "SendHTTPRequest should return a request failure without a reported error")
	assert.Error(t, e.SendHTTPRequest(t.Context(), tickerEPL, http.MethodPost, "calc/fx", make(chan int), &result), "SendHTTPRequest should error for a body that cannot be marshalled")

	testSender(t, "SendHTTPRequest", func(ctx context.Context, ex *Exchange, result any) error {
		return ex.SendHTTPRequest(ctx, tickerEPL, http.MethodGet, "ticker/tBTCUSD", nil, result)
	})
	for name, tc := range map[string]struct{ loaded, authenticated bool }{
		"on an exchange no config has loaded": {},
		"with authenticated support off":      {loaded: true},
		"with authenticated support on":       {loaded: true, authenticated: true},
	} {
		t.Run("without keys, "+name, func(t *testing.T) {
			t.Parallel()
			ex := newResponseServerExchange(t, `[1.5]`)
			ex.SetCredentials(&accounts.Credentials{})
			ex.SkipAuthCheck, ex.LoadedByConfig = false, tc.loaded
			ex.API.AuthenticatedSupport, ex.API.AuthenticatedWebsocketSupport = tc.authenticated, tc.authenticated
			var list []float64
			require.NoError(t, ex.SendHTTPRequest(t.Context(), tickerEPL, http.MethodGet, "ticker/tBTCUSD", nil, &list), "SendHTTPRequest must not need keys")
			assert.Equal(t, []float64{1.5}, list, "SendHTTPRequest should decode the response to a request without keys")
			ex.API.Endpoints = ex.NewEndpoints()
			assert.ErrorIs(t, ex.SendHTTPRequest(t.Context(), tickerEPL, http.MethodGet, "ticker/tBTCUSD", nil, &list), exchange.ErrEndpointPathNotFound, "SendHTTPRequest should error for its missing endpoint without keys too")
		})
	}
}

func TestSendAuthenticatedHTTPRequest(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	for name, refusals := range map[string]int{"requests with and without a body": 0, "a request with a body, refused once for its rate": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var nonces []int64
			var bodies []string
			var mu sync.Mutex
			account := &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret}
			ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, http.MethodPost, r.Method, "SendAuthenticatedHTTPRequest should send a POST request")
				assert.Equal(t, "/v2/auth/r/wallets", r.URL.Path, "SendAuthenticatedHTTPRequest should request the path under the version path")
				assert.Equal(t, "application/json", r.Header.Get("Content-Type"), "SendAuthenticatedHTTPRequest should send a JSON body")
				assert.Equal(t, "application/json", r.Header.Get("Accept"), "SendAuthenticatedHTTPRequest should ask for JSON")
				assert.Equal(t, account.Key, r.Header.Get("bfx-apikey"), "SendAuthenticatedHTTPRequest should send its account's API key")
				body, err := io.ReadAll(r.Body)
				if !assert.NoError(t, err, "Reading the request body should not error") {
					return
				}
				nonce := r.Header.Get("bfx-nonce")
				signature, err := crypto.GetHMAC(crypto.HashSHA512_384, []byte("/api/v2/auth/r/wallets"+nonce+string(body)), []byte(account.Secret))
				if assert.NoError(t, err, "GetHMAC should not error") {
					assert.Equal(t, hex.EncodeToString(signature), r.Header.Get("bfx-signature"), "SendAuthenticatedHTTPRequest should sign the path, nonce and body")
				}
				n, err := strconv.ParseInt(nonce, 10, 64)
				assert.NoError(t, err, "The nonce should be an integer")
				mu.Lock()
				nonces, bodies = append(nonces, n), append(bodies, string(body))
				refused := len(bodies) > 1 && len(bodies) <= 1+refusals
				mu.Unlock()
				if refused {
					w.WriteHeader(http.StatusTooManyRequests)
					return
				}
				_, err = w.Write([]byte(`[["exchange","BTC",1,0,1,null,null]]`))
				assert.NoError(t, err, "Writing the response should not error")
			}))
			var result json.RawMessage
			require.NoError(t, ex.SendAuthenticatedHTTPRequest(t.Context(), walletsEPL, "auth/r/wallets", nil, &result), "SendAuthenticatedHTTPRequest must not error")
			assert.JSONEq(t, `[["exchange","BTC",1,0,1,null,null]]`, string(result), "SendAuthenticatedHTTPRequest should decode the response")
			require.NoError(t, ex.SendAuthenticatedHTTPRequest(t.Context(), walletsEPL, "auth/r/wallets", map[string][]int{"id": {1, 2}}, &result), "SendAuthenticatedHTTPRequest must not error with a body")
			require.Equal(t, append([]string{`{}`}, slices.Repeat([]string{`{"id":[1,2]}`}, 1+refusals)...), bodies, "SendAuthenticatedHTTPRequest must send each request's body once, and again only when it is refused for its rate")
			assert.IsIncreasing(t, nonces, "SendAuthenticatedHTTPRequest should send increasing nonces, a retry's too")
			// A key keeps the largest nonce it has seen, and the nonces GCT signed with were the time in nanoseconds
			assert.Greater(t, nonces[0], time.Now().Add(-time.Hour).UnixNano(), "SendAuthenticatedHTTPRequest should send nanosecond nonces")
			// Serial, as it changes the account the server expects
			t.Run("an account in the context", func(t *testing.T) {
				account = &accounts.Credentials{Key: "other", Secret: "other-secret"}
				assert.NoError(t, ex.SendAuthenticatedHTTPRequest(accounts.DeployCredentialsToContext(t.Context(), account), walletsEPL, "auth/r/wallets", nil, nil), "SendAuthenticatedHTTPRequest should not error for an account in its context")
			})
		})
	}

	var result json.RawMessage
	err := newResponseServerExchange(t, `["error",10100,"apikey: invalid"]`).SendAuthenticatedHTTPRequest(t.Context(), walletsEPL, "auth/r/wallets", nil, &result)
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr, "SendAuthenticatedHTTPRequest must return the error Bitfinex reports")
	assert.Equal(t, &APIError{Code: 10100, Message: "apikey: invalid"}, apiErr, "SendAuthenticatedHTTPRequest should decode the reported error")
	err = newUnavailableServerExchange(t).SendAuthenticatedHTTPRequest(t.Context(), walletsEPL, "auth/r/wallets", nil, &result)
	assert.ErrorIs(t, err, request.ErrBadStatus, "SendAuthenticatedHTTPRequest should return a request failure without a reported error")
	assert.Error(t, newResponseServerExchange(t, `[]`).SendAuthenticatedHTTPRequest(t.Context(), walletsEPL, "auth/r/wallets", make(chan int), &result), "SendAuthenticatedHTTPRequest should error for a body that cannot be marshalled")

	unauthenticated := new(Exchange)
	require.NoError(t, testexch.Setup(unauthenticated), "Setup must not error")
	err = unauthenticated.SendAuthenticatedHTTPRequest(t.Context(), walletsEPL, "auth/r/wallets", nil, &result)
	assert.ErrorIs(t, err, exchange.ErrAuthenticationSupportNotEnabled, "SendAuthenticatedHTTPRequest should error without authentication support")

	testSender(t, "SendAuthenticatedHTTPRequest", func(ctx context.Context, ex *Exchange, result any) error {
		return ex.SendAuthenticatedHTTPRequest(ctx, walletsEPL, "auth/r/wallets", nil, result)
	})
}

func TestAPIErrorError(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err *APIError
		exp string
	}{
		"a code and message":       {err: &APIError{Code: 10020, Message: "symbol: invalid"}, exp: "10020 symbol: invalid"},
		"a message without a code": {err: &APIError{Message: "ERR_RATE_LIMIT"}, exp: "ERR_RATE_LIMIT"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, tc.err.Error(), "Error should give the code, if any, and the message of %+v", *tc.err)
		})
	}
}

func TestErrorTupleUnmarshalJSON(t *testing.T) {
	t.Parallel()
	testTupleDecode(t, "every position", `["s0",1001,"s2"]`, errorTuple{Event: "s0", Code: 1001, Message: "s2"})
	testTupleDecode(t, "the docs' example", `["error",10020,"symbol: invalid"]`, errorTuple{Event: "error", Code: 10020, Message: "symbol: invalid"})
	for name, tc := range map[string]struct {
		data string
		err  error
	}{
		"a code that is not a number": {data: `["error","code","message"]`, err: json.ErrTupleElementType},
		"an object":                   {data: `{"error":"ERR"}`, err: json.ErrTupleNotArray},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var e errorTuple
			assert.ErrorIsf(t, e.UnmarshalJSON([]byte(tc.data)), tc.err, "UnmarshalJSON should refuse %s", tc.data)
		})
	}
}

func TestResponseError(t *testing.T) { //nolint:tparallel // responseError is called again after the cases
	t.Parallel()

	// Serial, as responseError is called again after these cases
	for body, want := range map[string]error{
		`["error",10020,"symbol: invalid"]`:        &APIError{Code: 10020, Message: "symbol: invalid"},
		` ["error", 10114, "nonce: small"]`:        &APIError{Code: 10114, Message: "nonce: small"},
		`{"error":"ERR_RATE_LIMIT"}`:               &APIError{Message: "ERR_RATE_LIMIT"},
		`{"error":"ERR","message":"detail"}`:       &APIError{Message: "ERR: detail"},
		`{"error":"ERR","code":5,"message":"ERR"}`: &APIError{Code: 5, Message: "ERR"},
		`{"error":"ERR","code":-5}`:                &APIError{Message: "ERR"},
		`[1]`:                                      nil,
		`[["error",1,"nested"]]`:                   nil,
		`["tBTCUSD",1]`:                            nil,
		`{"id":1}`:                                 nil,
		`{"error":""}`:                             nil,
		``:                                         nil,
		`null`:                                     nil,
	} {
		t.Run(subtestName(body), func(t *testing.T) {
			assert.Equalf(t, want, responseError([]byte(body)), "responseError should report the error in %s", body)
		})
	}
	assert.ErrorIs(t, responseError([]byte(`["error","code","message"]`)), json.ErrTupleElementType, "responseError should report an error array it cannot decode")
	assert.ErrorIs(t, responseError([]byte(`["error",-1,"message"]`)), json.ErrTupleElementType, "responseError should report an error array whose code is not a Bitfinex code")
}

func TestDecodeResponse(t *testing.T) {
	t.Parallel()
	var result []int64
	assert.ErrorIs(t, decodeResponse(json.RawMessage(`[1]`), common.ErrNoResponse, &result), common.ErrNoResponse, "decodeResponse should return the request error without a reported one")
	// Serial, so the calls after it also check that it leaves nothing behind
	t.Run("a request error without a result", func(t *testing.T) {
		assert.ErrorIs(t, decodeResponse(nil, common.ErrNoResponse, nil), common.ErrNoResponse, "decodeResponse should return the request error without a result")
	})
	var apiErr *APIError
	assert.ErrorAs(t, decodeResponse(json.RawMessage(`["error",1,"x"]`), common.ErrNoResponse, &result), &apiErr, "decodeResponse should return the reported error over the request's")
	err := decodeResponse(json.RawMessage(`["error",10100,"apikey: digest invalid"]`), fmt.Errorf("%w: status 500", request.ErrAuthRequestFailed), &result)
	assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "decodeResponse should keep an authenticated request's failure")
	assert.ErrorAs(t, err, &apiErr, "decodeResponse should return the error Bitfinex reported for an authenticated request")
	require.NoError(t, decodeResponse(json.RawMessage(`[1,2]`), nil, &result), "decodeResponse must not error")
	assert.Equal(t, []int64{1, 2}, result, "decodeResponse should decode the body")
	assert.NoError(t, decodeResponse(json.RawMessage(`[1]`), nil, nil), "decodeResponse should not error without a result")
	assert.NoError(t, decodeResponse(nil, nil, &result), "decodeResponse should not error for an empty body")
	assert.Error(t, decodeResponse(json.RawMessage(`["x"]`), nil, &result), "decodeResponse should return a decoding error")

	t.Run("object payload", func(t *testing.T) {
		t.Parallel()
		var object *PlatformStatusResponse
		require.NoError(t, decodeResponse(json.RawMessage(`[1]`), nil, &object), "decodeResponse must not error for an object")
		assert.Equal(t, &PlatformStatusResponse{Operative: true}, object, "decodeResponse should decode the object")
	})
	for _, payload := range []struct {
		name string
		body json.RawMessage
	}{
		{name: "empty"},
		{name: "null", body: json.RawMessage(`null`)},
		{name: "null between spaces", body: json.RawMessage(` null `)},
	} {
		t.Run(payload.name+" payload", func(t *testing.T) {
			t.Parallel()
			var object *PlatformStatusResponse
			assert.ErrorIsf(t, decodeResponse(payload.body, nil, &object), common.ErrNoResponse, "decodeResponse should error for an object when the payload is %s", payload.name)
			var list []int64
			assert.NoErrorf(t, decodeResponse(payload.body, nil, &list), "decodeResponse should not error for a list when the payload is %s", payload.name)
			assert.Emptyf(t, list, "decodeResponse should leave a list empty when the payload is %s", payload.name)
			var invoices lightningNetworkInvoiceListResponse
			assert.NoErrorf(t, decodeResponse(payload.body, nil, &invoices), "decodeResponse should not error for a value when the payload is %s", payload.name)
			assert.Zerof(t, invoices, "decodeResponse should leave a value zero when the payload is %s", payload.name)
			assert.NoErrorf(t, decodeResponse(payload.body, nil, nil), "decodeResponse should not error without a result when the payload is %s", payload.name)
		})
	}
	for _, payload := range []struct {
		name string
		body json.RawMessage
	}{
		{name: "an object", body: json.RawMessage(`[1]`)},
		{name: "a null", body: json.RawMessage(`null`)},
	} {
		t.Run("typed nil result with "+payload.name+" payload", func(t *testing.T) {
			t.Parallel()
			want := json.Unmarshal(payload.body, (*PlatformStatusResponse)(nil))
			require.Errorf(t, want, "Decoding %s payload into a typed nil result must error", payload.name)
			assert.Equalf(t, want, decodeResponse(payload.body, nil, (*PlatformStatusResponse)(nil)), "decodeResponse should return the decoding error for a typed nil result with %s payload", payload.name)
		})
	}
}

func TestTimeParam(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "1700000000123", timeParam(time.UnixMilli(1700000000123)), "timeParam should format Unix milliseconds")
}

func TestSortParam(t *testing.T) {
	t.Parallel()
	// Serial, as sortParam is called again after these cases
	for sort, want := range map[int64]string{1: "1", -1: "-1"} {
		t.Run(strconv.FormatInt(sort, 10), func(t *testing.T) {
			got, err := sortParam(sort)
			require.NoErrorf(t, err, "sortParam must not error for %d", sort)
			assert.Equalf(t, want, got, "sortParam should format %d", sort)
		})
	}
	for _, sort := range []int64{0, 2, -2} {
		t.Run(strconv.FormatInt(sort, 10), func(t *testing.T) {
			t.Parallel()
			_, err := sortParam(sort)
			assert.ErrorIsf(t, err, errInvalidSort, "sortParam should refuse %d", sort)
		})
	}
}

func TestIsTradingSymbol(t *testing.T) {
	t.Parallel()
	for symbol, exp := range map[string]bool{"tBTCUSD": true, "tAVAX:USD": true, "tBTCF0:USTF0": true, "fUSD": false, "BTCUSD": false, "TBTCUSD": false, "t": false, "": false} {
		t.Run(subtestName(symbol), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, isTradingSymbol(symbol), "isTradingSymbol should report whether %q names a trading pair", symbol)
		})
	}
}

func TestIsFundingSymbol(t *testing.T) {
	t.Parallel()
	for symbol, exp := range map[string]bool{"fUSD": true, "fUST": true, "tBTCUSD": false, "USD": false, "FUSD": false, "f": false, "": false} {
		t.Run(subtestName(symbol), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, isFundingSymbol(symbol), "isFundingSymbol should report whether %q names a funding currency", symbol)
		})
	}
}

func TestSendNotificationRequest(t *testing.T) {
	t.Parallel()
	ex := newResponseServerExchange(t, `[1678987199,"oc-req",null,null,[1,null,2,"tBTCUSD"],null,"SUCCESS","Submitted"]`)
	resp, err := sendNotificationRequest[OrderResponse](t.Context(), ex, cancelOrderEPL, "auth/w/order/cancel", map[string]uint64{"id": 1})
	require.NoError(t, err, "sendNotificationRequest must not error")
	assert.Equal(t, &Notification[OrderResponse]{Time: types.Time(time.Unix(1678987199, 0)), Type: "oc-req", Data: OrderResponse{ID: 1, ClientOrderID: 2, Symbol: "tBTCUSD"}, Status: NotificationStatusSuccess, Text: "Submitted"}, resp, "sendNotificationRequest should decode the notification")

	_, err = sendNotificationRequest[OrderResponse](t.Context(), newResponseServerExchange(t, `[1678987199,"oc-req",null,null,null,null,"ERROR","Order not found."]`), cancelOrderEPL, "auth/w/order/cancel", nil)
	assert.ErrorIs(t, err, errNotificationFailed, "sendNotificationRequest should error for a failed notification")
	_, err = sendNotificationRequest[OrderResponse](t.Context(), newResponseServerExchange(t, `null`), cancelOrderEPL, "auth/w/order/cancel", nil)
	assert.ErrorIs(t, err, common.ErrNoResponse, "sendNotificationRequest should error for a null response")
	_, err = sendNotificationRequest[OrderResponse](t.Context(), newUnavailableServerExchange(t), cancelOrderEPL, "auth/w/order/cancel", nil)
	assert.ErrorIs(t, err, request.ErrBadStatus, "sendNotificationRequest should return the request failure")
}

func TestSetHistoryParams(t *testing.T) {
	t.Parallel()
	start, end := time.UnixMilli(1700000000000), time.UnixMilli(1700000100000)
	params := url.Values{}
	require.NoError(t, setHistoryParams(params, start, end, 25, -1), "setHistoryParams must not error")
	assert.Equal(t, url.Values{"start": {"1700000000000"}, "end": {"1700000100000"}, "limit": {"25"}, "sort": {"-1"}}, params, "setHistoryParams should set every parameter")
	params = url.Values{}
	require.NoError(t, setHistoryParams(params, time.Time{}, time.Time{}, 0, 0), "setHistoryParams must not error with nothing set")
	assert.Empty(t, params, "setHistoryParams should set no unset parameter")
	for _, tc := range []struct {
		name       string
		start, end time.Time
		exp        url.Values
	}{
		{name: "a start alone", start: start, exp: url.Values{"start": {"1700000000000"}}},
		{name: "an end alone", end: end, exp: url.Values{"end": {"1700000100000"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params := url.Values{}
			require.NoError(t, setHistoryParams(params, tc.start, tc.end, 0, 0), "setHistoryParams must not error")
			assert.Equal(t, tc.exp, params, "setHistoryParams should set the one time given")
		})
	}
	assert.ErrorIs(t, setHistoryParams(url.Values{}, end, start, 0, 0), common.ErrStartAfterEnd, "setHistoryParams should refuse a reversed window")
	assert.ErrorIs(t, setHistoryParams(url.Values{}, time.Time{}, time.Time{}, 0, 2), errInvalidSort, "setHistoryParams should refuse an invalid sort")
}

func TestNewHistoryBody(t *testing.T) {
	t.Parallel()
	start, end := time.UnixMilli(1700000000000), time.UnixMilli(1700000100000)
	body, err := newHistoryBody(start, end, 25, 1)
	require.NoError(t, err, "newHistoryBody must not error")
	assert.Equal(t, historyBody{Start: 1700000000000, End: 1700000100000, Limit: 25, Sort: 1}, body, "newHistoryBody should set every field")
	encoded, err := json.Marshal(historyBody{})
	require.NoError(t, err, "Marshal must not error")
	assert.Equal(t, "{}", string(encoded), "An unset history body should send no field")
	_, err = newHistoryBody(end, start, 0, 0)
	assert.ErrorIs(t, err, common.ErrStartAfterEnd, "newHistoryBody should refuse a reversed window")
	_, err = newHistoryBody(time.Time{}, time.Time{}, 0, -2)
	assert.ErrorIs(t, err, errInvalidSort, "newHistoryBody should refuse an invalid sort")
	beforeEpoch := time.UnixMilli(-1)
	_, err = newHistoryBody(beforeEpoch, time.Time{}, 0, 0)
	assert.ErrorIs(t, err, common.ErrTimeBeforeUnixEpoch, "newHistoryBody should refuse a start before 1970")
	_, err = newHistoryBody(time.Time{}, beforeEpoch, 0, 0)
	assert.ErrorIs(t, err, common.ErrTimeBeforeUnixEpoch, "newHistoryBody should refuse an end before 1970")

	// One bound each, as the window check, which comes first, passes a window with a bound unset
	tooEarly, tooLate := time.UnixMilli(math.MinInt64).Add(-time.Millisecond), time.UnixMilli(math.MaxInt64).Add(time.Millisecond)
	for _, tc := range []struct {
		name       string
		start, end time.Time
		err        error
	}{
		{name: "a start earlier than a Unix millisecond param holds", start: tooEarly, err: common.ErrTimeBeforeUnixEpoch},
		{name: "an end earlier than a Unix millisecond param holds", end: tooEarly, err: common.ErrTimeBeforeUnixEpoch},
		{name: "a start later than a Unix millisecond param holds", start: tooLate, err: common.ErrTimeTooLate},
		{name: "an end later than a Unix millisecond param holds", end: tooLate, err: common.ErrTimeTooLate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := newHistoryBody(tc.start, tc.end, 0, 0)
			assert.ErrorIsf(t, err, tc.err, "newHistoryBody should refuse %s", tc.name)
		})
	}
}
