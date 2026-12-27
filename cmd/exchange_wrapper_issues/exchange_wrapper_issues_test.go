package main

import (
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/bitfinex"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
)

func TestDisruptFormatting(t *testing.T) {
	_, err := disruptFormatting(currency.EMPTYPAIR)
	if err == nil {
		t.Fatal("error cannot be nil")
	}

	_, err = disruptFormatting(currency.Pair{Quote: currency.BTC})
	if err == nil {
		t.Fatal("error cannot be nil")
	}

	p := currency.NewBTCUSDT()

	badPair, err := disruptFormatting(p)
	if err != nil {
		t.Fatal(err)
	}

	if badPair.String() != "BTC-TEST-DELIM-usdt" {
		t.Fatal("incorrect disrupted pair")
	}
}

// refusingTransport refuses every request, so that none leaves the test
type refusingTransport struct{}

func (refusingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("request refused")
}

// TestTestWrappers runs serially, as it sets a package variable
func TestTestWrappers(t *testing.T) {
	ex := new(bitfinex.Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
	require.NoError(t, ex.SetHTTPClient(&http.Client{Transport: refusingTransport{}}), "SetHTTPClient must not error")
	assetTypeOverride = asset.Spot.String()
	t.Cleanup(func() { assetTypeOverride = "" })
	report := testWrappers(ex, ex.GetBase(), &Config{OrderSubmission: OrderSubmission{OrderID: "1337"}})
	require.Len(t, report, 1, "testWrappers must report on the one asset")
	orderIDs := map[string]string{}
	for _, r := range report[0].EndpointResponses {
		if strings.HasPrefix(r.Function, "Cancel") {
			var sent []struct{ OrderID string }
			require.NoErrorf(t, json.Unmarshal(r.SentParams, &sent), "Unmarshal must not error for %s", r.Function)
			require.Lenf(t, sent, 1, "%s must be sent one cancellation", r.Function)
			orderIDs[r.Function] = sent[0].OrderID
		}
	}
	exp := map[string]string{"CancelOrder": "1337", "CancelBatchOrders": "1337", "CancelAllOrders": ""}
	assert.Equal(t, exp, orderIDs, "testWrappers should name an order in each cancellation but the one of every order")
}
