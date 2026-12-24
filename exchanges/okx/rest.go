package okx

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"math"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/crypto"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// Exchange implements exchange.IBotExchange and contains additional specific api methods for interacting with Okx
type Exchange struct {
	exchange.Base

	instrumentsInfoMapLock sync.Mutex
	instrumentsInfoMap     map[string][]InstrumentResponse
	// instrumentIDCodeMap caches instrument ID codes by instrument ID for
	// websocket order operations which identify instruments by code.
	instrumentIDCodeMap map[string]uint64
	// instrumentTradingStates holds the trading state of each instrument OKX
	// last listed or pushed as pre-open or with a time it switches to
	// continuous trading, which decides whether its tickers may quote their
	// best ask below their best bid
	instrumentTradingStates map[string]instrumentTradingState
	// instrumentGeneration counts the instrument listings requested and the
	// instruments channel pushes cached. instrumentGenerations holds the count
	// of the listing or push which last set each instrument's ID code, and the
	// trading state of an instrument of a type the wrapper does not list, and
	// instrumentListGenerations of the listing which last set each instrument
	// type's list, so neither a listing requested before a push nor an older
	// listing replaces what a newer one set. instrumentTypeGenerations holds
	// the count of the latest listing or push of each listed instrument type
	// which held each instrument, until a listing omits it or a push marks it
	// expired, and instrumentTypeStates the trading state it reported, so an
	// instrument's trading state is the one reported by the type which held it
	// latest, and is dropped once no type holds it. instrumentTypeReleases
	// holds the count of the latest listing or push of each listed instrument
	// type which marked each instrument expired, so the type's listings
	// requested before it neither hold the instrument again nor set its state,
	// until a later listing of the type supersedes it.
	instrumentGeneration      uint64
	instrumentGenerations     map[string]uint64
	instrumentListGenerations map[string]uint64
	instrumentTypeGenerations map[typedInstrumentID]uint64
	instrumentTypeStates      map[typedInstrumentID]instrumentTradingState
	instrumentTypeReleases    map[typedInstrumentID]uint64
	// accountPositionModes caches each account's contract position mode, and
	// accountLevels its account level, by API key: the mode decides the
	// placement of futures and perpetual swap orders, the level whether a cross
	// MARGIN order sends its margin currency. A request can carry another
	// account's credentials in its context, so one account's modes must not
	// answer for another's. Both come from the account configuration, fetched
	// on first use, and are refreshed by SetPositionMode and SetAccountMode,
	// which count in accountPositionModeSwitches every switch that may have
	// changed them.
	accountPositionModeMu       sync.RWMutex
	accountPositionModes        map[string]string
	accountLevels               map[string]uint64
	accountPositionModeSwitches uint64
	// accountModeSwitchGate serialises SetPositionMode and SetAccountMode, each
	// holding it from its request to its cache update, so that a slower reply
	// to an earlier switch cannot overwrite a later switch's mode or level. A
	// switch waiting for it gives up when its context ends.
	accountModeSwitchGate     chan struct{}
	accountModeSwitchGateOnce sync.Once
	// websocketLogins holds the credentials each authenticated websocket
	// connection logged in with: OKX acts for that account on every operation
	// the connection carries, whatever credentials the request names, and
	// pushes that account's private data on it.
	websocketLoginsMu sync.Mutex
	websocketLogins   map[websocket.Connection]websocketLogin
	// websocketReconnecting is set while a reconnection OKX's service upgrade
	// notice asked for is under way, so that the notices of several connections
	// reconnect the websocket once
	websocketReconnecting atomic.Bool
	// subscriptionRequests holds the websocket subscribe and unsubscribe
	// requests sent until their outcome is tracked
	subscriptionRequests subscriptionRequests
	// subscriptionTurns gives the subscribe and unsubscribe operations on each
	// websocket connection, and the decisions to track subscriptions on one,
	// their turn
	subscriptionTurns subscriptionTurns
	// orderBookStates orders the pushes applied to each websocket order book and
	// holds the channel each was loaded from and the recoveries waiting for a
	// push of their channel
	orderBookStates orderBookStates
}

const baseURL = "https://www.okx.com/"

const apiURL = baseURL + apiPath

const apiPath = "api/v5/"

const websocketURL = "wss://ws.okx.com/ws/v5/"

const apiWebsocketPublicURL = websocketURL + "public"

const apiWebsocketPrivateURL = websocketURL + "private"

const expiryDateLayout = "20060102"

