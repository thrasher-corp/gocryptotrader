package mexc

import (
	"bytes"
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"reflect"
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
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
)

// Exchange is the overarching type across this package
type Exchange struct {
	exchange.Base
	// wsTickerMu serialises the read-merge-write of the cached spot ticker: bookTicker and miniTicker
	// for one pair can arrive on different connections once subscriptions span more than one.
	wsTickerMu sync.Mutex

	// futuresContracts holds the last contract details read, by symbol. Tickers, trades and positions are
	// counted in contracts, and turning them into currency amounts needs each contract's size.
	futuresContractsMu sync.RWMutex
	futuresContracts   map[string]*FuturesContractResponse
	// futuresContractsReading is set while contract details a pushed ticker or candle asked for are being read
	futuresContractsReading atomic.Bool

	// futuresConnections holds each futures connection's request lock and the replies it may still owe
	futuresConnectionsMu sync.Mutex
	futuresConnections   map[websocket.Connection]*futuresConnection
	// futuresResyncMarkers numbers the marker requests which bring a connection owing a reply back in step
	futuresResyncMarkers atomic.Uint64

	// futuresLoginConn is the futures connection last logged in; the private futures channels share one connection
	futuresLoginMu   sync.Mutex
	futuresLoginConn websocket.Connection
	// futuresLoginCredentials holds the last login's credentials, whose account the private futures pushes are for
	futuresLoginCredentials atomic.Pointer[accounts.Credentials]

	// pendingListenKey holds the listen key generatePrivateSubscriptions minted during a connect until wsDial dials the
	// private connection with it
	pendingListenKey atomic.Pointer[string]
}

const (
	spotAPIURL    = "https://api.mexc.com"
	futuresAPIURL = "https://api.mexc.com"
	tradeBaseURL  = "https://www.mexc.com/"
)

