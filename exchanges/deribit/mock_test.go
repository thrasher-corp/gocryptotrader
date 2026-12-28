//go:build !mock_test_off

// This will build unless build tag mock_test_off is parsed and will do mock testing
// using all tests in (exchange)_test.go
package deribit

import (
	"cmp"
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
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/mock"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
	"golang.org/x/time/rate"
)

const (
	// mockAccessToken is the access token the mock websocket authenticates a connection with
	mockAccessToken = "mock-access-token"
)

var errWebsocketVenueRequest = errors.New("unexpected request to the mock websocket")

var mockTests = true

// methodLimits holds the endpoint limit of each method that is not limited as a non-matching engine request
var methodLimits = map[string]request.EndpointLimit{
	"private/add_block_rfq_quote":            matchingEPL,
	"private/buy":                            matchingEPL,
	"private/cancel":                         matchingEPL,
	"private/cancel_all":                     matchingEPL,
	"private/cancel_all_block_rfq_quotes":    matchingEPL,
	"private/cancel_all_by_currency":         matchingEPL,
	"private/cancel_all_by_currency_pair":    matchingEPL,
	"private/cancel_all_by_instrument":       matchingEPL,
	"private/cancel_all_by_kind_or_type":     matchingEPL,
	"private/cancel_block_rfq_quote":         matchingEPL,
	"private/cancel_by_label":                matchingEPL,
	"private/cancel_quotes":                  matchingEPL,
	"private/close_position":                 matchingEPL,
	"private/edit":                           matchingEPL,
	"private/edit_block_rfq_quote":           matchingEPL,
	"private/edit_by_label":                  matchingEPL,
	"private/execute_block_trade":            matchingEPL,
	"private/get_transaction_log":            transactionLogEPL,
	"private/mass_quote":                     massQuoteEPL,
	"private/move_positions":                 movePositionsEPL,
	"private/sell":                           matchingEPL,
	"private/simulate_portfolio":             simulatePortfolioEPL,
	"private/subscribe":                      subscribeEPL,
	"private/verify_block_trade":             matchingEPL,
	"public/get_instruments":                 getInstrumentsEPL,
	"public/get_order_book":                  tickerOrderBookEPL,
	"public/get_order_book_by_instrument_id": tickerOrderBookEPL,
	"public/subscribe":                       subscribeEPL,
	"public/ticker":                          tickerOrderBookEPL,
}

func TestMain(m *testing.M) {
	e = new(Exchange)
	if err := setupMockExchange(e); err != nil {
		log.Fatal(err)
	}
	os.Exit(m.Run())
}

// setupMockExchange serves an exchange from testdata/http.json, whose public method responses are trimmed from live
// recordings and whose private method responses follow Deribit's documented examples, as no account has been recorded;
// any edits change the configuration the exchange is set up from
func setupMockExchange(ex *Exchange, edits ...func(*config.Exchange)) error {
	if err := testexch.SetupWithConfig(ex, func(exchCfg *config.Exchange) {
		// While other tests use the CPUs, the mock websocket's answer can take longer than the usual 7 seconds to arrive
		exchCfg.WebsocketResponseMaxLimit = time.Minute
		// It sends nothing by itself, so a connection whose test waits for a CPU could be taken for a lost one
		exchCfg.WebsocketTrafficTimeout = time.Hour
		for _, edit := range edits {
			edit(exchCfg)
		}
	}); err != nil {
		return err
	}
	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testClientID, Secret: testClientSecret})
	return testexch.MockHTTPInstance(ex)
}

