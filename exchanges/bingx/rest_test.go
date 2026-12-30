package bingx

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"maps"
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
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	testutils "github.com/thrasher-corp/gocryptotrader/internal/testing/utils"
	"github.com/thrasher-corp/gocryptotrader/types"
)

const (
	testAPIKey    = "test-api-key"
	testAPISecret = "test-api-secret"
)

// livePositionStateCodes are the codes BingX documents for a margin adjustment the account's positions or balances
// cannot take: no position on the symbol (109420), a position not in isolated margin mode (101479), and too little
// margin or balance (101204, 101206, 101212, 101253)
var livePositionStateCodes = []int64{109420, 101479, 101204, 101206, 101212, 101253}

// requireAPIErrorCode requires err to be a BingX API error with one of codes
func requireAPIErrorCode(tb testing.TB, err error, codes ...int64) {
	tb.Helper()
	var apiErr *APIError
	require.ErrorAs(tb, err, &apiErr, "error must be a BingX API error")
	require.Containsf(tb, codes, apiErr.Code, "BingX must answer with one of codes %v", codes)
}

// requireNoErrorWithoutReplyData requires err to be nil, as require.NoError does, but reports a failure without err's
// text, which can quote the reply: a BingX API error by its code and message, and any other error by its type, those of
// the errors it wraps and the HTTP status badStatusCode finds in it
func requireNoErrorWithoutReplyData(tb testing.TB, err error, msg string) {
	tb.Helper()
	if err == nil {
		return
	}
	var failure string
	if apiErr, ok := errors.AsType[*APIError](err); ok {
		failure = (&APIError{Code: apiErr.Code, Message: apiErr.Message}).Error()
	} else {
		var errorTypes func(error) string
		errorTypes = func(err error) string {
			var wrapped []string
			switch u := err.(type) {
			case interface{ Unwrap() error }:
				wrapped = append(wrapped, errorTypes(u.Unwrap()))
			case interface{ Unwrap() []error }:
				for _, w := range u.Unwrap() {
					wrapped = append(wrapped, errorTypes(w))
				}
			}
			if len(wrapped) == 0 {
				return fmt.Sprintf("%T", err)
			}
			return fmt.Sprintf("%T(%s)", err, strings.Join(wrapped, ", "))
		}
		failure = errorTypes(err)
		if status, ok := badStatusCode(err); ok {
			failure += ", HTTP status " + strconv.Itoa(status)
		}
	}
	require.FailNow(tb, "Received unexpected error: "+failure, msg)
}

// logRecorder records what a test logs, which RecordFailures' recorder writes to the test it embeds
type logRecorder struct {
	testing.TB
	logs []string
}

// Log records args instead of logging them
func (r *logRecorder) Log(args ...any) {
	r.logs = append(r.logs, fmt.Sprint(args...))
}

// Logf records a formatted line instead of logging it
func (r *logRecorder) Logf(format string, args ...any) {
	r.logs = append(r.logs, fmt.Sprintf(format, args...))
}

// newTestServerExchange returns an exchange named after the test whose REST endpoints are served by handler, with test
// credentials and no rate limiting
func newTestServerExchange(tb testing.TB, handler http.HandlerFunc) *Exchange {
	tb.Helper()
	ex := new(Exchange)
	require.NoError(tb, testexch.Setup(ex), "Setup must not error")
	ex.Name = tb.Name()
	// Budgets of its own, as a test that spends or replaces one must leave the budgets every Exchange shares alone
	var err error
	ex.Requester, err = request.New(ex.Name, common.NewHTTPClientWithTimeout(exchange.DefaultHTTPTimeout), request.WithLimiter(GetRateLimits()))
	require.NoError(tb, err, "request.New must not error")
	ex.API.AuthenticatedSupport = true
	ex.SetCredentials(&accounts.Credentials{Key: testAPIKey, Secret: testAPISecret})
	server := httptest.NewTestServer(tb, handler)
	require.NoError(tb, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
	for _, ePath := range []exchange.URL{exchange.RestSpot, exchange.RestUSDTMargined, exchange.RestCoinMargined} {
		require.NoErrorf(tb, ex.API.Endpoints.SetRunningURL(ePath.String(), server.URL), "SetRunningURL must not error for %s", ePath)
	}
	require.NoError(tb, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
	return ex
}

// orderedQuery splits a raw query into its keys and decoded values in the order they were sent
func orderedQuery(tb testing.TB, rawQuery string) (keys, values []string) {
	tb.Helper()
	for pair := range strings.SplitSeq(rawQuery, "&") {
		k, v, _ := strings.Cut(pair, "=")
		decoded, err := url.QueryUnescape(v)
		require.NoErrorf(tb, err, "QueryUnescape must not error for %q", v)
		keys = append(keys, k)
		values = append(values, decoded)
	}
	return keys, values
}

// verifyQuerySignature checks a signed query the way BingX does: the signature over every other parameter, in the
// order sent, with decoded values
func verifyQuerySignature(tb testing.TB, rawQuery string) {
	tb.Helper()
	keys, values := orderedQuery(tb, rawQuery)
	require.NotEmpty(tb, keys, "query must not be empty")
	require.Equal(tb, "signature", keys[len(keys)-1], "signature must be the last parameter")
	parts := make([]string, 0, len(keys)-1)
	for i := range keys[:len(keys)-1] {
		parts = append(parts, keys[i]+"="+values[i])
	}
	mac := hmac.New(sha256.New, []byte(testAPISecret))
	mac.Write([]byte(strings.Join(parts, "&")))
	assert.Equal(tb, hex.EncodeToString(mac.Sum(nil)), values[len(values)-1], "signature should match the parameters sent")
}

func TestGetSystemTime(t *testing.T) {
	t.Parallel()
	result, err := e.GetSystemTime(t.Context())
	require.NoError(t, err, "GetSystemTime must not error")
	require.NotNil(t, result, "GetSystemTime must return a result")
	if mockTests {
		assert.Equal(t, time.UnixMilli(1794406598194), result.ServerTime.Time(), "ServerTime should be the recorded time")
	} else {
		assert.WithinDuration(t, time.Now(), result.ServerTime.Time(), time.Minute, "ServerTime should be close to now")
	}
}

func TestSendHTTPRequest(t *testing.T) {
	t.Parallel()
	var calls int
	ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
		calls++
		assert.Equal(t, http.MethodGet, r.Method, "method should be GET")
		assert.Equal(t, "/openApi/test", r.URL.Path, "path should be the requested path")
		assert.Equal(t, "symbol=BTC-USDT", r.URL.RawQuery, "query should be sent as given")
		assert.Empty(t, r.Header.Get(keyHeader), "API key header should not be sent")
		_, _ = io.WriteString(w, `{"code":0,"msg":"","data":{"serverTime":1794406412817}}`)
	})
	var resp *SystemTimeResponse
	require.NoError(t, ex.SendHTTPRequest(t.Context(), exchange.RestSpot, "/openApi/test?symbol=BTC-USDT", systemTimeRate, &resp), "SendHTTPRequest must not error")
	require.NotNil(t, resp, "SendHTTPRequest must decode the data member")
	assert.Equal(t, time.UnixMilli(1794406412817), resp.ServerTime.Time(), "ServerTime should decode")
	assert.Equal(t, 1, calls, "one request should be sent")

	err := ex.SendHTTPRequest(t.Context(), exchange.RestFutures, "/openApi/test", systemTimeRate, &resp)
	assert.ErrorIs(t, err, exchange.ErrEndpointPathNotFound, "SendHTTPRequest should error for an unset endpoint")
}

func TestSendTimestampedHTTPRequest(t *testing.T) {
	t.Parallel()
	ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		assert.Equal(t, "BTC-USDT", q.Get("symbol"), "symbol should be sent")
		ts, err := strconv.ParseInt(q.Get("timestamp"), 10, 64)
		assert.NoError(t, err, "timestamp should be an integer")
		assert.WithinDuration(t, time.Now(), time.UnixMilli(ts), time.Minute, "timestamp should be the current time")
		assert.Empty(t, q.Get("signature"), "signature should not be sent")
		_, _ = io.WriteString(w, `{"code":0,"msg":"","data":{"serverTime":1794406598194}}`)
	})
	params := url.Values{"symbol": {"BTC-USDT"}}
	var resp *SystemTimeResponse
	require.NoError(t, ex.SendTimestampedHTTPRequest(t.Context(), exchange.RestSpot, "/openApi/test", params, systemTimeRate, &resp), "SendTimestampedHTTPRequest must not error")
	assert.Equal(t, url.Values{"symbol": {"BTC-USDT"}}, params, "the caller's parameters should be left unchanged")

	err := ex.SendTimestampedHTTPRequest(t.Context(), exchange.RestFutures, "/openApi/test", nil, systemTimeRate, &resp)
	assert.ErrorIs(t, err, exchange.ErrEndpointPathNotFound, "SendTimestampedHTTPRequest should error for an unset endpoint")

	noParams := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, []string{"timestamp"}, slices.Collect(maps.Keys(r.URL.Query())), "only the timestamp should be sent")
		_, _ = io.WriteString(w, `{"code":0,"msg":"","data":{"serverTime":1794406598194}}`)
	})
	require.NoError(t, noParams.SendTimestampedHTTPRequest(t.Context(), exchange.RestSpot, "/openApi/test", nil, systemTimeRate, &resp), "SendTimestampedHTTPRequest must not error without parameters")
}

func TestSendAPIKeyHTTPRequest(t *testing.T) {
	t.Parallel()
	ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPut, r.Method, "method should be the requested method")
		assert.Equal(t, testAPIKey, r.Header.Get(keyHeader), "API key header should be sent")
		assert.Equal(t, "listenKey=abc", r.URL.RawQuery, "query should hold only the parameters given")
		_, _ = io.WriteString(w, `{"code":0,"msg":"","data":{}}`)
	})
	params := url.Values{"listenKey": {"abc"}}
	require.NoError(t, ex.SendAPIKeyHTTPRequest(t.Context(), exchange.RestSpot, http.MethodPut, "/openApi/test", params, extendListenKeyRate, nil), "SendAPIKeyHTTPRequest must not error")

	err := ex.SendAPIKeyHTTPRequest(t.Context(), exchange.RestFutures, http.MethodPut, "/openApi/test", params, extendListenKeyRate, nil)
	assert.ErrorIs(t, err, exchange.ErrEndpointPathNotFound, "SendAPIKeyHTTPRequest should error for an unset endpoint")

	noCreds := newTestServerExchange(t, func(http.ResponseWriter, *http.Request) {
		assert.Fail(t, "a request without credentials should not be sent")
	})
	noCreds.SetCredentials(&accounts.Credentials{})
	err = noCreds.SendAPIKeyHTTPRequest(t.Context(), exchange.RestSpot, http.MethodPut, "/openApi/test", params, extendListenKeyRate, nil)
	assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "SendAPIKeyHTTPRequest should error without credentials")
}

func TestSendAuthHTTPRequest(t *testing.T) {
	t.Parallel()
	var queries []string
	ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method, "method should be the requested method")
		assert.Equal(t, testAPIKey, r.Header.Get(keyHeader), "API key header should be sent")
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err, "reading the body should not error")
		assert.Empty(t, body, "body should be empty")
		queries = append(queries, r.URL.RawQuery)
		verifyQuerySignature(t, r.URL.RawQuery)
		_, _ = io.WriteString(w, `{"code":0,"msg":"","data":{"serverTime":1794406598194}}`)
	})
	params := url.Values{"type": {"LIMIT"}, "symbol": {"BTC-USDT"}, "clientOrderId": {"a b&c=d+e"}, "data": {`[{"a":1}]`}}
	original := url.Values{"type": {"LIMIT"}, "symbol": {"BTC-USDT"}, "clientOrderId": {"a b&c=d+e"}, "data": {`[{"a":1}]`}}
	var resp *SystemTimeResponse
	require.NoError(t, ex.SendAuthHTTPRequest(t.Context(), exchange.RestSpot, http.MethodPost, "/openApi/test", params, swapPlaceOrderRate, &resp), "SendAuthHTTPRequest must not error")
	assert.Equal(t, original, params, "the caller's parameters should be left unchanged")
	require.Len(t, queries, 1, "one request must be sent")
	keys, values := orderedQuery(t, queries[0])
	assert.Equal(t, []string{"clientOrderId", "data", "recvWindow", "symbol", "timestamp", "type", "signature"}, keys, "parameters should be sorted by key, timestamp included, with the signature last")
	assert.Equal(t, "a b&c=d+e", values[0], "a value with reserved characters should arrive intact")
	assert.Equal(t, "5000", values[2], "recvWindow should default to 5000")
	const encodedClientOrderID = "clientOrderId=a%20b%26c%3Dd%2Be"
	assert.Contains(t, queries[0], encodedClientOrderID, "values should be percent-encoded, spaces included")

	params.Set("recvWindow", "10000")
	require.NoError(t, ex.SendAuthHTTPRequest(t.Context(), exchange.RestSpot, http.MethodPost, "/openApi/test", params, swapPlaceOrderRate, &resp), "SendAuthHTTPRequest must not error")
	require.Len(t, queries, 2, "a second request must be sent")
	_, values = orderedQuery(t, queries[1])
	assert.Equal(t, "10000", values[2], "an explicit recvWindow should be kept")

	require.NoError(t, ex.SendAuthHTTPRequest(t.Context(), exchange.RestSpot, http.MethodPost, "/openApi/test", nil, swapPlaceOrderRate, nil), "SendAuthHTTPRequest must not error without parameters")

	err := ex.SendAuthHTTPRequest(t.Context(), exchange.RestFutures, http.MethodPost, "/openApi/test", nil, swapPlaceOrderRate, nil)
	assert.ErrorIs(t, err, exchange.ErrEndpointPathNotFound, "SendAuthHTTPRequest should error for an unset endpoint")

	ex.SetCredentials(&accounts.Credentials{})
	err = ex.SendAuthHTTPRequest(t.Context(), exchange.RestSpot, http.MethodPost, "/openApi/test", nil, swapPlaceOrderRate, nil)
	assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "SendAuthHTTPRequest should error without credentials")
}