var (
	errInvalidSubAccountName                = errors.New("invalid sub-account name")
	errAPIKeyMissing                        = errors.New("api key is required")
	errInvalidSubAccountNote                = errors.New("invalid sub-account note")
	errUnsupportedPermissionValue           = errors.New("permission is unsupported")
	errAddressRequired                      = errors.New("address is required")
	errNetworkNameRequired                  = errors.New("network name required")
	errAccountTypeRequired                  = errors.New("account type information required")
	errInvalidTransferAccountType           = errors.New("invalid transfer account type")
	errTransactionIDRequired                = errors.New("missing transaction ID")
	errPaginationLimitIsRequired            = errors.New("limit is required")
	errBatchOrderRejected                   = errors.New("batch order rejected")
	errListenKeyRequired                    = errors.New("listen key is required")
	errEmptyListenKey                       = errors.New("listen key reply holds no key")
	errCancelAllOrdersFailed                = errors.New("cancel all orders failed")
	errAccessKeyRequired                    = errors.New("access key is required")
	errIPWhiteListRequired                  = errors.New("at least one whitelisted IP address is required")
	errTooManyIPAddresses                   = errors.New("too many whitelisted IP addresses")
	errInvalidPaginationLimit               = errors.New("invalid pagination limit")
	errSelfTradePreventionGroupNameRequired = errors.New("self-trade prevention group name is required")
	errSelfTradePreventionGroupIDRequired   = errors.New("self-trade prevention group id is required")
	errUIDRequired                          = errors.New("at least one uid is required")
	errTradesExceedPage                     = errors.New("more aggregated trades share one second than a page holds")
	errTooManyDustAssets                    = errors.New("at most 15 assets can be converted in one dust transfer")
	errAnnouncementsRejected                = errors.New("announcements request rejected")
	errFuturesRequestFailed                 = errors.New("futures request failed")
	errInvalidLimit                         = errors.New("invalid limit")
	errTooManyOrders                        = errors.New("too many orders in one request")
	errPositionIDRequired                   = errors.New("position id is required")
	errExternalOrderIDRequired              = errors.New("external order id is required")
	errExternalOrderIDTooLong               = errors.New("external order id is longer than 32 characters")
	errInvalidLeverage                      = errors.New("leverage must be positive")
	errInvalidOpenType                      = errors.New("invalid open type")
	errInvalidOrderSide                     = errors.New("invalid futures order side")
	errInvalidSideType                      = errors.New("invalid futures order side type")
	errInvalidPositionType                  = errors.New("invalid position type")
	errInvalidPositionMode                  = errors.New("invalid position mode")
	errSubAccountReplyMismatch              = errors.New("reply names another sub-account or contract")
	errInvalidPriceType                     = errors.New("invalid trigger price type")
	errInvalidTriggerType                   = errors.New("invalid trigger type")
	errInvalidExecutionCycle                = errors.New("invalid execution cycle")
	errInvalidMarginChangeType              = errors.New("invalid margin change type")
	errInvalidProfitRateType                = errors.New("invalid profit rate type")
	errInvalidCallbackType                  = errors.New("invalid callback type")
	errInvalidSelfTradePrevention           = errors.New("invalid self-trade prevention mode")
	errInvalidTakeProfitStopLoss            = errors.New("a take-profit or stop-loss price is required")
	errOrderStatesRequired                  = errors.New("at least one order state is required")
	errTrailingOrderIDRequired              = errors.New("trailing order id is required")
	errStopPlanOrderIDRequired              = errors.New("take-profit and stop-loss order id is required")
	errSelfTradePreventionUIDsShort         = errors.New("a self-trade prevention group needs at least two sub-account uids")
	errContractNotFound                     = errors.New("futures contract not found")
	errContractUnread                       = errors.New("futures contract details not read yet")
	errInvalidFairPrice                     = errors.New("invalid futures fair price")
	errPositionValueOverflow                = errors.New("futures position value too large")
	errFuturesWebsocketRejected             = errors.New("futures websocket request rejected")
	errFuturesWebsocketOutOfStep            = errors.New("futures websocket replies out of step with requests")
	errInvalidFuturesID                     = errors.New("invalid futures id")
	errHistoryWindowTooWide                 = errors.New("the history window spans more than 90 days")
	errCancelOutcomeMissing                 = errors.New("cancellation outcome missing")
	errMarginTypeAmbiguous                  = errors.New("margin type ambiguous")
	errMalformedCandles                     = errors.New("malformed candles")
	errRiskManagementUnsupported            = errors.New("take-profit, stop-loss and stop entry settings are not supported")
	errSlippageToleranceUnsupported         = errors.New("a slippage tolerance is not supported")
	errTriggerPriceUnsupported              = errors.New("a trigger price is not supported")
	errEndTimeUnsupported                   = errors.New("an end time is not supported")
	errReduceOnlyUnsupported                = errors.New("reduce-only is not supported")
	errMixedBatchSymbols                    = errors.New("a batch places the orders of one symbol")
	errIncompleteOrderHistory               = errors.New("the order history cannot be read in full")
	errIncompleteOpenOrders                 = errors.New("the open orders cannot be read in full")
	errOrderIDMissing                       = errors.New("order id missing")
	errNumberNotFinite                      = errors.New("number not finite")
	errUnreadReplyData                      = errors.New("reply carries data the request does not read")
)

// accountTypeParam renders an asset for the transfer endpoints. They accept SPOT and FUTURES in
// upper case only and reject asset.Item's own lower-case rendering with
// "Illegal characters found in parameter 'fromAccountType'".
func accountTypeParam(a asset.Item) string {
	return a.Upper()
}

