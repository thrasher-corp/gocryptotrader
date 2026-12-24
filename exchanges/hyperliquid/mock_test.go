//go:build !mock_test_off

// This will build unless build tag mock_test_off is parsed and will do mock testing
// using all tests in (exchange)_test.go
package hyperliquid

import (
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/mock"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
)

var errWebsocketVenueRequest = errors.New("unexpected request to the mock websocket")

var mockTests = true

func TestMain(m *testing.M) {
	// Every exchange shares this limiter, which would hold the messages of parallel tests' mock websockets back
	websocketRateLimit = request.RateLimitNotRequired
	e = new(Exchange)
	if err := setupMockExchange(e); err != nil {
		log.Fatal(err)
	}
	os.Exit(m.Run())
}

// setupMockExchange serves an exchange from testdata/http.json, signing with the Python SDK's public test key: its info
// responses are trimmed from live recordings, and its exchange endpoint responses follow the documented shapes, as
// Hyperliquid has not been sent that key's actions
func setupMockExchange(ex *Exchange) error {
	if err := testexch.Setup(ex); err != nil {
		return err
	}
	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testAccountAddress, Secret: testPrivateKey})
	return testexch.MockHTTPInstance(ex)
}

// newTestExchange returns a mock exchange named after the test, so the ticker and orderbook stores it writes do not
// collide with other tests'
func newTestExchange(tb testing.TB) *Exchange {
	tb.Helper()
	ex := new(Exchange)
	require.NoError(tb, setupMockExchange(ex), "setupMockExchange must not error")
	ex.Name = tb.Name()
	return ex
}

// recordingUserSignedExchange, while set, is the exchange newUserSignedTestExchange returns, so that a test can record
// the user-signed action tests through one exchange
var recordingUserSignedExchange atomic.Pointer[Exchange]

// recordingVenueWebsocket, while set, is the exchange and mock websocket newVenueWebsocketTestExchange returns, so that a
// test can record the websocket trade tests through one exchange
var recordingVenueWebsocket atomic.Pointer[venueWebsocketTestExchange]

// venueWebsocketTestExchange is an exchange whose websocket reaches a mock of Hyperliquid's, with the requests the mock
// receives
type venueWebsocketTestExchange struct {
	exchange *Exchange
	venue    *websocketVenueRequests
}

// newUserSignedTestExchange returns recordingUserSignedExchange while it is set, or otherwise a new mock exchange, so
// that useFixtureNonce moves only that exchange's nonce to the fixtures' synthesised time in the year 2100
func newUserSignedTestExchange(t *testing.T) *Exchange {
	t.Helper()
	if ex := recordingUserSignedExchange.Load(); ex != nil {
		return ex
	}
	ex := new(Exchange)
	require.NoError(t, setupMockExchange(ex), "setupMockExchange must not error")
	return ex
}

