package deribit

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"reflect"
	"strconv"
	"strings"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/crypto"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/nonce"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
)

const (
	apiURL              = "https://www.deribit.com"
	testnetAPIURL       = "https://test.deribit.com"
	websocketURL        = "wss://www.deribit.com/ws/api/v2"
	testnetWebsocketURL = "wss://test.deribit.com/ws/api/v2"

	apiPath             = "/api/v2/"
	jsonRPCVersion      = "2.0"
	privateMethodPrefix = "private/"
	resultOK            = "ok"

	// errorCodeRetry asks the client to send the request again, as Deribit could not process it yet
	errorCodeRetry = 10040
	// errorCodeOrderNotFound reports that no order has the ID or label a request names
	errorCodeOrderNotFound = 10004
	// maximumRequestAttempts bounds how often a request Deribit asks to retry, or a book subscription Deribit refuses to
	// renew, is sent
	maximumRequestAttempts = 5
)

var (
	errInstrumentNameRequired    = errors.New("instrument name is required")
	errOrderIDRequired           = errors.New("order ID is required")
	errLabelRequired             = errors.New("label is required")
	errInvalidKind               = errors.New("invalid instrument kind")
	errInvalidDirection          = errors.New("invalid direction")
	errInvalidAmount             = errors.New("amount must be greater than zero")
	errInvalidCount              = errors.New("invalid count")
	errUnexpectedResult          = errors.New("unexpected result")
	errWebsocketNotAuthenticated = errors.New("websocket connection is not authenticated")
)

// SendHTTPRequest sends an unauthenticated JSON-RPC request for a public method and decodes the reply's result into
// result when one is given; a successful reply's missing or null result then returns common.ErrNoResponse, except that
// a null leaves a list as it was
func (e *Exchange) SendHTTPRequest(ctx context.Context, epl request.EndpointLimit, method string, params, result any) error {
	return e.sendHTTPRequest(ctx, epl, method, params, result, nil)
}

// SendAuthenticatedHTTPRequest sends a JSON-RPC request signed with the configured credentials and decodes its result as
// SendHTTPRequest does
func (e *Exchange) SendAuthenticatedHTTPRequest(ctx context.Context, epl request.EndpointLimit, method string, params, result any) error {
	creds, err := e.GetCredentials(ctx)
	if err != nil {
		return fmt.Errorf("%w: %w", request.ErrAuthRequestFailed, err)
	}
	return e.sendHTTPRequest(ctx, epl, method, params, result, creds)
}

// sendHTTPRequest posts a JSON-RPC request to the method's path, signing it when credentials are given, and returns the
// error object Deribit sends in place of a result
func (e *Exchange) sendHTTPRequest(ctx context.Context, epl request.EndpointLimit, method string, params, result any, creds *accounts.Credentials) error {
	endpoint, err := e.API.Endpoints.GetURL(exchange.RestFutures)
	if err != nil {
		return err
	}
	if creds != nil {
		if params, err = authorisedParams(ctx, params); err != nil {
			return err
		}
	}
	body, err := json.Marshal(&JSONRPCRequest{JSONRPC: jsonRPCVersion, Method: method, Params: params})
	if err != nil {
		return err
	}
	path := apiPath + method
	requestType := request.AuthType(request.UnauthenticatedRequest)
	if creds != nil {
		requestType = request.AuthenticatedRequest
	}
	// The HTTP client's transport can send requests of its own with the context it is given, whose attempts must not count
	// among this request's
	sendCtx := context.WithValue(ctx, requestAttemptsKey{}, nil)
	if !resendable(method) {
		// Deribit may have carried out a request whose response timed out, so the requester must not send it again;
		// retryRequest still does when Deribit answers that it did not process the request, unless the caller's
		// context allows no retries
		sendCtx = request.WithRetryNotAllowed(sendCtx)
	}
	limits := attemptRateLimits(epl)
	return retryRequest(ctx, func() error {
		resp := &jsonRPCReply{result: result, private: creds != nil}
		err := e.SendPayload(sendCtx, limits[0], func() (*request.Item, error) {
			// The requester calls this for each attempt it sends, its own resends included, once the first limit has
			// admitted the attempt
			if err := e.initiateRateLimits(sendCtx, limits[1:]); err != nil {
				return nil, err
			}
			return e.httpRequestItem(endpoint, path, body, resp, creds)
		}, requestType)
		// Deribit answers a failed request with an error status, so its error object explains the failure better; an
		// authenticated request's failure is still reported as one, as the requester reports it
		if resp.Error != nil {
			if creds != nil {
				return fmt.Errorf("%w: %w", request.ErrAuthRequestFailed, resp.Error)
			}
			return resp.Error
		}
		if err != nil {
			return err
		}
		return resp.resultError()
	})
}