// SendHTTPRequest sends an http request to a desired path with a JSON payload (of present)
func (e *Exchange) SendHTTPRequest(ctx context.Context, ep exchange.URL, epl request.EndpointLimit, method, requestPath string, values url.Values, arg, result any, auth ...bool) error {
	ePoint, err := e.API.Endpoints.GetURL(ep)
	if err != nil {
		return err
	}
	var versionStr string
	if ep == exchange.RestSpot {
		versionStr = "/api/v3/"
	}
	headers := make(map[string]string)
	headers["Content-Type"] = "application/json"
	var authType request.AuthType = request.UnauthenticatedRequest
	authed := len(auth) > 0 && auth[0]
	if authed {
		authType = request.AuthenticatedRequest
	}
	var creds *accounts.Credentials
	if authed {
		creds, err = e.GetCredentials(ctx)
		if err != nil {
			return err
		}
		headers["X-MEXC-APIKEY"] = creds.Key
	}
	var payload string
	if arg != nil {
		byteData, err := json.Marshal(arg)
		if err != nil {
			return err
		}
		payload = string(byteData)
	}
	// Sign inside the closure: doRequest re-invokes it (after InitiateRateLimit) on every attempt, so
	// a timestamp minted once before the first attempt goes stale on a rate-limit wait or 429 retry
	// (recvWindow exceeded) and is rejected. Sign a fresh copy of the caller's values each time so the
	// signing fields never accumulate across attempts. SendPayload already tags an authenticated
	// failure with ErrAuthRequestFailed, so the error is returned unwrapped to keep the transport
	// error matchable with errors.Is.
	if err := e.SendPayload(ctx, epl, func() (*request.Item, error) {
		path := ePoint + versionStr + common.EncodeURLValues(requestPath, values)
		if authed {
			signed := url.Values{}
			maps.Copy(signed, values)
			signed.Set("recvWindow", "5000")
			signed.Set("timestamp", strconv.FormatInt(time.Now().UnixMilli(), 10))
			// MEXC signs totalParams = query string + request body; keep the signature out of the
			// signed values and append it to the query so a retry never signs a stale signature.
			mac, err := crypto.GetHMAC(crypto.HashSHA256, []byte(signed.Encode()+payload), []byte(creds.Secret))
			if err != nil {
				return nil, err
			}
			path = ePoint + versionStr + common.EncodeURLValues(requestPath, signed) + "&signature=" + hex.EncodeToString(mac)
		}
		return &request.Item{
			Method:        method,
			Path:          path,
			Headers:       headers,
			Body:          strings.NewReader(payload),
			Result:        result,
			NonceEnabled:  true,
			Verbose:       e.Verbose,
			HTTPDebugging: e.HTTPDebugging,
			HTTPRecording: e.HTTPRecording,
		}, nil
	}, authType); err != nil {
		return err
	}
	if noReply(result) {
		return common.ErrNoResponse
	}
	return nil
}

// noReply reports whether decoding a reply left a pointer result nil, as a null or absent reply does
func noReply(result any) bool {
	v := reflect.ValueOf(result)
	return v.Kind() == reflect.Pointer && !v.IsNil() && v.Elem().Kind() == reflect.Pointer && v.Elem().IsNil()
}

// carriesData reports whether a reply's data holds a value, rather than being absent, null or an empty list or object
func carriesData(data json.RawMessage) bool {
	var value any
	if err := json.Unmarshal(data, &value); err != nil {
		return len(bytes.TrimSpace(data)) != 0
	}
	switch v := value.(type) {
	case nil:
		return false
	case []any:
		return len(v) != 0
	case map[string]any:
		return len(v) != 0
	}
	return true
}

// futuresResponse is the envelope of every futures REST reply. Data is kept raw until the reply is known to succeed,
// as a refusal's data need not have the caller's type. Success is nil when a reply leaves it out
type futuresResponse struct {
	Success            *bool           `json:"success"`
	Code               uint64          `json:"code"`
	Message            string          `json:"message"`
	AlternativeMessage string          `json:"msg"`
	Data               json.RawMessage `json:"data"`
}