// TestRecordingSkipsMockOnlySubtests checks the tests that send no request through e while it records: with the mock
// keys, those no recording runs and, unless canManipulateRealOrders permits them, those that change the account; without
// keys, every authenticated test, as in a keyless live run. With the mock keys, it also checks that TestChangeMarginModel
// records the replay's dry run. TestRecordingSkipsMockOnlySubtests runs serially, as it changes e, which other tests
// use, and the working directory
func TestRecordingSkipsMockOnlySubtests(t *testing.T) {
	notRecorded := map[string]func(*testing.T){
		"TestAuthenticate":                  TestAuthenticate,
		"TestCancelByLabel":                 TestCancelByLabel,
		"TestCancelOrder":                   TestCancelOrder,
		"TestCancelOrderByID":               TestCancelOrderByID,
		"TestChangeAPIKeyName":              TestChangeAPIKeyName,
		"TestChangeScopeInAPIKey":           TestChangeScopeInAPIKey,
		"TestChangeSubaccountName":          TestChangeSubaccountName,
		"TestCreateAPIKey":                  TestCreateAPIKey,
		"TestCreateSubaccount":              TestCreateSubaccount,
		"TestDisableAPIKey":                 TestDisableAPIKey,
		"TestEditAPIKey":                    TestEditAPIKey,
		"TestEditOrder":                     TestEditOrder,
		"TestEditOrderByLabel":              TestEditOrderByLabel,
		"TestEnableAPIKey":                  TestEnableAPIKey,
		"TestExchangeToken":                 TestExchangeToken,
		"TestForkToken":                     TestForkToken,
		"TestGetAccessLog":                  TestGetAccessLog,
		"TestGetSubaccounts":                TestGetSubaccounts,
		"TestInvalidateBlockTradeSignature": TestInvalidateBlockTradeSignature,
		"TestListAPIKeys":                   TestListAPIKeys,
		"TestListCustodyAccounts":           TestListCustodyAccounts,
		"TestModifyOrder":                   TestModifyOrder,
		"TestRemoveAPIKey":                  TestRemoveAPIKey,
		"TestResetAPIKey":                   TestResetAPIKey,
		"TestToggleSubaccountLogin":         TestToggleSubaccountLogin,
		"TestVerifyBlockTrade":              TestVerifyBlockTrade,
	}
	accountChanges := map[string]func(*testing.T){
		"TestAcceptBlockRFQ":                          TestAcceptBlockRFQ,
		"TestAddBlockRFQQuote":                        TestAddBlockRFQQuote,
		"TestAddToAddressBook":                        TestAddToAddressBook,
		"TestApproveBlockTrade":                       TestApproveBlockTrade,
		"TestBuy":                                     TestBuy,
		"TestCancelAll":                               TestCancelAll,
		"TestCancelAllBlockRFQQuotes":                 TestCancelAllBlockRFQQuotes,
		"TestCancelAllByCurrency":                     TestCancelAllByCurrency,
		"TestCancelAllByCurrencyPair":                 TestCancelAllByCurrencyPair,
		"TestCancelAllByInstrument":                   TestCancelAllByInstrument,
		"TestCancelAllByKindOrType":                   TestCancelAllByKindOrType,
		"TestCancelAllOrders":                         TestCancelAllOrders,
		"TestCancelBlockRFQ":                          TestCancelBlockRFQ,
		"TestCancelBlockRFQQuote":                     TestCancelBlockRFQQuote,
		"TestCancelBlockRFQTrigger":                   TestCancelBlockRFQTrigger,
		"TestCancelQuotes":                            TestCancelQuotes,
		"TestCancelTransferByID":                      TestCancelTransferByID,
		"TestCancelWithdrawal":                        TestCancelWithdrawal,
		"TestClosePosition":                           TestClosePosition,
		"TestCreateBlockRFQ":                          TestCreateBlockRFQ,
		"TestCreateCombo":                             TestCreateCombo,
		"TestCreateDepositAddress":                    TestCreateDepositAddress,
		"TestDeleteAddressBeneficiary":                TestDeleteAddressBeneficiary,
		"TestDeleteMember":                            TestDeleteMember,
		"TestDisableCancelOnDisconnect":               TestDisableCancelOnDisconnect,
		"TestEditBlockRFQQuote":                       TestEditBlockRFQQuote,
		"TestEnableAffiliateProgram":                  TestEnableAffiliateProgram,
		"TestEnableCancelOnDisconnect":                TestEnableCancelOnDisconnect,
		"TestExecuteBlockTrade":                       TestExecuteBlockTrade,
		"TestMovePositions":                           TestMovePositions,
		"TestRejectBlockTrade":                        TestRejectBlockTrade,
		"TestRemoveFromAddressBook":                   TestRemoveFromAddressBook,
		"TestRemoveSubaccount":                        TestRemoveSubaccount,
		"TestResetMarketMakerProtection":              TestResetMarketMakerProtection,
		"TestSaveAddressBeneficiary":                  TestSaveAddressBeneficiary,
		"TestSell":                                    TestSell,
		"TestSetAddressRequiresSecurityKey":           TestSetAddressRequiresSecurityKey,
		"TestSetAnnouncementAsRead":                   TestSetAnnouncementAsRead,
		"TestSetClearanceOriginator":                  TestSetClearanceOriginator,
		"TestSetCoinbaseSubaccountWithdrawalsAllowed": TestSetCoinbaseSubaccountWithdrawalsAllowed,
		"TestSetDisabledTradingProducts":              TestSetDisabledTradingProducts,
		"TestSetEmailForSubaccount":                   TestSetEmailForSubaccount,
		"TestSetEmailLanguage":                        TestSetEmailLanguage,
		"TestSetMarketMakerProtectionConfig":          TestSetMarketMakerProtectionConfig,
		"TestSetMember":                               TestSetMember,
		"TestSetSelfTradingConfig":                    TestSetSelfTradingConfig,
		"TestSubmitOrder":                             TestSubmitOrder,
		"TestSubmitTransferBetweenSubaccounts":        TestSubmitTransferBetweenSubaccounts,
		"TestSubmitTransferToSubaccount":              TestSubmitTransferToSubaccount,
		"TestSubmitTransferToUser":                    TestSubmitTransferToUser,
		"TestToggleNotificationsFromSubaccount":       TestToggleNotificationsFromSubaccount,
		"TestUpdateInAddressBook":                     TestUpdateInAddressBook,
		"TestWithdraw":                                TestWithdraw,
		"TestWithdrawCryptocurrencyFunds":             TestWithdrawCryptocurrencyFunds,
	}
	authenticatedReads := map[string]func(*testing.T){
		"TestChangeMarginModel":                           TestChangeMarginModel,
		"TestCoinbaseEstimateWithdrawalFee":               TestCoinbaseEstimateWithdrawalFee,
		"TestGetAccountCurrencies":                        TestGetAccountCurrencies,
		"TestGetAccountFundingHistory":                    TestGetAccountFundingHistory,
		"TestGetAccountSummaries":                         TestGetAccountSummaries,
		"TestGetAccountSummary":                           TestGetAccountSummary,
		"TestGetActiveOrders":                             TestGetActiveOrders,
		"TestGetAddressBeneficiary":                       TestGetAddressBeneficiary,
		"TestGetAddressBook":                              TestGetAddressBook,
		"TestGetAffiliateProgramInfo":                     TestGetAffiliateProgramInfo,
		"TestGetBlockRFQMakers":                           TestGetBlockRFQMakers,
		"TestGetBlockRFQQuotes":                           TestGetBlockRFQQuotes,
		"TestGetBlockRFQUserInfo":                         TestGetBlockRFQUserInfo,
		"TestGetBlockRFQs":                                TestGetBlockRFQs,
		"TestGetBlockTrade":                               TestGetBlockTrade,
		"TestGetBlockTradeRequests":                       TestGetBlockTradeRequests,
		"TestGetBlockTrades":                              TestGetBlockTrades,
		"TestGetBrokerClients":                            TestGetBrokerClients,
		"TestGetBrokerTradeRequests":                      TestGetBrokerTradeRequests,
		"TestGetBrokerTrades":                             TestGetBrokerTrades,
		"TestGetCancelOnDisconnect":                       TestGetCancelOnDisconnect,
		"TestGetCoinbaseTransferNetworkID":                TestGetCoinbaseTransferNetworkID,
		"TestGetCurrentDepositAddress":                    TestGetCurrentDepositAddress,
		"TestGetDepositAddress":                           TestGetDepositAddress,
		"TestGetDeposits":                                 TestGetDeposits,
		"TestGetEmailLanguage":                            TestGetEmailLanguage,
		"TestGetFuturesPositionSummary":                   TestGetFuturesPositionSummary,
		"TestGetLegPrices":                                TestGetLegPrices,
		"TestGetLiquiditySupportProgramParticipantConfig": TestGetLiquiditySupportProgramParticipantConfig,
		"TestGetLiquiditySupportProgramParticipants":      TestGetLiquiditySupportProgramParticipants,
		"TestGetLiquiditySupportProgramParticipantsUsage": TestGetLiquiditySupportProgramParticipantsUsage,
		"TestGetLiquiditySupportProgramUsage":             TestGetLiquiditySupportProgramUsage,
		"TestGetMargins":                                  TestGetMargins,
		"TestGetMarketMakerProtectionConfig":              TestGetMarketMakerProtectionConfig,
		"TestGetMarketMakerProtectionStatus":              TestGetMarketMakerProtectionStatus,
		"TestGetMembers":                                  TestGetMembers,
		"TestGetNewAnnouncements":                         TestGetNewAnnouncements,
		"TestGetOpenOrders":                               TestGetOpenOrders,
		"TestGetOpenOrdersByCurrency":                     TestGetOpenOrdersByCurrency,
		"TestGetOpenOrdersByInstrument":                   TestGetOpenOrdersByInstrument,
		"TestGetOpenOrdersByLabel":                        TestGetOpenOrdersByLabel,
		"TestGetOrderHistory":                             TestGetOrderHistory,
		"TestGetOrderHistoryByCurrency":                   TestGetOrderHistoryByCurrency,
		"TestGetOrderHistoryByInstrument":                 TestGetOrderHistoryByInstrument,
		"TestGetOrderInfo":                                TestGetOrderInfo,
		"TestGetOrderMarginByIDs":                         TestGetOrderMarginByIDs,
		"TestGetOrderState":                               TestGetOrderState,
		"TestGetOrderStateByLabel":                        TestGetOrderStateByLabel,
		"TestGetPosition":                                 TestGetPosition,
		"TestGetPositions":                                TestGetPositions,
		"TestGetRewardEligibility":                        TestGetRewardEligibility,
		"TestGetSettlementHistoryByCurrency":              TestGetSettlementHistoryByCurrency,
		"TestGetSettlementHistoryByInstrument":            TestGetSettlementHistoryByInstrument,
		"TestGetSubaccountsDetails":                       TestGetSubaccountsDetails,
		"TestGetTransactionLog":                           TestGetTransactionLog,
		"TestGetTransfers":                                TestGetTransfers,
		"TestGetTriggerOrderHistory":                      TestGetTriggerOrderHistory,
		"TestGetUserLocks":                                TestGetUserLocks,
		"TestGetUserTradesByCurrency":                     TestGetUserTradesByCurrency,
		"TestGetUserTradesByCurrencyAndTime":              TestGetUserTradesByCurrencyAndTime,
		"TestGetUserTradesByInstrument":                   TestGetUserTradesByInstrument,
		"TestGetUserTradesByInstrumentAndTime":            TestGetUserTradesByInstrumentAndTime,
		"TestGetUserTradesByOrder":                        TestGetUserTradesByOrder,
		"TestGetWithdrawals":                              TestGetWithdrawals,
		"TestGetWithdrawalsHistory":                       TestGetWithdrawalsHistory,
		"TestListAddressBeneficiaries":                    TestListAddressBeneficiaries,
		"TestPMESimulate":                                 TestPMESimulate,
		"TestSendAuthenticatedHTTPRequest":                TestSendAuthenticatedHTTPRequest,
		"TestSimulateBlockTrade":                          TestSimulateBlockTrade,
		"TestSimulatePortfolio":                           TestSimulatePortfolio,
	}
	t.Run("with the mock keys", func(t *testing.T) {
		tests := maps.Clone(notRecorded)
		// The mock keys pass the credential check, so only canManipulateRealOrders stops the account changes
		if !canManipulateRealOrders {
			maps.Copy(tests, accountChanges)
		}
		assert.Empty(t, testexch.RequestsWhileRecording(t, e, tests), "These tests should send no request through e while it records with the mock keys")
	})
	t.Run("with the mock keys the margin model dry run is recorded", func(t *testing.T) {
		var (
			mu     sync.Mutex
			sent   []string
			bodies [][]byte
		)
		serveREST(t, e, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			assert.NoError(t, err, "Reading the request body should not error")
			mu.Lock()
			sent = append(sent, r.Method+" "+r.URL.Path)
			bodies = append(bodies, body)
			mu.Unlock()
			_, err = w.Write([]byte(`{"jsonrpc":"2.0","result":[{"currency":"btc"}]}`))
			assert.NoError(t, err, "Writing the response should not error")
		}))
		e.HTTPRecording = true
		t.Cleanup(func() {
			e.HTTPRecording = false
			assert.NoError(t, testexch.MockHTTPInstance(e), "MockHTTPInstance should reinstall the mock HTTP client")
		})

		// The recorder finds its fixture and exclusions from the working directory, so it records into a copy of that
		// layout rather than into the package's own fixture
		exclusions, err := os.ReadFile(filepath.Join(mock.DefaultDirectory, "exclusion.json"))
		require.NoError(t, err, "ReadFile must read the recorder's exclusions")
		dir := filepath.Join(t.TempDir(), "exchanges", "deribit")
		require.NoError(t, os.MkdirAll(filepath.Join(dir, mock.DefaultDirectory), 0o755), "MkdirAll must create the exclusions directory")
		require.NoError(t, os.WriteFile(filepath.Join(dir, mock.DefaultDirectory, "exclusion.json"), exclusions, 0o600), "WriteFile must copy the recorder's exclusions")
		recording := filepath.Join(dir, "testdata", "http.json")
		require.NoError(t, os.MkdirAll(filepath.Dir(recording), 0o755), "MkdirAll must create the recording directory")
		require.NoError(t, os.WriteFile(recording, []byte(`{"routes":{}}`), 0o600), "WriteFile must create the recording")
		t.Chdir(dir)

		t.Run("while recording", func(t *testing.T) {
			t.Run("TestChangeMarginModel", TestChangeMarginModel)
		})
		mu.Lock()
		defer mu.Unlock()
		require.Equal(t, []string{http.MethodPost + " /api/v2/private/change_margin_model"}, sent, "TestChangeMarginModel must send one margin model request while e records with the mock keys")
		var req struct {
			Params json.RawMessage `json:"params"`
		}
		require.NoError(t, json.Unmarshal(bodies[0], &req), "Unmarshal must not error")
		exp, err := json.Marshal(testChangeMarginModelRequest())
		require.NoError(t, err, "Marshal must not error")
		assert.JSONEq(t, string(exp), string(req.Params), "TestChangeMarginModel should send the replay's dry run")
		contents, err := os.ReadFile(recording)
		require.NoError(t, err, "ReadFile must read the recording")
		var recorded mock.VCRMock
		require.NoError(t, json.Unmarshal(contents, &recorded), "Unmarshal must not error")
		assert.Len(t, recorded.Routes["/api/v2/private/change_margin_model"][http.MethodPost], 1, "The recording should hold the dry run's reply")
	})
	t.Run("without keys", func(t *testing.T) {
		creds := e.GetDefaultCredentials()
		e.SetCredentials(nil)
		t.Cleanup(func() { e.SetCredentials(creds) })
		tests := maps.Clone(notRecorded)
		maps.Copy(tests, accountChanges)
		maps.Copy(tests, authenticatedReads)
		assert.Empty(t, testexch.RequestsWhileRecording(t, e, tests), "These tests should send no request through e while it records without keys")
	})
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

