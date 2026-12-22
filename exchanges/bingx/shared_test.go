package bingx

import (
	"fmt"
	"os"
	"runtime/pprof"
	"sync/atomic"
	"testing"
	"time"

	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
)

// Please supply your own keys here for due diligence testing
const canManipulateRealOrders = false

// apiCredentials holds the credentials used for due diligence testing; please supply your own
var apiCredentials = &accounts.Credentials{
	Key:    "",
	Secret: "",
}

var (
	e *Exchange

	// enabled and active tradable pairs used to test endpoints
	spotTradablePair, usdtMarginedTradablePair, usdcMarginedTradablePair, coinMarginedTradablePair currency.Pair

	assetToTradablePairMap map[asset.Item]currency.Pair
)

// testRequestLimit ends the run once its exchange has had as many replies as limit, which is far more than any test
// needs, as a test's server answers a loop of requests for as long as it lasts
type testRequestLimit struct {
	test    string
	limit   uint64
	replies atomic.Uint64
}

// Latency counts the replies the requester reports, errors included, each before it decides whether to try again
func (l *testRequestLimit) Latency(string, string, string, time.Duration) {
	if l.replies.Add(1) >= l.limit {
		testEndRun(l.test, "has not stopped sending requests")
	}
}

// testLimitRealTime ends the run if the test takes longer than five minutes, which leaves room for a loaded machine and
// is half of go test's default timeout. A test on a simulated clock calls it before synctest.Test, as a goroutine that
// tries again without waiting, or one waiting for a mutex, holds simulated time still, so no simulated deadline passes
func testLimitRealTime(t *testing.T) {
	t.Helper()
	const limit = 5 * time.Minute
	name := t.Name()
	timer := time.AfterFunc(limit, func() { testEndRun(name, "has not ended within", limit) })
	t.Cleanup(func() { timer.Stop() })
}

// testEndRun ends the run, printing the reason and every goroutine's stack. Failing the test instead would not stop a
// goroutine that loops or waits
func testEndRun(reason ...any) {
	// Exits even if nothing reads stderr and the writes block. In a bubble this timer is simulated, so
	// testLimitRealTime's limit ends such a run instead
	time.AfterFunc(10*time.Second, func() { os.Exit(1) })
	fmt.Fprintln(os.Stderr, reason...)
	_ = pprof.Lookup("goroutine").WriteTo(os.Stderr, 2)
	os.Exit(1)
}