func TestSendAuthJSONBodyHTTPRequest(t *testing.T) {
	t.Parallel()
	type body struct {
		SubUID      uint64   `json:"subUid"`
		Note        string   `json:"note"`
		Permissions []uint64 `json:"permissions"`
		Freeze      bool     `json:"freeze"`
	}
	var received map[string]json.RawMessage
	ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method, "method should be the requested method")
		assert.Equal(t, testAPIKey, r.Header.Get(keyHeader), "API key header should be sent")
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"), "content type should be JSON")
		assert.Empty(t, r.URL.RawQuery, "query should be empty")
		raw, err := io.ReadAll(r.Body)
		assert.NoError(t, err, "reading the body should not error")
		assert.NoError(t, json.Unmarshal(raw, &received), "the body should be a JSON object")
		_, _ = io.WriteString(w, `{"code":0,"timestamp":1,"data":{"serverTime":1794406598194}}`)
	})
	req := &body{SubUID: 12345678, Note: "a&b c", Permissions: []uint64{1, 2}, Freeze: true}
	var resp *SystemTimeResponse
	require.NoError(t, ex.SendAuthJSONBodyHTTPRequest(t.Context(), exchange.RestSpot, http.MethodPost, "/openApi/test", req, createSubAccountRate, &resp), "SendAuthJSONBodyHTTPRequest must not error")
	require.NotNil(t, received, "a body must be received")
	assert.JSONEq(t, `12345678`, string(received["subUid"]), "subUid should be sent")
	assert.JSONEq(t, `[1,2]`, string(received["permissions"]), "permissions should be sent as an array")
	assert.JSONEq(t, `5000`, string(received["recvWindow"]), "recvWindow should default to 5000")
	require.Contains(t, received, "timestamp", "timestamp must be sent")
	var signature string
	require.NoError(t, json.Unmarshal(received["signature"], &signature), "signature must be a string")
	expected := "freeze=true&note=a&b c&permissions=[1,2]&recvWindow=5000&subUid=12345678&timestamp=" + string(received["timestamp"])
	mac := hmac.New(sha256.New, []byte(testAPISecret))
	mac.Write([]byte(expected))
	assert.Equal(t, hex.EncodeToString(mac.Sum(nil)), signature, "signature should cover the sorted members with strings unquoted")

	err := ex.SendAuthJSONBodyHTTPRequest(t.Context(), exchange.RestSpot, http.MethodPost, "/openApi/test", []string{"a"}, createSubAccountRate, nil)
	assert.ErrorIs(t, err, errSigningPayloadObject, "SendAuthJSONBodyHTTPRequest should reject a body that is not an object")

	err = ex.SendAuthJSONBodyHTTPRequest(t.Context(), exchange.RestFutures, http.MethodPost, "/openApi/test", req, createSubAccountRate, nil)
	assert.ErrorIs(t, err, exchange.ErrEndpointPathNotFound, "SendAuthJSONBodyHTTPRequest should error for an unset endpoint")

	ex.SetCredentials(&accounts.Credentials{})
	err = ex.SendAuthJSONBodyHTTPRequest(t.Context(), exchange.RestSpot, http.MethodPost, "/openApi/test", req, createSubAccountRate, nil)
	assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "SendAuthJSONBodyHTTPRequest should error without credentials")
}

// verifyBodyAndQuerySignature checks that a query holds recvWindow, timestamp and signature alone, the signature
// covering signed: the body's members and the query's parameters, sorted together, with TIME for the timestamp
func verifyBodyAndQuerySignature(tb testing.TB, rawQuery, signed string) {
	tb.Helper()
	keys, values := orderedQuery(tb, rawQuery)
	require.Equal(tb, []string{"recvWindow", "timestamp", "signature"}, keys, "the query must hold recvWindow, timestamp and signature")
	assert.Equal(tb, "5000", values[0], "recvWindow should be 5000")
	mac := hmac.New(sha256.New, []byte(testAPISecret))
	mac.Write([]byte(strings.Replace(signed, "TIME", values[1], 1)))
	assert.Equal(tb, hex.EncodeToString(mac.Sum(nil)), values[2], "signature should cover the body's members and the query's parameters, sorted together")
}

// unencodableBody fails with an error of its own, which shows that the sender returns the encoder's error
type unencodableBody struct{}

var errUnencodable = errors.New("unencodable body")

func (unencodableBody) MarshalJSON() ([]byte, error) { return nil, errUnencodable }

