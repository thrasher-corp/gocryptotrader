package deribit

import (
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/types"
)

const (
	// mockRefreshToken is the refresh token the mock token exchange and fork requests send
	mockRefreshToken = "mock-refresh-token"
	// mockSubjectID is the subaccount the mock token exchange switches to
	mockSubjectID = 10
	// mockSessionName is the session the mock token fork names
	mockSessionName = "forked_session_name"
)

// testAccessToken is the documented token response the mock token requests return
func testAccessToken(scope string) *AccessTokenResponse {
	return &AccessTokenResponse{
		AccessToken:     "1582628593469.1MbQ-J_4.CBP-OqOwm_FBdMYj4cRK2dMXyHPfBtXGpzLxhWg31nHu3H_Q60FpE5_vqUBEQGSiMrIGzw3nC37NMb9d1tpBNqBOM_Ql9pXOmgtV9Yj3Pq1c6BqC6dU6eTxHMFO67x8GpJxqw_QcKP5IepwGBD-gfKSHfAv9AEnLJkNu3JkMJBdLToY1lrBnuedF3dU_uARm",
		TokenType:       "bearer",
		ExpiresIn:       types.DurationSeconds(31536000 * time.Second),
		RefreshToken:    "1582628593469.1GP4rQd0.A9Wa78o5kFRIUP49mScaD1CqHgiK50HOl2VA6kCtWa8BQZU5Dr03BhcbXPNvEh3I_MVixKZXnyoBeKJwLl8LXnfo180ckAiPj3zOclcUu4zkXuF3NNP3sTPcDf1B3C1CwMKkJ1NOcf1yPmRbsrd7hbgQ-hLa40tfx6Oa-85ymm_3Z65LZcnCeLrqlj_A9jM",
		Scope:           scope,
		EnabledFeatures: []string{},
	}
}

// testAuthenticateRequest returns a client credentials request for the test credentials, or, live, the configured
// credentials
func testAuthenticateRequest(t *testing.T) *AuthenticateRequest {
	t.Helper()
	if mockTests {
		return &AuthenticateRequest{GrantType: GrantTypeClientCredentials, ClientID: testClientID, ClientSecret: testClientSecret}
	}
	creds, err := e.GetCredentials(t.Context())
	require.NoError(t, err, "GetCredentials must not error")
	return &AuthenticateRequest{GrantType: GrantTypeClientCredentials, ClientID: creds.Key, ClientSecret: creds.Secret}
}

