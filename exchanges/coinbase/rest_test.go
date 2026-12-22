package coinbase

import (
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"weak"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	testutils "github.com/thrasher-corp/gocryptotrader/internal/testing/utils"
)

const (
	// canManipulateRealOrders lets live tests with credentials change the account they act for: place orders priced to
	// rest away from the market and try to cancel them, move funds and change settings, which they may leave changed, as
	// TestSetLeverage asks for an isolated leverage of 50 on the SOL perpetual and does not restore the previous one. The
	// cancel-all cases go ahead only once a listing finds none of the account's open orders in their scope, and those
	// closing a position once a position read shows it holds none, a US future's read also letting the close go ahead on a
	// missing position or NOT_FOUND, so an order or position opened between that check and the request or its retry, or
	// one a spot listing leaves out that the cancel's own listing finds, could be cancelled or closed too. The cases
	// editing and cancelling orders by ID or label name orders assumed not to be the account's: Advanced Trade orders
	// 00000000-0000-0000-0000-000000000000 and 00000000-0000-0000-0000-000000000001, neither of which is a version 4 UUID
	// like the IDs Coinbase assigned the orders in the recorded responses, and gateway order 1 and the label
	// gct-no-orders, so an order of the account's with one of those IDs, or the orders with that label, could be edited or
	// cancelled. The gateway edits they send are post only, which the gateway's docs allow on non-market, non-advanced
	// orders good till cancelled or for the day: for those derivatives orders, the docs say an edit that would take
	// liquidity is repriced, or, when it sets reject_post_only, can be refused and the order cancelled. The direct edits
	// set reject_post_only, as the wrapper's edit does when it makes an order post only, keeping an already post-only
	// order's setting otherwise. They expect the refusals the sandbox recordings and the gateway's error table give, and
	// no order cancelled for the label, none of which has been checked against Coinbase itself
	canManipulateRealOrders = false
	// testAPIKey is a placeholder CDP API key name, which the mock responses and the test servers accept
	testAPIKey = "organizations/mock-organisation/apiKeys/mock-key"
	// testDerivativesAccessToken is the placeholder gateway access token mock tests start with, so private gateway
	// requests match their recorded fixtures without exchanging a JWT first
	testDerivativesAccessToken = "mock-derivatives-access-token"
)

var e *Exchange

// testSigningKey is a placeholder CDP secret, an ECDSA key generated for the test binary; nothing verifies it but
// the tests that check the signatures made with it
var testSigningKey = sync.OnceValues(func() (*ecdsa.PrivateKey, error) {
	return ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
})

// newTestCredentials returns the placeholder credentials, the placeholder key with the generated secret as SEC1 PEM
func newTestCredentials() (*accounts.Credentials, error) {
	key, err := testSigningKey()
	if err != nil {
		return nil, err
	}
	der, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		return nil, err
	}
	return &accounts.Credentials{Key: testAPIKey, Secret: string(pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: der}))}, nil
}

// testCredentials returns the placeholder credentials
func testCredentials(tb testing.TB) *accounts.Credentials {
	tb.Helper()
	creds, err := newTestCredentials()
	require.NoError(tb, err, "newTestCredentials must not error")
	return creds
}

// testExchangeConfig is Coinbase's configuration from testdata/configtest.json, loaded once
var testExchangeConfig = sync.OnceValues(func() ([]byte, error) {
	root, err := testutils.RootPathFromCWD()
	if err != nil {
		return nil, err
	}
	cfg := &config.Config{}
	if err := cfg.LoadConfig(filepath.Join(root, "testdata", "configtest.json"), true); err != nil {
		return nil, err
	}
	exchCfg, err := cfg.GetExchangeConfig("Coinbase")
	if err != nil {
		return nil, err
	}
	return json.Marshal(exchCfg)
})

// newTestExchangeConfig returns a copy of testExchangeConfig for a test to change
func newTestExchangeConfig(t *testing.T) *config.Exchange {
	t.Helper()
	raw, err := testExchangeConfig()
	require.NoError(t, err, "testExchangeConfig must not error")
	exchCfg := new(config.Exchange)
	require.NoError(t, json.Unmarshal(raw, exchCfg), "the test configuration must decode")
	return exchCfg
}

// setupTestExchange sets an exchange up as testexch.Setup does, from its own copy of Coinbase's test configuration
func setupTestExchange(ex *Exchange) error {
	raw, err := testExchangeConfig()
	if err != nil {
		return err
	}
	var exchCfg config.Exchange
	if err := json.Unmarshal(raw, &exchCfg); err != nil {
		return err
	}
	ex.SetDefaults()
	// Tests run exchanges side by side against local servers and mock venues, so each takes rate limit budgets of its own
	// rather than waiting on the ones every instance shares
	ex.rateLimits = newRateLimits()
	request.WithLimiter(ex.rateLimits)(ex.Requester)
	ex.Websocket = sharedtestvalues.NewTestWebsocket()
	// Assigned before Setup so SetupDefaults does not register the exchange in the global accounts store, which never
	// releases it
	ex.Accounts = accounts.MustNewAccounts(ex)
	return ex.Setup(&exchCfg)
}

// setupDerivativesWebsocket gives an exchange a websocket holding only the gateway's connections, so tests connecting
// every connection without subscriptions leave out Advanced Trade's, which Coinbase closes when nothing is subscribed
// within 5 seconds; the manager answers a closed connection by reconnecting every connection
func setupDerivativesWebsocket(ex *Exchange) error {
	raw, err := testExchangeConfig()
	if err != nil {
		return err
	}
	var exchCfg config.Exchange
	if err := json.Unmarshal(raw, &exchCfg); err != nil {
		return err
	}
	ex.Websocket = sharedtestvalues.NewTestWebsocket()
	if err := ex.Websocket.Setup(ex.websocketManagerSetup(&exchCfg)); err != nil {
		return err
	}
	setups, err := ex.websocketConnectionSetups(&exchCfg)
	if err != nil {
		return err
	}
	for _, setup := range setups {
		if setup.MessageFilter != derivativesStreamsConnection && setup.MessageFilter != derivativesPrivateConnection {
			continue
		}
		if err := ex.Websocket.SetupNewConnection(setup); err != nil {
			return err
		}
	}
	return nil
}

// stopWebsocketTestExchange disables an exchange's websocket, so its connection monitor cannot redial a closed mock,
// and shuts it down
func stopWebsocketTestExchange(t *testing.T, ex *Exchange) {
	t.Helper()
	if ex.Websocket.IsEnabled() {
		assert.NoError(t, ex.Websocket.Disable(), "Disable should not error")
	}
	if err := ex.Websocket.Shutdown(); err != nil {
		assert.ErrorIs(t, err, websocket.ErrNotConnected, "Shutdown should only fail when the connection monitor has shut the connection down first")
	}
}

// newTestServerExchange returns an exchange, with placeholder credentials and gateway access token, whose REST
// requests to every API the handler serves, for responses the mock recording cannot express, such as malformed
// payloads and errors
func newTestServerExchange(t *testing.T, handler http.Handler) *Exchange {
	t.Helper()
	ex := new(Exchange)
	require.NoError(t, setupTestExchange(ex), "setupTestExchange must not error")
	require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
	ex.Name = t.Name()
	sharedtestvalues.SetTestCredentials(ex, testCredentials(t))
	ex.SkipAuthCheck = true
	ex.derivativesToken.set(testAPIKey, testDerivativesAccessToken, time.Now().Add(time.Hour))
	// A pager that stops advancing asks forever, so the server refuses requests past what any test sends, failing the
	// test rather than hanging it
	var requests atomic.Int32
	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if requests.Add(1) > testServerRequestLimit {
			assert.Failf(t, "the test server should not be asked forever", "request %s", r.URL)
			http.Error(w, `{"error":"INTERNAL","message":"request limit reached"}`, http.StatusInternalServerError)
			return
		}
		handler.ServeHTTP(w, r)
	}))
	require.NoError(t, ex.SetHTTPClient(server.Client()), "SetHTTPClient must not error")
	for _, ep := range []exchange.URL{exchange.RestSpot, exchange.RestSpotSupplementary, exchange.RestFutures} {
		require.NoErrorf(t, ex.API.Endpoints.SetRunningURL(ep.String(), server.URL), "SetRunningURL must not error for %s", ep)
	}
	return ex
}