func TestSendAuthJSONBodyAndQueryHTTPRequest(t *testing.T) {
	t.Parallel()
	type body struct {
		Ratio    string   `json:"ratio"`
		Accounts []string `json:"accounts"`
		ID       uint64   `json:"id"`
		Settle   string   `json:"settle"`
		Type     string   `json:"type"`
	}
	req := &body{Ratio: "0.16", Accounts: []string{"a b"}, ID: 1800000000000000001, Settle: "SPOT", Type: "x"}

	t.Run("retried request", func(t *testing.T) {
		t.Parallel()
		type sentRequest struct{ query, body string }
		var sent []sentRequest
		ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, http.MethodPost, r.Method, "method should be the requested method")
			assert.Equal(t, testAPIKey, r.Header.Get(keyHeader), "API key header should be sent")
			assert.Equal(t, "application/json", r.Header.Get("Content-Type"), "content type should be JSON")
			raw, err := io.ReadAll(r.Body)
			assert.NoError(t, err, "reading the body should not error")
			sent = append(sent, sentRequest{r.URL.RawQuery, string(raw)})
			if len(sent) == 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			_, _ = io.WriteString(w, `{"code":0,"msg":"","data":{"serverTime":1794406598194}}`)
		})
		var resp *SystemTimeResponse
		start := time.Now().UnixMilli()
		require.NoError(t, ex.SendAuthJSONBodyAndQueryHTTPRequest(t.Context(), exchange.RestSpot, http.MethodPost, "/openApi/test", req, copyTradingSetCommissionRate, &resp), "SendAuthJSONBodyAndQueryHTTPRequest must not error")
		assert.Equal(t, &SystemTimeResponse{ServerTime: types.Time(time.UnixMilli(1794406598194))}, resp, "SendAuthJSONBodyAndQueryHTTPRequest should decode the reply")
		require.Len(t, sent, 2, "the request must be retried after HTTP 429")
		for _, s := range sent {
			assert.JSONEq(t, `{"ratio":"0.16","accounts":["a b"],"id":1800000000000000001,"settle":"SPOT","type":"x"}`, s.body, "every attempt's body should hold the request's own members alone")
			assert.Contains(t, s.body, `"id":1800000000000000001`, "every attempt's body should hold the ID exactly")
			verifyBodyAndQuerySignature(t, s.query, `accounts=["a b"]&id=1800000000000000001&ratio=0.16&recvWindow=5000&settle=SPOT&timestamp=TIME&type=x`)
			_, values := orderedQuery(t, s.query)
			timestamp, err := strconv.ParseInt(values[1], 10, 64)
			require.NoError(t, err, "the timestamp must be a number")
			assert.GreaterOrEqual(t, timestamp, start, "the timestamp should be in milliseconds")
			assert.LessOrEqual(t, timestamp, time.Now().UnixMilli(), "the timestamp should be in milliseconds")
		}
		assert.NotEqual(t, sent[0].query, sent[1].query, "every attempt should have a timestamp of its own")
	})

	t.Run("refused request", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"code":100400,"msg":"Request body is required","timestamp":1797412080450}`)
		})
		var resp *SystemTimeResponse
		err := ex.SendAuthJSONBodyAndQueryHTTPRequest(t.Context(), exchange.RestSpot, http.MethodPost, "/openApi/test", req, copyTradingSetCommissionRate, &resp)
		require.ErrorIs(t, err, errAPIResponse, "SendAuthJSONBodyAndQueryHTTPRequest must return BingX's refusal")
		assert.Nil(t, resp, "SendAuthJSONBodyAndQueryHTTPRequest should decode nothing from a refusal")
	})

	for _, tc := range []struct {
		name          string
		ePath         exchange.URL
		body          any
		noCredentials bool
		err           error
	}{
		{name: "array body", ePath: exchange.RestSpot, body: []string{"a"}, err: errSigningPayloadObject},
		{name: "nil body", ePath: exchange.RestSpot, err: errSigningPayloadObject},
		{name: "typed nil body", ePath: exchange.RestSpot, body: (*body)(nil), err: errSigningPayloadObject},
		{name: "body that fails to encode", ePath: exchange.RestSpot, body: unencodableBody{}, err: errUnencodable},
		{name: "unset endpoint", ePath: exchange.RestFutures, body: req, err: exchange.ErrEndpointPathNotFound},
		{name: "no credentials", ePath: exchange.RestSpot, body: req, noCredentials: true, err: exchange.ErrCredentialsAreEmpty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestServerExchange(t, func(http.ResponseWriter, *http.Request) {
				assert.Fail(t, "unexpected request", "SendAuthJSONBodyAndQueryHTTPRequest should send nothing")
			})
			if tc.noCredentials {
				ex.SetCredentials(&accounts.Credentials{})
			}
			err := ex.SendAuthJSONBodyAndQueryHTTPRequest(t.Context(), tc.ePath, http.MethodPost, "/openApi/test", tc.body, copyTradingSetCommissionRate, nil)
			assert.ErrorIs(t, err, tc.err, "SendAuthJSONBodyAndQueryHTTPRequest should return the expected error")
		})
	}
}

func TestSendRequest(t *testing.T) {
	t.Parallel()
	emptyBodyErr := json.Unmarshal(nil, new(json.RawMessage))
	require.Error(t, emptyBodyErr, "Unmarshal must refuse an empty body")
	for _, tc := range []struct {
		name     string
		status   int
		body     string
		chunked  bool // sent without a Content-Length
		errIs    []error
		errIsNot []error
		errText  string
		exp      *SystemTimeResponse
	}{
		{name: "enveloped data", status: http.StatusOK, body: `{"code":0,"msg":"","data":{"serverTime":1794406598194}}`, exp: &SystemTimeResponse{ServerTime: types.Time(time.UnixMilli(1794406598194))}},
		{name: "API error on 200", status: http.StatusOK, body: `{"code":109400,"msg":"Invalid parameters","data":{}}`, errIs: []error{errAPIResponse}, errText: "code 109400 msg Invalid parameters"},
		{name: "API error on 400", status: http.StatusBadRequest, body: `{"code":104414,"msg":"Invalid parameter","retryable":0}`, errIs: []error{errAPIResponse, request.ErrBadStatus}, errText: "code 104414"},
		{name: "bad status without API error", status: http.StatusBadRequest, body: `not json`, errIs: []error{request.ErrBadStatus}},
		{name: "null data", status: http.StatusOK, body: `{"code":0,"msg":"","data":null}`, errIs: []error{common.ErrNoResponse}},
		{name: "200 without a body", status: http.StatusOK, errIs: []error{common.ErrNoResponse, errEmptyBody}, errText: emptyBodyErr.Error()},
		{name: "204", status: http.StatusNoContent, errIs: []error{common.ErrNoResponse}, errIsNot: []error{errEmptyBody}},
		{name: "404 without a body", status: http.StatusNotFound, errIs: []error{request.ErrBadStatus}, errIsNot: []error{common.ErrNoResponse, errEmptyBody}},
		{name: "200 with its body cut short", status: http.StatusOK, body: `{"code":0,"msg":"","data":`, errIsNot: []error{common.ErrNoResponse, errEmptyBody}},
		{name: "200 with its body cut short, in chunks", status: http.StatusOK, body: `{"code":0,"msg":"","data":`, chunked: true, errIsNot: []error{common.ErrNoResponse, errEmptyBody}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				if tc.chunked {
					assert.NoError(t, http.NewResponseController(w).Flush(), "Flush should not error")
				}
				_, _ = io.WriteString(w, tc.body)
			})
			var resp *SystemTimeResponse
			err := ex.SendHTTPRequest(t.Context(), exchange.RestSpot, "/openApi/test", systemTimeRate, &resp)
			if tc.exp != nil {
				require.NoError(t, err, "sendRequest must not error")
				assert.Equal(t, tc.exp, resp, "sendRequest should decode the response")
				return
			}
			require.Error(t, err, "sendRequest must error")
			for _, target := range tc.errIs {
				assert.ErrorIs(t, err, target, "sendRequest should return the expected error")
			}
			for _, target := range tc.errIsNot {
				assert.NotErrorIs(t, err, target, "sendRequest should not report the failure as another")
			}
			assert.NotErrorIs(t, err, errRequestNotSent, "sendRequest should not report a request the server answered as not sent")
			if tc.errText != "" {
				assert.ErrorContains(t, err, tc.errText, "sendRequest should keep BingX's code and message, or the decoder's error")
			}
		})
	}

	t.Run("no result wanted", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			status int
			body   string
			errIs  []error
		}{
			{name: "enveloped data", status: http.StatusOK, body: `{"code":0,"msg":"","data":{}}`},
			{name: "null data", status: http.StatusOK, body: `{"code":0,"msg":"","data":null}`},
			{name: "API error on 200", status: http.StatusOK, body: `{"code":109400,"msg":"Invalid parameters"}`, errIs: []error{errAPIResponse}},
			{name: "200 without a body", status: http.StatusOK, errIs: []error{common.ErrNoResponse, errEmptyBody, request.ErrAuthRequestFailed}},
			{name: "204", status: http.StatusNoContent, errIs: []error{common.ErrNoResponse}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(tc.status)
					_, _ = io.WriteString(w, tc.body)
				})
				err := ex.SendAuthHTTPRequest(t.Context(), exchange.RestSpot, http.MethodPost, "/openApi/test", nil, spotPlaceOrderRate, nil)
				if len(tc.errIs) == 0 {
					assert.NoError(t, err, "sendRequest should take any body without an error code")
				}
				for _, target := range tc.errIs {
					assert.ErrorIs(t, err, target, "sendRequest should return the expected error")
				}
			})
		}
	})

	t.Run("string data where an object is expected", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = io.WriteString(w, `{"code":0,"msg":"","data":"null"}`)
		})
		var resp *SystemTimeResponse
		err := ex.SendHTTPRequest(t.Context(), exchange.RestSpot, "/openApi/test", systemTimeRate, &resp)
		assert.Error(t, err, "sendRequest should error rather than leave the result nil")
	})

	t.Run("endpoint budget alone", func(t *testing.T) {
		t.Parallel()
		var requests atomic.Int32
		server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			_, _ = io.WriteString(w, `{"code":0,"msg":"","data":{}}`)
		}))
		// Every budget but the tested endpoints' own is spent, so a request that also drew on another, such as an IP
		// group's, would be refused
		tested := map[request.EndpointLimit]string{
			swapPlaceOrderRate:         "USDT-M place order",
			spotPlaceOrderRate:         "spot place order",
			coinMarginedPlaceOrderRate: "coin-M place order",
			depositAddressRate:         "deposit address",
		}
		definitions := make(request.RateLimitDefinitions)
		for f := range GetRateLimits() {
			definitions[f] = request.NewRateLimitWithWeight(time.Minute, 1, 1)
		}
		ex := new(Exchange)
		var err error
		ex.Requester, err = request.New(t.Name(), server.Client(), request.WithLimiter(definitions))
		require.NoError(t, err, "request.New must not error")
		for k := range definitions {
			f, ok := k.(request.EndpointLimit)
			require.Truef(t, ok, "definition key %v must be an endpoint limit", k)
			if _, isTested := tested[f]; !isTested {
				require.NoErrorf(t, ex.Requester.InitiateRateLimit(t.Context(), f), "InitiateRateLimit must spend the budget of endpoint %d", f)
			}
		}
		send := func(ctx context.Context, f request.EndpointLimit) error {
			return ex.sendRequest(request.WithDelayNotAllowed(ctx), f, request.AuthenticatedRequest, nil, func() (*request.Item, error) {
				return &request.Item{Method: http.MethodGet, Path: server.URL + "/openApi/test"}, nil
			})
		}
		// Serial, as the request count below covers every case
		for f, name := range tested {
			t.Run(name, func(t *testing.T) {
				assert.NoErrorf(t, send(t.Context(), f), "sendRequest should admit endpoint %d by its own budget alone", f)
				assert.ErrorIsf(t, send(t.Context(), f), request.ErrDelayNotAllowed, "sendRequest should refuse endpoint %d once its own budget is spent", f)
			})
		}
		assert.EqualValues(t, len(tested), requests.Load(), "sendRequest should send each request its endpoint's budget admitted")
	})

	t.Run("item error", func(t *testing.T) {
		t.Parallel()
		err := e.sendRequest(t.Context(), systemTimeRate, request.UnauthenticatedRequest, nil, func() (*request.Item, error) {
			return nil, errInvalidTimeRange
		})
		assert.ErrorIs(t, err, errInvalidTimeRange, "sendRequest should return the request generator's error")
		assert.ErrorIs(t, err, errRequestNotSent, "sendRequest should report a request it could not build as not sent")
	})

	t.Run("rate limit wait past the deadline", func(t *testing.T) {
		t.Parallel()
		var requests atomic.Int32
		server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			_, _ = io.WriteString(w, `{"code":0,"msg":"","data":{}}`)
		}))
		ex := new(Exchange)
		var err error
		ex.Requester, err = request.New(t.Name(), server.Client(), request.WithLimiter(request.RateLimitDefinitions{spotCancelOrderRate: request.NewRateLimitWithWeight(time.Minute, 1, 1)}))
		require.NoError(t, err, "request.New must not error")
		require.NoError(t, ex.Requester.InitiateRateLimit(t.Context(), spotCancelOrderRate), "InitiateRateLimit must spend the endpoint's budget")
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		defer cancel()
		err = ex.sendRequest(ctx, spotCancelOrderRate, request.AuthenticatedRequest, nil, func() (*request.Item, error) {
			return &request.Item{Method: http.MethodPost, Path: server.URL + "/openApi/test"}, nil
		})
		assert.ErrorIs(t, err, errRequestNotSent, "sendRequest should report a request the rate limiter refused as not sent")
		assert.ErrorIs(t, err, context.DeadlineExceeded, "sendRequest should return the rate limiter's error")
		assert.Zero(t, requests.Load(), "sendRequest should send nothing the rate limiter refused")
	})

	t.Run("context ended", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		err := e.sendRequest(ctx, systemTimeRate, request.UnauthenticatedRequest, nil, func() (*request.Item, error) {
			return &request.Item{Method: http.MethodGet, Path: "http://localhost/openApi/test"}, nil
		})
		assert.ErrorIs(t, err, context.Canceled, "sendRequest should return an ended context's error")
		assert.NotErrorIs(t, err, errRequestNotSent, "sendRequest should return an ended context's error as it is, so callers matching it find it alone")
	})

	const tooManyRequests = `{"code":100410,"msg":"Too many requests, please retry later","data":{}}`
	t.Run("reply without a body after a refusal", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var received atomic.Int32
			ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
				if received.Add(1) == 1 {
					_, _ = io.WriteString(w, tooManyRequests)
				}
			})
			var resp *SystemTimeResponse
			err := ex.SendHTTPRequest(t.Context(), exchange.RestSpot, "/openApi/test", systemTimeRate, &resp)
			require.ErrorIs(t, err, common.ErrNoResponse, "sendRequest must report the last reply")
			assert.ErrorIs(t, err, errEmptyBody, "sendRequest should report the last reply's body empty")
			assert.EqualValues(t, 2, received.Load(), "sendRequest should send the refused request again")
		})
	})

	backoff := request.DefaultBackoff()
	b1, b2, b3 := backoff(1), backoff(2), backoff(3)
	t.Run("too many requests", func(t *testing.T) {
		t.Parallel()
		public := func(ctx context.Context, ex *Exchange, resp any) error {
			return ex.SendHTTPRequest(ctx, exchange.RestSpot, "/openApi/test", systemTimeRate, resp)
		}
		for _, tc := range []struct {
			name    string
			refusal string
			// throttled holds the first and last requests refused on an HTTP 429, which the requester resends itself until
			// its retries run out
			throttled [2]int
			// answered is the request answered, those before it being refused, or 0 to refuse every request the row expects
			answered int
			send     func(context.Context, *Exchange, any) error
			// arrivals holds when each request arrives, from the call's start
			arrivals     []time.Duration
			timestamped  bool
			code         int64
			requesterErr bool
			// firstReplyDelay holds back the first reply, so a resend timed from the request's build rather than its reply
			// arrives early
			firstReplyDelay   time.Duration
			secondReply       string
			secondReplyStatus int
		}{
			{name: "public request answered after two refusals", answered: 3, send: public, arrivals: []time.Duration{0, b1, b1 + b2}},
			{name: "backoff starts when the first refusal arrives", firstReplyDelay: 40 * time.Millisecond, answered: 2, send: public, arrivals: []time.Duration{0, 40*time.Millisecond + b1}},
			{name: "timestamped public request answered after a refusal", answered: 2, send: func(ctx context.Context, ex *Exchange, resp any) error {
				return ex.SendTimestampedHTTPRequest(ctx, exchange.RestSpot, "/openApi/test", nil, systemTimeRate, resp)
			}, arrivals: []time.Duration{0, b1}, timestamped: true},
			{name: "public request answered on its last resend", answered: 4, send: public, arrivals: []time.Duration{0, b1, b1 + b2, b1 + b2 + b3}},
			{name: "public request refused every time", send: public, arrivals: []time.Duration{0, b1, b1 + b2, b1 + b2 + b3}, code: 100410},
			{name: "public request answered after a refusal with a quoted code", refusal: `{"code":"100410","msg":"Too many requests, please retry later","data":{}}`, answered: 2, send: public, arrivals: []time.Duration{0, b1}},
			{name: "public request refused after the requester's own resends", throttled: [2]int{1, 2}, send: public, arrivals: []time.Duration{0, b1, b1 + b2, b1 + b2 + b3}, code: 100410},
			{name: "requester crosses the bound before a further refusal", throttled: [2]int{4, 4}, send: public, arrivals: []time.Duration{0, b1, b1 + b2, b1 + b2 + b3, 2*b1 + b2 + b3}, code: 100410},
			{name: "refusal on HTTP 429 resent by the requester alone", throttled: [2]int{1, 4}, send: public, arrivals: []time.Duration{0, b1, b1 + b2, b1 + b2 + b3}, requesterErr: true},
			{name: "refusal then HTTP 429 until the requester gives up", throttled: [2]int{2, 5}, send: public, arrivals: []time.Duration{0, b1, 2 * b1, 2*b1 + b2, 2*b1 + b2 + b3}, requesterErr: true},
			{name: "busy response ends retries after a refusal", secondReply: `{"code":100500,"msg":"System busy","data":{}}`, send: public, arrivals: []time.Duration{0, b1}, code: 100500},
			{name: "refusal on HTTP 400 ends retries", secondReply: tooManyRequests, secondReplyStatus: http.StatusBadRequest, send: public, arrivals: []time.Duration{0, b1}, code: 100410},
			{name: "bad status on a resend retains both errors", secondReply: `{"code":104414,"msg":"Invalid parameter","retryable":0}`, secondReplyStatus: http.StatusBadRequest, send: public, arrivals: []time.Duration{0, b1}, code: 104414},
			{name: "public request with retries not allowed sent once", send: func(ctx context.Context, ex *Exchange, resp any) error {
				return public(request.WithRetryNotAllowed(ctx), ex, resp)
			}, arrivals: []time.Duration{0}, code: 100410},
			{name: "public request with retries and delays not allowed sent once", send: func(ctx context.Context, ex *Exchange, resp any) error {
				return public(request.WithDelayNotAllowed(request.WithRetryNotAllowed(ctx)), ex, resp)
			}, arrivals: []time.Duration{0}, code: 100410},
			{name: "public request with delays not allowed answered after a refusal", answered: 2, send: func(ctx context.Context, ex *Exchange, resp any) error {
				return public(request.WithDelayNotAllowed(ctx), ex, resp)
			}, arrivals: []time.Duration{0, b1}},
			{name: "signed read sent once", send: func(ctx context.Context, ex *Exchange, resp any) error {
				return ex.SendAuthHTTPRequest(ctx, exchange.RestSpot, http.MethodGet, "/openApi/test", nil, systemTimeRate, resp)
			}, arrivals: []time.Duration{0}, code: 100410},
			{name: "signed write sent once", send: func(ctx context.Context, ex *Exchange, resp any) error {
				return ex.SendAuthJSONBodyHTTPRequest(ctx, exchange.RestSpot, http.MethodPost, "/openApi/test", nil, createSubAccountRate, resp)
			}, arrivals: []time.Duration{0}, code: 100410},
			{name: "public request refused as busy sent once", refusal: `{"code":100500,"msg":"System busy","data":{}}`, send: public, arrivals: []time.Duration{0}, code: 100500},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					// The bubble's clock starts at midnight, where a timestamp losing its milliseconds goes unnoticed
					time.Sleep(17 * time.Millisecond)
					var mu sync.Mutex
					var start time.Time
					var arrivals []time.Duration
					ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
						mu.Lock()
						arrivals = append(arrivals, time.Since(start))
						n := len(arrivals)
						mu.Unlock()
						if tc.timestamped {
							assert.Equalf(t, strconv.FormatInt(time.Now().UnixMilli(), 10), r.URL.Query().Get("timestamp"), "request %d should carry the time it was sent", n)
						}
						if n > len(tc.arrivals) {
							t.Errorf("sendRequest should stop after %d requests, received request %d at %v", len(tc.arrivals), n, time.Since(start))
							// Never resent, as a resend loop that never waits stops the bubble's clock
							w.WriteHeader(http.StatusBadRequest)
							return
						}
						if n == tc.answered {
							_, _ = io.WriteString(w, `{"code":0,"msg":"","data":{"serverTime":1794406598194}}`)
							return
						}
						if n == 1 {
							time.Sleep(tc.firstReplyDelay)
						}
						if n == 2 && tc.secondReply != "" {
							if tc.secondReplyStatus != 0 {
								w.WriteHeader(tc.secondReplyStatus)
							}
							_, _ = io.WriteString(w, tc.secondReply)
							return
						}
						if n >= tc.throttled[0] && n <= tc.throttled[1] {
							w.WriteHeader(http.StatusTooManyRequests)
						}
						refusal := tooManyRequests
						if tc.refusal != "" {
							refusal = tc.refusal
						}
						_, _ = io.WriteString(w, refusal)
					})
					ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
					defer cancel()
					var resp *SystemTimeResponse
					mu.Lock()
					start = time.Now()
					mu.Unlock()
					err := tc.send(ctx, ex, &resp)
					elapsed := time.Since(start)
					switch {
					case tc.code != 0:
						requireAPIErrorCode(t, err, tc.code)
						assert.ErrorIs(t, err, errAPIResponse, "sendRequest should return the refusal as an API error")
						if tc.secondReplyStatus != 0 {
							assert.ErrorIs(t, err, request.ErrBadStatus, "a refused resend should keep its HTTP status error")
						}
					case tc.requesterErr:
						require.Error(t, err, "sendRequest must return the requester's error")
						// The requester's exhaustion sentinels are private.
						assert.ErrorContains(t, err, `exceeds maximum retry attempts: status "429 Too Many Requests"`, "sendRequest should return the requester's error for its last HTTP 429")
						assert.NotErrorIs(t, err, errRequestNotSent, "sendRequest should not report an answered request as unsent")
						assert.NotErrorIs(t, err, errAPIResponse, "sendRequest should not return a refusal the requester's resends followed")
					default:
						require.NoError(t, err, "sendRequest must not error")
						assert.Equal(t, &SystemTimeResponse{ServerTime: types.Time(time.UnixMilli(1794406598194))}, resp, "sendRequest should decode the answer")
					}
					mu.Lock()
					defer mu.Unlock()
					assert.Equal(t, tc.arrivals, arrivals, "sendRequest should send each request after the requester's backoff")
					assert.Equal(t, tc.arrivals[len(tc.arrivals)-1], elapsed, "sendRequest should return on the last reply")
				})
			})
		}
	})

	t.Run("deadline during a backoff", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var requests atomic.Int32
			ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
				if requests.Add(1) > 1 {
					// Requests sent again without a wait would otherwise hold simulated time still, short of the deadline
					_, _ = io.WriteString(w, `{}`)
					return
				}
				_, _ = io.WriteString(w, tooManyRequests)
			})
			ctx, cancel := context.WithTimeout(t.Context(), b1/2)
			defer cancel()
			start := time.Now()
			var resp *SystemTimeResponse
			err := ex.SendHTTPRequest(ctx, exchange.RestSpot, "/openApi/test", systemTimeRate, &resp)
			assert.Equal(t, b1/2, time.Since(start), "sendRequest should return once the deadline passes during a backoff")
			requireAPIErrorCode(t, err, 100410)
			assert.ErrorIs(t, err, errAPIResponse, "sendRequest should return the refusal as an API error")
			assert.ErrorIs(t, err, context.DeadlineExceeded, "sendRequest should return the deadline's error with the refusal")
			assert.Equal(t, int32(1), requests.Load(), "sendRequest should not send a refused request again after its deadline")
		})
	})

	t.Run("context ended before a refused public request is sent again", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				_, _ = io.WriteString(w, tooManyRequests)
			}))
			ctx, cancelCause := context.WithCancelCause(t.Context())
			cancel := func() { cancelCause(errors.New("caller stopped")) }
			defer cancel()
			ex := new(Exchange)
			var err error
			ex.Requester, err = request.New(t.Name(), &http.Client{Transport: cancelAfterReply{RoundTripper: server.Client().Transport, cancel: cancel}})
			require.NoError(t, err, "request.New must not error")
			start := time.Now()
			err = ex.sendRequest(ctx, systemTimeRate, request.UnauthenticatedRequest, nil, func() (*request.Item, error) {
				return &request.Item{Method: http.MethodGet, Path: server.URL + "/openApi/test"}, nil
			})
			assert.Zero(t, time.Since(start), "sendRequest should not wait to resend once its context has ended")
			requireAPIErrorCode(t, err, 100410)
			assert.ErrorIs(t, err, errAPIResponse, "sendRequest should return the refusal as an API error")
			assert.ErrorIs(t, err, context.Canceled, "sendRequest should return the ended context's error with the refusal")
			assert.Equal(t, int32(1), requests.Load(), "sendRequest should not send a refused request again once its context has ended")
		})
	})

	t.Run("rate limiter refusing a resend", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var requests atomic.Int32
			server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				_, _ = io.WriteString(w, tooManyRequests)
			}))
			ex := new(Exchange)
			var err error
			ex.Requester, err = request.New(t.Name(), server.Client(), request.WithLimiter(request.RateLimitDefinitions{systemTimeRate: request.NewRateLimitWithWeight(time.Hour, 1, 1)}))
			require.NoError(t, err, "request.New must not error")
			err = ex.sendRequest(request.WithDelayNotAllowed(t.Context()), systemTimeRate, request.UnauthenticatedRequest, nil, func() (*request.Item, error) {
				return &request.Item{Method: http.MethodGet, Path: server.URL + "/openApi/test"}, nil
			})
			requireAPIErrorCode(t, err, 100410)
			assert.ErrorIs(t, err, errAPIResponse, "sendRequest should return the refusal as an API error")
			assert.ErrorIs(t, err, request.ErrDelayNotAllowed, "sendRequest should return the rate limiter's refusal of the resend")
			assert.NotErrorIs(t, err, errRequestNotSent, "sendRequest should not report a request it sent as not sent")
			assert.Equal(t, int32(1), requests.Load(), "sendRequest should send nothing the rate limiter refused")
		})
	})
}

// cancelAfterReply is a transport whose replies cancel a context once the requester has read and closed them, so the
// context ends after the refusal arrives and before sendRequest waits to send it again
type cancelAfterReply struct {
	http.RoundTripper
	cancel context.CancelFunc
}

func (c cancelAfterReply) RoundTrip(r *http.Request) (*http.Response, error) {
	resp, err := c.RoundTripper.RoundTrip(r)
	if err == nil {
		resp.Body = cancellingBody{ReadCloser: resp.Body, cancel: c.cancel}
	}
	return resp, err
}

type cancellingBody struct {
	io.ReadCloser
	cancel context.CancelFunc
}

func (b cancellingBody) Close() error {
	defer b.cancel()
	return b.ReadCloser.Close()
}

// TestTimedOutRequestRetries checks that a write BingX may already have carried out is not sent again after its reply
// times out, nor a USDT-M cancellation, as BingX asks that those not be resubmitted, while reads, other cancellations,
// amendments, settings and a listen key's extension and closing are
func TestTimedOutRequestRetries(t *testing.T) {
	t.Parallel()
	coinMarginedPair := currency.NewBTCUSD()
	for _, tc := range []struct {
		name    string
		route   string
		retried bool
		call    func(context.Context, *Exchange) error
	}{
		{name: "PlaceSpotOrder", route: "POST /openApi/spot/v1/trade/order", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.PlaceSpotOrder(ctx, &PlaceSpotOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeLimit, Price: 60000, Quantity: 0.001})
			return err
		}},
		{name: "PlaceSpotBatchOrders", route: "POST /openApi/spot/v1/trade/batchOrders", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.PlaceSpotBatchOrders(ctx, &PlaceSpotBatchOrdersRequest{Orders: []PlaceSpotOrderRequest{{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Type: OrderTypeLimit, Price: 60000, Quantity: 0.001}}})
			return err
		}},
		{name: "CancelReplaceSpotOrder", route: "POST /openApi/spot/v1/trade/order/cancelReplace", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelReplaceSpotOrder(ctx, &CancelReplaceSpotOrderRequest{Symbol: currency.NewBTCUSDT(), CancelOrderID: 1, CancelReplaceMode: CancelReplaceModeStopOnFailure, Side: SideBuy, Type: OrderTypeLimit, Price: 60000, Quantity: 0.001})
			return err
		}},
		{name: "PlaceSpotOCOOrder", route: "POST /openApi/spot/v1/oco/order", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.PlaceSpotOCOOrder(ctx, &PlaceSpotOCOOrderRequest{Symbol: currency.NewBTCUSDT(), Side: SideBuy, Quantity: 0.001, LimitPrice: 48000, OrderPrice: 88000, TriggerPrice: 87000})
			return err
		}},
		{name: "CancelSpotOpenOrders", route: "POST /openApi/spot/v1/trade/cancelOpenOrders", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelSpotOpenOrders(ctx, currency.NewBTCUSDT())
			return err
		}},
		{name: "CancelAllSpotOrdersAfter", route: "POST /openApi/spot/v1/trade/cancelAllAfter", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelAllSpotOrdersAfter(ctx, CancelAllAfterTypeActivate, time.Minute)
			return err
		}},
		{name: "CancelSwapOrder", route: "DELETE /openApi/swap/v2/trade/order", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelSwapOrder(ctx, currency.NewBTCUSDT(), 1, "")
			return err
		}},
		{name: "CancelSwapBatchOrders", route: "DELETE /openApi/swap/v2/trade/batchOrders", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelSwapBatchOrders(ctx, currency.NewBTCUSDT(), []uint64{1}, nil)
			return err
		}},
		{name: "CancelSwapBatchOrders by client order ID", route: "DELETE /openApi/swap/v2/trade/batchOrders", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelSwapBatchOrders(ctx, currency.NewBTCUSDT(), nil, []string{"c1"})
			return err
		}},
		{name: "CancelSwapBatchOrders of several orders", route: "DELETE /openApi/swap/v2/trade/batchOrders", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelSwapBatchOrders(ctx, currency.NewBTCUSDT(), []uint64{1, 2}, []string{"c1", "c2"})
			return err
		}},
		{name: "CancelSwapBatchOrders of several order IDs", route: "DELETE /openApi/swap/v2/trade/batchOrders", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelSwapBatchOrders(ctx, currency.NewBTCUSDT(), []uint64{1, 2}, nil)
			return err
		}},
		{name: "CancelSwapBatchOrders of several client order IDs", route: "DELETE /openApi/swap/v2/trade/batchOrders", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelSwapBatchOrders(ctx, currency.NewBTCUSDT(), nil, []string{"c1", "c2"})
			return err
		}},
		{name: "CancelSwapTWAPOrder", route: "POST /openApi/swap/v1/twap/cancelOrder", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelSwapTWAPOrder(ctx, "1")
			return err
		}},
		{name: "CancelAllSwapOpenOrders", route: "DELETE /openApi/swap/v2/trade/allOpenOrders", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelAllSwapOpenOrders(ctx, currency.NewBTCUSDT(), "")
			return err
		}},
		{name: "CancelAllSwapOrdersAfter", route: "POST /openApi/swap/v2/trade/cancelAllAfter", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelAllSwapOrdersAfter(ctx, CancelAllAfterTypeActivate, time.Minute)
			return err
		}},
		{name: "CancelAllCoinMarginedOrders", route: "DELETE /openApi/cswap/v1/trade/allOpenOrders", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelAllCoinMarginedOrders(ctx, coinMarginedPair)
			return err
		}},
		{name: "PlaceSwapOrder", route: "POST /openApi/swap/v2/trade/order", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.PlaceSwapOrder(ctx, swapTradeMarketOrder())
			return err
		}},
		{name: "PlaceSwapBatchOrders", route: "POST /openApi/swap/v2/trade/batchOrders", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.PlaceSwapBatchOrders(ctx, []SwapOrderRequest{*swapTradeMarketOrder()})
			return err
		}},
		{name: "CancelReplaceSwapOrder", route: "POST /openApi/swap/v1/trade/cancelReplace", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelReplaceSwapOrder(ctx, &CancelReplaceSwapOrderRequest{SwapOrderRequest: *swapTradeMarketOrder(), CancelReplaceMode: CancelReplaceModeStopOnFailure, CancelOrderID: 1})
			return err
		}},
		{name: "CancelReplaceSwapBatchOrders", route: "POST /openApi/swap/v1/trade/batchCancelReplace", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelReplaceSwapBatchOrders(ctx, []CancelReplaceSwapOrderRequest{{SwapOrderRequest: *swapTradeMarketOrder(), CancelReplaceMode: CancelReplaceModeStopOnFailure, CancelOrderID: 1}})
			return err
		}},
		{name: "CloseSwapPosition", route: "POST /openApi/swap/v1/trade/closePosition", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CloseSwapPosition(ctx, 1)
			return err
		}},
		{name: "CloseAllSwapPositions", route: "POST /openApi/swap/v2/trade/closeAllPositions", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CloseAllSwapPositions(ctx, currency.NewBTCUSDT())
			return err
		}},
		{name: "ReverseSwapPosition", route: "POST /openApi/swap/v1/trade/reverse", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.ReverseSwapPosition(ctx, &ReverseSwapPositionRequest{Type: ReverseTypeReverse, Symbol: currency.NewBTCUSDT(), PositionID: 1})
			return err
		}},
		{name: "ModifySwapIsolatedPositionMargin", route: "POST /openApi/swap/v2/trade/positionMargin", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.ModifySwapIsolatedPositionMargin(ctx, &ModifySwapIsolatedPositionMarginRequest{Symbol: currency.NewBTCUSDT(), Amount: 3, Type: SwapMarginAdjustmentTypeIncrease, PositionSide: PositionSideLong})
			return err
		}},
		{name: "PlaceSwapTWAPOrder", route: "POST /openApi/swap/v1/twap/order", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.PlaceSwapTWAPOrder(ctx, &SwapTWAPOrderRequest{
				Symbol: currency.NewBTCUSDT(), Side: SideBuy, PositionSide: PositionSideLong, PriceType: TWAPPriceTypeConstant, PriceVariance: 2000,
				TriggerPrice: 68000, Interval: 8 * time.Second, AmountPerOrder: 0.111, TotalAmount: 0.511,
			})
			return err
		}},
		{name: "ApplySwapVST", route: "POST /openApi/swap/v2/trade/getVst", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.ApplySwapVST(ctx, VSTAdjustTypeIncrease, 500000)
			return err
		}},
		{name: "PlaceCoinMarginedOrder", route: "POST /openApi/cswap/v2/trade/order", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.PlaceCoinMarginedOrder(ctx, &PlaceCoinMarginedOrderRequest{Symbol: coinMarginedPair, Type: OrderTypeLimit, Side: SideBuy, PositionSide: PositionSideLong, Price: 60000, Quantity: 1})
			return err
		}},
		{name: "CloseAllCoinMarginedPositions", route: "POST /openApi/cswap/v1/trade/closeAllPositions", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CloseAllCoinMarginedPositions(ctx, coinMarginedPair)
			return err
		}},
		{name: "AdjustCoinMarginedIsolatedMargin", route: "POST /openApi/cswap/v1/trade/positionMargin", call: func(ctx context.Context, ex *Exchange) error {
			return ex.AdjustCoinMarginedIsolatedMargin(ctx, &AdjustCoinMarginedIsolatedMarginRequest{Symbol: coinMarginedPair, Amount: 0.01, Type: CoinMarginedMarginAdjustmentTypeIncrease, PositionSide: PositionSideLong})
		}},
		{name: "Withdraw", route: "POST /openApi/wallets/v1/capital/withdraw/apply", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.Withdraw(ctx, &WithdrawRequest{Coin: currency.USDT, Network: "TRC20", Address: "TR****zc", Amount: 12.5, WalletType: WalletTypeSpot})
			return err
		}},
		{name: "AssetTransfer", route: "POST /openApi/api/asset/v1/transfer", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.AssetTransfer(ctx, &AssetTransferRequest{FromAccount: TransferAccountFund, ToAccount: TransferAccountSpot, Asset: currency.USDT, Amount: 1095})
			return err
		}},
		{name: "MainAccountInternalTransfer", route: "POST /openApi/wallets/v1/capital/innerTransfer/apply", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.MainAccountInternalTransfer(ctx, &InternalTransferRequest{Coin: currency.USDT, UserAccountType: UserAccountTypeUID, UserAccount: "16689999", Amount: 0.5, WalletType: WalletTypeSpot})
			return err
		}},
		{name: "SubAccountInternalTransfer", route: "POST /openApi/wallets/v1/capital/subAccountInnerTransfer/apply", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.SubAccountInternalTransfer(ctx, &InternalTransferRequest{Coin: currency.USDT, UserAccountType: UserAccountTypeUID, UserAccount: "16689999", Amount: 20, WalletType: WalletTypeFund})
			return err
		}},
		{name: "SubMotherAccountAssetTransfer", route: "POST /openApi/account/transfer/v1/subAccount/transferAsset", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.SubMotherAccountAssetTransfer(ctx, &SubMotherAccountAssetTransferRequest{
				AssetName: currency.USDT, TransferAmount: 1.1, FromUID: 25472377, FromType: SubAccountTypeSubAccount, FromAccountType: WalletTypeStandardFutures,
				ToUID: 25316652, ToType: SubAccountTypeParentAccount, ToAccountType: WalletTypeFund, Remark: "rebalance",
			})
			return err
		}},
		{name: "CreateSubAccount", route: "POST /openApi/subAccount/v1/create", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CreateSubAccount(ctx, &CreateSubAccountRequest{SubAccountString: "abc123456"})
			return err
		}},
		{name: "CreateSubAccountAPIKey", route: "POST /openApi/subAccount/v1/apiKey/create", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CreateSubAccountAPIKey(ctx, &CreateSubAccountAPIKeyRequest{SubUID: 14189999, Note: "abc6798", Permissions: []APIKeyPermission{APIKeyPermissionRead}})
			return err
		}},
		{name: "CreateSubAccountDepositAddress", route: "POST /openApi/wallets/v1/capital/deposit/createSubAddress", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CreateSubAccountDepositAddress(ctx, &CreateSubAccountDepositAddressRequest{Coin: currency.USDT, SubUID: 16769999, Network: "TRC20", WalletType: WalletTypeFund})
			return err
		}},
		{name: "CreateSignal", route: "POST /openApi/social/v1/swap/signal", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CreateSignal(ctx, &CreateSignalRequest{Symbol: currency.NewBTCUSDT(), Side: SignalSideLong, EntryPrice: 65000, TakeProfitPrice: 68000, StopLossPrice: 62000.5, OrderType: OrderTypeLimit, Leverage: 20, SizePercentage: 10})
			return err
		}},
		{name: "PlaceDualCurrencyOrder", route: "POST /openApi/wealth/v1/product/dual-currency/order", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.PlaceDualCurrencyOrder(ctx, &DualCurrencyOrderRequest{
				Amount: 0.01, SelectAccounts: []DualCurrencyAccount{DualCurrencyAccountFund}, StockKeepingUnit: "DUAL-BTC-USDT-CALL-8H", ProductID: 1234567890,
				StrikePrice: 77900.5, QuoteID: "quote_id_from_pre_order", SettleTargetAccount: DualCurrencyAccountSpot,
			})
			return err
		}},
		{name: "SellCopyTradingSpotOrder", route: "POST /openApi/copyTrading/v1/spot/trader/sellOrder", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.SellCopyTradingSpotOrder(ctx, 1253517936071234567)
			return err
		}},
		{name: "generateListenKey", route: "POST /openApi/user/auth/userDataStream", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.generateListenKey(ctx, exchange.RestSpot)
			return err
		}},
		{name: "GetSpotAccountAssets", route: "GET /openApi/spot/v1/account/balance", retried: true, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetSpotAccountAssets(ctx)
			return err
		}},
		{name: "CancelSpotOrder", route: "POST /openApi/spot/v1/trade/cancel", retried: true, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelSpotOrder(ctx, &CancelSpotOrderRequest{Symbol: currency.NewBTCUSDT(), OrderID: 1})
			return err
		}},
		{name: "CancelCoinMarginedOrder", route: "DELETE /openApi/cswap/v1/trade/cancelOrder", retried: true, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelCoinMarginedOrder(ctx, coinMarginedPair, 1, "")
			return err
		}},
		{name: "ModifySwapOrder", route: "POST /openApi/swap/v1/trade/amend", retried: true, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.ModifySwapOrder(ctx, &ModifySwapOrderRequest{Symbol: currency.NewBTCUSDT(), OrderID: 1, Quantity: 2})
			return err
		}},
		{name: "SetSwapLeverage", route: "POST /openApi/swap/v2/trade/leverage", retried: true, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.SetSwapLeverage(ctx, currency.NewBTCUSDT(), PositionSideLong, 5)
			return err
		}},
		{name: "ExtendListenKey", route: "PUT /openApi/user/auth/userDataStream", retried: true, call: func(ctx context.Context, ex *Exchange) error {
			return ex.ExtendListenKey(ctx, "k")
		}},
		{name: "CloseListenKey", route: "DELETE /openApi/user/auth/userDataStream", retried: true, call: func(ctx context.Context, ex *Exchange) error {
			return ex.CloseListenKey(ctx, "k")
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var routes []string
			received := func() []string {
				mu.Lock()
				defer mu.Unlock()
				return slices.Clone(routes)
			}
			ex := newTestServerExchange(t, func(w http.ResponseWriter, r *http.Request) {
				// The server notices the client giving up, which ends the request's context, only once the body is read
				_, err := io.Copy(io.Discard, r.Body)
				assert.NoError(t, err, "reading the request body should not error")
				mu.Lock()
				routes = append(routes, r.Method+" "+r.URL.Path)
				first := len(routes) == 1
				mu.Unlock()
				if first {
					select {
					case <-r.Context().Done():
					case <-time.After(5 * time.Second):
					}
					return
				}
				w.WriteHeader(http.StatusBadRequest)
			})
			// Long enough for a request to arrive while the package's parallel tests load the machine
			require.NoError(t, ex.SetHTTPClientTimeout(time.Second), "SetHTTPClientTimeout must not error")
			err := tc.call(t.Context(), ex)
			// A request is sent again before the call returns, but the first may reach the server after the client gave up
			require.Eventuallyf(t, func() bool { return len(received()) != 0 }, 5*time.Second, 10*time.Millisecond, "%s must send a request", tc.name)
			got := received()
			assert.Equalf(t, tc.route, got[0], "%s should send its own request first", tc.name)
			if tc.retried {
				assert.ErrorIsf(t, err, request.ErrBadStatus, "%s should return its retry's reply", tc.name)
				assert.Equalf(t, []string{tc.route, tc.route}, got, "%s should send a timed-out request again", tc.name)
				return
			}
			assert.ErrorIsf(t, err, context.DeadlineExceeded, "%s should return the timeout", tc.name)
			assert.Lenf(t, got, 1, "%s should send a timed-out request once", tc.name)
		})
	}
}

func TestCloneParams(t *testing.T) {
	t.Parallel()
	assert.Equal(t, url.Values{}, cloneParams(nil), "cloneParams should return empty values for nil")
	params := url.Values{"a": {"1"}}
	clone := cloneParams(params)
	clone.Set("b", "2")
	assert.Equal(t, url.Values{"a": {"1"}}, params, "setting a value on the clone should leave the original unchanged")
}

func TestSigningString(t *testing.T) {
	t.Parallel()
	params := url.Values{"symbol": {"BTC-USDT"}, "recvWindow": {"0"}, "timestamp": {"1696751141337"}, "type": {"LIMIT"}, "signature": {"ignored"}, "data": {`[{"a":"b c"}]`}}
	assert.Equal(t, `data=[{"a":"b c"}]&recvWindow=0&symbol=BTC-USDT&timestamp=1696751141337&type=LIMIT`, signingString(params), "signingString should sort every parameter, timestamp included, with raw values and no signature")
	assert.Empty(t, signingString(nil), "signingString should be empty without parameters")
}

func TestEncodedQuery(t *testing.T) {
	t.Parallel()
	params := url.Values{"symbol": {"BTC-USDT"}, "timestamp": {"1"}, "data": {`[{"a":"b c"}]`}, "signature": {"ignored"}}
	const exp = "data=%5B%7B%22a%22%3A%22b%20c%22%7D%5D&symbol=BTC-USDT&timestamp=1"
	assert.Equal(t, exp, encodedQuery(params), "encodedQuery should encode values in signing order without the signature")
}

func TestSignQuery(t *testing.T) {
	t.Parallel()
	params := url.Values{"recvWindow": {"0"}, "symbol": {"BTC-USDT"}, "timestamp": {"1696751141337"}}
	query := signQuery(params, "SECRET_KEY")
	mac := hmac.New(sha256.New, []byte("SECRET_KEY"))
	mac.Write([]byte("recvWindow=0&symbol=BTC-USDT&timestamp=1696751141337"))
	assert.Equal(t, "recvWindow=0&symbol=BTC-USDT&timestamp=1696751141337&signature="+hex.EncodeToString(mac.Sum(nil)), query, "signQuery should append the signature over the documented example")
}

func TestSign(t *testing.T) {
	t.Parallel()
	signature := sign("recvWindow=0&symbol=BTC-USDT&timestamp=1696751141337", "SECRET_KEY")
	assert.Len(t, signature, 64, "sign should return 64 hex characters")
	assert.Equal(t, strings.ToLower(signature), signature, "sign should return lowercase hex")
	// The output of the openssl command the documentation signs this example with
	assert.Equal(t, "fe041f159118c90ac13eab4d32f9e2d75b80ca6fe17ca8acd290aba864753ce2", signature, "sign should match the documented HMAC-SHA256 command")
}

func TestJSONBodyFields(t *testing.T) {
	t.Parallel()
	fields, err := jsonBodyFields(nil)
	require.NoError(t, err, "jsonBodyFields must not error for nil")
	assert.Empty(t, fields, "jsonBodyFields should return no fields for nil")

	fields, err = jsonBodyFields(map[string]any{"a": 1, "b": "x"})
	require.NoError(t, err, "jsonBodyFields must not error for an object")
	assert.Equal(t, map[string]json.RawMessage{"a": json.RawMessage("1"), "b": json.RawMessage(`"x"`)}, fields, "jsonBodyFields should return the object's members")

	var nilMap map[string]any
	fields, err = jsonBodyFields(nilMap)
	require.NoError(t, err, "jsonBodyFields must not error for a nil map")
	assert.NotNil(t, fields, "jsonBodyFields should return an empty map for a nil map")

	_, err = jsonBodyFields([]int{1})
	assert.ErrorIs(t, err, errSigningPayloadObject, "jsonBodyFields should reject an array")

	_, err = jsonBodyFields(func() {})
	assert.Error(t, err, "jsonBodyFields should error for a value that cannot be encoded")
}

func TestSignJSONBody(t *testing.T) {
	t.Parallel()
	fields := map[string]json.RawMessage{"b": json.RawMessage(`"x y"`), "a": json.RawMessage(`[1,{"c":2}]`), "timestamp": json.RawMessage("7"), "signature": json.RawMessage(`"old"`)}
	payload, err := signJSONBody(fields, "SECRET_KEY")
	require.NoError(t, err, "signJSONBody must not error")
	var out map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(payload, &out), "signJSONBody must return a JSON object")
	mac := hmac.New(sha256.New, []byte("SECRET_KEY"))
	mac.Write([]byte(`a=[1,{"c":2}]&b=x y&timestamp=7`))
	assert.JSONEq(t, strconv.Quote(hex.EncodeToString(mac.Sum(nil))), string(out["signature"]), "signature should replace any given one and cover the sorted members")
	assert.JSONEq(t, `"old"`, string(fields["signature"]), "the given fields should be left unchanged")

	_, err = signJSONBody(map[string]json.RawMessage{"a": json.RawMessage(`"unterminated`)}, "SECRET_KEY")
	assert.Error(t, err, "signJSONBody should error for a member that is not valid JSON")
}

func TestSigningValue(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, raw, exp string
	}{
		{"string", `"plain"`, "plain"},
		{"padded string with escaped quotes", ` "with \"quote\"" `, `with "quote"`},
		{"number", `12.5`, "12.5"},
		{"boolean", `true`, "true"},
		{"array", `[1,"a"]`, `[1,"a"]`},
		{"object", `{"k":"v"}`, `{"k":"v"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			value, err := signingValue(json.RawMessage(tc.raw))
			require.NoErrorf(t, err, "signingValue must not error for %s", tc.raw)
			assert.Equalf(t, tc.exp, value, "signingValue should render %s", tc.raw)
		})
	}
	_, err := signingValue(json.RawMessage(`"bad`))
	assert.Error(t, err, "signingValue should error for an unterminated string")
}

func TestSigningTextUnmarshalJSON(t *testing.T) {
	t.Parallel()
	t.Run("object's members", func(t *testing.T) {
		t.Parallel()
		var members map[string]signingText
		require.NoError(t, json.Unmarshal([]byte(`{"text":"a \"b\"","id":1800000000000000001,"list":["a b"],"none":null}`), &members), "Unmarshal must not error")
		assert.Equal(t, map[string]signingText{"text": `a "b"`, "id": "1800000000000000001", "list": `["a b"]`, "none": "null"}, members, "each member should be as BingX signs it")
	})

	t.Run("unterminated string", func(t *testing.T) {
		t.Parallel()
		text := signingText("kept")
		require.Error(t, text.UnmarshalJSON([]byte(`"bad`)), "UnmarshalJSON must error for an unterminated string")
		assert.Equal(t, signingText("kept"), text, "UnmarshalJSON should leave the text as it was on an error")
	})
}

func TestCheckErrorResponse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		raw  string
		exp  error
	}{
		{"empty", ``, nil},
		{"array", `[1]`, nil},
		{"no code", `{"listenKey":"a"}`, nil},
		{"zero code", `{"code":0,"msg":""}`, nil},
		{"zero string code", `{"code":"0"}`, nil},
		{"bad number code", `{"code":1.5}`, nil},
		{"bad string code", `{"code":"x"}`, nil},
		{"bool code", `{"code":true}`, nil},
		{"error", `{"code":109400,"msg":"Invalid parameters","data":{}}`, &APIError{Code: 109400, Message: "Invalid parameters"}},
		{"string code", `{"code":"100400","msg":"bad"}`, &APIError{Code: 100400, Message: "bad"}},
		{"error data", `{"code":100400,"msg":"partial","data":{"cancelResult":"FAIL"}}`, &APIError{Code: 100400, Message: "partial", Data: json.RawMessage(`{"cancelResult":"FAIL"}`)}},
		{"empty array data", `{"code":109419,"msg":"m","data":[]}`, &APIError{Code: 109419, Message: "m"}},
		{"null data", `{"code":1,"msg":"m","data":null}`, &APIError{Code: 1, Message: "m"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := checkErrorResponse(json.RawMessage(tc.raw))
			if tc.exp == nil {
				assert.NoError(t, err, "checkErrorResponse should not error")
				return
			}
			assert.Equal(t, tc.exp, err, "checkErrorResponse should return the API error")
		})
	}
}