func TestAuthenticate(t *testing.T) {
	t.Parallel()
	testReplyFields(t, map[string]AccessTokenResponse{
		`"apple_login":true`:               {AppleLogin: true},
		`"coinbase_login":true`:            {CoinbaseLogin: true},
		`"google_login":true`:              {GoogleLogin: true},
		`"mandatory_tfa_status":"enabled"`: {MandatoryTwoFactorAuthenticationStatus: "enabled"},
		`"sid":"gct"`:                      {SessionID: "gct"},
	})
	_, err := e.Authenticate(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "Authenticate must reject a nil request")
	_, err = e.Authenticate(t.Context(), &AuthenticateRequest{GrantType: "password"})
	require.ErrorIs(t, err, errInvalidGrantType, "Authenticate must reject an undocumented grant type")

	ex, lastParams := newTradingParamsCaptureExchange(t, `{"jsonrpc":"2.0","result":{"access_token":"token"}}`)
	_, err = ex.Authenticate(t.Context(), &AuthenticateRequest{GrantType: GrantTypeClientSignature, ClientID: testClientID, Timestamp: time.UnixMilli(1700000000123), Signature: "signature", Nonce: "nonce"})
	require.NoError(t, err, "Authenticate must not error for a client signature")
	assert.JSONEq(t, `{"grant_type":"client_signature","client_id":"`+testClientID+`","timestamp":1700000000123,"signature":"signature","nonce":"nonce"}`, lastParams(), "Authenticate should send a client signature's timestamp in Unix milliseconds")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		result, err := e.Authenticate(t.Context(), testAuthenticateRequest(t))
		require.NoError(t, err, "Authenticate must not error")
		assert.NotEmpty(t, result.RefreshToken, "Authenticate should return a refresh token")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.Authenticate(t.Context(), testAuthenticateRequest(t))
		require.NoError(t, err, "Authenticate must not error")
		assert.Equal(t, testAccessToken("connection mainaccount"), result, "Authenticate should decode the token")
	})

	arg := &AuthenticateRequest{GrantType: GrantTypeClientCredentials, ClientID: testClientID, ClientSecret: testClientSecret}
	testSentRequests(t, (*Exchange).Authenticate, WebsocketAPI.Authenticate, `{"access_token":"token"}`, []sentRequest[AuthenticateRequest]{
		{"client credentials", &AuthenticateRequest{GrantType: GrantTypeClientCredentials, ClientID: testClientID, ClientSecret: testClientSecret, State: "state", Scope: "connection trade:read"}, `public/auth {"grant_type":"client_credentials","client_id":"` + testClientID + `","client_secret":"` + testClientSecret + `","state":"state","scope":"connection trade:read"}`},
		{"a client signature over data", &AuthenticateRequest{GrantType: GrantTypeClientSignature, ClientID: testClientID, Timestamp: time.UnixMilli(1700000000123), Signature: "signature", Nonce: "nonce", Data: "data", State: "state", Scope: "session:name"}, `public/auth {"grant_type":"client_signature","client_id":"` + testClientID + `","signature":"signature","nonce":"nonce","data":"data","state":"state","scope":"session:name","timestamp":1700000000123}`},
		{"a refresh token", &AuthenticateRequest{GrantType: GrantTypeRefreshToken, RefreshToken: mockRefreshToken, State: "state"}, `public/auth {"grant_type":"refresh_token","refresh_token":"` + mockRefreshToken + `","state":"state"}`},
	})

	t.Run("a non-matching engine request", func(t *testing.T) {
		t.Parallel()
		ex, noDelay := newRateLimitedServerExchange(t, `{"jsonrpc":"2.0","result":{"access_token":"token"}}`)
		_, err := ex.Authenticate(noDelay, &AuthenticateRequest{GrantType: GrantTypeClientCredentials, ClientID: testClientID, ClientSecret: testClientSecret})
		assert.NoError(t, err, "Authenticate should wait on the non-matching engine limit alone")
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":{"access_token":""}}`).Authenticate(t.Context(), arg)
	assert.ErrorIs(t, err, errNoAccessToken, "Authenticate should reject a result without an access token")
	_, err = newUnavailableServerExchange(t).Authenticate(t.Context(), arg)
	assert.ErrorIs(t, err, request.ErrBadStatus, "Authenticate should return the request failure")
}

func TestAuthenticateRequestValidate(t *testing.T) {
	t.Parallel()
	now := time.Now()
	for _, tc := range []struct {
		name string
		arg  *AuthenticateRequest
		err  error
	}{
		{name: "nil request", err: common.ErrNilPointer},
		{name: "no grant type", arg: &AuthenticateRequest{ClientID: "id", ClientSecret: "secret"}, err: errInvalidGrantType},
		{name: "undocumented grant type", arg: &AuthenticateRequest{GrantType: "password"}, err: errInvalidGrantType},
		{name: "capitalised grant type", arg: &AuthenticateRequest{GrantType: "Client_credentials", ClientID: "id", ClientSecret: "secret"}, err: errInvalidGrantType},
		{name: "credentials without client ID", arg: &AuthenticateRequest{GrantType: GrantTypeClientCredentials, ClientSecret: "secret", State: "state", Scope: "scope"}, err: errClientIDRequired},
		{name: "credentials without secret", arg: &AuthenticateRequest{GrantType: GrantTypeClientCredentials, ClientID: "id", State: "state", Scope: "scope"}, err: errClientSecretRequired},
		{name: "credentials", arg: &AuthenticateRequest{GrantType: GrantTypeClientCredentials, ClientID: "id", ClientSecret: "secret"}},
		{name: "signature without client ID", arg: &AuthenticateRequest{GrantType: GrantTypeClientSignature, Timestamp: now, Signature: "sig", Nonce: "nonce", Data: "data", State: "state", Scope: "scope"}, err: errClientIDRequired},
		{name: "signature without timestamp", arg: &AuthenticateRequest{GrantType: GrantTypeClientSignature, ClientID: "id", Signature: "sig"}, err: errTimestampRequired},
		{name: "signature without signature", arg: &AuthenticateRequest{GrantType: GrantTypeClientSignature, ClientID: "id", Timestamp: now, Nonce: "nonce", Data: "data", State: "state", Scope: "scope"}, err: errSignatureRequired},
		{name: "signature", arg: &AuthenticateRequest{GrantType: GrantTypeClientSignature, ClientID: "id", Timestamp: now, Signature: "sig"}},
		{name: "refresh without token", arg: &AuthenticateRequest{GrantType: GrantTypeRefreshToken, ClientID: "id", ClientSecret: "secret", Signature: "sig", Nonce: "nonce", Data: "data", State: "state", Scope: "scope"}, err: errRefreshTokenRequired},
		{name: "refresh", arg: &AuthenticateRequest{GrantType: GrantTypeRefreshToken, RefreshToken: "token"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, tc.arg.validate(), tc.err, "validate should return the expected error for %s", tc.name)
		})
	}
}