// testServerRequestLimit is the most requests a test server answers, well above the 44 the busiest test server receives
const testServerRequestLimit = 100

// awaitRelease holds a test server's response until the test releases it, returning whether it was released; a
// response never released fails the test rather than holding its request until go test's timeout
func awaitRelease(t *testing.T, r *http.Request, release <-chan struct{}) bool {
	t.Helper()
	select {
	case <-release:
		return true
	case <-r.Context().Done():
		return false
	case <-time.After(30 * time.Second):
		assert.Fail(t, "the test should release the response it holds")
		return false
	}
}

// subtestName names a subtest after a string case; t.Run numbers an empty name, so it is named "empty"
func subtestName(s string) string {
	if s == "" {
		return "empty"
	}
	return s
}

// newResponseServerExchange returns an exchange whose REST requests all receive one fixed response body
func newResponseServerExchange(t *testing.T, body string) *Exchange {
	t.Helper()
	return newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, err := w.Write([]byte(body))
		assert.NoError(t, err, "Writing the response should not error")
	}))
}

// newNoResponseServerExchange returns an exchange whose REST requests are answered with no response: a null body, or
// no content for http.StatusNoContent
func newNoResponseServerExchange(t *testing.T, status int) *Exchange {
	t.Helper()
	return newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(status)
		if status != http.StatusNoContent {
			_, err := w.Write([]byte(`null`))
			assert.NoError(t, err, "Writing the response should not error")
		}
	}))
}

// newUnavailableServerExchange returns an exchange whose REST requests all fail without a body Coinbase would send
func newUnavailableServerExchange(t *testing.T) *Exchange {
	t.Helper()
	return newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}))
}

// jwtParts is a JWT's decoded header and claims
type jwtParts struct {
	Header map[string]any
	Claims map[string]any
}

// parseTestJWT verifies a JWT's signature with the placeholder signing key and returns its header and claims
func parseTestJWT(token string) (jwtParts, error) {
	var decoded jwtParts
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return decoded, fmt.Errorf("%w: %d parts", errTestJWT, len(parts))
	}
	for i, dst := range []*map[string]any{&decoded.Header, &decoded.Claims} {
		raw, err := base64.RawURLEncoding.DecodeString(parts[i])
		if err != nil {
			return decoded, err
		}
		if err := json.Unmarshal(raw, dst); err != nil {
			return decoded, err
		}
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return decoded, err
	}
	if len(sig) != 64 {
		return decoded, fmt.Errorf("%w: %d byte signature", errTestJWT, len(sig))
	}
	key, err := testSigningKey()
	if err != nil {
		return decoded, err
	}
	hash := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if !ecdsa.Verify(&key.PublicKey, hash[:], new(big.Int).SetBytes(sig[:32]), new(big.Int).SetBytes(sig[32:])) {
		return decoded, fmt.Errorf("%w: signature does not verify", errTestJWT)
	}
	return decoded, nil
}

var errTestJWT = errors.New("invalid test JWT")

// verifyTestJWT verifies a JWT's signature with the placeholder signing key and returns its header and claims
func verifyTestJWT(t *testing.T, token string) jwtParts {
	t.Helper()
	decoded, err := parseTestJWT(token)
	require.NoError(t, err, "the JWT must verify with the signing key")
	return decoded
}

func TestSetupTestExchange(t *testing.T) {
	t.Parallel()
	exch := func() weak.Pointer[Exchange] {
		ex := new(Exchange)
		require.NoError(t, setupTestExchange(ex), "setupTestExchange must not error")
		require.NotNil(t, ex.Accounts, "setupTestExchange must set the exchange's accounts")
		return weak.Make(ex)
	}()
	assert.Eventually(t, func() bool {
		runtime.GC()
		return exch.Value() == nil
	}, 10*time.Second, 10*time.Millisecond, "setupTestExchange should not keep the exchange reachable once the caller drops it")

	t.Run("gives each exchange rate limit budgets of its own", func(t *testing.T) {
		t.Parallel()
		first, second := new(Exchange), new(Exchange)
		require.NoError(t, setupTestExchange(first), "setupTestExchange must not error")
		require.NoError(t, setupTestExchange(second), "setupTestExchange must not error")
		limits := first.Requester.GetRateLimiterDefinitions()
		require.Len(t, limits, len(rateLimits), "setupTestExchange must install every endpoint limit")
		websocketLimits := first.websocketManagerSetup(nil).RateLimitDefinitions
		for epl, limiter := range limits {
			assert.Truef(t, limiter.SharesBudgetWith(websocketLimits[epl]), "the requester and websocket should share endpoint limit %v", epl)
			assert.Falsef(t, limiter.SharesBudgetWith(rateLimits[epl]), "endpoint limit %v should not draw on the budget every instance shares", epl)
			assert.Falsef(t, limiter.SharesBudgetWith(second.rateLimits[epl]), "endpoint limit %v should not draw on another test exchange's budget", epl)
		}
	})
}

func TestSendHTTPRequest(t *testing.T) {
	t.Parallel()
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method, "SendHTTPRequest should send a GET request")
		assert.Empty(t, r.Header.Get("Authorization"), "SendHTTPRequest should not authenticate")
		switch r.URL.Path {
		case "/api/v3/brokerage/market/products/BTC-USD":
			assert.Equal(t, "a=1", r.URL.RawQuery, "SendHTTPRequest should send the query string")
			_, err := w.Write([]byte(`{"product_id":"BTC-USD"}`))
			assert.NoError(t, err, "Writing the response should not error")
		case "/currencies":
			_, err := w.Write([]byte(`[{"id":"BTC"}]`))
			assert.NoError(t, err, "Writing the response should not error")
		default:
			assert.Failf(t, "unexpected request", "path %s", r.URL.Path)
		}
	}))
	var product struct {
		ProductID string `json:"product_id"`
	}
	require.NoError(t, ex.SendHTTPRequest(t.Context(), exchange.RestSpot, advancedTradePublicEPL, advancedTradePath+"market/products/BTC-USD", map[string][]string{"a": {"1"}}, &product), "SendHTTPRequest must not error")
	assert.Equal(t, "BTC-USD", product.ProductID, "SendHTTPRequest should decode the response")

	// Saved configurations hold the Exchange API's URL with a trailing slash, which must not double the path's
	endpoint, err := ex.API.Endpoints.GetURL(exchange.RestSpotSupplementary)
	require.NoError(t, err, "GetURL must not error")
	require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpotSupplementary.String(), endpoint+"/"), "SetRunningURL must not error")
	var currencies []struct {
		ID string `json:"id"`
	}
	require.NoError(t, ex.SendHTTPRequest(t.Context(), exchange.RestSpotSupplementary, exchangeAPIPublicEPL, "/currencies", nil, &currencies), "SendHTTPRequest must not error with a trailing slash")
	assert.Len(t, currencies, 1, "SendHTTPRequest should decode the response")

	errorServer := func(status int, body string) *Exchange {
		return newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(status)
			_, err := w.Write([]byte(body))
			assert.NoError(t, err, "Writing the response should not error")
		}))
	}
	err = errorServer(http.StatusNotFound, `{"error":"NOT_FOUND","error_details":"Product NOPE-USD not supported","message":"Product NOPE-USD not supported"}`).
		SendHTTPRequest(t.Context(), exchange.RestSpot, advancedTradePublicEPL, advancedTradePath+"market/products/NOPE-USD", nil, &product)
	apiErr, ok := errors.AsType[*APIError](err)
	require.True(t, ok, "SendHTTPRequest must return the error Advanced Trade reports")
	assert.Equal(t, &APIError{ErrorType: "NOT_FOUND", Message: "Product NOPE-USD not supported", ErrorDetails: "Product NOPE-USD not supported"}, apiErr, "SendHTTPRequest should decode the reported error")

	err = errorServer(http.StatusNotFound, `{"errors":[{"id":"not_found","message":"Not found"}]}`).
		SendHTTPRequest(t.Context(), exchange.RestSpot, appEPL, appPath+"currencies/nope", nil, &product)
	appErrs, ok := errors.AsType[AppErrors](err)
	require.True(t, ok, "SendHTTPRequest must return the errors the Coinbase App API reports")
	assert.Equal(t, AppErrors{{ID: "not_found", Message: "Not found"}}, appErrs, "SendHTTPRequest should decode the reported errors")

	err = errorServer(http.StatusNotFound, `{"message":"NotFound"}`).
		SendHTTPRequest(t.Context(), exchange.RestSpotSupplementary, exchangeAPIPublicEPL, "/currencies/NOPE", nil, &product)
	exchangeErr, ok := errors.AsType[*ExchangeAPIError](err)
	require.True(t, ok, "SendHTTPRequest must return the error Coinbase Exchange reports")
	assert.Equal(t, &ExchangeAPIError{Message: "NotFound"}, exchangeErr, "SendHTTPRequest should decode the reported error")

	err = newUnavailableServerExchange(t).SendHTTPRequest(t.Context(), exchange.RestSpot, advancedTradePublicEPL, advancedTradePath+"time", nil, &product)
	assert.ErrorIs(t, err, request.ErrBadStatus, "SendHTTPRequest should return a request failure without a reported error")

	ex = new(Exchange)
	ex.SetDefaults()
	ex.API.Endpoints = ex.NewEndpoints()
	err = ex.SendHTTPRequest(t.Context(), exchange.RestSpot, advancedTradePublicEPL, advancedTradePath+"time", nil, &product)
	assert.ErrorIs(t, err, exchange.ErrEndpointPathNotFound, "SendHTTPRequest should error without an endpoint")

	t.Run("returns no response for a null body or no content", func(t *testing.T) {
		t.Parallel()
		for _, status := range []int{http.StatusOK, http.StatusNoContent} {
			var resp *ProductResponse
			err := newNoResponseServerExchange(t, status).SendHTTPRequest(t.Context(), exchange.RestSpot, advancedTradePublicEPL, advancedTradePath+"market/products/BTC-USD", nil, &resp)
			assert.ErrorIsf(t, err, common.ErrNoResponse, "SendHTTPRequest should return no response for status %d", status)
		}
	})
}

