//go:build !mock_test_off

// This will build if build tag mock_test_off is not parsed and will try to mock
// all tests in _test.go
package coinbase

import (
	"context"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/mock"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
	"github.com/thrasher-corp/gocryptotrader/types"
)

var mockTests = true

var errDerivativesVenueRequest = errors.New("unexpected request to the mock gateway websocket")

func TestMain(m *testing.M) {
	creds, err := newTestCredentials()
	if err != nil {
		log.Fatalf("Coinbase mock credentials error: %s", err)
	}
	e = new(Exchange)
	if err := setupMockExchange(e, creds); err != nil {
		log.Fatalf("Coinbase mock setup error: %s", err)
	}
	os.Exit(m.Run())
}

// TestRecordingSkipsMockOnlySubtests checks that tests whose cases cancel, edit or look up the mock's orders, or change
// the account, send no request while the exchange they send through records: one they make with newTestExchange, or e.
// Those acting on the mock's orders send none at all, and those changing the account none unless canManipulateRealOrders
// is set. It runs serially, as recording changes e, which every test shares, and every exchange newTestExchange makes
func TestRecordingSkipsMockOnlySubtests(t *testing.T) {
	ownExchanges := map[string]func(*testing.T){
		"TestCancelBatchOrders": TestCancelBatchOrders,
		"TestCancelOrder":       TestCancelOrder,
		"TestGetOrderInfo":      TestGetOrderInfo,
		"TestModifyOrder":       TestModifyOrder,
	}
	sharedExchange := map[string]func(*testing.T){
		"TestCancelOrders":     TestCancelOrders,
		"TestEditOrder":        TestEditOrder,
		"TestEditOrderPreview": TestEditOrderPreview,
	}
	// canManipulateRealOrders lets a recording send the account changes of these
	if !canManipulateRealOrders {
		maps.Copy(ownExchanges, map[string]func(*testing.T){
			"TestCancelAllOrders":                      TestCancelAllOrders,
			"TestGetDepositAddress":                    TestGetDepositAddress,
			"TestSubmitDerivativesOrder":               TestSubmitDerivativesOrder,
			"TestSubmitOrder":                          TestSubmitOrder,
			"TestWithdrawCryptocurrencyFunds":          TestWithdrawCryptocurrencyFunds,
			"TestWithdrawFiatFunds":                    TestWithdrawFiatFunds,
			"TestWithdrawFiatFundsToInternationalBank": TestWithdrawFiatFundsToInternationalBank,
			// TestGetDepositAddress and TestSetLeverage skip before these while recording, so each runs alone too
			"testCreateDepositAddress": func(t *testing.T) { //nolint:thelper // A test the helper runs, not a helper
				testCreateDepositAddress(t, newWrapperTestExchange(t))
			},
			"testSetLeverage": func(t *testing.T) { //nolint:thelper // A test the helper runs, not a helper
				testSetLeverage(t, newWrapperTestExchange(t))
			},
		})
		maps.Copy(sharedExchange, map[string]func(*testing.T){
			"TestAppCommitDeposit":                                  TestAppCommitDeposit,
			"TestAppCommitWithdrawal":                               TestAppCommitWithdrawal,
			"TestAppDepositFunds":                                   TestAppDepositFunds,
			"TestAppSendMoney":                                      TestAppSendMoney,
			"TestAppWithdrawFunds":                                  TestAppWithdrawFunds,
			"TestClosePosition":                                     TestClosePosition,
			"TestGlobalDerivativesCancelAll":                        TestGlobalDerivativesCancelAll,
			"TestGlobalDerivativesCancelAllByCurrency":              TestGlobalDerivativesCancelAllByCurrency,
			"TestGlobalDerivativesCancelAllByCurrencyPair":          TestGlobalDerivativesCancelAllByCurrencyPair,
			"TestGlobalDerivativesCancelAllByInstrument":            TestGlobalDerivativesCancelAllByInstrument,
			"TestGlobalDerivativesCancelAllByKindOrType":            TestGlobalDerivativesCancelAllByKindOrType,
			"TestGlobalDerivativesClosePosition":                    TestGlobalDerivativesClosePosition,
			"TestGlobalDerivativesSubmitTransferBetweenSubaccounts": TestGlobalDerivativesSubmitTransferBetweenSubaccounts,
		})
	}
	// Their own exchanges record first, as RequestsWhileRecording leaves e recording until t ends, and a case checking e
	// rather than the exchange it sends through would then skip too
	sent := requestsWhileTestExchangesRecord(t, ownExchanges)
	assert.Empty(t, sent, "These tests should send no request through their own exchanges while they record")
	sent = testexch.RequestsWhileRecording(t, e, sharedExchange)
	assert.Empty(t, sent, "These tests should send no request through e while it records")
}

