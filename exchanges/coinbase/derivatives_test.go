package coinbase

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/http"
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
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// writeJSONRPC writes a JSON-RPC response body, with the HTTP status the gateway answers an error with
func writeJSONRPC(t *testing.T, w http.ResponseWriter, body string) {
	t.Helper()
	if strings.Contains(body, `"error"`) {
		w.WriteHeader(http.StatusBadRequest)
	}
	_, err := w.Write([]byte(body))
	assert.NoError(t, err, "Writing the response should not error")
}

// receivedJSONRPC is a JSON-RPC request a test server received
type receivedJSONRPC struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      uint64          `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

// readJSONRPC reads a JSON-RPC request body, reporting a failure with assert, as it runs in a handler
func readJSONRPC(t *testing.T, r *http.Request) (receivedJSONRPC, bool) {
	t.Helper()
	var req receivedJSONRPC
	body, err := io.ReadAll(r.Body)
	if !assert.NoError(t, err, "Reading the request body should not error") {
		return req, false
	}
	return req, assert.NoError(t, json.Unmarshal(body, &req), "The request body should be JSON")
}

// assertDerivativesHTTPRequest checks that a gateway request a test server received was posted as JSON-RPC 2.0 to its
// method's path alone under /api/v2/, with the access token for a private/ method, as the gateway docs' private
// examples show, and none for any other method, which needs none. The /api/v2/ and private/ prefixes are written out
// rather than taken from the senders, so a change to the senders' own does not change what it expects. It takes the
// path from the method the request names, so a case that must show which method was sent checks that itself. It reports
// a failure with assert, as it runs in a handler
func assertDerivativesHTTPRequest(t *testing.T, r *http.Request, req receivedJSONRPC) {
	t.Helper()
	assert.Equal(t, http.MethodPost, r.Method, "A gateway request should be posted")
	assert.Equal(t, "/api/v2/"+req.Method, r.URL.RequestURI(), "A gateway request should be posted to its method's path alone")
	assert.Equal(t, "2.0", req.JSONRPC, "A gateway request should name JSON-RPC 2.0")
	if strings.HasPrefix(req.Method, "private/") {
		assert.Equal(t, "Bearer "+testDerivativesAccessToken, r.Header.Get("Authorization"), "A private gateway request should send the access token")
		return
	}
	assert.Empty(t, r.Header.Get("Authorization"), "A public gateway request should send no access token")
}

// testDerivativesAuthHandler answers public/auth with an access token, for test servers of private methods
func testDerivativesAuthHandler(t *testing.T, w http.ResponseWriter, token string) {
	t.Helper()
	writeJSONRPC(t, w, `{"jsonrpc":"2.0","result":{"access_token":"`+token+`","expires_in":900,"scope":"trade view","token_type":"bearer"}}`)
}

// gatewayCodeReport is a result reporting a failure with a gateway error code, as a caller's own result type may; the
// senders must not take it for an error the gateway sent, which they retry or answer with a new access token
type gatewayCodeReport struct {
	code   int64
	checks int
}

// Err returns a failure with the result's gateway error code, counting the checks made of it
func (r *gatewayCodeReport) Err() error {
	r.checks++
	return &DerivativesError{Code: r.code, Message: "reported by the result"}
}

// gatewayCodeReportResults pass a gatewayCodeReport to a sender as a result directly, and through a pointer to its
// pointer as the package's methods pass their responses
var gatewayCodeReportResults = []struct {
	name   string
	result func(*gatewayCodeReport) any
}{
	{name: "directly", result: func(r *gatewayCodeReport) any { return r }},
	{name: "through a pointer to its pointer", result: func(r *gatewayCodeReport) any { return &r }},
}

// derivativesPartialResult is a result the senders decode a response into, part of which a test response can leave
// undecodable, as they decode any method's result into what they are given
type derivativesPartialResult struct {
	OrderID string  `json:"order_id"`
	Amount  float64 `json:"amount"`
}

// derivativesFailedResults are responses to a failed gateway request that carry a derivativesPartialResult all the
// same, each with a check of the error a sender returns for it
var derivativesFailedResults = []struct {
	name   string
	status int
	body   string
	check  func(t *testing.T, body string, err error)
}{
	{"a result that fails to decode", http.StatusOK, `{"jsonrpc":"2.0","id":1,"result":{"order_id":"partial","amount":"oops"}}`, func(t *testing.T, body string, err error) {
		t.Helper()
		decodeErr := json.Unmarshal([]byte(body), &JSONRPCResponse{Result: new(*derivativesPartialResult)})
		require.Error(t, decodeErr, "The response must fail to decode")
		assert.ErrorContains(t, err, decodeErr.Error(), "The sender should return the failure decoding the response")
	}},
	{"an error beside a result", http.StatusOK, `{"jsonrpc":"2.0","id":1,"result":{"order_id":"returned"},"error":{"code":10004,"message":"order_not_found"}}`, func(t *testing.T, _ string, err error) {
		t.Helper()
		derivativesErr, ok := errors.AsType[*DerivativesError](err)
		require.True(t, ok, "The sender must return the error the gateway reports")
		assert.Equal(t, &DerivativesError{Code: 10004, Message: "order_not_found"}, derivativesErr, "The sender should return the error the gateway reports")
	}},
	{"a result with an error status", http.StatusBadRequest, `{"jsonrpc":"2.0","id":1,"result":{"order_id":"refused"}}`, func(t *testing.T, body string, err error) {
		t.Helper()
		assert.ErrorIs(t, err, request.ErrBadStatus, "The sender should return the error status")
		assert.ErrorContains(t, err, request.ErrBadStatus.Error()+": 400 raw response: "+body, "The sender should return the status and the response with the error status")
	}},
}

func newStatusServerExchange(t *testing.T, status int, body string) *Exchange {
	t.Helper()
	return newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		_, err := w.Write([]byte(body))
		assert.NoError(t, err, "Writing the response should not error")
	}))
}

// derivativesRequestRefusalCodes are the codes of the gateway's errors that refuse or fail a request itself rather than
// answer what it asks for, such as those for a malformed request, invalid input or an invalid instrument, an unknown
// method, refused credentials or permissions, an account verification not completed or a subaccount restriction, a
// rate limit or an outage, from the error list of Deribit's API, which the gateway runs. Any other refusal is an
// answer, as a request naming nothing that exists, or another account's user, draws one
var derivativesRequestRefusalCodes = []int64{
	-32700, -32602, -32600, -32601, -32000, 10000, 10001, 10019, 10020, 10022, 10023, 10024, 10025, 10026, 10027, 10028,
	10030, 10031, 10033, 10040, 10041, 10043, 10044, 10047, 10048, 10066, 11029, 11031, 11042, 11043, 11047, 11049, 11050,
	11051, 11056, 11094, 11095, 11098, 12003, 12004, 12005, 12998, 13004, 13005, 13006, 13007, 13008, 13009, 13010, 13011,
	13012, 13015, 13016, 13018, 13020, 13021, 13025, 13028, 13031, 13037, 13403, 13503, 13666, 13777, 13778, 13780, 13792,
	13793, 13888, 13903, 13904,
}

// derivativesInvalidInputCodes are the request refusal codes for invalid input, whose data can name the parameter at
// fault
var derivativesInvalidInputCodes = []int64{-32602, 11029, 11043, 11049, 13016}

// derivativesInvalidParamsData is the data of the gateway's invalid input errors, which can name the parameter at fault
type derivativesInvalidParamsData struct {
	Param string `json:"param"`
}

// requireDerivativesAnsweredOnMerits fails a live case unless the gateway answered its request on the merits: the
// request succeeded, or the gateway refused what it asked for, as when the account lacks what the method needs. It
// reports whether the request succeeded
func requireDerivativesAnsweredOnMerits(t *testing.T, err error, method string) bool {
	t.Helper()
	if err == nil {
		return true
	}
	derivativesErr, ok := errors.AsType[*DerivativesError](err)
	require.Truef(t, ok, "%s must return the gateway's answer, not %v", method, err)
	require.NotContainsf(t, derivativesRequestRefusalCodes, derivativesErr.Code, "%s must be answered on its merits rather than refused as a request", method)
	return false
}

// requireDerivativesRefusedOnMerits fails a live case built to be refused unless its request fails and
// requireDerivativesAnsweredOnMerits accepts the error. The case fills foreignParams with values no account holds,
// which the gateway can refuse as invalid input, so an invalid input error naming one of them is accepted too
func requireDerivativesRefusedOnMerits(t *testing.T, err error, method string, foreignParams ...string) {
	t.Helper()
	require.Errorf(t, err, "%s must be refused, as its request is built to be refused", method)
	if derivativesErr, ok := errors.AsType[*DerivativesError](err); ok && slices.Contains(derivativesInvalidInputCodes, derivativesErr.Code) {
		var data derivativesInvalidParamsData
		if json.Unmarshal(derivativesErr.Data, &data) == nil && slices.Contains(foreignParams, data.Param) {
			return
		}
	}
	requireDerivativesAnsweredOnMerits(t, err, method)
}

// skipPrivateDerivativesWhileRecording skips t while ex records, so a recording sends none of the gateway's private
// requests over HTTP
func skipPrivateDerivativesWhileRecording(t *testing.T, ex *Exchange) {
	t.Helper()
	if ex.HTTPRecording {
		t.Skip("a recording sends none of the gateway's private requests")
	}
}

func TestGlobalDerivatives(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	assert.Same(t, ex, ex.GlobalDerivatives().e, "GlobalDerivatives should return methods calling the gateway through the exchange")
}

func TestGlobalDerivativesAuthenticate(t *testing.T) {
	t.Parallel()
	var host string
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method, "Authenticate should post its request")
		assert.Equal(t, "/api/v2/public/auth", r.URL.Path, "Authenticate should call public/auth")
		assert.Empty(t, r.Header.Get("Authorization"), "Authenticate should not send an access token")
		req, ok := readJSONRPC(t, r)
		if !ok {
			return
		}
		assert.Equal(t, "2.0", req.JSONRPC, "Authenticate should send a JSON-RPC 2.0 envelope")
		assert.Zero(t, req.ID, "Authenticate should leave the ID out over HTTP")
		assert.Equal(t, derivativesAuthMethod, req.Method, "Authenticate should name the method")
		var auth DerivativesAuthWireRequest
		if assert.NoError(t, json.Unmarshal(req.Params, &auth), "The params should decode") {
			assert.Equal(t, derivativesGrantType, auth.GrantType, "Authenticate should exchange a CDP JWT")
			jwt, err := parseTestJWT(auth.Token)
			if assert.NoError(t, err, "The JWT should verify") {
				assert.Equal(t, "POST "+host+"/api/v2/public/auth", jwt.Claims["uri"], "Authenticate should bind the JWT to the public/auth request")
			}
		}
		writeJSONRPC(t, w, `{"jsonrpc":"2.0","result":{"access_token":"token","expires_in":900,"refresh_token":"refresh","scope":"trade view","token_type":"bearer","enabled_features":[]},"testnet":false}`)
	}))
	endpoint, err := ex.API.Endpoints.GetURL(exchange.RestFutures)
	require.NoError(t, err, "GetURL must not error")
	host, err = endpointHost(endpoint)
	require.NoError(t, err, "endpointHost must not error")
	resp, err := ex.GlobalDerivatives().Authenticate(t.Context())
	require.NoError(t, err, "Authenticate must not error")
	exp := &DerivativesAuthResponse{AccessToken: "token", ExpiresIn: types.DurationSeconds(15 * time.Minute), RefreshToken: "refresh", Scope: "trade view", TokenType: "bearer", EnabledFeatures: []string{}}
	assert.Equal(t, exp, resp, "Authenticate should decode every field")

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).GlobalDerivatives().Authenticate(t.Context())
	assert.ErrorIs(t, err, common.ErrNoResponse, "Authenticate should error when no token is issued")
	_, err = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSONRPC(t, w, `{"jsonrpc":"2.0","error":{"code":13004,"message":"invalid_credentials"}}`)
	})).GlobalDerivatives().Authenticate(t.Context())
	derivativesErr, ok := errors.AsType[*DerivativesError](err)
	require.True(t, ok, "Authenticate must return the error the gateway reports")
	assert.Equal(t, &DerivativesError{Code: 13004, Message: "invalid_credentials"}, derivativesErr, "Authenticate should decode the error")

	t.Run("errors when the token issued is empty", func(t *testing.T) {
		t.Parallel()
		resp, err := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":{"access_token":"","expires_in":900}}`).GlobalDerivatives().Authenticate(t.Context())
		assert.ErrorIs(t, err, errDerivativesAccessToken, "Authenticate should error when the token issued is empty")
		assert.Nil(t, resp, "Authenticate should return no response when the token issued is empty")
	})

	// The request needing the token retries the exchange, so retrying it here too would multiply the attempts
	t.Run("returns the gateway's request to retry without sending it again", func(t *testing.T) {
		t.Parallel()
		var requests atomic.Int64
		retried := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			writeJSONRPC(t, w, `{"jsonrpc":"2.0","error":{"code":10040,"message":"retry"}}`)
		}))
		resp, err := retried.GlobalDerivatives().Authenticate(t.Context())
		derivativesErr, ok := errors.AsType[*DerivativesError](err)
		require.True(t, ok, "Authenticate must return the error the gateway reports")
		assert.Equal(t, int64(derivativesErrorCodeRetry), derivativesErr.Code, "Authenticate should return the gateway's request to retry")
		assert.Nil(t, resp, "Authenticate should return no response with the gateway's request to retry")
		assert.Equal(t, int64(1), requests.Load(), "Authenticate should leave retrying to the request needing the token")
	})
}