func TestSendAuthenticatedHTTPRequest(t *testing.T) {
	t.Parallel()
	var host string
	ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
		if !assert.True(t, ok, "SendAuthenticatedHTTPRequest should send a bearer JWT") {
			return
		}
		jwt := verifyTestJWT(t, auth)
		assert.Equal(t, r.Method+" "+host+r.URL.Path, jwt.Claims["uri"], "SendAuthenticatedHTTPRequest should sign the JWT for the request's method, host and path")
		assert.Equal(t, apiVersion, r.Header.Get("CB-VERSION"), "SendAuthenticatedHTTPRequest should ask for the API version")
		switch r.Method {
		case http.MethodGet:
			assert.Equal(t, "/api/v3/brokerage/accounts", r.URL.Path, "SendAuthenticatedHTTPRequest should request the path")
			assert.Equal(t, "limit=1", r.URL.RawQuery, "SendAuthenticatedHTTPRequest should send the query string")
			assert.Empty(t, r.Header.Get("Content-Type"), "SendAuthenticatedHTTPRequest should not send a content type without a body")
		case http.MethodPost:
			assert.Equal(t, "application/json", r.Header.Get("Content-Type"), "SendAuthenticatedHTTPRequest should send a body as JSON")
			body, err := io.ReadAll(r.Body)
			if assert.NoError(t, err, "Reading the request body should not error") {
				assert.JSONEq(t, `{"name":"x"}`, string(body), "SendAuthenticatedHTTPRequest should send the body")
			}
		}
		_, err := w.Write([]byte(`{"has_next":false}`))
		assert.NoError(t, err, "Writing the response should not error")
	}))
	endpoint, err := ex.API.Endpoints.GetURL(exchange.RestSpot)
	require.NoError(t, err, "GetURL must not error")
	host, err = endpointHost(endpoint)
	require.NoError(t, err, "endpointHost must not error")
	var result struct {
		HasNext bool `json:"has_next"`
	}
	require.NoError(t, ex.SendAuthenticatedHTTPRequest(t.Context(), advancedTradePrivateEPL, http.MethodGet, advancedTradePath+"accounts", map[string][]string{"limit": {"1"}}, nil, &result), "SendAuthenticatedHTTPRequest must not error")
	require.NoError(t, ex.SendAuthenticatedHTTPRequest(t.Context(), advancedTradePrivateEPL, http.MethodPost, advancedTradePath+"portfolios", nil, map[string]string{"name": "x"}, &result), "SendAuthenticatedHTTPRequest must not error with a body")
	assert.Error(t, ex.SendAuthenticatedHTTPRequest(t.Context(), advancedTradePrivateEPL, http.MethodPost, advancedTradePath+"portfolios", nil, make(chan int), &result), "SendAuthenticatedHTTPRequest should error for a body that cannot be marshalled")

	err = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusUnauthorized)
		_, err := w.Write([]byte(`{"errors":[{"id":"authentication_error","message":"invalid signature"}]}`))
		assert.NoError(t, err, "Writing the response should not error")
	})).SendAuthenticatedHTTPRequest(t.Context(), appEPL, http.MethodGet, appPath+"accounts", nil, nil, &result)
	assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "SendAuthenticatedHTTPRequest should mark a failed authenticated request")
	_, ok := errors.AsType[AppErrors](err)
	assert.True(t, ok, "SendAuthenticatedHTTPRequest should return the errors the Coinbase App API reports")

	t.Run("returns no response for a null body or no content", func(t *testing.T) {
		t.Parallel()
		for _, status := range []int{http.StatusOK, http.StatusNoContent} {
			var resp *CancelOrdersResponse
			err := newNoResponseServerExchange(t, status).SendAuthenticatedHTTPRequest(t.Context(), advancedTradePrivateEPL, http.MethodPost, advancedTradePath+"orders/batch_cancel", nil, &CancelOrdersWireRequest{OrderIDs: []string{"a"}}, &resp)
			assert.ErrorIsf(t, err, common.ErrNoResponse, "SendAuthenticatedHTTPRequest should return no response for status %d", status)
		}
	})

	t.Run("returns a failure the response reports with the response", func(t *testing.T) {
		t.Parallel()
		var resp *CancelOrdersResponse
		err := newResponseServerExchange(t, `{"results":[{"success":false,"failure_reason":"UNKNOWN_CANCEL_ORDER","order_id":"a"}]}`).
			SendAuthenticatedHTTPRequest(t.Context(), advancedTradePrivateEPL, http.MethodPost, advancedTradePath+"orders/batch_cancel", nil, &CancelOrdersWireRequest{OrderIDs: []string{"a"}}, &resp)
		assert.ErrorIs(t, err, order.ErrOrderNotFound, "SendAuthenticatedHTTPRequest should return the failure the response reports")
		assert.Equal(t, &CancelOrdersResponse{Results: []CancelOrderResult{{FailureReason: CancelFailureReasonUnknownOrder, OrderID: "a"}}}, resp, "SendAuthenticatedHTTPRequest should decode the response reporting the failure")
	})

	t.Run("sends only a non-nil body, as JSON", func(t *testing.T) {
		t.Parallel()
		for name, tc := range map[string]struct {
			method string
			body   any
			want   [2]string
		}{
			"nil body":          {method: http.MethodPost, body: nil, want: [2]string{"", ""}},
			"typed nil body":    {method: http.MethodPost, body: (*PortfolioNameWireRequest)(nil), want: [2]string{"application/json", "null"}},
			"empty object body": {method: http.MethodPost, body: map[string]any{}, want: [2]string{"application/json", "{}"}},
			"body with PUT":     {method: http.MethodPut, body: &PortfolioNameWireRequest{Name: "x"}, want: [2]string{"application/json", `{"name":"x"}`}},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				sent := make(chan [2]string, 1)
				err := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					body, err := io.ReadAll(r.Body)
					assert.NoError(t, err, "Reading the request body should not error")
					select {
					case sent <- [2]string{r.Header.Get("Content-Type"), string(body)}:
					default:
						assert.Fail(t, "SendAuthenticatedHTTPRequest should send one request")
					}
					_, err = w.Write([]byte(`{}`))
					assert.NoError(t, err, "Writing the response should not error")
				})).SendAuthenticatedHTTPRequest(t.Context(), advancedTradePrivateEPL, tc.method, advancedTradePath+"portfolios", nil, tc.body, nil)
				require.NoError(t, err, "SendAuthenticatedHTTPRequest must not error")
				require.Len(t, sent, 1, "SendAuthenticatedHTTPRequest must send the request")
				assert.Equal(t, tc.want, <-sent, "SendAuthenticatedHTTPRequest should send only a non-nil body, as JSON")
			})
		}
	})

	t.Run("sends the body again when the request is retried", func(t *testing.T) {
		t.Parallel()
		sent := make(chan string, 2)
		var requests atomic.Int32
		err := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			assert.NoError(t, err, "Reading the request body should not error")
			select {
			case sent <- string(body):
			default:
				assert.Fail(t, "SendAuthenticatedHTTPRequest should send the request twice")
			}
			if requests.Add(1) == 1 {
				w.WriteHeader(http.StatusTooManyRequests)
				return
			}
			_, err = w.Write([]byte(`{}`))
			assert.NoError(t, err, "Writing the response should not error")
		})).SendAuthenticatedHTTPRequest(t.Context(), advancedTradePrivateEPL, http.MethodPost, advancedTradePath+"portfolios", nil, &PortfolioNameWireRequest{Name: "x"}, nil)
		require.NoError(t, err, "SendAuthenticatedHTTPRequest must not error once its retry succeeds")
		require.Len(t, sent, 2, "SendAuthenticatedHTTPRequest must retry the request")
		assert.JSONEq(t, `{"name":"x"}`, <-sent, "SendAuthenticatedHTTPRequest should send the body")
		assert.JSONEq(t, `{"name":"x"}`, <-sent, "SendAuthenticatedHTTPRequest should send the body again when the request is retried")
	})
}