// encodeFuturesValues renders query values as the futures API signs them: sorted by key and URL encoded, with a
// space as %20 rather than url.Values' +
func encodeFuturesValues(values url.Values) string {
	return strings.ReplaceAll(values.Encode(), "+", "%20")
}

// SendFuturesHTTPRequest sends a request to the futures REST API. GET and DELETE requests carry values in the query
// and POST requests carry body as JSON; an authenticated request signs whichever of the two it carries
func (e *Exchange) SendFuturesHTTPRequest(ctx context.Context, epl request.EndpointLimit, method, requestPath string, values url.Values, body, result any, authenticated bool) error {
	return e.sendFuturesHTTPRequestWithContentType(ctx, epl, method, requestPath, "application/json", values, body, result, authenticated)
}

// sendFuturesHTTPRequestWithContentType sends a futures REST request declaring contentType, for the endpoints which
// document a form request rather than JSON
func (e *Exchange) sendFuturesHTTPRequestWithContentType(ctx context.Context, epl request.EndpointLimit, method, requestPath, contentType string, values url.Values, body, result any, authenticated bool) error {
	ePoint, err := e.API.Endpoints.GetURL(exchange.RestFutures)
	if err != nil {
		return err
	}
	var payload []byte
	if body != nil {
		if payload, err = json.Marshal(body); err != nil {
			return err
		}
	}
	query := encodeFuturesValues(values)
	path := ePoint + "/api/v1/" + requestPath
	if query != "" {
		path += "?" + query
	}
	var authType request.AuthType = request.UnauthenticatedRequest
	var creds *accounts.Credentials
	if authenticated {
		authType = request.AuthenticatedRequest
		if creds, err = e.GetCredentials(ctx); err != nil {
			return err
		}
	}
	resp := new(futuresResponse)
	if err := e.SendPayload(ctx, epl, func() (*request.Item, error) {
		headers := map[string]string{"Content-Type": contentType}
		if authenticated {
			// Signed on every attempt, since a retry would otherwise send a Request-Time outside the venue's window
			requestTime := strconv.FormatInt(time.Now().UnixMilli(), 10)
			signed := query
			if method == http.MethodPost {
				signed = string(payload)
			}
			mac, err := crypto.GetHMAC(crypto.HashSHA256, []byte(creds.Key+requestTime+signed), []byte(creds.Secret))
			if err != nil {
				return nil, err
			}
			headers["ApiKey"] = creds.Key
			headers["Request-Time"] = requestTime
			headers["Signature"] = hex.EncodeToString(mac)
		}
		return &request.Item{
			Method:        method,
			Path:          path,
			Headers:       headers,
			Body:          bytes.NewReader(payload),
			Result:        resp,
			NonceEnabled:  true,
			Verbose:       e.Verbose,
			HTTPDebugging: e.HTTPDebugging,
			HTTPRecording: e.HTTPRecording,
		}, nil
	}, authType); err != nil {
		return err
	}
	// A refused request is answered with HTTP 200, success false and its error code, so success false is a refusal
	// whatever the code. Some endpoints report success with code 200 rather than 0, so a reply without success is
	// refused only when its code is neither
	if (resp.Success != nil && !*resp.Success) || (resp.Success == nil && resp.Code != 0 && resp.Code != 200) {
		message := resp.Message
		if message == "" {
			message = resp.AlternativeMessage
		}
		return fmt.Errorf("%w: code %d: %s", errFuturesRequestFailed, resp.Code, message)
	}
	if result == nil {
		if carriesData(resp.Data) {
			return fmt.Errorf("%w: %s", errUnreadReplyData, requestPath)
		}
		return nil
	}
	if len(resp.Data) != 0 {
		if err := json.Unmarshal(resp.Data, result); err != nil {
			return fmt.Errorf("error decoding %s reply data: %w", requestPath, err)
		}
	}
	if noReply(result) {
		return common.ErrNoResponse
	}
	return nil
}
