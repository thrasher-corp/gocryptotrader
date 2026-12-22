//go:build !mock_test_off

// This will build if build tag mock_test_off is not parsed and will try to mock
// all tests in _test.go
package bingx

import (
	"log"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
)

var mockTests = true

func TestMain(m *testing.M) {
	e = new(Exchange)
	if err := setupMockExchange(e); err != nil {
		log.Fatalf("BingX mock setup error: %s", err)
	}
	os.Exit(m.Run())
}

// TestRecordingSkipsMockOnlySubtests checks that the tests whose mocked requests would change the account, or are
// checked only in mock mode, send no request through e while it records. It runs serially, as recording changes the
// exchange every test shares, and keeps the mock's keys, so that the recording guards after each credential check are
// reached
func TestRecordingSkipsMockOnlySubtests(t *testing.T) {
	if canManipulateRealOrders {
		t.Skip("canManipulateRealOrders lets these tests send their account changes while recording")
	}
	sent := testexch.RequestsWhileRecording(t, e, map[string]func(*testing.T){
		"TestAdjustCoinMarginedIsolatedMargin":          TestAdjustCoinMarginedIsolatedMargin,
		"TestApplySwapVST":                              TestApplySwapVST,
		"TestAssetTransfer":                             TestAssetTransfer,
		"TestAuthoriseSubAccountInternalTransfer":       TestAuthoriseSubAccountInternalTransfer,
		"TestCancelAllCoinMarginedOrders":               TestCancelAllCoinMarginedOrders,
		"TestCancelAllSpotOrdersAfter":                  TestCancelAllSpotOrdersAfter,
		"TestCancelAllSwapOpenOrders":                   TestCancelAllSwapOpenOrders,
		"TestCancelAllSwapOrdersAfter":                  TestCancelAllSwapOrdersAfter,
		"TestCancelCoinMarginedOrder":                   TestCancelCoinMarginedOrder,
		"TestCancelReplaceSpotOrder":                    TestCancelReplaceSpotOrder,
		"TestCancelReplaceSwapBatchOrders":              TestCancelReplaceSwapBatchOrders,
		"TestCancelReplaceSwapOrder":                    TestCancelReplaceSwapOrder,
		"TestCancelSpotBatchOrders":                     TestCancelSpotBatchOrders,
		"TestCancelSpotOCOOrderList":                    TestCancelSpotOCOOrderList,
		"TestCancelSpotOpenOrders":                      TestCancelSpotOpenOrders,
		"TestCancelSpotOrder":                           TestCancelSpotOrder,
		"TestCancelSwapBatchOrders":                     TestCancelSwapBatchOrders,
		"TestCancelSwapOrder":                           TestCancelSwapOrder,
		"TestCancelSwapTWAPOrder":                       TestCancelSwapTWAPOrder,
		"TestChangeSwapMarginType":                      TestChangeSwapMarginType,
		"TestCloseAllCoinMarginedPositions":             TestCloseAllCoinMarginedPositions,
		"TestCloseAllSwapPositions":                     TestCloseAllSwapPositions,
		"TestCloseListenKey":                            TestCloseListenKey,
		"TestCloseSwapPosition":                         TestCloseSwapPosition,
		"TestCreateSignal":                              TestCreateSignal,
		"TestCreateSubAccount":                          TestCreateSubAccount,
		"TestCreateSubAccountAPIKey":                    TestCreateSubAccountAPIKey,
		"TestCreateSubAccountDepositAddress":            TestCreateSubAccountDepositAddress,
		"TestDeleteSubAccountAPIKey":                    TestDeleteSubAccountAPIKey,
		"TestEditSubAccountAPIKey":                      TestEditSubAccountAPIKey,
		"TestExtendListenKey":                           TestExtendListenKey,
		"TestGenerateListenKey":                         TestGenerateListenKey,
		"TestGetAPIKeyInformation":                      TestGetAPIKeyInformation,
		"TestGetAPIKeyPermissions":                      TestGetAPIKeyPermissions,
		"TestMainAccountInternalTransfer":               TestMainAccountInternalTransfer,
		"TestModifySwapIsolatedPositionMargin":          TestModifySwapIsolatedPositionMargin,
		"TestModifySwapOrder":                           TestModifySwapOrder,
		"TestPlaceCoinMarginedOrder":                    TestPlaceCoinMarginedOrder,
		"TestPlaceDualCurrencyOrder":                    TestPlaceDualCurrencyOrder,
		"TestPlaceSpotBatchOrders":                      TestPlaceSpotBatchOrders,
		"TestPlaceSpotOCOOrder":                         TestPlaceSpotOCOOrder,
		"TestPlaceSpotOrder":                            TestPlaceSpotOrder,
		"TestPlaceSwapBatchOrders":                      TestPlaceSwapBatchOrders,
		"TestPlaceSwapOrder":                            TestPlaceSwapOrder,
		"TestPlaceSwapTWAPOrder":                        TestPlaceSwapTWAPOrder,
		"TestReverseSwapPosition":                       TestReverseSwapPosition,
		"TestSellCopyTradingSpotOrder":                  TestSellCopyTradingSpotOrder,
		"TestSetCoinMarginedLeverage":                   TestSetCoinMarginedLeverage,
		"TestSetCoinMarginedMarginType":                 TestSetCoinMarginedMarginType,
		"TestSetCopyTradingPerpetualCommissionRate":     TestSetCopyTradingPerpetualCommissionRate,
		"TestSetCopyTradingPerpetualTakeProfitStopLoss": TestSetCopyTradingPerpetualTakeProfitStopLoss,
		"TestSetSwapAutoAddMargin":                      TestSetSwapAutoAddMargin,
		"TestSetSwapLeverage":                           TestSetSwapLeverage,
		"TestSetSwapPositionMode":                       TestSetSwapPositionMode,
		"TestSubAccountInternalTransfer":                TestSubAccountInternalTransfer,
		"TestSubMotherAccountAssetTransfer":             TestSubMotherAccountAssetTransfer,
		"TestSwitchSwapMultiAssetsMode":                 TestSwitchSwapMultiAssetsMode,
		"TestUpdateSubAccountStatus":                    TestUpdateSubAccountStatus,
		"TestWithdraw":                                  TestWithdraw,
	})
	assert.Empty(t, sent, "These tests should send no request through e while it records")
}