func TestDecodeResponse(t *testing.T) {
	t.Parallel()
	var result map[string]any
	require.NoError(t, decodeResponse(json.RawMessage(`{"a":1}`), nil, advancedTradeError, &result), "decodeResponse must not error for a successful response")
	assert.Equal(t, map[string]any{"a": float64(1)}, result, "decodeResponse should decode a successful response")
	assert.NoError(t, decodeResponse(json.RawMessage(``), nil, advancedTradeError, &result), "decodeResponse should not error for an empty successful response")
	assert.NoError(t, decodeResponse(json.RawMessage(`{"a":1}`), nil, advancedTradeError, nil), "decodeResponse should not error without a result")
	// A successful response is never read as an error, even with an error member
	assert.NoError(t, decodeResponse(json.RawMessage(`{"error":"NOT_FOUND"}`), nil, advancedTradeError, &result), "decodeResponse should not read a successful response as an error")
	assert.ErrorIs(t, decodeResponse(json.RawMessage(`Unauthorized`), request.ErrBadStatus, advancedTradeError, &result), request.ErrBadStatus, "decodeResponse should return the request error for a body reporting none")
	assert.Error(t, decodeResponse(json.RawMessage(`{`), nil, advancedTradeError, &result), "decodeResponse should error for an undecodable response")

	t.Run("returns no response for a body leaving the response nil", func(t *testing.T) {
		t.Parallel()
		for _, body := range []string{``, ` `, `null`} {
			var resp *CancelOrdersResponse
			assert.ErrorIsf(t, decodeResponse(json.RawMessage(body), nil, advancedTradeError, &resp), common.ErrNoResponse, "decodeResponse should return no response for the body %q", body)
		}
	})

	t.Run("returns a failure the response reports with the response", func(t *testing.T) {
		t.Parallel()
		var resp *CancelOrdersResponse
		err := decodeResponse(json.RawMessage(`{"results":[{"success":false,"failure_reason":"ORDER_IS_FULLY_FILLED","order_id":"a"}]}`), nil, advancedTradeError, &resp)
		assert.ErrorIs(t, err, errCancelOrderFailed, "decodeResponse should return the failure the response reports")
		assert.Equal(t, &CancelOrdersResponse{Results: []CancelOrderResult{{FailureReason: "ORDER_IS_FULLY_FILLED", OrderID: "a"}}}, resp, "decodeResponse should decode the response reporting the failure")
	})

	t.Run("leaves a response that does not decode unset", func(t *testing.T) {
		t.Parallel()
		var resp *CancelOrdersResponse
		require.Error(t, decodeResponse(json.RawMessage(`{"results":[{"order_id":"a","success":"yes"}]}`), nil, advancedTradeError, &resp), "decodeResponse must error for a response that does not decode")
		assert.Nil(t, resp, "decodeResponse should leave a response that does not decode unset")
		var list []CancelOrderResult
		require.Error(t, decodeResponse(json.RawMessage(`[{"order_id":"a"},{"order_id":"b","success":"yes"}]`), nil, advancedTradeError, &list), "decodeResponse must error for a list that does not decode")
		assert.Nil(t, list, "decodeResponse should leave a list that does not decode unset")
		assert.Error(t, decodeResponse(json.RawMessage(`{"a":1}`), nil, advancedTradeError, map[string]any{}), "decodeResponse should error for a result it cannot decode into")
		for name, tc := range map[string]struct {
			body   string
			result any
		}{
			"map":             {body: `{"a":1,"b":"x"}`, result: new(map[string]int)},
			"value":           {body: `{"results":[{"order_id":"a"},{"order_id":"b","success":"yes"}]}`, result: new(CancelOrdersResponse)},
			"reused response": {body: `{"results":[{"order_id":"a","success":"yes"}]}`, result: new(&CancelOrdersResponse{Results: []CancelOrderResult{{OrderID: "b"}}})},
			"invalid time":    {body: `{"iso":"not a time"}`, result: new(*ServerTimeResponse)},
			"number":          {body: `42`, result: new(*Portfolio)},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				decodeErr := json.Unmarshal([]byte(tc.body), reflect.New(reflect.TypeOf(tc.result).Elem()).Interface())
				require.Error(t, decodeErr, "Decoding the body must error")
				err := decodeResponse(json.RawMessage(tc.body), nil, advancedTradeError, tc.result)
				require.Error(t, err, "decodeResponse must error for a body that does not decode")
				assert.NotErrorIs(t, err, common.ErrNoResponse, "decodeResponse should not return no response for a body that does not decode")
				assert.EqualError(t, err, decodeErr.Error(), "decodeResponse should return the decoding error")
				assert.Zero(t, reflect.ValueOf(tc.result).Elem().Interface(), "decodeResponse should zero what the result points to when the body does not decode")
			})
		}
	})

	t.Run("errors for a typed nil result", func(t *testing.T) {
		t.Parallel()
		for name, tc := range map[string]struct {
			typedNil any
			body     string
		}{
			"response":  {typedNil: (*CancelOrdersResponse)(nil), body: `{"results":[]}`},
			"portfolio": {typedNil: (*Portfolio)(nil), body: `{"name":"x"}`},
			"list":      {typedNil: (*[]CancelOrderResult)(nil), body: `[{"order_id":"a"}]`},
			"map":       {typedNil: (*map[string]any)(nil), body: `{"a":1}`},
		} {
			for bodyName, body := range map[string]string{"body": tc.body, "null body": `null`} {
				t.Run(name+" and "+bodyName, func(t *testing.T) {
					t.Parallel()
					decodeErr := json.Unmarshal([]byte(body), tc.typedNil)
					require.Error(t, decodeErr, "Decoding into a typed nil result must error")
					err := decodeResponse(json.RawMessage(body), nil, advancedTradeError, tc.typedNil)
					assert.NotErrorIs(t, err, common.ErrNoResponse, "decodeResponse should not return no response for a body and a typed nil result")
					assert.EqualError(t, err, decodeErr.Error(), "decodeResponse should return the decoding error for a body and a typed nil result")
				})
			}
		}
		for name, body := range map[string]json.RawMessage{"nil body": nil, "empty body": {}, "whitespace body": json.RawMessage(" \t\r\n")} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				assert.ErrorIs(t, decodeResponse(body, nil, advancedTradeError, (*CancelOrdersResponse)(nil)), common.ErrNoResponse, "decodeResponse should return no response for a blank body and a typed nil result")
			})
		}
		for name, tc := range map[string]struct {
			nilValue any
			body     string
		}{
			"map value":  {nilValue: map[string]any(nil), body: `{"a":1}`},
			"list value": {nilValue: []CancelOrderResult(nil), body: `[{"order_id":"a"}]`},
		} {
			for bodyName, body := range map[string]string{"body": tc.body, "null body": `null`} {
				t.Run(name+" and "+bodyName, func(t *testing.T) {
					t.Parallel()
					assert.Error(t, decodeResponse(json.RawMessage(body), nil, advancedTradeError, tc.nilValue), "decodeResponse should error for a nil map or list passed by value, which it cannot decode into")
				})
			}
		}
	})

	t.Run("never checks a successful body for an error", func(t *testing.T) {
		t.Parallel()
		for name, tc := range map[string]struct {
			body   string
			result any
		}{
			"text and no result":          {body: `OK`},
			"error member and no result":  {body: `{"error":"NOT_FOUND","message":"not found"}`},
			"error member and a response": {body: `{"error":"NOT_FOUND","message":"not found"}`, result: new(*Portfolio)},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				var checked int
				err := decodeResponse(json.RawMessage(tc.body), nil, func(body []byte) error {
					checked++
					return advancedTradeError(body)
				}, tc.result)
				assert.NoError(t, err, "decodeResponse should not error for a successful body")
				assert.Zero(t, checked, "decodeResponse should not check a successful body for an error")
			})
		}
	})

	t.Run("returns a failed request's error or the one its body reports whatever the result", func(t *testing.T) {
		t.Parallel()
		requestError := func(authenticated bool) error {
			err := fmt.Errorf("%w: 403", request.ErrBadStatus)
			if authenticated {
				return common.AppendError(err, request.ErrAuthRequestFailed)
			}
			return err
		}
		for name, newResult := range map[string]func() any{
			"no result":        func() any { return nil },
			"typed nil result": func() any { return (*CancelOrdersResponse)(nil) },
			"unset result":     func() any { return new(*CancelOrdersResponse) },
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				for kind, authenticated := range map[string]bool{"refusal": false, "authenticated refusal": true} {
					t.Run(kind, func(t *testing.T) {
						t.Parallel()
						err := decodeResponse(json.RawMessage(`{"error":"PERMISSION_DENIED","message":"refused","details":[{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "reason": "REFUSED"}]}`), requestError(authenticated), advancedTradeError, newResult())
						apiErr, ok := errors.AsType[*APIError](err)
						require.True(t, ok, "decodeResponse must return the error a failed request's body reports")
						assert.Equal(t, &APIError{ErrorType: "PERMISSION_DENIED", Message: "refused", Details: []json.RawMessage{json.RawMessage(`{"@type": "type.googleapis.com/google.rpc.ErrorInfo", "reason": "REFUSED"}`)}}, apiErr, "decodeResponse should return the error the body reports as it is")
						assert.NotErrorIs(t, err, request.ErrBadStatus, "decodeResponse should return the body's error in place of the request's")
						assert.Equal(t, authenticated, errors.Is(err, request.ErrAuthRequestFailed), "decodeResponse should mark only a failed authenticated request")
					})
				}
				for kind, body := range map[string]string{"empty body": ``, "whitespace body": ` `, "null body": `null`, "empty object": `{}`, "text body": `Unauthorized`} {
					for requestKind, authenticated := range map[string]bool{"request": false, "authenticated request": true} {
						t.Run(requestKind+" and "+kind, func(t *testing.T) {
							t.Parallel()
							requestErr := requestError(authenticated)
							assert.Same(t, requestErr, decodeResponse(json.RawMessage(body), requestErr, advancedTradeError, newResult()), "decodeResponse should return the request's own error as it is for a body reporting none")
						})
					}
				}
			})
		}
	})

	t.Run("returns every error a failed request's body reports", func(t *testing.T) {
		t.Parallel()
		err := decodeResponse(json.RawMessage(`{"errors":[{"id":"validation_error","message":"bad amount"},{"id":"validation_error","message":"bad currency"}]}`), fmt.Errorf("%w: 400", request.ErrBadStatus), appError, nil)
		appErrs, ok := errors.AsType[AppErrors](err)
		require.True(t, ok, "decodeResponse must return the errors a failed request's body reports")
		assert.Equal(t, AppErrors{{ID: "validation_error", Message: "bad amount"}, {ID: "validation_error", Message: "bad currency"}}, appErrs, "decodeResponse should return every error the body reports")
	})

	t.Run("returns a typed nil request error", func(t *testing.T) {
		t.Parallel()
		var requestErr *APIError
		var resp *CancelOrdersResponse
		err := decodeResponse(json.RawMessage(`{"results":[]}`), requestErr, advancedTradeError, &resp)
		assert.Equal(t, error(requestErr), err, "decodeResponse should return a typed nil request error")
		assert.Nil(t, resp, "decodeResponse should not decode the body of a request that failed")
	})

	t.Run("decodes an empty object or list into an empty response", func(t *testing.T) {
		t.Parallel()
		t.Run("object", func(t *testing.T) {
			t.Parallel()
			var resp *Portfolio
			require.NoError(t, decodeResponse(json.RawMessage(`{}`), nil, advancedTradeError, &resp), "decodeResponse must not error for an empty object")
			assert.Equal(t, &Portfolio{}, resp, "decodeResponse should decode an empty object into an empty response")
		})
		t.Run("list", func(t *testing.T) {
			t.Parallel()
			var list []CancelOrderResult
			require.NoError(t, decodeResponse(json.RawMessage(`[]`), nil, advancedTradeError, &list), "decodeResponse must not error for an empty list")
			assert.Equal(t, []CancelOrderResult{}, list, "decodeResponse should decode an empty list into an empty, non-nil list")
		})
		t.Run("object reporting a failure", func(t *testing.T) {
			t.Parallel()
			var resp *CreateOrderResponse
			assert.ErrorIs(t, decodeResponse(json.RawMessage(`{}`), nil, advancedTradeError, &resp), errOrderNotCreated, "decodeResponse should return the failure an empty response reports")
			assert.Equal(t, &CreateOrderResponse{}, resp, "decodeResponse should decode an empty object into an empty response reporting a failure")
		})
	})

	t.Run("leaves a list or a value answered with nothing unset", func(t *testing.T) {
		t.Parallel()
		for name, body := range map[string]string{"empty body": ``, "null body": `null`} {
			t.Run("list and "+name, func(t *testing.T) {
				t.Parallel()
				var list []CancelOrderResult
				require.NoError(t, decodeResponse(json.RawMessage(body), nil, advancedTradeError, &list), "decodeResponse must not error for a list answered with nothing")
				assert.Nil(t, list, "decodeResponse should leave a list answered with nothing nil")
			})
			t.Run("portfolio and "+name, func(t *testing.T) {
				t.Parallel()
				var value Portfolio
				require.NoError(t, decodeResponse(json.RawMessage(body), nil, advancedTradeError, &value), "decodeResponse must not error for a portfolio answered with nothing")
				assert.Zero(t, value, "decodeResponse should leave a portfolio answered with nothing zero")
			})
			t.Run("order response and "+name, func(t *testing.T) {
				t.Parallel()
				var value CreateOrderResponse
				assert.ErrorIs(t, decodeResponse(json.RawMessage(body), nil, advancedTradeError, &value), errOrderNotCreated, "decodeResponse should return the failure an order response answered with nothing reports")
				assert.Zero(t, value, "decodeResponse should leave an order response answered with nothing zero")
			})
		}
	})
}

