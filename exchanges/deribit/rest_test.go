package deribit

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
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
	"github.com/thrasher-corp/gocryptotrader/common/crypto"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/nonce"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/standin"
	"github.com/thrasher-corp/gocryptotrader/types"
)

const (
	// canManipulateRealOrders lets live tests with credentials change the account they act for, such as placing and
	// cancelling orders priced away from the market, cancelling every open order or quote in a cancel-all's scope,
	// creating a deposit address, resetting market maker protection and returning a setting nothing reads back to
	// Deribit's default. The tests cancelling and editing an order name order ID 1, or the label liveForeignName, assumed
	// unused, expecting Deribit to find no order, and could cancel or edit an open order of the account's with that ID or
	// label
	canManipulateRealOrders = false
	// liveForeignID is 2^62, millions of times the largest ID in Deribit's API reference, chosen so that a live case
	// naming it names no user, member, transfer, withdrawal, Block RFQ, quote or announcement that exists
	liveForeignID = 1 << 62
	// liveForeignAddress is no valid address, so no address book can hold it, and a live withdrawal, transfer or
	// address book change naming it should be refused
	liveForeignAddress = "gct-live-test-unknown-address"
	// liveSessionName is the session a live test forks a token from, the same in every run, so the runs share sessions
	liveSessionName = "gct-live-test"
	// testClientID and testClientSecret are placeholder credentials, which the mock responses and the test servers accept
	testClientID     = "mock-client-id"
	testClientSecret = "mock-client-secret"
)

var e *Exchange

// liveForeignName is a name of the test run's own, from its start time, for a live case to name a block trade nonce,
// counterparty signature, quote set, MMP group or order label that no account should hold, so that Deribit refuses it or
// finds nothing by it
var liveForeignName = "gct-live-test-" + strconv.FormatInt(time.Now().UnixNano(), 36)

// serveREST has the handler answer an exchange's REST requests
func serveREST(t *testing.T, ex *Exchange, handler http.Handler) {
	t.Helper()
	server := httptest.NewTestServer(t, handler)
	require.NoError(t, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
	require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestFutures.String(), server.URL), "SetRunningURL must not error")
}

// newTestServerExchange returns an exchange, with placeholder credentials, whose REST requests the handler serves, for
// responses the mock recording cannot express, such as malformed payloads and errors
func newTestServerExchange(t *testing.T, handler http.Handler) *Exchange {
	t.Helper()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
	ex.Name = t.Name()
	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testClientID, Secret: testClientSecret})
	serveREST(t, ex, handler)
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

// newUnavailableServerExchange returns an exchange whose REST requests all fail
func newUnavailableServerExchange(t *testing.T) *Exchange {
	t.Helper()
	return newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
}

// subtestName names a subtest after its case's input, as t.Run names a subtest without a name "#00"
func subtestName(input string) string {
	if input == "" {
		return "empty"
	}
	return input
}

// countingTransport counts the requests sent through it
type countingTransport struct {
	base http.RoundTripper
	sent atomic.Int32
}

// RoundTrip counts a request and sends it
func (c *countingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	c.sent.Add(1)
	return c.base.RoundTrip(r)
}

// newTimeoutServerExchange returns an exchange, with placeholder credentials, whose REST requests are never answered and
// so time out after a short HTTP client timeout, and the transport counting the requests its client sends
func newTimeoutServerExchange(t *testing.T) (*Exchange, *countingTransport) {
	t.Helper()
	unanswered := make(chan struct{})
	server := httptest.NewTestServer(t, http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		select {
		case <-r.Context().Done():
		case <-unanswered:
		}
	}))
	t.Cleanup(func() { close(unanswered) })
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
	ex.Name = t.Name()
	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testClientID, Secret: testClientSecret})
	transport := &countingTransport{base: server.Client().Transport}
	require.NoError(t, ex.SetHTTPClient(&http.Client{Transport: transport, Timeout: 100 * time.Millisecond}), "SetHTTPClient must not error")
	require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestFutures.String(), server.URL), "SetRunningURL must not error")
	return ex, transport
}

// skipLiveIfSecurityKeyChallenged skips a live case that Deribit answered with a security key challenge, as it does for
// the methods it marks TFA required when the account has two-factor authentication, which the case cannot confirm
func skipLiveIfSecurityKeyChallenged(t *testing.T, err error) {
	t.Helper()
	if errors.Is(err, ErrSecurityKeyAuthorisationRequired) {
		t.Skip("Deribit asks this account for two-factor authentication, which the live case cannot give")
	}
}

func TestSkipLiveIfSecurityKeyChallenged(t *testing.T) {
	t.Parallel()
	forbidden := &APIError{Code: 13021, Message: "forbidden"}
	unauthorised := &APIError{Code: 13009, Message: "unauthorized"}
	rateLimited := &APIError{Code: 10028, Message: "too_many_requests"}
	codeRefused := &APIError{Code: 13668, Message: "security_key_authorization_error", Data: json.RawMessage(`{"reason":"tfa_code_not_matched"}`)}
	setupRequired := &APIError{Code: 13904, Message: "security_key_setup_required"}
	badStatus := fmt.Errorf("Deribit %w: 503 raw response: unavailable", request.ErrBadStatus)
	for _, tc := range []struct {
		name    string
		err     error
		skipped bool
	}{
		{name: "answered"},
		{name: "security key challenge", err: testSecurityKeyChallengeError(), skipped: true},
		{name: "security key challenge after another error", err: common.AppendError(&APIError{Code: 10004, Message: "order_not_found"}, testSecurityKeyChallengeError()), skipped: true},
		{name: "security key challenge carrying only its flag", err: &SecurityKeyChallengeError{AuthorisationRequired: true}, skipped: true},
		{name: "security key challenge for a hardware key", err: &SecurityKeyChallengeError{AuthorisationRequired: true, Challenge: testSecurityKeyChallenge, RelyingPartyID: "www.deribit.com", SecurityKeys: []SecurityKey{{Type: "webauthn", Name: "hardware key"}}}, skipped: true},
		{name: "security key authorisation sentinel", err: ErrSecurityKeyAuthorisationRequired, skipped: true},
		{name: "refused over REST", err: fmt.Errorf("%w: %w", request.ErrAuthRequestFailed, forbidden)},
		{name: "refused over the websocket", err: forbidden},
		{name: "unauthorised over REST", err: fmt.Errorf("%w: %w", request.ErrAuthRequestFailed, unauthorised)},
		{name: "unauthorised over the websocket", err: unauthorised},
		{name: "rate limited over REST", err: fmt.Errorf("%w: %w", request.ErrAuthRequestFailed, rateLimited)},
		{name: "rate limited over the websocket", err: rateLimited},
		{name: "security key code refused over REST", err: fmt.Errorf("%w: %w", request.ErrAuthRequestFailed, codeRefused)},
		{name: "security key code refused over the websocket", err: codeRefused},
		{name: "security key setup required over REST", err: fmt.Errorf("%w: %w", request.ErrAuthRequestFailed, setupRequired)},
		{name: "security key setup required over the websocket", err: setupRequired},
		{name: "public request failure", err: badStatus},
		{name: "authenticated request failure", err: common.AppendError(badStatus, request.ErrAuthRequestFailed)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var skipped bool
			t.Run("live case", func(t *testing.T) {
				defer func() { skipped = t.Skipped() }()
				skipLiveIfSecurityKeyChallenged(t, tc.err)
			})
			assert.Equal(t, tc.skipped, skipped, "skipLiveIfSecurityKeyChallenged should skip a live case only when Deribit challenges it")
		})
	}
}

// errorCodeMethodSwitchedOff is the code of method_switched_off_by_admin, with which Deribit answers every request for a
// method it has switched off for a time
const errorCodeMethodSwitchedOff = 13025

// skipLiveIfSwitchedOff skips a live case whose method Deribit has switched off for a time, as no request for it can
// succeed until Deribit switches it back on
func skipLiveIfSwitchedOff(t *testing.T, err error) {
	t.Helper()
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Code == errorCodeMethodSwitchedOff {
		t.Skip("Deribit has temporarily switched off this method")
	}
}

func TestSkipLiveIfSwitchedOff(t *testing.T) {
	t.Parallel()
	switchedOffBody := `{"jsonrpc":"2.0","error":{"code":13025,"message":"method_switched_off_by_admin"},"testnet":false}`
	switchedOff := &APIError{Code: errorCodeMethodSwitchedOff, Message: "method_switched_off_by_admin"}
	rateLimited := &APIError{Code: 10028, Message: "too_many_requests"}
	badStatus := fmt.Errorf("Deribit %w: 503 raw response: unavailable", request.ErrBadStatus)
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, err := w.Write([]byte(switchedOffBody))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	_, restErr := ex.GetLastSettlementsByCurrency(t.Context(), testLastSettlementsByCurrencyRequest())
	require.Error(t, restErr, "GetLastSettlementsByCurrency must return Deribit's refusal")
	for _, tc := range []struct {
		name    string
		err     error
		skipped bool
	}{
		{name: "answered"},
		{name: "switched off over public REST", err: restErr, skipped: true},
		{name: "switched off over the websocket", err: switchedOff, skipped: true},
		{name: "switched off over authenticated REST", err: fmt.Errorf("%w: %w", request.ErrAuthRequestFailed, switchedOff), skipped: true},
		{name: "rate limited", err: rateLimited},
		{name: "rate limited over authenticated REST", err: fmt.Errorf("%w: %w", request.ErrAuthRequestFailed, rateLimited)},
		{name: "request failure", err: badStatus},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var skipped bool
			t.Run("live case", func(t *testing.T) {
				defer func() { skipped = t.Skipped() }()
				skipLiveIfSwitchedOff(t, tc.err)
			})
			assert.Equal(t, tc.skipped, skipped, "skipLiveIfSwitchedOff should skip a live case only when Deribit has switched its method off")
		})
	}
}

// requestRefusalCodes are the codes of Deribit's errors that refuse or fail a request itself rather than answer what it
// asks for, such as those for a malformed request, an unknown method, refused credentials, a rate limit or an outage.
// Any other refusal is an answer, as a request naming nothing that exists or another account's user or resource draws
// one
var requestRefusalCodes = []int64{
	-32700, -32602, -32600, -32601, -32000, 10000, 10001, 10019, 10022, 10023, 10024, 10025, 10028, 10030, 10031, 10033,
	10040, 10041, 10047, 10048, 10066, 11031, 11050, 11051, 11056, 11094, 11095, 11098, 12003, 12004, 12005, 12998, 13004,
	13005, 13006, 13007, 13008, 13009, 13010, 13011, 13015, 13018, 13025, 13028, 13403, 13503, 13666, 13777, 13778, 13780,
	13793, 13888, 13903,
}

// requireAnsweredOnMerits fails a live case unless Deribit answered its request on the merits: the request succeeded,
// Deribit asked for a security key, or Deribit refused what the request asked for, as when the account lacks what the
// method needs. It reports whether the request succeeded
func requireAnsweredOnMerits(t *testing.T, err error, method string) bool {
	t.Helper()
	if err == nil {
		return true
	}
	if errors.Is(err, ErrSecurityKeyAuthorisationRequired) {
		return false
	}
	var apiErr *APIError
	require.ErrorAsf(t, err, &apiErr, "%s must return Deribit's answer", method)
	require.NotContainsf(t, requestRefusalCodes, apiErr.Code, "%s must be answered on its merits rather than refused as a request", method)
	return false
}