// TestSkipPrivateDerivativesWhileRecording checks that tests sending the gateway's private requests over HTTP send no
// request while the exchange they send through records: one they make with newTestExchange, or e. It runs serially, as
// recording changes e, which every test shares, and every exchange newTestExchange makes
func TestSkipPrivateDerivativesWhileRecording(t *testing.T) {
	// Their own exchanges record first, as RequestsWhileRecording leaves e recording until t ends
	sent := requestsWhileTestExchangesRecord(t, map[string]func(*testing.T){
		"TestCancelAllOrders":             TestCancelAllOrders,
		"TestCancelOrder":                 TestCancelOrder,
		"TestDerivativesClosedOrder":      TestDerivativesClosedOrder,
		"TestGetActiveOrders":             TestGetActiveOrders,
		"TestGetFuturesPositionOrders":    TestGetFuturesPositionOrders,
		"TestGetFuturesPositionSummary":   TestGetFuturesPositionSummary,
		"TestGetLeverage":                 TestGetLeverage,
		"TestGetOrderHistory":             TestGetOrderHistory,
		"TestGetOrderInfo":                TestGetOrderInfo,
		"TestModifyOrder":                 TestModifyOrder,
		"TestPageDerivativesOrderHistory": TestPageDerivativesOrderHistory,
		"TestSetLeverage":                 TestSetLeverage,
		"TestSubmitDerivativesOrder":      TestSubmitDerivativesOrder,
		"TestSubmitOrder":                 TestSubmitOrder,
		"TestUpdateAccountBalances":       TestUpdateAccountBalances,
		"TestWalkDerivativesOrderHistory": TestWalkDerivativesOrderHistory,
	})
	assert.Empty(t, sent, "These tests should send no request through their own exchanges while they record")
	sent = testexch.RequestsWhileRecording(t, e, map[string]func(*testing.T){
		"TestGlobalDerivativesAPIGetPortfolioMarginParams":      TestGlobalDerivativesAPIGetPortfolioMarginParams,
		"TestGlobalDerivativesAPIPortfolioMarginSimulate":       TestGlobalDerivativesAPIPortfolioMarginSimulate,
		"TestGlobalDerivativesBuy":                              TestGlobalDerivativesBuy,
		"TestGlobalDerivativesCancelAll":                        TestGlobalDerivativesCancelAll,
		"TestGlobalDerivativesCancelAllByCurrency":              TestGlobalDerivativesCancelAllByCurrency,
		"TestGlobalDerivativesCancelAllByCurrencyPair":          TestGlobalDerivativesCancelAllByCurrencyPair,
		"TestGlobalDerivativesCancelAllByInstrument":            TestGlobalDerivativesCancelAllByInstrument,
		"TestGlobalDerivativesCancelAllByKindOrType":            TestGlobalDerivativesCancelAllByKindOrType,
		"TestGlobalDerivativesCancelByLabel":                    TestGlobalDerivativesCancelByLabel,
		"TestGlobalDerivativesCancelOrderByID":                  TestGlobalDerivativesCancelOrderByID,
		"TestGlobalDerivativesChangeMarginModel":                TestGlobalDerivativesChangeMarginModel,
		"TestGlobalDerivativesCreateCombo":                      TestGlobalDerivativesCreateCombo,
		"TestGlobalDerivativesEditOrder":                        TestGlobalDerivativesEditOrder,
		"TestGlobalDerivativesEditOrderByLabel":                 TestGlobalDerivativesEditOrderByLabel,
		"TestGlobalDerivativesGetAccessLog":                     TestGlobalDerivativesGetAccessLog,
		"TestGlobalDerivativesGetAccountSummaries":              TestGlobalDerivativesGetAccountSummaries,
		"TestGlobalDerivativesGetAccountSummary":                TestGlobalDerivativesGetAccountSummary,
		"TestGlobalDerivativesGetCancelOnDisconnect":            TestGlobalDerivativesGetCancelOnDisconnect,
		"TestGlobalDerivativesGetLegPrices":                     TestGlobalDerivativesGetLegPrices,
		"TestGlobalDerivativesGetLeverage":                      TestGlobalDerivativesGetLeverage,
		"TestGlobalDerivativesGetMargins":                       TestGlobalDerivativesGetMargins,
		"TestGlobalDerivativesGetMaxOrderSize":                  TestGlobalDerivativesGetMaxOrderSize,
		"TestGlobalDerivativesGetOpenOrders":                    TestGlobalDerivativesGetOpenOrders,
		"TestGlobalDerivativesGetOpenOrdersByCurrency":          TestGlobalDerivativesGetOpenOrdersByCurrency,
		"TestGlobalDerivativesGetOpenOrdersByInstrument":        TestGlobalDerivativesGetOpenOrdersByInstrument,
		"TestGlobalDerivativesGetOpenOrdersByLabel":             TestGlobalDerivativesGetOpenOrdersByLabel,
		"TestGlobalDerivativesGetOrderHistoryByCurrency":        TestGlobalDerivativesGetOrderHistoryByCurrency,
		"TestGlobalDerivativesGetOrderHistoryByInstrument":      TestGlobalDerivativesGetOrderHistoryByInstrument,
		"TestGlobalDerivativesGetOrderMarginByIDs":              TestGlobalDerivativesGetOrderMarginByIDs,
		"TestGlobalDerivativesGetOrderState":                    TestGlobalDerivativesGetOrderState,
		"TestGlobalDerivativesGetOrderStateByLabel":             TestGlobalDerivativesGetOrderStateByLabel,
		"TestGlobalDerivativesGetPosition":                      TestGlobalDerivativesGetPosition,
		"TestGlobalDerivativesGetPositions":                     TestGlobalDerivativesGetPositions,
		"TestGlobalDerivativesGetRiskProfile":                   TestGlobalDerivativesGetRiskProfile,
		"TestGlobalDerivativesGetSettlementHistoryByCurrency":   TestGlobalDerivativesGetSettlementHistoryByCurrency,
		"TestGlobalDerivativesGetSettlementHistoryByInstrument": TestGlobalDerivativesGetSettlementHistoryByInstrument,
		"TestGlobalDerivativesGetSubaccounts":                   TestGlobalDerivativesGetSubaccounts,
		"TestGlobalDerivativesGetSubaccountsDetails":            TestGlobalDerivativesGetSubaccountsDetails,
		"TestGlobalDerivativesGetTradingLimits":                 TestGlobalDerivativesGetTradingLimits,
		"TestGlobalDerivativesGetTransactionLog":                TestGlobalDerivativesGetTransactionLog,
		"TestGlobalDerivativesGetTriggerOrderHistory":           TestGlobalDerivativesGetTriggerOrderHistory,
		"TestGlobalDerivativesGetUserLocks":                     TestGlobalDerivativesGetUserLocks,
		"TestGlobalDerivativesGetUserTradesByCurrency":          TestGlobalDerivativesGetUserTradesByCurrency,
		"TestGlobalDerivativesGetUserTradesByCurrencyAndTime":   TestGlobalDerivativesGetUserTradesByCurrencyAndTime,
		"TestGlobalDerivativesGetUserTradesByInstrument":        TestGlobalDerivativesGetUserTradesByInstrument,
		"TestGlobalDerivativesGetUserTradesByInstrumentAndTime": TestGlobalDerivativesGetUserTradesByInstrumentAndTime,
		"TestGlobalDerivativesGetUserTradesByOrder":             TestGlobalDerivativesGetUserTradesByOrder,
		"TestGlobalDerivativesSell":                             TestGlobalDerivativesSell,
		"TestGlobalDerivativesSetLeverage":                      TestGlobalDerivativesSetLeverage,
		"TestGlobalDerivativesSimulatePortfolio":                TestGlobalDerivativesSimulatePortfolio,
	})
	assert.Empty(t, sent, "These tests should send no request through e while it records")
}