// newWebsocketTestExchange returns a mock exchange named after the test whose websocket is connected to a new mock of
// Deribit's websocket and authenticated, and the requests the mock receives
func newWebsocketTestExchange(t *testing.T) (*Exchange, *websocketVenue) {
	t.Helper()
	ex, venue := connectWebsocketTestExchange(t, true, nil)
	require.True(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "the mock websocket must authenticate the connections")
	return ex, venue
}

// newDedicatedWebsocketTestExchange returns an authenticated mock exchange connected with the subscriptions given, as
// each mock exchange has a mock of Deribit's websocket of its own
func newDedicatedWebsocketTestExchange(t *testing.T, subs subscription.List) (*Exchange, *websocketVenue) {
	t.Helper()
	return connectWebsocketTestExchange(t, true, subs)
}

// newUnauthenticatedWebsocketTestExchange returns a mock exchange named after the test whose websocket is connected to
// a new mock of Deribit's websocket without authenticated websocket support, so it does not authenticate, and the
// requests the mock receives
func newUnauthenticatedWebsocketTestExchange(t *testing.T) (*Exchange, *websocketVenue) {
	t.Helper()
	ex, venue := connectWebsocketTestExchange(t, false, nil)
	require.False(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "the connections must not be authenticated")
	return ex, venue
}

