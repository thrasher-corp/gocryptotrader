package deribit

import (
	"context"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
)

func TestWebsocketAPIAuthenticate(t *testing.T) {
	t.Parallel()

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t)
		_, err := ex.WebsocketAPI().Authenticate(t.Context(), nil)
		require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketAPI.Authenticate must reject a nil request")
		result, err := ex.WebsocketAPI().Authenticate(t.Context(), testAuthenticateRequest(t))
		require.NoError(t, err, "WebsocketAPI.Authenticate must not error")
		assert.NotEmpty(t, result.AccessToken, "WebsocketAPI.Authenticate should return an access token")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		_, err := ex.WebsocketAPI().Authenticate(t.Context(), nil)
		require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketAPI.Authenticate must reject a nil request")
		result, err := ex.WebsocketAPI().Authenticate(t.Context(), testAuthenticateRequest(t))
		require.NoError(t, err, "WebsocketAPI.Authenticate must not error")
		assert.Equal(t, testAccessToken("connection mainaccount"), result, "WebsocketAPI.Authenticate should decode the token")
		// The manager logged the request connection in first, with a client signature
		requests := venue.receivedOn(requestVenueConnection, "public/auth")
		require.Len(t, requests, 2, "the manager and WebsocketAPI.Authenticate must each log the request connection in")
		var params map[string]any
		require.NoError(t, json.Unmarshal(requests[0].Params, &params), "the connection's authentication params must decode")
		assert.Equal(t, GrantTypeClientSignature, params["grant_type"], "the connection should authenticate with a client signature")
		assert.NotContains(t, params, "client_secret", "the connection should not send the client secret")

		venue.answerNext("public/auth", `{"result":{"token_type":"bearer"}}`)
		_, err = ex.WebsocketAPI().Authenticate(t.Context(), testAuthenticateRequest(t))
		assert.ErrorIs(t, err, errNoAccessToken, "WebsocketAPI.Authenticate should refuse a result without an access token")
	})

	arg := &AuthenticateRequest{GrantType: GrantTypeClientCredentials, ClientID: testClientID, ClientSecret: testClientSecret}
	_, err := newTestExchange(t).WebsocketAPI().Authenticate(t.Context(), arg)
	assert.ErrorIs(t, err, websocket.ErrNotConnected, "WebsocketAPI.Authenticate should error without a websocket connection")

	t.Run("authenticates an unauthenticated connection", func(t *testing.T) {
		t.Parallel()
		ex, venue := newUnauthenticatedWebsocketTestExchange(t)
		_, err := ex.WebsocketAPI().GetSubaccounts(t.Context(), true)
		require.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.GetSubaccounts must not be sent before the connection authenticates")
		_, err = ex.WebsocketAPI().Authenticate(t.Context(), testAuthenticateRequest(t))
		require.NoError(t, err, "WebsocketAPI.Authenticate must not error")
		assert.True(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "WebsocketAPI.Authenticate should mark the connection authenticated")
		result, err := ex.WebsocketAPI().GetSubaccounts(t.Context(), true)
		require.NoError(t, err, "WebsocketAPI.GetSubaccounts must not error once the connection authenticates")
		assert.Equal(t, testSubaccounts(), result, "WebsocketAPI.GetSubaccounts should decode every field")
		assert.Len(t, venue.received("private/get_subaccounts"), 1, "only the request made once the connection authenticated should be sent")
	})
}