func TestTestAppPrice(t *testing.T) {
	// The cases run serially, as each sets the recording flag of e, which other tests use
	for _, tc := range []struct {
		name      string
		recording bool
		amount    types.Number
	}{
		{"replay accepts the fixture's price", false, 100},
		{"recording accepts a changed price", true, 125},
	} {
		t.Run(tc.name, func(t *testing.T) {
			recording := e.HTTPRecording
			e.HTTPRecording = tc.recording
			t.Cleanup(func() { e.HTTPRecording = recording })
			testAppPrice(t, "GetBuyPrice", 100, &AppPriceResponse{Amount: tc.amount, Base: currency.BTC, Currency: currency.USD})
		})
	}
}

// recordingTestExchanges holds, while requestsWhileTestExchangesRecord runs, the transport every exchange
// newTestExchange makes records through
var recordingTestExchanges atomic.Pointer[refusingTransport]

// requestsWhileTestExchangesRecord runs tests as subtests of t while every exchange newTestExchange makes records, as the
// mock README's recording lines set up the exchange a test sends through, and returns the requests the tests send
// through those exchanges as "METHOD /path", in the order sent. Each one is refused before it leaves, so nothing is sent
// or recorded
func requestsWhileTestExchangesRecord(t *testing.T, tests map[string]func(*testing.T)) []string {
	t.Helper()
	refuse := new(refusingTransport)
	recordingTestExchanges.Store(refuse)
	defer recordingTestExchanges.Store(nil)
	// Not parallel, as the requests are read once every test, parallel ones included, has finished
	t.Run("while their exchanges record", func(t *testing.T) {
		for _, name := range slices.Sorted(maps.Keys(tests)) {
			t.Run(name, tests[name])
		}
	})
	refuse.mu.Lock()
	defer refuse.mu.Unlock()
	return slices.Clone(refuse.sent)
}

// refusingTransport refuses every request, keeping each as "METHOD /path"
type refusingTransport struct {
	mu   sync.Mutex
	sent []string
}

// RoundTrip refuses the request, closing its body as a RoundTripper must
func (r *refusingTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	r.sent = append(r.sent, req.Method+" "+req.URL.EscapedPath())
	r.mu.Unlock()
	refused := errors.New("request refused while recording")
	if req.Body == nil {
		return nil, refused
	}
	return nil, errors.Join(refused, req.Body.Close())
}

// captureServer is the URL of a server answering with testdata/http.json's responses, as the one every mock exchange
// shares does, and the client for it, whose transport captureTestRequests wraps
type captureServer struct {
	url    string
	client *http.Client
}

// startCaptureServer starts the captureServer on first use. The exchanges whose requests a test captures need a server
// of their own, as the client for the shared one is installed in each exchange, where a test cannot wrap it
var startCaptureServer = sync.OnceValues(func() (*captureServer, error) {
	serverURL, client, err := mock.NewVCRServer("testdata/http.json")
	return &captureServer{url: serverURL, client: client}, err
})

// captureTransport keeps each request it sends on to next as "METHOD /path?query", so a case can check it sent the
// requests it tests alone, which the fixtures cannot, as they answer a request whatever came before it
type captureTransport struct {
	next http.RoundTripper
	mu   sync.Mutex
	sent []string
}

// RoundTrip keeps the request's method and URI before sending it on, so a request next refuses is kept too
func (r *captureTransport) RoundTrip(req *http.Request) (*http.Response, error) {
	r.mu.Lock()
	r.sent = append(r.sent, req.Method+" "+req.URL.RequestURI())
	r.mu.Unlock()
	return r.next.RoundTrip(req)
}

// requests returns a copy of the requests kept so far, in the order kept, so requests kept later do not change what a
// case checks
func (r *captureTransport) requests() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.Clone(r.sent)
}

// newCapturingTestExchange returns a mock exchange named after the test, whose REST requests captureTestRequests
// captures, so the requests of the tests running beside it stay out of its list
func newCapturingTestExchange(t *testing.T) (ex *Exchange, sent func() []string) {
	t.Helper()
	ex = newTestExchange(t)
	return ex, captureTestRequests(t, ex)
}

// captureTestRequests has a mock exchange's REST requests answered with testdata/http.json's responses, and returns a
// function giving them as "METHOD /path?query", so a case on the recorded responses can check it sent no request but
// those it tests. While requestsWhileTestExchangesRecord runs, the requests are refused as newTestExchange's are
func captureTestRequests(t *testing.T, ex *Exchange) func() []string {
	t.Helper()
	server, err := startCaptureServer()
	require.NoError(t, err, "the capture server must start")
	transport := &captureTransport{next: server.client.Transport}
	if refuse := recordingTestExchanges.Load(); refuse != nil {
		transport.next = refuse
	}
	require.NoError(t, ex.SetHTTPClient(&http.Client{Transport: transport}), "SetHTTPClient must not error")
	for ep := range ex.API.Endpoints.GetURLMap() {
		require.NoErrorf(t, ex.API.Endpoints.SetRunningURL(ep, server.url), "SetRunningURL must not error for %s", ep)
	}
	return transport.requests
}

