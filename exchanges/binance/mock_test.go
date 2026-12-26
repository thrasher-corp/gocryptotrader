//go:build !mock_test_off

// This will build if build tag mock_test_off is not parsed and will try to mock
// all tests in _test.go
package binance

import (
	"log"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
)

var mockTests = true

func TestMain(m *testing.M) {
	if useTestNet {
		log.Fatal("cannot use testnet with mock tests")
	}
	if err := limitParallelTests(); err != nil {
		log.Fatalf("Binance test flags error: %s", err)
	}
	e = new(Exchange)
	if err := setupMockExchange(e); err != nil {
		log.Fatalf("Binance mock setup error: %s", err)
	}
	os.Exit(m.Run())
}

// setupMockExchange serves an exchange from the recorded responses in testdata/http.json, signing with placeholder
// credentials so authenticated endpoints run against their recorded responses too
func setupMockExchange(ex *Exchange) error {
	if err := testexch.Setup(ex); err != nil {
		return err
	}
	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
	if err := testexch.MockHTTPInstance(ex); err != nil {
		return err
	}
	spotTradablePair = currency.NewBTCUSDT()
	marginTradablePair = currency.NewBTCUSDT()
	usdtmTradablePair = currency.NewBTCUSDT()
	coinmTradablePair = currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.UnderscoreDelimiter)
	optionsTradablePair = currency.Pair{Base: currency.BTC, Quote: currency.NewCode("260410-72000-P"), Delimiter: currency.DashDelimiter}
	assetToTradablePairMap = map[asset.Item]currency.Pair{
		asset.Spot:                spotTradablePair,
		asset.Margin:              marginTradablePair,
		asset.USDTMarginedFutures: usdtmTradablePair,
		asset.CoinMarginedFutures: coinmTradablePair,
		asset.Options:             optionsTradablePair,
	}
	for a, p := range assetToTradablePairMap {
		if err := ex.CurrencyPairs.StorePairs(a, []currency.Pair{p}, false); err != nil {
			return err
		}
		if err := ex.CurrencyPairs.StorePairs(a, []currency.Pair{p}, true); err != nil {
			return err
		}
	}
	return nil
}

// ensureTradablePairs is a no-op for mock tests, which use the fixed pairs their fixtures record
func ensureTradablePairs(testing.TB) {}