func TestGlobalDerivativesSendHTTPRequest(t *testing.T) {
	t.Parallel()
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.Header.Get("Authorization"), "SendHTTPRequest should not send an access token")
		switch r.URL.Path {
		case "/api/v2/public/ticker":
			assert.Equal(t, http.MethodPost, r.Method, "SendHTTPRequest should post a JSON-RPC body")
			assert.Equal(t, "application/json", r.Header.Get("Content-Type"), "SendHTTPRequest should send the body as JSON")
			req, ok := readJSONRPC(t, r)
			if ok {
				assert.Equal(t, "public/ticker", req.Method, "SendHTTPRequest should name the method")
				assert.JSONEq(t, `{"instrument_name":"BTC_USDC-PERPETUAL"}`, string(req.Params), "SendHTTPRequest should send the params")
			}
			writeJSONRPC(t, w, `{"jsonrpc":"2.0","result":{"last_price":1.5}}`)
		case "/api/v2/public/get_tradingview_chart_data":
			assert.Equal(t, http.MethodGet, r.Method, "SendHTTPRequest should send a query method as a GET request")
			assert.Equal(t, "end_timestamp=2&instrument_name=BTC_USDC-PERPETUAL&resolution=60&start_timestamp=1", r.URL.Query().Encode(), "SendHTTPRequest should send the params in the query string")
			writeJSONRPC(t, w, `{"jsonrpc":"2.0","result":{"status":"ok"}}`)
		default:
			assert.Failf(t, "unexpected request", "path %s", r.URL.Path)
		}
	}))
	var ticker struct {
		LastPrice float64 `json:"last_price"`
	}
	require.NoError(t, ex.GlobalDerivatives().SendHTTPRequest(t.Context(), derivativesNonMatchingEPL, "public/ticker", map[string]string{"instrument_name": "BTC_USDC-PERPETUAL"}, &ticker), "SendHTTPRequest must not error")
	assert.Equal(t, 1.5, ticker.LastPrice, "SendHTTPRequest should decode the result")
	var chart struct {
		Status string `json:"status"`
	}
	params := map[string]any{"instrument_name": "BTC_USDC-PERPETUAL", "start_timestamp": 1, "end_timestamp": 2, "resolution": "60"}
	require.NoError(t, ex.GlobalDerivatives().SendHTTPRequest(t.Context(), derivativesNonMatchingEPL, "public/get_tradingview_chart_data", params, &chart), "SendHTTPRequest must not error for a query method")
	assert.Equal(t, "ok", chart.Status, "SendHTTPRequest should decode a query method's result")

	err := newResponseServerExchange(t, `{"jsonrpc":"2.0","error":{"code":-32602,"message":"Invalid params"}}`).GlobalDerivatives().SendHTTPRequest(t.Context(), derivativesNonMatchingEPL, "public/ticker", nil, &ticker)
	derivativesErr, ok := errors.AsType[*DerivativesError](err)
	require.True(t, ok, "SendHTTPRequest must return the error the gateway reports")
	assert.Equal(t, int64(-32602), derivativesErr.Code, "SendHTTPRequest should decode the error code")
	err = newUnavailableServerExchange(t).GlobalDerivatives().SendHTTPRequest(t.Context(), derivativesNonMatchingEPL, "public/ticker", nil, &ticker)
	assert.ErrorIs(t, err, request.ErrBadStatus, "SendHTTPRequest should return a request failure without a reported error")
	assert.Error(t, ex.GlobalDerivatives().SendHTTPRequest(t.Context(), derivativesNonMatchingEPL, "public/ticker", make(chan int), &ticker), "SendHTTPRequest should error for params that cannot be marshalled")
	assert.Error(t, ex.GlobalDerivatives().SendHTTPRequest(t.Context(), derivativesNonMatchingEPL, "public/get_tradingview_chart_data", make(chan int), &ticker), "SendHTTPRequest should error for query params that cannot be marshalled")

	t.Run("sends a request the gateway asks to retry once when the context allows no retries", func(t *testing.T) {
		t.Parallel()
		var requests atomic.Int64
		retried := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			writeJSONRPC(t, w, `{"jsonrpc":"2.0","error":{"code":10040,"message":"retry"}}`)
		}))
		var result json.RawMessage
		err := retried.GlobalDerivatives().SendHTTPRequest(request.WithRetryNotAllowed(t.Context()), derivativesNonMatchingEPL, "public/ticker", nil, &result)
		derivativesErr, ok := errors.AsType[*DerivativesError](err)
		require.True(t, ok, "SendHTTPRequest must return the error the gateway reports")
		assert.Equal(t, int64(derivativesErrorCodeRetry), derivativesErr.Code, "SendHTTPRequest should return the gateway's request to retry")
		assert.Equal(t, int64(1), requests.Load(), "SendHTTPRequest should send the request once when the context allows no retries")
	})

	t.Run("resends a request the gateway asks to retry", func(t *testing.T) {
		t.Parallel()
		var requests atomic.Int64
		retried := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if requests.Add(1) == 1 {
				writeJSONRPC(t, w, `{"jsonrpc":"2.0","error":{"code":10040,"message":"retry"}}`)
				return
			}
			writeJSONRPC(t, w, `{"jsonrpc":"2.0","result":{"last_price":1.5}}`)
		}))
		var ticker struct {
			LastPrice float64 `json:"last_price"`
		}
		require.NoError(t, retried.GlobalDerivatives().SendHTTPRequest(t.Context(), derivativesNonMatchingEPL, "public/ticker", nil, &ticker), "SendHTTPRequest must resend a request the gateway asks to retry")
		assert.Equal(t, 1.5, ticker.LastPrice, "SendHTTPRequest should decode the result of the request it resends")
		assert.Equal(t, int64(2), requests.Load(), "SendHTTPRequest should send the request again after the gateway asks to retry")
	})

	t.Run("returns only the error the gateway reports", func(t *testing.T) {
		t.Parallel()
		var resp *DerivativesTickerResponse
		err := newResponseServerExchange(t, `{"jsonrpc":"2.0","error":{"code":-32602,"message":"Invalid params"}}`).GlobalDerivatives().SendHTTPRequest(t.Context(), derivativesNonMatchingEPL, "public/ticker", nil, &resp)
		derivativesErr, ok := errors.AsType[*DerivativesError](err)
		require.True(t, ok, "SendHTTPRequest must return the error the gateway reports")
		assert.Equal(t, int64(-32602), derivativesErr.Code, "SendHTTPRequest should return the error the gateway reports")
		assert.NotErrorIs(t, err, common.ErrNoResponse, "SendHTTPRequest should not check the result the gateway's error leaves unset")
	})

	t.Run("returns no response for a result left out or null", func(t *testing.T) {
		t.Parallel()
		for _, body := range []string{`{"jsonrpc":"2.0"}`, `{"jsonrpc":"2.0","result":null}`} {
			var resp *DerivativesTickerResponse
			err := newResponseServerExchange(t, body).GlobalDerivatives().SendHTTPRequest(t.Context(), derivativesNonMatchingEPL, "public/ticker", nil, &resp)
			assert.ErrorIsf(t, err, common.ErrNoResponse, "SendHTTPRequest should return no response for %s", body)
		}
	})

	t.Run("returns a failure the result reports without sending the request again", func(t *testing.T) {
		t.Parallel()
		for _, passed := range gatewayCodeReportResults {
			var requests atomic.Int64
			reported := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				requests.Add(1)
				writeJSONRPC(t, w, `{"jsonrpc":"2.0","result":{}}`)
			}))
			report := &gatewayCodeReport{code: derivativesErrorCodeRetry}
			err := reported.GlobalDerivatives().SendHTTPRequest(t.Context(), derivativesNonMatchingEPL, "public/ticker", nil, passed.result(report))
			derivativesErr, ok := errors.AsType[*DerivativesError](err)
			require.Truef(t, ok, "SendHTTPRequest must return the failure a result passed %s reports", passed.name)
			assert.Equalf(t, int64(derivativesErrorCodeRetry), derivativesErr.Code, "SendHTTPRequest should return the failure a result passed %s reports", passed.name)
			assert.Equalf(t, int64(1), requests.Load(), "SendHTTPRequest should not send a request again for a failure a result passed %s reports", passed.name)
			assert.Equalf(t, 1, report.checks, "SendHTTPRequest should check a result passed %s once", passed.name)
		}
	})

	for _, passed := range gatewayCodeReportResults {
		t.Run("leaves a result passed "+passed.name+" to the attempt after one the gateway asks to retry", func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int64
			retried := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				if requests.Add(1) == 1 {
					writeJSONRPC(t, w, `{"jsonrpc":"2.0","error":{"code":10040,"message":"retry"}}`)
					return
				}
				writeJSONRPC(t, w, `{"jsonrpc":"2.0","result":{}}`)
			}))
			report := &gatewayCodeReport{code: 10004}
			err := retried.GlobalDerivatives().SendHTTPRequest(t.Context(), derivativesNonMatchingEPL, "public/ticker", nil, passed.result(report))
			derivativesErr, ok := errors.AsType[*DerivativesError](err)
			require.True(t, ok, "SendHTTPRequest must return the failure the result reports")
			assert.Equal(t, &DerivativesError{Code: 10004, Message: "reported by the result"}, derivativesErr, "SendHTTPRequest should return the failure the result reports after the gateway asks to retry")
			assert.Equal(t, int64(2), requests.Load(), "SendHTTPRequest should send the request again after the gateway asks to retry")
			assert.Equal(t, 1, report.checks, "SendHTTPRequest should check the result once after the gateway asks to retry")
		})
	}

	for _, tc := range derivativesFailedResults {
		t.Run("zeroes the result for "+tc.name, func(t *testing.T) {
			t.Parallel()
			var resp *derivativesPartialResult
			err := newStatusServerExchange(t, tc.status, tc.body).GlobalDerivatives().SendHTTPRequest(t.Context(), derivativesNonMatchingEPL, "public/ticker", nil, &resp)
			tc.check(t, tc.body, err)
			assert.Nilf(t, resp, "SendHTTPRequest should leave no result for %s", tc.name)
		})
	}
}

// newRateLimitedServerExchange returns an exchange whose REST requests the handler serves and whose requester waits on
// the rate limits given. The exchange holds them too, as an exchange shares its limits with its requester, so the
// limits given count a wait on the exchange's limits as well as one on the requester's
func newRateLimitedServerExchange(t *testing.T, limits request.RateLimitDefinitions, handler http.HandlerFunc) *Exchange {
	t.Helper()
	ex := newTestServerExchange(t, handler)
	ex.rateLimits = limits
	request.WithLimiter(limits)(ex.Requester)
	require.NoError(t, ex.EnableRateLimiter(), "EnableRateLimiter must not error")
	return ex
}

// checkDerivativesHTTPAttemptLimits checks that each attempt of the requests send makes over HTTP is posted to the
// method's path with params and waits on the limits want counts, each once, before the server receives it: the
// non-matching limit, the ticker and order book limit and every other limit together. It checks the first attempt, the
// requester's retries of three 429s and the gateway's resends of four 10040s, the most of each a request is sent
// again, then a request it may not retry, and that a request waits on no limit once the requester stops limiting
// requests, as the engine's HTTP rate limiter switch does, nor on any once the server has received it
func checkDerivativesHTTPAttemptLimits(t *testing.T, method, params, result string, want [3]int, send func(context.Context, GlobalDerivativesAPI) error) {
	t.Helper()
	limits, admitted := newCountingDerivativesRateLimits()
	firstAttempts := request.DefaultMaxRetryAttempts + derivativesMaximumRequestAttempts
	var mu sync.Mutex
	var admittedAtAttempt [][3]int
	ex := newRateLimitedServerExchange(t, limits, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method, "each attempt should be posted")
		assert.Equal(t, "/api/v2/"+method, r.URL.Path, "each attempt should be sent to the method's path")
		if req, ok := readJSONRPC(t, r); ok {
			assert.Equal(t, method, req.Method, "each attempt should name the method")
			assert.JSONEq(t, params, string(req.Params), "each attempt should send the request's params")
		}
		mu.Lock()
		admittedAtAttempt = append(admittedAtAttempt, admitted())
		attempt := len(admittedAtAttempt)
		mu.Unlock()
		switch {
		case attempt <= request.DefaultMaxRetryAttempts:
			http.Error(w, "too many requests", http.StatusTooManyRequests)
		case attempt < firstAttempts:
			writeJSONRPC(t, w, `{"jsonrpc":"2.0","error":{"code":10040,"message":"retry"}}`)
		default:
			writeJSONRPC(t, w, result)
		}
	})
	attempts := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(admittedAtAttempt)
	}
	// A counting limit taken past its burst would wait an hour, which the deadline refuses at once
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	g := ex.GlobalDerivatives()
	require.NoErrorf(t, send(ctx, g), "%s must not error once the gateway answers", method)
	require.Equalf(t, firstAttempts, attempts(), "%s must be retried after each 429 and sent again after each 10040", method)
	require.NoErrorf(t, send(request.WithRetryNotAllowed(ctx), g), "%s must not error for a request it may not retry", method)
	require.Equalf(t, firstAttempts+1, attempts(), "%s must be sent once when it may not be retried", method)
	require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
	require.NoErrorf(t, send(ctx, g), "%s must not error once the requester stops limiting requests", method)
	require.Equalf(t, firstAttempts+2, attempts(), "%s must be sent once the requester stops limiting requests", method)
	wantAtAttempt := make([][3]int, firstAttempts+2)
	for i := range firstAttempts + 1 {
		wantAtAttempt[i] = [3]int{want[0] * (i + 1), want[1] * (i + 1), want[2] * (i + 1)}
	}
	wantAtAttempt[firstAttempts+1] = wantAtAttempt[firstAttempts]
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, wantAtAttempt, admittedAtAttempt, "each attempt should wait on its limits once before reaching the gateway, and on none once the requester stops limiting requests")
	assert.Equal(t, wantAtAttempt[firstAttempts+1], admitted(), "no request should wait on a limit once the gateway has received it")
}

