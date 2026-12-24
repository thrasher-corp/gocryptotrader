package deribit

import (
	"cmp"
	"context"
	"errors"
	"io"
	"maps"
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
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fill"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/logtest"
	testsubs "github.com/thrasher-corp/gocryptotrader/internal/testing/subscriptions"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// websocketVenueRequest is a JSON-RPC request as Deribit's websocket receives it, and the number of the connection it
// arrived on
type websocketVenueRequest struct {
	JSONRPC    string          `json:"jsonrpc"`
	ID         int64           `json:"id"`
	Method     string          `json:"method"`
	Params     json.RawMessage `json:"params"`
	connection int
}

// The mock websocket numbers connections in the order they are dialled, and the manager dials the request connection
// before the subscription connections
const (
	requestVenueConnection = iota + 1
	subscriptionVenueConnection
)

// requestConnection returns the connection an exchange's websocket sends the WebsocketAPI methods over
func requestConnection(t *testing.T, ex *Exchange) websocket.Connection {
	t.Helper()
	conn, err := ex.Websocket.GetConnection(WebsocketRequestConnection)
	require.NoError(t, err, "GetConnection must return the request connection")
	return conn
}

// subscriptionConnection returns the first connection an exchange's websocket subscribes channels on
func subscriptionConnection(t *testing.T, ex *Exchange) websocket.Connection {
	t.Helper()
	conn, err := ex.Websocket.GetConnection(WebsocketSubscriptionConnection)
	require.NoError(t, err, "GetConnection must return a subscription connection")
	return conn
}

// undialledConnection returns a connection built from an exchange's subscription connection setup that has never been
// dialled, as a connection the manager has shut down stays closed
func undialledConnection(t *testing.T, ex *Exchange) websocket.Connection {
	t.Helper()
	conn, err := ex.Websocket.CreateTestConnection(WebsocketSubscriptionConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	return conn
}

// wrappedConnection stands in for a connection wrapping another, which can be a typed nil
type wrappedConnection struct{ websocket.Connection }

// answeringConnection stands in for a connection, answering each request with answer's reply until it is dropped, or the
// connection it is given to stand in for goes
type answeringConnection struct {
	websocket.Connection
	answer  func() string
	dropped bool
}

// IsConnected reports whether the connection is connected
func (c *answeringConnection) IsConnected() bool {
	return !c.dropped && (c.Connection == nil || c.Connection.IsConnected())
}

// SendMessageReturnResponse returns the answer to a request
func (c *answeringConnection) SendMessageReturnResponse(context.Context, request.EndpointLimit, any, any) ([]byte, error) {
	return []byte(c.answer()), nil
}

// missingConnection is a form of connection a caller can pass without one
type missingConnection struct {
	name string
	conn websocket.Connection
}

var missingConnections = []missingConnection{
	{name: "nil"},
	{name: "typed nil", conn: (*wrappedConnection)(nil)},
}

func TestSendWebsocketRequest(t *testing.T) {
	t.Parallel()
	ex, venue := newWebsocketTestExchange(t)
	var result types.Time
	require.NoError(t, ex.SendWebsocketRequest(t.Context(), nonMatchingEPL, "public/get_time", nil, &result), "SendWebsocketRequest must not error")
	assert.NotZero(t, result, "SendWebsocketRequest should decode the result")
	if mockTests {
		requests := venue.received("public/get_time")
		require.Len(t, requests, 1, "SendWebsocketRequest must send one request")
		assert.Equal(t, "2.0", requests[0].JSONRPC, "SendWebsocketRequest should send the JSON-RPC version")
		assert.NotZero(t, requests[0].ID, "SendWebsocketRequest should send a request ID to match the response with")
		assert.Equal(t, requestVenueConnection, requests[0].connection, "SendWebsocketRequest should send over the request connection")

		venue.retryNext("public/get_time", 1)
		require.NoError(t, ex.SendWebsocketRequest(t.Context(), nonMatchingEPL, "public/get_time", nil, &result), "SendWebsocketRequest must succeed once Deribit stops asking for a retry")
		assert.Len(t, venue.received("public/get_time"), 3, "SendWebsocketRequest should send the request again when Deribit asks for a retry")

		venue.retryNext("public/get_time", 1)
		err := ex.SendWebsocketRequest(request.WithRetryNotAllowed(t.Context()), nonMatchingEPL, "public/get_time", nil, &result)
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "SendWebsocketRequest must return Deribit's retry error when the context allows no retries")
		assert.Equal(t, int64(errorCodeRetry), apiErr.Code, "SendWebsocketRequest should return the retry error code")
		assert.Len(t, venue.received("public/get_time"), 4, "SendWebsocketRequest should send the request once when the context allows no retries")
	}

	err := ex.SendWebsocketRequest(t.Context(), nonMatchingEPL, "public/test", map[string]string{"expected_result": testExpectedResultException}, nil)
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr, "SendWebsocketRequest must return the error object Deribit sends")
	assert.Equal(t, int64(11094), apiErr.Code, "SendWebsocketRequest should decode the error code")

	unauthenticated := newTestExchange(t)
	unauthenticated.Websocket.SetCanUseAuthenticatedEndpoints(false)
	err = unauthenticated.SendWebsocketRequest(t.Context(), nonMatchingEPL, "private/get_positions", nil, nil)
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "SendWebsocketRequest should refuse a private method on an unauthenticated connection")

	err = newTestExchange(t).SendWebsocketRequest(t.Context(), nonMatchingEPL, "public/get_time", nil, &result)
	assert.ErrorIs(t, err, websocket.ErrNotConnected, "SendWebsocketRequest should error without a connection")

	t.Run("missing, null and empty results", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock websocket venue's answers are checked in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		// The cases share the mock, which answers only the next request of a method as told, so they run serially
		for _, method := range []string{"public/get_index_price", "private/get_position"} {
			t.Run(method, func(t *testing.T) {
				testResultShapes(t, "SendWebsocketRequest", false, func(t *testing.T, reply string, result any) error {
					t.Helper()
					venue.answerNext(method, reply)
					return ex.SendWebsocketRequest(t.Context(), nonMatchingEPL, method, nil, result)
				})
			})
		}
	})

	login := &accounts.Credentials{Key: testClientID}
	for method, kept := range map[string]*accounts.Credentials{
		"public/auth":           nil,
		"public/exchange_token": nil,
		"public/fork_token":     login,
		"private/get_positions": login,
	} {
		t.Run("the connection's login beside "+method, func(t *testing.T) {
			t.Parallel()
			if !mockTests {
				t.Skip("the mock websocket venue's requests are checked in mock mode")
			}
			ex, venue := newWebsocketTestExchange(t)
			conn := requestConnection(t, ex)
			ex.beginLogin(conn)(login)
			venue.answerNext(method, `{"result":{}}`)
			venue.onArrival(func(string) {
				assert.Equal(t, kept, ex.connectionLogin(conn), "SendWebsocketRequest should forget the login before it sends a request that can change it, and keep it for any other")
				ex.beginLogin(conn)(login)
			})
			require.NoError(t, ex.SendWebsocketRequest(t.Context(), nonMatchingEPL, method, nil, nil), "SendWebsocketRequest must not error")
			assert.Equal(t, kept, ex.connectionLogin(conn), "SendWebsocketRequest should leave the login unknown when a login overlaps a request that can change it")
			ex.beginLogin(conn)(login)
			assert.Equal(t, login, ex.connectionLogin(conn), "SendWebsocketRequest should let the next login be recorded")
		})
	}

	t.Run("a token exchange and a login admitted together", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock websocket venue's requests are checked in mock mode")
		}
		ex, _ := newWebsocketTestExchange(t)
		// Neither is admitted before the other arrives, so one that waited for the other to end would hold both up until
		// the context ends
		ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
		defer cancel()
		contexts, err := request.NewRateLimitBarrierContexts(ctx, 2)
		require.NoError(t, err, "NewRateLimitBarrierContexts must not error")
		arg := testAuthenticateRequest(t)
		var logins sync.WaitGroup
		logins.Go(func() {
			defer request.AbortRateLimitBarrier(contexts[0])
			_, err := ex.WebsocketAPI().ExchangeToken(contexts[0], &ExchangeTokenRequest{RefreshToken: mockRefreshToken, SubjectID: mockSubjectID})
			assert.NoError(t, err, "WebsocketAPI.ExchangeToken should not wait for a login")
		})
		logins.Go(func() {
			defer request.AbortRateLimitBarrier(contexts[1])
			_, err := ex.WebsocketAPI().Authenticate(contexts[1], arg)
			assert.NoError(t, err, "WebsocketAPI.Authenticate should not wait for a token exchange")
		})
		logins.Wait()
		assert.Nil(t, ex.connectionLogin(requestConnection(t, ex)), "SendWebsocketRequest should leave the login unknown when a token exchange overlaps a login")
	})

	t.Run("security key challenge", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock websocket venue's answers are checked in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		challenged := `{"result":` + testSecurityKeyChallengeResult + `}`
		venue.answerNext("private/get_position", challenged)
		var challenge *SecurityKeyChallengeError
		err := ex.SendWebsocketRequest(t.Context(), nonMatchingEPL, "private/get_position", nil, nil)
		assert.ErrorAs(t, err, &challenge, "SendWebsocketRequest should return the security key challenge of a private method without a result wanted")
		venue.answerNext("public/ticker", challenged)
		var fields map[string]any
		require.NoError(t, ex.SendWebsocketRequest(t.Context(), tickerOrderBookEPL, "public/ticker", nil, &fields), "SendWebsocketRequest must not error for a public method's result holding the challenge's fields")
		assert.Equal(t, true, fields["security_key_authorization_required"], "SendWebsocketRequest should decode a public method's result holding the challenge's fields as its result")
	})

	t.Run("security key authorisation ignored", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock websocket venue's requests are checked in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		var result types.Time
		ctx := WithSecurityKeyAuthorisation(t.Context(), testSecurityKeyChallenge, testSecurityKeyCode)
		require.NoError(t, ex.SendWebsocketRequest(ctx, nonMatchingEPL, "public/get_time", nil, &result), "SendWebsocketRequest must not error")
		requests := venue.received("public/get_time")
		require.Len(t, requests, 1, "SendWebsocketRequest must send one request")
		assert.Empty(t, requests[0].Params, "SendWebsocketRequest should not add the authorisation to a public method")
	})

	t.Run("security key authorisation of params that are not an object", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock websocket venue's requests are checked in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		ctx := WithSecurityKeyAuthorisation(t.Context(), testSecurityKeyChallenge, testSecurityKeyCode)
		err := ex.SendWebsocketRequest(ctx, nonMatchingEPL, "private/get_position", []string{"BTC-PERPETUAL"}, nil)
		assert.ErrorIs(t, err, errSecurityKeyParams, "SendWebsocketRequest should refuse params it cannot add the authorisation to")
		assert.Empty(t, venue.received("private/get_position"), "SendWebsocketRequest should not send a private request without its authorisation")
	})

	t.Run("each attempt within the ticker and order book limit and the non-matching engine limit", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock websocket venue's retries are checked in mock mode")
		}
		for _, tc := range []struct {
			name    string
			retries int
			tokens  map[request.EndpointLimit]int
			noRetry bool
			sent    int
			err     error
		}{
			{name: "first attempt over the ticker and order book limit", tokens: map[request.EndpointLimit]int{tickerOrderBookEPL: 0, nonMatchingEPL: -1}, err: request.ErrDelayNotAllowed},
			{name: "first attempt over the non-matching engine limit", tokens: map[request.EndpointLimit]int{tickerOrderBookEPL: -1, nonMatchingEPL: 0}, err: request.ErrDelayNotAllowed},
			{name: "only attempt over the ticker and order book limit", tokens: map[request.EndpointLimit]int{tickerOrderBookEPL: 0, nonMatchingEPL: -1}, noRetry: true, err: request.ErrDelayNotAllowed},
			{name: "only attempt over the non-matching engine limit", tokens: map[request.EndpointLimit]int{tickerOrderBookEPL: -1, nonMatchingEPL: 0}, noRetry: true, err: request.ErrDelayNotAllowed},
			{name: "only attempt within both limits", tokens: map[request.EndpointLimit]int{tickerOrderBookEPL: 1, nonMatchingEPL: 1}, noRetry: true, sent: 1},
			{name: "retried over the ticker and order book limit", retries: 1, tokens: map[request.EndpointLimit]int{tickerOrderBookEPL: 1, nonMatchingEPL: -1}, sent: 1, err: request.ErrDelayNotAllowed},
			{name: "retried over the non-matching engine limit", retries: 1, tokens: map[request.EndpointLimit]int{tickerOrderBookEPL: -1, nonMatchingEPL: 1}, sent: 1, err: request.ErrDelayNotAllowed},
			{name: "retried within both limits", retries: 1, tokens: map[request.EndpointLimit]int{tickerOrderBookEPL: 2, nonMatchingEPL: 2}, sent: 2},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, venue := newWebsocketTestExchange(t)
				limited, noDelay := newLimitedServerExchange(t, http.NotFoundHandler(), tc.tokens)
				require.NoError(t, ex.SetRequester(limited.Requester), "SetRequester must not error")
				venue.retryNext("public/get_time", tc.retries)
				ctx := noDelay
				if tc.noRetry {
					ctx = request.WithRetryNotAllowed(ctx)
				}
				var result types.Time
				err := ex.SendWebsocketRequest(ctx, tickerOrderBookEPL, "public/get_time", nil, &result)
				assert.ErrorIs(t, err, tc.err, "SendWebsocketRequest should wait on both limits before each attempt of a ticker or order book request")
				assert.Len(t, venue.received("public/get_time"), tc.sent, "SendWebsocketRequest should send each attempt only within both limits")
			})
		}

		// The ticker and order book limit is waited on last, just before each attempt is sent, so a request the
		// non-matching engine limit refuses leaves its capacity
		t.Run("non-matching engine limit first", func(t *testing.T) {
			t.Parallel()
			ex, venue := newWebsocketTestExchange(t)
			limited, noDelay := newLimitedServerExchange(t, http.NotFoundHandler(), map[request.EndpointLimit]int{tickerOrderBookEPL: 1, nonMatchingEPL: 0})
			require.NoError(t, ex.SetRequester(limited.Requester), "SetRequester must not error")
			var result types.Time
			err := ex.SendWebsocketRequest(noDelay, tickerOrderBookEPL, "public/get_time", nil, &result)
			require.ErrorIs(t, err, request.ErrDelayNotAllowed, "SendWebsocketRequest must refuse a request over the non-matching engine limit")
			ex.Requester.GetRateLimiterDefinitions()[nonMatchingEPL] = request.NewRateLimitWithWeight(0, 0, 1)
			require.NoError(t, ex.SendWebsocketRequest(noDelay, tickerOrderBookEPL, "public/get_time", nil, &result), "SendWebsocketRequest must send the next request within both limits")
			assert.Len(t, venue.received("public/get_time"), 1, "SendWebsocketRequest should send only the request both limits admit")
		})
	})
}

func TestCheckConnection(t *testing.T) {
	t.Parallel()
	client, other := &accounts.Credentials{Key: testClientID}, &accounts.Credentials{Key: "other-client-id"}
	for _, tc := range []struct {
		name   string
		method string
		login  *accounts.Credentials
		// direct makes the request as a WebsocketAPI method does, for whichever client is logged in
		direct bool
		// stopped stops authenticated requests, as a failed login does
		stopped bool
		dropped bool
		err     error
	}{
		{name: "a private request, logged in as its client", method: "private/buy", login: client},
		{name: "a private request, logged in as another client", method: "private/buy", login: other, err: errWebsocketNotAuthenticated},
		{name: "a private request, its login not known", method: "private/buy", err: errWebsocketNotAuthenticated},
		{name: "a private request, authenticated requests stopped", method: "private/buy", login: client, stopped: true, err: errWebsocketNotAuthenticated},
		{name: "a private request, its connection dropped", method: "private/buy", login: client, dropped: true, err: websocket.ErrNotConnected},
		{name: "a direct private request, logged in as another client", method: "private/buy", login: other, direct: true},
		{name: "a direct private request, its login not known", method: "private/buy", direct: true},
		{name: "a direct private request, authenticated requests stopped", method: "private/buy", login: client, direct: true, stopped: true, err: errWebsocketNotAuthenticated},
		{name: "a public request, logged in as another client", method: "public/ticker", login: other},
		{name: "a public request, authenticated requests stopped", method: "public/ticker", stopped: true},
		{name: "a public request, its connection dropped", method: "public/ticker", dropped: true, err: websocket.ErrNotConnected},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			ex.Websocket.SetCanUseAuthenticatedEndpoints(!tc.stopped)
			ctx := t.Context()
			if !tc.direct {
				ctx = withClient(ctx, client)
			}
			conn := &answeringConnection{dropped: tc.dropped}
			ex.beginLogin(conn)(tc.login)
			err := ex.checkConnection(ctx, conn, tc.method)
			assert.ErrorIsf(t, err, tc.err, "checkConnection should return why the connection cannot carry %s", tc.name)
			if tc.err != nil {
				assert.ErrorContains(t, err, tc.method, "checkConnection should name the method it refuses")
			}
		})
	}
	for _, tc := range missingConnections {
		t.Run("a "+tc.name+" connection", func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, newTestExchange(t).checkConnection(t.Context(), tc.conn, "public/ticker"), websocket.ErrNotConnected, "checkConnection should report a %s connection as not connected", tc.name)
		})
	}
}

func TestSendWebsocketRequestOverConnection(t *testing.T) {
	t.Parallel()
	ex, venue := newWebsocketTestExchange(t)
	var result types.Time
	require.NoError(t, ex.sendWebsocketRequest(t.Context(), subscriptionConnection(t, ex), nonMatchingEPL, "public/get_time", nil, &result), "sendWebsocketRequest must not error")
	assert.NotZero(t, result, "sendWebsocketRequest should decode the result")
	if mockTests {
		requests := venue.received("public/get_time")
		require.Len(t, requests, 1, "sendWebsocketRequest must send one request")
		assert.Equal(t, subscriptionVenueConnection, requests[0].connection, "sendWebsocketRequest should send over the connection given")
	}

	err := ex.sendWebsocketRequest(t.Context(), undialledConnection(t, ex), nonMatchingEPL, "public/get_time", nil, &result)
	assert.ErrorIs(t, err, websocket.ErrNotConnected, "sendWebsocketRequest should error on a connection that is not connected")
	t.Run("missing connection", func(t *testing.T) {
		t.Parallel()
		for _, tc := range missingConnections {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var decoded types.Time
				err := newTestExchange(t).sendWebsocketRequest(t.Context(), tc.conn, nonMatchingEPL, "public/get_time", nil, &decoded)
				assert.ErrorIsf(t, err, websocket.ErrNotConnected, "sendWebsocketRequest should report a %s connection as not connected", tc.name)
			})
		}
	})
	t.Run("missing, null and empty results", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock websocket venue's answers are checked in mock mode")
		}
		shapes, shapesVenue := newWebsocketTestExchange(t)
		conn := subscriptionConnection(t, shapes)
		// The cases share the mock, which answers only the next request of a method as told, so they run serially
		testResultShapes(t, "sendWebsocketRequest", false, func(t *testing.T, reply string, result any) error {
			t.Helper()
			shapesVenue.answerNext("public/ticker", reply)
			return shapes.sendWebsocketRequest(t.Context(), conn, tickerOrderBookEPL, "public/ticker", nil, result)
		})
	})
	if mockTests {
		venue.answerNext("public/get_time", `{"result":"soon"}`)
		assert.Error(t, ex.sendWebsocketRequest(t.Context(), subscriptionConnection(t, ex), nonMatchingEPL, "public/get_time", nil, &result), "sendWebsocketRequest should return a result it cannot decode")

		// The cases below compare what the mock websocket has received so far, so they run serially
		t.Run("rate limit failure", func(t *testing.T) {
			// An aborted rate limit barrier fails a request's rate limit, which the limiters every Exchange shares cannot be
			// made to do for one test
			contexts, err := request.NewRateLimitBarrierContexts(t.Context(), 2)
			require.NoError(t, err, "NewRateLimitBarrierContexts must not error")
			request.AbortRateLimitBarrier(contexts[0])
			requests := len(venue.received("public/get_time"))
			assert.ErrorIs(t, ex.sendWebsocketRequest(contexts[1], subscriptionConnection(t, ex), nonMatchingEPL, "public/get_time", nil, &result), request.ErrRateLimitBarrierRejected, "sendWebsocketRequest should return a rate limit failure")
			assert.Len(t, venue.received("public/get_time"), requests, "sendWebsocketRequest should send nothing once its rate limit fails")
		})
		t.Run("exchange without a rate limiter", func(t *testing.T) {
			// The connection refuses an aborted barrier too, so an exchange without a requester shows the request's own rate
			// limit is checked
			unlimited := new(Exchange)
			unlimited.Websocket = ex.Websocket
			requests := len(venue.received("public/get_time"))
			assert.ErrorIs(t, unlimited.sendWebsocketRequest(t.Context(), subscriptionConnection(t, ex), nonMatchingEPL, "public/get_time", nil, &result), request.ErrRequestSystemIsNil, "sendWebsocketRequest should return its own rate limit's failure")
			assert.Len(t, venue.received("public/get_time"), requests, "sendWebsocketRequest should send nothing without a rate limiter")
		})
	}

	login, other := &accounts.Credentials{Key: testClientID}, &accounts.Credentials{Key: "other-client-id"}
	for _, tc := range []struct {
		name string
		// login is the client the connection is logged in as, and next the one it is once Deribit has asked for a retry
		login, next *accounts.Credentials
		// dropped drops the connection, and stopped stops authenticated requests, once Deribit has asked for a retry
		dropped, stopped bool
		// direct sends the request as a WebsocketAPI method does, for whichever client is logged in
		direct bool
		sent   int
		err    error
	}{
		{name: "logged in as its client", login: login, next: login, sent: 2},
		{name: "logged in as another client", login: other, next: other, err: errWebsocketNotAuthenticated},
		{name: "not known to be logged in", err: errWebsocketNotAuthenticated},
		{name: "logged in as another client before its retry", login: login, next: other, sent: 1, err: errWebsocketNotAuthenticated},
		{name: "whose login is forgotten before its retry", login: login, sent: 1, err: errWebsocketNotAuthenticated},
		{name: "dropped before its retry", login: login, next: login, dropped: true, sent: 1, err: websocket.ErrNotConnected},
		{name: "logged in as another client, for a direct call", login: other, next: other, direct: true, sent: 2},
		{name: "dropped before its retry, for a direct call", login: other, next: other, dropped: true, direct: true, sent: 1, err: websocket.ErrNotConnected},
		{name: "whose authenticated requests stop before its retry, for a direct call", login: other, next: other, stopped: true, direct: true, sent: 1, err: errWebsocketNotAuthenticated},
	} {
		t.Run("a private request on a connection "+tc.name, func(t *testing.T) {
			t.Parallel()
			// The rate limit admits one request more than the connection should be sent, and refuses the next at once
			ex, noDelay := newLimitedServerExchange(t, http.NotFoundHandler(), map[request.EndpointLimit]int{matchingEPL: tc.sent + 1})
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			ctx := noDelay
			if !tc.direct {
				var err error
				ctx, _, err = ex.privateCall(ctx)
				require.NoError(t, err, "privateCall must not error")
			}
			var sent int
			conn := new(answeringConnection)
			conn.answer = func() string {
				sent++
				if sent == 1 {
					conn.dropped = tc.dropped
					ex.Websocket.SetCanUseAuthenticatedEndpoints(!tc.stopped)
					ex.beginLogin(conn)(tc.next)
					return retryReply
				}
				return `{"result":"ok"}`
			}
			ex.beginLogin(conn)(tc.login)
			assert.ErrorIs(t, ex.sendWebsocketRequest(ctx, conn, matchingEPL, "private/buy", nil, nil), tc.err, "sendWebsocketRequest should refuse a request its connection cannot carry")
			assert.Equal(t, tc.sent, sent, "sendWebsocketRequest should send each attempt only over a connection that can carry it")
			assert.NoError(t, ex.Requester.InitiateRateLimit(noDelay, matchingEPL), "sendWebsocketRequest should leave the rate limit of an attempt it does not send")
		})
	}
	logInOther := func(ex *Exchange, conn *answeringConnection) { ex.beginLogin(conn)(other) }
	stopRequests := func(ex *Exchange, _ *answeringConnection) { ex.Websocket.SetCanUseAuthenticatedEndpoints(false) }
	dropConnection := func(_ *Exchange, conn *answeringConnection) { conn.dropped = true }
	for _, tc := range []struct {
		name string
		// direct makes the request as a WebsocketAPI method does, for whichever client is logged in
		direct bool
		change func(*Exchange, *answeringConnection)
		sent   int
		err    error
	}{
		{name: "another client logs its connection in", err: errWebsocketNotAuthenticated, change: logInOther},
		{name: "authenticated requests stop", err: errWebsocketNotAuthenticated, change: stopRequests},
		{name: "its connection drops", err: websocket.ErrNotConnected, change: dropConnection},
		{name: "another client logs its connection in, for a direct call", direct: true, sent: 1, change: logInOther},
		{name: "authenticated requests stop, for a direct call", direct: true, err: errWebsocketNotAuthenticated, change: stopRequests},
		{name: "its connection drops, for a direct call", direct: true, err: websocket.ErrNotConnected, change: dropConnection},
	} {
		t.Run("a private request waiting on its rate limit when "+tc.name, func(t *testing.T) {
			t.Parallel()
			// The limits are the exchange's own, as the bubble's clock is behind the one the shared limits have counted by
			ex, _ := newLimitedServerExchange(t, http.NotFoundHandler(), map[request.EndpointLimit]int{matchingEPL: 1})
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			synctest.Test(t, func(t *testing.T) {
				var sent int
				conn := &answeringConnection{answer: func() string {
					sent++
					return `{"result":"ok"}`
				}}
				ex.beginLogin(conn)(login)
				// The barrier holds the request at its rate limit until its other participant arrives
				contexts, err := request.NewRateLimitBarrierContexts(t.Context(), 2)
				require.NoError(t, err, "NewRateLimitBarrierContexts must not error")
				ctx := contexts[0]
				if !tc.direct {
					ctx, _, err = ex.privateCall(ctx)
					require.NoError(t, err, "privateCall must not error")
				}
				result := make(chan error, 1)
				go func() { result <- ex.sendWebsocketRequest(ctx, conn, matchingEPL, "private/buy", nil, nil) }()
				synctest.Wait()
				require.Empty(t, result, "sendWebsocketRequest must wait on its rate limit")
				tc.change(ex, conn)
				require.NoError(t, request.WaitForRateLimitBarrier(contexts[1]), "WaitForRateLimitBarrier must not error")
				assert.ErrorIs(t, <-result, tc.err, "sendWebsocketRequest should refuse a request its connection can no longer carry")
				assert.Equal(t, tc.sent, sent, "sendWebsocketRequest should send only a request its connection can still carry")
			})
		})
	}

	unauthenticated := newTestExchange(t)
	unauthenticated.Websocket.SetCanUseAuthenticatedEndpoints(false)
	err = unauthenticated.sendWebsocketRequest(t.Context(), undialledConnection(t, unauthenticated), nonMatchingEPL, "private/get_positions", nil, nil)
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "sendWebsocketRequest should refuse a private method unless authenticated requests are allowed")
}