// TestActionTestsSendNoRequestsWhileRecording checks that the action tests send no HTTP request through the exchange
// they act through while it records, and that the websocket trade tests send their mock websocket nothing, as a trade
// signed with an authority their exchange has cached sends no HTTP request. The mock keys pass the credential check, so
// only canManipulateRealOrders skips the actions; the tests amending or cancelling given orders skip their requests
// through that exchange whenever it records, so they are checked with canManipulateRealOrders set too, unlike
// TestCancelAllOrders, which then reads the test pair's open orders through it and, finding none, calls
// CancelAllOrders, which reads them again to cancel any found. The user-signed tests' own exchange records first and
// the websocket trade tests' own exchange last, while e does not, so a guard checking e instead fails the test. It runs
// serially, as recording changes the exchanges the tests share
func TestActionTestsSendNoRequestsWhileRecording(t *testing.T) {
	destination, priorityIP, evmRecipient, vault := liveTransferDestination, liveGossipPriorityIP, liveEVMDataRecipient, liveVaultDepositAddress
	t.Cleanup(func() {
		liveTransferDestination, liveGossipPriorityIP, liveEVMDataRecipient, liveVaultDepositAddress = destination, priorityIP, evmRecipient, vault
	})
	// Set, so that a test whose live path needs one of them cannot skip for want of it in place of its guard
	liveTransferDestination, liveGossipPriorityIP, liveEVMDataRecipient, liveVaultDepositAddress = testOtherAddress, "192.0.2.10", testOtherAddress, testVaultAddress
	t.Run("user-signed exchange", func(t *testing.T) {
		if canManipulateRealOrders {
			t.Skip("The user-signed action tests act while recording when canManipulateRealOrders is set")
		}
		ex := newUserSignedTestExchange(t)
		require.True(t, sharedtestvalues.AreAPICredentialsSet(ex), "The user-signed exchange must hold the mock keys")
		recordingUserSignedExchange.Store(ex)
		t.Cleanup(func() { recordingUserSignedExchange.Store(nil) })
		sent := testexch.RequestsWhileRecording(t, ex, map[string]func(*testing.T){
			"TestAgentSendAsset":                 TestAgentSendAsset,
			"TestApproveAgent":                   TestApproveAgent,
			"TestApproveBuilderFee":              TestApproveBuilderFee,
			"TestDelegateStake":                  TestDelegateStake,
			"TestDepositIntoStaking":             TestDepositIntoStaking,
			"TestSendAsset":                      TestSendAsset,
			"TestSendCoreSpot":                   TestSendCoreSpot,
			"TestSendCoreUSDC":                   TestSendCoreUSDC,
			"TestSendToEVMWithData":              TestSendToEVMWithData,
			"TestSetUserAbstraction":             TestSetUserAbstraction,
			"TestTransferUSDCBetweenSpotAndPerp": TestTransferUSDCBetweenSpotAndPerp,
			"TestWithdrawCryptocurrencyFunds":    TestWithdrawCryptocurrencyFunds,
			"TestWithdrawFromStaking":            TestWithdrawFromStaking,
		})
		assert.Empty(t, sent, "The user-signed action tests should send no HTTP request through their exchange while it records")
	})
	t.Run("e", func(t *testing.T) {
		require.True(t, sharedtestvalues.AreAPICredentialsSet(e), "e must hold the mock keys")
		tests := map[string]func(*testing.T){
			"TestCancelBatchOrders":           TestCancelBatchOrders,
			"TestCancelOrder":                 TestCancelOrder,
			"TestCancelOrders":                TestCancelOrders,
			"TestCancelOrdersByClientOrderID": TestCancelOrdersByClientOrderID,
			"TestCancelTWAPOrder":             TestCancelTWAPOrder,
			"TestModifyOrder":                 TestModifyOrder,
			"TestModifyOrders":                TestModifyOrders,
			"TestModifySingleOrder":           TestModifySingleOrder,
		}
		if !canManipulateRealOrders {
			maps.Copy(tests, map[string]func(*testing.T){
				"TestAgentSetUserAbstraction":        TestAgentSetUserAbstraction,
				"TestBidGossipPriority":              TestBidGossipPriority,
				"TestCancelAllOrders":                TestCancelAllOrders,
				"TestClaimRewards":                   TestClaimRewards,
				"TestInvalidatePendingNonce":         TestInvalidatePendingNonce,
				"TestMergeOutcome":                   TestMergeOutcome,
				"TestMergeQuestion":                  TestMergeQuestion,
				"TestNegateOutcome":                  TestNegateOutcome,
				"TestPlaceOrders":                    TestPlaceOrders,
				"TestPlaceTWAPOrder":                 TestPlaceTWAPOrder,
				"TestPlaceTrailingStopOrder":         TestPlaceTrailingStopOrder,
				"TestReserveRequestWeight":           TestReserveRequestWeight,
				"TestScheduleCancel":                 TestScheduleCancel,
				"TestSetLeverage":                    TestSetLeverage,
				"TestSplitOutcome":                   TestSplitOutcome,
				"TestSubmitOrder":                    TestSubmitOrder,
				"TestTopUpIsolatedOnlyMargin":        TestTopUpIsolatedOnlyMargin,
				"TestTransferHIP3BackstopLiquidator": TestTransferHIP3BackstopLiquidator,
				"TestTransferVaultUSDC":              TestTransferVaultUSDC,
				"TestUpdateIsolatedMargin":           TestUpdateIsolatedMargin,
				"TestUpdateLeverage":                 TestUpdateLeverage,
			})
		}
		sent := testexch.RequestsWhileRecording(t, e, tests)
		assert.Empty(t, sent, "The action tests should send no HTTP request through e while it records")
	})
	t.Run("websocket trade exchange", func(t *testing.T) {
		ex, venue := newVenueWebsocketTestExchange(t)
		require.True(t, sharedtestvalues.AreAPICredentialsSet(ex), "The websocket trade exchange must hold the mock keys")
		recordingVenueWebsocket.Store(&venueWebsocketTestExchange{exchange: ex, venue: venue})
		t.Cleanup(func() { recordingVenueWebsocket.Store(nil) })
		tests := map[string]func(*testing.T){
			"TestWebsocketAPICancelOrders":                TestWebsocketAPICancelOrders,
			"TestWebsocketAPICancelOrdersByClientOrderID": TestWebsocketAPICancelOrdersByClientOrderID,
			"TestWebsocketAPIModifyOrders":                TestWebsocketAPIModifyOrders,
			"TestWebsocketAPIModifySingleOrder":           TestWebsocketAPIModifySingleOrder,
		}
		if !canManipulateRealOrders {
			tests["TestWebsocketAPIPlaceOrders"] = TestWebsocketAPIPlaceOrders
		}
		sent := testexch.RequestsWhileRecording(t, ex, tests)
		assert.Empty(t, sent, "The websocket trade tests should send no HTTP request through their exchange while it records")
		assert.Empty(t, venue.received(), "The websocket trade tests should send their mock websocket nothing while their exchange records")
	})
}