func TestAuthenticateConnection(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newDedicatedWebsocketTestExchange(t, nil)
		result, err := ex.authenticateConnection(t.Context(), requestConnection(t, ex), testAuthenticateRequest(t))
		require.NoError(t, err, "authenticateConnection must not error")
		assert.NotEmpty(t, result.AccessToken, "authenticateConnection should return an access token")
		assert.True(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "authenticateConnection should mark the connection authenticated")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		const credentials = `{"grant_type":"client_credentials","client_id":"` + testClientID + `","client_secret":"` + testClientSecret + `"}`
		earlier := &accounts.Credentials{Key: "earlier-client-id"}
		configured := &accounts.Credentials{Key: testClientID, Secret: testClientSecret, SubAccount: "sub"}
		for _, tc := range []struct {
			name   string
			arg    *AuthenticateRequest
			answer string
			sent   string
			exp    *AccessTokenResponse
			// login holds the credentials the connection is then recorded as logged in with
			login *accounts.Credentials
			err   error
			code  int64
		}{
			{name: "a token", arg: testAuthenticateRequest(t), sent: credentials, exp: testAccessToken("connection mainaccount"), login: configured},
			{
				name:   "a token for a client signature",
				arg:    &AuthenticateRequest{GrantType: GrantTypeClientSignature, ClientID: testClientID, Timestamp: time.UnixMilli(1700000000123), Signature: "signature", Nonce: "nonce", Data: "data", State: "state", Scope: "session:name"},
				answer: `{"result":{"access_token":"token","scope":"session:name","state":"state"}}`,
				sent:   `{"grant_type":"client_signature","client_id":"` + testClientID + `","signature":"signature","nonce":"nonce","data":"data","state":"state","scope":"session:name","timestamp":1700000000123}`,
				exp:    &AccessTokenResponse{AccessToken: "token", Scope: "session:name", State: "state"},
				login:  configured,
			},
			{
				name:   "a token for another client's signature, which leaves out its secret",
				arg:    &AuthenticateRequest{GrantType: GrantTypeClientSignature, ClientID: "other-client-id", Timestamp: time.UnixMilli(1700000000123), Signature: "signature"},
				answer: `{"result":{"access_token":"token"}}`,
				sent:   `{"grant_type":"client_signature","client_id":"other-client-id","signature":"signature","timestamp":1700000000123}`,
				exp:    &AccessTokenResponse{AccessToken: "token"},
				login:  &accounts.Credentials{Key: "other-client-id"},
			},
			{
				name:   "a token for another client's credentials",
				arg:    &AuthenticateRequest{GrantType: GrantTypeClientCredentials, ClientID: "other-client-id", ClientSecret: "other-client-secret"},
				answer: `{"result":{"access_token":"token"}}`,
				sent:   `{"grant_type":"client_credentials","client_id":"other-client-id","client_secret":"other-client-secret"}`,
				exp:    &AccessTokenResponse{AccessToken: "token"},
				login:  &accounts.Credentials{Key: "other-client-id", Secret: "other-client-secret"},
			},
			{
				name:   "a token for a refresh token, which can be another client's",
				arg:    &AuthenticateRequest{GrantType: GrantTypeRefreshToken, ClientID: testClientID, RefreshToken: "refresh"},
				answer: `{"result":{"access_token":"token"}}`,
				sent:   `{"grant_type":"refresh_token","client_id":"` + testClientID + `","refresh_token":"refresh"}`,
				exp:    &AccessTokenResponse{AccessToken: "token"},
			},
			{name: "a nil request", login: earlier, err: common.ErrNilPointer},
			{name: "an undocumented grant type", arg: &AuthenticateRequest{GrantType: "password"}, login: earlier, err: errInvalidGrantType},
			{name: "a result without an access token", arg: testAuthenticateRequest(t), answer: `{"result":{"token_type":"bearer"}}`, sent: credentials, err: errNoAccessToken},
			{name: "a refusal", arg: testAuthenticateRequest(t), answer: `{"error":{"code":13004,"message":"invalid_credentials"}}`, sent: credentials, code: 13004},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, venue := newUnauthenticatedWebsocketTestExchange(t)
				ex.SetCredentials(configured)
				if tc.answer != "" {
					venue.answerNext("public/auth", tc.answer)
				}
				conn := requestConnection(t, ex)
				ex.beginLogin(conn)(earlier)
				result, err := ex.authenticateConnection(t.Context(), conn, tc.arg)
				assert.Equalf(t, tc.login, ex.connectionLogin(conn), "authenticateConnection should record the credentials the connection is known to be logged in with, for %s", tc.name)
				ex.beginLogin(conn)(earlier)
				assert.Equalf(t, earlier, ex.connectionLogin(conn), "authenticateConnection should let the next login be recorded, for %s", tc.name)
				switch {
				case tc.code != 0:
					var apiErr *APIError
					require.ErrorAsf(t, err, &apiErr, "authenticateConnection must return Deribit's error for %s", tc.name)
					assert.Equalf(t, tc.code, apiErr.Code, "authenticateConnection should return Deribit's code for %s", tc.name)
				case tc.err != nil:
					assert.ErrorIsf(t, err, tc.err, "authenticateConnection should refuse %s", tc.name)
				default:
					require.NoErrorf(t, err, "authenticateConnection must not error for %s", tc.name)
					assert.Equalf(t, tc.exp, result, "authenticateConnection should return the token for %s", tc.name)
				}
				assert.Equalf(t, tc.err == nil && tc.code == 0, ex.Websocket.CanUseAuthenticatedEndpoints(), "authenticateConnection should mark the connection authenticated only once it returns a token, for %s", tc.name)
				requests := venue.receivedOn(requestVenueConnection, "public/auth")
				if tc.sent == "" {
					assert.Emptyf(t, requests, "authenticateConnection should not send %s", tc.name)
					return
				}
				require.Lenf(t, requests, 1, "authenticateConnection must send one request over the connection given, for %s", tc.name)
				assert.JSONEqf(t, tc.sent, string(requests[0].Params), "authenticateConnection should send every parameter given, for %s", tc.name)
			})
		}
	})

	t.Run("answered after the manager replaces its connection", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the live tests share one websocket, which a flush would reconnect")
		}
		ex, venue := newWebsocketTestExchange(t)
		conn := &answeringConnection{Connection: requestConnection(t, ex), answer: func() string {
			venue.answerNext("public/auth", `{"error":{"code":13004,"message":"invalid_credentials"}}`)
			assert.NoError(t, ex.Websocket.FlushChannels(t.Context()), "FlushChannels should connect the websocket again, though its login fails")
			return `{"result":{"access_token":"token"}}`
		}}
		_, err := ex.authenticateConnection(t.Context(), conn, testAuthenticateRequest(t))
		require.NoError(t, err, "authenticateConnection must not error")
		assert.Nil(t, ex.connectionLogin(conn), "authenticateConnection should record no login for a connection the manager has replaced")
		_, err = ex.WebsocketAPI().GetSubaccounts(t.Context(), true)
		assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "authenticateConnection should not allow private requests over the connection that replaced its own, whose login failed")
	})

	for _, grant := range []string{GrantTypeClientCredentials, GrantTypeRefreshToken} {
		t.Run("beside another login, with a "+grant+" grant", func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			other := &accounts.Credentials{Key: "other-client-id"}
			conn := new(answeringConnection)
			conn.answer = func() string {
				assert.Nil(t, ex.connectionLogin(conn), "authenticateConnection should forget the login before it sends its request")
				ex.beginLogin(conn)(other)
				return `{"result":{"access_token":"token"}}`
			}
			ex.beginLogin(conn)(other)
			_, err := ex.authenticateConnection(t.Context(), conn, &AuthenticateRequest{GrantType: grant, ClientID: testClientID, ClientSecret: testClientSecret, RefreshToken: "refresh"})
			require.NoError(t, err, "authenticateConnection must not error")
			assert.Nil(t, ex.connectionLogin(conn), "authenticateConnection should leave the login unknown when another overlaps its own")
		})
	}
}