func TestRequestConnection(t *testing.T) {
	t.Parallel()
	ex, _ := newWebsocketTestExchange(t)
	conn, err := ex.requestConnection("public/get_time")
	require.NoError(t, err, "requestConnection must not error")
	assert.Same(t, requestConnection(t, ex), conn, "requestConnection should return the request connection")
	assert.NotSame(t, subscriptionConnection(t, ex), conn, "requestConnection should not return a subscription connection")

	_, err = newTestExchange(t).requestConnection("public/get_time")
	assert.ErrorIs(t, err, websocket.ErrNotConnected, "requestConnection should error without a connection")
	assert.ErrorContains(t, err, "public/get_time", "requestConnection should name the method that needed the connection")
}

// unacknowledgedChannel marks a channel the mock websocket does not acknowledge subscribing or unsubscribing
const unacknowledgedChannel = "unacknowledged"

// relayed returns the next payload an exchange's data handler holds, failing the test when it holds none
func relayed(t *testing.T, ex *Exchange) any {
	t.Helper()
	select {
	case msg := <-ex.Websocket.DataHandler.C:
		return msg.Data
	default:
		require.Fail(t, "the data handler must hold a payload")
		return nil
	}
}

// assertRelayedConcurrently runs handle on its own goroutine, as the websocket reader runs beside the data handler's
// consumer, and compares the payload it relays with exp on receipt, so under the race detector a handler that changes
// the payload after relaying it fails
func assertRelayedConcurrently(t *testing.T, ex *Exchange, exp any, msg string, handle func(context.Context) error) {
	t.Helper()
	const end = "the handler returned"
	handled := make(chan error, 1)
	go func() {
		err := handle(t.Context())
		// Sent once the handler returns, it ends the receive below when the handler relays nothing
		assert.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), end), "Send should not error")
		handled <- err
	}()
	// Comparing before waiting for the handler to return leaves the comparison unordered with anything it does after
	// relaying
	payload := <-ex.Websocket.DataHandler.C
	assert.Equal(t, exp, payload.Data, msg)
	require.NoError(t, <-handled, "the handler must not error")
	assert.Equal(t, end, relayed(t, ex), "the handler should relay one payload")
}

// assertNothingRelayed checks an exchange's data handler holds no payload
func assertNothingRelayed(t *testing.T, ex *Exchange) {
	t.Helper()
	select {
	case msg := <-ex.Websocket.DataHandler.C:
		assert.Failf(t, "the data handler should hold no payload", "got %T: %v", msg.Data, msg.Data)
	default:
	}
}

// notification returns a subscription notification of a channel carrying data
func notification(channel, data string) []byte {
	return []byte(`{"jsonrpc":"2.0","method":"subscription","params":{"channel":"` + channel + `","data":` + data + `}}`)
}

func TestWebsocketAPI(t *testing.T) {
	t.Parallel()
	ex, other := newTestExchange(t), new(Exchange)
	assert.Same(t, ex, ex.WebsocketAPI().e, "WebsocketAPI should call the exchange's methods")
	assert.Same(t, other, other.WebsocketAPI().e, "WebsocketAPI should call the methods of the exchange it is taken from")
}

func TestWebsocketConnect(t *testing.T) { //nolint:tparallel // Its limits can run out beside other tests, so only its cases run in parallel
	ex, venue := newWebsocketTestExchange(t)
	assert.True(t, requestConnection(t, ex).IsConnected(), "WebsocketConnect should dial the request connection")
	assert.True(t, subscriptionConnection(t, ex).IsConnected(), "WebsocketConnect should dial the subscription connection")
	if mockTests {
		require.Equal(t, 2, venue.connectionCount(), "the manager must connect the request connection and a subscription connection")
		for connection := requestVenueConnection; connection <= subscriptionVenueConnection; connection++ {
			heartbeats := venue.receivedOn(connection, "public/set_heartbeat")
			require.Lenf(t, heartbeats, 1, "WebsocketConnect must set the heartbeat of connection %d", connection)
			assert.JSONEqf(t, `{"interval":15}`, string(heartbeats[0].Params), "WebsocketConnect should ask connection %d for a heartbeat every 15 seconds", connection)
			assert.Lenf(t, venue.receivedOn(connection, "public/auth"), 1, "the manager should log connection %d in with credentials", connection)
		}
	}

	disabled := newTestExchange(t)
	require.NoError(t, disabled.Websocket.Disable(), "Disable must not error")
	assert.ErrorIs(t, disabled.WebsocketConnect(t.Context(), undialledConnection(t, disabled)), websocket.ErrWebsocketNotEnabled, "WebsocketConnect should refuse a disabled websocket")
	disabledExchange := newTestExchange(t)
	disabledExchange.SetEnabled(false)
	assert.ErrorIs(t, disabledExchange.WebsocketConnect(t.Context(), undialledConnection(t, disabledExchange)), websocket.ErrWebsocketNotEnabled, "WebsocketConnect should refuse a disabled exchange")

	t.Run("after a failed login", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the live tests share one websocket, which a failed login would leave unauthenticated")
		}
		url, venue := startWebsocketVenue(t)
		ex := newTestExchange(t)
		require.NoError(t, ex.Websocket.SetAllConnectionURLs(url), "SetAllConnectionURLs must not error")
		ex.Features.Subscriptions = subscription.List{}
		ex.Websocket.SetSubscriptionsNotRequired()
		ex.API.AuthenticatedWebsocketSupport = true
		// The mock websocket authenticates only the test client ID's signature
		rejected, accepted := &accounts.Credentials{Key: "other-client-id", Secret: testClientSecret}, &accounts.Credentials{Key: testClientID, Secret: testClientSecret}
		ex.SetCredentials(rejected)
		t.Cleanup(func() {
			if ex.Websocket.IsEnabled() {
				assert.NoError(t, ex.Websocket.Disable(), "Disable should not error")
			}
			if err := ex.Websocket.Shutdown(); err != nil {
				assert.ErrorIs(t, err, websocket.ErrNotConnected, "Shutdown should only fail when the websocket is shut down already")
			}
		})
		require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must connect, though the request connection's login fails")
		assert.False(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "a failed login should stop authenticated requests")
		requests := venue.received("public/auth")
		require.Len(t, requests, 1, "a failed login must stop the manager logging the other connections in")
		assert.Equal(t, requestVenueConnection, requests[0].connection, "the manager should log the request connection in first")
		assert.True(t, subscriptionConnection(t, ex).IsConnected(), "the manager should still connect the subscription connection")

		// Each later cycle of connections logs in again, whether a flush, which reconnects without the manager's Connect, or
		// the manager connects it; the cycles run serially and in order, as each reconnects the websocket the one before left
		for _, tc := range []struct {
			name          string
			creds         *accounts.Credentials
			authenticated bool
			connect       func(*testing.T) error
		}{
			{"flushed", accepted, true, func(t *testing.T) error {
				t.Helper()
				return ex.Websocket.FlushChannels(t.Context())
			}},
			{"flushed after a failed login", rejected, false, func(t *testing.T) error {
				t.Helper()
				return ex.Websocket.FlushChannels(t.Context())
			}},
			{"reconnected by the connection monitor", accepted, true, func(t *testing.T) error {
				t.Helper()
				// Deribit dropping the request connection of the last cycle has the connection monitor connect the websocket again
				connections := venue.connectionCount()
				venue.drop(t, connections+requestVenueConnection-subscriptionVenueConnection)
				if !assert.Eventually(t, func() bool {
					return ex.Websocket.IsConnected() && venue.connectionCount() == connections+subscriptionVenueConnection
				}, 10*time.Second, time.Millisecond, "the connection monitor should connect the websocket again") {
					return websocket.ErrNotConnected
				}
				return nil
			}},
			{"connected again", accepted, true, func(t *testing.T) error {
				t.Helper()
				disconnectWebsocket(t, ex)
				return ex.Websocket.Enable(t.Context())
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				ex.SetCredentials(tc.creds)
				logins := len(venue.received("public/auth"))
				connections := venue.connectionCount()
				require.NoErrorf(t, tc.connect(t), "the websocket must connect again when %s", tc.name)
				assert.Equalf(t, tc.authenticated, ex.Websocket.CanUseAuthenticatedEndpoints(), "the websocket %s should allow authenticated requests only after a login", tc.name)
				requests := venue.received("public/auth")[logins:]
				connectionsLoggedIn := make([]int, len(requests))
				for i := range requests {
					connectionsLoggedIn[i] = requests[i].connection
				}
				exp := []int{connections + requestVenueConnection}
				if tc.authenticated {
					exp = append(exp, connections+subscriptionVenueConnection)
				}
				assert.Equalf(t, exp, connectionsLoggedIn, "the websocket %s should log its new connections in, stopping at a failed login", tc.name)
			})
		}
	})

	t.Run("by a caller with other credentials", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the live tests share one websocket, which a flush would reconnect")
		}
		ex, _ := newWebsocketTestExchange(t)
		configured, err := ex.GetCredentials(t.Context())
		require.NoError(t, err, "GetCredentials must not error")
		ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "other-client-id", Secret: testClientSecret})
		require.NoError(t, ex.Websocket.FlushChannels(accounts.DeploySubAccountOverrideToContext(ctx, "sub")), "FlushChannels must connect the websocket again")
		assert.Equal(t, configured, ex.connectionLogin(requestConnection(t, ex)), "the manager should log the request connection in as the configured account")
		assert.Equal(t, configured, ex.connectionLogin(subscriptionConnection(t, ex)), "the manager should log the subscription connection in as the configured account")
	})

	t.Run("heartbeats refused", func(t *testing.T) {
		t.Parallel()
		url, venue := startWebsocketVenue(t)
		venue.refuse("public/set_heartbeat", 2)
		ex := newTestExchange(t)
		require.NoError(t, ex.Websocket.SetAllConnectionURLs(url), "SetAllConnectionURLs must not error")
		ex.Features.Subscriptions = subscription.List{}
		ex.Websocket.SetSubscriptionsNotRequired()
		t.Cleanup(func() { disconnectWebsocket(t, ex) })
		require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must connect though Deribit refuses the heartbeats")
		require.Eventually(t, func() bool { return len(venue.received("public/set_heartbeat")) == 2 }, 5*time.Second, time.Millisecond, "each connection must ask for heartbeats")
		// A request answered after the refusals on the request connection, whose reader matches answers in order
		var result types.Time
		require.NoError(t, ex.SendWebsocketRequest(t.Context(), nonMatchingEPL, "public/get_time", nil, &result), "SendWebsocketRequest must not error")
		assert.True(t, requestConnection(t, ex).IsConnected(), "a refused heartbeat should leave the request connection connected")
		assert.True(t, subscriptionConnection(t, ex).IsConnected(), "a refused heartbeat should leave the subscription connection connected")
	})

	unreachable := newTestExchange(t)
	require.NoError(t, unreachable.Websocket.SetAllConnectionURLs("ws://127.0.0.1:1"), "SetAllConnectionURLs must not error")
	assert.Error(t, unreachable.WebsocketConnect(t.Context(), undialledConnection(t, unreachable)), "WebsocketConnect should return a failed dial")

	if !mockTests {
		return
	}
	_, unauthenticatedVenue := newUnauthenticatedWebsocketTestExchange(t)
	assert.Empty(t, unauthenticatedVenue.received("public/auth"), "the manager should not log connections in without authenticated websocket support")
}

func TestConnectRequestConnection(t *testing.T) { //nolint:tparallel // Its cases run serially on one exchange, so the last allows authenticated requests again after one without support
	t.Parallel()
	ex := newTestExchange(t)
	require.NoError(t, ex.Websocket.Disable(), "Disable must not error")
	// The cases run serially and in order on one exchange, as the last allows authenticated requests again after the case
	// before it stopped them
	for _, tc := range []struct {
		name      string
		supported bool
	}{
		{name: "supported", supported: true},
		{name: "unsupported"},
		{name: "supported again", supported: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex.API.AuthenticatedWebsocketSupport = tc.supported
			ex.Websocket.SetCanUseAuthenticatedEndpoints(!tc.supported)
			last := undialledConnection(t, ex)
			ex.beginLogin(last)(&accounts.Credentials{Key: testClientID})
			// A wrapper method can look a login up as the manager connects, which the race detector reports without the lock
			var lookup sync.WaitGroup
			lookup.Go(func() { ex.connectionLogin(last) })
			assert.ErrorIs(t, ex.connectRequestConnection(t.Context(), undialledConnection(t, ex)), websocket.ErrWebsocketNotEnabled, "connectRequestConnection should connect as WebsocketConnect does")
			lookup.Wait()
			assert.Nil(t, ex.connectionLogin(last), "connectRequestConnection should forget the last cycle's logins")
			assert.Equalf(t, tc.supported, ex.Websocket.CanUseAuthenticatedEndpoints(), "connectRequestConnection should allow authenticated requests exactly when authenticated websocket support is %t", tc.supported)
		})
	}
	t.Run("as a login on the last cycle's connection fails", func(t *testing.T) {
		ex.API.AuthenticatedWebsocketSupport = true
		conn := undialledConnection(t, ex)
		var connecting sync.WaitGroup
		ex.allowPrivateRequests(&checkedConnection{checked: func() {
			connecting.Go(func() {
				assert.ErrorIs(t, ex.connectRequestConnection(t.Context(), conn), websocket.ErrWebsocketNotEnabled, "connectRequestConnection should connect as WebsocketConnect does")
			})
			// The failed login stops authenticated requests after this, by when a reset that did not wait for it is made
			time.Sleep(10 * time.Millisecond)
		}}, false)
		connecting.Wait()
		assert.True(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "connectRequestConnection should allow authenticated requests again once the login has stopped them")
	})

	if !mockTests {
		return
	}
	_, venue := newWebsocketTestExchange(t)
	assert.Len(t, venue.receivedOn(requestVenueConnection, "public/set_heartbeat"), 1, "connectRequestConnection should ask the request connection for heartbeats")
}

func TestConnectionLogin(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	conn, login := undialledConnection(t, ex), &accounts.Credentials{Key: testClientID}
	assert.Nil(t, ex.connectionLogin(nil), "connectionLogin should return nil without a connection")
	assert.Nil(t, ex.connectionLogin(conn), "connectionLogin should return nil for a connection not logged in")
	ex.beginLogin(conn)(login)
	assert.Equal(t, login, ex.connectionLogin(conn), "connectionLogin should return the credentials the connection logged in with")
	assert.Nil(t, ex.connectionLogin(undialledConnection(t, ex)), "connectionLogin should return nil for a connection when another has logged in")
}

func TestBeginLogin(t *testing.T) {
	t.Parallel()
	first, second := &accounts.Credentials{Key: testClientID}, &accounts.Credentials{Key: "other-client-id"}

	t.Run("one after another", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		conn := undialledConnection(t, ex)
		for _, login := range []*accounts.Credentials{first, second, nil, first} {
			end := ex.beginLogin(conn)
			assert.Nil(t, ex.connectionLogin(conn), "beginLogin should forget the login before it")
			end(login)
			assert.Equal(t, login, ex.connectionLogin(conn), "beginLogin should record the credentials a login ends with")
		}
	})

	for name, ending := range map[string][]int{
		"overlapping, the first ending first": {0, 1},
		"overlapping, the first ending last":  {1, 0},
		"three overlapping":                   {0, 1, 2},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			conn := undialledConnection(t, ex)
			logins := []*accounts.Credentials{first, second, first}
			var ends []func(*accounts.Credentials)
			for range ending {
				ends = append(ends, ex.beginLogin(conn))
			}
			for _, i := range ending {
				ends[i](logins[i])
				assert.Nil(t, ex.connectionLogin(conn), "beginLogin should leave the login unknown after one that overlapped another")
			}
			ex.beginLogin(conn)(first)
			assert.Equal(t, first, ex.connectionLogin(conn), "beginLogin should record the next login, which overlaps none")
		})
	}

	t.Run("overlapping in a chain", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		conn := undialledConnection(t, ex)
		endFirst, endSecond := ex.beginLogin(conn), ex.beginLogin(conn)
		endFirst(first)
		endThird := ex.beginLogin(conn)
		endSecond(second)
		endThird(first)
		assert.Nil(t, ex.connectionLogin(conn), "beginLogin should leave the login unknown after a third that overlapped only the second")
	})

	t.Run("beside another connection's", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		conn, other := undialledConnection(t, ex), undialledConnection(t, ex)
		endFirst, endSecond := ex.beginLogin(conn), ex.beginLogin(other)
		endFirst(first)
		endSecond(second)
		assert.Equal(t, first, ex.connectionLogin(conn), "beginLogin should record a connection's login beside another connection's")
		assert.Equal(t, second, ex.connectionLogin(other), "beginLogin should record the other connection's login too")
	})

	t.Run("from many goroutines", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		conn := undialledConnection(t, ex)
		// The race detector reports a record read or changed without its lock, which a goroutine that both logs in and looks
		// a login up could hide
		var logins sync.WaitGroup
		for range 8 {
			logins.Go(func() { ex.beginLogin(conn)(second) })
			logins.Go(func() { ex.connectionLogin(conn) })
		}
		logins.Wait()
		ex.beginLogin(conn)(first)
		assert.Equal(t, first, ex.connectionLogin(conn), "beginLogin should record a login once the others have ended")
	})
}

func TestAllowPrivateRequests(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name             string
		dropped, allowed bool
	}{
		{name: "allowed by a login on a connection still connected", allowed: true},
		{name: "stopped by a login on a connection still connected"},
		{name: "not allowed by a login on a connection that has gone", dropped: true, allowed: true},
		{name: "not stopped by a login on a connection that has gone", dropped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			ex.Websocket.SetCanUseAuthenticatedEndpoints(!tc.allowed)
			ex.allowPrivateRequests(&answeringConnection{dropped: tc.dropped}, tc.allowed)
			assert.Equal(t, tc.allowed != tc.dropped, ex.Websocket.CanUseAuthenticatedEndpoints(), "allowPrivateRequests should change only the setting of a login whose connection is still connected")
		})
	}

	t.Run("locked against the manager connecting again", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		// Another goroutine takes the lock as soon as it can once the connection is checked, and must find the change made.
		// It can still find it made when the lock is released too early, so the test keeps trying for a while
		for start := time.Now(); time.Since(start) < 100*time.Millisecond; {
			ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
			var waiting, waited sync.WaitGroup
			var allowed bool
			ex.allowPrivateRequests(&checkedConnection{checked: func() {
				waiting.Add(1)
				waited.Go(func() {
					waiting.Done()
					// Lock would wake it only after the change
					for locked := false; !locked; {
						locked = ex.loginMtx.TryLock()
					}
					defer ex.loginMtx.Unlock()
					allowed = ex.Websocket.CanUseAuthenticatedEndpoints()
				})
				waiting.Wait()
			}}, true)
			waited.Wait()
			require.True(t, allowed, "allowPrivateRequests must hold the lock from the connection's check until the change")
		}
	})
}