func TestResponseCode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		raw  string
		code int64
		ok   bool
	}{
		{"empty", ``, 0, false},
		{"array", `[1]`, 0, false},
		{"no code", `{"listenKey":"a"}`, 0, false},
		{"number code", `{"code":109400}`, 109400, true},
		{"string code", `{"code":"100400"}`, 100400, true},
		{"bad number code", `{"code":1.5}`, 0, false},
		{"bad string code", `{"code":"x"}`, 0, false},
		{"bool code", `{"code":true}`, 0, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			code, ok := responseCode(json.RawMessage(tc.raw))
			assert.Equalf(t, tc.ok, ok, "responseCode should report %t for %q", tc.ok, tc.raw)
			assert.Equalf(t, tc.code, code, "responseCode should return %d for %q", tc.code, tc.raw)
		})
	}
}

func TestBadStatusCode(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		status int
		body   string
	}{
		{name: "firewall page", status: http.StatusForbidden, body: "<html><title>403 Forbidden</title></html>"},
		{name: "rate limit page", status: http.StatusTooManyRequests, body: "<html><title>429 Too Many Requests</title></html>"},
		{name: "gateway timeout page", status: http.StatusGatewayTimeout, body: "<html><title>504 Gateway Time-out</title></html>"},
		{name: "API error on an error status", status: http.StatusBadRequest, body: `{"code":104414,"msg":"Invalid parameter"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			})
			err := ex.SendAuthHTTPRequest(request.WithRetryNotAllowed(t.Context()), exchange.RestSpot, http.MethodPost, "/openApi/test", nil, spotCancelOrderRate, nil)
			require.ErrorIs(t, err, request.ErrBadStatus, "SendAuthHTTPRequest must return the requester's bad status error")
			status, ok := badStatusCode(err)
			require.True(t, ok, "badStatusCode must find the reply's status")
			assert.Equal(t, tc.status, status, "badStatusCode should return the reply's HTTP status")
		})
	}
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "another error", err: context.DeadlineExceeded},
		{name: "bad status without its text", err: request.ErrBadStatus},
		{name: "bad status without a number", err: fmt.Errorf("%w: unknown", request.ErrBadStatus)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, ok := badStatusCode(tc.err)
			assert.False(t, ok, "badStatusCode should find no status in an error without one")
		})
	}
}

func TestIsEmptyJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		value string
		exp   bool
	}{
		{"empty object", `{}`, true},
		{"padded empty array", " [] ", true},
		{"empty string", `""`, true},
		{"object with a member", `{"a":1}`, false},
		{"number", `0`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, isEmptyJSON([]byte(tc.value)), "isEmptyJSON should report %t for %q", tc.exp, tc.value)
		})
	}
}

func TestDecodeResponse(t *testing.T) {
	t.Parallel()
	type pair struct {
		Total uint64            `json:"total"`
		Rows  []json.RawMessage `json:"rows"`
	}
	type margin struct {
		Amount float64 `json:"amount"`
		Type   uint64  `json:"type"`
	}
	t.Run("data member", func(t *testing.T) {
		t.Parallel()
		var resp *ListenKeyResponse
		require.NoError(t, decodeResponse(json.RawMessage(`{"code":0,"msg":"","data":{"listenKey":"a"}}`), &resp), "decodeResponse must not error")
		assert.Equal(t, &ListenKeyResponse{ListenKey: "a"}, resp, "decodeResponse should decode the data member")
	})
	t.Run("bare object", func(t *testing.T) {
		t.Parallel()
		var resp *ListenKeyResponse
		require.NoError(t, decodeResponse(json.RawMessage(`{"listenKey":"b"}`), &resp), "decodeResponse must not error")
		assert.Equal(t, &ListenKeyResponse{ListenKey: "b"}, resp, "decodeResponse should decode a body without the envelope")
	})
	t.Run("bare array", func(t *testing.T) {
		t.Parallel()
		var resp []ListenKeyResponse
		require.NoError(t, decodeResponse(json.RawMessage(`[{"listenKey":"c"}]`), &resp), "decodeResponse must not error")
		assert.Equal(t, []ListenKeyResponse{{ListenKey: "c"}}, resp, "decodeResponse should decode a bare array")
	})
	t.Run("rows and total", func(t *testing.T) {
		t.Parallel()
		var resp *pair
		require.NoError(t, decodeResponse(json.RawMessage(`{"total":1,"rows":[{}]}`), &resp), "decodeResponse must not error")
		assert.Equal(t, &pair{Total: 1, Rows: []json.RawMessage{json.RawMessage(`{}`)}}, resp, "decodeResponse should decode the whole body")
	})
	t.Run("top level fields beside code", func(t *testing.T) {
		t.Parallel()
		var resp *margin
		require.NoError(t, decodeResponse(json.RawMessage(`{"amount":1.5,"code":0,"msg":"","type":1}`), &resp), "decodeResponse must not error")
		assert.Equal(t, &margin{Amount: 1.5, Type: 1}, resp, "decodeResponse should decode fields beside the code")
	})
	t.Run("no result wanted", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, body string
			err        error
		}{
			{name: "no data member", body: `{"code":0,"msg":""}`},
			{name: "null data", body: `{"code":0,"data":null}`},
			{name: "null body", body: `null`},
			{name: "empty body", err: common.ErrNoResponse},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				assert.ErrorIs(t, decodeResponse(json.RawMessage(tc.body), nil), tc.err, "decodeResponse should error for an empty body alone when no result is wanted")
			})
		}
	})
	t.Run("nil pointer as the result", func(t *testing.T) {
		t.Parallel()
		var resp *ListenKeyResponse
		assert.Error(t, decodeResponse(json.RawMessage(`{"code":0,"data":{"listenKey":"a"}}`), resp), "decodeResponse should error for a nil pointer rather than take it as no result wanted")
	})
	t.Run("empty and null bodies", func(t *testing.T) {
		t.Parallel()
		var resp *ListenKeyResponse
		assert.ErrorIs(t, decodeResponse(nil, &resp), common.ErrNoResponse, "decodeResponse should error for an empty body")
		assert.ErrorIs(t, decodeResponse(json.RawMessage(`null`), &resp), common.ErrNoResponse, "decodeResponse should error for a null body")
		assert.ErrorIs(t, decodeResponse(json.RawMessage(`{"code":0,"data":null}`), &resp), common.ErrNoResponse, "decodeResponse should error for null data")
		assert.ErrorIs(t, decodeResponse(json.RawMessage(`{"code":0,"data":null}`), &resp), errNullData, "decodeResponse should say the data is null")
		assert.NotErrorIs(t, decodeResponse(nil, &resp), errNullData, "decodeResponse should not report an empty body as null data")
		assert.NotErrorIs(t, decodeResponse(json.RawMessage(`null`), &resp), errNullData, "decodeResponse should not report a null body as null data")
	})
	t.Run("string data", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, body, quoted, text string
		}{
			{"null", `{"code":0,"data":"null"}`, `"null"`, "null"},
			{"escaped quote", `{"code":0,"data":"a\"b"}`, `"a\"b"`, `a"b`},
			{"empty", `{"code":0,"data":""}`, `""`, ""},
			{"padded null", `{"code":0,"data":" null "}`, `" null "`, " null "},
			{"escaped key and spaces beside nested data", `{"other":{"data":null},"d\u0061ta": "a\u0022b" ,"code":0}`, `"a\u0022b"`, `a"b`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var s *string
				require.NoError(t, decodeResponse(json.RawMessage(tc.body), &s), "decodeResponse must not error for string data")
				require.NotNil(t, s, "decodeResponse must decode string data")
				assert.Equal(t, tc.text, *s, "decodeResponse should decode string data as the string")
				var raw json.RawMessage
				require.NoError(t, decodeResponse(json.RawMessage(tc.body), &raw), "decodeResponse must not error for string data as raw JSON")
				assert.Equal(t, tc.quoted, string(raw), "decodeResponse should keep string data's quotes and escapes")
				var resp *ListenKeyResponse
				assert.Error(t, decodeResponse(json.RawMessage(tc.body), &resp), "decodeResponse should error for string data where an object is expected")
			})
		}
	})
	t.Run("malformed envelope", func(t *testing.T) {
		t.Parallel()
		var resp *ListenKeyResponse
		assert.ErrorIs(t, decodeResponse(json.RawMessage(`{"data":`), &resp), errUnexpectedEnvelope, "decodeResponse should error for a truncated envelope")
		assert.Error(t, decodeResponse(json.RawMessage(`{"data":"x"}`), &resp), "decodeResponse should error when data does not decode into the result")
	})
}