// connectWebsocketTestExchange returns a mock exchange named after the test whose websocket is connected to a new mock
// of Deribit's websocket, with authenticated websocket support if authenticated is set, so its connections log in when
// they connect, and the requests the mock receives. Without subscriptions the manager connects the request connection
// and one subscription connection; with them it spreads them over subscription connections itself, recording each
// against its connection, as a flush expects. Each connection has asked for heartbeats by the time it returns. Any edits
// change the configuration the exchange is set up from
func connectWebsocketTestExchange(t *testing.T, authenticated bool, subs subscription.List, edits ...func(*config.Exchange)) (*Exchange, *websocketVenue) {
	t.Helper()
	url, venue := startWebsocketVenue(t)
	ex := new(Exchange)
	require.NoError(t, setupMockExchange(ex, edits...), "setupMockExchange must not error")
	ex.Name = t.Name()
	venue.checkLimits(t, ex)
	require.NoError(t, ex.Websocket.SetAllConnectionURLs(url), "SetAllConnectionURLs must not error")
	ex.Features.Subscriptions = subs
	if subs == nil {
		ex.Features.Subscriptions = subscription.List{}
		ex.Websocket.SetSubscriptionsNotRequired()
	}
	ex.API.AuthenticatedWebsocketSupport = authenticated
	ex.Websocket.SetCanUseAuthenticatedEndpoints(authenticated)
	// Registered first, as a failed connect still starts the connection monitor, which only stops once the websocket is
	// disabled
	t.Cleanup(func() {
		// Disabling stops the connection monitor, which would otherwise redial the mock after the test, and which may then
		// shut the connection down first
		assert.NoError(t, ex.Websocket.Disable(), "Disable should not error")
		if err := ex.Websocket.Shutdown(); err != nil {
			assert.ErrorIs(t, err, websocket.ErrNotConnected, "Shutdown should only fail when the connection monitor has shut the connection down first")
		}
	})
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must connect to the mock websocket")
	require.Eventually(t, func() bool {
		return len(venue.received("public/set_heartbeat")) == venue.connectionCount()
	}, time.Minute, time.Millisecond, "each connection must ask for heartbeats")
	return ex, venue
}

