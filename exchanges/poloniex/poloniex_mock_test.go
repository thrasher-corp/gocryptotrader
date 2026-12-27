//go:build !mock_test_off

// This will build if build tag mock_test_off is not parsed and will try to mock
// all tests in _test.go
package poloniex

import (
	"log"
	"os"
	"testing"

	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
)

var mockTests = true

func TestMain(m *testing.M) {
	e = new(Exchange)
	if err := testexch.Setup(e); err != nil {
		log.Fatal(err)
	}
	e.setAPICredential(apiCredentials)
	if err := testexch.MockHTTPInstance(e); err != nil {
		log.Fatalf("Poloniex MockHTTPInstance error: %s", err)
	}
	var err error
	spotTradablePair, err = e.FormatExchangeCurrency(currency.NewPairWithDelimiter("BTC", "USDT", "_"), asset.Spot)
	if err != nil {
		log.Fatal(err)
	}
	futuresTradablePair, err = e.FormatExchangeCurrency(currency.NewPairWithDelimiter("BTC", "USDT_PERP", ""), asset.Futures)
	if err != nil {
		log.Fatal(err)
	}
	if err := e.setEnabledPairs(spotTradablePair, futuresTradablePair); err != nil {
		log.Fatal(err)
	}
	os.Exit(m.Run())
}

// setEnabledPairs stores pairs that the recorded markets list, as updating the pairs would leave any other enabled for a
// moment without being available, and fail the tests that read them then
func (e *Exchange) setEnabledPairs(spotTradablePair, futuresTradablePair currency.Pair) error {
	spotPairs := currency.Pairs{spotTradablePair, currency.NewPairWithDelimiter("LTC", "BTC", "_")}
	if err := e.CurrencyPairs.StorePairs(asset.Spot, spotPairs, false); err != nil {
		return err
	}
	if err := e.CurrencyPairs.StorePairs(asset.Spot, spotPairs, true); err != nil {
		return err
	}
	if err := e.CurrencyPairs.StorePairs(asset.Futures, []currency.Pair{futuresTradablePair}, false); err != nil {
		return err
	}
	return e.CurrencyPairs.StorePairs(asset.Futures, []currency.Pair{futuresTradablePair}, true)
}