// requireRefusedOnMerits fails a live case built to be refused unless its request fails and requireAnsweredOnMerits
// accepts the error. The case fills selected fields with values no account should hold, and Deribit refuses some such
// values as invalid params, so an invalid params error naming one of foreignParams, the fields so filled, is accepted
// too
func requireRefusedOnMerits(t *testing.T, err error, method string, foreignParams ...string) {
	t.Helper()
	require.Errorf(t, err, "%s must be refused, as its request is built to be refused", method)
	var apiErr *APIError
	if errors.As(err, &apiErr) && apiErr.Code == -32602 {
		var data invalidParamsData
		if json.Unmarshal(apiErr.Data, &data) == nil && slices.Contains(foreignParams, data.Param) {
			return
		}
	}
	requireAnsweredOnMerits(t, err, method)
}

// orderNotFoundReply is Deribit's refusal of a request naming an order that no ID or label finds, as the complete error
// code table in its documentation gives it, with which the mock build's stand-ins answer the cases naming order ID 1 or
// the label liveForeignName
const orderNotFoundReply = `{"jsonrpc":"2.0","error":{"code":10004,"message":"order_not_found"}}`

const (
	// retryReply has a request sent again
	retryReply = `{"jsonrpc":"2.0","error":{"code":10040,"message":"retry"}}`
	// unexpectedRequestReply refuses a request a test does not expect
	unexpectedRequestReply = `{"jsonrpc":"2.0","error":{"code":-32602,"message":"unexpected request"}}`
)

// newRequestListingExchange returns ex, a stand-in answering each REST request with answer's reply for its method and
// params, and sent, which lists the method and params of each request ex received, in order
func newRequestListingExchange(t *testing.T, answer func(method string, params json.RawMessage) string) (ex *Exchange, sent func() []string) {
	t.Helper()
	var mu sync.Mutex
	var requests []string
	ex = newWrapperServerExchange(t, func(method string, params json.RawMessage) string {
		mu.Lock()
		requests = append(requests, method+" "+string(params))
		mu.Unlock()
		return answer(method, params)
	})
	return ex, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(requests)
	}
}

// sentRequest is a request given to a method, and the JSON-RPC method and params the method must send for it
type sentRequest[T any] struct {
	name string
	req  *T
	sent string
}

// testSentRequests checks that method and websocketMethod, its form over the websocket, each answered with result, send
// each case's request once with every parameter the request sets, each under the name Deribit documents, and none it
// leaves unset, and leave the request as it was given
func testSentRequests[T, R any](t *testing.T, method func(*Exchange, context.Context, *T) (R, error), websocketMethod func(WebsocketAPI, context.Context, *T) (R, error), result string, cases []sentRequest[T]) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			given := fmt.Sprintf("%#v", *tc.req)
			ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string { return `{"jsonrpc":"2.0","result":` + result + `}` })
			_, err := method(ex, t.Context(), tc.req)
			assert.NoError(t, err, "the method should not error")
			assert.Equal(t, []string{tc.sent}, sent(), "the method should send every parameter given")
			assert.Equal(t, given, fmt.Sprintf("%#v", *tc.req), "the method should leave the request as it was given")
		})
	}
	if !mockTests {
		// Only the mock websocket lists the requests it receives
		return
	}
	ex, venue := newWebsocketTestExchange(t)
	// The requests are sent in turn, as they share the connection
	for _, tc := range cases {
		t.Run(tc.name+" over the websocket", func(t *testing.T) {
			given, before := fmt.Sprintf("%#v", *tc.req), venue.requestCount()
			name, _, _ := strings.Cut(tc.sent, " ")
			venue.answerNext(name, `{"result":`+result+`}`)
			_, err := websocketMethod(ex.WebsocketAPI(), t.Context(), tc.req)
			assert.NoError(t, err, "the method should not error over the websocket")
			assert.Equal(t, []string{tc.sent}, venue.sentSince(before), "the method should send every parameter given over the websocket")
			assert.Equal(t, given, fmt.Sprintf("%#v", *tc.req), "the method should leave the request as it was given over the websocket")
		})
	}
}

// testReplyFields checks that each member of a T's JSON decodes into the field given and no other. The members are those
// Deribit's examples, which the endpoint tests compare whole, leave out or give the same value as another member
func testReplyFields[T any](t *testing.T, members map[string]T) {
	t.Helper()
	for member, exp := range members {
		key, _, _ := strings.Cut(member, ":")
		t.Run(reflect.TypeFor[T]().Name()+" "+strings.Trim(key, `"`), func(t *testing.T) {
			t.Parallel()
			var result T
			require.NoError(t, json.Unmarshal([]byte("{"+member+"}"), &result), "Unmarshal must not error")
			assert.Equal(t, exp, result, "Unmarshal should set the member's field alone")
		})
	}
}

// withoutResult gives testSentRequests a method, called through a C, that returns only an error
func withoutResult[C, T any](method func(C, context.Context, *T) error) func(C, context.Context, *T) (any, error) {
	return func(c C, ctx context.Context, arg *T) (any, error) { return nil, method(c, ctx, arg) }
}

// newUnknownOrderExchange returns ex, through which a case naming an order Deribit does not know sends its requests: e,
// which reaches Deribit in the live build, or in the mock build a stand-in answering each REST request with answer's
// reply for its method. sent lists the method and params of each request the stand-in received, in order, and nothing
// in the live build
func newUnknownOrderExchange(t *testing.T, answer func(method string) string) (ex *Exchange, sent func() []string) {
	t.Helper()
	if !mockTests {
		return e, func() []string { return nil }
	}
	return newRequestListingExchange(t, func(method string, _ json.RawMessage) string { return answer(method) })
}

// requireOrderNotFound fails a case naming an order no order of the account's has, by ID or label, unless Deribit
// refused it with order_not_found, the code the complete error code table in its documentation gives for such an order;
// the code has not been checked against Deribit itself
func requireOrderNotFound(t *testing.T, err error, method string) {
	t.Helper()
	var apiErr *APIError
	require.ErrorAsf(t, err, &apiErr, "%s must return Deribit's refusal", method)
	require.Equalf(t, int64(errorCodeOrderNotFound), apiErr.Code, "%s must refuse the order it names as not found: %s", method, apiErr)
}

// invalidParamsData is the data of Deribit's invalid params error, which names the parameter at fault
type invalidParamsData struct {
	Param string `json:"param"`
}

// testTickerList is a list result already holding a ticker, so a reply that empties it or leaves it can be told apart
func testTickerList() *[]TickerResponse {
	return &[]TickerResponse{{InstrumentName: "BTC-PERPETUAL"}}
}

// testTicker is an object result already holding a ticker, so a reply that clears it or leaves it can be told apart
func testTicker() **TickerResponse {
	ticker := &TickerResponse{InstrumentName: "BTC-PERPETUAL"}
	return &ticker
}

// tickerListPointer is a named pointer type to a list
type tickerListPointer *[]TickerResponse

// testByte is a defined byte kind, whose slices a null result does not count as a list, as for a byte slice
type testByte uint8

// resultShapeCases are replies with a missing, null, empty or zero result, each sent for a result of a kind, already
// holding a value where that tells a decoded result apart, or none, with the value the result holds afterwards and the
// error a sender returns
var resultShapeCases = []struct {
	name   string
	reply  string
	result func() any
	exp    any
	err    error
}{
	{name: "null object", reply: `{"jsonrpc":"2.0","result":null}`, result: func() any { return new(*TickerResponse) }, exp: (*TickerResponse)(nil), err: common.ErrNoResponse},
	{name: "null object already held", reply: `{"jsonrpc":"2.0","result":null}`, result: func() any { return testTicker() }, exp: *testTicker(), err: common.ErrNoResponse},
	{name: "null object between spaces", reply: `{"jsonrpc":"2.0","result" : null }`, result: func() any { return testTicker() }, exp: *testTicker(), err: common.ErrNoResponse},
	{name: "missing object", reply: `{"jsonrpc":"2.0"}`, result: func() any { return testTicker() }, exp: *testTicker(), err: common.ErrNoResponse},
	{name: "empty object", reply: `{"jsonrpc":"2.0","result":{}}`, result: func() any { return new(*TickerResponse) }, exp: &TickerResponse{}},
	{name: "null value", reply: `{"jsonrpc":"2.0","result":null}`, result: func() any { return new("kept") }, exp: "kept", err: common.ErrNoResponse},
	{name: "null raw JSON value", reply: `{"jsonrpc":"2.0","result":null}`, result: func() any { return new(json.RawMessage(`"kept"`)) }, exp: json.RawMessage(`"kept"`), err: common.ErrNoResponse},
	{name: "null list", reply: `{"jsonrpc":"2.0","result":null}`, result: func() any { return new([]TickerResponse) }, exp: []TickerResponse(nil)},
	{name: "null list already held", reply: `{"jsonrpc":"2.0","result":null}`, result: func() any { return testTickerList() }, exp: *testTickerList()},
	{name: "missing list", reply: `{"jsonrpc":"2.0"}`, result: func() any { return testTickerList() }, exp: *testTickerList(), err: common.ErrNoResponse},
	{name: "null named list", reply: `{"jsonrpc":"2.0","result":null}`, result: func() any { return &positionMoveTrades{{InstrumentName: "BTC-PERPETUAL"}} }, exp: positionMoveTrades{{InstrumentName: "BTC-PERPETUAL"}}},
	{name: "null list behind a named pointer type", reply: `{"jsonrpc":"2.0","result":null}`, result: func() any { return tickerListPointer(testTickerList()) }, exp: *testTickerList()},
	{name: "null array", reply: `{"jsonrpc":"2.0","result":null}`, result: func() any { return &[1]TickerResponse{{InstrumentName: "BTC-PERPETUAL"}} }, exp: [1]TickerResponse{{InstrumentName: "BTC-PERPETUAL"}}, err: common.ErrNoResponse},
	{name: "empty list", reply: `{"jsonrpc":"2.0","result":[]}`, result: func() any { return testTickerList() }, exp: []TickerResponse{}},
	{name: "false", reply: `{"jsonrpc":"2.0","result":false}`, result: func() any { return new(true) }, exp: false},
	{name: "empty string", reply: `{"jsonrpc":"2.0","result":""}`, result: func() any { return new("kept") }, exp: ""},
	{name: "zero", reply: `{"jsonrpc":"2.0","result":0}`, result: func() any { return new(1.5) }, exp: 0.0},
	{name: "null without a result wanted", reply: `{"jsonrpc":"2.0","result":null}`},
	{name: "missing without a result wanted", reply: `{"jsonrpc":"2.0"}`},
	{name: "object without a result wanted", reply: `{"jsonrpc":"2.0","result":{"instrument_name":"BTC-PERPETUAL"}}`},
}