func TestAPIErrorError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  *APIError
		want string
	}{
		{
			name: "mapped code",
			err:  &APIError{Code: 109421, Message: "order not found"},
			want: "BingX API error: order not found: code 109421 msg order not found",
		},
		{
			name: "unmapped code with data",
			err:  &APIError{Code: 100404, Message: "not found", Data: json.RawMessage(`{"a":1}`)},
			want: `BingX API error: code 100404 msg not found data {"a":1}`,
		},
		{
			name: "mapped code with data",
			err:  &APIError{Code: 100413, Message: "Incorrect apiKey", Data: json.RawMessage(`{"b":2}`)},
			want: `BingX API error: authenticated request failed: code 100413 msg Incorrect apiKey data {"b":2}`,
		},
		{
			name: "empty data",
			err:  &APIError{Code: 100400, Message: "Invalid data format", Data: json.RawMessage{}},
			want: "BingX API error: code 100400 msg Invalid data format",
		},
		{
			name: "array data",
			err:  &APIError{Code: 100400, Message: "Invalid data format", Data: json.RawMessage(`[1]`)},
			want: "BingX API error: code 100400 msg Invalid data format data [1]",
		},
		{
			name: "string data",
			err:  &APIError{Code: 100400, Message: "Invalid data format", Data: json.RawMessage("detail")},
			want: "BingX API error: code 100400 msg Invalid data format data detail",
		},
		{
			name: "number data without a message",
			err:  &APIError{Code: 100413, Data: json.RawMessage("1")},
			want: "BingX API error: authenticated request failed: code 100413 msg  data 1",
		},
		{
			name: "seven-digit code",
			err:  &APIError{Code: 1109421, Message: "order not found"},
			want: "BingX API error: code 1109421 msg order not found",
		},
		{
			name: "negative code",
			err:  &APIError{Code: -109421, Message: "order not found"},
			want: "BingX API error: code -109421 msg order not found",
		},
		{
			name: "code past 32 bits",
			err:  &APIError{Code: 1<<32 + 109421, Message: "order not found"},
			want: "BingX API error: code 4295076717 msg order not found",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.want, tc.err.Error(), "Error should name the mapped error, code, message and any data")
		})
	}
}