// httpRequestItem returns the item posting a JSON-RPC body to an endpoint's path, signed when credentials are given; a
// signed item is nonce enabled, as taking its nonce already holds the requester's timed lock, which the requester would
// otherwise wait out before sending it
func (e *Exchange) httpRequestItem(endpoint, path string, body []byte, result any, creds *accounts.Credentials) (*request.Item, error) {
	headers := map[string]string{"Content-Type": "application/json"}
	if creds != nil {
		authorisation, err := signHTTPRequest(creds, path, body, time.Now(), e.Requester.GetNonce(nonce.UnixNano).String())
		if err != nil {
			return nil, err
		}
		headers["Authorization"] = authorisation
	}
	return &request.Item{
		Method:                 http.MethodPost,
		Path:                   endpoint + path,
		Headers:                headers,
		Body:                   bytes.NewReader(body),
		Result:                 result,
		NonceEnabled:           creds != nil,
		Verbose:                e.Verbose,
		HTTPDebugging:          e.HTTPDebugging,
		HTTPRecording:          e.HTTPRecording,
		HTTPMockDataSliceLimit: e.HTTPMockDataSliceLimit,
	}, nil
}

// sendHTTPQueryRequest sends a public, non-matching engine method as an HTTP GET request with its params in the query
// string, and decodes its result
func (e *Exchange) sendHTTPQueryRequest(ctx context.Context, method string, params url.Values, result any) error {
	endpoint, err := e.API.Endpoints.GetURL(exchange.RestFutures)
	if err != nil {
		return err
	}
	path := common.EncodeURLValues(endpoint+apiPath+method, params)
	return retryRequest(ctx, func() error {
		resp := &jsonRPCReply{result: result}
		err := e.SendPayload(ctx, nonMatchingEPL, func() (*request.Item, error) {
			return &request.Item{
				Method:                 http.MethodGet,
				Path:                   path,
				Result:                 resp,
				Verbose:                e.Verbose,
				HTTPDebugging:          e.HTTPDebugging,
				HTTPRecording:          e.HTTPRecording,
				HTTPMockDataSliceLimit: e.HTTPMockDataSliceLimit,
			}, nil
		}, request.UnauthenticatedRequest)
		// Deribit answers a failed request with an error status, so its error object explains the failure better
		if resp.Error != nil {
			return resp.Error
		}
		if err != nil {
			return err
		}
		return resp.resultError()
	})
}

// jsonRPCReply decodes a reply's envelope and then its result into the caller's result, so a result that does not
// decode fails the request as any other reply that does not decode does; a private method's result can be the security
// key challenge Deribit sends in its place
type jsonRPCReply struct {
	JSONRPCResponse
	result    any
	private   bool
	challenge *SecurityKeyChallengeError
}

// UnmarshalJSON decodes the envelope and then its result, unless the result is missing or null, which leaves the
// caller's result as it was
func (r *jsonRPCReply) UnmarshalJSON(data []byte) error {
	if err := json.Unmarshal(data, &r.JSONRPCResponse); err != nil || len(r.Result) == 0 || string(r.Result) == json.Null {
		return err
	}
	if r.private {
		decoded := privateResult{result: r.result}
		err := decoded.UnmarshalJSON(r.Result)
		r.challenge = decoded.challenge
		return err
	}
	if r.result == nil {
		return nil
	}
	return json.Unmarshal(r.Result, r.result)
}

// missingResult reports whether a reply has no result for the caller: none at all, or a null one other than a list's,
// which a null leaves as it was. A list's result is a non-nil pointer to a slice of any kind but uint8, as a byte
// slice, such as json.RawMessage, holds a single JSON value
func (r *jsonRPCReply) missingResult() bool {
	if len(r.Result) == 0 {
		return true
	}
	if string(r.Result) != json.Null {
		return false
	}
	v := reflect.ValueOf(r.result)
	if v.Kind() != reflect.Pointer || v.IsNil() {
		return true
	}
	t := v.Type().Elem()
	return t.Kind() != reflect.Slice || t.Elem().Kind() == reflect.Uint8
}

// resultError returns the security key challenge sent in place of a reply's result, or common.ErrNoResponse when the
// caller wants a result and the reply has none
func (r *jsonRPCReply) resultError() error {
	if r.challenge != nil {
		return r.challenge
	}
	if r.result != nil && r.missingResult() {
		return common.ErrNoResponse
	}
	return nil
}