// checkedConnection is a connected connection that runs a function as it is asked whether it is connected
type checkedConnection struct {
	websocket.Connection
	checked func()
}

// IsConnected reports the connection as connected
func (c *checkedConnection) IsConnected() bool {
	c.checked()
	return true
}

func TestConfiguredAccount(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	configured, err := ex.GetCredentials(t.Context())
	require.NoError(t, err, "GetCredentials must not error")
	for name, ctx := range map[string]context.Context{
		"nothing carried":        t.Context(),
		"credentials carried":    accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "other-client-id", Secret: "other-client-secret"}),
		"a sub-account override": accounts.DeploySubAccountOverrideToContext(t.Context(), "sub"),
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			creds, err := ex.GetCredentials(configuredAccount(ctx))
			require.NoError(t, err, "GetCredentials must not error")
			assert.Equal(t, configured, creds, "configuredAccount should select the configured credentials")
		})
	}
}

func TestSetWebsocketHeartbeat(t *testing.T) {
	t.Parallel()
	ex, venue := newWebsocketTestExchange(t)
	require.NoError(t, ex.setWebsocketHeartbeat(t.Context(), subscriptionConnection(t, ex)), "setWebsocketHeartbeat must not error")
	if mockTests {
		heartbeats := venue.receivedOn(subscriptionVenueConnection, "public/set_heartbeat")
		require.Len(t, heartbeats, 2, "setWebsocketHeartbeat must set the heartbeat of the connection given, which its connection set first")
		assert.JSONEq(t, `{"interval":15}`, string(heartbeats[1].Params), "setWebsocketHeartbeat should ask for a heartbeat every 15 seconds")

		venue.answerNext("public/set_heartbeat", `{"error":{"code":11050,"message":"bad_request"}}`)
		var apiErr *APIError
		require.ErrorAs(t, ex.setWebsocketHeartbeat(t.Context(), requestConnection(t, ex)), &apiErr, "setWebsocketHeartbeat must return Deribit's refusal")
		assert.Equal(t, int64(11050), apiErr.Code, "setWebsocketHeartbeat should return Deribit's error code")
		venue.answerNext("public/set_heartbeat", `{"result":"not ok"}`)
		assert.ErrorIs(t, ex.setWebsocketHeartbeat(t.Context(), requestConnection(t, ex)), errUnexpectedResult, "setWebsocketHeartbeat should refuse a result other than ok")
		assert.Len(t, venue.receivedOn(requestVenueConnection, "public/set_heartbeat"), 3, "setWebsocketHeartbeat should send each request over the connection given")
	}
	assert.ErrorIs(t, ex.setWebsocketHeartbeat(t.Context(), undialledConnection(t, ex)), websocket.ErrNotConnected, "setWebsocketHeartbeat should error without a connection")
}

// TestWebsocketHeartbeatAnswered is not parallel, as its limits can run out beside other tests
func TestWebsocketHeartbeatAnswered(t *testing.T) {
	if !mockTests {
		t.Skip("Deribit sends test requests at the heartbeat interval, which the live tests do not wait for")
	}
	_, venue := newWebsocketTestExchange(t)
	testRequest := []byte(`{"jsonrpc":"2.0","method":"heartbeat","params":{"type":"test_request"}}`)
	for connection := requestVenueConnection; connection <= subscriptionVenueConnection; connection++ {
		venue.push(t, connection, testRequest)
		require.Eventuallyf(t, func() bool {
			return len(venue.receivedOn(connection, "public/test")) == 1
		}, 5*time.Second, time.Millisecond, "a test request on connection %d must be answered", connection)
		assert.Len(t, venue.received("public/test"), connection, "a test request should be answered on the connection it arrived on alone")
	}
}

func TestWebsocketAuthenticate(t *testing.T) {
	t.Parallel()

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t)
		require.NoError(t, ex.websocketAuthenticate(t.Context(), subscriptionConnection(t, ex)), "websocketAuthenticate must not error")
		assert.True(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "websocketAuthenticate should leave authenticated requests allowed after a login")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		require.NoError(t, ex.websocketAuthenticate(t.Context(), subscriptionConnection(t, ex)), "websocketAuthenticate must not error")
		assert.True(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "websocketAuthenticate should leave authenticated requests allowed after a login")
		assert.Len(t, venue.receivedOn(subscriptionVenueConnection, "public/auth"), 2, "websocketAuthenticate should log the connection given in, which the manager logged in first")

		rejected, _ := newWebsocketTestExchange(t)
		rejected.SetCredentials(&accounts.Credentials{Key: "other-client-id", Secret: testClientSecret})
		require.NoError(t, rejected.websocketAuthenticate(t.Context(), subscriptionConnection(t, rejected)), "websocketAuthenticate must leave a connection whose login fails to serve public channels")
		assert.False(t, rejected.Websocket.CanUseAuthenticatedEndpoints(), "websocketAuthenticate should stop authenticated requests after a failed login")
		assert.True(t, subscriptionConnection(t, rejected).IsConnected(), "websocketAuthenticate should leave a connection whose login fails connected")
		assert.Nil(t, rejected.connectionLogin(subscriptionConnection(t, rejected)), "websocketAuthenticate should record no login after a failed one")
	})

	t.Run("mocked, with another account's credentials carried", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock venue refuses another client's login")
		}
		ex, _ := newWebsocketTestExchange(t)
		configured, err := ex.GetCredentials(t.Context())
		require.NoError(t, err, "GetCredentials must not error")
		conn := subscriptionConnection(t, ex)
		ex.beginLogin(conn)(nil)
		ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "other-client-id", Secret: testClientSecret})
		require.NoError(t, ex.websocketAuthenticate(ctx, conn), "websocketAuthenticate must not error")
		assert.Equal(t, configured, ex.connectionLogin(conn), "websocketAuthenticate should log the connection in as the configured account and record its credentials")
	})

	for name, gone := range map[string]bool{"still connected": false, "that has gone": true} {
		t.Run("without authenticated websocket support, on a connection "+name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			ex.API.AuthenticatedWebsocketSupport = false
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			require.NoError(t, ex.websocketAuthenticate(t.Context(), &answeringConnection{dropped: gone}), "websocketAuthenticate must not error without authenticated websocket support")
			assert.Equal(t, gone, ex.Websocket.CanUseAuthenticatedEndpoints(), "websocketAuthenticate should stop authenticated requests after a failed login only while its connection is connected")
		})
	}
}

func TestWebsocketLogin(t *testing.T) {
	t.Parallel()

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t)
		require.NoError(t, ex.wsLogin(t.Context(), requestConnection(t, ex)), "wsLogin must not error")
		assert.True(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "wsLogin should allow authenticated requests")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		before := time.Now().Truncate(time.Millisecond)
		require.NoError(t, ex.wsLogin(t.Context(), requestConnection(t, ex)), "wsLogin must not error")
		after := time.Now()
		assert.True(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "wsLogin should allow authenticated requests")
		requests := venue.receivedOn(requestVenueConnection, "public/auth")
		require.Len(t, requests, 2, "the manager and wsLogin must each log the request connection in")
		var sent struct {
			Timestamp int64  `json:"timestamp"`
			Nonce     string `json:"nonce"`
		}
		require.NoError(t, json.Unmarshal(requests[1].Params, &sent), "the authentication params must decode")
		assert.WithinRange(t, time.UnixMilli(sent.Timestamp), before, after, "wsLogin should send the current time")
		assert.NotEmpty(t, sent.Nonce, "wsLogin should send a nonce")
		signed, err := NewClientSignatureRequest(&accounts.Credentials{Key: testClientID, Secret: testClientSecret}, time.UnixMilli(sent.Timestamp), sent.Nonce, "")
		require.NoError(t, err, "NewClientSignatureRequest must not error")
		assert.JSONEq(t, `{"grant_type":"client_signature","client_id":"`+testClientID+`","timestamp":`+strconv.FormatInt(sent.Timestamp, 10)+`,"signature":"`+signed.Signature+`","nonce":"`+sent.Nonce+`"}`, string(requests[1].Params), "wsLogin should sign the time and nonce it sends with the client secret, and not send the secret")

		// The mock websocket authenticates only the test client ID's signature
		rejected, _ := newWebsocketTestExchange(t)
		rejected.SetCredentials(&accounts.Credentials{Key: "other-client-id", Secret: testClientSecret})
		var apiErr *APIError
		require.ErrorAs(t, rejected.wsLogin(t.Context(), requestConnection(t, rejected)), &apiErr, "wsLogin must return the authentication failure")
		assert.Equal(t, int64(13004), apiErr.Code, "wsLogin should return Deribit's invalid credentials error")
		assert.False(t, rejected.Websocket.CanUseAuthenticatedEndpoints(), "wsLogin should stop authenticated requests after a failure")
	})

	t.Run("refused after the manager replaces its connection", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the live tests share one websocket, which a flush would reconnect")
		}
		ex, _ := newWebsocketTestExchange(t)
		conn := &answeringConnection{Connection: requestConnection(t, ex), answer: func() string {
			assert.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels should connect the websocket again and log it in")
			return `{"error":{"code":13004,"message":"invalid_credentials"}}`
		}}
		var apiErr *APIError
		require.ErrorAs(t, ex.wsLogin(t.Context(), conn), &apiErr, "wsLogin must return the authentication failure")
		assert.True(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "wsLogin should not stop authenticated requests over the connection that replaced its own")
		require.ErrorIs(t, ex.wsLogin(t.Context(), conn), websocket.ErrNotConnected, "wsLogin must not log a connection in once it has gone")
		assert.True(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "wsLogin should not stop authenticated requests over the connection that replaced one gone before it")
	})

	t.Run("cancelled before it is answered", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock websocket venue holds its answer back in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		ctx, cancel := context.WithCancel(t.Context())
		venue.holdNext(t, "public/auth")
		venue.onArrival(func(string) { cancel() })
		require.ErrorIs(t, ex.wsLogin(ctx, requestConnection(t, ex)), context.Canceled, "wsLogin must return the cancellation")
		assert.False(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "wsLogin should stop authenticated requests after a login Deribit may have refused")
	})

	t.Run("credentials replaced as it is answered", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		ex.API.AuthenticatedWebsocketSupport = true
		account := &accounts.Credentials{Key: testClientID, Secret: testClientSecret}
		ex.SetCredentials(account)
		conn := &answeringConnection{answer: func() string {
			ex.SetCredentials(&accounts.Credentials{Key: "other-client-id", Secret: "other-client-secret"})
			return `{"result":{"access_token":"token"}}`
		}}
		require.NoError(t, ex.wsLogin(t.Context(), conn), "wsLogin must not error")
		assert.Equal(t, account, ex.connectionLogin(conn), "wsLogin should record the credentials it logged the connection in with")
	})

	unsupported := newTestExchange(t)
	unsupported.API.AuthenticatedWebsocketSupport = false
	assert.ErrorIs(t, unsupported.wsLogin(t.Context(), undialledConnection(t, unsupported)), exchange.ErrAuthenticationSupportNotEnabled, "wsLogin should need websocket authentication support")

	for _, tc := range []struct {
		name          string
		skipAuthCheck bool
		err           error
	}{
		{name: "credentials the exchange refuses", err: exchange.ErrCredentialsAreEmpty},
		{name: "credentials it cannot sign with", skipAuthCheck: true, err: errSignatureCredentials},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			ex.API.AuthenticatedWebsocketSupport = true
			ex.SkipAuthCheck = tc.skipAuthCheck
			ex.SetCredentials(&accounts.Credentials{})
			assert.ErrorIsf(t, ex.wsLogin(t.Context(), undialledConnection(t, ex)), tc.err, "wsLogin should reject %s", tc.name)
		})
	}
}

func TestWebsocketHandleData(t *testing.T) { //nolint:tparallel // Its limits can run out beside other tests, so only its cases run in parallel
	ex := newTestExchange(t)
	conn := undialledConnection(t, ex)
	assert.ErrorContains(t, ex.wsHandleData(t.Context(), conn, []byte(`{`)), "could not parse websocket data", "wsHandleData should reject malformed JSON")
	assert.ErrorIs(t, ex.wsHandleData(t.Context(), conn, []byte(`{"jsonrpc":"2.0","id":987654321,"result":"ok"}`)), websocket.ErrSignatureNotMatched, "wsHandleData should error for a response no request on the connection awaits")

	require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`{"jsonrpc":"2.0","method":"heartbeat","params":{"type":"heartbeat"}}`)), "wsHandleData must not error for a heartbeat")
	assertNothingRelayed(t, ex)

	require.NoError(t, ex.wsHandleData(t.Context(), conn, notification(ChannelPriceIndex+".btc_usd", `{"timestamp":1792107433668,"price":82119.87,"index_name":"btc_usd"}`)), "wsHandleData must not error for a notification")
	assert.IsType(t, &WebsocketPriceIndex{}, relayed(t, ex), "wsHandleData should pass a notification to its channel's handler")

	const unknown = `{"jsonrpc":"2.0","method":"bogus"}`
	require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(unknown)), "wsHandleData must not error for an unknown method")
	assert.Equal(t, websocket.UnhandledMessageWarning{Message: ex.Name + websocket.UnhandledMessage + unknown}, relayed(t, ex), "wsHandleData should relay an unknown method as unhandled")

	t.Run("a test request answered, not a heartbeat", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("only the mock websocket lists the answers it receives")
		}
		ex, venue := newWebsocketTestExchange(t)
		require.NoError(t, ex.wsHandleData(t.Context(), requestConnection(t, ex), []byte(`{"jsonrpc":"2.0","method":"heartbeat","params":{"type":"heartbeat"}}`)), "wsHandleData must not error for a heartbeat")
		require.NoError(t, ex.wsHandleData(t.Context(), subscriptionConnection(t, ex), []byte(`{"jsonrpc":"2.0","method":"heartbeat","params":{"type":"test_request"}}`)), "wsHandleData must not error for a test request")
		assert.Eventually(t, func() bool {
			return len(venue.receivedOn(subscriptionVenueConnection, "public/test")) == 1
		}, 5*time.Second, 10*time.Millisecond, "wsHandleData should answer a test request with a public/test request on the connection it arrived on")
		assert.Never(t, func() bool {
			return len(venue.received("public/test")) > 1
		}, 100*time.Millisecond, 10*time.Millisecond, "wsHandleData should not answer a heartbeat, nor a test request on another connection")
	})
}

func TestWebsocketAnswerHeartbeat(t *testing.T) {
	t.Parallel()
	ex, venue := newWebsocketTestExchange(t)
	ex.wsAnswerHeartbeat(t.Context(), subscriptionConnection(t, ex))
	if mockTests {
		requests := venue.received("public/test")
		require.Len(t, requests, 1, "wsAnswerHeartbeat must send a public/test request")
		assert.Empty(t, requests[0].Params, "wsAnswerHeartbeat should send no params")
		assert.Equal(t, subscriptionVenueConnection, requests[0].connection, "wsAnswerHeartbeat should answer on the connection given")
	}
	// Without a connection the failure is logged, as nothing awaits the answer
	ex.wsAnswerHeartbeat(t.Context(), undialledConnection(t, ex))
}