// testResultShapes checks that send, a sender called with each resultShapeCases reply and a new result of the case's
// kind, leaves the result and returns the error the case expects
func testResultShapes(t *testing.T, sender string, parallel bool, send func(t *testing.T, reply string, result any) error) {
	t.Helper()
	for _, tc := range resultShapeCases {
		t.Run(tc.name, func(t *testing.T) {
			if parallel {
				t.Parallel()
			}
			var result any
			if tc.result != nil {
				result = tc.result()
			}
			err := send(t, tc.reply, result)
			if tc.err != nil {
				assert.ErrorIsf(t, err, tc.err, "%s should return %v for a %s result", sender, tc.err, tc.name)
			} else {
				assert.NoErrorf(t, err, "%s should not error for a %s result", sender, tc.name)
			}
			if result != nil {
				assert.Equalf(t, tc.exp, reflect.ValueOf(result).Elem().Interface(), "%s should leave the expected result for a %s result", sender, tc.name)
			}
		})
	}
}

func TestJSONRPCReplyUnmarshalJSON(t *testing.T) {
	t.Parallel()
	var result map[string]string
	reply := jsonRPCReply{result: &result}
	require.NoError(t, json.Unmarshal([]byte(`{"jsonrpc":"2.0","id":7,"result":{"currency":"BTC"},"testnet":true}`), &reply), "Unmarshal must not error for a result")
	assert.Equal(t, JSONRPCResponse{JSONRPC: "2.0", ID: 7, Result: json.RawMessage(`{"currency":"BTC"}`), Testnet: true}, reply.JSONRPCResponse, "Unmarshal should decode the envelope")
	assert.Equal(t, map[string]string{"currency": "BTC"}, result, "Unmarshal should decode the result into the caller's result")

	t.Run("an envelope it cannot decode beside a result", func(t *testing.T) {
		t.Parallel()
		assert.Error(t, json.Unmarshal([]byte(`{"jsonrpc":"2.0","id":"seven","result":{"currency":"BTC"}}`), new(jsonRPCReply)), "Unmarshal should reject an envelope it cannot decode, though it holds a result")
	})

	result = nil
	reply = jsonRPCReply{result: &result}
	require.NoError(t, json.Unmarshal([]byte(retryReply), &reply), "Unmarshal must not error for an error object")
	assert.Equal(t, &APIError{Code: 10040, Message: "retry"}, reply.Error, "Unmarshal should decode the error object")
	assert.Nil(t, result, "Unmarshal should leave the result of a reply holding an error object")

	for _, tc := range []struct {
		name      string
		data      string
		private   bool
		exp       map[string]string
		challenge bool
	}{
		{name: "private method's result", data: `{"result":{"currency":"BTC"}}`, private: true, exp: map[string]string{"currency": "BTC"}},
		{name: "private method's security key challenge", data: `{"result":` + testSecurityKeyChallengeResult + `}`, private: true, challenge: true},
		{name: "public method's result holding the challenge's field", data: `{"result":{"security_key_authorization_required":"true"}}`, exp: map[string]string{"security_key_authorization_required": "true"}},
		{name: "null result", data: `{"result":null}`},
		{name: "private method's null result", data: `{"result":null}`, private: true},
		{name: "missing result", data: `{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var decoded map[string]string
			reply := jsonRPCReply{result: &decoded, private: tc.private}
			require.NoErrorf(t, json.Unmarshal([]byte(tc.data), &reply), "Unmarshal must not error for a %s", tc.name)
			assert.Equalf(t, tc.exp, decoded, "Unmarshal should decode a %s into the caller's result", tc.name)
			if tc.challenge {
				assert.Equalf(t, testSecurityKeyChallengeError(), reply.challenge, "Unmarshal should decode a %s", tc.name)
			} else {
				assert.Nilf(t, reply.challenge, "Unmarshal should not decode a %s as a challenge", tc.name)
			}
		})
	}

	for _, tc := range []struct {
		name string
		data string
		exp  map[string]string
		err  bool
	}{
		{name: "result beside an error object", data: `{"error":{"code":13001,"message":"refused"},"result":{"currency":"BTC"}}`, exp: map[string]string{"currency": "BTC"}},
		{name: "result that does not decode beside an error object", data: `{"result":"BTC","error":{"code":13001,"message":"refused"}}`, err: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var decoded map[string]string
			reply := jsonRPCReply{result: &decoded}
			err := json.Unmarshal([]byte(tc.data), &reply)
			if tc.err {
				assert.Errorf(t, err, "Unmarshal should error for a %s", tc.name)
			} else {
				assert.NoErrorf(t, err, "Unmarshal should not error for a %s", tc.name)
			}
			assert.Equalf(t, &APIError{Code: 13001, Message: "refused"}, reply.Error, "Unmarshal should decode the error object for a %s", tc.name)
			assert.Equalf(t, tc.exp, decoded, "Unmarshal should leave the expected result for a %s", tc.name)
		})
	}

	list := testTickerList()
	require.NoError(t, json.Unmarshal([]byte(`{"result":null}`), &jsonRPCReply{result: list}), "Unmarshal must not error for a null list")
	assert.Equal(t, *testTickerList(), *list, "Unmarshal should leave a list as it was for a null result")
	list = testTickerList()
	require.NoError(t, json.Unmarshal([]byte(`{"result":null}`), &jsonRPCReply{result: list, private: true}), "Unmarshal must not error for a private method's null list")
	assert.Equal(t, *testTickerList(), *list, "Unmarshal should leave a private method's list as it was for a null result")

	assert.NoError(t, json.Unmarshal([]byte(`{"result":{"currency":"BTC"}}`), new(jsonRPCReply)), "Unmarshal should discard a result without a destination")
	assert.NoError(t, json.Unmarshal([]byte(`{"result":{"currency":"BTC"}}`), &jsonRPCReply{private: true}), "Unmarshal should discard a private method's result without a destination")
	assert.Error(t, json.Unmarshal([]byte(`{"result":"BTC"}`), &jsonRPCReply{result: &result}), "Unmarshal should error for a result that does not match its destination")
	assert.Error(t, new(jsonRPCReply).UnmarshalJSON([]byte(`[`)), "UnmarshalJSON should error for a reply that is not an envelope")
}

func TestJSONRPCReplyMissingResult(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		payload string
		result  any
		missing bool
	}{
		{name: "missing object", result: new(*TickerResponse), missing: true},
		{name: "missing list", result: new([]TickerResponse), missing: true},
		{name: "missing without a destination", missing: true},
		{name: "null object", payload: "null", result: new(*TickerResponse), missing: true},
		{name: "null value", payload: "null", result: new(float64), missing: true},
		{name: "null list", payload: "null", result: new([]TickerResponse)},
		{name: "null named list", payload: "null", result: new(positionMoveTrades)},
		{name: "null list held by value", payload: "null", result: []TickerResponse{}, missing: true},
		{name: "null list behind a second pointer", payload: "null", result: new(*[]TickerResponse), missing: true},
		{name: "null raw JSON value", payload: "null", result: new(json.RawMessage), missing: true},
		{name: "null bytes", payload: "null", result: new([]byte), missing: true},
		{name: "null slice of a defined byte kind", payload: "null", result: new([]testByte), missing: true},
		{name: "null list behind a nil pointer", payload: "null", result: (*[]TickerResponse)(nil), missing: true},
		{name: "null list behind a named pointer type", payload: "null", result: tickerListPointer(new([]TickerResponse))},
		{name: "null array", payload: "null", result: new([1]TickerResponse), missing: true},
		{name: "null without a destination", payload: "null", missing: true},
		{name: "empty object", payload: "{}", result: new(*TickerResponse)},
		{name: "empty list", payload: "[]", result: new([]TickerResponse)},
		{name: "string holding null", payload: `"null"`, result: new(string)},
		{name: "empty string", payload: `""`, result: new(string)},
		{name: "false", payload: "false", result: new(bool)},
		{name: "zero", payload: "0", result: new(float64)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reply := jsonRPCReply{Result: json.RawMessage(tc.payload), result: tc.result}
			assert.Equalf(t, tc.missing, reply.missingResult(), "missingResult should report whether a %s result is missing", tc.name)
		})
	}
}

func TestJSONRPCReplyResultError(t *testing.T) {
	t.Parallel()
	challenge := testSecurityKeyChallengeError()
	for _, tc := range []struct {
		name      string
		payload   string
		result    any
		challenge *SecurityKeyChallengeError
		err       error
	}{
		{name: "result", payload: `{"currency":"BTC"}`, result: new(map[string]string)},
		{name: "missing result", result: new(*TickerResponse), err: common.ErrNoResponse},
		{name: "null result", payload: "null", result: new(*TickerResponse), err: common.ErrNoResponse},
		{name: "null list", payload: "null", result: new([]TickerResponse)},
		{name: "missing result without a destination"},
		{name: "null result without a destination", payload: "null"},
		{name: "security key challenge sent in place of the result", payload: testSecurityKeyChallengeResult, result: new(*TickerResponse), challenge: challenge, err: challenge},
		{name: "security key challenge beside a missing result", result: new(*TickerResponse), challenge: challenge, err: challenge},
		{name: "security key challenge beside a null result", payload: "null", result: new(*TickerResponse), challenge: challenge, err: challenge},
		{name: "security key challenge without a destination", payload: testSecurityKeyChallengeResult, challenge: challenge, err: challenge},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			reply := jsonRPCReply{Result: json.RawMessage(tc.payload), result: tc.result, challenge: tc.challenge}
			assert.ErrorIsf(t, reply.resultError(), tc.err, "resultError should return the expected error for a %s", tc.name)
		})
	}
}

func TestSendHTTPRequest(t *testing.T) {
	t.Parallel()
	t.Run("Deribit's time", func(t *testing.T) {
		t.Parallel()
		var result types.Time
		require.NoError(t, e.SendHTTPRequest(t.Context(), nonMatchingEPL, "public/get_time", nil, &result), "SendHTTPRequest must not error")
		assert.False(t, result.Time().IsZero(), "SendHTTPRequest should decode Deribit's time")
	})

	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method, "SendHTTPRequest should send a POST request")
		assert.Equal(t, "/api/v2/public/get_time", r.URL.Path, "SendHTTPRequest should request the method's path")
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"), "SendHTTPRequest should send a JSON body")
		assert.Empty(t, r.Header.Get("Authorization"), "SendHTTPRequest should not sign the request")
		body, err := io.ReadAll(r.Body)
		if assert.NoError(t, err, "Reading the request body should not error") {
			assert.JSONEq(t, `{"jsonrpc":"2.0","method":"public/get_time","params":{"key":"value"}}`, string(body), "SendHTTPRequest should send the JSON-RPC request without an ID")
		}
		_, err = w.Write([]byte(`{"jsonrpc":"2.0","result":1792105300181,"testnet":false}`))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	var result types.Time
	require.NoError(t, ex.SendHTTPRequest(t.Context(), nonMatchingEPL, "public/get_time", map[string]string{"key": "value"}, &result), "SendHTTPRequest must not error")
	assert.Equal(t, time.UnixMilli(1792105300181), result.Time(), "SendHTTPRequest should decode the result")

	// The cases run serially and decode into the result the request above filled, so a request that keeps it after an
	// error fails
	for _, tc := range []struct {
		name   string
		status int
	}{
		{name: "error status", status: http.StatusBadRequest},
		{name: "success status", status: http.StatusOK},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, err := w.Write([]byte(`{"jsonrpc":"2.0","error":{"code":-32602,"data":{"reason":"invalid index","param":"index_name"},"message":"Invalid params"},"testnet":false}`))
				assert.NoError(t, err, "Writing the response should not error")
			}))
			err := server.SendHTTPRequest(t.Context(), nonMatchingEPL, "public/get_index_price", nil, &result)
			var apiErr *APIError
			require.ErrorAsf(t, err, &apiErr, "SendHTTPRequest must return the error object sent with an %s", tc.name)
			exp := &APIError{Code: -32602, Message: "Invalid params", Data: json.RawMessage(`{"reason":"invalid index","param":"index_name"}`)}
			assert.Equalf(t, exp, apiErr, "SendHTTPRequest should decode the error object sent with an %s", tc.name)
			assert.NotErrorIsf(t, err, request.ErrAuthRequestFailed, "SendHTTPRequest should not report the error object sent with an %s as an authentication failure", tc.name)
		})
	}

	err := newUnavailableServerExchange(t).SendHTTPRequest(t.Context(), nonMatchingEPL, "public/get_time", nil, &result)
	assert.ErrorIs(t, err, request.ErrBadStatus, "SendHTTPRequest should return a request failure without an error object")
	assert.NotErrorIs(t, err, request.ErrAuthRequestFailed, "SendHTTPRequest should not report a request failure as an authentication failure")

	assert.Error(t, e.SendHTTPRequest(t.Context(), nonMatchingEPL, "public/get_time", make(chan int), &result), "SendHTTPRequest should error for params that cannot be marshalled")

	ex = new(Exchange)
	ex.SetDefaults()
	ex.API.Endpoints = ex.NewEndpoints()
	err = ex.SendHTTPRequest(t.Context(), nonMatchingEPL, "public/get_time", nil, &result)
	assert.ErrorIs(t, err, exchange.ErrEndpointPathNotFound, "SendHTTPRequest should error without an endpoint")

	t.Run("missing, null and empty results", func(t *testing.T) {
		t.Parallel()
		testResultShapes(t, "SendHTTPRequest", true, func(t *testing.T, reply string, result any) error {
			t.Helper()
			return newResponseServerExchange(t, reply).SendHTTPRequest(t.Context(), nonMatchingEPL, "public/ticker", nil, result)
		})
	})

	t.Run("security key authorisation ignored", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if assert.NoError(t, err, "Reading the request body should not error") {
				assert.JSONEq(t, `{"jsonrpc":"2.0","method":"public/get_time"}`, string(body), "SendHTTPRequest should not add the authorisation to a public method")
			}
			_, err = w.Write([]byte(`{"jsonrpc":"2.0","result":1792105300181}`))
			assert.NoError(t, err, "Writing the response should not error")
		}))
		ctx := WithSecurityKeyAuthorisation(t.Context(), testSecurityKeyChallenge, testSecurityKeyCode)
		var result int64
		require.NoError(t, ex.SendHTTPRequest(ctx, nonMatchingEPL, "public/get_time", nil, &result), "SendHTTPRequest must not error")
		assert.Equal(t, int64(1792105300181), result, "SendHTTPRequest should decode the result")
	})

	t.Run("each attempt within the ticker and order book limit and the non-matching engine limit", func(t *testing.T) {
		t.Parallel()
		tooManyRequests := func(w http.ResponseWriter) {
			w.WriteHeader(http.StatusTooManyRequests)
			_, err := w.Write([]byte(`{"jsonrpc":"2.0","error":{"code":10028,"message":"too_many_requests"}}`))
			assert.NoError(t, err, "Writing the response should not error")
		}
		retry := func(w http.ResponseWriter) {
			_, err := w.Write([]byte(retryReply))
			assert.NoError(t, err, "Writing the response should not error")
		}
		for _, tc := range []struct {
			name    string
			first   func(http.ResponseWriter)
			tokens  map[request.EndpointLimit]int
			noRetry bool
			sent    int32
			err     error
		}{
			{name: "first attempt over the ticker and order book limit", tokens: map[request.EndpointLimit]int{tickerOrderBookEPL: 0, nonMatchingEPL: -1}, err: request.ErrDelayNotAllowed},
			{name: "first attempt over the non-matching engine limit", tokens: map[request.EndpointLimit]int{tickerOrderBookEPL: -1, nonMatchingEPL: 0}, err: request.ErrDelayNotAllowed},
			{name: "only attempt over the ticker and order book limit", tokens: map[request.EndpointLimit]int{tickerOrderBookEPL: 0, nonMatchingEPL: -1}, noRetry: true, err: request.ErrDelayNotAllowed},
			{name: "only attempt over the non-matching engine limit", tokens: map[request.EndpointLimit]int{tickerOrderBookEPL: -1, nonMatchingEPL: 0}, noRetry: true, err: request.ErrDelayNotAllowed},
			{name: "only attempt within both limits", tokens: map[request.EndpointLimit]int{tickerOrderBookEPL: 1, nonMatchingEPL: 1}, noRetry: true, sent: 1},
			{name: "resent after too many requests over the ticker and order book limit", first: tooManyRequests, tokens: map[request.EndpointLimit]int{tickerOrderBookEPL: 1, nonMatchingEPL: -1}, sent: 1, err: request.ErrDelayNotAllowed},
			{name: "resent after too many requests over the non-matching engine limit", first: tooManyRequests, tokens: map[request.EndpointLimit]int{tickerOrderBookEPL: -1, nonMatchingEPL: 1}, sent: 1, err: request.ErrDelayNotAllowed},
			{name: "resent after too many requests within both limits", first: tooManyRequests, tokens: map[request.EndpointLimit]int{tickerOrderBookEPL: 2, nonMatchingEPL: 2}, sent: 2},
			{name: "retried over the ticker and order book limit", first: retry, tokens: map[request.EndpointLimit]int{tickerOrderBookEPL: 1, nonMatchingEPL: -1}, sent: 1, err: request.ErrDelayNotAllowed},
			{name: "retried over the non-matching engine limit", first: retry, tokens: map[request.EndpointLimit]int{tickerOrderBookEPL: -1, nonMatchingEPL: 1}, sent: 1, err: request.ErrDelayNotAllowed},
			{name: "retried within both limits", first: retry, tokens: map[request.EndpointLimit]int{tickerOrderBookEPL: 2, nonMatchingEPL: 2}, sent: 2},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var sent atomic.Int32
				ex, noDelay := newLimitedServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					if sent.Add(1) == 1 && tc.first != nil {
						tc.first(w)
						return
					}
					_, err := w.Write([]byte(`{"jsonrpc":"2.0","result":{"instrument_name":"BTC-PERPETUAL"}}`))
					assert.NoError(t, err, "Writing the response should not error")
				}), tc.tokens)
				ctx := noDelay
				if tc.noRetry {
					ctx = request.WithRetryNotAllowed(ctx)
				}
				var result TickerResponse
				err := ex.SendHTTPRequest(ctx, tickerOrderBookEPL, "public/ticker", &InstrumentNameRequest{InstrumentName: "BTC-PERPETUAL"}, &result)
				assert.ErrorIs(t, err, tc.err, "SendHTTPRequest should wait on both limits before each attempt of a ticker or order book request")
				assert.Equal(t, tc.sent, sent.Load(), "SendHTTPRequest should send each attempt only within both limits")
			})
		}

		// The ticker and order book limit is waited on last, just before each attempt is sent, so a request the
		// non-matching engine limit refuses leaves its capacity
		t.Run("non-matching engine limit first", func(t *testing.T) {
			t.Parallel()
			var sent atomic.Int32
			ex, noDelay := newLimitedServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				sent.Add(1)
				_, err := w.Write([]byte(`{"jsonrpc":"2.0","result":{"instrument_name":"BTC-PERPETUAL"}}`))
				assert.NoError(t, err, "Writing the response should not error")
			}), map[request.EndpointLimit]int{tickerOrderBookEPL: 1, nonMatchingEPL: 0})
			var result TickerResponse
			err := ex.SendHTTPRequest(noDelay, tickerOrderBookEPL, "public/ticker", &InstrumentNameRequest{InstrumentName: "BTC-PERPETUAL"}, &result)
			require.ErrorIs(t, err, request.ErrDelayNotAllowed, "SendHTTPRequest must refuse a request over the non-matching engine limit")
			ex.Requester.GetRateLimiterDefinitions()[nonMatchingEPL] = request.NewRateLimitWithWeight(0, 0, 1)
			err = ex.SendHTTPRequest(noDelay, tickerOrderBookEPL, "public/ticker", &InstrumentNameRequest{InstrumentName: "BTC-PERPETUAL"}, &result)
			require.NoError(t, err, "SendHTTPRequest must send the next request within both limits")
			assert.Equal(t, int32(1), sent.Load(), "SendHTTPRequest should send only the request both limits admit")
		})
	})
}

func TestSendAuthenticatedHTTPRequest(t *testing.T) {
	t.Parallel()
	t.Run("account summary", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		var result *AccountSummaryResponse
		require.NoError(t, e.SendAuthenticatedHTTPRequest(t.Context(), nonMatchingEPL, "private/get_account_summary", map[string]any{"currency": "BTC", "extended": true}, &result), "SendAuthenticatedHTTPRequest must not error")
		require.NotNil(t, result, "SendAuthenticatedHTTPRequest must decode the summary")
		assert.Equal(t, currency.BTC, result.Currency, "SendAuthenticatedHTTPRequest should decode the summary's currency")
	})

	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method, "SendAuthenticatedHTTPRequest should send a POST request")
		assert.Equal(t, "/api/v2/private/get_account_summary", r.URL.Path, "SendAuthenticatedHTTPRequest should request the method's path")
		body, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err, "Reading the request body should not error") {
			return
		}
		assert.JSONEq(t, `{"jsonrpc":"2.0","method":"private/get_account_summary","params":{"currency":"BTC"}}`, string(body), "SendAuthenticatedHTTPRequest should send the JSON-RPC request")
		assertHTTPSignature(t, r.Header.Get("Authorization"), r.URL.Path, body)
		_, err = w.Write([]byte(`{"jsonrpc":"2.0","result":{"currency":"BTC"},"testnet":false}`))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	var result map[string]string
	require.NoError(t, ex.SendAuthenticatedHTTPRequest(t.Context(), nonMatchingEPL, "private/get_account_summary", map[string]string{"currency": "BTC"}, &result), "SendAuthenticatedHTTPRequest must not error")
	assert.Equal(t, map[string]string{"currency": "BTC"}, result, "SendAuthenticatedHTTPRequest should decode the result")

	rejected := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, err := w.Write([]byte(`{"jsonrpc":"2.0","error":{"code":13004,"message":"invalid_credentials"}}`))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	err := rejected.SendAuthenticatedHTTPRequest(t.Context(), nonMatchingEPL, "private/get_account_summary", nil, &result)
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr, "SendAuthenticatedHTTPRequest must return the error object Deribit sends")
	assert.Equal(t, int64(13004), apiErr.Code, "SendAuthenticatedHTTPRequest should decode the error object")
	assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "SendAuthenticatedHTTPRequest should report the error object as an authentication failure")

	err = newUnavailableServerExchange(t).SendAuthenticatedHTTPRequest(t.Context(), nonMatchingEPL, "private/get_account_summary", nil, &result)
	assert.ErrorIs(t, err, request.ErrBadStatus, "SendAuthenticatedHTTPRequest should return a request failure")
	assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "SendAuthenticatedHTTPRequest should report a request failure as an authentication failure")

	ex = newTestServerExchange(t, http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		assert.Fail(t, "SendAuthenticatedHTTPRequest should not send a request without credentials")
	}))
	ex.SkipAuthCheck = false
	ex.SetCredentials(&accounts.Credentials{})
	err = ex.SendAuthenticatedHTTPRequest(t.Context(), nonMatchingEPL, "private/get_account_summary", nil, &result)
	assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "SendAuthenticatedHTTPRequest should report missing credentials as an authentication failure")
	assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "SendAuthenticatedHTTPRequest should return the credentials error")

	t.Run("missing, null and empty results", func(t *testing.T) {
		t.Parallel()
		testResultShapes(t, "SendAuthenticatedHTTPRequest", true, func(t *testing.T, reply string, result any) error {
			t.Helper()
			return newResponseServerExchange(t, reply).SendAuthenticatedHTTPRequest(t.Context(), nonMatchingEPL, "private/get_position", nil, result)
		})
	})

	t.Run("result that does not decode", func(t *testing.T) {
		t.Parallel()
		var number int
		err := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":"BTC"}`).SendAuthenticatedHTTPRequest(t.Context(), nonMatchingEPL, "private/get_position", nil, &number)
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "SendAuthenticatedHTTPRequest should report a result it cannot decode as an authentication failure")
	})

	// The cases run serially and decode into the result the request above filled, so a request that keeps it after its
	// response times out fails
	for _, tc := range []struct {
		method string
		epl    request.EndpointLimit
		sent   int
	}{
		{method: "private/buy", epl: matchingEPL, sent: 1},
		{method: "private/close_position", epl: matchingEPL, sent: 1},
		{method: "private/withdraw", epl: nonMatchingEPL, sent: 1},
		{method: "private/submit_transfer_to_user", epl: nonMatchingEPL, sent: 1},
		{method: "private/get_account_summary", epl: nonMatchingEPL, sent: request.MaxRetryAttempts + 1},
	} {
		t.Run(tc.method, func(t *testing.T) {
			unanswered, transport := newTimeoutServerExchange(t)
			// Cancels a request that never times out or stops retrying, which is not the timeout it should return
			ctx, cancel := context.WithCancel(t.Context())
			defer time.AfterFunc(time.Minute, cancel).Stop()
			err := unanswered.SendAuthenticatedHTTPRequest(ctx, tc.epl, tc.method, nil, &result)
			assert.ErrorIsf(t, err, context.DeadlineExceeded, "SendAuthenticatedHTTPRequest should return the timeout of %s", tc.method)
			assert.Equalf(t, tc.sent, int(transport.sent.Load()), "SendAuthenticatedHTTPRequest should make %d attempts at %s when its response times out", tc.sent, tc.method)
		})
	}
	var attempts atomic.Int32
	retried := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		body := `{"jsonrpc":"2.0","result":{"currency":"BTC"}}`
		if attempts.Add(1) == 1 {
			body = retryReply
		}
		_, err := w.Write([]byte(body))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	require.NoError(t, retried.SendAuthenticatedHTTPRequest(t.Context(), matchingEPL, "private/buy", nil, &result), "SendAuthenticatedHTTPRequest must succeed once Deribit stops asking for a retry")
	assert.Equal(t, int32(2), attempts.Load(), "SendAuthenticatedHTTPRequest should send a matching engine request again when Deribit asks for a retry")
	attempts.Store(0)
	err = retried.SendAuthenticatedHTTPRequest(request.WithRetryNotAllowed(t.Context()), matchingEPL, "private/buy", nil, &result)
	require.ErrorAs(t, err, &apiErr, "SendAuthenticatedHTTPRequest must return Deribit's retry error when the context allows no retries")
	assert.Equal(t, int64(errorCodeRetry), apiErr.Code, "SendAuthenticatedHTTPRequest should return the retry error code")
	assert.Equal(t, int32(1), attempts.Load(), "SendAuthenticatedHTTPRequest should send the request once when the context allows no retries")

	// Taking a nonce holds the requester's timed lock, so a request taking a second one would wait for the first one's lock
	// to run out; TestHTTPRequestItem pins NonceEnabled, which tells the requester not to take the lock again
	var noncesMtx sync.Mutex
	var nonces []string
	nonced := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		fields, _ := strings.CutPrefix(r.Header.Get("Authorization"), "deri-hmac-sha256 ")
		for field := range strings.SplitSeq(fields, ",") {
			if requestNonce, ok := strings.CutPrefix(field, "nonce="); ok {
				noncesMtx.Lock()
				nonces = append(nonces, requestNonce)
				noncesMtx.Unlock()
			}
		}
		_, err := w.Write([]byte(`{"jsonrpc":"2.0","result":{"currency":"BTC"}}`))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	for range 3 {
		require.NoError(t, nonced.SendAuthenticatedHTTPRequest(t.Context(), nonMatchingEPL, "private/get_account_summary", nil, &result), "SendAuthenticatedHTTPRequest must not error")
	}
	require.Len(t, nonces, 3, "SendAuthenticatedHTTPRequest must send each request once")
	// Two nonces taken from the requester directly give the constant step its counter advances by for each nonce
	first := nonced.Requester.GetNonce(nonce.UnixNano)
	step := int64(nonced.Requester.GetNonce(nonce.UnixNano) - first)
	previous, err := strconv.ParseInt(nonces[0], 10, 64)
	require.NoError(t, err, "the first request's nonce must be a number")
	for i := 1; i < len(nonces); i++ {
		next, err := strconv.ParseInt(nonces[i], 10, 64)
		require.NoErrorf(t, err, "request %d's nonce must be a number", i+1)
		assert.Equalf(t, previous+step, next, "SendAuthenticatedHTTPRequest should take one nonce for request %d", i+1)
		previous = next
	}

	t.Run("security key challenge", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			if !assert.NoError(t, err, "Reading the request body should not error") {
				return
			}
			var req websocketVenueRequest
			if !assert.NoError(t, json.Unmarshal(body, &req), "Unmarshal should not error for the request body") {
				return
			}
			result := testSecurityKeyChallengeResult
			if string(req.Params) != `{"currency":"BTC"}` {
				assert.JSONEq(t, `{"currency":"BTC","authorization_data":"`+testSecurityKeyCode+`","challenge":"`+testSecurityKeyChallenge+`"}`, string(req.Params), "SendAuthenticatedHTTPRequest should add the authorisation to the params")
				assertHTTPSignature(t, r.Header.Get("Authorization"), r.URL.Path, body)
				result = `{"currency":"BTC"}`
			}
			_, err = w.Write([]byte(`{"jsonrpc":"2.0","result":` + result + `}`))
			assert.NoError(t, err, "Writing the response should not error")
		}))
		var result map[string]string
		err := ex.SendAuthenticatedHTTPRequest(t.Context(), nonMatchingEPL, "private/list_api_keys", map[string]string{"currency": "BTC"}, &result)
		var challenge *SecurityKeyChallengeError
		require.ErrorAs(t, err, &challenge, "SendAuthenticatedHTTPRequest must return the security key challenge")
		assert.Equal(t, testSecurityKeyChallengeError(), challenge, "SendAuthenticatedHTTPRequest should decode the challenge")
		assert.Nil(t, result, "SendAuthenticatedHTTPRequest should not decode the challenge as the result")

		ctx := WithSecurityKeyAuthorisation(t.Context(), challenge.Challenge, testSecurityKeyCode)
		require.NoError(t, ex.SendAuthenticatedHTTPRequest(ctx, nonMatchingEPL, "private/list_api_keys", map[string]string{"currency": "BTC"}, &result), "SendAuthenticatedHTTPRequest must not error once the challenge is confirmed")
		assert.Equal(t, map[string]string{"currency": "BTC"}, result, "SendAuthenticatedHTTPRequest should decode the confirmed request's result")

		err = ex.SendAuthenticatedHTTPRequest(ctx, nonMatchingEPL, "private/list_api_keys", []string{"BTC"}, &result)
		assert.ErrorIs(t, err, errSecurityKeyParams, "SendAuthenticatedHTTPRequest should reject params that cannot carry the authorisation")

		err = ex.SendAuthenticatedHTTPRequest(t.Context(), nonMatchingEPL, "private/list_api_keys", map[string]string{"currency": "BTC"}, nil)
		assert.ErrorAs(t, err, &challenge, "SendAuthenticatedHTTPRequest should return the security key challenge without a result wanted")
	})
}

