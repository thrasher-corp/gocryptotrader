//go:build !mock_test_off

// This will build if build tag mock_test_off is not parsed and will try to mock
// all tests in _test.go
package okx

import (
	"log"
	"maps"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"golang.org/x/time/rate"
)

var mockTests = true

// mockRecordingTime is when the latest recorded responses were captured
var mockRecordingTime = time.Date(2026, time.December, 10, 14, 0, 0, 0, time.UTC)

func TestMain(m *testing.M) {
	// The recorded responses answer fixed windows, which the wrapper judges
	// against its clock, so the clock starts at their recording time instead
	// of the calendar's and runs from there
	started := time.Now()
	timeNow = func() time.Time { return mockRecordingTime.Add(time.Since(started)) }
	// Mock websockets dial local servers, which OKX's per IP connection pacing
	// would only queue behind each other across the package's parallel tests
	rateLimits[websocketConnectionEPL] = request.GetRateLimiterWithWeight(rate.NewLimiter(rate.Inf, 1), 1)
	// The trade processor empties the buffer the tests read on each tick
	trade.BufferProcessorIntervalTime = time.Hour
	e = new(Exchange)
	if err := testexch.Setup(e); err != nil {
		log.Fatalf("Okx Setup error: %s", err)
	}
	if err := testexch.MockHTTPInstance(e, "api/v5/"); err != nil {
		log.Fatalf("Okx MockHTTPInstance error: %s", err)
	}
	e.API.AuthenticatedSupport = true
	e.API.AuthenticatedWebsocketSupport = true
	e.SetCredentials(&accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret", ClientID: "mock-passphrase"})
	os.Exit(m.Run())
}

// TestRecordingSkipsAccountChanges checks that the tests a recording skips send no request through e while it records.
// With the mock setup's placeholder credentials, which pass the credential check as a recording's keys would, it runs
// the tests that skip every recording and, unless canManipulateRealOrders allows them, the tests whose requests need
// it: account changes, quotes and order and position checks. Without keys, whether it has no credentials or only a
// subaccount, it runs those and authenticated read tests, which a recording without keys skips as a live run does. It
// runs serially, as recording changes the exchange every test shares
func TestRecordingSkipsAccountChanges(t *testing.T) {
	// TestSetLeverage loads the pairs before its guard, and this test's transport refuses that request
	testexch.UpdatePairsOnce(t, e)
	alwaysSkipped := map[string]func(*testing.T){
		"TestCreateSignal":           TestCreateSignal,
		"TestCreateSubAccountAPIKey": TestCreateSubAccountAPIKey,
		"TestGetBillsHistoryArchive": TestGetBillsHistoryArchive,
		"TestGetMonthlyStatement":    TestGetMonthlyStatement,
		"TestGetSignals":             TestGetSignals,
		"TestGetSubAccountAPIKeys":   TestGetSubAccountAPIKeys,
		"TestResetSubAccountAPIKey":  TestResetSubAccountAPIKey,
	}
	permissionNeeded := map[string]func(*testing.T){
		"TestActivateFeature":                         TestActivateFeature,
		"TestActivateOption":                          TestActivateOption,
		"TestAddDCAInvestment":                        TestAddDCAInvestment,
		"TestAddDCAMargin":                            TestAddDCAMargin,
		"TestAddGridInvestment":                       TestAddGridInvestment,
		"TestAddRecurringBuyInvestment":               TestAddRecurringBuyInvestment,
		"TestAdjustDemoAccountBalance":                TestAdjustDemoAccountBalance,
		"TestAdjustFlexibleLoanCollateral":            TestAdjustFlexibleLoanCollateral,
		"TestAdjustGridMarginBalance":                 TestAdjustGridMarginBalance,
		"TestAdjustSignalBotMarginBalance":            TestAdjustSignalBotMarginBalance,
		"TestAmendAlgoOrder":                          TestAmendAlgoOrder,
		"TestAmendCopySettings":                       TestAmendCopySettings,
		"TestAmendDCAReinvestment":                    TestAmendDCAReinvestment,
		"TestAmendDCATakeProfit":                      TestAmendDCATakeProfit,
		"TestAmendGridAlgoOrder":                      TestAmendGridAlgoOrder,
		"TestAmendGridAlgoOrderBasicParameters":       TestAmendGridAlgoOrderBasicParameters,
		"TestAmendLeadingInstruments":                 TestAmendLeadingInstruments,
		"TestAmendMultipleOrders":                     TestAmendMultipleOrders,
		"TestAmendOrder":                              TestAmendOrder,
		"TestAmendProfitSharingRatio":                 TestAmendProfitSharingRatio,
		"TestAmendRecurringBuyAmount":                 TestAmendRecurringBuyAmount,
		"TestAmendRecurringBuyOrder":                  TestAmendRecurringBuyOrder,
		"TestAmendRecurringBuyPriceRange":             TestAmendRecurringBuyPriceRange,
		"TestAmendRecurringBuyTime":                   TestAmendRecurringBuyTime,
		"TestAmendSignalBotTakeProfitStopLoss":        TestAmendSignalBotTakeProfitStopLoss,
		"TestAmendSpotDCABasicParameters":             TestAmendSpotDCABasicParameters,
		"TestAmendSpreadOrder":                        TestAmendSpreadOrder,
		"TestApplyBillDetails":                        TestApplyBillDetails,
		"TestApplyForMonthlyStatement":                TestApplyForMonthlyStatement,
		"TestBorrowFlexibleLoan":                      TestBorrowFlexibleLoan,
		"TestCancelAlgoOrder":                         TestCancelAlgoOrder,
		"TestCancelAllDelayed":                        TestCancelAllDelayed,
		"TestCancelAllMMPOrders":                      TestCancelAllMMPOrders,
		"TestCancelAllOrders":                         TestCancelAllOrders,
		"TestCancelAllQuotes":                         TestCancelAllQuotes,
		"TestCancelAllQuotesAfterCountdown":           TestCancelAllQuotesAfterCountdown,
		"TestCancelAllRequestForQuotes":               TestCancelAllRequestForQuotes,
		"TestCancelAllSpreadOrders":                   TestCancelAllSpreadOrders,
		"TestCancelAllSpreadOrdersAfterCountdown":     TestCancelAllSpreadOrdersAfterCountdown,
		"TestCancelBatchOrders":                       TestCancelBatchOrders,
		"TestCancelClosePositionOrderForContractGrid": TestCancelClosePositionOrderForContractGrid,
		"TestCancelETHStakingRedemption":              TestCancelETHStakingRedemption,
		"TestCancelFiatWithdrawalOrder":               TestCancelFiatWithdrawalOrder,
		"TestCancelMultipleOrders":                    TestCancelMultipleOrders,
		"TestCancelMultipleQuotes":                    TestCancelMultipleQuotes,
		"TestCancelMultipleRequestForQuotes":          TestCancelMultipleRequestForQuotes,
		"TestCancelOnChainEarnPurchaseOrRedemption":   TestCancelOnChainEarnPurchaseOrRedemption,
		"TestCancelOrder":                             TestCancelOrder,
		"TestCancelQuote":                             TestCancelQuote,
		"TestCancelRequestForQuote":                   TestCancelRequestForQuote,
		"TestCancelSignalBotSubOrder":                 TestCancelSignalBotSubOrder,
		"TestCancelSignalBots":                        TestCancelSignalBots,
		"TestCancelSingleOrder":                       TestCancelSingleOrder,
		"TestCancelSpreadOrder":                       TestCancelSpreadOrder,
		"TestCancelWithdrawal":                        TestCancelWithdrawal,
		"TestChangePositionMargin":                    TestChangePositionMargin,
		"TestCloseLeadPosition":                       TestCloseLeadPosition,
		"TestClosePositionForContractGrid":            TestClosePositionForContractGrid,
		"TestClosePositions":                          TestClosePositions,
		"TestCloseSignalBotPosition":                  TestCloseSignalBotPosition,
		"TestConvertTrade":                            TestConvertTrade,
		"TestCopyGridAlgoOrder":                       TestCopyGridAlgoOrder,
		"TestCreateFiatWithdrawalOrder":               TestCreateFiatWithdrawalOrder,
		"TestCreateQuote":                             TestCreateQuote,
		"TestCreateRequestForQuote":                   TestCreateRequestForQuote,
		"TestCreateSignalBot":                         TestCreateSignalBot,
		"TestCreateSubAccount":                        TestCreateSubAccount,
		"TestDeleteSubAccountAPIKey":                  TestDeleteSubAccountAPIKey,
		"TestEstimateQuote":                           TestEstimateQuote,
		"TestExecuteQuote":                            TestExecuteQuote,
		"TestFundingTransfer":                         TestFundingTransfer,
		"TestGetBuySellQuote":                         TestGetBuySellQuote,
		"TestIncreaseDecreaseMargin":                  TestIncreaseDecreaseMargin,
		"TestInstantTriggerGridAlgoOrder":             TestInstantTriggerGridAlgoOrder,
		"TestManualBorrowOrRepay":                     TestManualBorrowOrRepay,
		"TestModifyOrder":                             TestModifyOrder,
		"TestMovePositions":                           TestMovePositions,
		"TestNewPositionBuilder":                      TestNewPositionBuilder,
		"TestPauseRecurringBuy":                       TestPauseRecurringBuy,
		"TestPlaceAlgoOrder":                          TestPlaceAlgoOrder,
		"TestPlaceBuySellTrade":                       TestPlaceBuySellTrade,
		"TestPlaceChaseAlgoOrder":                     TestPlaceChaseAlgoOrder,
		"TestPlaceDCAAlgoOrder":                       TestPlaceDCAAlgoOrder,
		"TestPlaceEasyConvert":                        TestPlaceEasyConvert,
		"TestPlaceGridAlgoOrder":                      TestPlaceGridAlgoOrder,
		"TestPlaceIcebergOrder":                       TestPlaceIcebergOrder,
		"TestPlaceLeadStopOrder":                      TestPlaceLeadStopOrder,
		"TestPlaceMultipleOrders":                     TestPlaceMultipleOrders,
		"TestPlaceOrder":                              TestPlaceOrder,
		"TestPlaceRecurringBuyOrder":                  TestPlaceRecurringBuyOrder,
		"TestPlaceSignalBotSubOrder":                  TestPlaceSignalBotSubOrder,
		"TestPlaceSpreadOrder":                        TestPlaceSpreadOrder,
		"TestPlaceStopOrder":                          TestPlaceStopOrder,
		"TestPlaceTWAPOrder":                          TestPlaceTWAPOrder,
		"TestPlaceTakeProfitStopLossOrder":            TestPlaceTakeProfitStopLossOrder,
		"TestPlaceTrailingStopOrder":                  TestPlaceTrailingStopOrder,
		"TestPlaceTriggerAlgoOrder":                   TestPlaceTriggerAlgoOrder,
		"TestPreCheckOrder":                           TestPreCheckOrder,
		"TestPresetAccountModeSwitch":                 TestPresetAccountModeSwitch,
		"TestPurchaseETHStaking":                      TestPurchaseETHStaking,
		"TestPurchaseOnChainEarn":                     TestPurchaseOnChainEarn,
		"TestPurchaseSOLStaking":                      TestPurchaseSOLStaking,
		"TestRedeemDualInvestment":                    TestRedeemDualInvestment,
		"TestRedeemETHStaking":                        TestRedeemETHStaking,
		"TestRedeemOKUSD":                             TestRedeemOKUSD,
		"TestRedeemOnChainEarn":                       TestRedeemOnChainEarn,
		"TestRedeemSOLStaking":                        TestRedeemSOLStaking,
		"TestReduceDCAMargin":                         TestReduceDCAMargin,
		"TestRepayFlexibleLoan":                       TestRepayFlexibleLoan,
		"TestRequestDualInvestmentQuote":              TestRequestDualInvestmentQuote,
		"TestRequestDualInvestmentRedeemQuote":        TestRequestDualInvestmentRedeemQuote,
		"TestResetMMPStatus":                          TestResetMMPStatus,
		"TestResetRequestForQuoteMMPStatus":           TestResetRequestForQuoteMMPStatus,
		"TestRestartRecurringBuy":                     TestRestartRecurringBuy,
		"TestSavingsPurchaseOrRedemption":             TestSavingsPurchaseOrRedemption,
		"TestSetAccountMode":                          TestSetAccountMode,
		"TestSetAutoEarn":                             TestSetAutoEarn,
		"TestSetAutoLoan":                             TestSetAutoLoan,
		"TestSetAutoRepay":                            TestSetAutoRepay,
		"TestSetCollateralAssets":                     TestSetCollateralAssets,
		"TestSetFeeType":                              TestSetFeeType,
		"TestSetFirstCopySettings":                    TestSetFirstCopySettings,
		"TestSetGreeks":                               TestSetGreeks,
		"TestSetIsolatedMarginTradingSettings":        TestSetIsolatedMarginTradingSettings,
		"TestSetLeverage":                             TestSetLeverage,
		"TestSetLeverageRate":                         TestSetLeverageRate,
		"TestSetMMP":                                  TestSetMMP,
		"TestSetPermissionOfTransferOut":              TestSetPermissionOfTransferOut,
		"TestSetPositionMode":                         TestSetPositionMode,
		"TestSetQuoteProducts":                        TestSetQuoteProducts,
		"TestSetRequestForQuoteMMP":                   TestSetRequestForQuoteMMP,
		"TestSetRiskOffsetAmount":                     TestSetRiskOffsetAmount,
		"TestSetSettleCurrency":                       TestSetSettleCurrency,
		"TestSetSignalBotInstruments":                 TestSetSignalBotInstruments,
		"TestSetTradingConfig":                        TestSetTradingConfig,
		"TestSpotGridWithdrawProfit":                  TestSpotGridWithdrawProfit,
		"TestStopCopying":                             TestStopCopying,
		"TestStopDCAAlgoOrder":                        TestStopDCAAlgoOrder,
		"TestStopGridAlgoOrder":                       TestStopGridAlgoOrder,
		"TestStopRecurringBuyOrder":                   TestStopRecurringBuyOrder,
		"TestSubmitOrder":                             TestSubmitOrder,
		"TestSubscribeOKUSD":                          TestSubscribeOKUSD,
		"TestTradeDualInvestment":                     TestTradeDualInvestment,
		"TestTradeOneClickRepay":                      TestTradeOneClickRepay,
		"TestTradeOneClickRepayV2":                    TestTradeOneClickRepayV2,
		"TestTransferBetweenSubAccounts":              TestTransferBetweenSubAccounts,
		"TestUnlockTravelRuleDeposit":                 TestUnlockTravelRuleDeposit,
		"TestWithdrawal":                              TestWithdrawal,
	}
	t.Run("with the mock keys", func(t *testing.T) {
		require.True(t, sharedtestvalues.AreAPICredentialsSet(e), "the mock keys must be set")
		tests := maps.Clone(alwaysSkipped)
		if !canManipulateRealOrders {
			maps.Copy(tests, permissionNeeded)
		}
		assert.Empty(t, testexch.RequestsWhileRecording(t, e, tests, "api/v5/"), "These tests should send no request through e while it records with the mock keys")
	})
	keylessTests := map[string]func(*testing.T){
		"TestGetFuturesPositions": TestGetFuturesPositions,
		"TestGetLeverageRate":     TestGetLeverageRate,
		"TestGetOrderHistory":     TestGetOrderHistory,
		"TestGetPositionSummary":  TestGetPositionSummary,
	}
	maps.Copy(keylessTests, alwaysSkipped)
	maps.Copy(keylessTests, permissionNeeded)
	for _, tc := range []struct {
		name  string
		creds *accounts.Credentials
	}{
		{name: "without keys"},
		{name: "with only a subaccount", creds: &accounts.Credentials{SubAccount: "test-1"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			creds := e.GetDefaultCredentials()
			e.SetCredentials(tc.creds)
			t.Cleanup(func() { e.SetCredentials(creds) })
			require.Equal(t, tc.creds == nil, e.GetDefaultCredentials() == nil, "the exchange must hold credentials only when the case sets some")
			require.False(t, sharedtestvalues.AreAPICredentialsSet(e), "the credentials must fail the credential check")
			assert.Empty(t, testexch.RequestsWhileRecording(t, e, keylessTests, "api/v5/"), "These tests should send no request through e while it records without keys")
		})
	}
}

func TestSkipIfRecordingOrCredentialsUnset(t *testing.T) {
	t.Parallel()
	require.False(t, e.HTTPRecording, "e must not be recording, so that only the exchange given can skip the test")
	mockKeys := &accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret", ClientID: "mock-passphrase"}
	for _, tc := range []struct {
		name                string
		recording           bool
		credentials         *accounts.Credentials
		canManipulateOrders []bool
		skip                bool
	}{
		{name: "replay with the mock keys", credentials: mockKeys},
		{name: "replay without keys"},
		{name: "replay without canManipulateRealOrders", credentials: mockKeys, canManipulateOrders: []bool{false}},
		{name: "recording with the mock keys", recording: true, credentials: mockKeys, skip: true},
		{name: "recording with canManipulateRealOrders", recording: true, credentials: mockKeys, canManipulateOrders: []bool{true}, skip: true},
		{name: "recording without canManipulateRealOrders", recording: true, credentials: mockKeys, canManipulateOrders: []bool{false}, skip: true},
		{name: "recording without keys", recording: true, skip: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			if tc.credentials != nil {
				ex.SetCredentials(tc.credentials)
			}
			require.Equal(t, tc.credentials != nil, sharedtestvalues.AreAPICredentialsSet(ex), "the exchange must pass the credential check only with the mock keys")
			ex.HTTPRecording = tc.recording
			var ran, skipped bool
			// Not parallel, as skipped is read as soon as the guarded test returns
			t.Run("guarded test", func(t *testing.T) {
				ran = true
				t.Cleanup(func() { skipped = t.Skipped() })
				skipIfRecordingOrCredentialsUnset(t, ex, tc.canManipulateOrders...)
			})
			if ran {
				assert.Equal(t, tc.skip, skipped, "skipIfRecordingOrCredentialsUnset should skip a mocked test only while the exchange given records")
			}
		})
	}
}