func TestNewClientSignatureRequest(t *testing.T) {
	t.Parallel()
	creds := &accounts.Credentials{Key: testClientID, Secret: testClientSecret}
	timestamp := time.UnixMilli(1700000000000)
	// The signatures were computed independently with Python's hmac module from Deribit's documented formula
	result, err := NewClientSignatureRequest(creds, timestamp, "abc123", "")
	require.NoError(t, err, "NewClientSignatureRequest must not error")
	exp := &AuthenticateRequest{
		GrantType: GrantTypeClientSignature,
		ClientID:  testClientID,
		Timestamp: timestamp,
		Signature: "19d6e4709fd2be7a114744057afbbd2d40cee88fe897e0fc678a28b0fd116171",
		Nonce:     "abc123",
	}
	assert.Equal(t, exp, result, "NewClientSignatureRequest should sign the timestamp and nonce")

	result, err = NewClientSignatureRequest(creds, timestamp, "abc123", "data")
	require.NoError(t, err, "NewClientSignatureRequest must not error with data")
	exp.Signature, exp.Data = "7be07198f2c7c1e36d8a8b94dab0b4d85f5cf0b141c8f2df9fd1ba53b3c663d7", "data"
	assert.Equal(t, exp, result, "NewClientSignatureRequest should sign and send the data")

	first, err := NewClientSignatureRequest(creds, time.UnixMilli(1), "abc123", "")
	require.NoError(t, err, "NewClientSignatureRequest must not error for the first millisecond after 1970")
	for _, early := range []time.Time{time.Unix(0, 999999), time.UnixMilli(0), time.UnixMilli(-1)} {
		t.Run(early.UTC().Format(time.RFC3339Nano), func(t *testing.T) {
			t.Parallel()
			result, err := NewClientSignatureRequest(creds, early, "abc123", "")
			require.NoErrorf(t, err, "NewClientSignatureRequest must not error for %s", early)
			assert.Equalf(t, first.Signature, result.Signature, "NewClientSignatureRequest should sign %s as the timestamp sent for it", early)
		})
	}

	for _, tc := range []struct {
		name  string
		creds *accounts.Credentials
	}{
		{name: "no credentials"},
		{name: "secret without client ID", creds: &accounts.Credentials{Secret: testClientSecret}},
		{name: "client ID without secret", creds: &accounts.Credentials{Key: testClientID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := NewClientSignatureRequest(tc.creds, timestamp, "abc123", "data")
			assert.ErrorIs(t, err, errSignatureCredentials, "NewClientSignatureRequest should need a client ID and secret")
		})
	}
}