// TestReadTestsSendReplayRequestsWhileRecording checks that read tests send the same requests while e records as when it
// replays and that the recording rewrites each fixture entry those requests read, so that a recording refreshes what
// replay reads, and that those that skip while recording send none. Each test runs twice through a new e reaching a
// stand-in for Hyperliquid that answers with testdata/http.json's replies, first replaying and then recording. Both
// phases run in a directory holding a copy of the fixture, whose entries are marked before each phase, so that a phase
// cannot write to the package's fixture and the entries it writes stand out. While recording, the stand-in answers the
// open interest cap request with the fixture's list and one more coin, so the cap test fails if its fixture comparison
// runs then. It runs serially, as it replaces e and changes the working directory
func TestReadTestsSendReplayRequestsWhileRecording(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("testdata", "http.json"))
	require.NoError(t, err, "ReadFile must not error")
	var fixture mock.VCRMock
	require.NoError(t, json.Unmarshal(raw, &fixture), "Unmarshal must not error")
	capRequest, err := mock.DeriveURLValsFromJSONMap([]byte(`{"type":"perpsAtOpenInterestCap"}`))
	require.NoError(t, err, "DeriveURLValsFromJSONMap must not error")
	capReply, err := mock.MatchAndGetResponse(fixture.Routes["/info"][http.MethodPost], capRequest, false)
	require.NoError(t, err, "MatchAndGetResponse must find the fixture's open interest cap list")
	var capList []string
	require.NoError(t, json.Unmarshal(capReply, &capList), "Unmarshal must not error")
	recordingCapReply, err := json.Marshal(append(capList, "NEWCOIN"))
	require.NoError(t, err, "Marshal must not error")
	var (
		mu        sync.Mutex
		sent      []string
		bodies    = make(map[string][]byte)
		recording bool
		venueURL  string
	)
	venue := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err, "Reading the request body should not error") {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		// Keyed as the recorder and the mock server match an info request, by method, path and the body's values as
		// text, as those decide which fixture entry a recording replaces and replay reads
		vals, err := mock.DeriveURLValsFromJSONMap(body)
		request := r.Method + " " + r.URL.Path + " " + string(body)
		if err == nil {
			request = r.Method + " " + r.URL.Path + " " + vals.Encode()
		}
		mu.Lock()
		sent = append(sent, request)
		requests := len(sent)
		bodies[request] = body
		answerCapList := recording && vals.Get("type") == "perpsAtOpenInterestCap"
		mu.Unlock()
		// Capped, so a pager that stops advancing fails rather than reading the same reply until go test's timeout
		if requests > 100 {
			assert.Fail(t, "A read test should not send more than 100 requests")
			http.Error(w, "too many requests", http.StatusBadRequest)
			return
		}
		var reply json.RawMessage
		switch {
		case r.TLS != nil || "http://"+r.Host != venueURL:
			http.Error(w, "The request was sent past the stand-in's URL", http.StatusMisdirectedRequest)
			return
		case answerCapList:
			reply = recordingCapReply
		case err == nil:
			reply, err = mock.MatchAndGetResponse(fixture.Routes[r.URL.Path][r.Method], vals, false)
		}
		if err != nil {
			http.Error(w, "testdata/http.json holds no reply to the request", http.StatusNotFound)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, err = w.Write(reply)
		assert.NoError(t, err, "Writing the reply should not error")
	}))
	transport := venue.Client().Transport
	venueURL = venue.URL
	// The recorder finds the fixture and its exclusion list by paths relative to the working directory
	root := t.TempDir()
	dir := filepath.Join(root, "exchanges", "hyperliquid")
	require.NoError(t, os.CopyFS(filepath.Join(dir, "testdata"), os.DirFS("testdata")), "CopyFS must not error")
	exclusion, err := os.ReadFile(filepath.Join(mock.DefaultDirectory, "exclusion.json"))
	require.NoError(t, err, "ReadFile must not error")
	require.NoError(t, os.MkdirAll(filepath.Join(root, "testdata", "http_mock"), 0o700), "MkdirAll must not error")
	require.NoError(t, os.WriteFile(filepath.Join(root, "testdata", "http_mock", "exclusion.json"), exclusion, 0o600), "WriteFile must not error")
	copyPath := filepath.Join(dir, "testdata", "http.json")
	readCopy := func(t *testing.T) *mock.VCRMock {
		t.Helper()
		raw, err := os.ReadFile(copyPath)
		require.NoError(t, err, "ReadFile must not error")
		var m mock.VCRMock
		require.NoError(t, json.Unmarshal(raw, &m), "Unmarshal must not error")
		return &m
	}
	// The recorder stores an entry it writes with its request's headers, so an entry without this one was written after
	// the copy was marked
	const markHeader = "X-Marked-Before-Phase"
	previous := e
	t.Cleanup(func() { e = previous })
	// Sets up e in the package directory, where MockHTTPInstance finds the package's mock server by a relative path,
	// before moving into the copy's
	useVenue := func(t *testing.T, record bool) {
		t.Helper()
		ex := new(Exchange)
		require.NoError(t, setupMockExchange(ex), "setupMockExchange must not error")
		require.NoError(t, ex.SetHTTPClient(&http.Client{Transport: transport}), "SetHTTPClient must not error")
		t.Cleanup(func() {
			assert.NoError(t, ex.Requester.Shutdown(), "Shutdown should release the stand-in's HTTP client")
		})
		for k := range ex.API.Endpoints.GetURLMap() {
			require.NoError(t, ex.API.Endpoints.SetRunningURL(k, venueURL), "SetRunningURL must not error")
		}
		ex.HTTPRecording = record
		e = ex
		mu.Lock()
		sent, recording = nil, record
		mu.Unlock()
		m := readCopy(t)
		for _, methods := range m.Routes {
			for _, entries := range methods {
				for i := range entries {
					if entries[i].Headers == nil {
						entries[i].Headers = make(map[string][]string, 1)
					}
					entries[i].Headers[markHeader] = []string{"true"}
				}
			}
		}
		marked, err := json.Marshal(m)
		require.NoError(t, err, "Marshal must not error")
		require.NoError(t, os.WriteFile(copyPath, marked, 0o600), "WriteFile must not error")
		t.Chdir(dir)
	}
	tests := map[string]func(*testing.T){
		"TestGetCandleSnapshot":              TestGetCandleSnapshot,
		"TestGetFeeByType":                   TestGetFeeByType,
		"TestGetFundingHistory":              TestGetFundingHistory,
		"TestGetHistoricCandles":             TestGetHistoricCandles,
		"TestGetHistoricalFundingRates":      TestGetHistoricalFundingRates,
		"TestGetOrderInfo":                   TestGetOrderInfo,
		"TestGetPairMapping":                 TestGetPairMapping,
		"TestGetPerpetualAssetContexts":      TestGetPerpetualAssetContexts,
		"TestGetPerpetualsAtOpenInterestCap": TestGetPerpetualsAtOpenInterestCap,
		"TestGetUserFillsByTime":             TestGetUserFillsByTime,
		"TestGetUserFunding":                 TestGetUserFunding,
		"TestGetUserNonFundingLedgerUpdates": TestGetUserNonFundingLedgerUpdates,
		"TestGetUserTWAPSliceFillsByTime":    TestGetUserTWAPSliceFillsByTime,
		"TestValidateAuthority":              TestValidateAuthority,
	}
	// Hyperliquid's replies of 8 December 2026 lacked these tests' fixture data, so they skip while e records before any
	// request through e, leaving the fixture entries their replay reads as they were
	skipsWhileRecording := []string{"TestGetOrderInfo", "TestGetUserTWAPSliceFillsByTime", "TestValidateAuthority"}
	for _, name := range slices.Sorted(maps.Keys(tests)) {
		t.Run(name, func(t *testing.T) {
			// The phase subtests are not parallel, so each returns only once the read test it runs has ended, even a
			// parallel one, and no two tests record at once, as the recorder rewrites the fixture copy without a lock
			var replayed, recorded bool
			t.Run("replaying", func(t *testing.T) {
				replayed = true
				useVenue(t, false)
				t.Run(name, tests[name])
			})
			if replayed {
				for _, methods := range readCopy(t).Routes {
					for _, entries := range methods {
						for i := range entries {
							assert.Containsf(t, entries[i].Headers, markHeader, "Replaying should not write the fixture entry for %s", entries[i].BodyParams)
						}
					}
				}
			}
			mu.Lock()
			replayRequests := slices.Clone(sent)
			mu.Unlock()
			t.Run("recording", func(t *testing.T) {
				recorded = true
				useVenue(t, true)
				t.Run(name, tests[name])
			})
			if !replayed || !recorded {
				t.Skip("The phases' requests are compared only when -run selects both")
			}
			mu.Lock()
			defer mu.Unlock()
			if len(replayRequests) == 0 && len(sent) == 0 {
				t.Skip("The selected cases send no request through e in either phase")
			}
			if slices.Contains(skipsWhileRecording, name) {
				assert.Empty(t, sent, "The test should skip before sending any request while e records")
				return
			}
			unmatched := slices.Clone(replayRequests)
			var extra []string
			for _, request := range sent {
				if i := slices.Index(unmatched, request); i >= 0 {
					unmatched = slices.Delete(unmatched, i, i+1)
				} else {
					extra = append(extra, request)
				}
			}
			assert.Empty(t, extra, "The test should send only requests its replay sends while e records")
			assert.Empty(t, unmatched, "The test should send every request its replay sends while e records")
			recordedCopy := readCopy(t)
			for _, request := range slices.Compact(slices.Sorted(slices.Values(replayRequests))) {
				method, target, _ := strings.Cut(request, " ")
				path, _, _ := strings.Cut(target, " ")
				vals, err := mock.DeriveURLValsFromJSONMap(bodies[request])
				require.NoError(t, err, "DeriveURLValsFromJSONMap must not error")
				entries := recordedCopy.Routes[path][method]
				// The mock server replies with the first entry that matches
				i := slices.IndexFunc(entries, func(entry mock.HTTPResponse) bool {
					_, err := mock.MatchAndGetResponse([]mock.HTTPResponse{entry}, vals, false)
					return err == nil
				})
				if assert.NotEqualf(t, -1, i, "The fixture should hold an entry for %s", request) {
					assert.NotContainsf(t, entries[i].Headers, markHeader, "Replay should read the entry the recording wrote for %s", request)
				}
			}
		})
	}
}