func TestSendDerivativesHTTPRequest(t *testing.T) {
	t.Parallel()
	const instrument = "BTC_USDC-PERPETUAL"
	tickerResult := `{"jsonrpc":"2.0","result":{"instrument_name":"BTC_USDC-PERPETUAL","mark_price":95000}}`
	bookResult := `{"jsonrpc":"2.0","result":{"instrument_name":"BTC_USDC-PERPETUAL","bids":[[82429.8,1.323]],"asks":[[82429.9,5.1821]]}}`
	t.Run("waits on both limits before each attempt of a request on the ticker and order book limit", func(t *testing.T) {
		t.Parallel()
		checkDerivativesHTTPAttemptLimits(t, "public/ticker", `{"instrument_name":"BTC_USDC-PERPETUAL"}`, tickerResult, [3]int{1, 1, 0}, func(ctx context.Context, g GlobalDerivativesAPI) error {
			var resp *DerivativesTickerResponse
			return g.SendHTTPRequest(ctx, derivativesTickerOrderBookEPL, "public/ticker", &DerivativesInstrumentNameWireRequest{InstrumentName: instrument}, &resp)
		})
	})

	t.Run("waits on the ticker and order book limit for each of concurrent ticker and order book requests", func(t *testing.T) {
		t.Parallel()
		const interval = 100 * time.Millisecond
		limits := newRateLimits()
		limits[derivativesTickerOrderBookEPL] = request.NewWeightedRateLimitByDuration(interval)
		var requests atomic.Int64
		ex := newRateLimitedServerExchange(t, limits, func(w http.ResponseWriter, r *http.Request) {
			requests.Add(1)
			if req, ok := readJSONRPC(t, r); ok && req.Method == "public/ticker" {
				writeJSONRPC(t, w, tickerResult)
				return
			}
			writeJSONRPC(t, w, bookResult)
		})
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		g := ex.GlobalDerivatives()
		getTicker := func() error {
			_, err := g.GetTicker(ctx, instrument)
			return err
		}
		sends := []func() error{getTicker, getTicker, func() error {
			_, err := g.GetOrderBook(ctx, &DerivativesOrderBookRequest{InstrumentName: instrument, Depth: 1})
			return err
		}, func() error {
			_, err := g.GetOrderBookByInstrumentID(ctx, &DerivativesOrderBookByInstrumentIDRequest{InstrumentID: testMarketDataPerpetualID, Depth: 1})
			return err
		}}
		start := time.Now()
		var wg sync.WaitGroup
		for _, send := range sends {
			wg.Go(func() { assert.NoError(t, send(), "each concurrent request should not error") })
		}
		wg.Wait()
		assert.Equal(t, int64(len(sends)), requests.Load(), "each concurrent request should reach the gateway")
		// The limit admits one request at once and each other one an interval after the one before it
		assert.GreaterOrEqual(t, time.Since(start), time.Duration(len(sends)-1)*interval-time.Millisecond, "each concurrent request should wait for an admission of its own from the ticker and order book limit")
	})

	for _, tc := range []struct {
		name, method, params string
		send                 func(context.Context, GlobalDerivativesAPI) error
	}{
		{"GetTickersByCurrency", "public/tickers_by_currency", `{"currency":"USDC","kind":["future"]}`, func(ctx context.Context, g GlobalDerivativesAPI) error {
			_, err := g.GetTickersByCurrency(ctx, &DerivativesTickersByCurrencyRequest{Currency: currency.USDC, Kinds: []string{DerivativesKindFuture}})
			return err
		}},
		{"GetBookSummaryByInstrument", "public/get_book_summary_by_instrument", `{"instrument_name":"BTC_USDC-PERPETUAL"}`, func(ctx context.Context, g GlobalDerivativesAPI) error {
			_, err := g.GetBookSummaryByInstrument(ctx, instrument)
			return err
		}},
		{"GetBookSummaryByCurrency", "public/get_book_summary_by_currency", `{"currency":"USDC","kind":"future"}`, func(ctx context.Context, g GlobalDerivativesAPI) error {
			_, err := g.GetBookSummaryByCurrency(ctx, &DerivativesBookSummaryByCurrencyRequest{Currency: currency.USDC, Kind: DerivativesKindFuture})
			return err
		}},
	} {
		t.Run(tc.name+" waits on the non-matching limit alone before each attempt", func(t *testing.T) {
			t.Parallel()
			checkDerivativesHTTPAttemptLimits(t, tc.method, tc.params, `{"jsonrpc":"2.0","result":[{"instrument_name":"BTC_USDC-PERPETUAL","mark_price":95000}]}`, [3]int{1, 0, 0}, tc.send)
		})
	}

	for _, tc := range []struct {
		name string
		send func(context.Context, GlobalDerivativesAPI) error
	}{
		{"GetTicker", func(ctx context.Context, g GlobalDerivativesAPI) error {
			_, err := g.GetTicker(ctx, instrument)
			return err
		}},
		{"GetOrderBook", func(ctx context.Context, g GlobalDerivativesAPI) error {
			_, err := g.GetOrderBook(ctx, &DerivativesOrderBookRequest{InstrumentName: instrument, Depth: 1})
			return err
		}},
		{"GetOrderBookByInstrumentID", func(ctx context.Context, g GlobalDerivativesAPI) error {
			_, err := g.GetOrderBookByInstrumentID(ctx, &DerivativesOrderBookByInstrumentIDRequest{InstrumentID: testMarketDataPerpetualID, Depth: 1})
			return err
		}},
	} {
		for _, refusal := range derivativesRateLimitRefusals() {
			t.Run(tc.name+" sends no request when "+refusal.name, func(t *testing.T) {
				t.Parallel()
				limits, admitted := newCountingDerivativesRateLimits()
				var requests atomic.Int64
				ex := newRateLimitedServerExchange(t, limits, func(w http.ResponseWriter, _ *http.Request) {
					requests.Add(1)
					writeJSONRPC(t, w, tickerResult)
				})
				drainRateLimit(t, limits[refusal.limit])
				drained := admitted()
				ctx, cancel := context.WithTimeout(refusal.context(t.Context()), time.Minute)
				defer cancel()
				assert.ErrorIsf(t, tc.send(ctx, ex.GlobalDerivatives()), refusal.err, "%s should return the refusal when %s", tc.name, refusal.name)
				assert.Equalf(t, refusal.admitted, admittedSince(admitted, drained), "%s should wait on the limits before the refusing one and on none after it when %s", tc.name, refusal.name)
				assert.Zerof(t, requests.Load(), "%s should not send a request when %s", tc.name, refusal.name)
			})
		}
	}

	t.Run("sends a ticker request when the requester has no rate limits", func(t *testing.T) {
		t.Parallel()
		ex := newRateLimitedServerExchange(t, nil, func(w http.ResponseWriter, _ *http.Request) {
			writeJSONRPC(t, w, tickerResult)
		})
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		resp, err := ex.GlobalDerivatives().GetTicker(ctx, instrument)
		require.NoError(t, err, "GetTicker must not error when the requester has no rate limits")
		assert.Equal(t, instrument, resp.InstrumentName, "GetTicker should decode the ticker")
	})
}

