//go:build mock_test_off

// This will build if build tag mock_test_off is parsed and will do live testing
// using all tests in (exchange)_test.go
package coinbase

import (
	"context"
	"log"
	"os"
	"sync"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
)

var (
	mockTests = false
	// apiCredentials holds a CDP API key's name (Key) and private key (Secret); please supply your own to test the
	// authenticated endpoints live
	apiCredentials = &accounts.Credentials{}
)

func TestMain(m *testing.M) {
	e = new(Exchange)
	if err := setupLiveExchange(e); err != nil {
		log.Fatalf("Coinbase Setup error: %s", err)
	}
	log.Printf(sharedtestvalues.LiveTesting, e.Name)
	os.Exit(m.Run())
}

// setupLiveExchange sets an exchange up for live testing, with the credentials above when they are set
func setupLiveExchange(ex *Exchange) error {
	if err := setupTestExchange(ex); err != nil {
		return err
	}
	if apiCredentials.Key != "" && apiCredentials.Secret != "" {
		sharedtestvalues.SetTestCredentials(ex, apiCredentials)
	}
	return nil
}

// newTestExchange returns a live exchange named after the test, so the ticker, order book and account stores it
// writes do not collide with other tests'. It shares the package exchange's requester, so the rate limits hold across
// the tests
func newTestExchange(tb testing.TB) *Exchange {
	tb.Helper()
	ex := new(Exchange)
	require.NoError(tb, setupLiveExchange(ex), "setupLiveExchange must not error")
	ex.Name = tb.Name()
	ex.Requester = e.Requester
	return ex
}

// newCapturingTestExchange returns the package exchange and a function giving no requests, as nothing captures the
// requests sent live
func newCapturingTestExchange(t *testing.T) (ex *Exchange, sent func() []string) {
	t.Helper()
	return e, captureTestRequests(t, e)
}

// captureTestRequests returns a function giving no requests and leaves the exchange as it is, as nothing captures the
// requests sent live
func captureTestRequests(t *testing.T, _ *Exchange) func() []string {
	t.Helper()
	return func() []string { return nil }
}

// derivativesWebsocketTestExchange connects, on first use, the gateway websocket of the exchange every live test
// shares, authenticated when the credentials above are set, so the tests do not exhaust the gateway's connection limits
var derivativesWebsocketTestExchange = sync.OnceValues(func() (*Exchange, error) {
	if err := setupDerivativesWebsocket(e); err != nil {
		return nil, err
	}
	e.Websocket.SetSubscriptionsNotRequired()
	e.Websocket.SetCanUseAuthenticatedEndpoints(apiCredentials.Key != "")
	return e, e.Websocket.Connect(context.Background())
})

// derivativesVenue stands in for the mock of the gateway's websocket, which live tests do not have
type derivativesVenue struct{}

// derivativesVenueRequest stands in for a request the mock records
type derivativesVenueRequest struct {
	Connection string
	JSONRPC    string
	Method     string
	Params     []byte
}

// requestsFor returns nothing, as nothing records the requests sent live
func (*derivativesVenue) requestsFor(string) []derivativesVenueRequest { return nil }

// testRequests returns nothing, as nothing records the requests sent live
func (*derivativesVenue) testRequests() []derivativesVenueRequest { return nil }

// override does nothing, as nothing answers the requests sent live but the gateway
func (*derivativesVenue) override(string, []byte) {}

// respondWith does nothing, as nothing answers the requests sent live but the gateway
func (*derivativesVenue) respondWith(func(string, []byte) ([]byte, bool)) {}

// newDerivativesWebsocketTestExchange returns the exchange connected to the gateway's websocket, which every caller
// shares, so each must subscribe only to its own channels and unsubscribe them; nothing records the requests sent
// live, so the venue is nil
func newDerivativesWebsocketTestExchange(t *testing.T) (*Exchange, *derivativesVenue) {
	t.Helper()
	ex, err := derivativesWebsocketTestExchange()
	require.NoError(t, err, "connecting to the gateway's websocket must not error")
	return ex, nil
}

// checkDerivativesWebsocketAttemptLimits skips the test, as only the mock of the gateway's websocket can be made to ask
// for a request again
func checkDerivativesWebsocketAttemptLimits(t *testing.T, _, _ string, _ [3]int, _ func(context.Context, WebsocketAPI) error) {
	t.Helper()
	t.Skip("only the mock of the gateway's websocket can be made to ask for a request again")
}

// checkDerivativesWebsocketRefusal skips the test, as only the mock of the gateway's websocket can show that a refused
// request never reaches it
func checkDerivativesWebsocketRefusal(t *testing.T, _ string, _ derivativesRateLimitRefusal, _ func(context.Context, WebsocketAPI) error) {
	t.Helper()
	t.Skip("only the mock of the gateway's websocket can show that a refused request never reaches it")
}

// newDedicatedDerivativesWebsocketTestExchange returns a live exchange of the test's own connected to the gateway's
// websocket, authenticated when the credentials above are set, for the session calls that would end, unsubscribe or
// authenticate again the connections the other live tests share. It is shut down when the test ends; nothing records
// the requests sent live, so the venue is nil
func newDedicatedDerivativesWebsocketTestExchange(t *testing.T) (*Exchange, *derivativesVenue) {
	t.Helper()
	ex := newTestExchange(t)
	require.NoError(t, setupDerivativesWebsocket(ex), "setupDerivativesWebsocket must not error")
	ex.Websocket.SetSubscriptionsNotRequired()
	ex.Websocket.SetCanUseAuthenticatedEndpoints(apiCredentials.Key != "")
	t.Cleanup(func() { stopWebsocketTestExchange(t, ex) })
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must connect to the gateway's websocket")
	return ex, nil
}

// newUnauthenticatedDerivativesWebsocketTestExchange skips the test, as the live tests share the gateway's
// connections, whose private connection authenticates when it connects with credentials set
func newUnauthenticatedDerivativesWebsocketTestExchange(t *testing.T) (*Exchange, *derivativesVenue) {
	t.Helper()
	t.Skip("the live tests share the gateway's connections, whose private connection authenticates when it connects")
	return nil, nil
}
