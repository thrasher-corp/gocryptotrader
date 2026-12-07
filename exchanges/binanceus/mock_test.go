//go:build !mock_test_off

// This will build if build tag mock_test_off is not parsed and will try to mock
// all tests in _test.go
package binanceus

import (
	"log"
	"maps"
	"os"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
)

var mockTests = true

func TestMain(m *testing.M) {
	e = new(Exchange)
	if err := setupMockExchange(e); err != nil {
		log.Fatalf("Binanceus mock setup error: %s", err)
	}
	os.Exit(m.Run())
}

// setupMockExchange serves an exchange from the recorded responses in testdata/http.json, signing with placeholder
// credentials so authenticated endpoints run against their recorded responses too
func setupMockExchange(ex *Exchange) error {
	if err := testexch.Setup(ex); err != nil {
		return err
	}
	ex.API.AuthenticatedSupport = true
	ex.API.AuthenticatedWebsocketSupport = true
	ex.SetCredentials(&accounts.Credentials{Key: "mock-api-key", Secret: "mock-api-secret"})
	if err := testexch.MockHTTPInstance(ex); err != nil {
		return err
	}
	spotTradablePair = currency.NewBTCUSDT()
	if err := ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{spotTradablePair}, false); err != nil {
		return err
	}
	return ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{spotTradablePair}, true)
}

// ensureTradablePairs is a no-op for mock tests, which use the fixed pair their fixtures record
func ensureTradablePairs(testing.TB) {}

// TestRecordingSkipsAccountChanges checks that the tests a recording skips send no request through e while it records,
// including those whose requests change the account or need its permission to trade unless canManipulateRealOrders
// allows them. It runs serially, as recording changes the exchange every test shares
func TestRecordingSkipsAccountChanges(t *testing.T) {
	tests := map[string]func(*testing.T){
		"TestCloseUserDataStream":   TestCloseUserDataStream,
		"TestCreateUserDataStream":  TestCreateUserDataStream,
		"TestExtendUserDataStream":  TestExtendUserDataStream,
		"TestSendAPIKeyHTTPRequest": TestSendAPIKeyHTTPRequest,
	}
	// The mock's keys pass the credential check, as keys installed for a recording would, so only the permission keeps
	// these tests from sending their requests while recording
	if !canManipulateRealOrders {
		maps.Copy(tests, map[string]func(*testing.T){
			"TestCancelAllOpenOrderOnSymbol":             TestCancelAllOpenOrderOnSymbol,
			"TestCancelCustodialOneCancelsTheOtherOrder": TestCancelCustodialOneCancelsTheOtherOrder,
			"TestCancelCustodialOpenOrdersForSymbol":     TestCancelCustodialOpenOrdersForSymbol,
			"TestCancelCustodialOrder":                   TestCancelCustodialOrder,
			"TestCancelExistingOrder":                    TestCancelExistingOrder,
			"TestCancelExistingOrderAndSendNewOrder":     TestCancelExistingOrderAndSendNewOrder,
			"TestCancelOneCancelsTheOtherOrder":          TestCancelOneCancelsTheOtherOrder,
			"TestConvertDust":                            TestConvertDust,
			"TestCustodialNewOneCancelsTheOtherOrder":    TestCustodialNewOneCancelsTheOtherOrder,
			"TestCustodialNewOrder":                      TestCustodialNewOrder,
			"TestExecuteCreditLineTransfer":              TestExecuteCreditLineTransfer,
			"TestExecuteSubAccountTransfer":              TestExecuteSubAccountTransfer,
			"TestGetAllOneClickBuySellTradeOrders":       TestGetAllOneClickBuySellTradeOrders,
			"TestGetAllOverTheCounterTradeOrders":        TestGetAllOverTheCounterTradeOrders,
			"TestGetOverTheCounterTradeOrder":            TestGetOverTheCounterTradeOrder,
			"TestGetSupportedCoinPairs":                  TestGetSupportedCoinPairs,
			"TestNewOneCancelsTheOtherOrder":             TestNewOneCancelsTheOtherOrder,
			"TestNewOrder":                               TestNewOrder,
			"TestNewOrderTest":                           TestNewOrderTest,
			"TestPlaceOverTheCounterTradeOrder":          TestPlaceOverTheCounterTradeOrder,
			"TestRequestForQuote":                        TestRequestForQuote,
			"TestStakeAsset":                             TestStakeAsset,
			"TestTransferFromCustodian":                  TestTransferFromCustodian,
			"TestTransferFromExchangeWallet":             TestTransferFromExchangeWallet,
			"TestUndoCustodialTransfer":                  TestUndoCustodialTransfer,
			"TestUnstakeAsset":                           TestUnstakeAsset,
			"TestWithdrawCrypto":                         TestWithdrawCrypto,
			"TestWithdrawFiat":                           TestWithdrawFiat,
		})
	}
	sent := testexch.RequestsWhileRecording(t, e, tests)
	assert.Empty(t, sent, "These tests should send no request through e while it records")
}