// websocketPostFixture is an answer to a websocket post: a post response, or, for a request Hyperliquid cannot parse, an
// error message quoting the request. Info answers and the parse failure are live recordings, trimmed; action answers are
// the exchange endpoint fixtures of the same actions in the documented post envelope, as Hyperliquid has not been sent
// a signed action over the websocket
type websocketPostFixture struct {
	Request      websocketVenuePostBody `json:"request"`
	Response     json.RawMessage        `json:"response"`
	ParseFailure bool                   `json:"parseFailure"`
}

// loadWebsocketPostFixtures reads the post answers in testdata/websocket_post.json
var loadWebsocketPostFixtures = sync.OnceValues(func() ([]websocketPostFixture, error) {
	raw, err := os.ReadFile("testdata/websocket_post.json")
	if err != nil {
		return nil, err
	}
	var fixtures []websocketPostFixture
	return fixtures, json.Unmarshal(raw, &fixtures)
})

// newVenueWebsocketTestExchange returns recordingVenueWebsocket's exchange and requests while it is set, or otherwise a
// mock exchange named after the test whose websocket connections reach a new mock of Hyperliquid's websocket, and the
// requests the mock receives; nothing is subscribed, so only the public connection, which posts, connects until a test
// subscribes an account feed
func newVenueWebsocketTestExchange(t *testing.T) (*Exchange, *websocketVenueRequests) {
	t.Helper()
	if recording := recordingVenueWebsocket.Load(); recording != nil {
		return recording.exchange, recording.venue
	}
	url, venue := startVenueWebsocketMock(t)
	ex := newTestExchange(t)
	require.NoError(t, ex.Websocket.SetAllConnectionURLs(url), "SetAllConnectionURLs must not error")
	ex.Features.Subscriptions = subscription.List{}
	// Registered ahead of Enable, as a failed first connection can still start the connection monitor
	t.Cleanup(func() {
		// Disabling stops the connection monitor, which would otherwise redial the mock after the test, and which may then
		// shut the connection down first
		assert.NoError(t, ex.Websocket.Disable(), "Disable should not error")
		if err := shutdownWebsocketWithin(t, ex); err != nil {
			assert.ErrorIs(t, err, websocket.ErrNotConnected, "Shutdown should only fail when the websocket never connected or the connection monitor has shut the connection down first")
		}
	})
	require.NoError(t, ex.Websocket.Enable(t.Context()), "Enable must connect to the mock websocket")
	return ex, venue
}