/*
SendHTTPRequest sends an http request, optionally with a JSON payload
URL arguments must be encoded in the request path
result must be a pointer
The response data is unmarshalled directly into result first and then (if needed) from the first array element
A *RESTResponse result receives the whole envelope instead, for endpoints that send fields beside the data
*/
func (e *Exchange) SendHTTPRequest(ctx context.Context, ep exchange.URL, f request.EndpointLimit, httpMethod, requestPath string, data, result any, requestType request.AuthType) (err error) {
	endpoint, err := e.API.Endpoints.GetURL(ep)
	if err != nil {
		return err
	}
	var creds *accounts.Credentials
	if requestType == request.AuthenticatedRequest {
		// Looked up once, so a request which waits for a rate limit or is sent again acts for the account it started with
		if creds, err = e.GetCredentials(ctx); err != nil {
			return common.AppendError(err, request.ErrAuthRequestFailed)
		}
	}
	resp := new(RESTResponse)
	newRequest := func() (*request.Item, error) {
		var payload []byte
		if data != nil {
			payload, err = json.Marshal(data)
			if err != nil {
				return nil, err
			}
		}
		headers := make(map[string]string)
		headers["Content-Type"] = "application/json"
		if simulate, okay := ctx.Value(testNetVal).(bool); okay && simulate {
			headers["x-simulated-trading"] = "1"
		}
		if creds != nil {
			signPath := "/" + apiPath + requestPath
			utcTime := time.Now().UTC().Format(time.RFC3339)
			hmac, err := crypto.GetHMAC(crypto.HashSHA256, []byte(utcTime+httpMethod+signPath+string(payload)), []byte(creds.Secret))
			if err != nil {
				return nil, err
			}
			headers["OK-ACCESS-KEY"] = creds.Key
			headers["OK-ACCESS-SIGN"] = base64.StdEncoding.EncodeToString(hmac)
			headers["OK-ACCESS-TIMESTAMP"] = utcTime
			headers["OK-ACCESS-PASSPHRASE"] = creds.ClientID
		}
		return &request.Item{
			Method:                 strings.ToUpper(httpMethod),
			Path:                   endpoint + requestPath,
			Headers:                headers,
			Body:                   bytes.NewBuffer(payload),
			Result:                 resp,
			Verbose:                e.Verbose,
			HTTPDebugging:          e.HTTPDebugging,
			HTTPRecording:          e.HTTPRecording,
			HTTPMockDataSliceLimit: e.HTTPMockDataSliceLimit,
		}, nil
	}
	if err := e.SendPayload(ctx, f, newRequest, requestType); err != nil {
		return err
	}
	if resp.Code.Int64() != 0 {
		// A failed batch reply can still carry per-order results for the parts
		// that succeeded; decode best-effort so callers can report them. A
		// failed reply without them reports its failure: unmarshalResponseData
		// returns common.ErrNoResponse itself only for data holding no rows,
		// whereas a row's own error wrapping it is a decoding failure.
		decodeErr := unmarshalResponseData(resp.Data, result)
		if decodeErr == common.ErrNoResponse {
			decodeErr = nil
		}
		if requestType == request.AuthenticatedRequest {
			err = request.ErrAuthRequestFailed
		}
		// OKX sends a partial success with a message, which would return below
		// without the sentinel callers match to record the per-order results.
		// Rows that failed to decode can be half populated, so they are not
		// vouched for.
		if resp.Code.Int64() == 2 {
			if decodeErr != nil {
				return common.AppendError(err, fmt.Errorf("error code: `2`; message: %q: %w", resp.Message, decodeErr))
			}
			return common.AppendError(err, errPartialSuccess)
		}
		return common.AppendError(err, &ResponseError{Code: resp.Code.Int64(), Message: resp.Message})
	}
	if envelope, ok := result.(*RESTResponse); ok {
		*envelope = *resp
		return nil
	}
	return unmarshalResponseData(resp.Data, result)
}

// ResponseError is the error code and message OKX answers a failed request with
type ResponseError struct {
	Code    int64
	Message string
}

// Error returns OKX's message with its code, or the code's documented error
// when OKX sent no message
func (r *ResponseError) Error() string {
	if r.Message != "" {
		return fmt.Sprintf("error code: `%d`; message: %q", r.Code, r.Message)
	}
	if mErr, ok := ErrorCodes[strconv.FormatInt(r.Code, 10)]; ok {
		return mErr.Error()
	}
	return fmt.Sprintf("error code: `%d`", r.Code)
}

// Unwrap returns the code's documented error, or nil for an undocumented code
func (r *ResponseError) Unwrap() error {
	return ErrorCodes[strconv.FormatInt(r.Code, 10)]
}