func TestWebsocketAPIExchangeToken(t *testing.T) {
	t.Parallel()
	_, err := newTestExchange(t).WebsocketAPI().ExchangeToken(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketAPI.ExchangeToken must reject a nil request")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		auth, err := e.Authenticate(t.Context(), testAuthenticateRequest(t))
		require.NoError(t, err, "Authenticate must not error")
		// A websocket of its own, as a token exchange may switch the connection it is sent on to another subject
		ex, _ := newDedicatedWebsocketTestExchange(t, nil)
		_, err = ex.WebsocketAPI().ExchangeToken(t.Context(), &ExchangeTokenRequest{RefreshToken: auth.RefreshToken, SubjectID: liveForeignID})
		requireRefusedOnMerits(t, err, "WebsocketAPI.ExchangeToken", "subject_id")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().ExchangeToken(t.Context(), &ExchangeTokenRequest{RefreshToken: mockRefreshToken, SubjectID: mockSubjectID})
		require.NoError(t, err, "WebsocketAPI.ExchangeToken must not error")
		exp := testAccessToken("session:named_session mainaccount")
		exp.EnabledFeatures = nil
		assert.Equal(t, exp, result, "WebsocketAPI.ExchangeToken should decode the token")
		assert.Len(t, venue.received("public/exchange_token"), 1, "WebsocketAPI.ExchangeToken should send its request over the websocket")
		_, overWebsocket, err := ex.privateCall(t.Context())
		require.NoError(t, err, "privateCall must not error")
		assert.False(t, overWebsocket, "WebsocketAPI.ExchangeToken should leave the configured account's requests to HTTP, as the connection then acts for the token's subject")
	})

	t.Run("mocked, with a scope", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock websocket venue's answers are checked in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		venue.answerNext("public/exchange_token", `{"result":{"access_token":"token","scope":"session:name account:read"}}`)
		result, err := ex.WebsocketAPI().ExchangeToken(t.Context(), &ExchangeTokenRequest{RefreshToken: mockRefreshToken, SubjectID: mockSubjectID, Scope: "session:name account:read"})
		require.NoError(t, err, "WebsocketAPI.ExchangeToken must not error with a scope")
		assert.Equal(t, &AccessTokenResponse{AccessToken: "token", Scope: "session:name account:read"}, result, "WebsocketAPI.ExchangeToken should return the scoped token")
		sent := venue.received("public/exchange_token")
		require.Len(t, sent, 1, "WebsocketAPI.ExchangeToken must send one request")
		assert.JSONEq(t, `{"refresh_token":"`+mockRefreshToken+`","subject_id":`+strconv.Itoa(mockSubjectID)+`,"scope":"session:name account:read"}`, string(sent[0].Params), "WebsocketAPI.ExchangeToken should send the scope the token is limited to")
	})
}

