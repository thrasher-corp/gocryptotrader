//go:build mock_test_off

// This will build if build tag mock_test_off is parsed and will do live testing
// using all tests in (exchange)_test.go
package mexc

import (
	"log"
	"os"
	"testing"

	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
)

var mockTests = false

func TestMain(m *testing.M) {
	e = new(Exchange)
	if err := testexch.Setup(e); err != nil {
		log.Fatal(err)
	}

	// Credentials come from the constants above or, when those are empty, from the environment.
	// The environment path exists so a live run needs no edit to a tracked file: a key pasted into
	// rest_test.go is one forgotten `git add` away from being published.
	key, secret := apiKey, apiSecret
	if key == "" && secret == "" {
		key, secret = os.Getenv("MEXC_API_KEY"), os.Getenv("MEXC_API_SECRET")
	}
	if key != "" && secret != "" {
		sharedtestvalues.SetTestCredentials(e, &accounts.Credentials{Key: key, Secret: secret})
		e.Websocket.SetCanUseAuthenticatedEndpoints(true)
	}
	// The pair is pinned rather than read from the venue, so the tests start without an API call. An illiquid pair can
	// hold no candles or trades in the windows the tests ask for, and the websocket tests are written against this one
	var err error
	if spotTradablePair, err = currency.NewPairFromString(wsTestSymbol); err != nil {
		log.Fatal(err)
	}
	if err := e.setEnabledPairs(spotTradablePair); err != nil {
		log.Fatal(err)
	}
	os.Exit(m.Run())
}