// setupMockExchange serves an exchange from testdata/http.json, whose public endpoint responses are trimmed from live
// recordings and whose authenticated endpoint responses come from Coinbase's sandbox or documented examples, with
// placeholder credentials and gateway access token, so the authenticated endpoints run against their recorded
// responses too
func setupMockExchange(ex *Exchange, creds *accounts.Credentials) error {
	if err := setupTestExchange(ex); err != nil {
		return err
	}
	sharedtestvalues.SetTestCredentials(ex, creds)
	ex.derivativesToken.set(creds.Key, testDerivativesAccessToken, time.Now().Add(24*time.Hour))
	return testexch.MockHTTPInstance(ex)
}

// newTestExchange returns a mock exchange named after the test, so the ticker, order book and account stores it
// writes do not collide with other tests'
func newTestExchange(tb testing.TB) *Exchange {
	tb.Helper()
	ex := new(Exchange)
	require.NoError(tb, setupMockExchange(ex, testCredentials(tb)), "setupMockExchange must not error")
	ex.Name = tb.Name()
	if refuse := recordingTestExchanges.Load(); refuse != nil {
		require.NoError(tb, ex.SetHTTPClient(&http.Client{Transport: refuse}), "SetHTTPClient must not error")
		ex.HTTPRecording = true
	}
	return ex
}

// newDerivativesWebsocketTestExchange returns a mock exchange named after the test whose gateway private websocket
// connection is connected, and authenticated, to a new mock of the gateway's websocket, and the mock, which records
// the requests it receives
func newDerivativesWebsocketTestExchange(t *testing.T) (*Exchange, *derivativesVenue) {
	t.Helper()
	ex, venue := connectDerivativesWebsocketTestExchange(t, true, nil)
	require.True(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "the mock gateway websocket must authenticate the connection")
	return ex, venue
}

// derivativesWebsocketHeartbeatsAdmitted waits for each connected gateway connection to ask the mock for heartbeats,
// which a connection does in the background once connected, and returns what the limits have admitted by then
func derivativesWebsocketHeartbeatsAdmitted(t *testing.T, ex *Exchange, venue *derivativesVenue, admitted func() [3]int) [3]int {
	t.Helper()
	var connected int
	for _, filter := range []string{derivativesStreamsConnection, derivativesPrivateConnection} {
		if conn, err := ex.Websocket.GetConnection(filter); err == nil && isConnected(conn) {
			connected++
		}
	}
	require.Positive(t, connected, "a gateway connection must be connected")
	require.Eventually(t, func() bool { return len(venue.requestsFor("public/set_heartbeat")) == connected }, 10*time.Second, time.Millisecond, "each gateway connection must ask the mock for heartbeats")
	return admitted()
}