func TestWebsocketAPIForkToken(t *testing.T) {
	t.Parallel()
	_, err := newTestExchange(t).WebsocketAPI().ForkToken(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "WebsocketAPI.ForkToken must reject a nil request")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		arg := testAuthenticateRequest(t)
		arg.Scope = "session:" + liveSessionName
		auth, err := e.Authenticate(t.Context(), arg)
		require.NoError(t, err, "Authenticate must not error for a session scoped token")
		ex, _ := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().ForkToken(t.Context(), &ForkTokenRequest{RefreshToken: auth.RefreshToken, SessionName: liveSessionName + "-fork"})
		if requireAnsweredOnMerits(t, err, "WebsocketAPI.ForkToken") {
			assert.NotEmpty(t, result.AccessToken, "WebsocketAPI.ForkToken should return an access token")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		result, err := ex.WebsocketAPI().ForkToken(t.Context(), &ForkTokenRequest{RefreshToken: mockRefreshToken, SessionName: mockSessionName})
		require.NoError(t, err, "WebsocketAPI.ForkToken must not error")
		exp := testAccessToken("session:named_session mainaccount")
		exp.EnabledFeatures = nil
		assert.Equal(t, exp, result, "WebsocketAPI.ForkToken should decode the token")
		assert.Len(t, venue.received("public/fork_token"), 1, "WebsocketAPI.ForkToken should send its request over the websocket")
		_, overWebsocket, err := ex.privateCall(t.Context())
		require.NoError(t, err, "privateCall must not error")
		assert.True(t, overWebsocket, "WebsocketAPI.ForkToken should leave the configured account's requests on the websocket, as the connection keeps its login")
	})
}