func TestAuthenticateParamsMarshalJSON(t *testing.T) {
	t.Parallel()
	encoded, err := json.Marshal(&AuthenticateParams{
		AuthenticateRequest: &AuthenticateRequest{GrantType: GrantTypeClientSignature, ClientID: "id", Timestamp: time.UnixMilli(1700000000000), Signature: "sig", Nonce: "nonce"},
		Timestamp:           1700000000000,
	})
	require.NoError(t, err, "Marshal must not error")
	assert.JSONEq(t, `{"grant_type":"client_signature","client_id":"id","timestamp":1700000000000,"signature":"sig","nonce":"nonce"}`, string(encoded), "AuthenticateParams should send the timestamp in Unix milliseconds once")
}

func TestAuthenticateRequestParams(t *testing.T) {
	t.Parallel()
	var nilRequest *AuthenticateRequest
	_, err := nilRequest.params()
	require.ErrorIs(t, err, common.ErrNilPointer, "params must reject a nil request")
	_, err = (&AuthenticateRequest{GrantType: "password"}).params()
	require.ErrorIs(t, err, errInvalidGrantType, "params must reject a request that fails validation")
	for _, tc := range []struct {
		name string
		arg  *AuthenticateRequest
		exp  uint64
	}{
		{name: "client credentials", arg: &AuthenticateRequest{GrantType: GrantTypeClientCredentials, ClientID: testClientID, ClientSecret: testClientSecret}},
		{name: "client signature", arg: &AuthenticateRequest{GrantType: GrantTypeClientSignature, ClientID: testClientID, Timestamp: time.UnixMilli(1700000000123), Signature: "signature", Nonce: "nonce"}, exp: 1700000000123},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			params, err := tc.arg.params()
			require.NoErrorf(t, err, "params must not error for %s", tc.name)
			assert.Samef(t, tc.arg, params.AuthenticateRequest, "params should send the request's fields for %s", tc.name)
			assert.Equalf(t, tc.exp, params.Timestamp, "params should send the timestamp in Unix milliseconds for %s", tc.name)
		})
	}
}

func TestAccessTokenResult(t *testing.T) {
	t.Parallel()
	_, err := accessTokenResult(nil)
	assert.ErrorIs(t, err, errNoAccessToken, "accessTokenResult should reject a null result")
	_, err = accessTokenResult(&AccessTokenResponse{RefreshToken: "refresh", TokenType: "bearer", Scope: "trade:read"})
	assert.ErrorIs(t, err, errNoAccessToken, "accessTokenResult should reject a result without an access token")
	token := testAccessToken("connection mainaccount")
	result, err := accessTokenResult(token)
	require.NoError(t, err, "accessTokenResult must not error for a token")
	assert.Same(t, token, result, "accessTokenResult should return the token")
}