// websocketVenue is a mock of Deribit's websocket, which answers requests as Deribit does and records them, numbering
// each connection in the order it is dialled; the manager dials the request connection first
type websocketVenue struct {
	mu          sync.Mutex
	connections int
	requests    []websocketVenueRequest
	// refusals counts the requests of each subscription method still to be refused
	refusals map[string]int
	// delays holds how long the mock waits to answer the next request of a method, answering others meanwhile
	delays map[string]time.Duration
	// gates holds the gate the mock waits on before answering the next request of a method, answering others meanwhile
	gates map[string]chan struct{}
	// notices holds the notification the mock sends ahead of its answer to the next request of a method
	notices map[string][]byte
	// retries counts the requests of each method still to be answered with Deribit's code 10040, which asks for a retry
	retries map[string]int
	// answers holds the response bodies the mock answers the next requests of a method with, in turn, in place of its
	// usual answer
	answers map[string][]string
	// arrival runs with the method of each request as it arrives, before the mock answers it
	arrival func(string)
	// conns holds each connection by its number, once it has sent a request
	conns map[int]*gws.Conn
	// writeMu serialises the mock's writes, which a delayed answer makes from its own goroutine
	writeMu sync.Mutex
}

// venueAnswering holds how the mock answers a request
type venueAnswering struct {
	// refused and retry answer a request with no channels acknowledged or Deribit's code 10040, and body with a response
	// body set by answerNext
	refused, retry bool
	body           json.RawMessage
	// delay keeps the answer back for a time and hold until a gate closes, and notice is sent ahead of it
	delay  time.Duration
	hold   <-chan struct{}
	notice []byte
	// arrival runs before the request is answered
	arrival func(string)
}

// restReporter records the Deribit method of each REST request that gets a response, as a requester's reporter
type restReporter struct {
	mu      sync.Mutex
	methods []string
}

// Latency records the method at the end of a request's path
func (r *restReporter) Latency(_, _, path string, _ time.Duration) {
	_, method, _ := strings.Cut(path, apiPath)
	method, _, _ = strings.Cut(method, "?")
	r.mu.Lock()
	defer r.mu.Unlock()
	r.methods = append(r.methods, method)
}