func TestGlobalDerivativesSendAuthenticatedHTTPRequest(t *testing.T) {
	t.Parallel()
	var auths, refusals atomic.Int64
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/public/auth":
			testDerivativesAuthHandler(t, w, "fresh-token-"+strconv.FormatInt(auths.Add(1), 10))
		case "/api/v2/private/get_positions":
			switch r.Header.Get("Authorization") {
			case "Bearer " + testDerivativesAccessToken:
				// The cached token has been revoked, so the request is answered as the gateway answers it
				refusals.Add(1)
				writeJSONRPC(t, w, `{"jsonrpc":"2.0","error":{"code":13009,"message":"unauthorized","data":{"reason":"invalid_token"}}}`)
			case "Bearer fresh-token-1":
				writeJSONRPC(t, w, `{"jsonrpc":"2.0","result":[]}`)
			default:
				assert.Failf(t, "unexpected token", "header %q", r.Header.Get("Authorization"))
			}
		default:
			assert.Failf(t, "unexpected request", "path %s", r.URL.Path)
		}
	}))
	var positions []json.RawMessage
	require.NoError(t, ex.GlobalDerivatives().SendAuthenticatedHTTPRequest(t.Context(), derivativesNonMatchingEPL, "private/get_positions", nil, &positions), "SendAuthenticatedHTTPRequest must replace a refused token")
	assert.Equal(t, int64(1), refusals.Load(), "SendAuthenticatedHTTPRequest should send the cached token first")
	assert.Equal(t, int64(1), auths.Load(), "SendAuthenticatedHTTPRequest should exchange a JWT for one new token")
	token, ok := ex.derivativesToken.get(testAPIKey)
	require.True(t, ok, "the new token must be cached")
	assert.Equal(t, "fresh-token-1", token, "SendAuthenticatedHTTPRequest should cache the new token")
	require.NoError(t, ex.GlobalDerivatives().SendAuthenticatedHTTPRequest(t.Context(), derivativesNonMatchingEPL, "private/get_positions", nil, &positions), "SendAuthenticatedHTTPRequest must not error with the cached token")
	assert.Equal(t, int64(1), auths.Load(), "SendAuthenticatedHTTPRequest should reuse the cached token")

	// A token refused again after its replacement is reported, not replaced forever
	var replacements, refusedRequests atomic.Int64
	err := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v2/public/auth" {
			replacements.Add(1)
			testDerivativesAuthHandler(t, w, "refused-token")
			return
		}
		refusedRequests.Add(1)
		writeJSONRPC(t, w, `{"jsonrpc":"2.0","error":{"code":13009,"message":"unauthorized","data":{"reason":"invalid_token"}}}`)
	})).GlobalDerivatives().SendAuthenticatedHTTPRequest(t.Context(), derivativesNonMatchingEPL, "private/get_positions", nil, &positions)
	assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "SendAuthenticatedHTTPRequest should mark the failed authenticated request")
	derivativesErr, ok := errors.AsType[*DerivativesError](err)
	require.True(t, ok, "SendAuthenticatedHTTPRequest must return the error the gateway reports")
	assert.Equal(t, int64(derivativesErrorCodeUnauthorised), derivativesErr.Code, "SendAuthenticatedHTTPRequest should return the refusal")
	assert.Equal(t, int64(2), refusedRequests.Load(), "SendAuthenticatedHTTPRequest should send the request once with each token")
	assert.Equal(t, int64(1), replacements.Load(), "SendAuthenticatedHTTPRequest should replace a refused token once")

	// A failed token exchange fails the request as an authentication failure
	authErrEx := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		writeJSONRPC(t, w, `{"jsonrpc":"2.0","error":{"code":13004,"message":"invalid_credentials"}}`)
	}))
	authErrEx.derivativesToken.clear(testAPIKey, testDerivativesAccessToken)
	err = authErrEx.GlobalDerivatives().SendAuthenticatedHTTPRequest(t.Context(), derivativesNonMatchingEPL, "private/get_positions", nil, &positions)
	assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "SendAuthenticatedHTTPRequest should report a failed token exchange as an authentication failure")

	t.Run("sends a request the gateway asks to retry once when the context allows no retries", func(t *testing.T) {
		t.Parallel()
		var requests atomic.Int64
		retried := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/api/v2/private/get_positions", r.URL.Path, "SendAuthenticatedHTTPRequest should send the request with the cached token")
			requests.Add(1)
			writeJSONRPC(t, w, `{"jsonrpc":"2.0","error":{"code":10040,"message":"retry"}}`)
		}))
		var positions []json.RawMessage
		err := retried.GlobalDerivatives().SendAuthenticatedHTTPRequest(request.WithRetryNotAllowed(t.Context()), derivativesNonMatchingEPL, "private/get_positions", nil, &positions)
		derivativesErr, ok := errors.AsType[*DerivativesError](err)
		require.True(t, ok, "SendAuthenticatedHTTPRequest must return the error the gateway reports")
		assert.Equal(t, int64(derivativesErrorCodeRetry), derivativesErr.Code, "SendAuthenticatedHTTPRequest should return the gateway's request to retry")
		assert.Equal(t, int64(1), requests.Load(), "SendAuthenticatedHTTPRequest should send the request once when the context allows no retries")
	})

	t.Run("replaces a refused token once when the context allows no retries", func(t *testing.T) {
		t.Parallel()
		var auths, refusals, accepted atomic.Int64
		replaced := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/api/v2/public/auth":
				testDerivativesAuthHandler(t, w, "fresh-token-"+strconv.FormatInt(auths.Add(1), 10))
			case "/api/v2/private/get_positions":
				switch r.Header.Get("Authorization") {
				case "Bearer " + testDerivativesAccessToken:
					refusals.Add(1)
					writeJSONRPC(t, w, `{"jsonrpc":"2.0","error":{"code":13009,"message":"unauthorized","data":{"reason":"invalid_token"}}}`)
				case "Bearer fresh-token-1":
					accepted.Add(1)
					writeJSONRPC(t, w, `{"jsonrpc":"2.0","result":["BTC-PERPETUAL"]}`)
				default:
					assert.Failf(t, "unexpected token", "header %q", r.Header.Get("Authorization"))
					writeJSONRPC(t, w, `{"jsonrpc":"2.0","error":{"code":13009,"message":"unauthorized","data":{"reason":"invalid_token"}}}`)
				}
			default:
				assert.Failf(t, "unexpected request", "path %s", r.URL.Path)
			}
		}))
		var positions []string
		require.NoError(t, replaced.GlobalDerivatives().SendAuthenticatedHTTPRequest(request.WithRetryNotAllowed(t.Context()), derivativesNonMatchingEPL, "private/get_positions", nil, &positions), "SendAuthenticatedHTTPRequest must replace a refused token when the context allows no retries")
		assert.Equal(t, []string{"BTC-PERPETUAL"}, positions, "SendAuthenticatedHTTPRequest should decode the result of the request sent with the new token")
		assert.Equal(t, int64(1), refusals.Load(), "SendAuthenticatedHTTPRequest should send the refused token once")
		assert.Equal(t, int64(1), auths.Load(), "SendAuthenticatedHTTPRequest should replace the refused token once")
		assert.Equal(t, int64(1), accepted.Load(), "SendAuthenticatedHTTPRequest should send the request again with the new token")
	})

	t.Run("resends a request the gateway asks to retry", func(t *testing.T) {
		t.Parallel()
		var requests atomic.Int64
		retried := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/api/v2/private/get_positions", r.URL.Path, "SendAuthenticatedHTTPRequest should send the request with the cached token")
			if requests.Add(1) == 1 {
				writeJSONRPC(t, w, `{"jsonrpc":"2.0","error":{"code":10040,"message":"retry"}}`)
				return
			}
			writeJSONRPC(t, w, `{"jsonrpc":"2.0","result":["BTC-PERPETUAL"]}`)
		}))
		var positions []string
		require.NoError(t, retried.GlobalDerivatives().SendAuthenticatedHTTPRequest(t.Context(), derivativesNonMatchingEPL, "private/get_positions", nil, &positions), "SendAuthenticatedHTTPRequest must resend a request the gateway asks to retry")
		assert.Equal(t, []string{"BTC-PERPETUAL"}, positions, "SendAuthenticatedHTTPRequest should decode the result of the request it resends")
		assert.Equal(t, int64(2), requests.Load(), "SendAuthenticatedHTTPRequest should send the request again after the gateway asks to retry")
	})

	t.Run("returns only the error the gateway reports", func(t *testing.T) {
		t.Parallel()
		var resp *DerivativesPositionResponse
		err := newResponseServerExchange(t, `{"jsonrpc":"2.0","error":{"code":-32602,"message":"Invalid params"}}`).GlobalDerivatives().SendAuthenticatedHTTPRequest(t.Context(), derivativesNonMatchingEPL, "private/get_position", nil, &resp)
		derivativesErr, ok := errors.AsType[*DerivativesError](err)
		require.True(t, ok, "SendAuthenticatedHTTPRequest must return the error the gateway reports")
		assert.Equal(t, int64(-32602), derivativesErr.Code, "SendAuthenticatedHTTPRequest should return the error the gateway reports")
		assert.NotErrorIs(t, err, common.ErrNoResponse, "SendAuthenticatedHTTPRequest should not check the result the gateway's error leaves unset")
	})

	t.Run("returns a failure to replace a refused token", func(t *testing.T) {
		t.Parallel()
		var auths, refusals atomic.Int64
		failed := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/api/v2/public/auth" {
				auths.Add(1)
				writeJSONRPC(t, w, `{"jsonrpc":"2.0","result":null}`)
				return
			}
			refusals.Add(1)
			writeJSONRPC(t, w, `{"jsonrpc":"2.0","error":{"code":13009,"message":"unauthorized","data":{"reason":"invalid_token"}}}`)
		}))
		var positions []json.RawMessage
		err := failed.GlobalDerivatives().SendAuthenticatedHTTPRequest(t.Context(), derivativesNonMatchingEPL, "private/get_positions", nil, &positions)
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "SendAuthenticatedHTTPRequest should report a failed token replacement as an authentication failure")
		assert.ErrorIs(t, err, common.ErrNoResponse, "SendAuthenticatedHTTPRequest should return why the token replacement failed")
		assert.Equal(t, int64(1), refusals.Load(), "SendAuthenticatedHTTPRequest should send the refused token once")
		assert.Equal(t, int64(1), auths.Load(), "SendAuthenticatedHTTPRequest should ask for a new token once")
	})

	t.Run("returns no response for a result left out or null", func(t *testing.T) {
		t.Parallel()
		for _, body := range []string{`{"jsonrpc":"2.0"}`, `{"jsonrpc":"2.0","result":null}`} {
			var resp *DerivativesPositionResponse
			err := newResponseServerExchange(t, body).GlobalDerivatives().SendAuthenticatedHTTPRequest(t.Context(), derivativesNonMatchingEPL, "private/get_position", nil, &resp)
			assert.ErrorIsf(t, err, common.ErrNoResponse, "SendAuthenticatedHTTPRequest should return no response for %s", body)
			assert.NotErrorIsf(t, err, request.ErrAuthRequestFailed, "SendAuthenticatedHTTPRequest should send %s with the cached token", body)
		}
	})

	t.Run("returns no response for a result left out or null to a request sent with a new token", func(t *testing.T) {
		t.Parallel()
		for _, body := range []string{`{"jsonrpc":"2.0"}`, `{"jsonrpc":"2.0","result":null}`} {
			var auths, refusals, accepted atomic.Int64
			replaced := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/api/v2/public/auth":
					testDerivativesAuthHandler(t, w, "fresh-token-"+strconv.FormatInt(auths.Add(1), 10))
				case "/api/v2/private/get_position":
					if r.Header.Get("Authorization") == "Bearer "+testDerivativesAccessToken {
						refusals.Add(1)
						writeJSONRPC(t, w, `{"jsonrpc":"2.0","error":{"code":13009,"message":"unauthorized","data":{"reason":"invalid_token"}}}`)
						return
					}
					accepted.Add(1)
					writeJSONRPC(t, w, body)
				default:
					assert.Failf(t, "unexpected request", "path %s", r.URL.Path)
				}
			}))
			var resp *DerivativesPositionResponse
			err := replaced.GlobalDerivatives().SendAuthenticatedHTTPRequest(t.Context(), derivativesNonMatchingEPL, "private/get_position", nil, &resp)
			assert.ErrorIsf(t, err, common.ErrNoResponse, "SendAuthenticatedHTTPRequest should return no response for %s sent with a new token", body)
			assert.Equalf(t, int64(1), refusals.Load(), "SendAuthenticatedHTTPRequest should send the refused token once before %s", body)
			assert.Equalf(t, int64(1), auths.Load(), "SendAuthenticatedHTTPRequest should replace the refused token once before %s", body)
			assert.Equalf(t, int64(1), accepted.Load(), "SendAuthenticatedHTTPRequest should send the request with the new token once before %s", body)
		}
	})

	t.Run("returns a failure the result reports without sending the request again", func(t *testing.T) {
		t.Parallel()
		for _, code := range []int64{derivativesErrorCodeRetry, derivativesErrorCodeUnauthorised} {
			for _, passed := range gatewayCodeReportResults {
				var auths, requests atomic.Int64
				reported := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/api/v2/public/auth" {
						auths.Add(1)
						testDerivativesAuthHandler(t, w, "fresh-token")
						return
					}
					requests.Add(1)
					writeJSONRPC(t, w, `{"jsonrpc":"2.0","result":{}}`)
				}))
				report := &gatewayCodeReport{code: code}
				err := reported.GlobalDerivatives().SendAuthenticatedHTTPRequest(t.Context(), derivativesNonMatchingEPL, "private/buy", nil, passed.result(report))
				derivativesErr, ok := errors.AsType[*DerivativesError](err)
				require.Truef(t, ok, "SendAuthenticatedHTTPRequest must return the failure a result passed %s reports with code %d", passed.name, code)
				assert.Equalf(t, code, derivativesErr.Code, "SendAuthenticatedHTTPRequest should return the failure a result passed %s reports with code %d", passed.name, code)
				assert.NotErrorIsf(t, err, request.ErrAuthRequestFailed, "SendAuthenticatedHTTPRequest should not take the failure a result passed %s reports with code %d for a failed authentication", passed.name, code)
				assert.Equalf(t, int64(1), requests.Load(), "SendAuthenticatedHTTPRequest should not send a request again for a failure a result passed %s reports with code %d", passed.name, code)
				assert.Zerof(t, auths.Load(), "SendAuthenticatedHTTPRequest should keep its token for a failure a result passed %s reports with code %d", passed.name, code)
				assert.Equalf(t, 1, report.checks, "SendAuthenticatedHTTPRequest should check a result passed %s reporting code %d once", passed.name, code)
			}
		}
	})

	for _, refusal := range []struct {
		name string
		err  *DerivativesError
	}{
		{"asks to retry", &DerivativesError{Code: derivativesErrorCodeRetry, Message: "retry"}},
		{"refuses the token of", &DerivativesError{Code: derivativesErrorCodeUnauthorised, Message: "unauthorized"}},
	} {
		for _, passed := range gatewayCodeReportResults {
			t.Run("leaves a result passed "+passed.name+" to the attempt after one the gateway "+refusal.name, func(t *testing.T) {
				t.Parallel()
				var requests atomic.Int64
				refused := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if r.URL.Path == "/api/v2/public/auth" {
						testDerivativesAuthHandler(t, w, "fresh-token")
						return
					}
					if requests.Add(1) == 1 {
						body, err := json.Marshal(map[string]any{"jsonrpc": "2.0", "error": refusal.err})
						if assert.NoError(t, err, "Marshalling the refusal should not error") {
							writeJSONRPC(t, w, string(body))
						}
						return
					}
					writeJSONRPC(t, w, `{"jsonrpc":"2.0","result":{}}`)
				}))
				report := &gatewayCodeReport{code: 10004}
				err := refused.GlobalDerivatives().SendAuthenticatedHTTPRequest(t.Context(), derivativesNonMatchingEPL, "private/get_order_state", nil, passed.result(report))
				derivativesErr, ok := errors.AsType[*DerivativesError](err)
				require.True(t, ok, "SendAuthenticatedHTTPRequest must return the failure the result reports")
				assert.Equal(t, &DerivativesError{Code: 10004, Message: "reported by the result"}, derivativesErr, "SendAuthenticatedHTTPRequest should return the failure the result reports after the gateway's refusal")
				assert.Equal(t, int64(2), requests.Load(), "SendAuthenticatedHTTPRequest should send the request again after the gateway's refusal")
				assert.Equal(t, 1, report.checks, "SendAuthenticatedHTTPRequest should check the result once after the gateway's refusal")
			})
		}
	}

	for _, tc := range derivativesFailedResults {
		t.Run("zeroes the result for "+tc.name, func(t *testing.T) {
			t.Parallel()
			var resp *derivativesPartialResult
			err := newStatusServerExchange(t, tc.status, tc.body).GlobalDerivatives().SendAuthenticatedHTTPRequest(t.Context(), derivativesNonMatchingEPL, "private/get_order_state", nil, &resp)
			tc.check(t, tc.body, err)
			assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "SendAuthenticatedHTTPRequest should report the failure as an authenticated request's")
			assert.Nilf(t, resp, "SendAuthenticatedHTTPRequest should leave no result for %s", tc.name)
		})
	}
}

func TestGlobalDerivativesSendRequest(t *testing.T) {
	t.Parallel()
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v2/public/test":
			assert.Empty(t, r.Header.Get("Authorization"), "sendRequest should not send an access token for a public method")
			writeJSONRPC(t, w, `{"jsonrpc":"2.0","result":"public"}`)
		case "/api/v2/private/enable_cancel_on_disconnect":
			assert.Equal(t, "Bearer "+testDerivativesAccessToken, r.Header.Get("Authorization"), "sendRequest should send the access token for a private method")
			writeJSONRPC(t, w, `{"jsonrpc":"2.0","result":"private"}`)
		}
	}))
	for method, exp := range map[string]string{"public/test": "public", "private/enable_cancel_on_disconnect": "private"} {
		t.Run(method, func(t *testing.T) {
			t.Parallel()
			var result string
			require.NoError(t, ex.GlobalDerivatives().sendRequest(t.Context(), false, derivativesNonMatchingEPL, method, nil, &result), "sendRequest must not error")
			assert.Equal(t, exp, result, "sendRequest should decode the method's result")
		})
	}
	var result string
	err := newTestExchange(t).GlobalDerivatives().sendRequest(t.Context(), true, derivativesNonMatchingEPL, "public/test", nil, &result)
	assert.ErrorIs(t, err, websocket.ErrNotConnected, "sendRequest should send over the websocket when asked")

	for _, method := range []string{"public/set_heartbeat", "private/enable_cancel_on_disconnect"} {
		t.Run("sends the params of "+method, func(t *testing.T) {
			t.Parallel()
			ex, sent := newDerivativesTradingRequestsServer(t, `{"jsonrpc":"2.0","result":"ok"}`)
			var result string
			require.NoError(t, ex.GlobalDerivatives().sendRequest(t.Context(), false, derivativesNonMatchingEPL, method, &DerivativesHeartbeatWireRequest{Interval: 15}, &result), "sendRequest must not error")
			got := sent()
			require.Len(t, got, 1, "sendRequest must send one request")
			assert.JSONEq(t, `{"interval":15}`, string(got[0].Params), "sendRequest should send the params it is given")
		})
	}

	t.Run("returns a public method's result", func(t *testing.T) {
		t.Parallel()
		var resp *DerivativesTestConnectionResponse
		require.NoError(t, e.GlobalDerivatives().sendRequest(t.Context(), false, derivativesNonMatchingEPL, "public/test", nil, &resp), "sendRequest must not error")
		assert.NotEmpty(t, resp.Version, "sendRequest should decode the gateway's API version")
	})
}

func TestGlobalDerivativesSendOKRequest(t *testing.T) {
	t.Parallel()
	limits, admitted := newCountingDerivativesRateLimits()
	ex := newRateLimitedServerExchange(t, limits, func(w http.ResponseWriter, r *http.Request) {
		req, ok := readJSONRPC(t, r)
		if !ok {
			return
		}
		assertDerivativesHTTPRequest(t, r, req)
		switch req.Method {
		case "public/test":
			writeJSONRPC(t, w, `{"jsonrpc":"2.0","result":"ok"}`)
		case "public/set_heartbeat":
			assert.JSONEq(t, `{"interval":15}`, string(req.Params), "sendOKRequest should send the params")
			writeJSONRPC(t, w, `{"jsonrpc":"2.0","result":"ok"}`)
		default:
			writeJSONRPC(t, w, `{"jsonrpc":"2.0","result":"not ok"}`)
		}
	})
	params := &DerivativesHeartbeatWireRequest{Interval: derivativesHeartbeatInterval.Seconds()}
	assert.NoError(t, ex.GlobalDerivatives().sendOKRequest(t.Context(), false, "public/set_heartbeat", params), "sendOKRequest should accept an ok result")
	assert.Equal(t, [3]int{1, 0, 0}, admitted(), "sendOKRequest should wait on the non-matching limit alone")
	assert.NoError(t, ex.GlobalDerivatives().sendOKRequest(t.Context(), false, "public/test", nil), "sendOKRequest should accept an ok result of a method sent no params")
	err := ex.GlobalDerivatives().sendOKRequest(t.Context(), false, "private/enable_cancel_on_disconnect", nil)
	assert.ErrorIs(t, err, errDerivativesUnexpectedResult, "sendOKRequest should refuse any other result")
	assert.ErrorContains(t, err, `private/enable_cancel_on_disconnect returned "not ok"`, "sendOKRequest should name the method and the result it refuses")
	err = newUnavailableServerExchange(t).GlobalDerivatives().sendOKRequest(t.Context(), false, "public/set_heartbeat", params)
	assert.ErrorIs(t, err, request.ErrBadStatus, "sendOKRequest should return the request failure")
	err = newTestExchange(t).GlobalDerivatives().sendOKRequest(t.Context(), true, "private/enable_cancel_on_disconnect", nil)
	assert.ErrorIs(t, err, websocket.ErrNotConnected, "sendOKRequest should send over the websocket when asked")

	for name, result := range map[string]string{"a result in another case": "OK", "an empty result": ""} {
		t.Run("refuses "+name, func(t *testing.T) {
			t.Parallel()
			ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				writeJSONRPC(t, w, `{"jsonrpc":"2.0","result":"`+result+`"}`)
			}))
			assert.ErrorIs(t, ex.GlobalDerivatives().sendOKRequest(t.Context(), false, "public/set_heartbeat", params), errDerivativesUnexpectedResult, "sendOKRequest should accept the documented result alone")
		})
	}
	t.Run("sends over a connected websocket", func(t *testing.T) {
		t.Parallel()
		ex, venue := newDerivativesWebsocketTestExchange(t)
		// Every gateway connection asks for this interval once connected, so one the live tests share keeps its setting
		require.NoError(t, ex.GlobalDerivatives().sendOKRequest(t.Context(), true, "public/set_heartbeat", params), "sendOKRequest must not error over the websocket")
		if mockTests {
			assert.Eventually(t, func() bool { return len(venue.requestsFor("public/set_heartbeat")) == 3 }, 30*time.Second, time.Millisecond, "sendOKRequest should send one request beside the one each of the two connections sends")
		}
	})
}

