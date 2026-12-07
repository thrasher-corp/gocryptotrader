//go:build !mock_test_off

// This will build if build tag mock_test_off is not parsed and will try to mock
// all tests in _test.go
package okx

import (
	"log"
	"os"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"golang.org/x/time/rate"
)

var mockTests = true

// mockRecordingTime is when the recorded responses were captured
var mockRecordingTime = time.Date(2026, time.November, 23, 6, 0, 0, 0, time.UTC)

func TestMain(m *testing.M) {
	// The recorded responses answer fixed windows, which the wrapper judges
	// against its clock, so the clock starts at their recording time instead
	// of the calendar's and runs from there
	started := time.Now()
	timeNow = func() time.Time { return mockRecordingTime.Add(time.Since(started)) }
	// Mock websockets dial local servers, which OKX's per IP connection pacing
	// would only queue behind each other across the package's parallel tests
	rateLimits[websocketConnectionEPL] = request.GetRateLimiterWithWeight(rate.NewLimiter(rate.Inf, 1), 1)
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

// TestRecordingSkipsAccountChanges checks that the tests whose requests change the account send no request through e
// while it records. It runs serially, as recording changes the exchange every test shares, and leaves the mock setup's
// placeholder credentials in place, so that missing credentials skip none of the tests and their other checks stop them
func TestRecordingSkipsAccountChanges(t *testing.T) {
	if canManipulateRealOrders {
		t.Skip("canManipulateRealOrders lets these tests send their account changes while recording")
	}
	sent := testexch.RequestsWhileRecording(t, e, map[string]func(*testing.T){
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
		"TestCancelAllQuotes":                         TestCancelAllQuotes,
		"TestCancelAllQuotesAfterCountdown":           TestCancelAllQuotesAfterCountdown,
		"TestCancelAllRequestForQuotes":               TestCancelAllRequestForQuotes,
		"TestCancelAllSpreadOrders":                   TestCancelAllSpreadOrders,
		"TestCancelAllSpreadOrdersAfterCountdown":     TestCancelAllSpreadOrdersAfterCountdown,
		"TestCancelClosePositionOrderForContractGrid": TestCancelClosePositionOrderForContractGrid,
		"TestCancelETHStakingRedemption":              TestCancelETHStakingRedemption,
		"TestCancelFiatWithdrawalOrder":               TestCancelFiatWithdrawalOrder,
		"TestCancelMultipleOrders":                    TestCancelMultipleOrders,
		"TestCancelMultipleQuotes":                    TestCancelMultipleQuotes,
		"TestCancelMultipleRequestForQuotes":          TestCancelMultipleRequestForQuotes,
		"TestCancelOnChainEarnPurchaseOrRedemption":   TestCancelOnChainEarnPurchaseOrRedemption,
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
		"TestCreateSignal":                            TestCreateSignal,
		"TestCreateSignalBot":                         TestCreateSignalBot,
		"TestCreateSubAccount":                        TestCreateSubAccount,
		"TestCreateSubAccountAPIKey":                  TestCreateSubAccountAPIKey,
		"TestDeleteSubAccountAPIKey":                  TestDeleteSubAccountAPIKey,
		"TestEstimateQuote":                           TestEstimateQuote,
		"TestExecuteQuote":                            TestExecuteQuote,
		"TestFundingTransfer":                         TestFundingTransfer,
		"TestGetBuySellQuote":                         TestGetBuySellQuote,
		"TestIncreaseDecreaseMargin":                  TestIncreaseDecreaseMargin,
		"TestInstantTriggerGridAlgoOrder":             TestInstantTriggerGridAlgoOrder,
		"TestManualBorrowOrRepay":                     TestManualBorrowOrRepay,
		"TestMovePositions":                           TestMovePositions,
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
		"TestResetSubAccountAPIKey":                   TestResetSubAccountAPIKey,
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
		"TestSubscribeOKUSD":                          TestSubscribeOKUSD,
		"TestTradeDualInvestment":                     TestTradeDualInvestment,
		"TestTradeOneClickRepay":                      TestTradeOneClickRepay,
		"TestTradeOneClickRepayV2":                    TestTradeOneClickRepayV2,
		"TestTransferBetweenSubAccounts":              TestTransferBetweenSubAccounts,
		"TestUnlockTravelRuleDeposit":                 TestUnlockTravelRuleDeposit,
		"TestWithdrawal":                              TestWithdrawal,
	}, "api/v5/")
	assert.Empty(t, sent, "These tests should send no request through e while it records")
}