// signHTTPRequest returns the Authorization header of a request, signing its timestamp, nonce, method, path and body
// with the credentials' secret
func signHTTPRequest(creds *accounts.Credentials, path string, body []byte, now time.Time, requestNonce string) (string, error) {
	timestamp := strconv.FormatInt(now.UnixMilli(), 10)
	payload := timestamp + "\n" + requestNonce + "\n" + http.MethodPost + "\n" + path + "\n" + string(body) + "\n"
	signature, err := crypto.GetHMAC(crypto.HashSHA256, []byte(payload), []byte(creds.Secret))
	if err != nil {
		return "", err
	}
	return "deri-hmac-sha256 id=" + creds.Key + ",ts=" + timestamp + ",sig=" + hex.EncodeToString(signature) + ",nonce=" + requestNonce, nil
}

// requestAttemptsKey is the context key of the number of a request's attempts Deribit has asked to retry, an *int that
// both transports count in, so a request that moves to HTTP gets no more attempts than any other
type requestAttemptsKey struct{}

// sendRequest sends a request over the websocket or HTTP, signing an HTTP request for a private method. A request that
// names its client, as a wrapper method's private ones do, goes over HTTP too when the websocket has disconnected or is
// not known to be logged in as that client
func (e *Exchange) sendRequest(ctx context.Context, overWebsocket bool, epl request.EndpointLimit, method string, params, result any) error {
	if overWebsocket {
		ctx = context.WithValue(ctx, requestAttemptsKey{}, new(int))
		err := e.SendWebsocketRequest(ctx, epl, method, params, result)
		// Deribit has carried nothing out when the request fails with either error, so HTTP does not repeat it
		unsent := errors.Is(err, websocket.ErrNotConnected) || errors.Is(err, errWebsocketNotAuthenticated)
		if ctx.Value(wrapperClientKey{}) == nil || !unsent {
			return err
		}
	}
	if isPrivateMethod(method) {
		return e.SendAuthenticatedHTTPRequest(ctx, epl, method, params, result)
	}
	return e.SendHTTPRequest(ctx, epl, method, params, result)
}

// sendRequestMatchOKResponse sends a non-matching engine request whose result is "ok" when it succeeds
func (e *Exchange) sendRequestMatchOKResponse(ctx context.Context, overWebsocket bool, method string, params any) error {
	var resp string
	if err := e.sendRequest(ctx, overWebsocket, nonMatchingEPL, method, params, &resp); err != nil {
		return err
	}
	return matchOKResponse(method, resp)
}

// matchOKResponse checks the result of a request whose result is "ok" when it succeeds
func matchOKResponse(method, resp string) error {
	if resp != resultOK {
		return fmt.Errorf("%w: %s returned %q", errUnexpectedResult, method, resp)
	}
	return nil
}

// isPrivateMethod reports whether a method needs authentication
func isPrivateMethod(method string) bool {
	return strings.HasPrefix(method, privateMethodPrefix)
}

// resendable reports whether a request may be sent again after its response times out: a public method, or a private
// one that only reads, as Deribit may already have carried out an order, cancel, withdrawal, transfer or other change
func resendable(method string) bool {
	action, private := strings.CutPrefix(method, privateMethodPrefix)
	return !private || strings.HasPrefix(action, "get_") || strings.HasPrefix(action, "list_") ||
		strings.HasPrefix(action, "simulate_")
}

// retryRequest sends a request until Deribit stops asking for it to be retried, backing off between attempts and carrying
// on from any the context counts; a context marked by request.WithRetryNotAllowed sends it once, so a time sensitive
// caller gets Deribit's answer without the backoff's delay
func retryRequest(ctx context.Context, send func() error) error {
	backoff := request.DefaultBackoff()
	maximumAttempts := maximumRequestAttempts
	if request.HasRetryNotAllowed(ctx) {
		maximumAttempts = 1
	}
	attempts, ok := ctx.Value(requestAttemptsKey{}).(*int)
	if !ok {
		attempts = new(int)
	}
	for {
		err := send()
		var apiErr *APIError
		if !errors.As(err, &apiErr) || apiErr.Code != errorCodeRetry {
			return err
		}
		*attempts++
		if *attempts >= maximumAttempts {
			return err
		}
		timer := time.NewTimer(backoff(*attempts))
		select {
		case <-ctx.Done():
			timer.Stop()
			return ctx.Err()
		case <-timer.C:
		}
	}
}

// unixMilli returns a time in whole Unix milliseconds for a request's params, or zero for a zero time, which leaves an
// optional timestamp out. A time before the first whole millisecond after the Unix epoch, which would otherwise give
// zero or less, is that millisecond, so a bound or deadline that early is still sent rather than left out
func unixMilli(t time.Time) uint64 {
	if t.IsZero() {
		return 0
	}
	if ms := t.UnixMilli(); ms > 0 {
		return uint64(ms)
	}
	return 1
}