func TestDerivativesRetry(t *testing.T) {
	t.Parallel()
	retry := &DerivativesError{Code: derivativesErrorCodeRetry, Message: "retry"}
	// Each case's context ends within a minute on its bubble's clock, and each callback but the already cancelled
	// case's bounds its calls, so a backoff or retry loop that goes wrong fails rather than running until go test's
	// timeout
	t.Run("retries a request the gateway asks to retry", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			var attempts int
			var sentAt []time.Duration
			start := time.Now()
			err := derivativesRetry(ctx, func() error {
				attempts++
				require.LessOrEqual(t, attempts, 3, "derivativesRetry must not send a request again once it succeeds")
				sentAt = append(sentAt, time.Since(start))
				if attempts < 3 {
					return retry
				}
				return nil
			})
			assert.NoError(t, err, "derivativesRetry should stop once a retried request succeeds")
			assert.Equal(t, 3, attempts, "derivativesRetry should retry a request the gateway asks to retry")
			assert.Equal(t, []time.Duration{0, 100 * time.Millisecond, 300 * time.Millisecond}, sentAt, "derivativesRetry should back off 100 ms, then 200 ms")
			assert.Equal(t, 300*time.Millisecond, time.Since(start), "derivativesRetry should return as the retried request succeeds")
		})
	})
	t.Run("gives up after its attempts", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			var attempts int
			var sentAt []time.Duration
			start := time.Now()
			err := derivativesRetry(ctx, func() error {
				attempts++
				require.LessOrEqual(t, attempts, derivativesMaximumRequestAttempts+1, "derivativesRetry must not send a request again past its attempts")
				sentAt = append(sentAt, time.Since(start))
				// Past the attempts the request succeeds, so a retry that loses its limit fails the checks below rather
				// than retrying until the deadline
				if attempts > derivativesMaximumRequestAttempts {
					return nil
				}
				return retry
			})
			assert.ErrorIs(t, err, retry, "derivativesRetry should return the last refusal")
			assert.Equal(t, derivativesMaximumRequestAttempts, attempts, "derivativesRetry should give up after its attempts")
			assert.Equal(t, []time.Duration{0, 100 * time.Millisecond, 300 * time.Millisecond, 600 * time.Millisecond, time.Second}, sentAt, "derivativesRetry should back off 100 ms more before each attempt")
			assert.Equal(t, time.Second, time.Since(start), "derivativesRetry should give up as its last attempt is refused")
		})
	})
	wrapped := func(err error) error { return fmt.Errorf("%w: %w", request.ErrAuthRequestFailed, err) }
	terminal := &DerivativesError{Code: 10001, Message: "error"}
	for _, tc := range []struct {
		name string
		// replies are the request's replies in turn, each given after latency
		replies []error
		latency time.Duration
		sentAt  []time.Duration
		took    time.Duration
	}{
		{
			name:    "returns the success of its last attempt",
			replies: []error{retry, retry, retry, retry, nil},
			sentAt:  []time.Duration{0, 100 * time.Millisecond, 300 * time.Millisecond, 600 * time.Millisecond, time.Second},
			took:    time.Second,
		},
		{
			name:    "returns the error of its last attempt",
			replies: []error{retry, retry, retry, retry, terminal},
			sentAt:  []time.Duration{0, 100 * time.Millisecond, 300 * time.Millisecond, 600 * time.Millisecond, time.Second},
			took:    time.Second,
		},
		{
			name:    "retries a refusal an authenticated request wraps until the request succeeds",
			replies: []error{wrapped(retry), nil},
			sentAt:  []time.Duration{0, 100 * time.Millisecond},
			took:    100 * time.Millisecond,
		},
		{
			name:    "returns a terminal refusal an authenticated request wraps as the request gave it",
			replies: []error{wrapped(retry), wrapped(terminal)},
			sentAt:  []time.Duration{0, 100 * time.Millisecond},
			took:    100 * time.Millisecond,
		},
		{
			name:    "returns the last refusal an authenticated request wraps once its attempts run out",
			replies: []error{wrapped(retry), wrapped(retry), wrapped(retry), wrapped(retry), wrapped(retry)},
			sentAt:  []time.Duration{0, 100 * time.Millisecond, 300 * time.Millisecond, 600 * time.Millisecond, time.Second},
			took:    time.Second,
		},
		{
			name:    "backs off from each refusal once it arrives",
			replies: []error{retry, nil},
			latency: 80 * time.Millisecond,
			sentAt:  []time.Duration{0, 180 * time.Millisecond},
			took:    260 * time.Millisecond,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				var attempts int
				var sentAt []time.Duration
				start := time.Now()
				err := derivativesRetry(ctx, func() error {
					attempts++
					require.LessOrEqual(t, attempts, len(tc.replies), "derivativesRetry must not send a request again past its last reply")
					sentAt = append(sentAt, time.Since(start))
					if tc.latency > 0 {
						time.Sleep(tc.latency)
					}
					return tc.replies[attempts-1]
				})
				if last := tc.replies[len(tc.replies)-1]; last == nil {
					assert.NoError(t, err, "derivativesRetry should return the success of its last attempt")
				} else {
					assert.Same(t, last, err, "derivativesRetry should return its last attempt's error as the request gave it")
				}
				assert.Equal(t, tc.sentAt, sentAt, "derivativesRetry should send each attempt once its backoff after the last refusal ends")
				assert.Equal(t, tc.took, time.Since(start), "derivativesRetry should return as the last reply arrives")
			})
		})
	}
	t.Run("sends once when the context allows no retries", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(request.WithRetryNotAllowed(t.Context()), time.Minute)
			defer cancel()
			var attempts int
			start := time.Now()
			err := derivativesRetry(ctx, func() error {
				attempts++
				require.Equal(t, 1, attempts, "derivativesRetry must not send a request again when the context allows no retries")
				return retry
			})
			assert.Same(t, retry, err, "derivativesRetry should return the gateway's refusal when the context allows no retries")
			assert.Equal(t, 1, attempts, "derivativesRetry should send the request once when the context allows no retries")
			assert.Zero(t, time.Since(start), "derivativesRetry should not wait when the context allows no retries")
		})
	})
	t.Run("returns any other error at once", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			var attempts int
			other := &DerivativesError{Code: 10001, Message: "error"}
			start := time.Now()
			assert.ErrorIs(t, derivativesRetry(ctx, func() error {
				attempts++
				require.Equal(t, 1, attempts, "derivativesRetry must not send a request again after any other error")
				return other
			}), other, "derivativesRetry should return any other error at once")
			assert.Equal(t, 1, attempts, "derivativesRetry should not retry any other error")
			assert.Zero(t, time.Since(start), "derivativesRetry should not wait before returning any other error")
		})
	})
	t.Run("stops waiting when the context ends", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			cancel()
			start := time.Now()
			assert.ErrorIs(t, derivativesRetry(ctx, func() error { return retry }), context.Canceled, "derivativesRetry should stop waiting when the context ends")
			assert.Zero(t, time.Since(start), "derivativesRetry should stop waiting at once when the context ends")
		})
	})
	t.Run("stops waiting when the context ends during a backoff", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			time.AfterFunc(50*time.Millisecond, cancel)
			var attempts int
			start := time.Now()
			assert.ErrorIs(t, derivativesRetry(ctx, func() error {
				attempts++
				require.Equal(t, 1, attempts, "derivativesRetry must not send a request again once the context ends")
				return retry
			}), context.Canceled, "derivativesRetry should stop waiting when the context ends during a backoff")
			assert.Equal(t, 50*time.Millisecond, time.Since(start), "derivativesRetry should stop waiting as the context ends")
		})
	})
}

func TestDerivativesQueryParams(t *testing.T) {
	t.Parallel()
	values, err := derivativesQueryParams(nil)
	require.NoError(t, err, "derivativesQueryParams must not error for nil params")
	assert.Empty(t, values, "derivativesQueryParams should send nothing for nil params")
	values, err = derivativesQueryParams(map[string]any{"instrument_name": "BTC-PERPETUAL", "start_timestamp": int64(1792368000000), "flag": true, "price": 0.5})
	require.NoError(t, err, "derivativesQueryParams must not error")
	assert.Equal(t, "flag=true&instrument_name=BTC-PERPETUAL&price=0.5&start_timestamp=1792368000000", values.Encode(), "derivativesQueryParams should send strings as they are and other values as JSON")
	_, err = derivativesQueryParams(make(chan int))
	assert.Error(t, err, "derivativesQueryParams should error for params that cannot be marshalled")
	_, err = derivativesQueryParams([]int{1})
	assert.Error(t, err, "derivativesQueryParams should error for params that are not an object")

	t.Run("returns no values for a typed nil request", func(t *testing.T) {
		t.Parallel()
		query, err := derivativesQueryParams((*DerivativesTradingViewChartDataWireRequest)(nil))
		require.NoError(t, err, "derivativesQueryParams must not error for a typed nil request")
		assert.Empty(t, query, "derivativesQueryParams should return no values for a typed nil request")
	})

	t.Run("errors for typed nil params that cannot be marshalled", func(t *testing.T) {
		t.Parallel()
		_, err := derivativesQueryParams(chan int(nil))
		assert.Error(t, err, "derivativesQueryParams should error for typed nil params that cannot be marshalled")
	})

	t.Run("keeps zero values", func(t *testing.T) {
		t.Parallel()
		query, err := derivativesQueryParams(&DerivativesTradingViewChartDataWireRequest{InstrumentName: "BTC-PERPETUAL", Resolution: "60"})
		require.NoError(t, err, "derivativesQueryParams must not error")
		assert.Equal(t, "end_timestamp=0&instrument_name=BTC-PERPETUAL&resolution=60&start_timestamp=0", query.Encode(), "derivativesQueryParams should keep zero timestamps")
	})

	t.Run("keeps strings as they are and integers exact", func(t *testing.T) {
		t.Parallel()
		query, err := derivativesQueryParams(&DerivativesTradingViewChartDataWireRequest{InstrumentName: "BTC+USD PERP", EndTimestamp: math.MaxUint64, Resolution: "60"})
		require.NoError(t, err, "derivativesQueryParams must not error")
		assert.Equal(t, "BTC+USD PERP", query.Get("instrument_name"), "derivativesQueryParams should keep a string as it is")
		assert.Equal(t, "18446744073709551615", query.Get("end_timestamp"), "derivativesQueryParams should keep an integer exact")
	})
}

func TestDerivativesAccessTokenLockRenewal(t *testing.T) {
	t.Parallel()
	t.Run("waits for the renewal under way to finish", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var tokens derivativesAccessToken
			release, err := tokens.lockRenewal(t.Context())
			require.NoError(t, err, "lockRenewal must not error with no renewal under way")
			locked := make(chan error, 1)
			go func() {
				releaseNext, err := tokens.lockRenewal(t.Context())
				if err == nil {
					defer releaseNext()
				}
				locked <- err
			}()
			synctest.Wait()
			assert.Empty(t, locked, "lockRenewal should wait while another renewal is under way")
			release()
			synctest.Wait()
			require.Len(t, locked, 1, "lockRenewal must stop waiting once the renewal under way is released")
			assert.NoError(t, <-locked, "lockRenewal should not error once the renewal under way is released")
		})
	})
	t.Run("stops waiting when the context ends", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var tokens derivativesAccessToken
			release, err := tokens.lockRenewal(t.Context())
			require.NoError(t, err, "lockRenewal must not error with no renewal under way")
			defer release()
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			releaseNext, err := tokens.lockRenewal(ctx)
			assert.ErrorIs(t, err, context.DeadlineExceeded, "lockRenewal should return the context's error when it ends before the renewal under way does")
			assert.Nil(t, releaseNext, "lockRenewal should return no release with an error")
		})
	})
	t.Run("returns the context's error rather than its cause", func(t *testing.T) {
		t.Parallel()
		var tokens derivativesAccessToken
		release, err := tokens.lockRenewal(t.Context())
		require.NoError(t, err, "lockRenewal must not error with no renewal under way")
		defer release()
		ctx, cancel := context.WithCancelCause(t.Context())
		cancel(errors.New("no longer needed"))
		releaseNext, err := tokens.lockRenewal(ctx)
		assert.ErrorIs(t, err, context.Canceled, "lockRenewal should return the context's error whatever cancelled it")
		assert.Nil(t, releaseNext, "lockRenewal should return no release with an error")
	})
	t.Run("takes no renewal for a context that has ended", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var tokens derivativesAccessToken
			ended, cancel := context.WithCancel(t.Context())
			cancel()
			// The renewal is free as well, and either is taken at random, so enough attempts meet both
			for range 100 {
				release, err := tokens.lockRenewal(ended)
				require.ErrorIs(t, err, context.Canceled, "lockRenewal must refuse a context that has ended")
				require.Nil(t, release, "lockRenewal must return no release with an error")
			}
			ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
			defer cancel()
			release, err := tokens.lockRenewal(ctx)
			require.NoError(t, err, "lockRenewal must leave the renewal free after refusing it")
			release()
		})
	})
}