// checkDerivativesWebsocketAttemptLimits checks that each attempt of the requests send makes over the websocket sends
// params and waits on the limits want counts, each once, before the mock gateway websocket receives it: the
// non-matching limit, the ticker and order book limit and every other limit together. It checks the first attempt and
// the resends of four 10040s, the most a request is sent again, then a request it may not retry and, once the
// requester limits HTTP requests, one sent again after a 10040, and that no request waits on a limit once the mock has
// received it
func checkDerivativesWebsocketAttemptLimits(t *testing.T, method, params string, want [3]int, send func(context.Context, WebsocketAPI) error) {
	t.Helper()
	limits, admitted := newCountingDerivativesRateLimits()
	ex, venue := connectDerivativesWebsocketTestExchange(t, false, limits)
	connecting := derivativesWebsocketHeartbeatsAdmitted(t, ex, venue, admitted)
	var mu sync.Mutex
	var admittedAtAttempt [][3]int
	venue.respondWith(func(m string, p []byte) ([]byte, bool) {
		if m != method {
			return nil, false
		}
		assert.JSONEq(t, params, string(p), "each attempt should send the request's params")
		mu.Lock()
		defer mu.Unlock()
		admittedAtAttempt = append(admittedAtAttempt, admittedSince(admitted, connecting))
		// The first request is answered on its last attempt, and the last request on its second
		if attempt := len(admittedAtAttempt); attempt < derivativesMaximumRequestAttempts || attempt == derivativesMaximumRequestAttempts+2 {
			return []byte(`{"error":{"code":10040,"message":"retry"}}`), true
		}
		return nil, false
	})
	attempts := func() int {
		mu.Lock()
		defer mu.Unlock()
		return len(admittedAtAttempt)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	w := ex.WebsocketAPI()
	require.NoErrorf(t, send(ctx, w), "%s must not error once the gateway answers", method)
	require.Equalf(t, derivativesMaximumRequestAttempts, attempts(), "%s must be sent again after each 10040", method)
	require.NoErrorf(t, send(request.WithRetryNotAllowed(ctx), w), "%s must not error for a request it may not retry", method)
	require.Equalf(t, derivativesMaximumRequestAttempts+1, attempts(), "%s must be sent once when it may not be retried", method)
	// The mock exchange's requester starts with its limits off, as the engine's HTTP rate limiter switch can leave it
	require.NoError(t, ex.EnableRateLimiter(), "EnableRateLimiter must not error")
	require.NoErrorf(t, send(ctx, w), "%s must not error once the requester limits HTTP requests", method)
	require.Equalf(t, derivativesMaximumRequestAttempts+3, attempts(), "%s must be sent again after a 10040 once the requester limits HTTP requests", method)
	wantAtAttempt := make([][3]int, derivativesMaximumRequestAttempts+3)
	for i := range wantAtAttempt {
		wantAtAttempt[i] = [3]int{want[0] * (i + 1), want[1] * (i + 1), want[2] * (i + 1)}
	}
	mu.Lock()
	defer mu.Unlock()
	assert.Equal(t, wantAtAttempt, admittedAtAttempt, "each attempt should wait on its limits once before reaching the gateway, whether or not the requester limits HTTP requests")
	assert.Equal(t, wantAtAttempt[len(wantAtAttempt)-1], admittedSince(admitted, connecting), "no request should wait on a limit once the gateway has received it")
}

// checkDerivativesWebsocketRefusal checks that a request send makes over the websocket, which one of the limits it
// waits on refuses as refusal describes, waits on the limits before that one alone and returns the refusal without
// reaching the mock gateway websocket
func checkDerivativesWebsocketRefusal(t *testing.T, method string, refusal derivativesRateLimitRefusal, send func(context.Context, WebsocketAPI) error) {
	t.Helper()
	limits, admitted := newCountingDerivativesRateLimits()
	ex, venue := connectDerivativesWebsocketTestExchange(t, false, limits)
	derivativesWebsocketHeartbeatsAdmitted(t, ex, venue, admitted)
	drainRateLimit(t, limits[refusal.limit])
	drained := admitted()
	ctx, cancel := context.WithTimeout(refusal.context(t.Context()), time.Minute)
	defer cancel()
	assert.ErrorIsf(t, send(ctx, ex.WebsocketAPI()), refusal.err, "%s should return the refusal when %s", method, refusal.name)
	assert.Equalf(t, refusal.admitted, admittedSince(admitted, drained), "%s should wait on the limits before the refusing one and on none after it when %s", method, refusal.name)
	assert.Emptyf(t, venue.requestsFor(method), "%s should not reach the gateway when %s", method, refusal.name)
}

// newDedicatedDerivativesWebsocketTestExchange returns a mock exchange of the test's own, as
// newDerivativesWebsocketTestExchange does for every mock test, connected and authenticated to a new mock of the
// gateway's websocket, and the mock
func newDedicatedDerivativesWebsocketTestExchange(t *testing.T) (*Exchange, *derivativesVenue) {
	t.Helper()
	return newDerivativesWebsocketTestExchange(t)
}

// newUnauthenticatedDerivativesWebsocketTestExchange returns a mock exchange named after the test whose gateway
// private websocket connection is connected to a new mock of the gateway's websocket without authenticating
func newUnauthenticatedDerivativesWebsocketTestExchange(t *testing.T) (*Exchange, *derivativesVenue) {
	t.Helper()
	ex, venue := connectDerivativesWebsocketTestExchange(t, false, nil)
	require.False(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "the connection must not be authenticated")
	return ex, venue
}

// connectDerivativesWebsocketTestExchange connects a new mock exchange's websocket to a new mock of the gateway's
// websocket, authenticating when authenticated is set, with any rate limits given in place of its own. The websocket is
// disabled and shut down when the test ends, so its connection monitor does not redial the closed mock
func connectDerivativesWebsocketTestExchange(t *testing.T, authenticated bool, limits request.RateLimitDefinitions) (*Exchange, *derivativesVenue) {
	t.Helper()
	venue := new(derivativesVenue)
	// Each connection dials a path of its own, which tells the mock whose requests it receives
	connections := map[exchange.URL]string{
		exchange.WebsocketFutures:        derivativesStreamsConnection,
		exchange.WebsocketFuturesPrivate: derivativesPrivateConnection,
	}
	mux := http.NewServeMux()
	for ep, connection := range connections {
		mux.HandleFunc("/"+ep.String(), mockws.CurryWsMockUpgrader(t, func(_ testing.TB, msg []byte, conn *gws.Conn) error {
			return venue.answer(connection, msg, conn)
		}))
	}
	server := httptest.NewTestServer(t, mux)
	// The exchange dials with its own dialer, which reaches a listener but not the in-memory network
	server.Start()
	ex := newTestExchange(t)
	maps.Copy(ex.rateLimits, limits)
	for ep := range connections {
		require.NoErrorf(t, ex.API.Endpoints.SetRunningURL(ep.String(), "ws"+strings.TrimPrefix(server.URL, "http")+"/"+ep.String()), "SetRunningURL must not error for %s", ep)
	}
	require.NoError(t, setupDerivativesWebsocket(ex), "setupDerivativesWebsocket must not error")
	ex.Features.Subscriptions = subscription.List{}
	ex.Websocket.SetSubscriptionsNotRequired()
	ex.Websocket.SetCanUseAuthenticatedEndpoints(authenticated)
	t.Cleanup(func() { stopWebsocketTestExchange(t, ex) })
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must connect to the mock gateway websocket")
	return ex, venue
}

// derivativesVenue mocks the gateway's websocket: it authenticates a CDP JWT signed with the placeholder key, sets
// heartbeats, acknowledges every channel of a subscription and answers any other request with the testdata/http.json
// response recorded for the same method and params
type derivativesVenue struct {
	mu       sync.Mutex
	requests []derivativesVenueRequest
	// overrides holds the response body the mock answers a method with in place of its usual one
	overrides map[string]json.RawMessage
	// respond, when set, answers the requests it reports handling, ahead of the overrides
	respond func(method string, params []byte) (body []byte, handled bool)
}

// respondWith has the mock answer the requests respond handles with the body it returns for each
func (v *derivativesVenue) respondWith(respond func(method string, params []byte) ([]byte, bool)) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.respond = respond
}

// override has the mock answer a method with a response body holding its result or error
func (v *derivativesVenue) override(method string, body json.RawMessage) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.overrides == nil {
		v.overrides = make(map[string]json.RawMessage)
	}
	v.overrides[method] = body
}