func TestResultError(t *testing.T) {
	t.Parallel()
	failed := &CancelOrdersResponse{Results: []CancelOrderResult{{FailureReason: CancelFailureReasonUnknownOrder, OrderID: "a"}}}
	submitted := &CancelOrdersResponse{Results: []CancelOrderResult{{Success: true, OrderID: "a"}}}
	var unset *CancelOrdersResponse
	var unsetValue *float64
	var unsetList []CancelOrderResult
	for _, tc := range []struct {
		name   string
		result any
		err    error
	}{
		{name: "no result wanted"},
		{name: "a response left nil", result: &unset, err: common.ErrNoResponse},
		{name: "a response pointer left nil", result: unset, err: common.ErrNoResponse},
		{name: "a response left nil beneath another pointer", result: new(&unset), err: common.ErrNoResponse},
		{name: "a value left nil", result: &unsetValue, err: common.ErrNoResponse},
		{name: "a response reporting a failure", result: &failed, err: order.ErrOrderNotFound},
		{name: "a response reporting a failure through its own pointer", result: failed, err: order.ErrOrderNotFound},
		{name: "a response reporting none", result: &submitted},
		{name: "a value", result: new(float64)},
		{name: "a list left nil", result: &unsetList},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.err == nil {
				assert.NoError(t, resultError(tc.result), "resultError should find nothing to report")
				return
			}
			assert.ErrorIs(t, resultError(tc.result), tc.err, "resultError should return the expected error")
		})
	}
}