func TestDerivativesAccessTokenGet(t *testing.T) {
	t.Parallel()
	var tokens derivativesAccessToken
	_, ok := tokens.get("key")
	assert.False(t, ok, "get should report no token for an unknown key")
	tokens.set("key", "token", time.Now().Add(time.Hour))
	token, ok := tokens.get("key")
	assert.True(t, ok, "get should return a cached token")
	assert.Equal(t, "token", token, "get should return the key's token")
	_, ok = tokens.get("other")
	assert.False(t, ok, "get should not return another key's token")
	tokens.set("Key", "other token", time.Now().Add(time.Hour))
	token, ok = tokens.get("Key")
	assert.True(t, ok, "get should return the token of a key with capitals")
	assert.Equal(t, "other token", token, "get should tell keys differing in case apart")
	tokens.set("key", "expiring", time.Now().Add(derivativesTokenRefreshMargin/2))
	token, ok = tokens.get("key")
	assert.False(t, ok, "get should not return a token about to expire")
	assert.Empty(t, token, "get should return nothing in place of a token about to expire")
	tokens.set("key", "token", time.Now().Add(time.Hour))
	token, ok = tokens.get("key")
	assert.True(t, ok, "get should return the token that replaces one about to expire")
	assert.Equal(t, "token", token, "get should return the token that replaces one about to expire")

	t.Run("returns a token until the refresh margin before it expires", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			// The bubble's clock starts on a whole second, where a time truncated to one would go unnoticed
			time.Sleep(time.Nanosecond)
			var tokens derivativesAccessToken
			tokens.set("key", "token", time.Now().Add(time.Hour))
			time.Sleep(time.Hour - derivativesTokenRefreshMargin)
			_, ok := tokens.get("key")
			assert.True(t, ok, "get should return a token the refresh margin before it expires")
			time.Sleep(time.Nanosecond)
			_, ok = tokens.get("key")
			assert.False(t, ok, "get should not return a token closer to expiring than the refresh margin")
		})
	})
}

func TestDerivativesAccessTokenSet(t *testing.T) {
	t.Parallel()
	var tokens derivativesAccessToken
	expires := time.Now().Add(time.Hour)
	tokens.set("key", "token", expires)
	tokens.set("other", "other token", expires.Add(time.Hour))
	exp := map[string]derivativesToken{"key": {token: "token", expires: expires}, "other": {token: "other token", expires: expires.Add(time.Hour)}}
	assert.Equal(t, exp, tokens.tokens, "set should cache each key's token until it expires")
	tokens.set("key", "renewed", expires.Add(time.Minute))
	exp["key"] = derivativesToken{token: "renewed", expires: expires.Add(time.Minute)}
	assert.Equal(t, exp, tokens.tokens, "set should replace the key's token alone")
	tokens.set("key", "renewed", expires.Add(2*time.Minute))
	exp["key"] = derivativesToken{token: "renewed", expires: expires.Add(2 * time.Minute)}
	assert.Equal(t, exp, tokens.tokens, "set should cache a token issued again until its later expiry")
	tokens.set("key", "shorter lived", expires.Add(-time.Minute))
	exp["key"] = derivativesToken{token: "shorter lived", expires: expires.Add(-time.Minute)}
	assert.Equal(t, exp, tokens.tokens, "set should replace a token with a later one that expires sooner")
}

func TestDerivativesAccessTokenClear(t *testing.T) {
	t.Parallel()
	var tokens derivativesAccessToken
	assert.NotPanics(t, func() { tokens.clear("key", "token") }, "clear should do nothing before a token is cached")
	tokens.set("key", "token", time.Now().Add(time.Hour))
	tokens.set("other", "token", time.Now().Add(time.Hour))
	tokens.clear("key", "older")
	_, ok := tokens.get("key")
	assert.True(t, ok, "clear should keep a token another request replaced")
	tokens.clear("key", "token")
	_, ok = tokens.get("key")
	assert.False(t, ok, "clear should drop the given token")
	assert.NotContains(t, tokens.tokens, "key", "clear should forget the key of the token it drops")
	_, ok = tokens.get("other")
	assert.True(t, ok, "clear should keep another key's token")
	tokens.clear("other", "Token")
	_, ok = tokens.get("other")
	assert.True(t, ok, "clear should tell tokens differing in case apart")
}

func TestDerivativesErrorError(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "code 13009: unauthorized {\"reason\":\"invalid_token\"}", (&DerivativesError{Code: 13009, Message: "unauthorized", Data: json.RawMessage(`{"reason":"invalid_token"}`)}).Error(), "Error should add the error's data")
	assert.Equal(t, "code -32601: Method not found", (&DerivativesError{Code: -32601, Message: "Method not found", Data: json.RawMessage(`null`)}).Error(), "Error should leave null data out")

	t.Run("adds nothing for an error sent without data", func(t *testing.T) {
		t.Parallel()
		var derivativesErr DerivativesError
		require.NoError(t, json.Unmarshal([]byte(`{"code":13009,"message":"unauthorized"}`), &derivativesErr), "Unmarshal must not error")
		assert.Equal(t, "code 13009: unauthorized", derivativesErr.Error(), "Error should add nothing to an error the gateway sent without data")
	})
}

func TestIsDerivativesPrivateMethod(t *testing.T) {
	t.Parallel()
	assert.True(t, isDerivativesPrivateMethod("private/buy"), "isDerivativesPrivateMethod should report a private method")
	assert.False(t, isDerivativesPrivateMethod("public/ticker"), "isDerivativesPrivateMethod should not report a public method")
}

func TestWebsocketAPI(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	assert.Same(t, ex, ex.WebsocketAPI().e, "WebsocketAPI should return methods calling the gateway through the exchange")
}

func TestWebsocketAPISendRequest(t *testing.T) {
	t.Parallel()
	if !mockTests {
		t.Skip("the mock gateway websocket records the requests sent; live tests have none")
	}
	ex, venue := newDerivativesWebsocketTestExchange(t)
	auth := venue.requestsFor(derivativesAuthMethod)
	require.Len(t, auth, 1, "the connection must authenticate once")
	var params DerivativesAuthWireRequest
	require.NoError(t, json.Unmarshal(auth[0].Params, &params), "the auth params must decode")
	jwt := verifyTestJWT(t, params.Token)
	assert.NotContains(t, jwt.Claims, "uri", "the websocket JWT should not be bound to a request")
	// The gateway's public streams and its private connection each ask for heartbeats
	assert.Eventually(t, func() bool { return len(venue.requestsFor("public/set_heartbeat")) == 2 }, 30*time.Second, time.Millisecond, "each gateway connection should ask for heartbeats")

	var result string
	require.NoError(t, ex.WebsocketAPI().SendRequest(t.Context(), derivativesNonMatchingEPL, "public/set_heartbeat", &DerivativesHeartbeatWireRequest{Interval: 30}, &result), "SendRequest must not error")
	assert.Equal(t, "ok", result, "SendRequest should decode the result")
	err := ex.WebsocketAPI().SendRequest(t.Context(), derivativesNonMatchingEPL, derivativesAuthMethod, &DerivativesAuthWireRequest{GrantType: "client_credentials"}, &result)
	derivativesErr, ok := errors.AsType[*DerivativesError](err)
	require.True(t, ok, "SendRequest must return the error the gateway reports")
	assert.Equal(t, int64(13004), derivativesErr.Code, "SendRequest should decode the error")

	unauthenticated, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
	err = unauthenticated.WebsocketAPI().SendRequest(t.Context(), derivativesNonMatchingEPL, "private/get_positions", nil, &result)
	assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "SendRequest should refuse a private method on an unauthenticated connection")
	err = newTestExchange(t).WebsocketAPI().SendRequest(t.Context(), derivativesNonMatchingEPL, "public/test", nil, &result)
	assert.Error(t, err, "SendRequest should error without a connection")
}

func TestWebsocketAPIConnection(t *testing.T) {
	t.Parallel()
	t.Run("errors when the websocket is not connected", func(t *testing.T) {
		t.Parallel()
		conn, err := newTestExchange(t).WebsocketAPI().connection(t.Context(), "public/test")
		assert.ErrorIs(t, err, websocket.ErrNotConnected, "connection should error when the websocket is not connected")
		assert.Nil(t, conn, "connection should return no connection with an error")
	})
	t.Run("returns the private connection for a public method", func(t *testing.T) {
		t.Parallel()
		ex, _ := newDerivativesWebsocketTestExchange(t)
		exp, err := ex.Websocket.GetConnection(derivativesPrivateConnection)
		require.NoError(t, err, "GetConnection must return the gateway's private connection")
		conn, err := ex.WebsocketAPI().connection(t.Context(), "public/test")
		require.NoError(t, err, "connection must not error for a public method")
		assert.Same(t, exp, conn, "connection should return the gateway's private connection")
	})
	t.Run("returns the private connection for a private method of its session's API key", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newDerivativesWebsocketTestExchange(t)
		exp, err := ex.Websocket.GetConnection(derivativesPrivateConnection)
		require.NoError(t, err, "GetConnection must return the gateway's private connection")
		conn, err := ex.WebsocketAPI().connection(t.Context(), "private/get_positions")
		require.NoError(t, err, "connection must not error for a private method of the session's API key")
		assert.Same(t, exp, conn, "connection should return the gateway's private connection")
		creds, err := ex.GetCredentials(t.Context())
		require.NoError(t, err, "GetCredentials must not error")
		for name, key := range map[string]string{"another API key": "organizations/other/apiKeys/other", "its API key in another case": strings.ToUpper(creds.Key)} {
			t.Run("refuses "+name, func(t *testing.T) {
				t.Parallel()
				refused, err := ex.WebsocketAPI().connection(accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: key, Secret: "other"}), "private/get_positions")
				assert.ErrorIs(t, err, errDerivativesWebsocketOtherAccount, "connection should refuse a private method of another API key")
				assert.Nil(t, refused, "connection should return no connection for another API key")
			})
		}
		conn, err = ex.WebsocketAPI().connection(context.WithValue(t.Context(), accounts.ContextCredentialsFlag, "unusable"), "private/get_positions")
		assert.ErrorIs(t, err, common.ErrTypeAssertFailure, "connection should refuse a private method without usable credentials")
		assert.Nil(t, conn, "connection should return no connection without usable credentials")
	})
	t.Run("refuses a private method on an unauthenticated connection", func(t *testing.T) {
		t.Parallel()
		ex, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
		conn, err := ex.WebsocketAPI().connection(t.Context(), "private/get_positions")
		assert.ErrorIs(t, err, errDerivativesWebsocketNotAuthenticated, "connection should refuse a private method on an unauthenticated connection")
		assert.Nil(t, conn, "connection should return no connection with an error")
		conn, err = ex.WebsocketAPI().connection(t.Context(), "public/test")
		require.NoError(t, err, "connection must not error for a public method on an unauthenticated connection")
		assert.NotNil(t, conn, "connection should return an unauthenticated connection for a public method")
	})
	t.Run("returns the connection for a public method without credentials", func(t *testing.T) {
		t.Parallel()
		ex, _ := newUnauthenticatedDerivativesWebsocketTestExchange(t)
		ex.SetCredentials(nil)
		ex.SkipAuthCheck = false
		_, err := ex.GetCredentials(t.Context())
		require.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "the exchange must have no credentials")
		conn, err := ex.WebsocketAPI().connection(t.Context(), "public/test")
		require.NoError(t, err, "connection must need no credentials for a public method")
		assert.NotNil(t, conn, "connection should return the connection for a public method without credentials")
	})
}