func TestResendable(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		method string
		exp    bool
	}{
		{method: "public/get_time", exp: true},
		{method: "public/auth", exp: true},
		{method: "private/get_account_summary", exp: true},
		{method: "private/list_api_keys", exp: true},
		{method: "private/simulate_portfolio", exp: true},
		{method: "private/buy"},
		{method: "private/cancel_all"},
		{method: "private/withdraw"},
		{method: "private/submit_transfer_to_subaccount"},
		{method: "private/verify_block_trade"},
		{method: "private/getaway"},
		{method: "get_time", exp: true},
	} {
		t.Run(tc.method, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, resendable(tc.method), "resendable should report whether %s may be sent again", tc.method)
		})
	}
}

func TestHTTPRequestItem(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	for _, tc := range []struct {
		name  string
		path  string
		body  string
		creds *accounts.Credentials
	}{
		{name: "an unsigned request", path: "/api/v2/public/get_time", body: `{"jsonrpc":"2.0","method":"public/get_time"}`},
		{name: "a signed request", path: "/api/v2/private/get_account_summary", body: `{"jsonrpc":"2.0","method":"private/get_account_summary","params":{"currency":"BTC"}}`, creds: &accounts.Credentials{Key: testClientID, Secret: testClientSecret}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var result map[string]string
			item, err := ex.httpRequestItem(apiURL, tc.path, []byte(tc.body), &result, tc.creds)
			require.NoErrorf(t, err, "httpRequestItem must not error for %s", tc.name)
			if tc.creds != nil {
				assertHTTPSignature(t, item.Headers["Authorization"], tc.path, []byte(tc.body))
				delete(item.Headers, "Authorization")
			}
			exp := &request.Item{
				Method:                 http.MethodPost,
				Path:                   apiURL + tc.path,
				Headers:                map[string]string{"Content-Type": "application/json"},
				Body:                   bytes.NewReader([]byte(tc.body)),
				Result:                 &result,
				NonceEnabled:           tc.creds != nil,
				Verbose:                ex.Verbose,
				HTTPDebugging:          ex.HTTPDebugging,
				HTTPRecording:          ex.HTTPRecording,
				HTTPMockDataSliceLimit: ex.HTTPMockDataSliceLimit,
			}
			assert.Equalf(t, exp, item, "httpRequestItem should build %s", tc.name)
		})
	}

	type settings struct {
		verbose, debugging, recording bool
		sliceLimit                    int
	}
	for name, exp := range map[string]settings{
		"verbose alone":                  {verbose: true},
		"HTTP debugging alone":           {debugging: true},
		"HTTP recording alone":           {recording: true},
		"a limit on recorded data alone": {sliceLimit: 5},
		"every setting":                  {verbose: true, debugging: true, recording: true, sliceLimit: 5},
	} {
		for kind, creds := range map[string]*accounts.Credentials{"an unsigned request": nil, "a signed request": {Key: testClientID, Secret: testClientSecret}} {
			t.Run(kind+" with "+name, func(t *testing.T) {
				t.Parallel()
				ex := newTestExchange(t)
				ex.Verbose, ex.HTTPDebugging, ex.HTTPRecording, ex.HTTPMockDataSliceLimit = exp.verbose, exp.debugging, exp.recording, exp.sliceLimit
				item, err := ex.httpRequestItem(apiURL, "/api/v2/public/get_time", []byte(`{}`), nil, creds)
				require.NoErrorf(t, err, "httpRequestItem must not error for %s with %s", kind, name)
				assert.Equalf(t, exp, settings{item.Verbose, item.HTTPDebugging, item.HTTPRecording, item.HTTPMockDataSliceLimit}, "httpRequestItem should give %s the exchange's settings with %s", kind, name)
			})
		}
	}
}