func TestZeroResult(t *testing.T) {
	t.Parallel()
	var unset *DerivativesOrderResponse
	for _, tc := range []struct {
		name   string
		result any
	}{
		{"no result", nil},
		{"a nil pointer", unset},
		{"a response passed by value", DerivativesOrderResponse{OrderID: "partial"}},
	} {
		t.Run("leaves alone "+tc.name, func(t *testing.T) {
			t.Parallel()
			assert.NotPanics(t, func() { zeroResult(tc.result) }, "zeroResult should leave alone a result it cannot zero")
		})
	}
	t.Run("zeroes what a result points to", func(t *testing.T) {
		t.Parallel()
		resp := &DerivativesOrderResponse{OrderID: "partial"}
		zeroResult(&resp)
		assert.Nil(t, resp, "zeroResult should zero a response pointer")
		value := DerivativesCancelAllResponse{CancelledCount: 4}
		zeroResult(&value)
		assert.Zero(t, value, "zeroResult should zero a response value")
		list := []DerivativesOrderResponse{{OrderID: "partial"}}
		zeroResult(&list)
		assert.Nil(t, list, "zeroResult should zero a list")
	})
}

func TestAPIErrorError(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		err *APIError
		exp string
	}{
		"details matching the message":          {&APIError{ErrorType: "NOT_FOUND", Code: 5, Message: "Product NOPE-USD not supported", ErrorDetails: "Product NOPE-USD not supported"}, "NOT_FOUND (5): Product NOPE-USD not supported"},
		"details that differ from the message":  {&APIError{ErrorType: "INVALID_ARGUMENT", Message: "bad", ErrorDetails: "limit"}, "INVALID_ARGUMENT: bad: limit"},
		"details without a message":             {&APIError{ErrorType: "INVALID_ARGUMENT", ErrorDetails: "limit"}, "INVALID_ARGUMENT: limit"},
		"a message without details":             {&APIError{ErrorType: "NOT_FOUND", Message: "missing"}, "NOT_FOUND: missing"},
		"a code without a message":              {&APIError{ErrorType: "UNAUTHENTICATED", Code: 16}, "UNAUTHENTICATED (16)"},
		"a type alone":                          {&APIError{ErrorType: "unknown"}, "unknown"},
		"no type":                               {&APIError{Code: 5, Message: "missing", ErrorDetails: "no such order"}, "(5): missing: no such order"},
		"a code alone":                          {&APIError{Code: 5}, "(5)"},
		"a message alone":                       {&APIError{Message: "missing"}, "missing"},
		"details alone":                         {&APIError{ErrorDetails: "limit"}, "limit"},
		"a type and message holding separators": {&APIError{ErrorType: " :TYPE", Message: ": missing: "}, " :TYPE: : missing: "},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, tc.err.Error(), "APIError should name those it has of its type, code, message and details as they are, without repeating the message")
		})
	}
}

func TestAppErrorsError(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		errs AppErrors
		exp  string
	}{
		"one error":                {AppErrors{{ID: "not_found", Message: "missing"}}, "not_found: missing"},
		"two errors":               {AppErrors{{ID: "validation_error", Message: "a"}, {ID: "param_required", Message: "b"}}, "validation_error: a; param_required: b"},
		"two errors sharing an ID": {AppErrors{{ID: "validation_error", Message: "bad amount"}, {ID: "validation_error", Message: "bad currency"}}, "validation_error: bad amount; validation_error: bad currency"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, tc.errs.Error(), "AppErrors should join each error, its ID before its message")
		})
	}
}

func TestExchangeAPIErrorError(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "NotFound", (&ExchangeAPIError{Message: "NotFound"}).Error(), "ExchangeAPIError should return its message")
}

func TestDecodesAs(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		body string
		ok   bool
		exp  ExchangeAPIError
	}{
		"a JSON body":              {`{"message":"NotFound"}`, true, ExchangeAPIError{Message: "NotFound"}},
		"a field it does not know": {`{"message":"NotFound","reason":"gone"}`, true, ExchangeAPIError{Message: "NotFound"}},
		"a plain text body":        {"Unauthorized", false, ExchangeAPIError{}},
		"a body of another shape":  {`["NotFound"]`, false, ExchangeAPIError{}},
		"no body":                  {"", false, ExchangeAPIError{}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var got ExchangeAPIError
			assert.Equal(t, tc.ok, decodesAs([]byte(tc.body), &got), "decodesAs should report whether the body decodes")
			assert.Equal(t, tc.exp, got, "decodesAs should decode the body into the value it is given")
		})
	}
	t.Run("a body without a message", func(t *testing.T) {
		t.Parallel()
		var got APIError
		assert.True(t, decodesAs([]byte(`{"error":"unknown"}`), &got), "decodesAs should accept a body without a message")
		assert.Equal(t, APIError{ErrorType: "unknown"}, got, "decodesAs should decode the body into the value it is given")
	})
	t.Run("two JSON bodies", func(t *testing.T) {
		t.Parallel()
		assert.False(t, decodesAs([]byte(`{"message":"NotFound"} {}`), new(ExchangeAPIError)), "decodesAs should refuse a body with more after its value")
	})
}