// readContext runs a function before each value is read from a context
type readContext struct {
	context.Context //nolint:containedctx // readContext implements context.Context
	read            func()
}

// Value runs the function and returns the value
func (c readContext) Value(key any) any {
	c.read()
	return c.Context.Value(key)
}

func TestWebsocketAPILogout(t *testing.T) { //nolint:tparallel // Its limits can run out beside other tests, so only its cases run in parallel
	err := newTestExchange(t).WebsocketAPI().Logout(t.Context(), true)
	assert.ErrorIs(t, err, errWebsocketNotAuthenticated, "WebsocketAPI.Logout should error without an authenticated connection")

	unconnected := newTestExchange(t)
	unconnected.Websocket.SetCanUseAuthenticatedEndpoints(true)
	err = unconnected.WebsocketAPI().Logout(t.Context(), true)
	assert.ErrorIs(t, err, websocket.ErrNotConnected, "WebsocketAPI.Logout should error without a connection")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		// A websocket of its own, as a logout closes the connection it is sent on
		ex, _ := newDedicatedWebsocketTestExchange(t, nil)
		require.NoError(t, ex.WebsocketAPI().Logout(t.Context(), false), "WebsocketAPI.Logout must not error")
	})

	for _, tc := range []struct {
		name   string
		change func(*Exchange)
		// forgotten marks a change that forgets the connection's login itself
		forgotten bool
		err       error
	}{
		{name: "private requests stop", change: func(ex *Exchange) { ex.Websocket.SetCanUseAuthenticatedEndpoints(false) }, err: errWebsocketNotAuthenticated},
		{name: "its connection closes", change: func(ex *Exchange) { _ = ex.Websocket.Shutdown() }, err: websocket.ErrNotConnected},
		{name: "a flush replaces its connection", change: func(ex *Exchange) { _ = ex.Websocket.FlushChannels(t.Context()) }, forgotten: true, err: websocket.ErrNotConnected},
	} {
		t.Run("mocked, waiting on its rate limit when "+tc.name, func(t *testing.T) {
			t.Parallel()
			if !mockTests {
				t.Skip("the live tests share one websocket, which this stops")
			}
			ex, venue := newWebsocketTestExchange(t)
			conn := requestConnection(t, ex)
			// The rate limit is the first to read the logout's context
			ctx := readContext{Context: t.Context(), read: func() { tc.change(ex) }}
			assert.ErrorIs(t, ex.WebsocketAPI().Logout(ctx, false), tc.err, "WebsocketAPI.Logout should refuse a logout its connection can no longer carry")
			assert.Empty(t, venue.received("private/logout"), "WebsocketAPI.Logout should send nothing its connection can no longer carry")
			assert.Equal(t, tc.forgotten, ex.connectionLogin(conn) == nil, "WebsocketAPI.Logout should forget a login only once it logs the connection out")
		})
	}

	for _, tc := range []struct {
		name            string
		invalidateToken bool
		sent            string
		// overlapped logs the connection in as the logout is sent on it
		overlapped bool
	}{
		{name: "mocked", sent: `{"invalidate_token":false}`},
		{name: "mocked, invalidating the session's tokens", invalidateToken: true, sent: `{"invalidate_token":true}`},
		{name: "mocked, beside a login", sent: `{"invalidate_token":false}`, overlapped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if !mockTests {
				t.Skip("the recorded replies are checked in mock mode")
			}
			ex, venue := newWebsocketTestExchange(t)
			conn := requestConnection(t, ex)
			venue.onArrival(func(method string) {
				if method == "private/logout" {
					assert.Nil(t, ex.connectionLogin(conn), "WebsocketAPI.Logout should forget the connection's login, as Deribit then answers no private request on it")
				}
			})
			ctx := t.Context()
			var overlapped bool
			if tc.overlapped {
				// The connection reads its context as it sends a message, by when the logout has forgotten the login
				ctx = readContext{Context: ctx, read: func() {
					if ex.connectionLogin(conn) == nil {
						overlapped = true
						ex.beginLogin(conn)(&accounts.Credentials{Key: testClientID})
						assert.Nil(t, ex.connectionLogin(conn), "WebsocketAPI.Logout should leave the login unknown when a login overlaps it")
					}
				}}
			}
			require.NoError(t, ex.WebsocketAPI().Logout(ctx, tc.invalidateToken), "WebsocketAPI.Logout must not error")
			require.Equal(t, tc.overlapped, overlapped, "a login must overlap the logout only where the case says so")
			assert.Eventually(t, func() bool {
				return len(venue.received("private/logout")) == 1
			}, 5*time.Second, 10*time.Millisecond, "WebsocketAPI.Logout should send one logout request")
			requests := venue.received("private/logout")
			if assert.Len(t, requests, 1, "WebsocketAPI.Logout should send one logout request") {
				assert.Equal(t, "2.0", requests[0].JSONRPC, "WebsocketAPI.Logout should send the JSON-RPC version")
				assert.NotZero(t, requests[0].ID, "WebsocketAPI.Logout should send a request ID")
				assert.JSONEq(t, tc.sent, string(requests[0].Params), "WebsocketAPI.Logout should always send invalidate_token, which Deribit would otherwise default to true")
				assert.Equal(t, requestVenueConnection, requests[0].connection, "WebsocketAPI.Logout should close the request connection")
			}
			// The manager connects the websocket again once Deribit closes the request connection, which the test waits for,
			// so no request of the new connections is under way when it ends
			require.Eventually(t, func() bool {
				return ex.Websocket.IsConnected() && venue.connectionCount() == 4 && len(venue.received("public/set_heartbeat")) == 4
			}, 10*time.Second, 10*time.Millisecond, "the manager must connect the websocket again after a logout")
			for _, connection := range []int{3, 4} {
				t.Run("connection "+strconv.Itoa(connection), func(t *testing.T) {
					t.Parallel()
					assert.Lenf(t, venue.receivedOn(connection, "public/auth"), 1, "the manager should log new connection %d in after a logout", connection)
				})
			}

			t.Run("rate limit failure", func(t *testing.T) {
				t.Parallel()
				// An aborted rate limit barrier fails the logout's rate limit, which the limiters every Exchange shares cannot
				// be made to do for one test
				contexts, err := request.NewRateLimitBarrierContexts(t.Context(), 2)
				require.NoError(t, err, "NewRateLimitBarrierContexts must not error")
				request.AbortRateLimitBarrier(contexts[0])
				assert.ErrorIs(t, ex.WebsocketAPI().Logout(contexts[1], false), request.ErrRateLimitBarrierRejected, "WebsocketAPI.Logout should return a rate limit failure")
				assert.Len(t, venue.received("private/logout"), 1, "WebsocketAPI.Logout should send nothing once its rate limit fails")
			})
			t.Run("exchange without a rate limiter", func(t *testing.T) {
				t.Parallel()
				// The connection refuses an aborted barrier too, so an exchange without a requester shows the logout's own rate
				// limit is checked
				unlimited := new(Exchange)
				unlimited.Websocket = ex.Websocket
				assert.ErrorIs(t, unlimited.WebsocketAPI().Logout(t.Context(), false), request.ErrRequestSystemIsNil, "WebsocketAPI.Logout should return its own rate limit's failure")
				assert.Len(t, venue.received("private/logout"), 1, "WebsocketAPI.Logout should send nothing without a rate limiter")
			})
		})
	}
}