func TestSendHTTPQueryRequest(t *testing.T) {
	t.Parallel()
	t.Run("chart data", func(t *testing.T) {
		t.Parallel()
		var result *TradingViewChartDataResponse
		err := e.sendHTTPQueryRequest(t.Context(), "public/get_tradingview_chart_data", map[string][]string{
			"instrument_name": {"BTC-PERPETUAL"},
			"start_timestamp": {"1792022400000"},
			"end_timestamp":   {"1792036800000"},
			"resolution":      {"60"},
		}, &result)
		require.NoError(t, err, "sendHTTPQueryRequest must not error")
		require.NotNil(t, result, "sendHTTPQueryRequest must decode the chart data")
		assert.NotEmpty(t, result.Ticks, "sendHTTPQueryRequest should decode the chart's candles")
	})

	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method, "sendHTTPQueryRequest should send a GET request")
		assert.Equal(t, "/api/v2/public/get_index_price", r.URL.Path, "sendHTTPQueryRequest should request the method's path")
		assert.Equal(t, "index_name=btc_usd", r.URL.RawQuery, "sendHTTPQueryRequest should send the params in the query string")
		assert.Empty(t, r.Header.Get("Authorization"), "sendHTTPQueryRequest should not sign the request")
		_, err := w.Write([]byte(`{"jsonrpc":"2.0","result":{"index_price":82285.99,"estimated_delivery_price":82285.99}}`))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	var result *IndexPriceResponse
	require.NoError(t, ex.sendHTTPQueryRequest(t.Context(), "public/get_index_price", map[string][]string{"index_name": {marketDataIndexName}}, &result), "sendHTTPQueryRequest must not error")
	assert.Equal(t, &IndexPriceResponse{IndexPrice: 82285.99, EstimatedDeliveryPrice: 82285.99}, result, "sendHTTPQueryRequest should decode the result")

	ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, err := w.Write([]byte(`{"jsonrpc":"2.0","error":{"code":-32602,"data":{"reason":"unsupported resolution","param":"resolution"},"message":"Invalid params"}}`))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	err := ex.sendHTTPQueryRequest(t.Context(), "public/get_tradingview_chart_data", nil, &result)
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr, "sendHTTPQueryRequest must return the error object sent with an error status")
	assert.Equal(t, &APIError{Code: -32602, Message: "Invalid params", Data: json.RawMessage(`{"reason":"unsupported resolution","param":"resolution"}`)}, apiErr, "sendHTTPQueryRequest should decode the error object")

	var attempts atomic.Int32
	ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		body := `{"jsonrpc":"2.0","result":{"index_price":1}}`
		if attempts.Add(1) == 1 {
			body = retryReply
		}
		_, err := w.Write([]byte(body))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	require.NoError(t, ex.sendHTTPQueryRequest(t.Context(), "public/get_index_price", nil, &result), "sendHTTPQueryRequest must succeed once Deribit stops asking for a retry")
	assert.Equal(t, int32(2), attempts.Load(), "sendHTTPQueryRequest should send the request again when Deribit asks for a retry")
	attempts.Store(0)
	err = ex.sendHTTPQueryRequest(request.WithRetryNotAllowed(t.Context()), "public/get_index_price", nil, &result)
	require.ErrorAs(t, err, &apiErr, "sendHTTPQueryRequest must return Deribit's retry error when the context allows no retries")
	assert.Equal(t, int64(errorCodeRetry), apiErr.Code, "sendHTTPQueryRequest should return the retry error code")
	assert.Equal(t, int32(1), attempts.Load(), "sendHTTPQueryRequest should send the request once when the context allows no retries")

	err = newUnavailableServerExchange(t).sendHTTPQueryRequest(t.Context(), "public/get_index_price", nil, &result)
	assert.ErrorIs(t, err, request.ErrBadStatus, "sendHTTPQueryRequest should return a request failure without an error object")

	t.Run("a non-matching engine request", func(t *testing.T) {
		t.Parallel()
		ex, noDelay := newRateLimitedServerExchange(t, `{"jsonrpc":"2.0","result":{}}`)
		var result *IndexPriceResponse
		assert.NoError(t, ex.sendHTTPQueryRequest(noDelay, "public/get_index_price", nil, &result), "sendHTTPQueryRequest should wait on the non-matching engine limit alone")
	})

	t.Run("no endpoint", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		ex.API.Endpoints = ex.NewEndpoints()
		var result *IndexPriceResponse
		err := ex.sendHTTPQueryRequest(t.Context(), "public/get_index_price", nil, &result)
		assert.ErrorIs(t, err, exchange.ErrEndpointPathNotFound, "sendHTTPQueryRequest should error without an endpoint")
	})

	t.Run("missing, null and empty results", func(t *testing.T) {
		t.Parallel()
		testResultShapes(t, "sendHTTPQueryRequest", true, func(t *testing.T, reply string, result any) error {
			t.Helper()
			return newResponseServerExchange(t, reply).sendHTTPQueryRequest(t.Context(), "public/ticker", nil, result)
		})
	})

	t.Run("result holding the security key challenge's fields", func(t *testing.T) {
		t.Parallel()
		var fields map[string]any
		err := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":`+testSecurityKeyChallengeResult+`}`).sendHTTPQueryRequest(t.Context(), "public/ticker", nil, &fields)
		require.NoError(t, err, "sendHTTPQueryRequest must not error for a result holding the challenge's fields")
		assert.Equal(t, true, fields["security_key_authorization_required"], "sendHTTPQueryRequest should decode a result holding the challenge's fields as its result")
	})
}