func TestWebsocketHandleNotification(t *testing.T) { //nolint:tparallel // Its notifications run serially on one exchange, so a notification that keeps fields of the one before fails
	t.Parallel()
	// The cases run serially and in order on ex, so a handler that carries a field from one notification to the next
	// fails.
	//
	// Each payload is trimmed from a live notification, except the private channels', which follow Deribit's documented
	// examples, and the rare announcements, instrument.creation and block_rfq.trades, which carry the data of their
	// public method recorded live
	ex := newTestExchange(t)
	for _, tc := range []struct {
		channel string
		data    string
		// relayedFirst holds what the handler relays, in order, before the notification's data
		relayedFirst []any
		exp          any
	}{
		{
			channel: "perpetual.BTC-PERPETUAL.100ms",
			data:    `{"index_price":82119.87,"interest":3.70194509563518e-05,"timestamp":1792107433899}`,
			exp:     &WebsocketPerpetualInterest{InstrumentName: "BTC-PERPETUAL", Timestamp: types.Time(time.UnixMilli(1792107433899)), IndexPrice: 82119.87, Interest: 3.70194509563518e-05},
		},
		{
			channel: "perpetual.ETH_USDC-PERPETUAL.100ms",
			data:    `{"index_price":1488.04,"interest":0.0,"timestamp":1796623720460}`,
			exp:     &WebsocketPerpetualInterest{InstrumentName: "ETH_USDC-PERPETUAL", Timestamp: types.Time(time.UnixMilli(1796623720460)), IndexPrice: 1488.04},
		},
		{
			channel: "deribit_price_index.btc_usd",
			data:    `{"timestamp":1792107433668,"price":82119.87,"index_name":"btc_usd"}`,
			exp:     &WebsocketPriceIndex{Timestamp: types.Time(time.UnixMilli(1792107433668)), IndexName: "btc_usd", Price: 82119.87},
		},
		{
			channel: "deribit_price_index.sol_usdc",
			data:    `{"timestamp":1792483554699,"price":103.8935,"index_name":"sol_usdc","mda_source":"primary","mda_version":1792160739946}`,
			exp:     &WebsocketPriceIndex{Timestamp: types.Time(time.UnixMilli(1792483554699)), IndexName: "sol_usdc", Price: 103.8935, MDASource: "primary", MDAVersion: 1792160739946},
		},
		{
			channel: "deribit_price_ranking.btc_usd",
			data:    `[{"enabled":false,"timestamp":1792107431589,"identifier":"binance","price":82134.55,"weight":0.0,"original_price":82134.55},{"enabled":true,"timestamp":1792107433000,"identifier":"coinbase","price":82120.08,"weight":20.0,"original_price":82120.08}]`,
			exp: &WebsocketPriceRankings{
				IndexName: "btc_usd",
				Components: []WebsocketPriceRanking{
					{Identifier: "binance", Timestamp: types.Time(time.UnixMilli(1792107431589)), OriginalPrice: 82134.55, Price: 82134.55},
					{Identifier: "coinbase", Enabled: true, Timestamp: types.Time(time.UnixMilli(1792107433000)), OriginalPrice: 82120.08, Price: 82120.08, Weight: 20},
				},
			},
		},
		{
			channel: "deribit_price_ranking.drbfix-btc_usdc",
			data:    `[{"enabled":true,"timestamp":1796623719556,"identifier":"binance","price":47942.21,"original_price":47942.21,"weight":16.666667},{"enabled":false,"timestamp":1796623719767,"identifier":"htx","price":48356.19,"original_price":48356.19,"weight":0.0}]`,
			exp: &WebsocketPriceRankings{
				IndexName: "drbfix-btc_usdc",
				Components: []WebsocketPriceRanking{
					{Identifier: "binance", Enabled: true, Timestamp: types.Time(time.UnixMilli(1796623719556)), OriginalPrice: 47942.21, Price: 47942.21, Weight: 16.666667},
					{Identifier: "htx", Timestamp: types.Time(time.UnixMilli(1796623719767)), OriginalPrice: 48356.19, Price: 48356.19},
				},
			},
		},
		{
			channel: "deribit_price_statistics.btc_usd",
			data:    `{"index_name":"btc_usd","fast_market":false,"change24h":636.83,"high24h":82540.38,"low24h":79699.63}`,
			exp:     &WebsocketPriceStatistics{IndexName: "btc_usd", Low24Hour: 79699.63, High24Hour: 82540.38, Change24Hour: 636.83},
		},
		{
			channel: "deribit_volatility_index.btc_usd",
			data:    `{"timestamp":1792107470023,"index_name":"btc_usd","volatility":38.76}`,
			exp:     &WebsocketVolatilityIndex{Timestamp: types.Time(time.UnixMilli(1792107470023)), IndexName: "btc_usd", Volatility: 38.76},
		},
		{
			channel: "markprice.options.btc_usd",
			data:    `[{"timestamp":1792107433944,"iv":0.3037,"instrument_name":"BTC-16OCT26-83000-P","mark_price":0.0113}]`,
			exp:     &[]WebsocketMarkPriceOption{{Timestamp: types.Time(time.UnixMilli(1792107433944)), InstrumentName: "BTC-16OCT26-83000-P", MarkPrice: 0.0113, ImpliedVolatility: 0.3037}},
		},
		{
			channel: "estimated_expiration_price.btc_usd",
			data:    `{"seconds":30164,"timestamp":1792107436016,"price":82119.57,"is_estimated":false}`,
			exp:     &WebsocketEstimatedExpirationPrice{IndexName: "btc_usd", Timestamp: types.Time(time.UnixMilli(1792107436016)), TimeToExpiry: types.DurationSeconds(30164 * time.Second), Price: 82119.57},
		},
		{
			channel: "estimated_expiration_price.eth_usdc",
			data:    `{"seconds":6676,"timestamp":1796623724061,"price":1487.51,"is_estimated":false}`,
			exp:     &WebsocketEstimatedExpirationPrice{IndexName: "eth_usdc", Timestamp: types.Time(time.UnixMilli(1796623724061)), TimeToExpiry: types.DurationSeconds(6676 * time.Second), Price: 1487.51},
		},
		{
			channel: "instrument.state.any.any",
			data:    `{"timestamp":1792107544433,"state":"inactive","instrument_name":"BTC-CCAL-18OCT26_16OCT26-83000"}`,
			exp:     &WebsocketInstrumentState{Timestamp: types.Time(time.UnixMilli(1792107544433)), InstrumentName: "BTC-CCAL-18OCT26_16OCT26-83000", State: "inactive"},
		},
		{
			channel: "platform_state",
			data:    `{"locked":false,"price_index":"arb_usdc","reasons":[]}`,
			exp:     &WebsocketPlatformState{PriceIndex: "arb_usdc", Reasons: json.RawMessage(`[]`)},
		},
		{
			channel: "platform_state.public_methods_state",
			data:    `{"allow_unauthenticated_public_requests":true}`,
			exp:     &WebsocketPublicMethodsState{AllowUnauthenticatedPublicRequests: true},
		},
		{
			channel: "user.lock",
			data:    `{"currency":"ALL","locked":true}`,
			exp:     &WebsocketUserLock{Currency: currency.NewCode("ALL"), Locked: true},
		},
		{
			channel: "user.liquidation",
			data:    `{"state":"liquidation_started","user_id":12345,"isolated":false,"currency":"BTC","margin_balance":0.5,"maintenance_margin":0.6,"initial_margin":0.8,"close_out_margin":0.3,"equity":0.5,"timestamp":1711468632693}`,
			exp:     &WebsocketUserLiquidation{State: "liquidation_started", UserID: 12345, Currency: currency.BTC, MarginBalance: 0.5, MaintenanceMargin: 0.6, InitialMargin: 0.8, CloseOutMargin: 0.3, Equity: 0.5, Timestamp: types.Time(time.UnixMilli(1711468632693))},
		},
		{
			channel: "user.isolated.liquidation",
			data:    `{"state":"adl_transfer","user_id":12346,"isolated":true,"currency":"ETH","instrument_name":"ETH-PERPETUAL","direction":"sell","amount":100,"price":2500.5,"commission":0.0001,"timestamp":1711468632694}`,
			exp:     &WebsocketUserLiquidation{State: "adl_transfer", UserID: 12346, Isolated: true, Currency: currency.ETH, InstrumentName: "ETH-PERPETUAL", Direction: DirectionSell, Amount: 100, Price: 2500.5, Commission: 0.0001, Timestamp: types.Time(time.UnixMilli(1711468632694))},
		},
		{
			channel: "user.mmp_trigger.eth_usdc",
			data:    `{"frozen_until":0,"index_name":"eth_usdc","mmp_group":"MassQuoteBot7"}`,
			exp:     &WebsocketMarketMakerProtectionTrigger{IndexName: "eth_usdc", MarketMakerProtectionGroup: "MassQuoteBot7"},
		},
		{
			channel: "announcements",
			data:    `{"action":"new","body":"Deribit will launch USDC-settled equity perpetuals","confirmation":false,"id":1791813857051,"important":true,"publication_timestamp":1791713204677,"title":"New Equity & ETF Perpetuals. Coming to Deribit."}`,
			exp: &WebsocketAnnouncement{
				ID:                   1791813857051,
				Title:                "New Equity & ETF Perpetuals. Coming to Deribit.",
				Body:                 "Deribit will launch USDC-settled equity perpetuals",
				Important:            true,
				PublicationTimestamp: types.Time(time.UnixMilli(1791713204677)),
				Action:               "new",
			},
		},
		{
			channel: "instrument.creation.any.any",
			data:    `{"base_currency":"BTC","block_trade_commission":0.0003,"block_trade_min_trade_amount":25,"block_trade_tick_size":0.0001,"contract_size":1,"counter_currency":"USD","creation_timestamp":1787817624000,"expiration_timestamp":1795766400000,"index_id":1000033,"instrument_id":683239,"instrument_name":"BTC-27NOV26-90000-C","instrument_type":"reversed","is_active":true,"kind":"option","lot_size":1,"maker_commission":0.0003,"min_trade_amount":0.1,"option_type":"call","price_index":"btc_usd","product_group":"BTC","quote_currency":"BTC","settlement_currency":"BTC","settlement_period":"month","state":"open","strike":90000,"taker_commission":0.0003,"tick_size":0.0001,"tick_size_steps":[{"above_price":0.005,"tick_size":0.0005}],"underlying_type":"crypto","timestamp":1787817624000}`,
			exp: &WebsocketInstrumentCreation{
				InstrumentName:           "BTC-27NOV26-90000-C",
				InstrumentID:             683239,
				Kind:                     KindOption,
				InstrumentType:           "reversed",
				OptionType:               "call",
				Strike:                   90000,
				State:                    "open",
				IsActive:                 true,
				BaseCurrency:             currency.BTC,
				QuoteCurrency:            currency.BTC,
				CounterCurrency:          currency.USD,
				SettlementCurrency:       currency.BTC,
				SettlementPeriod:         "month",
				PriceIndex:               "btc_usd",
				IndexID:                  1000033,
				ProductGroup:             "BTC",
				UnderlyingType:           "crypto",
				CreationTimestamp:        types.Time(time.UnixMilli(1787817624000)),
				ExpirationTimestamp:      types.Time(time.UnixMilli(1795766400000)),
				TickSize:                 0.0001,
				TickSizeSteps:            []TickSizeStep{{AbovePrice: 0.005, TickSize: 0.0005}},
				ContractSize:             1,
				MinTradeAmount:           0.1,
				LotSize:                  1,
				MakerCommission:          0.0003,
				TakerCommission:          0.0003,
				BlockTradeCommission:     0.0003,
				BlockTradeTickSize:       0.0001,
				BlockTradeMinTradeAmount: 25,
				Timestamp:                types.Time(time.UnixMilli(1787817624000)),
			},
		},
		{
			channel: "block_rfq.trades.btc",
			data:    `{"amount":50,"combo_id":"BTC-REV-27NOV26-82000","direction":"buy","hedge":{"amount":4100000,"direction":"sell","instrument_name":"BTC-PERPETUAL","price":82000},"id":57976,"index_prices":{"btc_usd":82060.01},"legs":[{"direction":"buy","instrument_name":"BTC-27NOV26-82000-C","price":0.054,"ratio":1},{"direction":"sell","instrument_name":"BTC-27NOV26-82000-P","price":0.0472,"ratio":1}],"mark_price":0.007482373,"timestamp":1792082270445,"trades":[{"amount":50,"direction":"buy","hedge_amount":4100000,"price":0.0068}]}`,
			exp: &BlockRFQTrade{
				ID:        57976,
				Timestamp: types.Time(time.UnixMilli(1792082270445)),
				Direction: DirectionBuy,
				Amount:    50,
				MarkPrice: 0.007482373,
				Legs: []BlockRFQLeg{
					{InstrumentName: "BTC-27NOV26-82000-C", Direction: DirectionBuy, Ratio: 1, Price: 0.054},
					{InstrumentName: "BTC-27NOV26-82000-P", Direction: DirectionSell, Ratio: 1, Price: 0.0472},
				},
				ComboID:     "BTC-REV-27NOV26-82000",
				Hedge:       &BlockRFQHedge{InstrumentName: "BTC-PERPETUAL", Direction: DirectionSell, Price: 82000, Amount: 4100000},
				IndexPrices: map[string]float64{"btc_usd": 82060.01},
				Trades:      []BlockRFQFill{{Direction: DirectionBuy, Price: 0.0068, Amount: 50, HedgeAmount: 4100000}},
			},
		},
		{
			channel: "user.access_log",
			data:    `{"timestamp":1632488963633,"log":"success","ip":"8.9.10.11","id":243343,"country":"China","city":"Pekin"}`,
			exp:     &AccessLogEntry{ID: 243343, Timestamp: types.Time(time.UnixMilli(1632488963633)), IP: "8.9.10.11", Country: "China", City: "Pekin", Log: "success"},
		},
		{
			channel: "user.lsp",
			data:    `{"type":"transfer","instrument_name":"BTC-PERPETUAL","direction":"sell","amount":5000,"price":63481.75,"currency":"BTC","success":true,"starbase_match_id":987654321,"timestamp":1750000400000}`,
			exp:     &WebsocketLiquiditySupportProgramEvent{Type: "transfer", InstrumentName: "BTC-PERPETUAL", Currency: currency.BTC, Direction: DirectionSell, Amount: 5000, Price: 63481.75, Success: true, StarbaseMatchID: 987654321, Timestamp: types.Time(time.UnixMilli(1750000400000))},
		},
		{
			channel:      "user.changes.BTC-PERPETUAL.raw",
			data:         testWebsocketUserChanges,
			relayedFirst: []any{testUserChangesOrders(ex.Name)},
			exp:          testUserChanges(),
		},
		{
			channel: "block_trade_confirmations",
			data:    `{"nonce":"bt-jdqv98","role":"maker","user_id":7,"state":{"value":"rejected","timestamp":1711468632693},"trades":[{"instrument_name":"BTC-PERPETUAL","price":70246.66,"direction":"buy","amount":10}],"timestamp":1711468468131}`,
			exp: &PendingBlockTradeResponse{
				Timestamp: types.Time(time.UnixMilli(1711468468131)),
				Nonce:     "bt-jdqv98",
				Trades:    []BlockTradeLeg{{InstrumentName: "BTC-PERPETUAL", Direction: DirectionBuy, Price: 70246.66, Amount: 10}},
				Role:      "maker",
				UserID:    7,
				State:     PendingBlockTradeState{Value: "rejected", Timestamp: types.Time(time.UnixMilli(1711468632693))},
			},
		},
		{
			channel: "block_rfq.maker.btc",
			data:    `{"state":"open","combo_id":"BTC-18NOV24-82000-C","legs":[{"direction":"buy","instrument_name":"BTC-18NOV24-82000-C","ratio":1}],"amount":25,"role":"maker","expiration_timestamp":1731664976443,"block_rfq_id":722,"creation_timestamp":1731664676443,"taker_rating":"1-2","disclosed":true,"taker":"TAKER1"}`,
			exp: &BlockRFQResponse{
				BlockRFQID:          722,
				CreationTimestamp:   types.Time(time.UnixMilli(1731664676443)),
				ExpirationTimestamp: types.Time(time.UnixMilli(1731664976443)),
				Role:                "maker",
				State:               "open",
				TakerRating:         "1-2",
				Amount:              25,
				Legs:                []BlockRFQLeg{{InstrumentName: "BTC-18NOV24-82000-C", Direction: DirectionBuy, Ratio: 1}},
				ComboID:             "BTC-18NOV24-82000-C",
				Disclosed:           true,
				Taker:               "TAKER1",
			},
		},
		{
			channel: "block_rfq.taker.btc",
			data:    `{"label":"example","state":"open","amount":10000,"role":"taker","bids":[{"amount":10000,"price":291664.14,"makers":["ANONYMOUS"],"last_update_timestamp":1740047910507,"execution_instruction":"any_part_of"}],"asks":[],"combo_id":null,"legs":[{"direction":"buy","instrument_name":"BTC-21FEB25","ratio":1},{"direction":"buy","instrument_name":"BTC-PERPETUAL","ratio":1}],"min_trade_amount":10,"makers":["MAKER1","MAKER2"],"creation_timestamp":1740047910438,"block_rfq_id":321,"expiration_timestamp":1740048210438,"taker_rating":"1-2","disclosed":true,"taker":"TAKER1"}`,
			exp: &BlockRFQResponse{
				BlockRFQID:          321,
				CreationTimestamp:   types.Time(time.UnixMilli(1740047910438)),
				ExpirationTimestamp: types.Time(time.UnixMilli(1740048210438)),
				Role:                "taker",
				State:               "open",
				TakerRating:         "1-2",
				Makers:              []string{"MAKER1", "MAKER2"},
				Amount:              10000,
				MinTradeAmount:      10,
				Asks:                []BlockRFQPriceLevel{},
				Bids:                []BlockRFQPriceLevel{{Makers: []string{"ANONYMOUS"}, Price: 291664.14, Amount: 10000, LastUpdateTimestamp: types.Time(time.UnixMilli(1740047910507)), ExecutionInstruction: "any_part_of"}},
				Legs:                []BlockRFQLeg{{InstrumentName: "BTC-21FEB25", Direction: DirectionBuy, Ratio: 1}, {InstrumentName: "BTC-PERPETUAL", Direction: DirectionBuy, Ratio: 1}},
				Label:               "example",
				Disclosed:           true,
				Taker:               "TAKER1",
			},
		},
		{
			channel: "block_rfq.maker.quotes.btc",
			data:    `[{"label":"example_quote","price":10,"direction":"buy","legs":[{"price":10,"direction":"buy","instrument_name":"BTC-16NOV24-82000-C","ratio":1}],"amount":25,"block_rfq_id":724,"replaced":false,"filled_amount":0,"last_update_timestamp":1731665928291,"creation_timestamp":1731665928291,"block_rfq_quote_id":1301,"quote_state":"open"}]`,
			exp: &WebsocketBlockRFQQuotes{{
				BlockRFQQuoteID:     1301,
				BlockRFQID:          724,
				CreationTimestamp:   types.Time(time.UnixMilli(1731665928291)),
				LastUpdateTimestamp: types.Time(time.UnixMilli(1731665928291)),
				QuoteState:          "open",
				Price:               10,
				Amount:              25,
				Direction:           DirectionBuy,
				Legs:                []BlockRFQLeg{{InstrumentName: "BTC-16NOV24-82000-C", Direction: DirectionBuy, Ratio: 1, Price: 10}},
				Label:               "example_quote",
			}},
		},
	} {
		t.Run(tc.channel, func(t *testing.T) {
			require.NoErrorf(t, ex.wsHandleNotification(t.Context(), nil, tc.channel, notification(tc.channel, tc.data)), "wsHandleNotification must not error for %s", tc.channel)
			for _, exp := range tc.relayedFirst {
				assert.Equalf(t, exp, relayed(t, ex), "wsHandleNotification should relay what %s carries before its data", tc.channel)
			}
			assert.Equalf(t, tc.exp, relayed(t, ex), "wsHandleNotification should relay %s's data", tc.channel)
			assertNothingRelayed(t, ex)
		})
	}
	// The trade and fill feeds, off by default, are on
	feeds := newTestExchange(t)
	feeds.SetTradeFeedStatus(true)
	feeds.SetSaveTradeDataStatus(false)
	feeds.Features.Enabled.FillsFeed = true
	feeds.Websocket.Fills.Setup(true, feeds.Websocket.DataHandler)
	perpetual := currency.NewPairWithDelimiter("BTC", "PERPETUAL", currency.DashDelimiter)
	const userTrades = `[{"trade_id":"48079254","timestamp":1590484156350,"price":8954,"order_id":"4008965646","order_type":"limit","liquidity":"T","instrument_name":"BTC-PERPETUAL","direction":"sell","amount":20}]`
	fillOf := func(a asset.Item, pair currency.Pair) []fill.Data {
		return []fill.Data{{ID: "48079254", TradeID: "48079254", Timestamp: time.UnixMilli(1590484156350), Exchange: feeds.Name, AssetType: a, CurrencyPair: pair, Side: order.Sell, OrderID: "4008965646", Price: 8954, Amount: 20}}
	}
	for _, tc := range []struct {
		channel string
		data    string
		exp     any
	}{
		{
			channel: "chart.trades.BTC-PERPETUAL.1",
			data:    `{"close":82143.0,"high":82149.5,"low":82143.0,"open":82145.0,"tick":1792107420000,"cost":64330.0,"volume":0.78312766}`,
			exp:     kline.Item{Pair: perpetual, Asset: asset.Futures, Exchange: feeds.Name, Interval: kline.OneMin, Candles: []kline.Candle{{Time: time.UnixMilli(1792107420000), Open: 82145, High: 82149.5, Low: 82143, Close: 82143, Volume: 0.78312766, QuoteVolume: 64330}}},
		},
		{
			channel: "trades.BTC-PERPETUAL.100ms",
			data:    `[{"timestamp":1792107442821,"price":82143.5,"direction":"buy","instrument_name":"BTC-PERPETUAL","amount":10.0,"trade_id":"452873170"}]`,
			exp:     trade.Data{TID: "452873170", Exchange: feeds.Name, CurrencyPair: perpetual, AssetType: asset.Futures, Side: order.Buy, Price: 82143.5, Amount: 10, Timestamp: time.UnixMilli(1792107442821)},
		},
		{channel: "user.orders.BTC-PERPETUAL.raw", data: testPartlyFilledQuote, exp: []order.Detail{testPartlyFilledQuoteDetail(feeds.Name)}},
		{channel: "user.trades.BTC-PERPETUAL.raw", data: userTrades, exp: fillOf(asset.Futures, perpetual)},
		{
			channel: "user.combo_trades.BTC-FS-27NOV26_PERP.raw",
			data:    strings.Replace(userTrades, "BTC-PERPETUAL", "BTC-FS-27NOV26_PERP", 1),
			exp:     fillOf(asset.FutureCombo, currency.NewPairWithDelimiter("BTC", "FS-27NOV26_PERP", currency.DashDelimiter)),
		},
	} {
		t.Run(tc.channel, func(t *testing.T) {
			require.NoErrorf(t, feeds.wsHandleNotification(t.Context(), nil, tc.channel, notification(tc.channel, tc.data)), "wsHandleNotification must not error for %s", tc.channel)
			assert.Equalf(t, tc.exp, relayed(t, feeds), "wsHandleNotification should relay %s's data converted", tc.channel)
			assertNothingRelayed(t, feeds)
		})
	}
	for _, channel := range []string{"perpetual.BTC-PERPETUAL", "deribit_price_ranking.", "estimated_expiration_price."} {
		t.Run(channel, func(t *testing.T) {
			assert.ErrorIsf(t, ex.wsHandleNotification(t.Context(), nil, channel, notification(channel, `{}`)), errMalformedNotification, "wsHandleNotification should return the refusal of channel %s", channel)
			assertNothingRelayed(t, ex)
		})
	}

	unknown := notification("bogus.channel", `{}`)
	require.NoError(t, ex.wsHandleNotification(t.Context(), nil, "bogus.channel", unknown), "wsHandleNotification must not error for an unknown channel")
	assert.Equal(t, websocket.UnhandledMessageWarning{Message: ex.Name + websocket.UnhandledMessage + string(unknown)}, relayed(t, ex), "wsHandleNotification should relay an unknown channel as unhandled")
}

func TestNotificationChannelName(t *testing.T) {
	t.Parallel()
	for channel, exp := range map[string]string{
		"book.BTC-PERPETUAL.100ms":                 ChannelBook,
		"book.BTC-PERPETUAL.none.10.100ms":         ChannelBook,
		"trades.future.BTC.100ms":                  ChannelTrades,
		"user.trades.BTC-PERPETUAL.raw":            ChannelUserTrades,
		"user.combo_trades.future_combo.any.100ms": ChannelUserComboTrades,
		"chart.trades.BTC-PERPETUAL.1":             ChannelChartTrades,
		"block_rfq.maker.quotes.any":               ChannelBlockRFQMakerQuotes,
		"block_rfq.maker.BTC":                      ChannelBlockRFQMaker,
		"platform_state":                           ChannelPlatformState,
		"platform_state.public_methods_state":      ChannelPlatformPublicMethodsState,
		"user.isolated.liquidation":                ChannelUserIsolatedLiquidation,
		"user.liquidation":                         ChannelUserLiquidation,
		"block_trade_confirmations":                ChannelBlockTradeConfirmations,
		"block_trade_confirmations.BTC":            ChannelBlockTradeConfirmations,
		"incremental_ticker.BTC-PERPETUAL":         ChannelIncrementalTicker,
		"ticker.BTC-PERPETUAL.100ms":               ChannelTicker,
		"deribit_price_index.btc_usd":              ChannelPriceIndex,
		"tickers.BTC-PERPETUAL.100ms":              "",
		"bookkeeping":                              "",
		"user":                                     "",
		"block_rfq":                                "",
		"markprice.options.btc_usd":                ChannelMarkPriceOptions,
		"instrument.creation.option.BTC":           ChannelInstrumentCreation,
		"user.orders.BTC-PERPETUAL.raw":            ChannelUserOrders,
		"user.changes.BTC-PERPETUAL.100ms":         ChannelUserChanges,
		"user.portfolio.any":                       ChannelUserPortfolio,
		"user.access_log":                          ChannelUserAccessLog,
		"estimated_expiration_price.btc_usd":       ChannelEstimatedExpirationPrice,
		"perpetual.BTC-PERPETUAL.100ms":            ChannelPerpetual,
		"quote.BTC-PERPETUAL":                      ChannelQuote,
		"announcements":                            ChannelAnnouncements,
		"user.lsp":                                 ChannelUserLiquiditySupportProgram,
		"user.lock":                                ChannelUserLock,
		"user.mmp_trigger.btc_usd":                 ChannelUserMarketMakerProtectionTrigger,
		"deribit_price_ranking.btc_usd":            ChannelPriceRanking,
		"deribit_price_statistics.btc_usd":         ChannelPriceStatistics,
		"deribit_volatility_index.btc_usd":         ChannelVolatilityIndex,
		"block_rfq.taker.any":                      ChannelBlockRFQTaker,
		"block_rfq.trades.any":                     ChannelBlockRFQTrades,
		"instrument.state.future.any":              ChannelInstrumentState,
		"user.trades.option.BTC.100ms":             ChannelUserTrades,
		"user.orders.future.BTC.raw":               ChannelUserOrders,
		"user.combo_trades.BTC-FS-30OCT26_PERP.1":  ChannelUserComboTrades,
	} {
		t.Run(subtestName(channel), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, notificationChannelName(channel), "notificationChannelName should match %s", channel)
		})
	}
	assert.Len(t, websocketChannelsByLength, len(websocketChannels), "websocketChannelsByLength should hold every channel")
}

func TestDecodeNotification(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]WebsocketAnnouncement{
		`"unread":3`: {Unread: 3},
	})
	testReplyFields(t, map[string]WebsocketEstimatedExpirationPrice{
		`"is_estimated":true`: {IsEstimated: true},
		`"left_ticks":100`:    {LeftTicks: 100},
		`"total_ticks":180`:   {TotalTicks: 180},
	})
	testReplyFields(t, map[string]WebsocketLiquiditySupportProgramEvent{
		`"automatic":true`: {Automatic: true},
		`"configuration":{"enabled":true,"group_limits":{"1":2.5}}`: {Configuration: &LiquiditySupportProgramParticipantConfig{Enabled: true, GroupLimits: map[string]float64{"1": 2.5}}},
		`"error_reason":"timeout"`:                                  {ErrorReason: "timeout"},
		`"failure_count":5`:                                         {FailureCount: 5},
		`"window_minutes":60`:                                       {WindowMinutes: 60},
	})
	testReplyFields(t, map[string]WebsocketMarketMakerProtectionTrigger{
		`"block_rfq":true`:             {BlockRFQ: true},
		`"frozen_until":1792107442821`: {FrozenUntil: types.Time(time.UnixMilli(1792107442821))},
	})
	testReplyFields(t, map[string]WebsocketPlatformState{
		`"locked":true`:      {Locked: true},
		`"maintenance":true`: {Maintenance: true},
	})
	testReplyFields(t, map[string]WebsocketPriceRanking{
		`"original_price":82134.55`: {OriginalPrice: 82134.55},
		`"price":82120.08`:          {Price: 82120.08},
	})
	testReplyFields(t, map[string]WebsocketPriceStatistics{
		`"fast_market":true`: {FastMarket: true},
	})
	testReplyFields(t, map[string]WebsocketUserLiquidation{
		`"equity":0.75`:        {Equity: 0.75},
		`"margin_balance":0.5`: {MarginBalance: 0.5},
	})
	var data WebsocketPriceIndex
	require.NoError(t, decodeNotification(notification("deribit_price_index.btc_usd", `{"timestamp":1792107433668,"price":82119.87,"index_name":"btc_usd"}`), &data), "decodeNotification must not error")
	assert.Equal(t, WebsocketPriceIndex{Timestamp: types.Time(time.UnixMilli(1792107433668)), IndexName: "btc_usd", Price: 82119.87}, data, "decodeNotification should decode the notification's data")
	assert.ErrorIs(t, decodeNotification(notification("deribit_price_index.btc_usd", `{"price":"cheap"}`), &data), errMalformedNotification, "decodeNotification should reject data of the wrong type")
}

func TestWebsocketRelay(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	require.NoError(t, wsRelay[WebsocketVolatilityIndex](t.Context(), ex, notification("deribit_volatility_index.btc_usd", `{"timestamp":1792107470023,"index_name":"btc_usd","volatility":38.76}`)), "wsRelay must not error")
	assert.Equal(t, &WebsocketVolatilityIndex{Timestamp: types.Time(time.UnixMilli(1792107470023)), IndexName: "btc_usd", Volatility: 38.76}, relayed(t, ex), "wsRelay should relay a pointer to the decoded data")
	assert.ErrorIs(t, wsRelay[WebsocketVolatilityIndex](t.Context(), ex, notification("deribit_volatility_index.btc_usd", `[]`)), errMalformedNotification, "wsRelay should return a decoding failure")
	assertNothingRelayed(t, ex)
}