// venueWebsocketURL returns the URL of a new mock of Hyperliquid's websocket
func venueWebsocketURL(t *testing.T) string {
	t.Helper()
	url, _ := startVenueWebsocketMock(t)
	return url
}

// startVenueWebsocketMock starts a mock of Hyperliquid's websocket and returns its URL and the requests it receives; it
// listens on loopback, as the exchange dials with a plain dialer that cannot reach the in-memory network
func startVenueWebsocketMock(t *testing.T) (string, *websocketVenueRequests) {
	t.Helper()
	venue := new(websocketVenueRequests)
	server := httptest.NewTestServer(t, mockws.CurryWsMockUpgrader(t, venue.answer))
	server.Start()
	return "ws" + strings.TrimPrefix(server.URL, "http"), venue
}

// answer replies to a request as Hyperliquid does: a pong to a ping, the canonical acknowledgement to a subscription
// request and the fixture answer to a post; it records every request but pings, which the connections send on a timer
func (v *websocketVenueRequests) answer(_ testing.TB, msg []byte, conn *gws.Conn) error {
	var req websocketVenueRequest
	if err := json.Unmarshal(msg, &req); err != nil {
		return fmt.Errorf("%w: %s: %w", errWebsocketVenueRequest, msg, err)
	}
	if req.Method == "ping" {
		return conn.WriteMessage(gws.TextMessage, []byte(`{"channel":"pong"}`))
	}
	v.record(conn, msg)
	switch req.Method {
	case wsMethodSubscribe, wsMethodUnsubscribe:
		for _, frame := range acknowledge(msg) {
			if err := conn.WriteMessage(gws.TextMessage, []byte(frame)); err != nil {
				return err
			}
		}
		return nil
	case wsMethodPost:
		frame, answerErr := websocketPostAnswer(msg, &req)
		if err := conn.WriteMessage(gws.TextMessage, []byte(frame)); err != nil {
			return err
		}
		return answerErr
	default:
		return fmt.Errorf("%w: %s", errWebsocketVenueRequest, msg)
	}
}