// assertHTTPSignature checks an Authorization header signs the request's timestamp, nonce, path and body with the test
// secret
func assertHTTPSignature(t *testing.T, authorisation, path string, body []byte) {
	t.Helper()
	fields, ok := strings.CutPrefix(authorisation, "deri-hmac-sha256 ")
	if !assert.True(t, ok, "the Authorization header should use the deri-hmac-sha256 scheme") {
		return
	}
	values := map[string]string{}
	for field := range strings.SplitSeq(fields, ",") {
		key, value, found := strings.Cut(field, "=")
		if assert.Truef(t, found, "the Authorization header field %q should hold a value", field) {
			values[key] = value
		}
	}
	assert.Equal(t, testClientID, values["id"], "the Authorization header should name the client ID")
	payload := values["ts"] + "\n" + values["nonce"] + "\n" + http.MethodPost + "\n" + path + "\n" + string(body) + "\n"
	signature, err := crypto.GetHMAC(crypto.HashSHA256, []byte(payload), []byte(testClientSecret))
	if assert.NoError(t, err, "GetHMAC should not error") {
		assert.Equal(t, hex.EncodeToString(signature), values["sig"], "the Authorization header should sign the request")
	}
}

func TestSignHTTPRequest(t *testing.T) {
	t.Parallel()
	body := []byte(`{"jsonrpc":"2.0","method":"private/get_account_summary","params":{"currency":"BTC"}}`)
	// The signature was computed independently with Python's hmac module from Deribit's documented formula
	authorisation, err := signHTTPRequest(&accounts.Credentials{Key: testClientID, Secret: testClientSecret}, "/api/v2/private/get_account_summary", body, time.UnixMilli(1700000000000), "abc123")
	require.NoError(t, err, "signHTTPRequest must not error")
	assert.Equal(t, "deri-hmac-sha256 id=mock-client-id,ts=1700000000000,sig=a9b8827fcb95caa4b15a44e43316fc9decef156cd13a8dbb71872b98454076f2,nonce=abc123", authorisation, "signHTTPRequest should sign the timestamp, nonce, method, path and body")
}