// testWebsocketUserChanges is Deribit's documented user.changes example: a market sell of 10 filled in one trade
const testWebsocketUserChanges = `{"trades":[{"trade_seq":866638,"trade_id":"1430914","timestamp":1605780344032,"tick_direction":1,"state":"filled","reduce_only":false,"profit_loss":4.898e-05,"price":17391,"post_only":false,"order_type":"market","order_id":"3398016","matching_id":null,"mark_price":17391,"liquidity":"T","instrument_name":"BTC-PERPETUAL","index_price":17501.88,"fee_currency":"BTC","fee":1.6e-07,"direction":"sell","amount":10}],"positions":[{"total_profit_loss":1.69711368,"size_currency":10.646886321,"size":185160,"settlement_price":16025.83,"realized_profit_loss":0.012454598,"realized_funding":0.01235663,"mark_price":17391,"maintenance_margin":0.234575865,"leverage":33.0,"kind":"future","interest_value":1.7362511643080387,"instrument_name":"BTC-PERPETUAL","initial_margin":0.319750953,"index_price":17501.88,"floating_profit_loss":0.906961435,"direction":"buy","delta":10.646886321,"average_price":15000,"user_id":1234}],"orders":[{"web":true,"time_in_force":"good_til_cancelled","replaced":false,"reduce_only":false,"price":15665.5,"post_only":false,"order_type":"market","order_state":"filled","order_id":"3398016","last_update_timestamp":1605780344032,"label":"","is_rebalance":false,"is_liquidation":false,"instrument_name":"BTC-PERPETUAL","filled_amount":10,"direction":"sell","creation_timestamp":1605780344032,"average_price":17391,"api":false,"amount":10}],"instrument_name":"BTC-PERPETUAL"}`

// testUserChanges returns the notification testWebsocketUserChanges decodes to
func testUserChanges() *WebsocketUserChanges {
	return &WebsocketUserChanges{
		InstrumentName: "BTC-PERPETUAL",
		Orders: []OrderResponse{{
			OrderID:             "3398016",
			OrderState:          "filled",
			OrderType:           "market",
			TimeInForce:         "good_til_cancelled",
			InstrumentName:      "BTC-PERPETUAL",
			CreationTimestamp:   types.Time(time.UnixMilli(1605780344032)),
			LastUpdateTimestamp: types.Time(time.UnixMilli(1605780344032)),
			Direction:           DirectionSell,
			Price:               OrderPrice{Value: 15665.5},
			Web:                 true,
			Amount:              10,
			FilledAmount:        10,
			AveragePrice:        17391,
		}},
		Trades: []UserTradeResponse{{
			TradeID:        "1430914",
			TradeSequence:  866638,
			InstrumentName: "BTC-PERPETUAL",
			Timestamp:      types.Time(time.UnixMilli(1605780344032)),
			OrderType:      "market",
			OrderID:        "3398016",
			Direction:      DirectionSell,
			TickDirection:  1,
			IndexPrice:     17501.88,
			Price:          17391,
			Amount:         10,
			Liquidity:      "T",
			Fee:            1.6e-07,
			FeeCurrency:    currency.BTC,
			State:          "filled",
			ProfitLoss:     4.898e-05,
			MarkPrice:      17391,
		}},
		Positions: []PositionResponse{{
			InstrumentName:     "BTC-PERPETUAL",
			Kind:               KindFuture,
			UserID:             1234,
			Direction:          DirectionBuy,
			Size:               185160,
			SizeCurrency:       10.646886321,
			AveragePrice:       15000,
			MarkPrice:          17391,
			IndexPrice:         17501.88,
			SettlementPrice:    16025.83,
			Delta:              10.646886321,
			InitialMargin:      0.319750953,
			MaintenanceMargin:  0.234575865,
			Leverage:           33,
			TotalProfitLoss:    1.69711368,
			FloatingProfitLoss: 0.906961435,
			RealisedProfitLoss: 0.012454598,
			RealisedFunding:    0.01235663,
			InterestValue:      1.7362511643080387,
		}},
	}
}

// testUserChangesOrders returns the order details testWebsocketUserChanges's orders convert to
func testUserChangesOrders(exchangeName string) []order.Detail {
	return []order.Detail{{
		Exchange:             exchangeName,
		OrderID:              "3398016",
		Pair:                 currency.NewPairWithDelimiter("BTC", "PERPETUAL", currency.DashDelimiter),
		AssetType:            asset.Futures,
		Side:                 order.Sell,
		Type:                 order.Market,
		Status:               order.Filled,
		TimeInForce:          order.GoodTillCancel,
		Price:                15665.5,
		Amount:               10,
		ExecutedAmount:       10,
		AverageExecutedPrice: 17391,
		Date:                 time.UnixMilli(1605780344032),
		LastUpdated:          time.UnixMilli(1605780344032),
	}}
}

// testUserChangesFills returns the fills testWebsocketUserChanges's trades convert to
func testUserChangesFills(exchangeName string) []fill.Data {
	return []fill.Data{{
		ID:           "1430914",
		TradeID:      "1430914",
		Timestamp:    time.UnixMilli(1605780344032),
		Exchange:     exchangeName,
		AssetType:    asset.Futures,
		CurrencyPair: currency.NewPairWithDelimiter("BTC", "PERPETUAL", currency.DashDelimiter),
		Side:         order.Sell,
		OrderID:      "3398016",
		Price:        17391,
		Amount:       10,
	}}
}

// testWebsocketOrder is an order as a user.orders notification sends it, following Deribit's documented example
const testWebsocketOrder = `{"time_in_force":"good_til_cancelled","replaced":false,"reduce_only":false,"price":10502.52,"post_only":false,"original_order_type":"market","order_type":"limit","order_state":"open","order_id":"5","max_show":200,"last_update_timestamp":1581507423789,"label":"","is_rebalance":false,"is_liquidation":false,"instrument_name":"BTC-PERPETUAL","filled_amount":0,"direction":"buy","creation_timestamp":1581507423789,"average_price":0,"api":false,"amount":200}`

func TestGenerateSubscriptions(t *testing.T) { //nolint:tparallel // Its limits can run out beside other tests, so only its cases run in parallel
	ex := newTestExchange(t)
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	subs, err := ex.generateSubscriptions(t.Context())
	require.NoError(t, err, "generateSubscriptions must not error")
	// Deribit routes these enabled spot pairs to Coinbase Exchange, and refuses their trades and candles
	routed := []string{"BTC_USDC", "ETH_USDC"}
	for _, name := range routed {
		require.Truef(t, ex.isCoinbaseRoutedSpot(name), "generateSubscriptions must load %s as routed to Coinbase Exchange", name)
	}
	exp := subscription.List{}
	for _, s := range ex.Features.Subscriptions {
		for _, a := range ex.GetAssetTypes(true) {
			if !ex.IsAssetWebsocketSupported(a) {
				continue
			}
			pairs, err := ex.GetEnabledPairs(a)
			require.NoErrorf(t, err, "GetEnabledPairs must not error for %s", a)
			for i, p := range pairs {
				sub := s.Clone()
				sub.Asset = a
				sub.Pairs = pairs[i : i+1]
				name, err := websocketChannelName(sub)
				require.NoError(t, err, "websocketChannelName must not error")
				if a == asset.Spot && (name == ChannelTrades || name == ChannelChartTrades) && slices.Contains(routed, formatPairString(a, p)) {
					continue
				}
				interval := intervalHundredMS
				if name == ChannelChartTrades {
					interval = "1D"
				}
				sub.QualifiedChannel = name + "." + formatPairString(a, p) + "." + interval
				exp = append(exp, sub)
			}
		}
	}
	testsubs.EqualLists(t, exp, subs)

	ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
	subs, err = ex.generateSubscriptions(t.Context())
	require.NoError(t, err, "generateSubscriptions must not error unauthenticated")
	assert.False(t, slices.ContainsFunc(subs, func(s *subscription.Subscription) bool { return s.Authenticated }), "generateSubscriptions should leave out private channels without authentication")

	t.Run("default subscriptions", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.SetupWithConfig(ex, func(c *config.Exchange) {
			require.NotNil(t, c.Features, "the test configuration must hold Deribit's features")
			c.Features.Subscriptions = nil
		}), "SetupWithConfig must not error")
		setWrapperTestPairs(t, ex, asset.Futures, currency.NewPairWithDelimiter("BTC", "PERPETUAL", currency.DashDelimiter))
		setWrapperTestPairs(t, ex, asset.Spot, currency.NewPairWithDelimiter("ETH", "BTC", currency.UnderscoreDelimiter))
		// Loading which spot pairs Deribit routes to Coinbase Exchange here saves asking Deribit for them
		_, err := ex.tradablePairs(asset.Spot, []InstrumentResponse{{InstrumentName: "ETH_BTC", IsActive: true}})
		require.NoError(t, err, "tradablePairs must not error")
		marketData := []string{
			"chart.trades.BTC-PERPETUAL.1D", "book.BTC-PERPETUAL.100ms", "ticker.BTC-PERPETUAL.100ms", "trades.BTC-PERPETUAL.100ms",
			"chart.trades.ETH_BTC.1D", "book.ETH_BTC.100ms", "ticker.ETH_BTC.100ms", "trades.ETH_BTC.100ms",
		}
		subs, err := ex.generateSubscriptions(t.Context())
		require.NoError(t, err, "generateSubscriptions must not error unauthenticated")
		assert.ElementsMatch(t, marketData, subs.QualifiedChannels(), "generateSubscriptions should subscribe each pair's market data by default")

		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		subs, err = ex.generateSubscriptions(t.Context())
		require.NoError(t, err, "generateSubscriptions must not error authenticated")
		assert.ElementsMatch(t, slices.Concat(marketData, []string{
			"user.orders.BTC-PERPETUAL.100ms", "user.trades.BTC-PERPETUAL.100ms",
			"user.orders.ETH_BTC.100ms", "user.trades.ETH_BTC.100ms",
		}), subs.QualifiedChannels(), "generateSubscriptions should also subscribe each pair's orders and trades by default once authenticated")
	})

	// spotSubscriptions enables only a Coinbase-routed and a matched spot pair, and subscribes the channels given
	spotSubscriptions := func(t *testing.T, ex *Exchange, channels ...string) {
		t.Helper()
		setWrapperTestPairs(t, ex, asset.Spot, currency.NewPairWithDelimiter("BTC", "USDC", currency.UnderscoreDelimiter), currency.NewPairWithDelimiter("ETH", "BTC", currency.UnderscoreDelimiter))
		for _, a := range ex.GetAssetTypes(false) {
			if a != asset.Spot {
				require.NoErrorf(t, ex.CurrencyPairs.SetAssetEnabled(a, false), "SetAssetEnabled must not error for %s", a)
			}
		}
		ex.Features.Subscriptions = subscription.List{}
		for _, channel := range channels {
			interval := kline.HundredMilliseconds
			if channel == subscription.CandlesChannel {
				interval = kline.OneDay
			}
			ex.Features.Subscriptions = append(ex.Features.Subscriptions, &subscription.Subscription{Enabled: true, Asset: asset.Spot, Channel: channel, Interval: interval})
		}
	}
	// spotInstruments is a public/get_instruments response with a Coinbase-routed and a matched spot pair
	const spotInstruments = `{"jsonrpc":"2.0","result":[{"instrument_name":"BTC_USDC","kind":"spot","is_active":true,"is_cbe_routed":true,"is_csr":true},{"instrument_name":"ETH_BTC","kind":"spot","is_active":true}]}`
	streamed := []string{"ticker.BTC_USDC.100ms", "ticker.ETH_BTC.100ms", "trades.ETH_BTC.100ms", "chart.trades.ETH_BTC.1D"}

	t.Run("routed spot loaded", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperServerExchange(t, func(method string, _ json.RawMessage) string {
			assert.Failf(t, "unexpected request", "generateSubscriptions should not request %s once the routed spot is loaded", method)
			return spotInstruments
		})
		spotSubscriptions(t, ex, subscription.TickerChannel, subscription.AllTradesChannel, subscription.CandlesChannel)
		_, err := ex.tradablePairs(asset.Spot, []InstrumentResponse{{InstrumentName: "BTC_USDC", IsActive: true, IsCoinbaseExchangeRouted: true}})
		require.NoError(t, err, "tradablePairs must not error")
		subs, err := ex.generateSubscriptions(t.Context())
		require.NoError(t, err, "generateSubscriptions must not error")
		assert.ElementsMatch(t, streamed, subs.QualifiedChannels(), "generateSubscriptions should leave out the trades and candles of Coinbase-routed spot")
	})

	t.Run("routed spot unloaded", func(t *testing.T) {
		t.Parallel()
		var mu sync.Mutex
		var requests []string
		ex := newWrapperServerExchange(t, func(method string, params json.RawMessage) string {
			mu.Lock()
			requests = append(requests, method+" "+string(params))
			mu.Unlock()
			return spotInstruments
		})
		spotSubscriptions(t, ex, subscription.TickerChannel, subscription.AllTradesChannel, subscription.CandlesChannel)
		subs, err := ex.generateSubscriptions(t.Context())
		require.NoError(t, err, "generateSubscriptions must not error")
		assert.ElementsMatch(t, streamed, subs.QualifiedChannels(), "generateSubscriptions should load the spot instruments to leave out the trades and candles of Coinbase-routed spot")
		mu.Lock()
		assert.Equal(t, []string{`public/get_instruments {"currency":"any","kind":"spot"}`}, requests, "generateSubscriptions should request the spot instruments once")
		mu.Unlock()
		_, err = ex.generateSubscriptions(t.Context())
		require.NoError(t, err, "generateSubscriptions must not error again")
		mu.Lock()
		assert.Len(t, requests, 1, "generateSubscriptions should not request the spot instruments again once loaded")
		mu.Unlock()
	})

	t.Run("spot trades by kind", func(t *testing.T) {
		t.Parallel()
		var requests atomic.Int32
		ex := newWrapperServerExchange(t, func(string, json.RawMessage) string {
			requests.Add(1)
			return spotInstruments
		})
		ex.Features.Subscriptions = subscription.List{
			{Enabled: true, Channel: subscription.AllTradesChannel, Interval: kline.HundredMilliseconds, Params: map[string]any{"kind": "spot"}},
			{Enabled: true, Channel: subscription.AllTradesChannel, Interval: kline.HundredMilliseconds, Params: map[string]any{"kind": "spot", "currency": "ETH"}},
			{Enabled: true, Channel: subscription.AllTradesChannel, Interval: kline.HundredMilliseconds, Params: map[string]any{"kind": "future"}},
		}
		subs, err := ex.generateSubscriptions(t.Context())
		require.NoError(t, err, "generateSubscriptions must not error")
		assert.ElementsMatch(t, []string{"trades.spot.ETH.100ms", "trades.future.any.100ms"}, subs.QualifiedChannels(), "generateSubscriptions should leave out spot trades by kind of every currency, which Deribit refuses while any spot is routed")
		assert.Equal(t, int32(1), requests.Load(), "generateSubscriptions should load the spot instruments for spot trades by kind")
	})

	t.Run("routed spot not needed", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperServerExchange(t, func(method string, _ json.RawMessage) string {
			assert.Failf(t, "unexpected request", "generateSubscriptions should not request %s without spot trades or candles to subscribe", method)
			return spotInstruments
		})
		spotSubscriptions(t, ex, subscription.TickerChannel, subscription.OrderbookChannel)
		subs, err := ex.generateSubscriptions(t.Context())
		require.NoError(t, err, "generateSubscriptions must not error")
		assert.ElementsMatch(t, []string{"ticker.BTC_USDC.100ms", "ticker.ETH_BTC.100ms", "book.BTC_USDC.100ms", "book.ETH_BTC.100ms"}, subs.QualifiedChannels(), "generateSubscriptions should subscribe every pair's ticker and book")
		assert.Nil(t, ex.coinbaseRoutedSpot, "generateSubscriptions should leave the routed spot unloaded")
	})

	for _, tc := range []struct {
		name     string
		channels []string
		exp      []string
	}{
		{"trades alone", []string{subscription.AllTradesChannel}, []string{"trades.BTC_USDC.100ms", "trades.ETH_BTC.100ms"}},
		{"tickers, trades and candles", []string{subscription.TickerChannel, subscription.AllTradesChannel, subscription.CandlesChannel}, slices.Concat(streamed, []string{"trades.BTC_USDC.100ms", "chart.trades.BTC_USDC.1D"})},
	} {
		t.Run("loading fails for "+tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newUnavailableServerExchange(t)
			spotSubscriptions(t, ex, tc.channels...)
			subs, err := ex.generateSubscriptions(t.Context())
			assert.ErrorIs(t, err, request.ErrBadStatus, "generateSubscriptions should return the failure to load the spot instruments")
			assert.ErrorIs(t, err, websocket.ErrSubscriptionPartial, "generateSubscriptions should leave the other channels to connect")
			assert.ElementsMatch(t, tc.exp, subs.QualifiedChannels(), "generateSubscriptions should return every channel, for Deribit to refuse those of the spot it routes")
			assert.Nil(t, ex.coinbaseRoutedSpot, "generateSubscriptions should leave the routed spot unloaded, for the next generation to load")
		})
	}

	t.Run("loading cancelled", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			_, err := io.ReadAll(r.Body)
			assert.NoError(t, err, "Reading the request body should not error")
			cancel()
			select {
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
				assert.Fail(t, "generateSubscriptions should cancel the spot instruments request with its context")
				_, err = w.Write([]byte(spotInstruments))
				assert.NoError(t, err, "Writing the response should not error")
			}
		}))
		spotSubscriptions(t, ex, subscription.AllTradesChannel)
		_, err := ex.generateSubscriptions(ctx)
		assert.ErrorIs(t, err, context.Canceled, "generateSubscriptions should stop loading the spot instruments once its context is cancelled")
		assert.Nil(t, ex.coinbaseRoutedSpot, "generateSubscriptions should leave the routed spot unloaded, for the next generation to load")
	})
}

// TestGenerateSubscriptionsWhileFlushing is not parallel, as its limit can run out beside other tests
func TestGenerateSubscriptionsWhileFlushing(t *testing.T) {
	url, _ := startWebsocketVenue(t)
	var instrumentRequests atomic.Int32
	ex := newWrapperServerExchange(t, func(method string, _ json.RawMessage) string {
		if method == "public/get_instruments" {
			instrumentRequests.Add(1)
		}
		return `{"jsonrpc":"2.0","result":[{"instrument_name":"ETH_BTC","kind":"spot","is_active":true}]}`
	})
	require.NoError(t, ex.Websocket.SetAllConnectionURLs(url), "SetAllConnectionURLs must not error")
	ex.Features.Subscriptions = subscription.List{}
	// Shutting down waits for the manager's lock, which a flush that waits for itself never releases
	t.Cleanup(func() { assert.NoError(t, ex.Websocket.Disable(), "Disable should not error") })
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must connect the request connection")
	ex.Features.Supports.WebsocketCapabilities.Subscribe = true
	ex.Features.Supports.WebsocketCapabilities.Unsubscribe = true
	ex.Features.Subscriptions = subscription.List{{Enabled: true, Channel: subscription.AllTradesChannel, Interval: kline.HundredMilliseconds, Params: map[string]any{"kind": "spot", "currency": "ETH"}}}
	// The manager generates the subscriptions of a flush holding the lock finding the request connection waits for, so
	// loading the spot Deribit routes to Coinbase Exchange over the websocket would wait for the flush itself
	flushed := make(chan error, 1)
	go func() { flushed <- ex.Websocket.FlushChannels(t.Context()) }()
	select {
	case err := <-flushed:
		require.NoError(t, err, "FlushChannels must not error")
	case <-time.After(10 * time.Second):
		require.FailNow(t, "FlushChannels must not wait for itself to load the routed spot")
	}
	assert.Equal(t, int32(1), instrumentRequests.Load(), "generateSubscriptions should load the routed spot over REST while the websocket is connected")
	assert.Equal(t, []string{"trades.spot.ETH.100ms"}, ex.Websocket.GetSubscriptions().QualifiedChannels(), "FlushChannels should subscribe the generated subscriptions")
	require.NoError(t, ex.Websocket.Shutdown(), "Shutdown must not error")
}