func TestAPIErrorUnwrap(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  *APIError
		want error
	}{
		{"unknown order", &APIError{Code: 109421, Message: "order not found"}, order.ErrOrderNotFound},
		{"unknown pair", &APIError{Code: 109425}, currency.ErrPairNotFound},
		{"signature failure", &APIError{Code: 100001}, request.ErrAuthRequestFailed},
		{"missing signature", &APIError{Code: 100412}, request.ErrAuthRequestFailed},
		{"incorrect API key with data", &APIError{Code: 100413, Message: "Incorrect apiKey", Data: json.RawMessage(`{"b":2}`)}, request.ErrAuthRequestFailed},
		{"IP address not whitelisted", &APIError{Code: 100419}, request.ErrAuthRequestFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ElementsMatch(t, []error{errAPIResponse, tc.want}, tc.err.Unwrap(), "Unwrap should return errAPIResponse and the mapped error")
			assert.ErrorIs(t, tc.err, tc.want, "a mapped code should match its package error")
			assert.ErrorIs(t, tc.err, errAPIResponse, "every API error should match errAPIResponse")
		})
	}
	for _, err := range []*APIError{
		{Code: 100404, Message: "not found", Data: json.RawMessage(`{"a":1}`)},
		{Code: 100421, Message: "Null timestamp or timestamp mismatch"},
		{Code: -109421, Message: "order not found"},
		{Code: 1109421, Message: "order not found"},
		{Code: 1<<32 + 109421, Message: "order not found"},
	} {
		t.Run("unmapped code "+strconv.FormatInt(err.Code, 10), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, []error{errAPIResponse}, err.Unwrap(), "Unwrap should return errAPIResponse alone for an unmapped code")
			assert.ErrorIs(t, err, errAPIResponse, "every API error should match errAPIResponse")
			assert.NotErrorIs(t, err, order.ErrOrderNotFound, "an unmapped code should not match a mapped error")
		})
	}
	for code, target := range errorCodeToErrorMap {
		t.Run(strconv.FormatInt(code, 10), func(t *testing.T) {
			t.Parallel()
			err := &APIError{Code: code}
			assert.ElementsMatch(t, []error{errAPIResponse, target}, err.Unwrap(), "Unwrap should return errAPIResponse and the mapped error")
			assert.ErrorIsf(t, err, target, "code %d should match its mapped error", code)
			assert.ErrorIs(t, err, errAPIResponse, "every API error should match errAPIResponse")
		})
	}
}