// checkLimits gives ex endpoint limits that count the requests they admit, and checks when the test ends that each limit
// admitted at least its own methods' requests, over REST and to the mock, unless the test has given ex other limits to
// check. A limit can admit more, such as a request cancelled before it is sent
func (v *websocketVenue) checkLimits(t *testing.T, ex *Exchange) {
	t.Helper()
	const capacity = 1000
	limiters := make(map[request.EndpointLimit]*rate.Limiter, len(rateLimits))
	limits := make(request.RateLimitDefinitions, len(rateLimits))
	for key := range rateLimits {
		epl, ok := key.(request.EndpointLimit)
		require.Truef(t, ok, "rateLimits must key its limits by endpoint limit, not %T", key)
		limiters[epl] = rate.NewLimiter(rate.Every(time.Hour), capacity)
		limits[epl] = request.GetRateLimiterWithWeight(limiters[epl], 1)
	}
	overREST := new(restReporter)
	request.WithLimiter(limits)(ex.Requester)
	request.WithReporter(overREST)(ex.Requester)
	require.NoError(t, ex.EnableRateLimiter(), "EnableRateLimiter must not error")
	requester := ex.Requester
	t.Cleanup(func() {
		if ex.Requester != requester {
			return
		}
		sent := make(map[request.EndpointLimit]int)
		overREST.mu.Lock()
		for _, method := range overREST.methods {
			sent[cmp.Or(methodLimits[method], nonMatchingEPL)]++
		}
		overREST.mu.Unlock()
		v.mu.Lock()
		for i := range v.requests {
			sent[cmp.Or(methodLimits[v.requests[i].Method], nonMatchingEPL)]++
		}
		v.mu.Unlock()
		admitted := make(map[request.EndpointLimit]int, len(limiters))
		for epl, limiter := range limiters {
			admitted[epl] = capacity - int(limiter.Tokens())
		}
		// A request under the ticker and order book limit is charged to the non-matching engine limit too. Left in, that
		// charge would hide another method's request sent under the ticker and order book limit by mistake
		admitted[nonMatchingEPL] -= admitted[tickerOrderBookEPL]
		for epl, n := range sent {
			assert.GreaterOrEqualf(t, admitted[epl], n, "endpoint limit %d should have admitted each request of its methods", epl)
		}
	})
}

// push has the mock send a message on a connection, numbered as receivedOn numbers them, as Deribit sends a
// notification or heartbeat
func (v *websocketVenue) push(t *testing.T, connection int, msg []byte) {
	t.Helper()
	v.mu.Lock()
	conn := v.conns[connection]
	v.mu.Unlock()
	require.NotNilf(t, conn, "the mock must have received a request on connection %d", connection)
	v.writeMu.Lock()
	defer v.writeMu.Unlock()
	require.NoErrorf(t, conn.WriteMessage(gws.TextMessage, msg), "WriteMessage must not error on connection %d", connection)
}

// drop has the mock close a connection, numbered as receivedOn numbers them, as Deribit closes a connection it drops
func (v *websocketVenue) drop(t *testing.T, connection int) {
	t.Helper()
	v.mu.Lock()
	conn := v.conns[connection]
	v.mu.Unlock()
	require.NotNilf(t, conn, "the mock must have received a request on connection %d", connection)
	require.NoErrorf(t, conn.Close(), "Close must not error on connection %d", connection)
}

// write sends a message on a connection. An error is left to the exchange to notice, as one closing the connection
// while the mock answers, as it does when a test ends, fails the write
func (v *websocketVenue) write(conn *gws.Conn, msg []byte) {
	v.writeMu.Lock()
	defer v.writeMu.Unlock()
	_ = conn.WriteMessage(gws.TextMessage, msg)
}

// answerNext has the mock answer the next requests of a method with response bodies in turn, each holding its result or
// error; an empty one leaves its request the usual answer
func (v *websocketVenue) answerNext(method string, bodies ...string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.answers == nil {
		v.answers = make(map[string][]string)
	}
	v.answers[method] = bodies
}

// onArrival has the mock run a function with the method of each request as it arrives, before answering it
func (v *websocketVenue) onArrival(arrival func(string)) {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.arrival = arrival
}

// delayNext has the mock answer the next request of a method only after a delay, answering any request it receives
// meanwhile first
func (v *websocketVenue) delayNext(method string, delay time.Duration) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.delays == nil {
		v.delays = make(map[string]time.Duration)
	}
	v.delays[method] = delay
}

// holdNext has the mock answer the next request of a method only once the returned function is called, answering other
// requests meanwhile as usual; the test's cleanup calls it too, so an answer held is never left waiting
func (v *websocketVenue) holdNext(t *testing.T, method string) func() {
	t.Helper()
	gate := make(chan struct{})
	release := sync.OnceFunc(func() { close(gate) })
	t.Cleanup(release)
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.gates == nil {
		v.gates = make(map[string]chan struct{})
	}
	v.gates[method] = gate
	return release
}

// notifyBeforeNext has the mock send a notification ahead of its answer to the next request of a method, as Deribit
// sends one it had sent already before answering
func (v *websocketVenue) notifyBeforeNext(method string, notice []byte) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.notices == nil {
		v.notices = make(map[string][]byte)
	}
	v.notices[method] = notice
}

// refuse has the mock refuse the next count requests of a subscription method, acknowledging none of their channels as
// Deribit acknowledges no channel it does not subscribe or unsubscribe
func (v *websocketVenue) refuse(method string, count int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.refusals == nil {
		v.refusals = make(map[string]int)
	}
	v.refusals[method] = count
}