func TestResetUnsupportedBookDepths(t *testing.T) {
	// Not parallel, nor are its subtests: the warnings are read through the process-wide log hook
	perp := currency.NewPairWithDelimiter("BTC", "PERPETUAL", currency.DashDelimiter)
	ethPerp := currency.NewPairWithDelimiter("ETH", "PERPETUAL", currency.DashDelimiter)
	cases := []struct {
		name          string
		channel       string
		asset         asset.Item
		pairs         currency.Pairs
		interval      kline.Interval
		authenticated bool
		levels        int
		group         any
		reset         bool
	}{
		{name: "orderbook for every asset at levels 5", channel: subscription.OrderbookChannel, asset: asset.All, levels: 5, reset: true},
		{name: "orderbook for futures at levels 5", channel: subscription.OrderbookChannel, asset: asset.Futures, levels: 5, reset: true},
		{name: "book for every asset at levels 5", channel: ChannelBook, asset: asset.All, levels: 5, reset: true},
		{name: "book for futures at levels 5", channel: ChannelBook, asset: asset.Futures, levels: 5, reset: true},
		{name: "book for spot at levels 5", channel: ChannelBook, asset: asset.Spot, levels: 5, reset: true},
		{name: "book for a pair at levels 5", channel: ChannelBook, asset: asset.Futures, pairs: currency.Pairs{perp}, levels: 5, reset: true},
		{name: "book for two pairs at levels 5", channel: ChannelBook, asset: asset.Futures, pairs: currency.Pairs{perp, ethPerp}, levels: 5, reset: true},
		{name: "raw book at levels 5", channel: ChannelBook, asset: asset.Futures, interval: kline.Raw, authenticated: true, levels: 5, reset: true},
		{name: "book at 1s at levels 5", channel: ChannelBook, asset: asset.All, interval: kline.ThousandMilliseconds, levels: 5, reset: true},
		{name: "book grouped by none at levels 5", channel: ChannelBook, asset: asset.All, levels: 5, group: "none", reset: true},
		{name: "book grouped by the number 5 at levels 5", channel: ChannelBook, asset: asset.All, levels: 5, group: float64(5), reset: true},
		{name: "book with an unsupported group at levels 5", channel: ChannelBook, asset: asset.All, levels: 5, group: "3", reset: true},
		{name: "book without levels", channel: ChannelBook, asset: asset.All},
		{name: "book at levels 1", channel: ChannelBook, asset: asset.All, levels: 1},
		{name: "book at levels 2", channel: ChannelBook, asset: asset.All, levels: 2, reset: true},
		{name: "book at levels 9", channel: ChannelBook, asset: asset.All, levels: 9, reset: true},
		{name: "book at levels 10", channel: ChannelBook, asset: asset.All, levels: 10},
		{name: "book at levels 11", channel: ChannelBook, asset: asset.All, levels: 11, reset: true},
		{name: "book at levels 19", channel: ChannelBook, asset: asset.All, levels: 19, reset: true},
		{name: "book at levels 20", channel: ChannelBook, asset: asset.All, levels: 20},
		{name: "book at levels 21", channel: ChannelBook, asset: asset.All, levels: 21, reset: true},
		{name: "book at levels 100", channel: ChannelBook, asset: asset.All, levels: 100, reset: true},
		{name: "book at negative levels", channel: ChannelBook, asset: asset.All, levels: -1, reset: true},
		{name: "book at levels math.MinInt+10", channel: ChannelBook, asset: asset.All, levels: math.MinInt + 10, reset: true},
		{name: "ticker at levels 5", channel: subscription.TickerChannel, asset: asset.All, levels: 5},
		{name: "ticker for a pair at levels 5", channel: subscription.TickerChannel, asset: asset.Futures, pairs: currency.Pairs{perp}, levels: 5},
		{name: "unknown channel at levels 5", channel: "bogus", asset: asset.All, levels: 5},
	}
	configured := make(subscription.List, len(cases))
	original := make(subscription.List, len(cases))
	expected := make(subscription.List, len(cases))
	var warnings []logtest.Line
	for i, tc := range cases {
		interval := cmp.Or(tc.interval, kline.HundredMilliseconds)
		group := cmp.Or(tc.group, "5")
		configured[i] = &subscription.Subscription{Enabled: true, Channel: tc.channel, Asset: tc.asset, Pairs: tc.pairs, Interval: interval, Authenticated: tc.authenticated, Levels: tc.levels, Params: map[string]any{"group": group}}
		original[i] = &subscription.Subscription{Enabled: true, Channel: tc.channel, Asset: tc.asset, Pairs: slices.Clone(tc.pairs), Interval: interval, Authenticated: tc.authenticated, Levels: tc.levels, Params: map[string]any{"group": group}}
		if tc.reset {
			expected[i] = &subscription.Subscription{Enabled: true, Channel: tc.channel, Asset: tc.asset, Pairs: slices.Clone(tc.pairs), Interval: interval, Authenticated: tc.authenticated, Params: map[string]any{"group": group}}
			warnings = append(warnings, logtest.Line{Header: "[WARN]", SubLogger: "EXCHANGE", Message: "Deribit " + tc.channel + " subscription for asset " + tc.asset.String() + ": levels " + strconv.Itoa(tc.levels) + " is unsupported, as a grouped book sends 1, 10 or 20 levels; using the default, the ungrouped book"})
		}
	}
	inputs := slices.Clone(configured)
	ex := new(Exchange)
	ex.Name = "Deribit"
	logs := logtest.Capture(t)
	reset := ex.resetUnsupportedBookDepths(configured)
	assert.Equal(t, warnings, logs(), "resetUnsupportedBookDepths should log one warning for each book it resets, in order, naming its levels and the default it uses")
	require.Len(t, reset, len(cases), "resetUnsupportedBookDepths must return every subscription")
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			assert.Same(t, inputs[i], configured[i], "resetUnsupportedBookDepths should leave the configured list as it was")
			assert.Equal(t, original[i], inputs[i], "resetUnsupportedBookDepths should leave the configured subscription as it was")
			if !tc.reset {
				assert.Same(t, inputs[i], reset[i], "resetUnsupportedBookDepths should keep the subscription")
				return
			}
			assert.NotSame(t, inputs[i], reset[i], "resetUnsupportedBookDepths should copy the subscription it resets")
			assert.Equal(t, expected[i], reset[i], "resetUnsupportedBookDepths should subscribe the ungrouped book otherwise as configured")
			reset[i].Params["group"] = "changed"
			for j := range reset[i].Pairs {
				reset[i].Pairs[j] = currency.EMPTYPAIR
			}
			assert.Equal(t, original[i], inputs[i], "changing the copy resetUnsupportedBookDepths returns should leave the configured subscription as it was")
		})
	}

	t.Run("nil subscription", func(t *testing.T) {
		loggedBefore := len(logs())
		assert.Equal(t, subscription.List{nil}, ex.resetUnsupportedBookDepths(subscription.List{nil}), "resetUnsupportedBookDepths should keep a nil subscription")
		assert.Len(t, logs(), loggedBefore, "resetUnsupportedBookDepths should log nothing for a nil subscription")
	})
}

func TestIsSpotKindTrades(t *testing.T) {
	t.Parallel()
	spot := currency.NewPairWithDelimiter("ETH", "BTC", currency.UnderscoreDelimiter)
	for _, tc := range []struct {
		name string
		sub  *subscription.Subscription
		exp  bool
	}{
		{name: "spot trades", sub: &subscription.Subscription{Channel: subscription.AllTradesChannel, Params: map[string]any{"kind": "spot"}}, exp: true},
		{name: "spot trades named by channel", sub: &subscription.Subscription{Channel: ChannelTrades, Params: map[string]any{"kind": "SPOT", "currency": "BTC"}}, exp: true},
		{name: "future trades", sub: &subscription.Subscription{Channel: ChannelTrades, Params: map[string]any{"kind": "future"}}},
		{name: "trades without a kind", sub: &subscription.Subscription{Channel: ChannelTrades}},
		{name: "a spot pair's trades", sub: &subscription.Subscription{Asset: asset.Spot, Channel: ChannelTrades, Pairs: currency.Pairs{spot}, Params: map[string]any{"kind": "spot"}}},
		{name: "spot instrument states", sub: &subscription.Subscription{Channel: ChannelInstrumentState, Params: map[string]any{"kind": "spot"}}},
		{name: "an unknown channel", sub: &subscription.Subscription{Channel: "bogus", Params: map[string]any{"kind": "spot"}}},
		{name: "a malformed kind", sub: &subscription.Subscription{Channel: ChannelTrades, Params: map[string]any{"kind": 1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, isSpotKindTrades(tc.sub), "isSpotKindTrades should report %s correctly", tc.name)
		})
	}
}

func TestIsRoutedSpotSensitive(t *testing.T) {
	t.Parallel()
	spot := currency.NewPairWithDelimiter("ETH", "BTC", currency.UnderscoreDelimiter)
	assert.True(t, isRoutedSpotSensitive(&subscription.Subscription{Asset: asset.Spot, Channel: ChannelChartTrades, Pairs: currency.Pairs{spot}}), "isRoutedSpotSensitive should report a spot pair's candles")
	assert.True(t, isRoutedSpotSensitive(&subscription.Subscription{Channel: ChannelTrades, Params: map[string]any{"kind": "spot"}}), "isRoutedSpotSensitive should report spot trades by kind")
	assert.False(t, isRoutedSpotSensitive(&subscription.Subscription{Asset: asset.Spot, Channel: subscription.TickerChannel, Pairs: currency.Pairs{spot}}), "isRoutedSpotSensitive should not report a spot pair's ticker")
}

func TestExpandSubscriptions(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	subs, err := ex.expandSubscriptions(subscription.List{
		{Channel: ChannelPriceIndex, Params: map[string]any{"index_name": "btc_usd"}},
		{Channel: ChannelPriceIndex, Params: map[string]any{"index_name": "eth_usd"}},
	})
	require.NoError(t, err, "expandSubscriptions must not error")
	require.Len(t, subs, 2, "expandSubscriptions must qualify each subscription")
	for _, s := range subs {
		assert.Equalf(t, subscription.QualifiedKey{Subscription: s}, s.EnsureKeyed(), "expandSubscriptions should key %s by its qualified channel", s.QualifiedChannel)
	}
	_, err = ex.expandSubscriptions(subscription.List{{Channel: ChannelPriceIndex}})
	assert.ErrorIs(t, err, errChannelParameter, "expandSubscriptions should return a qualification failure")

	// The store reads a held subscription's key without its lock while it compares subscriptions, so expanding a held
	// subscription again must leave its key alone, which the race detector checks
	store := subscription.NewStore()
	require.NoError(t, store.Add(subs[0]), "Add must not error")
	compare, err := ex.expandSubscriptions(subscription.List{{Channel: ChannelPriceIndex, Params: map[string]any{"index_name": "btc_usd"}}})
	require.NoError(t, err, "expandSubscriptions must not error")
	var wg sync.WaitGroup
	wg.Go(func() {
		for range 100 {
			_, _ = ex.expandSubscriptions(subscription.List{subs[0]})
		}
	})
	wg.Go(func() {
		for range 100 {
			store.Diff(compare)
		}
	})
	wg.Wait()
	assert.Equal(t, subscription.QualifiedKey{Subscription: subs[0]}, subs[0].EnsureKeyed(), "expandSubscriptions should leave a held subscription keyed by its qualified channel")

	keyedByAnother := &subscription.Subscription{Channel: ChannelPriceIndex, Params: map[string]any{"index_name": "eth_usd"}, QualifiedChannel: "deribit_price_index.eth_usd"}
	keyedByAnother.SetKey(subscription.QualifiedKey{Subscription: subs[0]})
	_, err = ex.expandSubscriptions(subscription.List{keyedByAnother})
	require.NoError(t, err, "expandSubscriptions must not error")
	assert.Equal(t, subscription.QualifiedKey{Subscription: keyedByAnother}, keyedByAnother.EnsureKeyed(), "expandSubscriptions should key a subscription keyed by another one by its own qualified channel")
}

func TestIsSpotTradesOrCandles(t *testing.T) {
	t.Parallel()
	spot := currency.NewPairWithDelimiter("ETH", "BTC", currency.UnderscoreDelimiter)
	perp := currency.NewPairWithDelimiter("BTC", "PERPETUAL", currency.DashDelimiter)
	for _, tc := range []struct {
		name string
		sub  *subscription.Subscription
		exp  bool
	}{
		{name: "spot all trades", sub: &subscription.Subscription{Asset: asset.Spot, Channel: subscription.AllTradesChannel, Pairs: currency.Pairs{spot}}, exp: true},
		{name: "spot trades channel", sub: &subscription.Subscription{Asset: asset.Spot, Channel: ChannelTrades, Pairs: currency.Pairs{spot}}, exp: true},
		{name: "spot candles", sub: &subscription.Subscription{Asset: asset.Spot, Channel: subscription.CandlesChannel, Pairs: currency.Pairs{spot}}, exp: true},
		{name: "spot chart trades channel", sub: &subscription.Subscription{Asset: asset.Spot, Channel: ChannelChartTrades, Pairs: currency.Pairs{spot}}, exp: true},
		{name: "spot ticker", sub: &subscription.Subscription{Asset: asset.Spot, Channel: subscription.TickerChannel, Pairs: currency.Pairs{spot}}},
		{name: "futures all trades", sub: &subscription.Subscription{Asset: asset.Futures, Channel: subscription.AllTradesChannel, Pairs: currency.Pairs{perp}}},
		{name: "spot all trades of two pairs", sub: &subscription.Subscription{Asset: asset.Spot, Channel: subscription.AllTradesChannel, Pairs: currency.Pairs{spot, perp}}},
		{name: "spot all trades without a pair", sub: &subscription.Subscription{Asset: asset.Spot, Channel: subscription.AllTradesChannel}},
		{name: "spot unknown channel", sub: &subscription.Subscription{Asset: asset.Spot, Channel: "bogus", Pairs: currency.Pairs{spot}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, isSpotTradesOrCandles(tc.sub), "isSpotTradesOrCandles should report %s %s of %d pairs correctly", tc.sub.Asset, tc.sub.Channel, len(tc.sub.Pairs))
		})
	}
}

func TestGetSubscriptionTemplate(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	perp := currency.NewPairWithDelimiter("BTC", "PERPETUAL", currency.DashDelimiter)
	spot := currency.NewPairWithDelimiter("ETH", "BTC", currency.UnderscoreDelimiter)
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	for _, tc := range []struct {
		name string
		sub  *subscription.Subscription
		exp  []string
	}{
		{name: "futures ticker", sub: &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Futures, Pairs: currency.Pairs{perp}, Interval: kline.HundredMilliseconds}, exp: []string{"ticker.BTC-PERPETUAL.100ms"}},
		{name: "spot grouped book", sub: &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Spot, Pairs: currency.Pairs{spot}, Interval: kline.ThousandMilliseconds, Levels: 10, Params: map[string]any{"group": float64(5)}}, exp: []string{"book.ETH_BTC.5.10.agg2"}},
		{name: "futures candles", sub: &subscription.Subscription{Channel: subscription.CandlesChannel, Asset: asset.Futures, Pairs: currency.Pairs{perp}, Interval: kline.FifteenMin}, exp: []string{"chart.trades.BTC-PERPETUAL.15"}},
		{name: "orders of a kind and currency", sub: &subscription.Subscription{Channel: subscription.MyOrdersChannel, Authenticated: true, Interval: kline.Raw, Params: map[string]any{"kind": KindFuture, "currency": "btc"}}, exp: []string{"user.orders.future.BTC.raw"}},
		{name: "trades of a kind", sub: &subscription.Subscription{Channel: ChannelTrades, Interval: kline.HundredMilliseconds, Params: map[string]any{"kind": KindFuture}}, exp: []string{"trades.future.any.100ms"}},
		{name: "futures incremental ticker", sub: &subscription.Subscription{Channel: ChannelIncrementalTicker, Asset: asset.Futures, Pairs: currency.Pairs{perp}}, exp: []string{"incremental_ticker.BTC-PERPETUAL"}},
		{name: "price index", sub: &subscription.Subscription{Channel: ChannelPriceIndex, Params: map[string]any{"index_name": "btc_usd"}}, exp: []string{"deribit_price_index.btc_usd"}},
		{name: "price index with an asset", sub: &subscription.Subscription{Channel: ChannelPriceIndex, Asset: asset.Futures, Pairs: currency.Pairs{perp}, Params: map[string]any{"index_name": "btc_usd"}}, exp: []string{"deribit_price_index.btc_usd"}},
		{name: "portfolio", sub: &subscription.Subscription{Channel: subscription.MyAccountChannel, Authenticated: true}, exp: []string{"user.portfolio.any"}},
		{name: "block trade confirmations", sub: &subscription.Subscription{Channel: ChannelBlockTradeConfirmations, Authenticated: true}, exp: []string{"block_trade_confirmations"}},
		{name: "block trade confirmations of a currency", sub: &subscription.Subscription{Channel: ChannelBlockTradeConfirmations, Authenticated: true, Params: map[string]any{"currency": "eth"}}, exp: []string{"block_trade_confirmations.ETH"}},
		{name: "platform state", sub: &subscription.Subscription{Channel: ChannelPlatformState}, exp: []string{"platform_state"}},
		{name: "instrument state of a kind", sub: &subscription.Subscription{Channel: ChannelInstrumentState, Params: map[string]any{"kind": KindOption}}, exp: []string{"instrument.state.option.any"}},
		{name: "instrument state of a currency", sub: &subscription.Subscription{Channel: ChannelInstrumentState, Params: map[string]any{"currency": "BTC"}}, exp: []string{"instrument.state.any.BTC"}},
		{name: "own trades of a currency", sub: &subscription.Subscription{Channel: subscription.MyTradesChannel, Authenticated: true, Interval: kline.HundredMilliseconds, Params: map[string]any{"currency": "BTC"}}, exp: []string{"user.trades.any.BTC.100ms"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			subs, err := subscription.List{tc.sub}.ExpandTemplates(ex)
			require.NoErrorf(t, err, "ExpandTemplates must not error for %s", tc.sub.Channel)
			assert.Equalf(t, tc.exp, subs.QualifiedChannels(), "GetSubscriptionTemplate should qualify %s", tc.sub.Channel)
		})
	}

	// Deribit's documented channels, and the name each takes for a subscription with a pair, for one with a kind, currency
	// and index, and for one without params. A channel that takes no instrument has its second name for a pair too, and one
	// without its second or third name rejects that subscription
	documented := map[string]struct {
		instrument, filtered, unfiltered string
		private                          bool
	}{
		"platform_state":                      {filtered: "platform_state", unfiltered: "platform_state"},
		"platform_state.public_methods_state": {filtered: "platform_state.public_methods_state", unfiltered: "platform_state.public_methods_state"},
		"announcements":                       {filtered: "announcements", unfiltered: "announcements"},
		"book":                                {instrument: "book.BTC-PERPETUAL.100ms"},
		"ticker":                              {instrument: "ticker.BTC-PERPETUAL.100ms"},
		"incremental_ticker":                  {instrument: "incremental_ticker.BTC-PERPETUAL"},
		"perpetual":                           {instrument: "perpetual.BTC-PERPETUAL.100ms"},
		"quote":                               {instrument: "quote.BTC-PERPETUAL"},
		"trades":                              {instrument: "trades.BTC-PERPETUAL.100ms", filtered: "trades.future_combo.BTC.100ms"},
		"block_trade_confirmations":           {filtered: "block_trade_confirmations.BTC", unfiltered: "block_trade_confirmations", private: true},
		"deribit_price_index":                 {filtered: "deribit_price_index.btc_usd"},
		"deribit_price_ranking":               {filtered: "deribit_price_ranking.btc_usd"},
		"deribit_price_statistics":            {filtered: "deribit_price_statistics.btc_usd"},
		"deribit_volatility_index":            {filtered: "deribit_volatility_index.btc_usd"},
		"markprice.options":                   {filtered: "markprice.options.btc_usd"},
		"estimated_expiration_price":          {filtered: "estimated_expiration_price.btc_usd"},
		"chart.trades":                        {instrument: "chart.trades.BTC-PERPETUAL.1D"},
		"instrument.creation":                 {filtered: "instrument.creation.future_combo.BTC", unfiltered: "instrument.creation.any.any"},
		"instrument.state":                    {filtered: "instrument.state.future_combo.BTC", unfiltered: "instrument.state.any.any"},
		"user.mmp_trigger":                    {filtered: "user.mmp_trigger.btc_usd", private: true},
		"user.portfolio":                      {filtered: "user.portfolio.BTC", unfiltered: "user.portfolio.any", private: true},
		"user.trades":                         {instrument: "user.trades.BTC-PERPETUAL.100ms", filtered: "user.trades.future_combo.BTC.100ms", unfiltered: "user.trades.any.any.100ms", private: true},
		"user.combo_trades":                   {instrument: "user.combo_trades.BTC-PERPETUAL.100ms", filtered: "user.combo_trades.future_combo.BTC.100ms", unfiltered: "user.combo_trades.combo.any.100ms", private: true},
		"user.orders":                         {instrument: "user.orders.BTC-PERPETUAL.100ms", filtered: "user.orders.future_combo.BTC.100ms", unfiltered: "user.orders.any.any.100ms", private: true},
		"user.changes":                        {instrument: "user.changes.BTC-PERPETUAL.100ms", filtered: "user.changes.future_combo.BTC.100ms", unfiltered: "user.changes.any.any.100ms", private: true},
		"user.access_log":                     {filtered: "user.access_log", unfiltered: "user.access_log", private: true},
		"user.lock":                           {filtered: "user.lock", unfiltered: "user.lock", private: true},
		"user.liquidation":                    {filtered: "user.liquidation", unfiltered: "user.liquidation", private: true},
		"user.isolated.liquidation":           {filtered: "user.isolated.liquidation", unfiltered: "user.isolated.liquidation", private: true},
		"user.lsp":                            {filtered: "user.lsp", unfiltered: "user.lsp", private: true},
		"block_rfq.maker":                     {filtered: "block_rfq.maker.BTC", unfiltered: "block_rfq.maker.any", private: true},
		"block_rfq.taker":                     {filtered: "block_rfq.taker.BTC", unfiltered: "block_rfq.taker.any", private: true},
		"block_rfq.maker.quotes":              {filtered: "block_rfq.maker.quotes.BTC", unfiltered: "block_rfq.maker.quotes.any", private: true},
		"block_rfq.trades":                    {filtered: "block_rfq.trades.BTC", unfiltered: "block_rfq.trades.any"},
	}
	assert.ElementsMatch(t, slices.Collect(maps.Keys(documented)), slices.Collect(maps.Keys(websocketChannels)), "websocketChannels should list each documented channel")
	for channel, exp := range documented {
		t.Run(channel, func(t *testing.T) {
			t.Parallel()
			unfiltered := &subscription.Subscription{Channel: channel, Authenticated: true, Interval: kline.HundredMilliseconds}
			if channel == ChannelChartTrades {
				unfiltered.Interval = kline.OneDay
			}
			filtered := unfiltered.Clone()
			filtered.Params = map[string]any{"kind": KindFutureCombo, "currency": "BTC", "index_name": "btc_usd"}
			ofInstrument := filtered.Clone()
			ofInstrument.Asset, ofInstrument.Pairs = asset.Futures, currency.Pairs{perp}
			missing := errChannelParameter
			if exp.filtered == "" {
				missing = errChannelNeedsInstrument
			}
			for _, tc := range []struct {
				name string
				sub  *subscription.Subscription
				exp  string
			}{
				{name: "of an instrument", sub: ofInstrument, exp: cmp.Or(exp.instrument, exp.filtered)},
				{name: "of a kind, currency and index", sub: filtered, exp: exp.filtered},
				{name: "without params", sub: unfiltered, exp: exp.unfiltered},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					subs, err := subscription.List{tc.sub}.ExpandTemplates(ex)
					if tc.exp == "" {
						assert.ErrorIsf(t, err, missing, "GetSubscriptionTemplate should reject %s %s", channel, tc.name)
						return
					}
					require.NoErrorf(t, err, "ExpandTemplates must not error for %s %s", channel, tc.name)
					assert.Equalf(t, []string{tc.exp}, subs.QualifiedChannels(), "GetSubscriptionTemplate should qualify %s %s", channel, tc.name)
				})
			}

			unauthenticated := ofInstrument.Clone()
			unauthenticated.Authenticated = false
			t.Run("without authentication", func(t *testing.T) {
				t.Parallel()
				_, err := subscription.List{unauthenticated}.ExpandTemplates(ex)
				if exp.private {
					assert.ErrorIsf(t, err, errChannelNeedsAuthentication, "GetSubscriptionTemplate should need an authenticated subscription to %s", channel)
				} else {
					assert.NoErrorf(t, err, "GetSubscriptionTemplate should not need an authenticated subscription to %s", channel)
				}
			})
		})
	}

	_, err := subscription.List{{Channel: ChannelQuote}}.ExpandTemplates(ex)
	assert.ErrorIs(t, err, errChannelNeedsInstrument, "GetSubscriptionTemplate should need pairs for an instrument channel")
	_, err = subscription.List{{Channel: ChannelTrades, Interval: kline.HundredMilliseconds}}.ExpandTemplates(ex)
	assert.ErrorIs(t, err, errChannelParameter, "GetSubscriptionTemplate should need a kind for trades without an asset")
	_, err = subscription.List{{Channel: "bogus"}}.ExpandTemplates(ex)
	assert.ErrorIs(t, err, subscription.ErrNotSupported, "GetSubscriptionTemplate should reject an unknown channel")
}