// websocketPostAnswer returns the frame answering a post with its fixture answer; a post without one is answered with an
// error frame, so the request fails at once, and reported
func websocketPostAnswer(msg []byte, req *websocketVenueRequest) (string, error) {
	id := strconv.FormatUint(req.ID, 10)
	unanswered := `{"channel":"post","data":{"id":` + id + `,"response":{"type":"error","payload":"no fixture answer"}}}`
	fixtures, err := loadWebsocketPostFixtures()
	if err != nil {
		return unanswered, err
	}
	payload, err := websocketVenuePayload(&req.Request)
	if err != nil {
		return unanswered, err
	}
	for i := range fixtures {
		var answered map[string]any
		if err := json.Unmarshal(fixtures[i].Request.Payload, &answered); err != nil {
			return unanswered, err
		}
		if fixtures[i].Request.Type != req.Request.Type || !reflect.DeepEqual(answered, payload) {
			continue
		}
		if fixtures[i].ParseFailure {
			quoted, err := json.Marshal(wsErrorParseFailure + string(msg))
			return `{"channel":"error","data":` + string(quoted) + `}`, err
		}
		return `{"channel":"post","data":{"id":` + id + `,"response":` + string(fixtures[i].Response) + `}}`, nil
	}
	return unanswered, fmt.Errorf("%w: no fixture answer to %s", errWebsocketVenueRequest, msg)
}

// websocketVenuePayload decodes a post's payload to compare with the fixture payloads; a signed action's nonce and
// signature change with every request, so they are checked for presence and left out
func websocketVenuePayload(body *websocketVenuePostBody) (map[string]any, error) {
	var payload map[string]any
	if err := json.Unmarshal(body.Payload, &payload); err != nil {
		return nil, err
	}
	if body.Type != wsPostTypeAction {
		return payload, nil
	}
	nonce, _ := payload["nonce"].(float64)
	signature, _ := payload["signature"].(map[string]any)
	r, _ := signature["r"].(string)
	s, _ := signature["s"].(string)
	if nonce <= 0 || r == "" || s == "" || signature["v"] == nil {
		return nil, fmt.Errorf("%w: action without a nonce and signature", errWebsocketVenueRequest)
	}
	delete(payload, "nonce")
	delete(payload, "signature")
	return payload, nil
}