func TestAPIErrorOutcomeUnknown(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		code    int64
		message string
		unknown bool
	}{
		{code: 100500, unknown: true},
		{code: 100501, unknown: true},
		{code: 101500, unknown: true},
		{code: 101505, unknown: true},
		{code: 103200, unknown: true},
		{code: 104500, unknown: true},
		{code: 106500, unknown: true},
		{code: 106551, unknown: true},
		{code: 109400, message: "internal service busy, please retry later", unknown: true},
		{code: 109500, unknown: true},
		{code: 109501, unknown: true},
		{code: 109701, unknown: true},
		{code: 109702, unknown: true},
		{code: 110200, unknown: true},
		{code: 110500, unknown: true},
		{code: 118500, unknown: true},
		{code: 100400},
		{code: 100404},
		{code: 100410},
		{code: 100421},
		{code: 109400},
		{code: 109400, message: "order not exist"},
		{code: 109420},
		{code: 109421},
		{code: 109429},
		{code: 110400},
	} {
		t.Run(strings.TrimSpace(strconv.FormatInt(tc.code, 10)+" "+tc.message), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.unknown, (&APIError{Code: tc.code, Message: tc.message}).outcomeUnknown(), "outcomeUnknown should report only the busy, unavailable, internal and network failures")
		})
	}
}

func TestRequireNoErrorWithoutReplyData(t *testing.T) {
	t.Parallel()
	const msg = "the call must not error"
	placeholders := []string{"placeholder-api-key", "placeholder-api-secret", "placeholder-listen-key"}
	data := `{"apiKey":"` + placeholders[0] + `","apiSecret":"` + placeholders[1] + `","listenKey":"` + placeholders[2] + `","reason":"missing data field"}`
	reply := func(status int, body string, call func(context.Context, *Exchange) error) func(*testing.T) error {
		return func(t *testing.T) error {
			t.Helper()
			ex := newTestServerExchange(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(status)
				_, _ = io.WriteString(w, body)
			})
			return call(t.Context(), ex)
		}
	}
	generateListenKey := func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GenerateListenKey(ctx)
		return err
	}
	getAPIKeyInformation := func(ctx context.Context, ex *Exchange) error {
		_, err := ex.GetAPIKeyInformation(ctx, 16789999, "")
		return err
	}
	const apiFailure = "BingX API error: authenticated request failed: code 100413 msg Incorrect apiKey"
	for _, tc := range []struct {
		name string
		err  func(*testing.T) error
		exp  string
	}{
		{"no error", func(*testing.T) error { return nil }, ""},
		{"API error", func(*testing.T) error {
			return &APIError{Code: 100413, Message: "Incorrect apiKey", Data: json.RawMessage(data)}
		}, apiFailure},
		{"wrapped API error", func(*testing.T) error {
			return fmt.Errorf("generating a listen key: %w", &APIError{Code: 100400, Message: "Invalid data format", Data: json.RawMessage(data)})
		}, "BingX API error: code 100400 msg Invalid data format"},
		{"API error with an error status", reply(http.StatusUnauthorized, `{"code":100413,"msg":"Incorrect apiKey","data":`+data+`}`, generateListenKey), apiFailure},
		{"error that wraps nothing", func(*testing.T) error { return url.EscapeError(strings.Join(placeholders, " ")) }, "url.EscapeError"},
		{"error status", reply(http.StatusForbidden, "{\n  \"detail\": \""+strings.Join(placeholders, " ")+"\"\n}", generateListenKey), "*common.multiError(*fmt.wrapError(*errors.errorString), *errors.errorString), HTTP status 403"},
		{"undecodable time", reply(http.StatusOK, `{"code":0,"data":{"apiInfos":[{"createTime":"`+strings.Join(placeholders, " ")+`"}]}}`, getAPIKeyInformation), "*fmt.wrapError(*strconv.NumError(*errors.errorString))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := tc.err(t)
			if tc.exp != "" {
				for _, value := range placeholders {
					require.ErrorContainsf(t, err, value, "the case's error must quote %s from the reply", value)
				}
			}
			recorder := new(logRecorder)
			var returned bool
			failures := testutils.RecordFailures(t, func(tb testing.TB) {
				tb.Helper()
				recorder.TB = tb
				requireNoErrorWithoutReplyData(recorder, err, msg)
				returned = true
			})
			assert.Empty(t, recorder.logs, "requireNoErrorWithoutReplyData should log nothing")
			if tc.exp == "" {
				assert.Empty(t, failures, "requireNoErrorWithoutReplyData should report no failure for a nil error")
				assert.True(t, returned, "requireNoErrorWithoutReplyData should let the test carry on after a nil error")
				return
			}
			assert.False(t, returned, "requireNoErrorWithoutReplyData should end the test")
			require.Len(t, failures, 1, "requireNoErrorWithoutReplyData must report one failure")
			_, report, found := strings.Cut(failures[0], "\tError:      \t")
			require.True(t, found, "the failure must have an error line")
			assert.Equal(t, "Received unexpected error: "+tc.exp+"\n\tTest:       \t"+t.Name()+"\n\tMessages:   \t"+msg+"\n", report, "requireNoErrorWithoutReplyData should report exactly what identifies the error")
			for _, value := range placeholders {
				assert.NotContainsf(t, failures[0], value, "requireNoErrorWithoutReplyData should leave %s out", value)
			}
		})
	}
}