// retryNext has the mock answer the next count requests of a method with Deribit's code 10040, as Deribit answers a
// request it could not process yet
func (v *websocketVenue) retryNext(method string, count int) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.retries == nil {
		v.retries = make(map[string]int)
	}
	v.retries[method] = count
}

// requestCount returns the number of requests received on every connection, of every method
func (v *websocketVenue) requestCount() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return len(v.requests)
}

// sentSince returns the method and params of each request received after the first count, in arrival order
func (v *websocketVenue) sentSince(count int) []string {
	v.mu.Lock()
	defer v.mu.Unlock()
	sent := make([]string, 0, len(v.requests)-count)
	for i := range v.requests[count:] {
		sent = append(sent, v.requests[count+i].Method+" "+string(v.requests[count+i].Params))
	}
	return sent
}

// received returns the requests received for a method on every connection, in arrival order
func (v *websocketVenue) received(method string) []websocketVenueRequest {
	return v.receivedOn(0, method)
}

// receivedOn returns the requests received for a method on a connection, numbered from 1 in the order the connections
// were dialled, or on every connection for 0, in arrival order
func (v *websocketVenue) receivedOn(connection int, method string) []websocketVenueRequest {
	v.mu.Lock()
	defer v.mu.Unlock()
	var requests []websocketVenueRequest
	for i := range v.requests {
		if v.requests[i].Method == method && (connection == 0 || v.requests[i].connection == connection) {
			requests = append(requests, v.requests[i])
		}
	}
	return requests
}

// connectionCount returns how many connections have been dialled
func (v *websocketVenue) connectionCount() int {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.connections
}

// startWebsocketVenue starts a mock of Deribit's websocket and returns its URL and the requests it receives; it listens
// on loopback, as the exchange dials with a plain dialer that cannot reach the in-memory network
func startWebsocketVenue(t *testing.T) (string, *websocketVenue) {
	t.Helper()
	venue := new(websocketVenue)
	server := httptest.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// Another program can send its own requests to a port this server has taken over
		if !gws.IsWebSocketUpgrade(r) {
			http.NotFound(w, r)
			return
		}
		// Numbered before the upgrade is answered, so the number follows the order the connections are dialled in
		venue.mu.Lock()
		venue.connections++
		connection := venue.connections
		venue.mu.Unlock()
		mockws.WsMockUpgrader(t, w, r, func(_ testing.TB, msg []byte, conn *gws.Conn) error {
			return venue.answer(connection, msg, conn)
		})
	}))
	server.Start()
	return "ws" + strings.TrimPrefix(server.URL, "http"), venue
}

// record keeps a request the mock received and the connection it arrived on, and returns how to answer it
func (v *websocketVenue) record(req *websocketVenueRequest, conn *gws.Conn) venueAnswering {
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.conns == nil {
		v.conns = make(map[int]*gws.Conn)
	}
	v.conns[req.connection] = conn
	v.requests = append(v.requests, *req)
	answering := venueAnswering{arrival: v.arrival}
	if v.retries[req.Method] > 0 {
		v.retries[req.Method]--
		answering.retry = true
	}
	if bodies := v.answers[req.Method]; len(bodies) != 0 {
		answering.body, v.answers[req.Method] = json.RawMessage(bodies[0]), bodies[1:]
	}
	answering.delay = v.delays[req.Method]
	delete(v.delays, req.Method)
	if gate, ok := v.gates[req.Method]; ok {
		answering.hold = gate
		delete(v.gates, req.Method)
	}
	answering.notice = v.notices[req.Method]
	delete(v.notices, req.Method)
	if v.refusals[req.Method] > 0 {
		v.refusals[req.Method]--
		answering.refused = true
	}
	return answering
}

// answer replies to a request a connection sent as Deribit does: it authenticates a client signature of the test client
// ID and rejects any other, acknowledges every channel of a subscription request unless told to refuse it and answers
// any other request with the testdata/http.json response recorded for the same method and params; a request without
// one is answered with an error, so the request fails at once, and reported
func (v *websocketVenue) answer(connection int, msg []byte, conn *gws.Conn) error {
	var req websocketVenueRequest
	if err := json.Unmarshal(msg, &req); err != nil {
		return fmt.Errorf("%w: %s: %w", errWebsocketVenueRequest, msg, err)
	}
	req.connection = connection
	answering := v.record(&req, conn)
	if answering.arrival != nil {
		answering.arrival(req.Method)
	}
	if req.Method == "private/logout" {
		return conn.Close()
	}
	if answering.notice != nil {
		v.write(conn, answering.notice)
	}
	result, answerErr := websocketVenueResult(&req)
	switch {
	case len(answering.body) != 0:
		result, answerErr = answering.body, nil
	case answerErr != nil:
		result = json.RawMessage(`{"error":{"code":-32601,"message":"no mock response"}}`)
	case answering.refused:
		result = json.RawMessage(`{"result":[]}`)
	case answering.retry:
		result = json.RawMessage(retryReply)
	}
	frame, err := websocketVenueFrame(req.ID, result)
	if err != nil {
		return err
	}
	if delay, hold := answering.delay, answering.hold; delay > 0 || hold != nil {
		go func() {
			if hold != nil {
				<-hold
			}
			time.Sleep(delay)
			v.write(conn, frame)
		}()
		return answerErr
	}
	v.write(conn, frame)
	return answerErr
}