func TestExchangeToken(t *testing.T) {
	t.Parallel()
	_, err := e.ExchangeToken(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "ExchangeToken must reject a nil request")
	_, err = e.ExchangeToken(t.Context(), &ExchangeTokenRequest{SubjectID: mockSubjectID, Scope: "session:name"})
	require.ErrorIs(t, err, errRefreshTokenRequired, "ExchangeToken must reject an empty refresh token")
	_, err = e.ExchangeToken(t.Context(), &ExchangeTokenRequest{RefreshToken: mockRefreshToken})
	require.ErrorIs(t, err, errSubjectIDRequired, "ExchangeToken must reject an empty subject ID")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		auth, err := e.Authenticate(t.Context(), testAuthenticateRequest(t))
		require.NoError(t, err, "Authenticate must return a refresh token to exchange")
		_, err = e.ExchangeToken(t.Context(), &ExchangeTokenRequest{RefreshToken: auth.RefreshToken, SubjectID: liveForeignID})
		requireRefusedOnMerits(t, err, "ExchangeToken", "subject_id")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.ExchangeToken(t.Context(), &ExchangeTokenRequest{RefreshToken: mockRefreshToken, SubjectID: mockSubjectID})
		require.NoError(t, err, "ExchangeToken must not error")
		exp := testAccessToken("session:named_session mainaccount")
		exp.EnabledFeatures = nil
		assert.Equal(t, exp, result, "ExchangeToken should decode the token")
	})

	testSentRequests(t, (*Exchange).ExchangeToken, WebsocketAPI.ExchangeToken, `{"access_token":"token"}`, []sentRequest[ExchangeTokenRequest]{
		{"every parameter", &ExchangeTokenRequest{RefreshToken: mockRefreshToken, SubjectID: 23, Scope: "session:name"}, `public/exchange_token {"refresh_token":"` + mockRefreshToken + `","subject_id":23,"scope":"session:name"}`},
	})

	noAccessToken := `{"jsonrpc":"2.0","result":{"access_token":"","refresh_token":"refresh","token_type":"bearer","scope":"session:name"}}`
	_, err = newResponseServerExchange(t, noAccessToken).ExchangeToken(t.Context(), &ExchangeTokenRequest{RefreshToken: mockRefreshToken, SubjectID: mockSubjectID, Scope: "session:name"})
	assert.ErrorIs(t, err, errNoAccessToken, "ExchangeToken should reject a result without an access token")
	_, err = newUnavailableServerExchange(t).ExchangeToken(t.Context(), &ExchangeTokenRequest{RefreshToken: mockRefreshToken, SubjectID: mockSubjectID})
	assert.ErrorIs(t, err, request.ErrBadStatus, "ExchangeToken should return the request failure")
}

func TestForkToken(t *testing.T) {
	t.Parallel()
	_, err := e.ForkToken(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "ForkToken must reject a nil request")
	_, err = e.ForkToken(t.Context(), &ForkTokenRequest{SessionName: mockSessionName})
	require.ErrorIs(t, err, errRefreshTokenRequired, "ForkToken must reject an empty refresh token")
	_, err = e.ForkToken(t.Context(), &ForkTokenRequest{RefreshToken: mockRefreshToken})
	require.ErrorIs(t, err, errSessionNameRequired, "ForkToken must reject an empty session name")

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		arg := testAuthenticateRequest(t)
		arg.Scope = "session:" + liveSessionName
		auth, err := e.Authenticate(t.Context(), arg)
		require.NoError(t, err, "Authenticate must return a session scoped refresh token to fork")
		result, err := e.ForkToken(t.Context(), &ForkTokenRequest{RefreshToken: auth.RefreshToken, SessionName: liveSessionName + "-fork"})
		if requireAnsweredOnMerits(t, err, "ForkToken") {
			assert.NotEmpty(t, result.AccessToken, "ForkToken should return the new session's access token")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		result, err := e.ForkToken(t.Context(), &ForkTokenRequest{RefreshToken: mockRefreshToken, SessionName: mockSessionName})
		require.NoError(t, err, "ForkToken must not error")
		exp := testAccessToken("session:named_session mainaccount")
		exp.EnabledFeatures = nil
		assert.Equal(t, exp, result, "ForkToken should decode the token")
	})

	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":null}`).ForkToken(t.Context(), &ForkTokenRequest{RefreshToken: mockRefreshToken, SessionName: mockSessionName})
	assert.ErrorIs(t, err, common.ErrNoResponse, "ForkToken should reject a null result")
	noAccessToken := `{"jsonrpc":"2.0","result":{"access_token":"","refresh_token":"refresh","token_type":"bearer","scope":"session:name"}}`
	_, err = newResponseServerExchange(t, noAccessToken).ForkToken(t.Context(), &ForkTokenRequest{RefreshToken: mockRefreshToken, SessionName: mockSessionName})
	assert.ErrorIs(t, err, errNoAccessToken, "ForkToken should reject a result without an access token")
	_, err = newUnavailableServerExchange(t).ForkToken(t.Context(), &ForkTokenRequest{RefreshToken: mockRefreshToken, SessionName: mockSessionName})
	assert.ErrorIs(t, err, request.ErrBadStatus, "ForkToken should return the request failure")
}