func TestAdvancedTradeError(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		body string
		exp  *APIError
	}{
		"an error": {
			`{"error":"NOT_FOUND","code":5,"message":"not found","error_details":"no such order","details":[{"reason":"unknown_order"}]}`,
			&APIError{ErrorType: "NOT_FOUND", Code: 5, Message: "not found", ErrorDetails: "no such order", Details: []json.RawMessage{[]byte(`{"reason":"unknown_order"}`)}},
		},
		"details matching the message": {
			`{"error":"NOT_FOUND","message":"missing","error_details":"missing"}`,
			&APIError{ErrorType: "NOT_FOUND", Message: "missing", ErrorDetails: "missing"},
		},
		"a type alone":           {`{"error":"unknown"}`, &APIError{ErrorType: "unknown"}},
		"a message alone":        {`{"message":"not found"}`, &APIError{Message: "not found"}},
		"neither":                {`{"code":5,"error_details":"no such order"}`, nil},
		"a null body":            {`null`, nil},
		"a plain text body":      {"Unauthorized", nil},
		"another API's errors":   {`{"errors":[{"id":"not_found","message":"Not found"}]}`, nil},
		"a type that is no text": {`{"error":5,"message":"not found"}`, nil},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			err := advancedTradeError([]byte(tc.body))
			if tc.exp == nil {
				assert.NoError(t, err, "advancedTradeError should return nil for a body holding no Advanced Trade error")
				return
			}
			assert.Equal(t, tc.exp, err, "advancedTradeError should return the error the body reports")
		})
	}
}

func TestExchangeAPIError(t *testing.T) {
	t.Parallel()
	t.Run("an error", func(t *testing.T) {
		t.Parallel()
		assert.Equal(t, &ExchangeAPIError{Message: "NotFound"}, exchangeAPIError([]byte(`{"message":"NotFound"}`)), "exchangeAPIError should return the error the body reports")
	})
	for name, body := range map[string]string{
		"no message":        `{"id":"BTC"}`,
		"a null body":       `null`,
		"a list":            `[{"id":"BTC"}]`,
		"a plain text body": "Unauthorized",
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.NoError(t, exchangeAPIError([]byte(body)), "exchangeAPIError should return nil for a body holding no Exchange API error")
		})
	}
}

func TestErrorParserForPath(t *testing.T) {
	t.Parallel()
	const body = `{"errors":[{"id":"not_found","message":"Not found"}],"message":"fallback"}`
	for path, exp := range map[string]error{
		appPath + "accounts":                     AppErrors{{ID: "not_found", Message: "Not found"}},
		appPath + "accounts/a/addresses":         AppErrors{{ID: "not_found", Message: "Not found"}},
		appPath + "user":                         AppErrors{{ID: "not_found", Message: "Not found"}},
		advancedTradePath + "accounts":           &APIError{Message: "fallback"},
		advancedTradePath + "accounts" + appPath: &APIError{Message: "fallback"},
		"/accounts":                              &APIError{Message: "fallback"},
	} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, exp, errorParserForPath(path)([]byte(body)), "errorParserForPath should return the App API's parser for a path starting with the App API's, and Advanced Trade's for any other")
		})
	}
}

func TestEndpointURL(t *testing.T) {
	t.Parallel()
	newExchange := func(t *testing.T) *Exchange {
		t.Helper()
		ex := new(Exchange)
		ex.SetDefaults()
		t.Cleanup(func() {
			assert.NoError(t, ex.Shutdown(), "Shutdown should not error")
		})
		ex.API.Endpoints = ex.NewEndpoints()
		return ex
	}
	t.Run("without an endpoint", func(t *testing.T) {
		t.Parallel()
		got, err := newExchange(t).endpointURL(exchange.RestSpot)
		require.ErrorIs(t, err, exchange.ErrEndpointPathNotFound, "endpointURL must error without an endpoint")
		assert.ErrorContains(t, err, exchange.RestSpot.String(), "endpointURL should name the endpoint it lacks")
		assert.Empty(t, got, "endpointURL should return no URL with an error")
	})
	for endpoint, exp := range map[string]string{
		"https://api.exchange.coinbase.com/":  "https://api.exchange.coinbase.com",
		"https://api.exchange.coinbase.com":   "https://api.exchange.coinbase.com",
		"https://proxy.example.com/coinbase/": "https://proxy.example.com/coinbase",
	} {
		t.Run(endpoint, func(t *testing.T) {
			t.Parallel()
			ex := newExchange(t)
			require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), endpoint), "SetRunningURL must not error")
			require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestFutures.String(), derivativesAPIURL), "SetRunningURL must not error")
			got, err := ex.endpointURL(exchange.RestSpot)
			require.NoError(t, err, "endpointURL must not error")
			assert.Equal(t, exp, got, "endpointURL should return the endpoint's URL without a trailing slash")
			got, err = ex.endpointURL(exchange.RestFutures)
			require.NoError(t, err, "endpointURL must not error for another endpoint")
			assert.Equal(t, derivativesAPIURL, got, "endpointURL should return the URL of the endpoint it is given")
		})
	}
}

func TestEndpointHost(t *testing.T) {
	t.Parallel()
	host, err := endpointHost("https://api.coinbase.com")
	require.NoError(t, err, "endpointHost must not error")
	assert.Equal(t, "api.coinbase.com", host, "endpointHost should return the host")
	host, err = endpointHost("http://127.0.0.1:8080/prefix")
	require.NoError(t, err, "endpointHost must not error")
	assert.Equal(t, "127.0.0.1:8080/prefix", host, "endpointHost should keep a path prefix")
	_, err = endpointHost("api.coinbase.com")
	assert.ErrorIs(t, err, errEndpointPathInvalid, "endpointHost should error for an endpoint without a scheme")
}

func TestGetJWT(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, setupTestExchange(ex), "setupTestExchange must not error")
	sharedtestvalues.SetTestCredentials(ex, testCredentials(t))
	before := time.Now().Truncate(time.Second)
	token, expires, err := ex.GetJWT(t.Context(), "GET api.coinbase.com/api/v3/brokerage/accounts")
	require.NoError(t, err, "GetJWT must not error")
	jwt := verifyTestJWT(t, token)
	assert.Equal(t, testAPIKey, jwt.Header["kid"], "GetJWT should name the key")
	assert.Equal(t, "JWT", jwt.Header["typ"], "GetJWT should set the type")
	assert.Equal(t, "ES256", jwt.Header["alg"], "GetJWT should sign an ECDSA key with ES256")
	assert.Len(t, jwt.Header["nonce"], 16, "GetJWT should send a 16 character nonce")
	assert.Equal(t, "cdp", jwt.Claims["iss"], "GetJWT should set the issuer")
	assert.Equal(t, testAPIKey, jwt.Claims["sub"], "GetJWT should set the subject to the key")
	assert.Equal(t, "GET api.coinbase.com/api/v3/brokerage/accounts", jwt.Claims["uri"], "GetJWT should bind the JWT to the URI")
	nbf, ok := jwt.Claims["nbf"].(float64)
	require.True(t, ok, "nbf must be a number")
	exp, ok := jwt.Claims["exp"].(float64)
	require.True(t, ok, "exp must be a number")
	assert.Equal(t, jwtLifetime.Seconds(), exp-nbf, "GetJWT should expire the JWT two minutes after it starts")
	assert.WithinRange(t, time.Unix(int64(nbf), 0), before, time.Now(), "GetJWT should start the JWT now")
	assert.Equal(t, int64(exp), expires.Unix(), "GetJWT should return the JWT's expiry")

	token, _, err = ex.GetJWT(t.Context(), "")
	require.NoError(t, err, "GetJWT must not error without a URI")
	assert.NotContains(t, verifyTestJWT(t, token).Claims, "uri", "GetJWT should leave the URI out of a websocket JWT")

	ex.SetCredentials(&accounts.Credentials{Key: testAPIKey, Secret: "not a key"})
	_, _, err = ex.GetJWT(t.Context(), "")
	assert.ErrorIs(t, err, errDecodingPrivateKey, "GetJWT should error for a secret that is not a key")
}