// unmarshalResponseData decodes response data into result, which is usually
// the data itself; some endpoints wrap a single item in an array for a
// non-slice result. A nil result wants no data. Missing data, or a null where
// result is not a list, as the data or its single item, is
// common.ErrNoResponse; a null list decodes as an empty one.
func unmarshalResponseData(data json.RawMessage, result any) error {
	if result == nil {
		return nil
	}
	if noResponse(data, result) {
		return common.ErrNoResponse
	}
	// Most endpoints can be unmarshalled directly (objects and full arrays).
	directErr := json.Unmarshal(data, result)
	if directErr == nil {
		return nil
	}

	// Some endpoints return a single item wrapped in data:[{...}] for a non-slice result.
	var items []json.RawMessage
	if sliceErr := json.Unmarshal(data, &items); sliceErr != nil {
		return fmt.Errorf("cannot unmarshal response data directly (error: %w) or as an array (error: %w)", directErr, sliceErr)
	}
	if len(items) != 1 {
		return fmt.Errorf("cannot unmarshal response data directly (error: %w) or as a single-item array (got %d items)", directErr, len(items))
	}
	if firstErr := json.Unmarshal(items[0], result); firstErr != nil {
		return fmt.Errorf("cannot unmarshal response data directly (error: %w) or as the first array item (error: %w)", directErr, firstErr)
	}
	if string(bytes.TrimSpace(items[0])) == json.Null {
		return common.ErrNoResponse
	}
	return nil
}

// noResponse reports whether data holds no response for result, which wants
// one unless nil: data is missing, or null where result is not a list
func noResponse(data json.RawMessage, result any) bool {
	data = bytes.TrimSpace(data)
	return result != nil && (len(data) == 0 || (string(data) == json.Null && !isList(result)))
}

// isList reports whether result is a non-nil *[]T for a T of any kind but
// uint8, a list every JSON backend empties for a null. A named slice type can
// decode itself, as json.RawMessage does, and a slice of a uint8 kind can hold
// base64 text instead of a list.
func isList(result any) bool {
	v := reflect.ValueOf(result)
	if v.Kind() != reflect.Pointer || v.IsNil() || v.Type().Name() != "" {
		return false
	}
	t := v.Type().Elem()
	return t.Kind() == reflect.Slice && t.Name() == "" && t.Elem().Kind() != reflect.Uint8
}

var errNonFiniteNumber = errors.New("request number is not finite")

// checkFinite refuses NaN and infinities, naming the field that holds them
func checkFinite(field string, number float64) error {
	if math.IsNaN(number) || math.IsInf(number, 0) {
		return fmt.Errorf("%w: %s is %v", errNonFiniteNumber, field, number)
	}
	return nil
}

// formatDecimal formats a request number OKX reads as a plain decimal string, zero included. NaN and infinities have
// no such form, so they are refused, naming the field that would carry them.
func formatDecimal(field string, number float64) (string, error) {
	if err := checkFinite(field, number); err != nil {
		return "", err
	}
	return types.Number(number).String(), nil
}

// setDecimalParam sets a request number in the plain decimal form OKX reads, leaving out a zero as unset
func setDecimalParam(params url.Values, name string, number float64) error {
	if number == 0 {
		return nil
	}
	value, err := formatDecimal(name, number)
	if err != nil {
		return err
	}
	params.Set(name, value)
	return nil
}

// setTimeWindowParams sets the start and end of a request's time window in the milliseconds OKX takes, under the names
// its endpoint gives them, leaving out an unset one. A listing paged by before and after returns the records newer than
// before and earlier than after, while the fiat order histories name their start after and their end before. A window of
// both bounds which common.StartEndTimeCheckSkipZero refuses is refused, unless with an error the endpoint accepts, as
// one listing future records does a future start and one including both bounds equal ones.
func setTimeWindowParams(params url.Values, startName string, start time.Time, endName string, end time.Time, accepted ...error) error {
	if err := common.StartEndTimeCheckSkipZero(start, end); err != nil && !slices.ContainsFunc(accepted, func(target error) bool { return errors.Is(err, target) }) {
		return fmt.Errorf("%w: %s %s, %s %s", err, startName, start.UTC().Format(time.RFC3339Nano), endName, end.UTC().Format(time.RFC3339Nano))
	}
	for _, bound := range []struct {
		name string
		time time.Time
	}{{startName, start}, {endName, end}} {
		if bound.time.IsZero() {
			continue
		}
		milliseconds, err := common.UnixMilliParam(bound.time)
		if err != nil {
			return fmt.Errorf("%s: %w", bound.name, err)
		}
		params.Set(bound.name, strconv.FormatUint(milliseconds, 10))
	}
	return nil
}

func getStatusError(statusCode uint64, statusMessage string) error {
	if statusCode == 0 {
		return nil
	}
	return fmt.Errorf("status code: `%d` status message: %q", statusCode, statusMessage)
}