// websocketVenueResult returns the response body answering a request, holding its result or error
func websocketVenueResult(req *websocketVenueRequest) (json.RawMessage, error) {
	if req.JSONRPC != "2.0" {
		return nil, fmt.Errorf("%w: %s names the JSON-RPC version %q", errWebsocketVenueRequest, req.Method, req.JSONRPC)
	}
	switch req.Method {
	case "public/auth":
		var params AuthenticateRequest
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return nil, err
		}
		if params.GrantType != GrantTypeClientSignature {
			break
		}
		if params.ClientID != testClientID || params.Signature == "" {
			return json.RawMessage(`{"error":{"code":13004,"message":"invalid_credentials"}}`), nil
		}
		return json.RawMessage(`{"result":{"access_token":"` + mockAccessToken + `","expires_in":31536000,"refresh_token":"mock-refresh-token","scope":"connection mainaccount","enabled_features":[],"token_type":"bearer"}}`), nil
	case "public/subscribe", "private/subscribe", "public/unsubscribe", "private/unsubscribe":
		var params SubscriptionRequest
		if err := json.Unmarshal(req.Params, &params); err != nil {
			return nil, err
		}
		// Deribit leaves out of its acknowledgement a channel it does not subscribe, which tests name as such
		params.Channels = slices.DeleteFunc(params.Channels, func(channel string) bool {
			return strings.Contains(channel, unacknowledgedChannel)
		})
		channels, err := json.Marshal(params.Channels)
		if err != nil {
			return nil, err
		}
		return json.RawMessage(`{"result":` + string(channels) + `}`), nil
	}
	return recordedResponse(req.Method, req.Params)
}

// websocketVenueFrame returns the frame answering a request with its ID and a response body's result or error
func websocketVenueFrame(id int64, body json.RawMessage) ([]byte, error) {
	var response map[string]json.RawMessage
	if err := json.Unmarshal(body, &response); err != nil {
		return nil, err
	}
	frame := map[string]json.RawMessage{"jsonrpc": json.RawMessage(`"2.0"`)}
	if id != 0 {
		frame["id"] = json.RawMessage(strconv.FormatInt(id, 10))
	}
	for _, field := range []string{"result", "error"} {
		if value, ok := response[field]; ok {
			frame[field] = value
		}
	}
	return json.Marshal(frame)
}

// recordedResponses holds the recorded responses of testdata/http.json by method
var recordedResponses = sync.OnceValues(func() (map[string][]mock.HTTPResponse, error) {
	raw, err := os.ReadFile("testdata/http.json")
	if err != nil {
		return nil, err
	}
	var vcr mock.VCRMock
	if err := json.Unmarshal(raw, &vcr); err != nil {
		return nil, err
	}
	responses := make(map[string][]mock.HTTPResponse, len(vcr.Routes))
	for path, methods := range vcr.Routes {
		responses[strings.TrimPrefix(path, apiPath)] = methods["POST"]
	}
	return responses, nil
})

// recordedResponse returns the response testdata/http.json records for a method and params
func recordedResponse(method string, params json.RawMessage) (json.RawMessage, error) {
	responses, err := recordedResponses()
	if err != nil {
		return nil, err
	}
	want, err := decodeParams(params)
	if err != nil {
		return nil, err
	}
	for _, response := range responses[method] {
		var body websocketVenueRequest
		if err := json.Unmarshal([]byte(response.BodyParams), &body); err != nil {
			return nil, err
		}
		recorded, err := decodeParams(body.Params)
		if err != nil {
			return nil, err
		}
		if reflect.DeepEqual(recorded, want) {
			return response.Data, nil
		}
	}
	return nil, fmt.Errorf("%w: no recorded response for %s %s", errWebsocketVenueRequest, method, params)
}

// decodeParams decodes params for comparison, treating absent params as empty
func decodeParams(params json.RawMessage) (map[string]any, error) {
	decoded := map[string]any{}
	if len(params) == 0 || string(params) == json.Null {
		return decoded, nil
	}
	return decoded, json.Unmarshal(params, &decoded)
}

// newRecordedReplyExchange returns ex, a stand-in answering each REST request with the response testdata/http.json
// records for its method and params, as e's requests are answered, and sent, which lists the method and params of each
// request ex received, in order, so a mocked case can check what a method sends as well as what it returns. A request
// without a recorded response fails the test and is answered with an error
func newRecordedReplyExchange(t *testing.T) (ex *Exchange, sent func() []string) {
	t.Helper()
	return newRequestListingExchange(t, func(method string, params json.RawMessage) string {
		reply, err := recordedResponse(method, params)
		if !assert.NoErrorf(t, err, "%s should be sent with params a response is recorded for", method) {
			return `{"jsonrpc":"2.0","error":{"code":-32601,"message":"no mock response"}}`
		}
		return string(reply)
	})
}