func TestWebsocketAPISendRequestOnConnection(t *testing.T) {
	t.Parallel()
	t.Run("decodes the result", func(t *testing.T) {
		t.Parallel()
		conn := &requestConnection{result: json.RawMessage(`"ok"`)}
		var result string
		require.NoError(t, newTestExchange(t).WebsocketAPI().sendRequestOnConnection(t.Context(), conn, derivativesNonMatchingEPL, "public/test", nil, &result), "sendRequestOnConnection must not error")
		assert.Equal(t, "ok", result, "sendRequestOnConnection should decode the result")
		require.Len(t, conn.requests, 1, "sendRequestOnConnection must send one request")
		assert.Equal(t, "public/test", conn.requests[0].Method, "sendRequestOnConnection should send the method")
	})
	t.Run("returns no response for a null result", func(t *testing.T) {
		t.Parallel()
		conn := &requestConnection{result: json.RawMessage(`null`)}
		var resp *DerivativesTickerResponse
		err := newTestExchange(t).WebsocketAPI().sendRequestOnConnection(t.Context(), conn, derivativesNonMatchingEPL, "public/ticker", nil, &resp)
		assert.ErrorIs(t, err, common.ErrNoResponse, "sendRequestOnConnection should return no response for a null result")
		assert.Len(t, conn.requests, 1, "sendRequestOnConnection should send a request answered with no response once")
	})
	t.Run("sends a request the gateway asks to retry once when the context allows no retries", func(t *testing.T) {
		t.Parallel()
		conn := &requestConnection{gatewayError: &DerivativesError{Code: derivativesErrorCodeRetry, Message: "retry"}}
		var result string
		err := newTestExchange(t).WebsocketAPI().sendRequestOnConnection(request.WithRetryNotAllowed(t.Context()), conn, derivativesNonMatchingEPL, "private/buy", nil, &result)
		derivativesErr, ok := errors.AsType[*DerivativesError](err)
		require.True(t, ok, "sendRequestOnConnection must return the error the gateway reports")
		assert.Equal(t, int64(derivativesErrorCodeRetry), derivativesErr.Code, "sendRequestOnConnection should return the gateway's request to retry")
		assert.Len(t, conn.requests, 1, "sendRequestOnConnection should send the request once when the context allows no retries")
	})
	t.Run("resends a request the gateway asks to retry", func(t *testing.T) {
		t.Parallel()
		ws := newTestExchange(t).WebsocketAPI()
		synctest.Test(t, func(t *testing.T) {
			conn := &requestConnection{gatewayError: &DerivativesError{Code: derivativesErrorCodeRetry, Message: "retry"}, gatewayErrors: 1, result: json.RawMessage(`"ok"`)}
			var result string
			require.NoError(t, ws.sendRequestOnConnection(t.Context(), conn, derivativesNonMatchingEPL, "private/buy", nil, &result), "sendRequestOnConnection must resend a request the gateway asks to retry")
			assert.Equal(t, "ok", result, "sendRequestOnConnection should decode the result of the request it resends")
			assert.Len(t, conn.requests, 2, "sendRequestOnConnection should send the request again after the gateway asks to retry")
		})
	})
	for _, passed := range gatewayCodeReportResults {
		t.Run("leaves a result passed "+passed.name+" to the attempt after one the gateway asks to retry", func(t *testing.T) {
			t.Parallel()
			ws := newTestExchange(t).WebsocketAPI()
			synctest.Test(t, func(t *testing.T) {
				conn := &requestConnection{gatewayError: &DerivativesError{Code: derivativesErrorCodeRetry, Message: "retry"}, gatewayErrors: 1, result: json.RawMessage(`{}`)}
				report := &gatewayCodeReport{code: 10004}
				err := ws.sendRequestOnConnection(t.Context(), conn, derivativesNonMatchingEPL, "private/get_order_state", nil, passed.result(report))
				derivativesErr, ok := errors.AsType[*DerivativesError](err)
				require.True(t, ok, "sendRequestOnConnection must return the failure the result reports")
				assert.Equal(t, &DerivativesError{Code: 10004, Message: "reported by the result"}, derivativesErr, "sendRequestOnConnection should return the failure the result reports after the gateway asks to retry")
				assert.Len(t, conn.requests, 2, "sendRequestOnConnection should send the request again after the gateway asks to retry")
				assert.Equal(t, 1, report.checks, "sendRequestOnConnection should check the result once after the gateway asks to retry")
			})
		})
	}
	for _, tc := range derivativesFailedResults {
		if tc.status != http.StatusOK {
			// A websocket response has no status
			continue
		}
		t.Run("zeroes the result for "+tc.name, func(t *testing.T) {
			t.Parallel()
			conn := &requestConnection{frame: json.RawMessage(tc.body)}
			var resp *derivativesPartialResult
			err := newTestExchange(t).WebsocketAPI().sendRequestOnConnection(t.Context(), conn, derivativesNonMatchingEPL, "private/get_order_state", nil, &resp)
			tc.check(t, tc.body, err)
			assert.Nilf(t, resp, "sendRequestOnConnection should leave no result for %s", tc.name)
			assert.Lenf(t, conn.requests, 1, "sendRequestOnConnection should send a request answered with %s once", tc.name)
		})
	}
	t.Run("returns only the error the gateway reports", func(t *testing.T) {
		t.Parallel()
		conn := &requestConnection{gatewayError: &DerivativesError{Code: -32602, Message: "Invalid params"}}
		var resp *DerivativesTickerResponse
		err := newTestExchange(t).WebsocketAPI().sendRequestOnConnection(t.Context(), conn, derivativesNonMatchingEPL, "public/ticker", nil, &resp)
		derivativesErr, ok := errors.AsType[*DerivativesError](err)
		require.True(t, ok, "sendRequestOnConnection must return the error the gateway reports")
		assert.Equal(t, int64(-32602), derivativesErr.Code, "sendRequestOnConnection should return the error the gateway reports")
		assert.NotErrorIs(t, err, common.ErrNoResponse, "sendRequestOnConnection should not check the result the gateway's error leaves unset")
	})
	t.Run("sends a request the gateway keeps asking to retry until its attempts run out", func(t *testing.T) {
		t.Parallel()
		ws := newTestExchange(t).WebsocketAPI()
		synctest.Test(t, func(t *testing.T) {
			conn := &requestConnection{gatewayError: &DerivativesError{Code: derivativesErrorCodeRetry, Message: "retry"}}
			var result string
			err := ws.sendRequestOnConnection(t.Context(), conn, derivativesNonMatchingEPL, "private/buy", nil, &result)
			derivativesErr, ok := errors.AsType[*DerivativesError](err)
			require.True(t, ok, "sendRequestOnConnection must return the error the gateway reports")
			assert.Equal(t, int64(derivativesErrorCodeRetry), derivativesErr.Code, "sendRequestOnConnection should return the gateway's last request to retry")
			assert.Len(t, conn.requests, derivativesMaximumRequestAttempts, "sendRequestOnConnection should send a request the gateway asks to retry until its attempts run out")
		})
	})
	for _, tc := range []struct {
		method string
		params any
		result string
	}{
		{"public/ticker", &DerivativesInstrumentNameWireRequest{InstrumentName: testMarketDataPerpetual}, `{"instrument_name":"BTC_USDC-PERPETUAL","mark_price":95000}`},
		{"public/get_order_book", &DerivativesOrderBookWireRequest{InstrumentName: testMarketDataPerpetual, Depth: 1}, `{"instrument_name":"BTC_USDC-PERPETUAL","bids":[[82429.8,1.323]],"asks":[[82429.9,5.1821]]}`},
		{"public/get_order_book_by_instrument_id", &DerivativesOrderBookByInstrumentIDWireRequest{InstrumentID: testMarketDataPerpetualID, Depth: 1}, `{"instrument_name":"BTC_USDC-PERPETUAL","bids":[[82429.8,1.323]],"asks":[[82429.9,5.1821]]}`},
	} {
		t.Run("waits on the non-matching limit before each "+tc.method+" attempt it sends on the ticker and order book limit", func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			synctest.Test(t, func(t *testing.T) {
				limits, admitted := newCountingDerivativesRateLimits()
				ex.rateLimits = limits
				type send struct {
					limit    request.EndpointLimit
					admitted [3]int
				}
				var sends []send
				conn := &requestConnection{gatewayError: &DerivativesError{Code: derivativesErrorCodeRetry, Message: "retry"}, gatewayErrors: derivativesMaximumRequestAttempts - 1, result: json.RawMessage(tc.result), sent: func(epl request.EndpointLimit) {
					sends = append(sends, send{epl, admitted()})
				}}
				ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
				defer cancel()
				var result json.RawMessage
				require.NoErrorf(t, ex.WebsocketAPI().sendRequestOnConnection(ctx, conn, derivativesTickerOrderBookEPL, tc.method, tc.params, &result), "sendRequestOnConnection must send a %s request the gateway asks to retry again until it answers", tc.method)
				want := make([]send, derivativesMaximumRequestAttempts)
				for i := range want {
					want[i] = send{derivativesTickerOrderBookEPL, [3]int{i + 1, 0, 0}}
				}
				assert.Equalf(t, want, sends, "each %s attempt should wait on the non-matching limit and be sent on the ticker and order book limit, which the connection waits on", tc.method)
				for _, req := range conn.requests {
					assert.Equalf(t, tc.method, req.Method, "each attempt should name %s", tc.method)
					assert.Equalf(t, tc.params, req.Params, "each %s attempt should send the request's params", tc.method)
				}
				assert.JSONEqf(t, tc.result, string(result), "sendRequestOnConnection should decode the %s result", tc.method)
			})
		})
		for _, refusal := range derivativesRateLimitRefusals() {
			// The fake connection sends without the wait on the ticker and order book limit a connection makes
			if refusal.limit != derivativesNonMatchingEPL {
				continue
			}
			t.Run("sends no "+tc.method+" request when "+refusal.name, func(t *testing.T) {
				t.Parallel()
				ex := newTestExchange(t)
				limits, admitted := newCountingDerivativesRateLimits()
				ex.rateLimits = limits
				drainRateLimit(t, limits[refusal.limit])
				drained := admitted()
				conn := &requestConnection{result: json.RawMessage(tc.result)}
				ctx, cancel := context.WithTimeout(refusal.context(t.Context()), time.Minute)
				defer cancel()
				var result json.RawMessage
				err := ex.WebsocketAPI().sendRequestOnConnection(ctx, conn, derivativesTickerOrderBookEPL, tc.method, tc.params, &result)
				assert.ErrorIsf(t, err, refusal.err, "sendRequestOnConnection should return the refusal of a %s request when %s", tc.method, refusal.name)
				assert.Equalf(t, refusal.admitted, admittedSince(admitted, drained), "sendRequestOnConnection should take no other limit for a %s request when %s", tc.method, refusal.name)
				assert.Emptyf(t, conn.requests, "sendRequestOnConnection should not send a %s request when %s", tc.method, refusal.name)
			})
		}
	}
	for _, tc := range []struct {
		method string
		params any
		result string
	}{
		{"public/tickers_by_currency", &DerivativesTickersByCurrencyWireRequest{Currency: "USDC", Kinds: []string{DerivativesKindFuture}}, `[{"instrument_name":"BTC_USDC-PERPETUAL","mark_price":95000}]`},
		{"public/get_book_summary_by_instrument", &DerivativesInstrumentNameWireRequest{InstrumentName: testMarketDataPerpetual}, `[{"instrument_name":"BTC_USDC-PERPETUAL","mark_price":95000}]`},
		{"public/get_book_summary_by_currency", &DerivativesBookSummaryByCurrencyWireRequest{Currency: "USDC", Kind: DerivativesKindFuture}, `[{"instrument_name":"BTC_USDC-PERPETUAL","mark_price":95000}]`},
		{"public/test", nil, `{"version":"1.2.26"}`},
	} {
		t.Run("sends "+tc.method+" on its own limit alone", func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			limits, admitted := newCountingDerivativesRateLimits()
			ex.rateLimits = limits
			var sentOn []request.EndpointLimit
			conn := &requestConnection{result: json.RawMessage(tc.result), sent: func(epl request.EndpointLimit) { sentOn = append(sentOn, epl) }}
			var result json.RawMessage
			require.NoErrorf(t, ex.WebsocketAPI().sendRequestOnConnection(t.Context(), conn, derivativesNonMatchingEPL, tc.method, tc.params, &result), "sendRequestOnConnection must not error for %s", tc.method)
			assert.Equalf(t, []request.EndpointLimit{derivativesNonMatchingEPL}, sentOn, "sendRequestOnConnection should send %s on its own limit", tc.method)
			assert.Equalf(t, [3]int{0, 0, 0}, admitted(), "sendRequestOnConnection should leave %s's own limit to the connection and wait on no other", tc.method)
		})
	}
	for _, tc := range []struct {
		name, method string
		send         func(context.Context, WebsocketAPI) error
	}{
		{"GetTicker", "public/ticker", func(ctx context.Context, w WebsocketAPI) error {
			_, err := w.GetTicker(ctx, testMarketDataPerpetual)
			return err
		}},
		{"GetOrderBook", "public/get_order_book", func(ctx context.Context, w WebsocketAPI) error {
			_, err := w.GetOrderBook(ctx, &DerivativesOrderBookRequest{InstrumentName: testMarketDataPerpetual, Depth: 5})
			return err
		}},
		{"GetOrderBookByInstrumentID", "public/get_order_book_by_instrument_id", func(ctx context.Context, w WebsocketAPI) error {
			_, err := w.GetOrderBookByInstrumentID(ctx, &DerivativesOrderBookByInstrumentIDRequest{InstrumentID: testMarketDataPerpetualID, Depth: 1})
			return err
		}},
	} {
		for _, refusal := range derivativesRateLimitRefusals() {
			t.Run(tc.name+" sends no request when "+refusal.name, func(t *testing.T) {
				t.Parallel()
				checkDerivativesWebsocketRefusal(t, tc.method, refusal, tc.send)
			})
		}
	}
	for _, tc := range []struct {
		name, method, params string
		send                 func(context.Context, WebsocketAPI) error
	}{
		{"GetTickersByCurrency", "public/tickers_by_currency", `{"currency":"USDC","kind":["future"],"depth":3}`, func(ctx context.Context, w WebsocketAPI) error {
			_, err := w.GetTickersByCurrency(ctx, testMarketDataTickersByCurrencyRequest())
			return err
		}},
		{"GetBookSummaryByInstrument", "public/get_book_summary_by_instrument", `{"instrument_name":"BTC_USDC-PERPETUAL"}`, func(ctx context.Context, w WebsocketAPI) error {
			_, err := w.GetBookSummaryByInstrument(ctx, testMarketDataPerpetual)
			return err
		}},
		{"GetBookSummaryByCurrency", "public/get_book_summary_by_currency", `{"currency":"USDC","kind":"future"}`, func(ctx context.Context, w WebsocketAPI) error {
			_, err := w.GetBookSummaryByCurrency(ctx, &DerivativesBookSummaryByCurrencyRequest{Currency: currency.USDC, Kind: DerivativesKindFuture})
			return err
		}},
	} {
		t.Run(tc.name+" waits on the non-matching limit alone before each attempt", func(t *testing.T) {
			t.Parallel()
			checkDerivativesWebsocketAttemptLimits(t, tc.method, tc.params, [3]int{1, 0, 0}, tc.send)
		})
	}
	t.Run("returns a failure the result reports without sending the request again", func(t *testing.T) {
		t.Parallel()
		ws := newTestExchange(t).WebsocketAPI()
		for _, passed := range gatewayCodeReportResults {
			conn := &requestConnection{result: json.RawMessage(`{}`)}
			report := &gatewayCodeReport{code: derivativesErrorCodeRetry}
			err := ws.sendRequestOnConnection(t.Context(), conn, derivativesNonMatchingEPL, "private/buy", nil, passed.result(report))
			derivativesErr, ok := errors.AsType[*DerivativesError](err)
			require.Truef(t, ok, "sendRequestOnConnection must return the failure a result passed %s reports", passed.name)
			assert.Equalf(t, int64(derivativesErrorCodeRetry), derivativesErr.Code, "sendRequestOnConnection should return the failure a result passed %s reports", passed.name)
			assert.Lenf(t, conn.requests, 1, "sendRequestOnConnection should not send a request again for a failure a result passed %s reports", passed.name)
			assert.Equalf(t, 1, report.checks, "sendRequestOnConnection should check a result passed %s once", passed.name)
		}
	})
}