// derivativesVenueRequest is a JSON-RPC request the mock received
type derivativesVenueRequest struct {
	// Connection is the message filter of the connection the request came on
	Connection string `json:"-"`

	JSONRPC string          `json:"jsonrpc"`
	ID      uint64          `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

// requestsFor returns the requests the mock received for a method
func (v *derivativesVenue) requestsFor(method string) []derivativesVenueRequest {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(v.requests), func(r derivativesVenueRequest) bool { return r.Method != method })
}

// derivativesVenueSessionMethods are the methods a connection sends to open and keep its session. Those closing it are
// left out, as a test's checks of its requests come before the connection closes when the test ends
var derivativesVenueSessionMethods = []string{derivativesAuthMethod, "public/set_heartbeat", "public/test"}

// testRequests returns the requests the mock received, in the order it received them, but for those whose methods
// derivativesVenueSessionMethods lists, which the connection can send of its own accord, so a test can check the others
// it sent. A test's own request for one of those methods is left out too
func (v *derivativesVenue) testRequests() []derivativesVenueRequest {
	v.mu.Lock()
	defer v.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(v.requests), func(r derivativesVenueRequest) bool {
		return slices.Contains(derivativesVenueSessionMethods, r.Method)
	})
}

// derivativesVenueRequestLimit is how many requests a mock of the gateway's websocket answers before refusing any but a
// logout, well above the 23 the busiest test exchange's mock receives in a run of the package
const derivativesVenueRequestLimit = 100

// answer replies to a request on one of the gateway's connections as the gateway does; a request without a recorded
// response is answered with an error, so it fails at once, and reported. A pager that stops advancing asks forever, so
// past derivativesVenueRequestLimit a request other than a logout is refused the same way, failing the test rather than
// hanging it
func (v *derivativesVenue) answer(connection string, msg []byte, conn *gws.Conn) error {
	req := derivativesVenueRequest{Connection: connection}
	if err := json.Unmarshal(msg, &req); err != nil {
		return fmt.Errorf("%w: %s: %w", errDerivativesVenueRequest, msg, err)
	}
	v.mu.Lock()
	v.requests = append(v.requests, req)
	received := len(v.requests)
	v.mu.Unlock()
	if req.Method == "private/logout" {
		return conn.Close()
	}
	var result json.RawMessage
	var answerErr error
	if received > derivativesVenueRequestLimit {
		answerErr = fmt.Errorf("%w: %s past the limit of %d requests", errDerivativesVenueRequest, req.Method, derivativesVenueRequestLimit)
	} else {
		result, answerErr = v.result(&req)
	}
	if answerErr != nil {
		result = json.RawMessage(`{"error":{"code":-32601,"message":"no mock response"}}`)
	}
	frame, err := derivativesVenueFrame(req.ID, result)
	if err != nil {
		return err
	}
	// A reply to a client that has closed the connection, as one does when its test ends during a reconnection, goes
	// nowhere, and reporting it would fail a test that has already finished
	_ = conn.WriteMessage(gws.TextMessage, frame)
	return answerErr
}

// result returns the response body answering a request, holding its result or error
func (v *derivativesVenue) result(req *derivativesVenueRequest) (json.RawMessage, error) {
	v.mu.Lock()
	respond := v.respond
	body, ok := v.overrides[req.Method]
	v.mu.Unlock()
	if respond != nil {
		if body, handled := respond(req.Method, req.Params); handled {
			return json.RawMessage(body), nil
		}
	}
	if ok {
		return body, nil
	}
	switch req.Method {
	case derivativesAuthMethod:
		var params DerivativesAuthWireRequest
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return nil, err
		}
		if params.GrantType != derivativesGrantType || params.Token == "" {
			return json.RawMessage(`{"error":{"code":13004,"message":"invalid_credentials"}}`), nil
		}
		// A websocket JWT is not bound to a request, so one carrying a URI is refused
		if jwt, err := parseTestJWT(params.Token); err != nil || jwt.Claims["uri"] != nil {
			return json.RawMessage(`{"error":{"code":13004,"message":"invalid_credentials"}}`), nil //nolint:nilerr // the mock answers a JWT it cannot verify as the gateway does
		}
		return json.RawMessage(`{"result":{"access_token":"mock-websocket-session","expires_in":3000,"refresh_token":"mock-refresh-token","scope":"connection mainaccount","enabled_features":[],"token_type":"bearer"}}`), nil
	case "public/set_heartbeat", "public/disable_heartbeat", "public/unsubscribe_all", "private/unsubscribe_all":
		return json.RawMessage(`{"result":"ok"}`), nil
	case "public/subscribe", "private/subscribe", "public/unsubscribe", "private/unsubscribe":
		var params struct {
			Channels []string `json:"channels"`
		}
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return nil, err
		}
		channels, err := json.Marshal(params.Channels)
		if err != nil {
			return nil, err
		}
		return json.RawMessage(`{"result":` + string(channels) + `}`), nil
	}
	return recordedDerivativesResponse(req.Method, req.Params)
}

// derivativesVenueFrame returns the frame answering a request with its ID and a response body's result or error
func derivativesVenueFrame(id uint64, body json.RawMessage) ([]byte, error) {
	var response map[string]json.RawMessage
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, err
	}
	frame := map[string]json.RawMessage{"jsonrpc": json.RawMessage(`"2.0"`)}
	if id != 0 {
		frame["id"] = json.RawMessage(strconv.FormatUint(id, 10))
	}
	for _, field := range []string{"result", "error"} {
		if value, ok := response[field]; ok {
			frame[field] = value
		}
	}
	return json.Marshal(frame)
}

// recordedDerivativesResponses holds the gateway responses testdata/http.json records, by method
var recordedDerivativesResponses = sync.OnceValues(func() (map[string][]mock.HTTPResponse, error) {
	raw, err := os.ReadFile("testdata/http.json")
	if err != nil {
		return nil, err
	}
	var vcr mock.VCRMock
	if err := json.Unmarshal(raw, &vcr); err != nil {
		return nil, err
	}
	responses := make(map[string][]mock.HTTPResponse)
	for path, methods := range vcr.Routes {
		method, ok := strings.CutPrefix(path, derivativesPath)
		if !ok {
			continue
		}
		responses[method] = append(methods["POST"], methods["GET"]...)
	}
	return responses, nil
})

// recordedDerivativesResponse returns the response testdata/http.json records for a gateway method and params, sent
// over HTTP as a JSON-RPC body or a query string
func recordedDerivativesResponse(method string, params json.RawMessage) (json.RawMessage, error) {
	responses, err := recordedDerivativesResponses()
	if err != nil {
		return nil, err
	}
	want, err := decodeDerivativesParams(params)
	if err != nil {
		return nil, err
	}
	for _, response := range responses[method] {
		recorded := map[string]any{}
		if response.BodyParams != "" {
			var body derivativesVenueRequest
			if err := json.Unmarshal([]byte(response.BodyParams), &body); err != nil {
				return nil, err
			}
			if recorded, err = decodeDerivativesParams(body.Params); err != nil {
				return nil, err
			}
		} else {
			query, err := url.ParseQuery(response.QueryString)
			if err != nil {
				return nil, err
			}
			for k := range query {
				recorded[k] = query.Get(k)
			}
			// A query string holds every param as text, so the request's are compared as text too
			for k, v := range want {
				switch v := v.(type) {
				case string:
				case float64:
					// %v writes a millisecond timestamp in exponent form, which a query string never holds
					want[k] = strconv.FormatFloat(v, 'f', -1, 64)
				default:
					want[k] = fmt.Sprint(v)
				}
			}
		}
		if reflect.DeepEqual(recorded, want) {
			return response.Data, nil
		}
	}
	return nil, fmt.Errorf("%w: no recorded response for %s %s", errDerivativesVenueRequest, method, params)
}

// decodeDerivativesParams decodes params for comparison, treating absent params as empty
func decodeDerivativesParams(params json.RawMessage) (map[string]any, error) {
	decoded := map[string]any{}
	if len(params) == 0 || string(params) == "null" {
		return decoded, nil
	}
	return decoded, json.Unmarshal(params, &decoded)
}

func TestDerivativesVenueRequestIDs(t *testing.T) {
	t.Parallel()
	// The mock gateway decodes every ID a request can carry
	body, err := json.Marshal(&JSONRPCRequest{JSONRPC: jsonRPCVersion, ID: math.MaxUint64, Method: "public/test"})
	require.NoError(t, err, "a request with the largest ID must encode")
	var req derivativesVenueRequest
	require.NoError(t, json.Unmarshal(body, &req), "the mock must decode a request with the largest ID")
	assert.Equal(t, uint64(math.MaxUint64), req.ID, "the mock should decode the request's ID")
	frame, err := derivativesVenueFrame(req.ID, json.RawMessage(`{"result":"ok"}`))
	require.NoError(t, err, "the mock must answer a request with the largest ID")
	var envelope DerivativesEnvelope
	require.NoError(t, json.Unmarshal(frame, &envelope), "the mock's answer must decode")
	assert.Equal(t, uint64(math.MaxUint64), envelope.ID, "the mock should answer with the request's ID")
}

func TestDerivativesVenueAnswer(t *testing.T) {
	t.Parallel()
	// serve starts a mock of the gateway's websocket answering through the venue. Each connection it accepts sends the
	// error answer returns for each request on a channel of its own rather than failing the test, so the refusals can
	// be checked
	serve := func(t *testing.T, venue *derivativesVenue) (dial func() (*gws.Conn, <-chan error)) {
		t.Helper()
		accepted := make(chan chan error, 4)
		server, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			handled := make(chan error, 2*derivativesVenueRequestLimit)
			accepted <- handled
			mockws.WsMockUpgrader(t, w, r, func(_ testing.TB, msg []byte, conn *gws.Conn) error {
				handled <- venue.answer(derivativesPrivateConnection, msg, conn)
				return nil
			})
		}))
		dialer.HandshakeTimeout = 30 * time.Second
		return func() (*gws.Conn, <-chan error) {
			conn, resp, err := dialer.DialContext(t.Context(), "ws"+strings.TrimPrefix(server.URL, "http"), nil)
			require.NoError(t, err, "DialContext must not error")
			require.NoError(t, resp.Body.Close(), "closing the handshake response's body must not error")
			t.Cleanup(func() { _ = conn.Close() })
			select {
			case handled := <-accepted:
				return conn, handled
			case <-time.After(30 * time.Second):
				require.FailNow(t, "the mock must accept the connection")
				return nil, nil
			}
		}
	}
	send := func(t *testing.T, conn *gws.Conn, id uint64, method string) {
		t.Helper()
		body, err := json.Marshal(&JSONRPCRequest{JSONRPC: jsonRPCVersion, ID: id, Method: method})
		require.NoError(t, err, "the request must encode")
		require.NoError(t, conn.SetWriteDeadline(time.Now().Add(30*time.Second)), "SetWriteDeadline must not error")
		require.NoError(t, conn.WriteMessage(gws.TextMessage, body), "WriteMessage must not error")
	}
	handledError := func(t *testing.T, handled <-chan error) error {
		t.Helper()
		select {
		case err := <-handled:
			return err
		case <-time.After(30 * time.Second):
			require.FailNow(t, "the mock must finish handling the request")
			return nil
		}
	}
	// reply returns the mock's reply to the connection's last request and the error answering it returned
	reply := func(t *testing.T, conn *gws.Conn, handled <-chan error) (*JSONRPCResponse, error) {
		t.Helper()
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(30*time.Second)), "SetReadDeadline must not error")
		_, frame, err := conn.ReadMessage()
		require.NoError(t, err, "ReadMessage must not error")
		var resp *JSONRPCResponse
		require.NoError(t, json.Unmarshal(frame, &resp), "the reply must decode")
		return resp, handledError(t, handled)
	}
	closed := func(t *testing.T, conn *gws.Conn, handled <-chan error) {
		t.Helper()
		require.NoError(t, conn.SetReadDeadline(time.Now().Add(30*time.Second)), "SetReadDeadline must not error")
		_, frame, err := conn.ReadMessage()
		var closeErr *gws.CloseError
		assert.ErrorAsf(t, err, &closeErr, "the mock should close the connection on a logout rather than answer %s", frame)
		assert.NoError(t, handledError(t, handled), "the mock should close the connection on a logout without an error")
	}
	answered := func(id uint64) *JSONRPCResponse {
		return &JSONRPCResponse{JSONRPC: jsonRPCVersion, ID: id, Result: "ok"}
	}
	refused := func(id uint64) *JSONRPCResponse {
		return &JSONRPCResponse{JSONRPC: jsonRPCVersion, ID: id, Error: &DerivativesError{Code: -32601, Message: "no mock response"}}
	}

	t.Run("answers requests up to the limit and refuses the rest but a logout", func(t *testing.T) {
		t.Parallel()
		var lookups atomic.Int64
		venue := new(derivativesVenue)
		venue.respondWith(func(string, []byte) ([]byte, bool) {
			lookups.Add(1)
			return []byte(`{"result":"ok"}`), true
		})
		conn, handled := serve(t, venue)()
		for id := uint64(1); id <= derivativesVenueRequestLimit+2; id++ {
			method := "private/get_order_history_by_currency"
			if id%2 == 0 {
				method = "public/get_time"
			}
			send(t, conn, id, method)
			resp, err := reply(t, conn, handled)
			if id <= derivativesVenueRequestLimit {
				require.NoErrorf(t, err, "the mock must answer request %d", id)
				require.Equalf(t, answered(id), resp, "the mock must answer request %d with its result", id)
				continue
			}
			assert.ErrorIsf(t, err, errDerivativesVenueRequest, "the mock should report request %d past the limit", id)
			assert.Equalf(t, refused(id), resp, "the mock should refuse request %d past the limit", id)
		}
		assert.Equal(t, int64(derivativesVenueRequestLimit), lookups.Load(), "the mock should look up no response for a request past the limit")
		send(t, conn, derivativesVenueRequestLimit+3, "private/logout")
		closed(t, conn, handled)
	})

	t.Run("counts the requests of every connection and method together", func(t *testing.T) {
		t.Parallel()
		entered, release := make(chan struct{}), make(chan struct{})
		releaseOnce := sync.OnceFunc(func() { close(release) })
		var lookups atomic.Int64
		var heldPastDeadline atomic.Bool
		venue := new(derivativesVenue)
		venue.respondWith(func(method string, _ []byte) ([]byte, bool) {
			lookups.Add(1)
			if method == "public/status" {
				close(entered)
				select {
				case <-release:
				case <-time.After(30 * time.Second):
					heldPastDeadline.Store(true)
				}
			}
			return []byte(`{"result":"ok"}`), true
		})
		dial := serve(t, venue)
		first, firstHandled := dial()
		second, secondHandled := dial()
		t.Cleanup(releaseOnce)
		// Each connection numbers its own requests, so the two reuse IDs
		for n := uint64(1); n < derivativesVenueRequestLimit; n++ {
			conn, handled, id, method := first, firstHandled, (n+1)/2, "public/test"
			if n%2 == 0 {
				conn, handled, id, method = second, secondHandled, n/2, "private/get_positions"
			}
			send(t, conn, id, method)
			resp, err := reply(t, conn, handled)
			require.NoErrorf(t, err, "the mock must answer request %d", n)
			require.Equalf(t, answered(id), resp, "the mock must answer request %d with its result", n)
		}
		// The request at the limit is held until one past it on the other connection is refused
		send(t, first, 51, "public/status")
		select {
		case <-entered:
		case <-time.After(30 * time.Second):
			require.FailNow(t, "the mock must start answering the request at the limit")
		}
		send(t, second, 50, "private/get_positions")
		resp, err := reply(t, second, secondHandled)
		assert.ErrorIs(t, err, errDerivativesVenueRequest, "the mock should report a request past the limit on another connection")
		assert.Equal(t, refused(50), resp, "the mock should refuse a request past the limit on another connection")
		releaseOnce()
		resp, err = reply(t, first, firstHandled)
		require.NoError(t, err, "the mock must answer the request at the limit")
		assert.Equal(t, answered(51), resp, "the mock should answer the request at the limit with its result")
		assert.False(t, heldPastDeadline.Load(), "the mock should refuse the request past the limit while the one at it is held")
		send(t, first, 52, "public/test")
		resp, err = reply(t, first, firstHandled)
		assert.ErrorIs(t, err, errDerivativesVenueRequest, "the mock should report a later request past the limit")
		assert.Equal(t, refused(52), resp, "the mock should refuse a later request past the limit")
		assert.Equal(t, int64(derivativesVenueRequestLimit), lookups.Load(), "the mock should look up no response for a request past the limit")
	})

	t.Run("counts a logout toward the limit and refuses requests past it without a responder", func(t *testing.T) {
		t.Parallel()
		dial := serve(t, new(derivativesVenue))
		first, firstHandled := dial()
		for id := uint64(1); id < derivativesVenueRequestLimit; id++ {
			method := "public/unsubscribe_all"
			if id%2 == 0 {
				method = "private/unsubscribe_all"
			}
			send(t, first, id, method)
			resp, err := reply(t, first, firstHandled)
			require.NoErrorf(t, err, "the mock must answer request %d", id)
			require.Equalf(t, answered(id), resp, "the mock must answer request %d with its result", id)
		}
		send(t, first, derivativesVenueRequestLimit, "private/logout")
		closed(t, first, firstHandled)
		second, secondHandled := dial()
		for i, method := range []string{"public/unsubscribe_all", "private/unsubscribe_all"} {
			id := uint64(i + 1)
			send(t, second, id, method)
			resp, err := reply(t, second, secondHandled)
			assert.ErrorIsf(t, err, errDerivativesVenueRequest, "the mock should report a %s request past the limit", method)
			assert.Equalf(t, refused(id), resp, "the mock should refuse a %s request past the limit", method)
		}
	})
}