// setupMockExchange serves an exchange from the recorded responses in testdata/http.json, signing with placeholder
// credentials so authenticated endpoints run against their recorded responses too
func setupMockExchange(ex *Exchange) error {
	if err := testexch.Setup(ex); err != nil {
		return err
	}
	// The tests share this exchange, in each of their repetitions too, so its limit has to cover them all
	request.WithReporter(&testRequestLimit{test: "A test of the shared exchange", limit: 100_000})(ex.Requester)
	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
	if err := testexch.MockHTTPInstance(ex); err != nil {
		return err
	}
	spotTradablePair = currency.NewPairWithDelimiter("BTC", "USDT", currency.DashDelimiter)
	usdtMarginedTradablePair = currency.NewPairWithDelimiter("BTC", "USDT", currency.DashDelimiter)
	usdcMarginedTradablePair = currency.NewPairWithDelimiter("BTC", "USDC", currency.DashDelimiter)
	coinMarginedTradablePair = currency.NewPairWithDelimiter("BTC", "USD", currency.DashDelimiter)
	assetToTradablePairMap = map[asset.Item]currency.Pair{
		asset.Spot:                spotTradablePair,
		asset.USDTMarginedFutures: usdtMarginedTradablePair,
		asset.USDCMarginedFutures: usdcMarginedTradablePair,
		asset.CoinMarginedFutures: coinMarginedTradablePair,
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