func TestSendRequest(t *testing.T) {
	t.Parallel()
	var authorised, unauthorised atomic.Int32
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "" {
			authorised.Add(1)
		} else {
			unauthorised.Add(1)
		}
		_, err := w.Write([]byte(`{"jsonrpc":"2.0","result":"ok"}`))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	var result string
	require.NoError(t, ex.sendRequest(t.Context(), false, nonMatchingEPL, "public/test", nil, &result), "sendRequest must not error for a public method")
	assert.Equal(t, int32(1), unauthorised.Load(), "sendRequest should send a public method unsigned")
	require.NoError(t, ex.sendRequest(t.Context(), false, nonMatchingEPL, "private/get_positions", nil, &result), "sendRequest must not error for a private method")
	assert.Equal(t, int32(1), authorised.Load(), "sendRequest should sign a private method")

	ws, _ := newWebsocketTestExchange(t)
	var serverTime types.Time
	require.NoError(t, ws.sendRequest(t.Context(), true, nonMatchingEPL, "public/get_time", nil, &serverTime), "sendRequest must not error over the websocket")
	assert.NotZero(t, serverTime, "sendRequest should decode the websocket result")

	// The requests are made for a client other than the configured one, as those an RPC client sends its own credentials
	// with are
	client := &accounts.Credentials{Key: "carried-client-id", Secret: "carried-client-secret"}
	const accept = `{"jsonrpc":"2.0","result":"ok"}`
	// inTurn returns a function that gives each request the next of the replies and refuses any beyond them, and the count
	// of the requests
	inTurn := func(t *testing.T, replies ...string) (func() string, *atomic.Int32) {
		t.Helper()
		requests := new(atomic.Int32)
		return func() string {
			if n := int(requests.Add(1)); assert.LessOrEqual(t, n, len(replies), "sendRequest should send no more requests over HTTP than expected") {
				return replies[n-1]
			}
			return unexpectedRequestReply
		}, requests
	}
	// serveHTTP points an exchange's REST requests at a server that answers them with replies in turn. Each must send the
	// method with BTC as its currency. The count returned is of the requests received
	serveHTTP := func(t *testing.T, ex *Exchange, method string, replies ...string) *atomic.Int32 {
		t.Helper()
		reply, requests := inTurn(t, replies...)
		serveREST(t, ex, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			answer := reply()
			assert.Contains(t, r.Header.Get("Authorization"), "id="+client.Key+",", "sendRequest should sign the request for the client it was made for")
			body, err := io.ReadAll(r.Body)
			assert.NoError(t, err, "Reading the request should not error")
			assert.JSONEq(t, `{"jsonrpc":"2.0","method":"`+method+`","params":{"currency":"BTC"}}`, string(body), "sendRequest should send the request it was given over HTTP")
			_, err = w.Write([]byte(answer))
			assert.NoError(t, err, "Writing the response should not error")
		}))
		return requests
	}
	methods := map[string]request.EndpointLimit{
		"private/get_positions":          nonMatchingEPL,
		"private/cancel_all_by_currency": matchingEPL,
	}
	for _, tc := range []struct {
		name   string
		change func(*testing.T, *Exchange)
		// direct is what a request made for whichever client is logged in, as a WebsocketAPI method's is, then returns
		direct error
	}{
		{name: "another client has logged the websocket in", change: func(t *testing.T, ex *Exchange) {
			t.Helper()
			ex.beginLogin(requestConnection(t, ex))(&accounts.Credentials{Key: "other-client-id"})
		}},
		{name: "authenticated requests have stopped", direct: errWebsocketNotAuthenticated, change: func(_ *testing.T, ex *Exchange) {
			ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
		}},
		{name: "the websocket has disconnected", direct: websocket.ErrNotConnected, change: func(t *testing.T, ex *Exchange) {
			t.Helper()
			disconnectWebsocket(t, ex)
			// The mock websocket's own clean-up, which follows, disables it
			t.Cleanup(func() {
				assert.NoError(t, ex.Websocket.Enable(context.Background()), "Enable should connect the websocket again")
			})
		}},
	} {
		for method, epl := range methods {
			t.Run(method+" once "+tc.name, func(t *testing.T) {
				t.Parallel()
				if !mockTests {
					t.Skip("the live tests share one websocket, whose logins they leave as they are")
				}
				ex, venue := newWebsocketTestExchange(t)
				ex.beginLogin(requestConnection(t, ex))(client)
				overHTTP := serveHTTP(t, ex, method, accept)
				carried := accounts.DeployCredentialsToContext(t.Context(), client)
				ctx, overWebsocket, err := ex.privateCall(carried)
				require.NoError(t, err, "privateCall must not error")
				require.True(t, overWebsocket, "privateCall must pick the websocket logged in as the client")
				params := map[string]string{"currency": "BTC"}
				venue.answerNext(method, `{"error":{"code":11050,"message":"bad_request"}}`)
				var result string
				var apiErr *APIError
				require.ErrorAs(t, ex.sendRequest(ctx, overWebsocket, epl, method, params, &result), &apiErr, "sendRequest must return a refusal over the websocket")
				assert.Zero(t, overHTTP.Load(), "sendRequest should not send a request Deribit refused over HTTP too")

				tc.change(t, ex)
				require.NoError(t, ex.sendRequest(ctx, overWebsocket, epl, method, params, &result), "sendRequest must not error for a wrapper method's request")
				assert.Equal(t, "ok", result, "sendRequest should return the result of the request it sent over HTTP")
				assert.Len(t, venue.received(method), 1, "sendRequest should not send a wrapper method's request over a websocket that cannot act for its client")
				venue.answerNext(method, `{"result":"ok"}`)
				assert.ErrorIs(t, ex.sendRequest(carried, true, epl, method, params, &result), tc.direct, "sendRequest should send a direct request over the websocket alone, whichever client is logged in")
				assert.Equal(t, int32(1), overHTTP.Load(), "sendRequest should send only the wrapper method's request over HTTP")
			})
		}
	}

	for _, tc := range []struct {
		name string
		// overWebsocket is how many attempts the websocket sends before another client logs it in
		overWebsocket int
		// refused has Deribit ask for the last attempt again too, not only for each one before it
		refused bool
	}{
		{name: "before its first attempt"},
		{name: "after its first attempt", overWebsocket: 1},
		{name: "after its first attempt, never accepted", overWebsocket: 1, refused: true},
		{name: "before its last attempt", overWebsocket: 4},
		{name: "before its last attempt, never accepted", overWebsocket: 4, refused: true},
	} {
		for method, epl := range methods {
			t.Run(method+" moved to HTTP "+tc.name, func(t *testing.T) {
				t.Parallel()
				if !mockTests {
					t.Skip("the live tests share one websocket, whose logins they leave as they are")
				}
				ex, venue := newWebsocketTestExchange(t)
				conn := requestConnection(t, ex)
				ex.beginLogin(conn)(client)
				replies := slices.Repeat([]string{retryReply}, 5-tc.overWebsocket)
				if !tc.refused {
					replies[len(replies)-1] = accept
				}
				overHTTP := serveHTTP(t, ex, method, replies...)
				ctx, overWebsocket, err := ex.privateCall(accounts.DeployCredentialsToContext(t.Context(), client))
				require.NoError(t, err, "privateCall must not error")
				require.True(t, overWebsocket, "privateCall must pick the websocket logged in as the client")
				venue.answerNext(method, slices.Repeat([]string{retryReply}, tc.overWebsocket)...)
				attemptSent := func(attempts int) {
					if attempts == tc.overWebsocket {
						ex.beginLogin(conn)(&accounts.Credentials{Key: "other-client-id"})
					}
				}
				attemptSent(0)
				venue.onArrival(func(string) { attemptSent(len(venue.received(method))) })
				var result string
				err = ex.sendRequest(ctx, overWebsocket, epl, method, map[string]string{"currency": "BTC"}, &result)
				if tc.refused {
					var apiErr *APIError
					require.ErrorAs(t, err, &apiErr, "sendRequest must return Deribit's answer to its last attempt")
					assert.Equal(t, int64(errorCodeRetry), apiErr.Code, "sendRequest should stop at the maximum number of attempts, though Deribit asks for another")
				} else {
					require.NoError(t, err, "sendRequest must make every attempt a request is allowed")
					assert.Equal(t, "ok", result, "sendRequest should return the result of its last attempt")
				}
				assert.Len(t, venue.received(method), tc.overWebsocket, "sendRequest should send nothing more over the websocket once another client logs in")
				assert.Equal(t, 5-tc.overWebsocket, int(overHTTP.Load()), "sendRequest should count the attempts it made over the websocket among those it makes over HTTP")
			})
		}
	}

	t.Run("the second request of a call whose first used every attempt", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the live tests share one websocket, whose logins they leave as they are")
		}
		const method = "private/get_positions"
		ex, _ := newWebsocketTestExchange(t)
		ex.beginLogin(requestConnection(t, ex))(&accounts.Credentials{Key: "other-client-id"})
		overHTTP := serveHTTP(t, ex, method, append(slices.Repeat([]string{retryReply}, 6), accept)...)
		ctx, _, err := ex.privateCall(accounts.DeployCredentialsToContext(t.Context(), client))
		require.NoError(t, err, "privateCall must not error")
		var result string
		var apiErr *APIError
		require.ErrorAs(t, ex.sendRequest(ctx, true, nonMatchingEPL, method, map[string]string{"currency": "BTC"}, &result), &apiErr, "sendRequest must return Deribit's answer to the first request's last attempt")
		require.Equal(t, int32(5), overHTTP.Load(), "sendRequest must make every attempt the first request is allowed")
		require.NoError(t, ex.sendRequest(ctx, true, nonMatchingEPL, method, map[string]string{"currency": "BTC"}, &result), "sendRequest must allow the second request attempts of its own")
		assert.Equal(t, "ok", result, "sendRequest should return the second request's result")
	})

	t.Run("a read whose response times out once it has moved to HTTP", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the live tests share one websocket, whose logins they leave as they are")
		}
		const method = "private/get_positions"
		ex, venue := newWebsocketTestExchange(t)
		venue.answerNext(method, retryReply)
		venue.onArrival(func(string) { ex.Websocket.SetCanUseAuthenticatedEndpoints(false) })
		const unanswered = ""
		reply, overHTTP := inTurn(t, unanswered, accept)
		require.NoError(t, ex.SetHTTPClient(standin.Client(func(*http.Request) (standin.Reply, error) {
			answer := reply()
			if answer == unanswered {
				return standin.Reply{}, context.DeadlineExceeded
			}
			return standin.Reply{Status: http.StatusOK, Body: answer}, nil
		})), "SetHTTPClient must not error")
		ctx, overWebsocket, err := ex.privateCall(t.Context())
		require.NoError(t, err, "privateCall must not error")
		var result string
		require.NoError(t, ex.sendRequest(ctx, overWebsocket, nonMatchingEPL, method, nil, &result), "sendRequest must send a read again when its response times out")
		assert.Equal(t, "ok", result, "sendRequest should return the result of the read it sent again")
		assert.Len(t, venue.received(method), 1, "sendRequest should send the read over the websocket first")
		assert.Equal(t, int32(2), overHTTP.Load(), "sendRequest should send the read again once")
	})

	for method, epl := range methods {
		t.Run(method+" during which the HTTP client sends requests of its own", func(t *testing.T) {
			t.Parallel()
			if !mockTests {
				t.Skip("the live tests share one websocket, whose logins they leave as they are")
			}
			ex, venue := newWebsocketTestExchange(t)
			venue.answerNext(method, retryReply)
			venue.onArrival(func(string) { ex.Websocket.SetCanUseAuthenticatedEndpoints(false) })
			// Each of the client's requests is sent again once, unless it has the context of a write, which allows no retries
			const own = 5
			ownReplies := []string{retryReply, `{"jsonrpc":"2.0","result":1723012397000}`}
			if !resendable(method) {
				ownReplies = ownReplies[:1]
			}
			ownReply, ownRequests := inTurn(t, slices.Repeat(ownReplies, own)...)
			other := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				_, err := w.Write([]byte(ownReply()))
				assert.NoError(t, err, "Writing the response should not error")
			}))
			reply, overHTTP := inTurn(t, retryReply, retryReply, retryReply, accept)
			var sendOwn sync.Once
			require.NoError(t, ex.SetHTTPClient(standin.Client(func(r *http.Request) (standin.Reply, error) {
				sendOwn.Do(func() {
					for range own {
						_, err := other.GetTime(r.Context())
						assert.Equal(t, resendable(method), err == nil, "GetTime should be sent again with the context of a read alone")
					}
				})
				return standin.Reply{Status: http.StatusOK, Body: reply()}, nil
			})), "SetHTTPClient must not error")
			ctx, overWebsocket, err := ex.privateCall(t.Context())
			require.NoError(t, err, "privateCall must not error")
			var result string
			require.NoError(t, ex.sendRequest(ctx, overWebsocket, epl, method, nil, &result), "sendRequest must not count the attempts of the HTTP client's own requests among its own")
			assert.Equal(t, "ok", result, "sendRequest should return the result of its last attempt")
			assert.Len(t, venue.received(method), 1, "sendRequest should send the request over the websocket first")
			assert.Equal(t, int32(4), overHTTP.Load(), "sendRequest should make the attempts it has left over HTTP")
			assert.Equal(t, own*len(ownReplies), int(ownRequests.Load()), "sendRequest should leave each of the HTTP client's own requests attempts of its own")
		})
	}

	t.Run("an order whose answer does not arrive", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock websocket venue holds its answer back in mock mode")
		}
		// The limit can pass before the manager's login is answered, so the login is recorded here; the order's answer is
		// held back
		ex, venue := connectWebsocketTestExchange(t, true, nil, func(cfg *config.Exchange) { cfg.WebsocketResponseMaxLimit = time.Millisecond })
		ex.beginLogin(requestConnection(t, ex))(client)
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		overHTTP := serveHTTP(t, ex, "private/buy")
		ctx, overWebsocket, err := ex.privateCall(accounts.DeployCredentialsToContext(t.Context(), client))
		require.NoError(t, err, "privateCall must not error")
		require.True(t, overWebsocket, "privateCall must pick the websocket logged in as the client")
		venue.answerNext("private/buy", `{"result":{}}`)
		venue.holdNext(t, "private/buy")
		assert.ErrorIs(t, ex.sendRequest(ctx, overWebsocket, matchingEPL, "private/buy", nil, nil), websocket.ErrSignatureTimeout, "sendRequest should return the timeout of an order Deribit may have placed")
		assert.Zero(t, overHTTP.Load(), "sendRequest should not send an order Deribit may have placed over HTTP too")
	})

	for _, method := range []string{"public/get_time", "private/buy"} {
		t.Run(method+" over HTTP waits on the limit it is given", func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int32
			ex, noDelay := newLimitedServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				_, err := w.Write([]byte(`{"jsonrpc":"2.0","result":"ok"}`))
				assert.NoError(t, err, "Writing the response should not error")
			}), map[request.EndpointLimit]int{matchingEPL: 1})
			var result string
			require.NoErrorf(t, ex.sendRequest(noDelay, false, matchingEPL, method, nil, &result), "sendRequest must not error for %s under a limit that admits it", method)
			assert.ErrorIsf(t, ex.sendRequest(noDelay, false, nonMatchingEPL, method, nil, &result), request.ErrDelayNotAllowed, "sendRequest should not send %s under a limit that has no request left", method)
			assert.Equalf(t, int32(1), requests.Load(), "sendRequest should send %s once", method)
		})
	}
}