func TestWebsocketChannelName(t *testing.T) {
	t.Parallel()
	for channel, exp := range map[string]string{
		subscription.TickerChannel:    ChannelTicker,
		subscription.OrderbookChannel: ChannelBook,
		subscription.AllTradesChannel: ChannelTrades,
		subscription.CandlesChannel:   ChannelChartTrades,
		subscription.MyOrdersChannel:  ChannelUserOrders,
		subscription.MyTradesChannel:  ChannelUserTrades,
		subscription.MyAccountChannel: ChannelUserPortfolio,
		ChannelUserLock:               ChannelUserLock,
	} {
		t.Run(subtestName(channel), func(t *testing.T) {
			t.Parallel()
			name, err := websocketChannelName(&subscription.Subscription{Channel: channel})
			require.NoErrorf(t, err, "websocketChannelName must not error for %s", channel)
			assert.Equalf(t, exp, name, "websocketChannelName should name %s's channel", channel)
		})
	}
	_, err := websocketChannelName(&subscription.Subscription{Channel: "wibble"})
	assert.ErrorIs(t, err, subscription.ErrNotSupported, "websocketChannelName should reject an unknown channel")
	_, err = websocketChannelName(nil)
	assert.ErrorIs(t, err, common.ErrNilPointer, "websocketChannelName should reject a nil subscription")
}

func TestQualifyInstrumentChannel(t *testing.T) {
	t.Parallel()
	perp := currency.NewPairWithDelimiter("BTC", "PERPETUAL", currency.DashDelimiter)
	linear := currency.NewPairWithDelimiter("BTC", "USDC-PERPETUAL", currency.DashDelimiter)
	spot := currency.NewPair(currency.BTC, currency.USDC)
	for _, tc := range []struct {
		name   string
		sub    *subscription.Subscription
		linear bool
		spot   bool
		exp    string
		err    error
	}{
		{name: "book", sub: &subscription.Subscription{Channel: ChannelBook, Interval: kline.HundredMilliseconds}, exp: "book.BTC-PERPETUAL.100ms"},
		{name: "grouped book", sub: &subscription.Subscription{Channel: ChannelBook, Interval: kline.HundredMilliseconds, Levels: 20}, exp: "book.BTC-PERPETUAL.none.20.100ms"},
		{name: "book at an unsupported depth", sub: &subscription.Subscription{Channel: ChannelBook, Interval: kline.HundredMilliseconds, Levels: 5}, err: subscription.ErrInvalidLevel},
		{name: "book at an unsupported depth between those sent", sub: &subscription.Subscription{Channel: ChannelBook, Interval: kline.HundredMilliseconds, Levels: 11}, err: subscription.ErrInvalidLevel},
		{name: "book at negative levels", sub: &subscription.Subscription{Channel: ChannelBook, Interval: kline.HundredMilliseconds, Levels: -1}, err: subscription.ErrInvalidLevel},
		{name: "book deeper than those sent", sub: &subscription.Subscription{Channel: ChannelBook, Interval: kline.HundredMilliseconds, Levels: 100}, err: subscription.ErrInvalidLevel},
		{name: "book grouped by 5 at an unsupported depth", sub: &subscription.Subscription{Channel: ChannelBook, Interval: kline.HundredMilliseconds, Levels: 5, Params: map[string]any{"group": "5"}}, err: subscription.ErrInvalidLevel},
		{name: "book with an unsupported group", sub: &subscription.Subscription{Channel: ChannelBook, Interval: kline.HundredMilliseconds, Levels: 1, Params: map[string]any{"group": "3"}}, err: errChannelParameter},
		{name: "raw book unauthenticated", sub: &subscription.Subscription{Channel: ChannelBook, Interval: kline.Raw}, err: errChannelNeedsAuthentication},
		{name: "raw book authenticated", sub: &subscription.Subscription{Channel: ChannelBook, Interval: kline.Raw, Authenticated: true}, exp: "book.BTC-PERPETUAL.raw"},
		{name: "user changes unauthenticated", sub: &subscription.Subscription{Channel: ChannelUserChanges, Interval: kline.HundredMilliseconds}, err: errChannelNeedsAuthentication},
		{name: "quote", sub: &subscription.Subscription{Channel: ChannelQuote}, exp: "quote.BTC-PERPETUAL"},
		{name: "ticker with levels", sub: &subscription.Subscription{Channel: ChannelTicker, Interval: kline.HundredMilliseconds, Levels: 10}, exp: "ticker.BTC-PERPETUAL.100ms"},
		{name: "ticker of a linear perpetual", sub: &subscription.Subscription{Channel: ChannelTicker, Interval: kline.HundredMilliseconds}, linear: true, exp: "ticker.BTC_USDC-PERPETUAL.100ms"},
		{name: "spot pair of a subscription for every asset", sub: &subscription.Subscription{Channel: ChannelTicker, Asset: asset.All, Interval: kline.HundredMilliseconds}, spot: true, exp: "ticker.BTC_USDC.100ms"},
		{name: "unknown channel", sub: &subscription.Subscription{Channel: "bogus"}, err: subscription.ErrNotSupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			a, pair := asset.Futures, perp
			switch {
			case tc.linear:
				pair = linear
			case tc.spot:
				a, pair = asset.Spot, spot
			}
			qualified, err := qualifyInstrumentChannel(tc.sub, a, pair)
			require.ErrorIsf(t, err, tc.err, "qualifyInstrumentChannel must return the expected error for %s", tc.sub.Channel)
			assert.Equalf(t, tc.exp, qualified, "qualifyInstrumentChannel should qualify %s", tc.sub.Channel)
		})
	}
}

func TestQualifyChannel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		sub  *subscription.Subscription
		exp  string
		err  error
	}{
		{name: "user trades of a kind and currency", sub: &subscription.Subscription{Channel: ChannelUserTrades, Authenticated: true, Interval: kline.HundredMilliseconds, Params: map[string]any{"kind": KindOption, "currency": "BTC"}}, exp: "user.trades.option.BTC.100ms"},
		{name: "user trades without a kind", sub: &subscription.Subscription{Channel: ChannelUserTrades, Authenticated: true, Interval: kline.HundredMilliseconds}, exp: "user.trades.any.any.100ms"},
		{name: "user combo trades without a kind", sub: &subscription.Subscription{Channel: ChannelUserComboTrades, Authenticated: true, Interval: kline.HundredMilliseconds}, exp: "user.combo_trades.combo.any.100ms"},
		{name: "user combo trades of a kind and currency", sub: &subscription.Subscription{Channel: ChannelUserComboTrades, Authenticated: true, Interval: kline.HundredMilliseconds, Params: map[string]any{"kind": KindFutureCombo, "currency": "BTC"}}, exp: "user.combo_trades.future_combo.BTC.100ms"},
		{name: "instrument creation", sub: &subscription.Subscription{Channel: ChannelInstrumentCreation}, exp: "instrument.creation.any.any"},
		{name: "instrument creation of a kind not a string", sub: &subscription.Subscription{Channel: ChannelInstrumentCreation, Params: map[string]any{"kind": 5}}, err: errChannelParameter},
		{name: "instrument creation of a currency not a string", sub: &subscription.Subscription{Channel: ChannelInstrumentCreation, Params: map[string]any{"currency": 5}}, err: errChannelParameter},
		{name: "ticker without an instrument", sub: &subscription.Subscription{Channel: ChannelTicker, Interval: kline.HundredMilliseconds}, err: errChannelNeedsInstrument},
		{name: "option mark prices of an index", sub: &subscription.Subscription{Channel: ChannelMarkPriceOptions, Params: map[string]any{"index_name": "eth_usd"}}, exp: "markprice.options.eth_usd"},
		{name: "option mark prices without an index", sub: &subscription.Subscription{Channel: ChannelMarkPriceOptions}, err: errChannelParameter},
		{name: "block RFQ trades of a currency code", sub: &subscription.Subscription{Channel: ChannelBlockRFQTrades, Params: map[string]any{"currency": currency.USDC}}, exp: "block_rfq.trades.USDC"},
		{name: "block RFQ trades of a currency not a string", sub: &subscription.Subscription{Channel: ChannelBlockRFQTrades, Params: map[string]any{"currency": true}}, err: errChannelParameter},
		{name: "block trade confirmations of a currency list", sub: &subscription.Subscription{Channel: ChannelBlockTradeConfirmations, Authenticated: true, Params: map[string]any{"currency": []string{}}}, err: errChannelParameter},
		{name: "block RFQ maker unauthenticated", sub: &subscription.Subscription{Channel: ChannelBlockRFQMaker, Params: map[string]any{"currency": "BTC"}}, err: errChannelNeedsAuthentication},
		{name: "announcements", sub: &subscription.Subscription{Channel: ChannelAnnouncements}, exp: "announcements"},
		{name: "announcements subscribed authenticated, given a currency they do not take", sub: &subscription.Subscription{Channel: ChannelAnnouncements, Authenticated: true, Params: map[string]any{"currency": "BTC"}}, exp: "announcements"},
		{name: "announcements given a currency they do not take", sub: &subscription.Subscription{Channel: ChannelAnnouncements, Params: map[string]any{"currency": "BTC"}}, exp: "announcements"},
		{name: "trades of a kind and currency", sub: &subscription.Subscription{Channel: ChannelTrades, Interval: kline.HundredMilliseconds, Params: map[string]any{"kind": KindOption, "currency": "btc"}}, exp: "trades.option.BTC.100ms"},
		{name: "trades without a kind", sub: &subscription.Subscription{Channel: ChannelTrades, Interval: kline.HundredMilliseconds}, err: errChannelParameter},
		{name: "trades of any kind", sub: &subscription.Subscription{Channel: ChannelTrades, Interval: kline.HundredMilliseconds, Params: map[string]any{"kind": channelAny}}, err: errChannelParameter},
		{name: "trades of an upper case any kind", sub: &subscription.Subscription{Channel: ChannelTrades, Interval: kline.HundredMilliseconds, Params: map[string]any{"kind": "ANY", "currency": "BTC"}}, err: errChannelParameter},
		{name: "trades at an unsupported interval", sub: &subscription.Subscription{Channel: ChannelTrades, Interval: kline.OneMin, Params: map[string]any{"kind": KindFuture}}, err: kline.ErrUnsupportedInterval},
		{name: "unknown channel", sub: &subscription.Subscription{Channel: "bogus"}, err: subscription.ErrNotSupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			qualified, err := qualifyChannel(tc.sub)
			require.ErrorIsf(t, err, tc.err, "qualifyChannel must return the expected error for %s", tc.sub.Channel)
			assert.Equalf(t, tc.exp, qualified, "qualifyChannel should qualify %s", tc.sub.Channel)
		})
	}
}

func TestValidateChannelSubscription(t *testing.T) {
	t.Parallel()
	name, channel, err := validateChannelSubscription(&subscription.Subscription{Channel: subscription.MyTradesChannel, Authenticated: true})
	require.NoError(t, err, "validateChannelSubscription must not error for an authenticated private channel")
	assert.Equal(t, ChannelUserTrades, name, "validateChannelSubscription should return the Deribit channel")
	assert.Equal(t, websocketChannels[ChannelUserTrades], channel, "validateChannelSubscription should return the channel's description")
	_, _, err = validateChannelSubscription(&subscription.Subscription{Channel: subscription.MyTradesChannel})
	assert.ErrorIs(t, err, errChannelNeedsAuthentication, "validateChannelSubscription should need a private channel to be authenticated")
	_, _, err = validateChannelSubscription(&subscription.Subscription{Channel: "bogus"})
	assert.ErrorIs(t, err, subscription.ErrNotSupported, "validateChannelSubscription should reject an unknown channel")
}

func TestAppendChannelInterval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		sub     *subscription.Subscription
		channel websocketChannel
		exp     string
		err     error
	}{
		{name: "100ms interval", sub: &subscription.Subscription{Interval: kline.HundredMilliseconds}, channel: websocketChannel{interval: true}, exp: "c.100ms"},
		{name: "1s interval", sub: &subscription.Subscription{Interval: kline.ThousandMilliseconds}, channel: websocketChannel{interval: true}, exp: "c.agg2"},
		{name: "raw interval authenticated", sub: &subscription.Subscription{Interval: kline.Raw, Authenticated: true}, channel: websocketChannel{interval: true}, exp: "c.raw"},
		{name: "raw interval unauthenticated", sub: &subscription.Subscription{Interval: kline.Raw}, channel: websocketChannel{interval: true}, err: errChannelNeedsAuthentication},
		{name: "no interval", sub: &subscription.Subscription{}, channel: websocketChannel{interval: true}, err: kline.ErrUnsupportedInterval},
		{name: "resolution", sub: &subscription.Subscription{Interval: kline.OneHour}, channel: websocketChannel{resolution: true}, exp: "c.60"},
		{name: "unsupported resolution", sub: &subscription.Subscription{Interval: kline.HundredMilliseconds}, channel: websocketChannel{resolution: true}, err: kline.ErrUnsupportedInterval},
		{name: "channel without an interval", sub: &subscription.Subscription{Interval: kline.HundredMilliseconds}, exp: "c"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			qualified, err := appendChannelInterval("c", tc.sub, &tc.channel)
			require.ErrorIsf(t, err, tc.err, "appendChannelInterval must return the expected error for %s", tc.sub.Interval)
			assert.Equalf(t, tc.exp, qualified, "appendChannelInterval should append %s", tc.sub.Interval)
		})
	}
}

func TestChartResolution(t *testing.T) {
	t.Parallel()
	for interval, exp := range map[kline.Interval]string{
		kline.OneMin: "1", kline.ThreeMin: "3", kline.FiveMin: "5", kline.TenMin: "10", kline.FifteenMin: "15", kline.ThirtyMin: "30",
		kline.OneHour: "60", kline.TwoHour: "120", kline.ThreeHour: "180", kline.SixHour: "360", kline.TwelveHour: "720", kline.OneDay: "1D",
	} {
		t.Run(interval.Short(), func(t *testing.T) {
			t.Parallel()
			resolution, err := chartResolution(interval)
			require.NoErrorf(t, err, "chartResolution must not error for %s", interval)
			assert.Equalf(t, exp, resolution, "chartResolution should convert %s", interval)
		})
	}
	for _, interval := range []kline.Interval{kline.HundredMilliseconds, kline.FourHour, kline.OneWeek} {
		t.Run(interval.Short(), func(t *testing.T) {
			t.Parallel()
			_, err := chartResolution(interval)
			assert.ErrorIsf(t, err, kline.ErrUnsupportedInterval, "chartResolution should reject %s", interval)
		})
	}
}

func TestBookGroup(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		params map[string]any
		exp    string
		err    error
	}{
		{name: "no parameters", exp: "none"},
		{name: "none", params: map[string]any{"group": "none"}, exp: "none"},
		{name: "1", params: map[string]any{"group": "1"}, exp: "1"},
		{name: "5", params: map[string]any{"group": "5"}, exp: "5"},
		{name: "10", params: map[string]any{"group": "10"}, exp: "10"},
		{name: "100", params: map[string]any{"group": "100"}, exp: "100"},
		{name: "number string", params: map[string]any{"group": "250"}, exp: "250"},
		{name: "float", params: map[string]any{"group": float64(25)}, exp: "25"},
		{name: "integer", params: map[string]any{"group": 2}, exp: "2"},
		{name: "fraction", params: map[string]any{"group": float64(2.5)}, err: errChannelParameter},
		{name: "empty", params: map[string]any{"group": ""}, err: errChannelParameter},
		{name: "capitalised none", params: map[string]any{"group": "None"}, err: errChannelParameter},
		{name: "unsupported number", params: map[string]any{"group": "4"}, err: errChannelParameter},
		{name: "boolean", params: map[string]any{"group": true}, err: errChannelParameter},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			group, err := bookGroup(tc.params)
			require.ErrorIsf(t, err, tc.err, "bookGroup must return the expected error for %v", tc.params)
			assert.Equalf(t, tc.exp, group, "bookGroup should return the group for %v", tc.params)
		})
	}
}

func TestChannelParameter(t *testing.T) {
	t.Parallel()
	value, err := channelParameter(map[string]any{"kind": KindSpot}, "kind", channelAny)
	require.NoError(t, err, "channelParameter must not error for a set parameter")
	assert.Equal(t, KindSpot, value, "channelParameter should return a set parameter")
	value, err = channelParameter(nil, "kind", channelAny)
	require.NoError(t, err, "channelParameter must not error for an unset parameter with a default")
	assert.Equal(t, channelAny, value, "channelParameter should return the default for an unset parameter")
	for _, tc := range []struct {
		name         string
		params       map[string]any
		defaultValue string
	}{
		{name: "unset"},
		{name: "empty", params: map[string]any{"index_name": ""}},
		{name: "with a dot", params: map[string]any{"index_name": "btc.usd"}},
		{name: "not a string", params: map[string]any{"index_name": 1}},
		{name: "empty with a default", params: map[string]any{"index_name": ""}, defaultValue: channelAny},
		{name: "with a dot and a default", params: map[string]any{"index_name": "btc.usd"}, defaultValue: channelAny},
		{name: "not a string with a default", params: map[string]any{"index_name": 1}, defaultValue: channelAny},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := channelParameter(tc.params, "index_name", tc.defaultValue)
			assert.ErrorIsf(t, err, errChannelParameter, "channelParameter should reject %v", tc.params)
		})
	}
}

func TestChannelCurrency(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		params   map[string]any
		required bool
		exp      string
		err      error
	}{
		{name: "required and unset", required: true, exp: channelAny},
		{name: "optional and unset", exp: ""},
		{name: "any", params: map[string]any{"currency": "ANY"}, exp: channelAny},
		{name: "any in mixed case", params: map[string]any{"currency": "Any"}, exp: channelAny},
		{name: "lower case", params: map[string]any{"currency": "btc"}, exp: "BTC"},
		{name: "currency code", params: map[string]any{"currency": currency.NewCode("usdc")}, exp: "USDC"},
		{name: "empty", params: map[string]any{"currency": ""}, err: errChannelParameter},
		{name: "with a dot", params: map[string]any{"currency": "btc.usd"}, err: errChannelParameter},
		{name: "not a string", params: map[string]any{"currency": 1}, err: errChannelParameter},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ccy, err := channelCurrency(tc.params, tc.required)
			require.ErrorIsf(t, err, tc.err, "channelCurrency must return the expected error for %v", tc.params)
			assert.Equalf(t, tc.exp, ccy, "channelCurrency should return the currency for %v", tc.params)
		})
	}
}

// heldSubscription returns the subscription an exchange holds for a qualified channel, or nil; the live tests share one
// connection, so each checks only the channels it subscribes, which no other test subscribes
func heldSubscription(ex *Exchange, channel string) *subscription.Subscription {
	for _, s := range ex.Websocket.GetSubscriptions() {
		if s.QualifiedChannel == channel {
			return s
		}
	}
	return nil
}

