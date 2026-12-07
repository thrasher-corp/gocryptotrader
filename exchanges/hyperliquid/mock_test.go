//go:build !mock_test_off

// This will build unless build tag mock_test_off is parsed and will do mock testing
// using all tests in (exchange)_test.go
package hyperliquid

import (
	"errors"
	"fmt"
	"log"
	"net/http/httptest"
	"os"
	"reflect"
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
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
)

var errWebsocketVenueRequest = errors.New("unexpected request to the mock websocket")

var mockTests = true

func TestMain(m *testing.M) {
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
	ex.API.AuthenticatedSupport = true
	ex.API.AuthenticatedWebsocketSupport = true
	ex.SetCredentials(&accounts.Credentials{Key: testAccountAddress, Secret: testPrivateKey})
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
// only canManipulateRealOrders skips the actions. The user-signed tests' own exchange records first and the websocket
// trade tests' own exchange last, while e does not, so a guard checking e instead fails the test. It runs serially, as
// recording changes the exchanges the tests share
func TestActionTestsSendNoRequestsWhileRecording(t *testing.T) {
	if canManipulateRealOrders {
		t.Skip("The action tests act while recording when canManipulateRealOrders is set")
	}
	destination, priorityIP, evmRecipient, vault := liveTransferDestination, liveGossipPriorityIP, liveEVMDataRecipient, liveVaultDepositAddress
	t.Cleanup(func() {
		liveTransferDestination, liveGossipPriorityIP, liveEVMDataRecipient, liveVaultDepositAddress = destination, priorityIP, evmRecipient, vault
	})
	// Set, so that a test whose live path needs one of them cannot skip for want of it in place of its guard
	liveTransferDestination, liveGossipPriorityIP, liveEVMDataRecipient, liveVaultDepositAddress = testOtherAddress, "192.0.2.10", testOtherAddress, testVaultAddress
	t.Run("user-signed exchange", func(t *testing.T) {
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
		sent := testexch.RequestsWhileRecording(t, e, map[string]func(*testing.T){
			"TestAgentSetUserAbstraction":        TestAgentSetUserAbstraction,
			"TestBidGossipPriority":              TestBidGossipPriority,
			"TestCancelAllOrders":                TestCancelAllOrders,
			"TestCancelBatchOrders":              TestCancelBatchOrders,
			"TestCancelOrder":                    TestCancelOrder,
			"TestCancelOrders":                   TestCancelOrders,
			"TestCancelOrdersByClientOrderID":    TestCancelOrdersByClientOrderID,
			"TestCancelTWAPOrder":                TestCancelTWAPOrder,
			"TestClaimRewards":                   TestClaimRewards,
			"TestInvalidatePendingNonce":         TestInvalidatePendingNonce,
			"TestMergeOutcome":                   TestMergeOutcome,
			"TestMergeQuestion":                  TestMergeQuestion,
			"TestModifyOrder":                    TestModifyOrder,
			"TestModifyOrders":                   TestModifyOrders,
			"TestModifySingleOrder":              TestModifySingleOrder,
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
		assert.Empty(t, sent, "The action tests should send no HTTP request through e while it records")
	})
	t.Run("websocket trade exchange", func(t *testing.T) {
		ex, venue := newVenueWebsocketTestExchange(t)
		require.True(t, sharedtestvalues.AreAPICredentialsSet(ex), "The websocket trade exchange must hold the mock keys")
		recordingVenueWebsocket.Store(&venueWebsocketTestExchange{exchange: ex, venue: venue})
		t.Cleanup(func() { recordingVenueWebsocket.Store(nil) })
		sent := testexch.RequestsWhileRecording(t, ex, map[string]func(*testing.T){
			"TestWebsocketAPICancelOrders":                TestWebsocketAPICancelOrders,
			"TestWebsocketAPICancelOrdersByClientOrderID": TestWebsocketAPICancelOrdersByClientOrderID,
			"TestWebsocketAPIModifyOrders":                TestWebsocketAPIModifyOrders,
			"TestWebsocketAPIModifySingleOrder":           TestWebsocketAPIModifySingleOrder,
			"TestWebsocketAPIPlaceOrders":                 TestWebsocketAPIPlaceOrders,
		})
		assert.Empty(t, sent, "The websocket trade tests should send no HTTP request through their exchange while it records")
		assert.Empty(t, venue.received(), "The websocket trade tests should send their mock websocket nothing while their exchange records")
	})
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