func TestIntervalToString(t *testing.T) {
	t.Parallel()
	for interval, exp := range map[kline.Interval]string{
		kline.OneMin: "1m", kline.ThreeMin: "3m", kline.FiveMin: "5m", kline.FifteenMin: "15m", kline.ThirtyMin: "30m",
		kline.OneHour: "1h", kline.TwoHour: "2h", kline.FourHour: "4h", kline.SixHour: "6h", kline.EightHour: "8h",
		kline.TwelveHour: "12h", kline.OneDay: "1d", kline.ThreeDay: "3d", kline.OneWeek: "1w", kline.OneMonth: "1M",
	} {
		t.Run(interval.String(), func(t *testing.T) {
			t.Parallel()
			s, err := intervalToString(interval)
			require.NoErrorf(t, err, "intervalToString must not error for %s", interval)
			assert.Equalf(t, exp, s, "intervalToString should return %s for %s", exp, interval)
		})
	}
	_, err := intervalToString(kline.TenMin)
	assert.ErrorIs(t, err, errUnsupportedInterval, "intervalToString should reject an unsupported interval")
}

func TestSpotWebsocketIntervalToString(t *testing.T) {
	t.Parallel()
	for interval, exp := range map[kline.Interval]string{
		kline.OneMin: "1min", kline.ThreeMin: "3min", kline.FiveMin: "5min", kline.FifteenMin: "15min", kline.ThirtyMin: "30min",
		kline.OneHour: "60min", kline.TwoHour: "2hour", kline.FourHour: "4hour", kline.SixHour: "6hour", kline.EightHour: "8hour",
		kline.TwelveHour: "12hour", kline.OneDay: "1day", kline.ThreeDay: "3day", kline.OneWeek: "1week", kline.OneMonth: "1mon",
	} {
		t.Run(interval.String(), func(t *testing.T) {
			t.Parallel()
			s, err := spotWebsocketIntervalToString(interval)
			require.NoErrorf(t, err, "spotWebsocketIntervalToString must not error for %s", interval)
			assert.Equalf(t, exp, s, "spotWebsocketIntervalToString should return %s for %s", exp, interval)
		})
	}
	_, err := spotWebsocketIntervalToString(kline.TenMin)
	assert.ErrorIs(t, err, errUnsupportedInterval, "spotWebsocketIntervalToString should reject an unsupported interval")
}

func TestSetTimeRange(t *testing.T) {
	t.Parallel()
	start, end := time.UnixMilli(1000), time.UnixMilli(2000)
	params := url.Values{}
	require.NoError(t, setTimeRange(params, "startTs", "endTs", start, end), "setTimeRange must not error")
	assert.Equal(t, url.Values{"startTs": {"1000"}, "endTs": {"2000"}}, params, "setTimeRange should set both bounds under the given keys")

	params = url.Values{}
	require.NoError(t, setTimeRange(params, "startTime", "endTime", start, time.Time{}), "setTimeRange must not error for an open end")
	assert.Equal(t, url.Values{"startTime": {"1000"}}, params, "setTimeRange should leave an unset bound out")

	require.NoError(t, setTimeRange(params, "startTime", "endTime", start, start), "setTimeRange must not error for equal bounds")
	err := setTimeRange(url.Values{}, "startTime", "endTime", end, start)
	assert.ErrorIs(t, err, common.ErrStartAfterEnd, "setTimeRange should reject a reversed range")
	assert.ErrorIs(t, err, errInvalidTimeRange, "setTimeRange should wrap errInvalidTimeRange")

	for _, tc := range []struct {
		name       string
		start, end time.Time
		exp        url.Values
	}{
		{name: "start at the Unix epoch", start: time.Unix(0, 0), end: end, exp: url.Values{"startTime": {"0"}, "endTime": {"2000"}}},
		{name: "end at the Unix epoch", end: time.Unix(0, 0), exp: url.Values{"endTime": {"0"}}},
		{name: "bounds within a millisecond", start: start.Add(999 * time.Microsecond), end: end.Add(999 * time.Microsecond), exp: url.Values{"startTime": {"1000"}, "endTime": {"2000"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params := url.Values{}
			require.NoError(t, setTimeRange(params, "startTime", "endTime", tc.start, tc.end), "setTimeRange must not error")
			assert.Equal(t, tc.exp, params, "setTimeRange should set each bound to the millisecond it falls in")
		})
	}

	beforeEpoch, tooLate := time.UnixMilli(-1), time.UnixMilli(math.MaxInt64).Add(time.Millisecond)
	for _, tc := range []struct {
		name, key  string
		start, end time.Time
		err        error
	}{
		{name: "start before 1970", key: "startTime", start: beforeEpoch, end: end, err: common.ErrTimeBeforeUnixEpoch},
		{name: "end before 1970", key: "endTime", end: beforeEpoch, err: common.ErrTimeBeforeUnixEpoch},
		{name: "start too late", key: "startTime", start: tooLate, err: common.ErrTimeTooLate},
		{name: "end too late", key: "endTime", start: start, end: tooLate, err: common.ErrTimeTooLate},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params := url.Values{}
			err := setTimeRange(params, "startTime", "endTime", tc.start, tc.end)
			require.ErrorIs(t, err, tc.err, "setTimeRange must refuse a bound a millisecond timestamp cannot hold")
			assert.ErrorIs(t, err, errInvalidTimeRange, "setTimeRange should wrap errInvalidTimeRange")
			assert.ErrorContains(t, err, tc.key, "setTimeRange should name the bound it refuses")
			assert.Empty(t, params, "setTimeRange should set neither bound of a range it refuses")
		})
	}
}

func TestNumericIDUnmarshalJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw string
		exp NumericID
	}{
		{`1970374651259387904`, 1970374651259387904},
		{`"1970374651259387904"`, 1970374651259387904},
		{`null`, 0},
		{`""`, 0},
		{`18446744073709551615`, 18446744073709551615},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			t.Parallel()
			var id NumericID
			require.NoErrorf(t, json.Unmarshal([]byte(tc.raw), &id), "Unmarshal must not error for %s", tc.raw)
			assert.Equalf(t, tc.exp, id, "Unmarshal should decode %s exactly", tc.raw)
			direct := NumericID(99)
			require.NoErrorf(t, direct.UnmarshalJSON([]byte(tc.raw)), "UnmarshalJSON must not error for %s", tc.raw)
			assert.Equalf(t, tc.exp, direct, "UnmarshalJSON should decode %s exactly", tc.raw)
		})
	}
	for _, raw := range []string{`"abc"`, `-1`, `1.5`, `18446744073709551616`} {
		t.Run(raw, func(t *testing.T) {
			t.Parallel()
			var id NumericID
			assert.ErrorIsf(t, json.Unmarshal([]byte(raw), &id), errInvalidNumericID, "Unmarshal should reject %s", raw)
			assert.ErrorIsf(t, id.UnmarshalJSON([]byte(raw)), errInvalidNumericID, "UnmarshalJSON should reject %s", raw)
		})
	}
}

func TestNumericIDString(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "1970374651259387904", NumericID(1970374651259387904).String(), "String should return the decimal form")
}

func TestPercentageUnmarshalJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw string
		exp Percentage
	}{
		{`"-1.05%"`, -1.05},
		{`"2.91%"`, 2.91},
		{`"-1.0300%"`, -1.03},
		{`"-1.05"`, -1.05},
		{`-1.05`, -1.05},
		{`"0%"`, 0},
		{`"-1.04%"`, -1.04},
		{`"-0.02"`, -0.02},
		{`2.5`, 2.5},
		{`""`, 0},
		{`null`, 0},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			t.Parallel()
			p := Percentage(99)
			require.NoError(t, json.Unmarshal([]byte(tc.raw), &p), "Unmarshal must not error")
			assert.Equal(t, tc.exp, p, "Unmarshal should decode the percentage shown")
			direct := Percentage(99)
			require.NoError(t, direct.UnmarshalJSON([]byte(tc.raw)), "UnmarshalJSON must not error")
			assert.Equal(t, tc.exp, direct, "UnmarshalJSON should decode the percentage shown")
		})
	}
	for _, raw := range []string{`"abc%"`, `"%"`, `"1.05%%"`, `"1.0x%"`, `true`} {
		t.Run(raw, func(t *testing.T) {
			t.Parallel()
			var p Percentage
			assert.ErrorIs(t, json.Unmarshal([]byte(raw), &p), errInvalidPercentage, "Unmarshal should reject a value that is not a percentage")
			assert.ErrorIs(t, p.UnmarshalJSON([]byte(raw)), errInvalidPercentage, "UnmarshalJSON should reject a value that is not a percentage")
		})
	}
}

func TestPercentageFloat64(t *testing.T) {
	t.Parallel()
	assert.Equal(t, -1.05, Percentage(-1.05).Float64(), "Float64 should return the percentage")
}

func TestGroupedNumberUnmarshalJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw string
		exp GroupedNumber
	}{
		{`"4,103,269.16"`, 4103269.16},
		{`"1,234,567,890.5"`, 1234567890.5},
		{`"-1,648.97741863"`, -1648.97741863},
		{`"12,000"`, 12000},
		{`"-12,000"`, -12000},
		{`"123,456.78"`, 123456.78},
		{`"-824.48845881"`, -824.48845881},
		{`"24534.446799999998"`, 24534.446799999998},
		{`"0.00012345"`, 0.00012345},
		{`"1.5e-7"`, 1.5e-7},
		{`1648.5`, 1648.5},
		{`"0"`, 0},
		{`""`, 0},
		{`null`, 0},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			t.Parallel()
			g := GroupedNumber(99)
			require.NoError(t, g.UnmarshalJSON([]byte(tc.raw)), "UnmarshalJSON must not error")
			assert.Equal(t, tc.exp, g, "UnmarshalJSON should decode the number without its commas")
		})
	}
	for _, raw := range []string{`"1,5"`, `"12,34"`, `"1234,567"`, `"1,2345"`, `"1,234,56"`, `"1,,234"`, `",123"`, `"1.234,567"`, `"1,234.5,6"`, `"4,103x"`, `","`, `1,234`, `true`} {
		t.Run(raw, func(t *testing.T) {
			t.Parallel()
			g := GroupedNumber(99)
			assert.Error(t, g.UnmarshalJSON([]byte(raw)), "UnmarshalJSON should reject a value that is not a number")
			assert.Equal(t, GroupedNumber(99), g, "UnmarshalJSON should leave the number alone on an error")
		})
	}
	t.Run("not a finite number", func(t *testing.T) {
		t.Parallel()
		g := GroupedNumber(99)
		assert.ErrorIs(t, g.UnmarshalJSON([]byte(`"NaN"`)), types.ErrNonFiniteNumber, "UnmarshalJSON should reject a value that is not finite")
		assert.Equal(t, GroupedNumber(99), g, "UnmarshalJSON should leave the number alone on an error")
	})
}

func TestGroupedNumberFloat64(t *testing.T) {
	t.Parallel()
	assert.Equal(t, 4103269.16, GroupedNumber(4103269.16).Float64(), "Float64 should return the number")
}

func TestVSTAdjustTypeUnmarshalJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		raw string
		exp VSTAdjustType
	}{
		{`0`, VSTAdjustTypeIncrease},
		{`"0"`, VSTAdjustTypeIncrease},
		{`1`, VSTAdjustTypeDecrease},
		{`"1"`, VSTAdjustTypeDecrease},
		{`""`, ""},
		{`null`, ""},
	} {
		t.Run(tc.raw, func(t *testing.T) {
			t.Parallel()
			v := VSTAdjustType("2")
			require.NoError(t, v.UnmarshalJSON([]byte(tc.raw)), "UnmarshalJSON must not error")
			assert.Equal(t, tc.exp, v, "UnmarshalJSON should decode the adjustment type")
		})
	}
	for _, raw := range []string{`"up"`, `true`, `{}`} {
		t.Run(raw, func(t *testing.T) {
			t.Parallel()
			var v VSTAdjustType
			assert.ErrorIs(t, v.UnmarshalJSON([]byte(raw)), errInvalidNumericID, "UnmarshalJSON should reject a value that is not a number")
		})
	}
}