func TestSubscribe(t *testing.T) { //nolint:tparallel // Its limits can run out beside other tests, so only its cases run in parallel
	ex, venue := newWebsocketTestExchange(t)
	conn := subscriptionConnection(t, ex)
	const channel = "deribit_price_index.sol_usdc"
	public := &subscription.Subscription{Channel: ChannelPriceIndex, Params: map[string]any{"index_name": "sol_usdc"}}
	require.NoError(t, ex.Subscribe(t.Context(), conn, subscription.List{public}), "Subscribe must not error")
	held := heldSubscription(ex, channel)
	require.NotNil(t, held, "Subscribe must store the acknowledged subscription under its qualified channel")
	if mockTests {
		requests := venue.received("public/subscribe")
		require.Len(t, requests, 1, "Subscribe must send a public/subscribe request")
		assert.JSONEq(t, `{"channels":["deribit_price_index.sol_usdc"]}`, string(requests[0].Params), "Subscribe should send the qualified channel")
		assert.Equal(t, subscriptionVenueConnection, requests[0].connection, "Subscribe should subscribe the connection given")
	}
	require.NoError(t, ex.Unsubscribe(t.Context(), conn, subscription.List{held}), "Unsubscribe must not error")
	assert.Nil(t, heldSubscription(ex, channel), "Unsubscribe should remove the acknowledged subscription")

	assert.ErrorIs(t, ex.Subscribe(t.Context(), conn, subscription.List{{Channel: "bogus"}}), subscription.ErrNotSupported, "Subscribe should reject an unknown channel")
	assert.ErrorIs(t, ex.Subscribe(t.Context(), conn, subscription.List{{Channel: ChannelPriceIndex}}), errChannelParameter, "Subscribe should return a qualification failure")
	t.Run("missing connection", func(t *testing.T) {
		t.Parallel()
		for _, tc := range missingConnections {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				unconnected := newTestExchange(t)
				err := unconnected.Subscribe(t.Context(), tc.conn, subscription.List{{Channel: ChannelPriceIndex, Params: map[string]any{"index_name": "sol_usdc"}}})
				assert.ErrorIsf(t, err, websocket.ErrNotConnected, "Subscribe should report a %s connection as not connected", tc.name)
				assert.Nilf(t, heldSubscription(unconnected, channel), "Subscribe should hold no channel subscribed without a connection, for a %s connection", tc.name)
			})
		}
	})

	perp := currency.NewPairWithDelimiter("BTC", "PERPETUAL", currency.DashDelimiter)
	t.Run("book at levels Deribit does not send", func(t *testing.T) {
		t.Parallel()
		book := &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Futures, Pairs: currency.Pairs{perp}, Interval: kline.HundredMilliseconds, Levels: 5}
		assert.ErrorIs(t, ex.Subscribe(t.Context(), conn, subscription.List{book}), subscription.ErrInvalidLevel, "Subscribe should refuse a book set in code at levels Deribit does not send")
		assert.Nil(t, heldSubscription(ex, "book.BTC-PERPETUAL.100ms"), "Subscribe should not subscribe the ungrouped book instead")
	})

	if !mockTests {
		return
	}
	plainBook := func() *subscription.Subscription {
		return &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Futures, Pairs: currency.Pairs{perp}, Interval: kline.HundredMilliseconds}
	}
	groupedBook := func() *subscription.Subscription {
		return &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Futures, Pairs: currency.Pairs{perp}, Interval: kline.HundredMilliseconds, Levels: 10}
	}

	t.Run("channels differing by a parameter", func(t *testing.T) {
		t.Parallel()
		ex, _ := newWebsocketTestExchange(t)
		conn := subscriptionConnection(t, ex)
		btc := &subscription.Subscription{Channel: ChannelPriceIndex, Params: map[string]any{"index_name": "btc_usd"}}
		eth := &subscription.Subscription{Channel: ChannelPriceIndex, Params: map[string]any{"index_name": "eth_usd"}}
		require.NoError(t, ex.Subscribe(t.Context(), conn, subscription.List{btc, eth}), "Subscribe must not error for two indexes")
		assert.ElementsMatch(t, []string{"deribit_price_index.btc_usd", "deribit_price_index.eth_usd"}, ex.Websocket.GetSubscriptions().QualifiedChannels(), "Subscribe should hold each index's channel")
		require.NoError(t, ex.Unsubscribe(t.Context(), conn, subscription.List{heldSubscription(ex, "deribit_price_index.eth_usd")}), "Unsubscribe must not error")
		assert.Equal(t, []string{"deribit_price_index.btc_usd"}, ex.Websocket.GetSubscriptions().QualifiedChannels(), "Unsubscribe should leave the other index's channel held")
	})

	t.Run("held already", func(t *testing.T) {
		t.Parallel()
		ex, venue := newWebsocketTestExchange(t)
		conn := subscriptionConnection(t, ex)
		require.NoError(t, ex.Subscribe(t.Context(), conn, subscription.List{{Channel: ChannelPriceIndex, Params: map[string]any{"index_name": "btc_usd"}}}), "Subscribe must not error")
		sub := heldSubscription(ex, "deribit_price_index.btc_usd")
		require.NotNil(t, sub, "Subscribe must hold the subscription")
		err := ex.Subscribe(t.Context(), conn, subscription.List{sub, {Channel: ChannelPriceIndex, Params: map[string]any{"index_name": "btc_usd"}}})
		assert.ErrorIs(t, err, subscription.ErrDuplicate, "Subscribe should refuse a subscription held already, and an equal one")
		assert.Len(t, venue.received("public/subscribe"), 1, "Subscribe should send nothing for a subscription held already")

		require.NoError(t, sub.SetState(subscription.ResubscribingState), "SetState must not error")
		assert.ErrorIs(t, ex.Subscribe(t.Context(), conn, subscription.List{sub}), subscription.ErrDuplicate, "Subscribe should report holding a subscription resubscribing twice")
		assert.Len(t, venue.received("public/subscribe"), 2, "Subscribe should subscribe a subscription held resubscribing")
		assert.Equal(t, subscription.SubscribedState, sub.State(), "Subscribe should leave a subscription held resubscribing subscribed")
	})

	t.Run("book channels requested together", func(t *testing.T) {
		t.Parallel()
		ex, venue := newWebsocketTestExchange(t)
		rawBook := plainBook()
		rawBook.Interval = kline.Raw
		rawBook.Authenticated = true
		tickerSub := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Futures, Pairs: currency.Pairs{perp}, Interval: kline.HundredMilliseconds}
		err := ex.Subscribe(t.Context(), subscriptionConnection(t, ex), subscription.List{groupedBook(), rawBook, tickerSub})
		assert.ErrorIs(t, err, subscription.ErrExclusiveSubscription, "Subscribe should refuse a public and a private book channel of one instrument")
		requests := venue.received("public/subscribe")
		require.Len(t, requests, 1, "Subscribe must still subscribe the other channels")
		assert.JSONEq(t, `{"channels":["ticker.BTC-PERPETUAL.100ms"]}`, string(requests[0].Params), "Subscribe should send neither book channel")
		assert.Empty(t, venue.received("private/subscribe"), "Subscribe should send nothing for the refused raw book")
		assert.Equal(t, []string{"ticker.BTC-PERPETUAL.100ms"}, ex.Websocket.GetSubscriptions().QualifiedChannels(), "Subscribe should hold neither book channel")
	})

	t.Run("book channel held", func(t *testing.T) {
		t.Parallel()
		ex, venue := newWebsocketTestExchange(t)
		conn := subscriptionConnection(t, ex)
		require.NoError(t, ex.Subscribe(t.Context(), conn, subscription.List{plainBook()}), "Subscribe must not error for a plain book")
		err := ex.Subscribe(t.Context(), conn, subscription.List{groupedBook()})
		assert.ErrorIs(t, err, subscription.ErrExclusiveSubscription, "Subscribe should refuse a grouped book while the instrument's plain book is held")
		assert.Len(t, venue.received("public/subscribe"), 1, "Subscribe should send nothing for a refused book channel")
		assert.Equal(t, []string{"book.BTC-PERPETUAL.100ms"}, ex.Websocket.GetSubscriptions().QualifiedChannels(), "Subscribe should hold only the book channel held before")
	})

	t.Run("book channels requested at once", func(t *testing.T) {
		t.Parallel()
		ex, venue := newWebsocketTestExchange(t)
		conn := subscriptionConnection(t, ex)
		venue.delayNext("public/subscribe", 200*time.Millisecond)
		errs := make([]error, 2)
		var wg sync.WaitGroup
		for i, book := range []*subscription.Subscription{plainBook(), groupedBook()} {
			wg.Go(func() { errs[i] = ex.Subscribe(t.Context(), conn, subscription.List{book}) })
		}
		wg.Wait()
		refused := slices.IndexFunc(errs, func(err error) bool { return errors.Is(err, subscription.ErrExclusiveSubscription) })
		require.NotEqual(t, -1, refused, "Subscribe must refuse one of two book channels requested at once")
		assert.NoError(t, errs[1-refused], "Subscribe should subscribe the other book channel")
		assert.Len(t, ex.Websocket.GetSubscriptions(), 1, "Subscribe should hold one book channel of the instrument")
		assert.Len(t, venue.received("public/subscribe"), 1, "Subscribe should send only the book channel it holds")
	})

	t.Run("unsubscribe during a subscribe", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			access string
			sub    *subscription.Subscription
		}{
			{"public", &subscription.Subscription{Channel: ChannelPriceIndex, Params: map[string]any{"index_name": "btc_usd"}}},
			{"private", &subscription.Subscription{Channel: ChannelUserLiquidation, Authenticated: true}},
		} {
			t.Run(tc.access, func(t *testing.T) {
				t.Parallel()
				ex, venue := newWebsocketTestExchange(t)
				conn := subscriptionConnection(t, ex)
				method := tc.access + "/subscribe"
				venue.delayNext(method, 150*time.Millisecond)
				subscribed := make(chan error, 1)
				go func() { subscribed <- ex.Subscribe(t.Context(), conn, subscription.List{tc.sub}) }()
				require.Eventually(t, func() bool { return len(venue.received(method)) == 1 }, 5*time.Second, time.Millisecond, "Subscribe must send its request")
				assert.NoError(t, ex.Unsubscribe(t.Context(), conn, subscription.List{tc.sub}), "Unsubscribe should wait for the subscribe under way, then remove its subscription")
				assert.NoError(t, <-subscribed, "Subscribe should not error")
				assert.Empty(t, ex.Websocket.GetSubscriptions(), "Unsubscribe should leave no subscription held")
			})
		}
	})
}

func TestUnsubscribe(t *testing.T) {
	t.Parallel()
	const channel = "user.liquidation"

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t)
		conn := subscriptionConnection(t, ex)
		private := &subscription.Subscription{Channel: ChannelUserLiquidation, Authenticated: true}
		require.NoError(t, ex.Subscribe(t.Context(), conn, subscription.List{private}), "Subscribe must not error for a private channel")
		held := heldSubscription(ex, channel)
		require.NotNil(t, held, "Subscribe must store the private subscription under its qualified channel")
		require.NoError(t, ex.Unsubscribe(t.Context(), conn, subscription.List{held}), "Unsubscribe must not error for a private channel")
		assert.Nil(t, heldSubscription(ex, channel), "Unsubscribe should remove the private subscription")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		conn := subscriptionConnection(t, ex)
		private := &subscription.Subscription{Channel: ChannelUserLiquidation, Authenticated: true}
		require.NoError(t, ex.Subscribe(t.Context(), conn, subscription.List{private}), "Subscribe must not error for a private channel")
		held := heldSubscription(ex, channel)
		require.NotNil(t, held, "Subscribe must store the private subscription under its qualified channel")
		require.NoError(t, ex.Unsubscribe(t.Context(), conn, subscription.List{held}), "Unsubscribe must not error for a private channel")
		assert.Nil(t, heldSubscription(ex, channel), "Unsubscribe should remove the private subscription")
		requests := venue.received("private/subscribe")
		require.Len(t, requests, 1, "Subscribe must subscribe a private channel through private/subscribe")
		assert.Equal(t, subscriptionVenueConnection, requests[0].connection, "Subscribe should subscribe the connection given")
		requests = venue.received("private/unsubscribe")
		require.Len(t, requests, 1, "Unsubscribe must unsubscribe a private channel through private/unsubscribe")
		assert.Equal(t, subscriptionVenueConnection, requests[0].connection, "Unsubscribe should unsubscribe the connection given")
	})

	unconnected := newTestExchange(t)
	assert.ErrorIs(t, unconnected.Unsubscribe(t.Context(), undialledConnection(t, unconnected), subscription.List{{Channel: ChannelPriceIndex}}), errChannelParameter, "Unsubscribe should return a qualification failure")

	t.Run("missing connection", func(t *testing.T) {
		t.Parallel()
		for _, tc := range missingConnections {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				err := newTestExchange(t).Unsubscribe(t.Context(), tc.conn, subscription.List{{Channel: ChannelPriceIndex, Params: map[string]any{"index_name": "sol_usdc"}}})
				assert.ErrorIsf(t, err, websocket.ErrNotConnected, "Unsubscribe should report a %s connection as not connected", tc.name)
			})
		}
	})
}

func TestHandleSubscription(t *testing.T) {
	t.Parallel()
	ex, _ := newWebsocketTestExchange(t)
	conn := subscriptionConnection(t, ex)
	require.NoError(t, ex.handleSubscription(t.Context(), conn, true, false, nil), "handleSubscription must not error without subscriptions")

	disconnected := newTestExchange(t)
	indexSubs, err := disconnected.expandSubscriptions(subscription.List{{Channel: ChannelPriceIndex, Params: map[string]any{"index_name": "btc_usd"}}})
	require.NoError(t, err, "expandSubscriptions must not error")
	err = disconnected.handleSubscription(t.Context(), undialledConnection(t, disconnected), true, false, indexSubs)
	assert.ErrorIs(t, err, websocket.ErrNotConnected, "handleSubscription should return the request failure")

	_, err = newTestExchange(t).WebsocketAPI().Subscribe(t.Context(), []string{"deribit_price_index.btc_usd"})
	assert.ErrorIs(t, err, websocket.ErrNotConnected, "WebsocketAPI.Subscribe should error without a connection")

	if !mockTests {
		return
	}
	subs, err := ex.expandSubscriptions(subscription.List{
		{Channel: ChannelPriceIndex, Params: map[string]any{"index_name": unacknowledgedChannel}},
		{Channel: ChannelPriceIndex, Params: map[string]any{"index_name": "btc_usd"}},
	})
	require.NoError(t, err, "expandSubscriptions must not error")
	err = ex.handleSubscription(t.Context(), conn, true, false, subs)
	assert.ErrorIs(t, err, errUnacknowledgedSubscription, "handleSubscription should report a channel Deribit does not acknowledge")
	held := ex.Websocket.GetSubscriptions()
	require.Len(t, held, 1, "handleSubscription must store the acknowledged subscription alone, though it follows one not acknowledged")
	assert.Equal(t, "deribit_price_index.btc_usd", held[0].QualifiedChannel, "handleSubscription should store the acknowledged channel")
	require.NoError(t, ex.handleSubscription(t.Context(), conn, false, false, held), "handleSubscription must not error unsubscribing")
	assert.Empty(t, ex.Websocket.GetSubscriptions(), "handleSubscription should remove the unsubscribed channel")
}

func TestSendSubscriptionRequest(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		// A websocket of its own, as the shared one's channels belong to the tests that subscribe them
		ex, _ := newDedicatedWebsocketTestExchange(t, nil)
		for _, subscribe := range []bool{true, false} {
			acknowledged, err := ex.sendSubscriptionRequest(t.Context(), subscriptionConnection(t, ex), subscribe, false, []string{"deribit_price_index.btc_usd"})
			require.NoErrorf(t, err, "sendSubscriptionRequest must not error when subscribe is %t", subscribe)
			assert.Equalf(t, []string{"deribit_price_index.btc_usd"}, acknowledged, "sendSubscriptionRequest should return the channel Deribit acknowledged when subscribe is %t", subscribe)
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		// The requests run serially and in order over one connection, so a request that carries state into the next fails
		for _, tc := range []struct {
			name               string
			subscribe, private bool
			method             string
		}{
			{"public subscribe", true, false, "public/subscribe"},
			{"private subscribe", true, true, "private/subscribe"},
			{"public unsubscribe", false, false, "public/unsubscribe"},
			{"private unsubscribe", false, true, "private/unsubscribe"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				acknowledged, err := ex.sendSubscriptionRequest(t.Context(), subscriptionConnection(t, ex), tc.subscribe, tc.private, []string{"user.liquidation"})
				require.NoErrorf(t, err, "sendSubscriptionRequest must not error for %s", tc.method)
				assert.Equalf(t, []string{"user.liquidation"}, acknowledged, "sendSubscriptionRequest should return the channels %s acknowledged", tc.method)
				requests := venue.received(tc.method)
				require.Lenf(t, requests, 1, "sendSubscriptionRequest must send %s", tc.method)
				assert.JSONEqf(t, `{"channels":["user.liquidation"]}`, string(requests[0].Params), "sendSubscriptionRequest should send the channels in %s", tc.method)
				assert.Equalf(t, subscriptionVenueConnection, requests[0].connection, "sendSubscriptionRequest should send %s over the connection given", tc.method)
			})
		}
	})
}

func TestRefuseHeldSubscriptions(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	newSub := func(index string) *subscription.Subscription {
		sub := &subscription.Subscription{Channel: ChannelPriceIndex, Params: map[string]any{"index_name": index}, QualifiedChannel: "deribit_price_index." + index}
		sub.SetKey(subscription.QualifiedKey{Subscription: sub})
		return sub
	}
	held, resubscribing := newSub("btc_usd"), newSub("eth_usd")
	require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(nil, held, resubscribing), "AddSuccessfulSubscriptions must not error")
	require.NoError(t, resubscribing.SetState(subscription.ResubscribingState), "SetState must not error")
	unheld, equal, equalToResubscribing, equalResubscribing := newSub("sol_usdc"), newSub("btc_usd"), newSub("eth_usd"), newSub("btc_usd")
	require.NoError(t, equalResubscribing.SetState(subscription.ResubscribingState), "SetState must not error")
	allowed, err := ex.refuseHeldSubscriptions(subscription.List{held, unheld, equal, resubscribing, equalToResubscribing, equalResubscribing})
	assert.Equal(t, subscription.List{unheld, resubscribing}, allowed, "refuseHeldSubscriptions should allow a subscription not held, and one held resubscribing")
	assert.ErrorIs(t, err, subscription.ErrDuplicate, "refuseHeldSubscriptions should refuse a subscription held already")
	var joined interface{ Unwrap() []error }
	require.ErrorAs(t, err, &joined, "refuseHeldSubscriptions must return an error for each subscription refused")
	assert.Len(t, joined.Unwrap(), 4, "refuseHeldSubscriptions should refuse the held subscription and the three equal to held ones")

	allowed, err = ex.refuseHeldSubscriptions(subscription.List{unheld})
	assert.NoError(t, err, "refuseHeldSubscriptions should not error without a subscription held")
	assert.Equal(t, subscription.List{unheld}, allowed, "refuseHeldSubscriptions should allow every subscription not held")
}

func TestSubscriptionsScaleConnections(t *testing.T) {
	t.Parallel()
	subs := make(subscription.List, 501)
	for i := range subs {
		subs[i] = &subscription.Subscription{Enabled: true, Channel: ChannelPriceIndex, Params: map[string]any{"index_name": "index_" + strconv.Itoa(i)}}
	}
	ex, venue := connectWebsocketTestExchange(t, true, subs)
	assert.Len(t, ex.Websocket.GetSubscriptions(), len(subs), "the manager should hold every subscription")
	require.Equal(t, 3, venue.connectionCount(), "the manager must open a second subscription connection for the channels past the first one's limit")
	assert.Empty(t, venue.receivedOn(requestVenueConnection, "public/subscribe"), "the manager should subscribe nothing on the request connection")
	for connection, exp := range map[int]int{subscriptionVenueConnection: 500, subscriptionVenueConnection + 1: 1} {
		t.Run("connection "+strconv.Itoa(connection), func(t *testing.T) {
			t.Parallel()
			requests := venue.receivedOn(connection, "public/subscribe")
			require.Lenf(t, requests, 1, "the manager must subscribe connection %d's channels in one request", connection)
			var params SubscriptionRequest
			require.NoError(t, json.Unmarshal(requests[0].Params, &params), "the subscribe params must decode")
			assert.Lenf(t, params.Channels, exp, "connection %d should subscribe its share of the channels", connection)
			assert.Lenf(t, venue.receivedOn(connection, "public/auth"), 1, "the manager should log connection %d in", connection)
		})
	}
}

func TestRefuseBookConflicts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		held      []string
		requested []string
		allowed   []string
		refused   int
	}{
		{name: "no book channel", requested: []string{"ticker.BTC-PERPETUAL.100ms", "deribit_price_index.btc_usd"}, allowed: []string{"deribit_price_index.btc_usd", "ticker.BTC-PERPETUAL.100ms"}},
		{name: "one book channel twice", requested: []string{"book.BTC-PERPETUAL.100ms", "book.BTC-PERPETUAL.100ms"}, allowed: []string{"book.BTC-PERPETUAL.100ms", "book.BTC-PERPETUAL.100ms"}},
		{name: "book channels of two instruments", requested: []string{"book.BTC-PERPETUAL.100ms", "book.ETH-PERPETUAL.none.10.100ms"}, allowed: []string{"book.BTC-PERPETUAL.100ms", "book.ETH-PERPETUAL.none.10.100ms"}},
		{name: "plain and grouped requested", requested: []string{"book.BTC-PERPETUAL.100ms", "book.BTC-PERPETUAL.none.10.100ms", "book.ETH-PERPETUAL.100ms", "ticker.BTC-PERPETUAL.100ms"}, allowed: []string{"book.ETH-PERPETUAL.100ms", "ticker.BTC-PERPETUAL.100ms"}, refused: 2},
		{name: "two intervals requested", requested: []string{"book.BTC-PERPETUAL.100ms", "book.BTC-PERPETUAL.agg2"}, allowed: []string{}, refused: 2},
		{name: "two groupings requested", requested: []string{"book.BTC-PERPETUAL.none.10.100ms", "book.BTC-PERPETUAL.5.1.100ms"}, allowed: []string{}, refused: 2},
		{name: "three requested", requested: []string{"book.BTC-PERPETUAL.100ms", "book.BTC-PERPETUAL.agg2", "book.BTC-PERPETUAL.none.10.100ms"}, allowed: []string{}, refused: 3},
		{name: "books of two instruments held", held: []string{"book.BTC-PERPETUAL.100ms", "book.ETH-PERPETUAL.100ms"}, requested: []string{"book.BTC-PERPETUAL.agg2", "book.ETH-PERPETUAL.agg2"}, allowed: []string{}, refused: 2},
		{name: "grouped while plain held", held: []string{"book.BTC-PERPETUAL.100ms"}, requested: []string{"book.BTC-PERPETUAL.none.10.100ms", "book.ETH-PERPETUAL.none.10.100ms"}, allowed: []string{"book.ETH-PERPETUAL.none.10.100ms"}, refused: 1},
		{name: "plain while grouped held", held: []string{"book.BTC-PERPETUAL.none.10.100ms"}, requested: []string{"book.BTC-PERPETUAL.raw"}, allowed: []string{}, refused: 1},
		{name: "held book channel requested", held: []string{"book.BTC-PERPETUAL.100ms"}, requested: []string{"book.BTC-PERPETUAL.100ms"}, allowed: []string{"book.BTC-PERPETUAL.100ms"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			newSub := func(channel string) *subscription.Subscription {
				sub := &subscription.Subscription{Enabled: true, Channel: notificationChannelName(channel), QualifiedChannel: channel}
				sub.SetKey(subscription.QualifiedKey{Subscription: sub})
				return sub
			}
			for _, channel := range tc.held {
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(nil, newSub(channel)), "AddSuccessfulSubscriptions must not error")
			}
			requested := make(subscription.List, len(tc.requested))
			for i, channel := range tc.requested {
				requested[i] = newSub(channel)
			}
			allowed, err := ex.refuseBookConflicts(requested)
			assert.Equal(t, tc.allowed, allowed.QualifiedChannels(), "refuseBookConflicts should leave the conflicting book channels out")
			if tc.refused == 0 {
				assert.NoError(t, err, "refuseBookConflicts should not error without a conflict")
				return
			}
			assert.ErrorIs(t, err, subscription.ErrExclusiveSubscription, "refuseBookConflicts should refuse a second book channel of an instrument")
			refusals := 1
			var joined interface{ Unwrap() []error }
			if errors.As(err, &joined) {
				refusals = len(joined.Unwrap())
			}
			assert.Equal(t, tc.refused, refusals, "refuseBookConflicts should return an error for each channel left out")
		})
	}
}

func TestBookInstrument(t *testing.T) {
	t.Parallel()
	for channel, exp := range map[string]string{
		"book.BTC-PERPETUAL.100ms":         "BTC-PERPETUAL",
		"book.BTC-PERPETUAL.none.10.100ms": "BTC-PERPETUAL",
		"book.ETH_USDC.raw":                "ETH_USDC",
		"book.BTC-PERPETUAL":               "",
		"bookkeeping.BTC-PERPETUAL.100ms":  "",
		"ticker.BTC-PERPETUAL.100ms":       "",
		"book":                             "",
	} {
		t.Run(subtestName(channel), func(t *testing.T) {
			t.Parallel()
			instrument, ok := bookInstrument(channel)
			assert.Equalf(t, exp != "", ok, "bookInstrument should report whether %s is a qualified book channel", channel)
			assert.Equalf(t, exp, instrument, "bookInstrument should return %s's instrument", channel)
		})
	}
}

func TestWebsocketBlockRFQQuotesUnmarshalJSON(t *testing.T) {
	t.Parallel()
	quote := `{"block_rfq_quote_id":1301,"block_rfq_id":724,"quote_state":"open","price":10,"amount":25,"direction":"buy"}`
	exp := WebsocketBlockRFQQuotes{{BlockRFQQuoteID: 1301, BlockRFQID: 724, QuoteState: "open", Price: 10, Amount: 25, Direction: DirectionBuy}}
	for name, data := range map[string]string{"list": `[` + quote + `]`, "single quote": quote} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var quotes WebsocketBlockRFQQuotes
			require.NoErrorf(t, json.Unmarshal([]byte(data), &quotes), "Unmarshal must not error for %s", data)
			assert.Equalf(t, exp, quotes, "UnmarshalJSON should decode %s", data)
		})
	}
	var quotes WebsocketBlockRFQQuotes
	require.NoError(t, json.Unmarshal([]byte(`null`), &quotes), "Unmarshal must not error for null")
	assert.Empty(t, quotes, "UnmarshalJSON should decode null as no quotes")
	assert.Error(t, json.Unmarshal([]byte(`"quote"`), &quotes), "UnmarshalJSON should reject a string")
}

func TestWebsocketInstrumentCreationUnmarshalJSON(t *testing.T) {
	t.Parallel()
	var created WebsocketInstrumentCreation
	require.NoError(t, json.Unmarshal([]byte(`{"instrument_name":"BTC-PERPETUAL","kind":"future","expiration_timestamp":32503708800000,"timestamp":1671696002000}`), &created), "Unmarshal must not error")
	exp := WebsocketInstrumentCreation{
		InstrumentName:      "BTC-PERPETUAL",
		Kind:                KindFuture,
		ExpirationTimestamp: types.Time(time.UnixMilli(32503708800000)),
		Timestamp:           types.Time(time.UnixMilli(1671696002000)),
	}
	assert.Equal(t, exp, created, "UnmarshalJSON should decode the instrument and the notification's timestamp")
	assert.Error(t, json.Unmarshal([]byte(`{"instrument_name":1}`), &created), "UnmarshalJSON should reject a malformed instrument")
	assert.Error(t, json.Unmarshal([]byte(`{"timestamp":"soon"}`), &created), "UnmarshalJSON should reject a malformed timestamp")
}