func TestSendRequestMatchOKResponse(t *testing.T) {
	t.Parallel()
	require.NoError(t, newResponseServerExchange(t, `{"jsonrpc":"2.0","result":"ok"}`).sendRequestMatchOKResponse(t.Context(), false, "private/reset_mmp", nil), "sendRequestMatchOKResponse must not error for an ok result")
	err := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":"failed"}`).sendRequestMatchOKResponse(t.Context(), false, "private/reset_mmp", nil)
	assert.ErrorIs(t, err, errUnexpectedResult, "sendRequestMatchOKResponse should reject a result other than ok")
	err = newUnavailableServerExchange(t).sendRequestMatchOKResponse(t.Context(), false, "private/reset_mmp", nil)
	assert.ErrorIs(t, err, request.ErrBadStatus, "sendRequestMatchOKResponse should return the request failure")
	limited, noDelay := newRateLimitedServerExchange(t, `{"jsonrpc":"2.0","result":"ok"}`)
	assert.NoError(t, limited.sendRequestMatchOKResponse(noDelay, false, "private/reset_mmp", nil), "sendRequestMatchOKResponse should send a non-matching engine request")
}

func TestMatchOKResponse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		method string
		resp   string
		err    error
	}{
		{name: "ok", method: "private/reset_mmp", resp: resultOK},
		{name: "another result", method: "private/reset_mmp", resp: "failed", err: errUnexpectedResult},
		{name: "public method's other result", method: "public/set_heartbeat", resp: "failed", err: errUnexpectedResult},
		{name: "empty", method: "private/reset_mmp", resp: "", err: errUnexpectedResult},
		{name: "upper case", method: "private/reset_mmp", resp: "OK", err: errUnexpectedResult},
		{name: "leading space", method: "private/reset_mmp", resp: " ok", err: errUnexpectedResult},
		{name: "trailing space", method: "private/reset_mmp", resp: "ok ", err: errUnexpectedResult},
		{name: "part of ok", method: "private/reset_mmp", resp: "o", err: errUnexpectedResult},
		{name: "longer word", method: "private/reset_mmp", resp: "okay", err: errUnexpectedResult},
		{name: "success", method: "private/reset_mmp", resp: "success", err: errUnexpectedResult},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := matchOKResponse(tc.method, tc.resp)
			assert.ErrorIs(t, err, tc.err, "matchOKResponse should accept only an ok result")
			if tc.err != nil {
				assert.ErrorContains(t, err, tc.method, "matchOKResponse should name the method whose result it refuses")
			}
		})
	}
}

func TestIsPrivateMethod(t *testing.T) {
	t.Parallel()
	assert.True(t, isPrivateMethod("private/buy"), "isPrivateMethod should report a private method")
	assert.False(t, isPrivateMethod("public/get_time"), "isPrivateMethod should not report a public method")
	assert.False(t, isPrivateMethod("privatebuy"), "isPrivateMethod should need the private scope's slash")
}

func TestRetryRequest(t *testing.T) {
	t.Parallel()
	// reply returns err until the attempts pass their limit, so a retry that has lost it ends and the assertions report it
	reply := func(attempts int, err error) error {
		if attempts > maximumRequestAttempts {
			return nil
		}
		return err
	}
	synctest.Test(t, func(t *testing.T) {
		retry := &APIError{Code: errorCodeRetry, Message: "retry"}
		start := time.Now()
		var sentAfter []time.Duration
		err := retryRequest(t.Context(), func() error {
			sentAfter = append(sentAfter, time.Since(start))
			if len(sentAfter) < 3 {
				return retry
			}
			return nil
		})
		require.NoError(t, err, "retryRequest must succeed once Deribit stops asking for a retry")
		assert.Equal(t, []time.Duration{0, 100 * time.Millisecond, 300 * time.Millisecond}, sentAfter, "retryRequest should send the request until Deribit stops asking for a retry, waiting longer before each attempt")

		var attempts int
		err = retryRequest(t.Context(), func() error {
			attempts++
			return reply(attempts, retry)
		})
		assert.ErrorIs(t, err, retry, "retryRequest should return the last retry error")
		assert.Equal(t, 5, attempts, "retryRequest should stop at the maximum number of attempts")

		attempts = 0
		other := &APIError{Code: 10028, Message: "too_many_requests"}
		err = retryRequest(t.Context(), func() error {
			attempts++
			return reply(attempts, other)
		})
		assert.ErrorIs(t, err, other, "retryRequest should return an error Deribit does not ask to retry")
		assert.Equal(t, 1, attempts, "retryRequest should not retry an error Deribit does not ask to retry")

		attempts = 0
		err = retryRequest(request.WithRetryNotAllowed(t.Context()), func() error {
			attempts++
			return reply(attempts, retry)
		})
		assert.ErrorIs(t, err, retry, "retryRequest should return Deribit's retry error when the context allows no retries")
		assert.Equal(t, 1, attempts, "retryRequest should send the request once when the context allows no retries")

		attempts = 0
		ctx, cancel := context.WithCancel(t.Context())
		err = retryRequest(ctx, func() error {
			cancel()
			attempts++
			return reply(attempts, retry)
		})
		assert.ErrorIs(t, err, context.Canceled, "retryRequest should stop waiting once the context is done")
	})

	t.Run("a context done while it waits to send again", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			ctx, cancel := context.WithTimeout(t.Context(), 50*time.Millisecond)
			defer cancel()
			var attempts int
			err := retryRequest(ctx, func() error {
				attempts++
				return reply(attempts, &APIError{Code: errorCodeRetry, Message: "retry"})
			})
			assert.ErrorIs(t, err, context.DeadlineExceeded, "retryRequest should return the context's error")
			assert.Equal(t, 1, attempts, "retryRequest should not send the request again once the context is done")
			assert.Equal(t, 50*time.Millisecond, time.Since(start), "retryRequest should stop waiting as soon as the context is done")
		})
	})
	t.Run("an answer to the last attempt", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			var sentAfter []time.Duration
			err := retryRequest(t.Context(), func() error {
				sentAfter = append(sentAfter, time.Since(start))
				if len(sentAfter) < 5 {
					return &APIError{Code: errorCodeRetry, Message: "retry"}
				}
				return nil
			})
			require.NoError(t, err, "retryRequest must succeed when Deribit answers the last attempt")
			assert.Equal(t, []time.Duration{0, 100 * time.Millisecond, 300 * time.Millisecond, 600 * time.Millisecond, time.Second}, sentAfter, "retryRequest should wait 100ms longer before each attempt than before the last")
		})
	})
	for _, tc := range []struct {
		name string
		mark func(context.Context) context.Context
		// first is how many attempts the first transport sends before one it cannot send
		first int
		exp   []time.Duration
	}{
		{name: "none sent", exp: []time.Duration{0, 100 * time.Millisecond, 300 * time.Millisecond, 600 * time.Millisecond, time.Second}},
		{name: "two sent", first: 2, exp: []time.Duration{0, 100 * time.Millisecond, 300 * time.Millisecond, 600 * time.Millisecond, time.Second}},
		{name: "four sent", first: 4, exp: []time.Duration{0, 100 * time.Millisecond, 300 * time.Millisecond, 600 * time.Millisecond, time.Second}},
		{name: "none sent and no retries allowed", mark: request.WithRetryNotAllowed, exp: []time.Duration{0}},
	} {
		t.Run("carried on from another transport with "+tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx := context.WithValue(t.Context(), requestAttemptsKey{}, new(int))
				if tc.mark != nil {
					ctx = tc.mark(ctx)
				}
				start := time.Now()
				var sentAfter []time.Duration
				send := func() error {
					sentAfter = append(sentAfter, time.Since(start))
					return reply(len(sentAfter), &APIError{Code: errorCodeRetry, Message: "retry"})
				}
				err := retryRequest(ctx, func() error {
					if len(sentAfter) == tc.first {
						return websocket.ErrNotConnected
					}
					return send()
				})
				require.ErrorIs(t, err, websocket.ErrNotConnected, "retryRequest must return the error of an attempt that is not sent")
				var apiErr *APIError
				require.ErrorAs(t, retryRequest(ctx, send), &apiErr, "retryRequest must return Deribit's answer to the last attempt")
				assert.Equal(t, tc.exp, sentAfter, "retryRequest should send no more attempts, and wait no longer or shorter between them, than on one transport")
			})
		})
	}
	t.Run("a retry asked for by every attempt's own error", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var attempts int
			err := retryRequest(t.Context(), func() error {
				attempts++
				return reply(attempts, &APIError{Code: errorCodeRetry, Message: "retry " + strconv.Itoa(attempts)})
			})
			assert.EqualError(t, err, "code 10040: retry 5", "retryRequest should return the last attempt's error")
		})
	})
}

func TestUnixMilli(t *testing.T) {
	t.Parallel()
	assert.Equal(t, uint64(1700000000123), unixMilli(time.UnixMilli(1700000000123).Add(999*time.Microsecond)), "unixMilli should return the time in whole Unix milliseconds")
	assert.Equal(t, uint64(1), unixMilli(time.UnixMilli(1)), "unixMilli should return the first millisecond after 1970")
	assert.Zero(t, unixMilli(time.Time{}), "unixMilli should return zero for a zero time, which leaves it out")
	for _, early := range []time.Time{time.Unix(0, 999999), time.UnixMilli(0), time.UnixMilli(-1), time.Date(1969, 7, 20, 20, 17, 0, 0, time.UTC), time.Time{}.Add(time.Second)} {
		t.Run(early.UTC().Format(time.RFC3339Nano), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, uint64(1), unixMilli(early), "unixMilli should return the first millisecond after 1970 for %s, so it is still sent", early)
		})
	}
}