func TestParseSigningKey(t *testing.T) {
	t.Parallel()
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err, "GenerateKey must not error")
	sec1, err := x509.MarshalECPrivateKey(ecKey)
	require.NoError(t, err, "MarshalECPrivateKey must not error")
	ecPKCS8, err := x509.MarshalPKCS8PrivateKey(ecKey)
	require.NoError(t, err, "MarshalPKCS8PrivateKey must not error")
	_, edKey, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err, "GenerateKey must not error")
	edPKCS8, err := x509.MarshalPKCS8PrivateKey(edKey)
	require.NoError(t, err, "MarshalPKCS8PrivateKey must not error")
	// An X25519 key agrees keys rather than signing them; PKCS#8 holds it as algorithm 1.3.101.110 and its 32 bytes
	x25519PKCS8 := append([]byte{0x30, 0x2e, 0x02, 0x01, 0x00, 0x30, 0x05, 0x06, 0x03, 0x2b, 0x65, 0x6e, 0x04, 0x22, 0x04, 0x20}, edKey.Seed()...)
	_, err = x509.ParsePKCS8PrivateKey(x25519PKCS8)
	require.NoError(t, err, "ParsePKCS8PrivateKey must parse the X25519 key")
	toPEM := func(blockType string, der []byte) string {
		return string(pem.EncodeToMemory(&pem.Block{Type: blockType, Bytes: der}))
	}
	for _, tc := range []struct {
		name    string
		secret  string
		wantAlg string
		wantKey crypto.PrivateKey
	}{
		{name: "SEC1 PEM ECDSA", secret: toPEM("EC PRIVATE KEY", sec1), wantAlg: "ES256", wantKey: ecKey},
		{name: "PKCS#8 PEM ECDSA", secret: toPEM("PRIVATE KEY", ecPKCS8), wantAlg: "ES256", wantKey: ecKey},
		{name: "PKCS#8 PEM Ed25519", secret: toPEM("PRIVATE KEY", edPKCS8), wantAlg: "EdDSA", wantKey: edKey},
		{name: "base64 Ed25519 private key", secret: base64.StdEncoding.EncodeToString(edKey), wantAlg: "EdDSA", wantKey: edKey},
		{name: "base64 Ed25519 seed", secret: base64.StdEncoding.EncodeToString(edKey.Seed()), wantAlg: "EdDSA", wantKey: edKey},
		{name: "not base64 or PEM", secret: "not a key"},
		{name: "base64 of wrong length", secret: base64.StdEncoding.EncodeToString([]byte("short"))},
		{name: "PEM with invalid DER", secret: toPEM("PRIVATE KEY", []byte("garbage"))},
		{name: "PKCS#8 PEM X25519", secret: toPEM("PRIVATE KEY", x25519PKCS8)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			key, alg, err := parseSigningKey(tc.secret)
			if tc.wantKey == nil {
				require.Nil(t, key, "parseSigningKey must not return a key for an invalid secret")
				assert.ErrorIs(t, err, errDecodingPrivateKey, "parseSigningKey should reject an invalid secret")
				return
			}
			require.NoError(t, err, "parseSigningKey must not error")
			assert.Equal(t, tc.wantAlg, alg, "parseSigningKey should return the key's algorithm")
			eq, ok := key.(interface{ Equal(crypto.PrivateKey) bool })
			require.True(t, ok, "parsed key must support Equal")
			assert.True(t, eq.Equal(tc.wantKey), "parsed key should equal the generated key")
		})
	}
}

func TestSignJWT(t *testing.T) {
	t.Parallel()
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err, "GenerateKey must not error")
	sig, err := signJWT(ecKey, "input")
	require.NoError(t, err, "signJWT must not error")
	require.Len(t, sig, 64, "ECDSA signature must be raw R||S")
	hash := sha256.Sum256([]byte("input"))
	s := new(big.Int).SetBytes(sig[32:])
	assert.True(t, ecdsa.Verify(&ecKey.PublicKey, hash[:], new(big.Int).SetBytes(sig[:32]), s), "ECDSA signature should verify against the public key")
	assert.LessOrEqual(t, s.Cmp(new(big.Int).Rsh(ecKey.Params().N, 1)), 0, "ECDSA signature should have a low S value")

	p384Key, err := ecdsa.GenerateKey(elliptic.P384(), rand.Reader)
	require.NoError(t, err, "GenerateKey must not error")
	_, err = signJWT(p384Key, "input")
	assert.ErrorIs(t, err, errDecodingPrivateKey, "signJWT should reject non-P-256 ECDSA keys")

	pub, edKey, err := ed25519.GenerateKey(rand.Reader)
	require.NoError(t, err, "GenerateKey must not error")
	sig, err = signJWT(edKey, "input")
	require.NoError(t, err, "signJWT must not error")
	assert.True(t, ed25519.Verify(pub, []byte("input"), sig), "Ed25519 signature should verify against the public key")

	_, err = signJWT("not a key", "input")
	assert.ErrorIs(t, err, common.ErrTypeAssertFailure, "signJWT should reject a value that is not a key")
}

func TestFormatFloat(t *testing.T) {
	t.Parallel()
	for exp, v := range map[string]float64{
		"0.00000001":         1e-8,
		"150000":             1.5e5,
		"123456789.12345678": 123456789.12345678,
		"0.123456789":        0.123456789,
		"-0.25":              -0.25,
	} {
		t.Run(exp, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, exp, formatFloat(v), "formatFloat should keep the sign and every digit, without exponent notation")
		})
	}
}

func TestFormatTime(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		tm  time.Time
		exp string
	}{
		"a time in another zone":           {time.Date(2026, 10, 19, 12, 2, 3, 0, time.FixedZone("AEDT", 11*60*60)), "2026-10-19T01:02:03Z"},
		"a time with part of a second set": {time.Date(2026, 10, 19, 1, 2, 3, 999_999_999, time.UTC), "2026-10-19T01:02:03Z"},
		"a time after midday":              {time.Date(2026, 10, 19, 13, 2, 3, 0, time.UTC), "2026-10-19T13:02:03Z"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, formatTime(tc.tm), "formatTime should format whole seconds in UTC")
		})
	}
}

func TestAppError(t *testing.T) {
	t.Parallel()
	t.Run("returns a public endpoint's error as an APIError", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusNotFound)
			_, err := w.Write([]byte(`{"error":"rpc error: code = NotFound desc = not found","code":5,"message":"rpc error: code = NotFound desc = not found"}`))
			assert.NoError(t, err, "writing the response should not error")
		}))
		_, err := ex.App().GetSpotPrice(t.Context(), &AppSpotPriceRequest{Pair: currency.NewPair(currency.NewCode("NOTACOINXYZ"), currency.USD)})
		require.Error(t, err, "GetSpotPrice must error")
		apiErr, ok := errors.AsType[*APIError](err)
		require.True(t, ok, "GetSpotPrice's error must be an APIError")
		assert.EqualValues(t, 5, apiErr.Code, "Code should be NotFound's")
	})
}

func TestNullReplies(t *testing.T) { //nolint:tparallel // the cases share ex, its test server and candles in order
	t.Parallel()
	ex := newResponseServerExchange(t, `null`)
	candles := &ProductCandlesRequest{ProductID: testSpotProductID, Start: testCandlesStart, End: testCandlesStart.Add(time.Hour), Granularity: GranularityOneHour}
	// The cases share ex, its test server and candles, so each also checks that a call keeps nothing from the last
	for name, call := range map[string]func() error{
		"ListFuturesPositions":    func() error { _, err := ex.ListFuturesPositions(t.Context()); return err },
		"ListFuturesSweeps":       func() error { _, err := ex.ListFuturesSweeps(t.Context()); return err },
		"ListPaymentMethods":      func() error { _, err := ex.ListPaymentMethods(t.Context()); return err },
		"ListPortfolios":          func() error { _, err := ex.ListPortfolios(t.Context(), ""); return err },
		"GetBestBidAsk":           func() error { _, err := ex.GetBestBidAsk(t.Context(), []string{testSpotProductID}); return err },
		"GetProductCandles":       func() error { _, err := ex.GetProductCandles(t.Context(), candles); return err },
		"GetPublicProductCandles": func() error { _, err := ex.GetPublicProductCandles(t.Context(), candles); return err },
	} {
		t.Run(name, func(t *testing.T) {
			assert.ErrorIsf(t, call(), common.ErrNoResponse, "%s should error for a null response", name)
		})
	}
}