func TestGlobalDerivativesAPIAccessToken(t *testing.T) {
	t.Parallel()

	t.Run("concurrent requests share one renewal", func(t *testing.T) {
		t.Parallel()
		var authCalls atomic.Int64
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			assert.NoError(t, err, "Reading the request body should not error")
			if strings.Contains(string(body), derivativesAuthMethod) {
				authCalls.Add(1)
				// A renewal in flight lets the other requests find the cache empty, as concurrent requests do
				time.Sleep(20 * time.Millisecond)
				_, err = w.Write([]byte(`{"jsonrpc":"2.0","result":{"access_token":"renewed","expires_in":900}}`))
				assert.NoError(t, err, "Writing the response should not error")
				return
			}
			assert.Equal(t, "Bearer renewed", r.Header.Get("Authorization"), "every request should carry the renewed access token")
			_, err = w.Write([]byte(`{"jsonrpc":"2.0","result":"ok"}`))
			assert.NoError(t, err, "Writing the response should not error")
		}))
		ex.derivativesToken.clear(testAPIKey, testDerivativesAccessToken)
		// A renewal that is never released fails the requests waiting for it rather than holding the test
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		var wg sync.WaitGroup
		start := make(chan struct{})
		for range 10 {
			wg.Go(func() {
				<-start
				var resp string
				assert.NoError(t, ex.GlobalDerivatives().SendAuthenticatedHTTPRequest(ctx, derivativesNonMatchingEPL, "private/get_positions", nil, &resp), "SendAuthenticatedHTTPRequest should not error")
			})
		}
		close(start)
		wg.Wait()
		require.EqualValues(t, 1, authCalls.Load(), "concurrent requests must share one public/auth")
	})

	t.Run("a request waiting on another renewal stops when its context ends", func(t *testing.T) {
		t.Parallel()
		entered, release := make(chan struct{}), make(chan struct{})
		var authCalls atomic.Int32
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if authCalls.Add(1) == 1 {
				close(entered)
				if !awaitRelease(t, r, release) {
					return
				}
			}
			writeJSONRPC(t, w, `{"jsonrpc":"2.0","result":{"access_token":"renewed","expires_in":900}}`)
		}))
		ex.derivativesToken.clear(testAPIKey, testDerivativesAccessToken)
		first := make(chan error, 1)
		go func() {
			_, _, err := ex.GlobalDerivatives().accessToken(t.Context())
			first <- err
		}()
		awaitClosed(t, entered, "the renewal must reach the gateway")
		// A request waiting for the renewal under way stops when its context ends
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		waited := make(chan error, 1)
		go func() {
			_, _, err := ex.GlobalDerivatives().accessToken(ctx)
			waited <- err
		}()
		select {
		case err := <-waited:
			assert.ErrorIs(t, err, context.Canceled, "accessToken should return its context's error while another renewal is under way")
		case <-time.After(30 * time.Second):
			assert.Fail(t, "accessToken should stop waiting for another renewal once its context ends")
		}
		close(release)
		select {
		case err := <-first:
			require.NoError(t, err, "the renewal under way must complete")
		case <-time.After(30 * time.Second):
			require.FailNow(t, "the renewal under way must complete")
		}
		assert.EqualValues(t, 1, authCalls.Load(), "the request whose context ended should not renew the token")
		_, token, err := ex.GlobalDerivatives().accessToken(t.Context())
		require.NoError(t, err, "accessToken must not error once a token is renewed")
		assert.Equal(t, "renewed", token, "accessToken should return the renewed token")
		assert.EqualValues(t, 1, authCalls.Load(), "accessToken should reuse the renewed token")
	})

	t.Run("a failed renewal lets the next request renew", func(t *testing.T) {
		t.Parallel()
		var authCalls atomic.Int32
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if authCalls.Add(1) == 1 {
				writeJSONRPC(t, w, `{"jsonrpc":"2.0","error":{"code":13004,"message":"invalid_credentials"}}`)
				return
			}
			writeJSONRPC(t, w, `{"jsonrpc":"2.0","result":{"access_token":"renewed","expires_in":900}}`)
		}))
		ex.derivativesToken.clear(testAPIKey, testDerivativesAccessToken)
		_, _, err := ex.GlobalDerivatives().accessToken(t.Context())
		require.ErrorIs(t, err, request.ErrAuthRequestFailed, "accessToken must return the refused renewal's error")
		// The failed renewal releases its turn, so the next request renews rather than waiting for it
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		_, token, err := ex.GlobalDerivatives().accessToken(ctx)
		require.NoError(t, err, "accessToken must renew the token after a failed renewal")
		assert.Equal(t, "renewed", token, "accessToken should return the renewed token")
		assert.EqualValues(t, 2, authCalls.Load(), "accessToken should renew once for each request")
	})

	t.Run("refuses a token whose lifetime is longer than a duration holds", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeJSONRPC(t, w, `{"jsonrpc":"2.0","result":{"access_token":"lasting","expires_in":18446744073709551615}}`)
		}))
		ex.derivativesToken.clear(testAPIKey, testDerivativesAccessToken)
		_, _, err := ex.GlobalDerivatives().accessToken(t.Context())
		require.ErrorIs(t, err, request.ErrAuthRequestFailed, "accessToken must refuse a lifetime longer than a duration holds")
		_, ok := ex.derivativesToken.get(testAPIKey)
		assert.False(t, ok, "accessToken should not keep a token whose lifetime it cannot hold")
	})

	t.Run("caches a token for the lifetime issued", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, expiresIn string
			lifetime        time.Duration
		}{
			{"an hour", "3600", time.Hour},
			{"15 minutes", "900", 15 * time.Minute},
			{"a fractional lifetime", "1800.75", 30*time.Minute + 750*time.Millisecond},
			{"a quoted lifetime", `"1800"`, 30 * time.Minute},
			{"no lifetime", "0", 0},
			{"a negative lifetime", "-1", -time.Second},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
					writeJSONRPC(t, w, `{"jsonrpc":"2.0","result":{"access_token":"issued","expires_in":`+tc.expiresIn+`}}`)
				}))
				ex.derivativesToken.clear(testAPIKey, testDerivativesAccessToken)
				before := time.Now()
				_, token, err := ex.GlobalDerivatives().accessToken(t.Context())
				after := time.Now()
				require.NoError(t, err, "accessToken must not error")
				assert.Equal(t, "issued", token, "accessToken should return the token issued")
				ex.derivativesToken.m.Lock()
				cached, ok := ex.derivativesToken.tokens[testAPIKey]
				ex.derivativesToken.m.Unlock()
				require.True(t, ok, "accessToken must cache the token issued")
				assert.Equal(t, "issued", cached.token, "accessToken should cache the token issued")
				assert.False(t, cached.expires.Before(before.Add(tc.lifetime)), "accessToken should cache the token until its lifetime ends")
				assert.False(t, cached.expires.After(after.Add(tc.lifetime)), "accessToken should cache the token no longer than its lifetime")
				_, reusable := ex.derivativesToken.get(testAPIKey)
				assert.Equal(t, tc.lifetime >= derivativesTokenRefreshMargin, reusable, "accessToken should let later requests reuse only a token lasting beyond the refresh margin")
			})
		}
	})

	t.Run("keeps a token lasting 9223372036 seconds, the most whole seconds a duration holds", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeJSONRPC(t, w, `{"jsonrpc":"2.0","result":{"access_token":"lasting","expires_in":9223372036}}`)
		}))
		ex.derivativesToken.clear(testAPIKey, testDerivativesAccessToken)
		_, token, err := ex.GlobalDerivatives().accessToken(t.Context())
		require.NoError(t, err, "accessToken must accept the most whole seconds a duration holds")
		assert.Equal(t, "lasting", token, "accessToken should return the token issued")
		token, ok := ex.derivativesToken.get(testAPIKey)
		assert.True(t, ok, "accessToken should keep a token lasting the most whole seconds a duration holds")
		assert.Equal(t, "lasting", token, "accessToken should keep the token issued")
		ex.derivativesToken.m.Lock()
		cached := ex.derivativesToken.tokens[testAPIKey]
		ex.derivativesToken.m.Unlock()
		assert.Greater(t, time.Until(cached.expires), 9223372036*time.Second-time.Hour, "accessToken should cache the token for its whole lifetime")
	})

	t.Run("refuses a token lasting 9223372037 seconds, past what a duration holds", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			writeJSONRPC(t, w, `{"jsonrpc":"2.0","result":{"access_token":"lasting","expires_in":9223372037}}`)
		}))
		ex.derivativesToken.clear(testAPIKey, testDerivativesAccessToken)
		_, token, err := ex.GlobalDerivatives().accessToken(t.Context())
		require.ErrorIs(t, err, request.ErrAuthRequestFailed, "accessToken must refuse a lifetime longer than a duration holds")
		assert.Empty(t, token, "accessToken should return no token for a lifetime it cannot hold")
		ex.derivativesToken.m.Lock()
		_, ok := ex.derivativesToken.tokens[testAPIKey]
		ex.derivativesToken.m.Unlock()
		assert.False(t, ok, "accessToken should cache no token whose lifetime it cannot hold")
	})
}

func TestDerivativesTimesRefused(t *testing.T) { //nolint:tparallel // the cases share their times, g, its server and timeRange in order
	t.Parallel()
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Failf(t, "a request with a time no timestamp param can hold should not be sent", "requested %s", r.URL.Path)
		http.NotFound(w, r)
	}))
	g := ex.GlobalDerivatives()
	// start and end are a window's times and at the only time of a call that takes one
	var start, end, at time.Time
	timeRange := &DerivativesInstrumentTimeRangeRequest{InstrumentName: "BTC-PERPETUAL"}
	calls := map[string]func() error{
		"GetFundingRateHistory": func() error { _, err := g.GetFundingRateHistory(t.Context(), timeRange); return err },
		"GetFundingRateValue":   func() error { _, err := g.GetFundingRateValue(t.Context(), timeRange); return err },
		"GetMarkPriceHistory":   func() error { _, err := g.GetMarkPriceHistory(t.Context(), timeRange); return err },
		"GetLastSettlementsByCurrency": func() error {
			_, err := g.GetLastSettlementsByCurrency(t.Context(), &DerivativesLastSettlementsByCurrencyRequest{Currency: currency.BTC, SearchStartTime: at})
			return err
		},
		"GetLastSettlementsByInstrument": func() error {
			_, err := g.GetLastSettlementsByInstrument(t.Context(), &DerivativesLastSettlementsByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", SearchStartTime: at})
			return err
		},
		"GetLastTradesByCurrency": func() error {
			_, err := g.GetLastTradesByCurrency(t.Context(), &DerivativesLastTradesByCurrencyRequest{Currency: currency.BTC, StartTime: start, EndTime: end})
			return err
		},
		"GetLastTradesByCurrencyAndTime": func() error {
			_, err := g.GetLastTradesByCurrencyAndTime(t.Context(), &DerivativesLastTradesByCurrencyAndTimeRequest{Currency: currency.BTC, StartTime: start, EndTime: end})
			return err
		},
		"GetLastTradesByInstrument": func() error {
			_, err := g.GetLastTradesByInstrument(t.Context(), &DerivativesLastTradesByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", StartTime: start, EndTime: end})
			return err
		},
		"GetLastTradesByInstrumentAndTime": func() error {
			_, err := g.GetLastTradesByInstrumentAndTime(t.Context(), &DerivativesLastTradesByInstrumentAndTimeRequest{InstrumentName: "BTC-PERPETUAL", StartTime: start, EndTime: end})
			return err
		},
		"GetTradingViewChartData": func() error {
			_, err := g.GetTradingViewChartData(t.Context(), &DerivativesTradingViewChartDataRequest{InstrumentName: "BTC-PERPETUAL", StartTime: start, EndTime: end, Resolution: kline.OneHour})
			return err
		},
		"GetVolatilityIndexData": func() error {
			_, err := g.GetVolatilityIndexData(t.Context(), &DerivativesVolatilityIndexDataRequest{Currency: currency.BTC, StartTime: start, EndTime: end, Resolution: kline.OneHour})
			return err
		},
		"GetTransactionLog": func() error {
			_, err := g.GetTransactionLog(t.Context(), &DerivativesGetTransactionLogRequest{Currency: currency.BTC, StartTime: start, EndTime: end})
			return err
		},
		"GetAnnouncements": func() error {
			_, err := g.GetAnnouncements(t.Context(), &DerivativesGetAnnouncementsRequest{StartTime: at})
			return err
		},
		"Buy": func() error {
			_, err := g.Buy(t.Context(), &DerivativesOrderRequest{InstrumentName: "BTC-PERPETUAL", Amount: 10, Type: DerivativesOrderTypeLimit, Price: 80000, ValidUntil: at})
			return err
		},
		"EditOrder": func() error {
			_, err := g.EditOrder(t.Context(), &DerivativesEditOrderRequest{OrderID: "1", Amount: 10, Price: 80000, ValidUntil: at})
			return err
		},
		"EditOrderByLabel": func() error {
			_, err := g.EditOrderByLabel(t.Context(), &DerivativesEditOrderByLabelRequest{Label: "l", InstrumentName: "BTC-PERPETUAL", Amount: 10, Price: 80000, ValidUntil: at})
			return err
		},
		"GetSettlementHistoryByCurrency": func() error {
			_, err := g.GetSettlementHistoryByCurrency(t.Context(), &DerivativesSettlementHistoryByCurrencyRequest{Currency: currency.BTC, SearchStartTime: at})
			return err
		},
		"GetSettlementHistoryByInstrument": func() error {
			_, err := g.GetSettlementHistoryByInstrument(t.Context(), &DerivativesSettlementHistoryByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", SearchStartTime: at})
			return err
		},
		"GetUserTradesByCurrency": func() error {
			_, err := g.GetUserTradesByCurrency(t.Context(), &DerivativesUserTradesByCurrencyRequest{Currency: currency.BTC, StartTime: start, EndTime: end})
			return err
		},
		"GetUserTradesByCurrencyAndTime": func() error {
			_, err := g.GetUserTradesByCurrencyAndTime(t.Context(), &DerivativesUserTradesByCurrencyAndTimeRequest{Currency: currency.BTC, StartTime: start, EndTime: end})
			return err
		},
		"GetUserTradesByInstrument": func() error {
			_, err := g.GetUserTradesByInstrument(t.Context(), &DerivativesUserTradesByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", StartTime: start, EndTime: end})
			return err
		},
		"GetUserTradesByInstrumentAndTime": func() error {
			_, err := g.GetUserTradesByInstrumentAndTime(t.Context(), &DerivativesUserTradesByInstrumentAndTimeRequest{InstrumentName: "BTC-PERPETUAL", StartTime: start, EndTime: end})
			return err
		},
	}
	valid, before, tooLate := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), time.UnixMilli(-1), time.UnixMilli(math.MaxInt64).Add(time.Millisecond)
	// Each case sets the times its calls share, so the calls run one at a time
	for _, tc := range []struct {
		name           string
		start, end, at time.Time
		err            error
	}{
		{"before 1970", before, valid, before, common.ErrTimeBeforeUnixEpoch},
		{"too late for a timestamp", valid, tooLate, tooLate, common.ErrTimeTooLate},
	} {
		start, end, at = tc.start, tc.end, tc.at
		timeRange.StartTime, timeRange.EndTime = start, end
		for name, call := range calls {
			t.Run(subtestName(name)+" "+tc.name, func(t *testing.T) {
				assert.ErrorIsf(t, call(), tc.err, "%s should refuse a time %s", name, tc.name)
			})
		}
	}
}

func TestDerivativesRequestID(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	first, second := ex.derivativesRequestID(), ex.derivativesRequestID()
	assert.Positive(t, first, "derivativesRequestID should count up from one")
	assert.Equal(t, first+1, second, "derivativesRequestID should give each request the next ID")
}