// TestRecordingSkipsAccountChangesAndKeys checks that, with e holding the mock keys, the tests whose replies hold a listen
// key or an API secret send no request through e while it records, nor do the tests that change the account while the
// permission flags are unset, and that without keys the tests whose requests need them send none either. It runs
// serially, as recording changes the exchange every test shares
func TestRecordingSkipsAccountChangesAndKeys(t *testing.T) {
	require.True(t, sharedtestvalues.AreAPICredentialsSet(e), "e must hold the mock keys, so that only the guards stop these tests")
	t.Run("replies holding a listen key or an API secret", func(t *testing.T) {
		sent := testexch.RequestsWhileRecording(t, e, map[string]func(*testing.T){
			"TestCreateAPIKeyForSubAccount":                  TestCreateAPIKeyForSubAccount,
			"TestKeepaliveCoinMarginedFuturesUserDataStream": TestKeepaliveCoinMarginedFuturesUserDataStream,
			"TestKeepaliveMarginUserDataStream":              TestKeepaliveMarginUserDataStream,
			"TestKeepaliveOptionsUserDataStream":             TestKeepaliveOptionsUserDataStream,
			"TestKeepaliveUSDTMarginedFuturesUserDataStream": TestKeepaliveUSDTMarginedFuturesUserDataStream,
			"TestStartCoinMarginedFuturesUserDataStream":     TestStartCoinMarginedFuturesUserDataStream,
			"TestStartMarginUserDataStream":                  TestStartMarginUserDataStream,
			"TestStartOptionsUserDataStream":                 TestStartOptionsUserDataStream,
			"TestStartUSDTMarginedFuturesUserDataStream":     TestStartUSDTMarginedFuturesUserDataStream,
		})
		assert.Empty(t, sent, "These tests should send no request through e while it records")
	})
	t.Run("account changes", func(t *testing.T) {
		if canManipulateRealOrders || canManipulateAPICredentials {
			t.Skip("the permission flags let these tests change the account while recording")
		}
		sent := testexch.RequestsWhileRecording(t, e, map[string]func(*testing.T){
			"TestAcceptQuote":                                                TestAcceptQuote,
			"TestAddIPRestrictionForSubAccountAPIKey":                        TestAddIPRestrictionForSubAccountAPIKey,
			"TestAdjustCrossMarginMaxLeverage":                               TestAdjustCrossMarginMaxLeverage,
			"TestCancelAlgoOrder":                                            TestCancelAlgoOrder,
			"TestCancelAllCoinMarginedOrders":                                TestCancelAllCoinMarginedOrders,
			"TestCancelAllMarginOrders":                                      TestCancelAllMarginOrders,
			"TestCancelAllOpenMarginAccountOrdersOnSymbol":                   TestCancelAllOpenMarginAccountOrdersOnSymbol,
			"TestCancelAllOpenOrderOnSymbol":                                 TestCancelAllOpenOrderOnSymbol,
			"TestCancelAllOptionOrdersOnSpecificSymbol":                      TestCancelAllOptionOrdersOnSpecificSymbol,
			"TestCancelAllOptionsOrders":                                     TestCancelAllOptionsOrders,
			"TestCancelAllOptionsOrdersByUnderlying":                         TestCancelAllOptionsOrdersByUnderlying,
			"TestCancelAllOrders":                                            TestCancelAllOrders,
			"TestCancelAllPortfolioMarginCoinMarginedAlgoOpenOrders":         TestCancelAllPortfolioMarginCoinMarginedAlgoOpenOrders,
			"TestCancelAllPortfolioMarginCoinMarginedOrders":                 TestCancelAllPortfolioMarginCoinMarginedOrders,
			"TestCancelAllPortfolioMarginMarginOpenOrdersBySymbol":           TestCancelAllPortfolioMarginMarginOpenOrdersBySymbol,
			"TestCancelAllPortfolioMarginUSDTMarginedAlgoOpenOrders":         TestCancelAllPortfolioMarginUSDTMarginedAlgoOpenOrders,
			"TestCancelAllPortfolioMarginUSDTMarginedOrders":                 TestCancelAllPortfolioMarginUSDTMarginedOrders,
			"TestCancelAllSpotOrders":                                        TestCancelAllSpotOrders,
			"TestCancelAllUSDTMarginedOrders":                                TestCancelAllUSDTMarginedOrders,
			"TestCancelBatchOptionsOrders":                                   TestCancelBatchOptionsOrders,
			"TestCancelBatchOrders":                                          TestCancelBatchOrders,
			"TestCancelConditionalOrder":                                     TestCancelConditionalOrder,
			"TestCancelExistingOrder":                                        TestCancelExistingOrder,
			"TestCancelExistingOrderAndSendNewOrder":                         TestCancelExistingOrderAndSendNewOrder,
			"TestCancelFuturesAlgoOrder":                                     TestCancelFuturesAlgoOrder,
			"TestCancelLimitOrder":                                           TestCancelLimitOrder,
			"TestCancelMarginAccountOneCancelsTheOtherOrder":                 TestCancelMarginAccountOneCancelsTheOtherOrder,
			"TestCancelMarginAccountOrder":                                   TestCancelMarginAccountOrder,
			"TestCancelOneCancelsTheOtherOrder":                              TestCancelOneCancelsTheOtherOrder,
			"TestCancelOptionsOrder":                                         TestCancelOptionsOrder,
			"TestCancelOrder":                                                TestCancelOrder,
			"TestCancelOrderBatch":                                           TestCancelOrderBatch,
			"TestCancelPortfolioMarginCoinMarginedAlgoOrder":                 TestCancelPortfolioMarginCoinMarginedAlgoOrder,
			"TestCancelPortfolioMarginCoinMarginedOrder":                     TestCancelPortfolioMarginCoinMarginedOrder,
			"TestCancelPortfolioMarginMarginAccountOneCancelsTheOtherOrders": TestCancelPortfolioMarginMarginAccountOneCancelsTheOtherOrders,
			"TestCancelPortfolioMarginUSDTMarginedAlgoOrder":                 TestCancelPortfolioMarginUSDTMarginedAlgoOrder,
			"TestCancelPortfolioMarginUSDTMarginedOrder":                     TestCancelPortfolioMarginUSDTMarginedOrder,
			"TestCancelSpotAlgoOrder":                                        TestCancelSpotAlgoOrder,
			"TestChangePlanStatus":                                           TestChangePlanStatus,
			"TestChangePortfolioMarginAutoRepayFuturesStatus":                TestChangePortfolioMarginAutoRepayFuturesStatus,
			"TestChangePortfolioMarginCoinMarginedInitialLeverage":           TestChangePortfolioMarginCoinMarginedInitialLeverage,
			"TestChangePortfolioMarginCoinMarginedPositionMode":              TestChangePortfolioMarginCoinMarginedPositionMode,
			"TestChangePortfolioMarginProAutoRepayFuturesStatus":             TestChangePortfolioMarginProAutoRepayFuturesStatus,
			"TestChangePortfolioMarginUSDTMarginedInitialLeverage":           TestChangePortfolioMarginUSDTMarginedInitialLeverage,
			"TestChangePortfolioMarginUSDTMarginedPositionMode":              TestChangePortfolioMarginUSDTMarginedPositionMode,
			"TestChangePositionMargin":                                       TestChangePositionMargin,
			"TestChangeSubAccountAPIPermission":                              TestChangeSubAccountAPIPermission,
			"TestChangeSubAccountCommission":                                 TestChangeSubAccountCommission,
			"TestClaimBoostRewards":                                          TestClaimBoostRewards,
			"TestCloseCoinMarginedFuturesUserDataStream":                     TestCloseCoinMarginedFuturesUserDataStream,
			"TestCloseMarginUserDataStream":                                  TestCloseMarginUserDataStream,
			"TestCloseOptionsUserDataStream":                                 TestCloseOptionsUserDataStream,
			"TestCloseUSDTMarginedFuturesUserDataStream":                     TestCloseUSDTMarginedFuturesUserDataStream,
			"TestCoinMarginedFuturesAutoCancelAllOpenOrders":                 TestCoinMarginedFuturesAutoCancelAllOpenOrders,
			"TestCoinMarginedFuturesBatchCancelOrders":                       TestCoinMarginedFuturesBatchCancelOrders,
			"TestCoinMarginedFuturesBatchOrder":                              TestCoinMarginedFuturesBatchOrder,
			"TestCoinMarginedFuturesCancelAlgoOrder":                         TestCoinMarginedFuturesCancelAlgoOrder,
			"TestCoinMarginedFuturesCancelAllOpenOrders":                     TestCoinMarginedFuturesCancelAllOpenOrders,
			"TestCoinMarginedFuturesCancelOrder":                             TestCoinMarginedFuturesCancelOrder,
			"TestCoinMarginedFuturesChangeInitialLeverage":                   TestCoinMarginedFuturesChangeInitialLeverage,
			"TestCoinMarginedFuturesChangeMarginType":                        TestCoinMarginedFuturesChangeMarginType,
			"TestCoinMarginedFuturesModifyIsolatedPositionMargin":            TestCoinMarginedFuturesModifyIsolatedPositionMargin,
			"TestCoinMarginedFuturesModifyMultipleOrders":                    TestCoinMarginedFuturesModifyMultipleOrders,
			"TestCoinMarginedFuturesModifyOrder":                             TestCoinMarginedFuturesModifyOrder,
			"TestCoinMarginedFuturesNewOrder":                                TestCoinMarginedFuturesNewOrder,
			"TestCreateBrokerSubAccount":                                     TestCreateBrokerSubAccount,
			"TestCreateDualTokenGiftCard":                                    TestCreateDualTokenGiftCard,
			"TestCreateSingleTokenGiftCard":                                  TestCreateSingleTokenGiftCard,
			"TestCreateVirtualSubAccount":                                    TestCreateVirtualSubAccount,
			"TestCustomiseFuturesOwnClientID":                                TestCustomiseFuturesOwnClientID,
			"TestCustomiseFuturesPartnerClientID":                            TestCustomiseFuturesPartnerClientID,
			"TestCustomisePortfolioMarginOwnClientID":                        TestCustomisePortfolioMarginOwnClientID,
			"TestCustomiseSpotOwnClientID":                                   TestCustomiseSpotOwnClientID,
			"TestCustomiseSpotPartnerClientID":                               TestCustomiseSpotPartnerClientID,
			"TestDeleteIPListForSubAccountAPIKey":                            TestDeleteIPListForSubAccountAPIKey,
			"TestDeleteIPRestrictionForSubAccountAPIKey":                     TestDeleteIPRestrictionForSubAccountAPIKey,
			"TestDeleteSubAccountAPIKey":                                     TestDeleteSubAccountAPIKey,
			"TestDepositAssetsIntoTheManagedSubAccount":                      TestDepositAssetsIntoTheManagedSubAccount,
			"TestDisableFastWithdrawalSwitch":                                TestDisableFastWithdrawalSwitch,
			"TestDisableIsolatedMarginAccount":                               TestDisableIsolatedMarginAccount,
			"TestDustTransfer":                                               TestDustTransfer,
			"TestEnableFastWithdrawalSwitch":                                 TestEnableFastWithdrawalSwitch,
			"TestEnableFuturesForSubAccount":                                 TestEnableFuturesForSubAccount,
			"TestEnableFuturesSubAccount":                                    TestEnableFuturesSubAccount,
			"TestEnableIsolatedMarginAccount":                                TestEnableIsolatedMarginAccount,
			"TestEnableOptionsForSubAccount":                                 TestEnableOptionsForSubAccount,
			"TestEnableOrDisableBNBBurnForSubAccountMarginInterest":          TestEnableOrDisableBNBBurnForSubAccountMarginInterest,
			"TestEnableOrDisableBNBBurnForSubAccountSpotAndMargin":           TestEnableOrDisableBNBBurnForSubAccountSpotAndMargin,
			"TestEnableUniversalTransferPermissionForSubAccountAPIKey":       TestEnableUniversalTransferPermissionForSubAccountAPIKey,
			"TestFlexibleLoanAdjustLTV":                                      TestFlexibleLoanAdjustLTV,
			"TestFlexibleLoanBorrow":                                         TestFlexibleLoanBorrow,
			"TestFlexibleLoanRepay":                                          TestFlexibleLoanRepay,
			"TestFromSubAccountTransferToMaster":                             TestFromSubAccountTransferToMaster,
			"TestFuturesTWAPOrder":                                           TestFuturesTWAPOrder,
			"TestFuturesTransferSubAccount":                                  TestFuturesTransferSubAccount,
			"TestInvestmentPlanAdjustment":                                   TestInvestmentPlanAdjustment,
			"TestInvestmentPlanCreation":                                     TestInvestmentPlanCreation,
			"TestMarginAccountBorrowRepay":                                   TestMarginAccountBorrowRepay,
			"TestMarginManualLiquidation":                                    TestMarginManualLiquidation,
			"TestMarginSmallLiabilityExchange":                               TestMarginSmallLiabilityExchange,
			"TestMarginTransferForSubAccount":                                TestMarginTransferForSubAccount,
			"TestModifyOrder":                                                TestModifyOrder,
			"TestNewMarginAccountOneCancelsTheOtherOrder":                    TestNewMarginAccountOneCancelsTheOtherOrder,
			"TestNewOneCancelsTheOtherOrderList":                             TestNewOneCancelsTheOtherOrderList,
			"TestNewOptionsOrder":                                            TestNewOptionsOrder,
			"TestNewOrder":                                                   TestNewOrder,
			"TestNewOrderUsingSOR":                                           TestNewOrderUsingSOR,
			"TestNewPortfolioMarginCoinMarginedAlgoOrder":                    TestNewPortfolioMarginCoinMarginedAlgoOrder,
			"TestNewPortfolioMarginCoinMarginedOrder":                        TestNewPortfolioMarginCoinMarginedOrder,
			"TestNewPortfolioMarginMarginOrder":                              TestNewPortfolioMarginMarginOrder,
			"TestNewPortfolioMarginUSDTMarginedAlgoOrder":                    TestNewPortfolioMarginUSDTMarginedAlgoOrder,
			"TestNewPortfolioMarginUSDTMarginedOrder":                        TestNewPortfolioMarginUSDTMarginedOrder,
			"TestOneClickArrivalDepositApply":                                TestOneClickArrivalDepositApply,
			"TestOneTimeTransaction":                                         TestOneTimeTransaction,
			"TestPlaceBatchEOptionsOrder":                                    TestPlaceBatchEOptionsOrder,
			"TestPlaceLimitOrder":                                            TestPlaceLimitOrder,
			"TestPortfolioMarginBNBTransfer":                                 TestPortfolioMarginBNBTransfer,
			"TestPortfolioMarginCancelAllOpenOrders":                         TestPortfolioMarginCancelAllOpenOrders,
			"TestPortfolioMarginCancelMarginAccountOrder":                    TestPortfolioMarginCancelMarginAccountOrder,
			"TestPortfolioMarginChangeAutoRepayFuturesStatus":                TestPortfolioMarginChangeAutoRepayFuturesStatus,
			"TestPortfolioMarginChangePositionMode":                          TestPortfolioMarginChangePositionMode,
			"TestPortfolioMarginFundAutoCollection":                          TestPortfolioMarginFundAutoCollection,
			"TestPortfolioMarginFundCollectionByAsset":                       TestPortfolioMarginFundCollectionByAsset,
			"TestPortfolioMarginMarginAccountBorrow":                         TestPortfolioMarginMarginAccountBorrow,
			"TestPortfolioMarginMarginAccountBorrowRepay":                    TestPortfolioMarginMarginAccountBorrowRepay,
			"TestPortfolioMarginMarginAccountNewOneCancelsTheOtherOrder":     TestPortfolioMarginMarginAccountNewOneCancelsTheOtherOrder,
			"TestPortfolioMarginMarginAccountRepay":                          TestPortfolioMarginMarginAccountRepay,
			"TestPortfolioMarginProBNBTransfer":                              TestPortfolioMarginProBNBTransfer,
			"TestPortfolioMarginProFundAutoCollection":                       TestPortfolioMarginProFundAutoCollection,
			"TestPortfolioMarginProFundCollectionByAsset":                    TestPortfolioMarginProFundCollectionByAsset,
			"TestPortfolioMarginRepayFuturesNegativeBalance":                 TestPortfolioMarginRepayFuturesNegativeBalance,
			"TestPortfolioMarginTransferBNB":                                 TestPortfolioMarginTransferBNB,
			"TestPostMarginAccountOrder":                                     TestPostMarginAccountOrder,
			"TestRedeemBinanceGiftCard":                                      TestRedeemBinanceGiftCard,
			"TestRedeemETH":                                                  TestRedeemETH,
			"TestRedeemFlexibleProduct":                                      TestRedeemFlexibleProduct,
			"TestRedeemLockedProduct":                                        TestRedeemLockedProduct,
			"TestRedeemSOL":                                                  TestRedeemSOL,
			"TestRepayPortfolioMarginProBankruptcyLoan":                      TestRepayPortfolioMarginProBankruptcyLoan,
			"TestRepayPortfolioMarginProFuturesNegativeBalance":              TestRepayPortfolioMarginProFuturesNegativeBalance,
			"TestRequestFundCollectionByAsset":                               TestRequestFundCollectionByAsset,
			"TestResetOptionsMarketMakerProtection":                          TestResetOptionsMarketMakerProtection,
			"TestSendOptionsAutoCancelAllOpenOrdersHeartbeat":                TestSendOptionsAutoCancelAllOpenOrdersHeartbeat,
			"TestSendQuoteRequest":                                           TestSendQuoteRequest,
			"TestSetCollateralMode":                                          TestSetCollateralMode,
			"TestSetFlexibleAutoSubscribe":                                   TestSetFlexibleAutoSubscribe,
			"TestSetLeverage":                                                TestSetLeverage,
			"TestSetLockedAutoSubscribe":                                     TestSetLockedAutoSubscribe,
			"TestSetLockedProductRedeemOption":                               TestSetLockedProductRedeemOption,
			"TestSetMarginType":                                              TestSetMarginType,
			"TestSetOptionsAutoCancelAllOpenOrders":                          TestSetOptionsAutoCancelAllOpenOrders,
			"TestSetOptionsMarketMakerProtectionConfig":                      TestSetOptionsMarketMakerProtectionConfig,
			"TestSpotTWAPNewOrder":                                           TestSpotTWAPNewOrder,
			"TestSubAccountFuturesAssetTransfer":                             TestSubAccountFuturesAssetTransfer,
			"TestSubAccountTransferWithFuturesBroker":                        TestSubAccountTransferWithFuturesBroker,
			"TestSubAccountTransferWithSpotBroker":                           TestSubAccountTransferWithSpotBroker,
			"TestSubAccountWalletTransfer":                                   TestSubAccountWalletTransfer,
			"TestSubmitCoinMarginedOrder":                                    TestSubmitCoinMarginedOrder,
			"TestSubmitDepositQuestionnaire":                                 TestSubmitDepositQuestionnaire,
			"TestSubmitFuturesAlgoOrder":                                     TestSubmitFuturesAlgoOrder,
			"TestSubmitMarginOneCancelsTheOtherOrder":                        TestSubmitMarginOneCancelsTheOtherOrder,
			"TestSubmitMarginOrder":                                          TestSubmitMarginOrder,
			"TestSubmitOptionsOrder":                                         TestSubmitOptionsOrder,
			"TestSubmitOrder":                                                TestSubmitOrder,
			"TestSubmitResolvedOrder":                                        TestSubmitResolvedOrder,
			"TestSubmitSpotOneCancelsTheOtherOrder":                          TestSubmitSpotOneCancelsTheOtherOrder,
			"TestSubmitSpotOrder":                                            TestSubmitSpotOrder,
			"TestSubmitUSDTMarginedOrder":                                    TestSubmitUSDTMarginedOrder,
			"TestSubscribeDualInvestmentProducts":                            TestSubscribeDualInvestmentProducts,
			"TestSubscribeETHStaking":                                        TestSubscribeETHStaking,
			"TestSubscribeToFlexibleProducts":                                TestSubscribeToFlexibleProducts,
			"TestSubscribeToLockedProducts":                                  TestSubscribeToLockedProducts,
			"TestSubscribeToSOLStaking":                                      TestSubscribeToSOLStaking,
			"TestToggleBNBBurn":                                              TestToggleBNBBurn,
			"TestTransferToSubAccountOfSameMaster":                           TestTransferToSubAccountOfSameMaster,
			"TestUSDTMarginedFuturesAutoCancelAllOpenOrders":                 TestUSDTMarginedFuturesAutoCancelAllOpenOrders,
			"TestUSDTMarginedFuturesCancelAlgoOrder":                         TestUSDTMarginedFuturesCancelAlgoOrder,
			"TestUSDTMarginedFuturesCancelAllAlgoOpenOrders":                 TestUSDTMarginedFuturesCancelAllAlgoOpenOrders,
			"TestUSDTMarginedFuturesCancelAllOpenOrders":                     TestUSDTMarginedFuturesCancelAllOpenOrders,
			"TestUSDTMarginedFuturesCancelBatchOrders":                       TestUSDTMarginedFuturesCancelBatchOrders,
			"TestUSDTMarginedFuturesCancelOrder":                             TestUSDTMarginedFuturesCancelOrder,
			"TestUSDTMarginedFuturesChangeInitialLeverageRequest":            TestUSDTMarginedFuturesChangeInitialLeverageRequest,
			"TestUSDTMarginedFuturesChangeInitialMarginType":                 TestUSDTMarginedFuturesChangeInitialMarginType,
			"TestUSDTMarginedFuturesChangePositionMode":                      TestUSDTMarginedFuturesChangePositionMode,
			"TestUSDTMarginedFuturesModifyIsolatedPositionMarginRequest":     TestUSDTMarginedFuturesModifyIsolatedPositionMarginRequest,
			"TestUSDTMarginedFuturesModifyMultipleOrders":                    TestUSDTMarginedFuturesModifyMultipleOrders,
			"TestUSDTMarginedFuturesModifyOrder":                             TestUSDTMarginedFuturesModifyOrder,
			"TestUSDTMarginedFuturesNewAlgoOrder":                            TestUSDTMarginedFuturesNewAlgoOrder,
			"TestUSDTMarginedFuturesNewOrder":                                TestUSDTMarginedFuturesNewOrder,
			"TestUSDTMarginedFuturesPlaceBatchOrders":                        TestUSDTMarginedFuturesPlaceBatchOrders,
			"TestUSDTMarginedFuturesSetAssetsMode":                           TestUSDTMarginedFuturesSetAssetsMode,
			"TestUniversalTransferForMasterAccount":                          TestUniversalTransferForMasterAccount,
			"TestUniversalTransferWithBroker":                                TestUniversalTransferWithBroker,
			"TestUpdateIPRestrictionForSubAccountAPIKey":                     TestUpdateIPRestrictionForSubAccountAPIKey,
			"TestUserUniversalTransfer":                                      TestUserUniversalTransfer,
			"TestVIPLoanBorrow":                                              TestVIPLoanBorrow,
			"TestVIPLoanRenew":                                               TestVIPLoanRenew,
			"TestVIPLoanRepay":                                               TestVIPLoanRepay,
			"TestVolumeParticipationNewOrder":                                TestVolumeParticipationNewOrder,
			"TestWithdrawAssetsFromManagedSubAccount":                        TestWithdrawAssetsFromManagedSubAccount,
			"TestWithdrawCrypto":                                             TestWithdrawCrypto,
			"TestWithdrawCryptocurrencyFunds":                                TestWithdrawCryptocurrencyFunds,
			"TestWrapBETH":                                                   TestWrapBETH,
		})
		assert.Empty(t, sent, "These tests should send no request through e while it records")
	})
	t.Run("requests needing keys without them", func(t *testing.T) {
		creds := e.GetDefaultCredentials()
		e.SetCredentials(nil)
		t.Cleanup(func() { e.SetCredentials(creds) })
		sent := testexch.RequestsWhileRecording(t, e, map[string]func(*testing.T){
			"TestGetFee": TestGetFee,
		})
		assert.Empty(t, sent, "These tests should send no request through e while it records without keys")
	})
}
