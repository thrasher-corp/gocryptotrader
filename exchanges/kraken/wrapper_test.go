package kraken

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"uuid"

	"github.com/buger/jsonparser"
	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/deposit"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fundingrate"
	"github.com/thrasher-corp/gocryptotrader/exchanges/futures"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/margin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/mock"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	testutils "github.com/thrasher-corp/gocryptotrader/internal/testing/utils"
	"github.com/thrasher-corp/gocryptotrader/portfolio/banking"
	"github.com/thrasher-corp/gocryptotrader/portfolio/withdraw"
	"github.com/thrasher-corp/gocryptotrader/types"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

var (
	ethXBTPair          = currency.NewPairWithDelimiter("ETH", "XBT", currency.UnderscoreDelimiter)
	solUSDPair          = currency.NewPairWithDelimiter("SOL", "USD", currency.UnderscoreDelimiter)
	piXBTUSDPair        = currency.NewPairWithDelimiter("PI", "XBTUSD", currency.UnderscoreDelimiter)
	pfEURUSDPair        = currency.NewPairWithDelimiter("PF", "EURUSD", currency.UnderscoreDelimiter)
	pfAnthropicXUSDPair = currency.NewPairWithDelimiter("PF", "ANTHROPICXUSD", currency.UnderscoreDelimiter)
	fiXBTUSD260828Pair  = currency.NewPairWithDelimiter("FI", "XBTUSD_260828", currency.UnderscoreDelimiter)
)

// recordings holds the responses testdata/http.json records, which some tests serve from their own server
var recordings = sync.OnceValues(func() (*mock.VCRMock, error) {
	b, err := os.ReadFile("testdata/http.json")
	if err != nil {
		return nil, err
	}
	m := new(mock.VCRMock)
	return m, json.Unmarshal(b, m)
})

// recordedResponse returns a copy of the response testdata/http.json records for a GET request, which the caller may
// change
func recordedResponse(tb testing.TB, path, query string) []byte {
	tb.Helper()
	m, err := recordings()
	require.NoError(tb, err, "testdata/http.json must load")
	want, err := url.ParseQuery(query)
	require.NoError(tb, err, "query must parse")
	for _, r := range m.Routes[path][http.MethodGet] {
		// The recorder writes queries encoded, such as a continuation token's padding as %3D
		if got, err := url.ParseQuery(r.QueryString); err == nil && got.Encode() == want.Encode() {
			return slices.Clone(r.Data)
		}
	}
	require.Failf(tb, "response must be recorded", "no response is recorded for GET %s?%s", path, query)
	return nil
}

func TestRecordedResponse(t *testing.T) {
	t.Parallel()
	const (
		executions = "/api/history/v3/market/PF_XBTUSD/executions"
		orders     = "/api/history/v3/orders"
		accountLog = "/api/history/v3/account-log"
		tickers    = "/derivatives/api/v3/tickers"
	)
	m, err := recordings()
	require.NoError(t, err, "testdata/http.json must load")
	recorded := func(path, query string) []byte {
		t.Helper()
		want, err := url.ParseQuery(query)
		require.NoError(t, err, "query must parse")
		for _, r := range m.Routes[path][http.MethodGet] {
			got, err := url.ParseQuery(r.QueryString)
			require.NoError(t, err, "recorded query must parse")
			if maps.EqualFunc(got, want, slices.Equal[[]string]) {
				return slices.Clone(r.Data)
			}
		}
		require.Failf(t, "response must be recorded", "no response is recorded for GET %s?%s", path, query)
		return nil
	}
	firstPage := recorded(executions, "before=1791504001000&since=1791504000000&sort=asc")
	tokenPage := recorded(executions, "before=1791504001000&continuation_token=MTc5MTUwNDAwMDQ1NS82MTcyNzE4Nzc0Njk=&since=1791504000000&sort=asc")
	require.NotEqual(t, firstPage, tokenPage, "the recorded pages must differ")
	otherTickers := recorded(tickers, "contractType=flexible_futures&contractType=futures_inverse&symbol=PF_EURUSD&symbol=PI_XBTUSD")
	ordersTokenPage := recorded(orders, "before=1791507600000&continuation_token=MTc5MTUwNDA5NTAwMC82MTcyNzE4NzcxMDQ%3D&since=1791504000000&sort=asc")
	conversionLog := recorded(accountLog, "before=1791507600000&conversion_details=true&count=2&from=1&info=futures%20liquidation&info=conversion&since=1791504000000&sort=asc&to=5000")
	for _, tc := range []struct {
		name  string
		path  string
		query string
		exp   []byte
	}{
		{"query as recorded", executions, "before=1791504001000&since=1791504000000&sort=asc", firstPage},
		{"parameters in another order", executions, "sort=asc&since=1791504000000&before=1791504001000", firstPage},
		{"token padding unencoded", executions, "before=1791504001000&continuation_token=MTc5MTUwNDAwMDQ1NS82MTcyNzE4Nzc0Njk=&since=1791504000000&sort=asc", tokenPage},
		{"token padding encoded", executions, "before=1791504001000&continuation_token=MTc5MTUwNDAwMDQ1NS82MTcyNzE4Nzc0Njk%3D&since=1791504000000&sort=asc", tokenPage},
		{"token padding encoded and parameters in another order", executions, "sort=asc&since=1791504000000&continuation_token=MTc5MTUwNDAwMDQ1NS82MTcyNzE4Nzc0Njk%3D&before=1791504001000", tokenPage},
		{"token padding encoded in the recording", orders, "before=1791507600000&continuation_token=MTc5MTUwNDA5NTAwMC82MTcyNzE4NzcxMDQ=&since=1791504000000&sort=asc", ordersTokenPage},
		{"token padding encoded in the recording and the request", orders, "before=1791507600000&continuation_token=MTc5MTUwNDA5NTAwMC82MTcyNzE4NzcxMDQ%3D&since=1791504000000&sort=asc", ordersTokenPage},
		{"repeated parameters in another order", tickers, "symbol=PF_EURUSD&symbol=PI_XBTUSD&contractType=flexible_futures&contractType=futures_inverse", otherTickers},
		{"lowercase percent escape", executions, "before=1791504001000&continuation_token=MTc5MTUwNDAwMDQ1NS82MTcyNzE4Nzc0Njk%3d&since=1791504000000&sort=asc", tokenPage},
		{"encoded key", tickers, "contractType=flexible_futures&contractType=futures_inverse&%73ymbol=PF_EURUSD&%73ymbol=PI_XBTUSD", otherTickers},
		{"encoded value", executions, "before=1791504001000&since=1791504000000&sort=%61sc", firstPage},
		{"space as a plus sign", accountLog, "before=1791507600000&conversion_details=true&count=2&from=1&info=futures+liquidation&info=conversion&since=1791504000000&sort=asc&to=5000", conversionLog},
		{"interleaved keys", tickers, "symbol=PF_EURUSD&contractType=flexible_futures&symbol=PI_XBTUSD&contractType=futures_inverse", otherTickers},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, recordedResponse(t, tc.path, tc.query), "recordedResponse should return the response recorded for the query")
		})
	}

	for _, tc := range []struct {
		name  string
		path  string
		query string
	}{
		{"first of each repeated value", tickers, "contractType=flexible_futures&symbol=PF_EURUSD"},
		{"repeated values in another order", tickers, "contractType=futures_inverse&contractType=flexible_futures&symbol=PI_XBTUSD&symbol=PF_EURUSD"},
		{"repeated values split elsewhere", tickers, "contractType=flexible_futures&contractType=futures_inverse&symbol=PF_EURUSDPI&symbol=_XBTUSD"},
		{"other values for the recorded parameters", tickers, "contractType=flexible_futures&contractType=futures_inverse&symbol=PF_EURUSD&symbol=PF_XBTUSD"},
		{"different token", executions, "before=1791504001000&continuation_token=NTc5MTUwNDAwMDQ1NS82MTcyNzE4Nzc0Njk=&since=1791504000000&sort=asc"},
		{"before a millisecond later", executions, "before=1791504001001&since=1791504000000&sort=asc"},
		{"since a millisecond later", executions, "before=1791504001000&since=1791504000001&sort=asc"},
		{"different sort", executions, "before=1791504001000&since=1791504000000&sort=desc"},
		{"missing sort", executions, "before=1791504001000&since=1791504000000"},
		{"extra trailing key", executions, "before=1791504001000&since=1791504000000&sort=asc&tradeable=PF_XBTUSD"},
		{"extra count", executions, "before=1791504001000&count=2&since=1791504000000&sort=asc"},
		{"different first symbol", tickers, "contractType=flexible_futures&contractType=futures_inverse&symbol=PF_XBTUSD&symbol=PI_XBTUSD"},
		{"last of each only", tickers, "contractType=futures_inverse&symbol=PI_XBTUSD"},
		{"reversed contractType only", tickers, "contractType=futures_inverse&contractType=flexible_futures&symbol=PF_EURUSD&symbol=PI_XBTUSD"},
		{"reversed symbol only", tickers, "contractType=flexible_futures&contractType=futures_inverse&symbol=PI_XBTUSD&symbol=PF_EURUSD"},
		{"different second contract type", tickers, "contractType=flexible_futures&contractType=options&symbol=PF_EURUSD&symbol=PI_XBTUSD"},
		{"extra value", tickers, "contractType=flexible_futures&contractType=futures_inverse&symbol=PF_EURUSD&symbol=PI_XBTUSD&symbol=PF_XBTUSD"},
		{"repeated value duplicated", tickers, "contractType=flexible_futures&contractType=futures_inverse&symbol=PF_EURUSD&symbol=PI_XBTUSD&symbol=PI_XBTUSD"},
		{"repeated contract type duplicated", tickers, "contractType=flexible_futures&contractType=futures_inverse&contractType=futures_inverse&symbol=PF_EURUSD&symbol=PI_XBTUSD"},
		{"empty value", tickers, "symbol="},
		{"extra empty value", tickers, "contractType=flexible_futures&contractType=futures_inverse&contractType=&symbol=PF_EURUSD&symbol=PI_XBTUSD"},
		{"different case in token", executions, "before=1791504001000&continuation_token=MTC5MTUwNDAwMDQ1NS82MTcyNzE4Nzc0Njk=&since=1791504000000&sort=asc"},
		{"lowercase symbols", tickers, "contractType=flexible_futures&contractType=futures_inverse&symbol=pf_eurusd&symbol=pi_xbtusd"},
		{"uppercase contract types", tickers, "contractType=FLEXIBLE_FUTURES&contractType=FUTURES_INVERSE&symbol=PF_EURUSD&symbol=PI_XBTUSD"},
		{"different key case", tickers, "contracttype=flexible_futures&contracttype=futures_inverse&symbol=PF_EURUSD&symbol=PI_XBTUSD"},
		{"values joined by a comma", tickers, "contractType=flexible_futures&contractType=futures_inverse&symbol=PF_EURUSD%2CPI_XBTUSD"},
		{"values joined by a space", tickers, "contractType=flexible_futures&contractType=futures_inverse&symbol=PF_EURUSD+PI_XBTUSD"},
		{"values joined by an encoded ampersand", tickers, "contractType=flexible_futures&contractType=futures_inverse&symbol=PF_EURUSD%26PI_XBTUSD"},
		{"contract types joined by a comma", tickers, "contractType=flexible_futures%2Cfutures_inverse&symbol=PF_EURUSD&symbol=PI_XBTUSD"},
		{"padded symbol", tickers, "contractType=flexible_futures&contractType=futures_inverse&symbol=PF_EURUSD&symbol=PI_XBTUSD+"},
		{"padded contract type", tickers, "contractType=flexible_futures&contractType=futures_inverse+&symbol=PF_EURUSD&symbol=PI_XBTUSD"},
		{"padded key", tickers, "contractType=flexible_futures&contractType=futures_inverse&symbol+=PF_EURUSD&symbol+=PI_XBTUSD"},
		{"missing token padding", executions, "before=1791504001000&continuation_token=MTc5MTUwNDAwMDQ1NS82MTcyNzE4Nzc0Njk&since=1791504000000&sort=asc"},
		{"double escaped padding", executions, "before=1791504001000&continuation_token=MTc5MTUwNDAwMDQ1NS82MTcyNzE4Nzc0Njk%253D&since=1791504000000&sort=asc"},
		{"encoded separator", executions, "before=1791504001000%26since%3D1791504000000&sort=asc"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			failures := testutils.RecordFailures(t, func(tb testing.TB) {
				tb.Helper()
				recordedResponse(tb, tc.path, tc.query)
			})
			require.Len(t, failures, 1, "recordedResponse must report one failure")
			assert.Contains(t, failures[0], "no response is recorded for GET "+tc.path+"?"+tc.query, "recordedResponse should report that no response is recorded for the query")
		})
	}

	t.Run("copy", func(t *testing.T) {
		t.Parallel()
		b := recordedResponse(t, executions, "before=1791504001000&since=1791504000000&sort=asc")
		b[0] = 0
		assert.Equal(t, firstPage, recordedResponse(t, executions, "before=1791504001000&since=1791504000000&sort=asc"), "recordedResponse should return a copy the caller may change")
	})
}

// newRouteTestExchange returns an exchange named after the test whose REST requests are answered with the body routes
// holds for their path, which newHTTPTestExchange prefixes with /derivatives for the v3 API and /api for the history
// and charts APIs
func newRouteTestExchange(t *testing.T, routes map[string][]byte) *Exchange {
	t.Helper()
	return newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		body, ok := routes[r.URL.Path]
		if !assert.Truef(t, ok, "%s should not be requested", r.URL.Path) {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_, err := w.Write(body)
		assert.NoError(t, err, "Write should not error")
	})
}

// newErrorReplyTestExchange returns an exchange named after the test whose every REST request is answered with an
// error, as each API reports one: Spot REST in its error array, the v3 API with an error result, the history API with
// a status and reason, and the charts API with a plain text error status
func newErrorReplyTestExchange(t *testing.T) *Exchange {
	t.Helper()
	return newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		status, body := http.StatusBadRequest, "Invalid resolution"
		switch {
		case strings.HasPrefix(r.URL.Path, "/0/"):
			status, body = http.StatusOK, `{"error":["EService:Unavailable"]}`
		case strings.HasPrefix(r.URL.Path, "/derivatives/"):
			status, body = http.StatusOK, `{"result":"error","serverTime":"2026-10-09T02:29:09.686Z","error":"apiLimitExceeded"}`
		case strings.HasPrefix(r.URL.Path, "/api/history/"):
			body = `{"status":"bad_request","reason":"The request could not be understood by the server due malformed syntax."}`
		}
		w.WriteHeader(status)
		_, err := w.Write([]byte(body))
		assert.NoError(t, err, "Write should not error")
	})
}

// boundedContext returns the test's context, which in mock runs ends at its hundredth request, so a pager that stops
// advancing over pages served locally fails the test rather than spinning until go test's timeout. Live runs keep no
// bound, as Kraken can hold more pages than that
func boundedContext(t *testing.T) context.Context {
	t.Helper()
	if !mockTests {
		return t.Context()
	}
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	var requests atomic.Uint64
	return httptrace.WithClientTrace(ctx, &httptrace.ClientTrace{GetConn: func(string) {
		if requests.Add(1) == 100 {
			assert.Fail(t, "a pager should stop after its last page")
			cancel()
		}
	}})
}

// newMarginTestExchange returns a test exchange that also stores margin pairs, an asset the wrapper does not support,
// so a margin request passes the pair manager's checks and reaches the wrapper's own
func newMarginTestExchange(t *testing.T) *Exchange {
	t.Helper()
	ex := newTestExchange(t)
	require.NoError(t, ex.SetAssetPairStore(asset.Margin, currency.PairStore{
		AssetEnabled:  true,
		Enabled:       currency.Pairs{spotTestPair},
		Available:     currency.Pairs{spotTestPair},
		RequestFormat: &currency.PairFormat{Uppercase: true},
		ConfigFormat:  &currency.PairFormat{Uppercase: true, Delimiter: currency.UnderscoreDelimiter},
	}), "SetAssetPairStore must not error")
	return ex
}

// listedAndExpiredInstruments returns the recorded instruments with the recorded FI_XBTUSD_260828 among them, as a
// listing taken while that contract expired would hold it
func listedAndExpiredInstruments(t *testing.T) []byte {
	t.Helper()
	var listed, expired struct {
		Instruments []json.RawMessage `json:"instruments"`
		Result      string            `json:"result"`
		ServerTime  string            `json:"serverTime"`
	}
	require.NoError(t, json.Unmarshal(recordedResponse(t, "/derivatives/api/v3/instruments", ""), &listed), "Unmarshal must not error for the listed instruments")
	require.NoError(t, json.Unmarshal(recordedResponse(t, "/derivatives/api/v3/instruments", "contractType=futures_inverse&expired=true"), &expired), "Unmarshal must not error for the expired instruments")
	listed.Instruments = append(listed.Instruments, expired.Instruments...)
	b, err := json.Marshal(&listed)
	require.NoError(t, err, "Marshal must not error")
	return b
}

// severalFuturesTickers returns the recorded futures tickers with those of PF_EURUSD and PI_XBTUSD, perpetuals that are
// available but not enabled
func severalFuturesTickers(t *testing.T) []byte {
	t.Helper()
	var listed, others struct {
		Result     string            `json:"result"`
		Tickers    []json.RawMessage `json:"tickers"`
		ServerTime string            `json:"serverTime"`
	}
	require.NoError(t, json.Unmarshal(recordedResponse(t, "/derivatives/api/v3/tickers", ""), &listed), "Unmarshal must not error for the listed tickers")
	require.NoError(t, json.Unmarshal(recordedResponse(t, "/derivatives/api/v3/tickers", "contractType=flexible_futures&contractType=futures_inverse&symbol=PF_EURUSD&symbol=PI_XBTUSD"), &others), "Unmarshal must not error for the other tickers")
	listed.Tickers = append(listed.Tickers, others.Tickers...)
	b, err := json.Marshal(&listed)
	require.NoError(t, err, "Marshal must not error")
	return b
}

// batchOrderIDs returns the order IDs a futures batch order request names
func batchOrderIDs(tb testing.TB, r *http.Request) []string {
	tb.Helper()
	var req futuresBatchOrderJSON
	assert.NoError(tb, json.Unmarshal([]byte(r.URL.Query().Get("json")), &req), "Unmarshal should not error")
	ids := make([]string, len(req.BatchOrder))
	for i := range req.BatchOrder {
		ids[i] = req.BatchOrder[i].OrderID
	}
	return ids
}

// batchCancelledReply returns the reply to a futures batch cancelling orders, those of notFound unknown to Kraken
func batchCancelledReply(ids []string, notFound ...string) []byte {
	statuses := make([]string, len(ids))
	for i, id := range ids {
		status := "cancelled"
		if slices.Contains(notFound, id) {
			status = "notFound"
		}
		statuses[i] = `{"order_id":"` + id + `","orderEvents":[],"status":"` + status + `"}`
	}
	return []byte(`{"result":"success","batchStatus":[` + strings.Join(statuses, ",") + `],"serverTime":"2026-10-09T08:42:00.003Z"}`)
}

func TestBootstrap(t *testing.T) {
	t.Parallel()
	continueBootstrap, err := newErrorReplyTestExchange(t).Bootstrap(t.Context())
	assert.ErrorIs(t, err, errAPIResponse, "Bootstrap should return the error seeding the asset names")
	assert.True(t, continueBootstrap, "Bootstrap should not stop bootstrapping itself when seeding fails")

	ex := newTestExchange(t)
	continueBootstrap, err = ex.Bootstrap(t.Context())
	require.NoError(t, err, "Bootstrap must not error")
	assert.True(t, continueBootstrap, "Bootstrap should continue bootstrapping")
	if !mockTests || ex.HTTPRecording {
		assert.True(t, ex.assetNames.seeded(), "Bootstrap should seed the asset names")
		return
	}
	exp := &assetNames{
		alternative: map[string]string{
			"XBT.M": "XBT.M", "XETH": "ETH", "XXBT": "XBT", "XXDG": "XDG", "ZUSD": "USD",
			"BTC": "XBT", "BTC.M": "XBT.M", "DOGE": "XDG", "ETH": "ETH", "USD": "USD",
		},
		display: map[string]string{"XBT": "BTC", "XBT.M": "BTC.M", "XDG": "DOGE"},
	}
	assert.Equal(t, exp, &ex.assetNames, "Bootstrap should seed the internal and display names of every asset")
}

func TestUpdateOrderExecutionLimits(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	require.ErrorIs(t, ex.UpdateOrderExecutionLimits(t.Context(), asset.Margin), asset.ErrNotSupported, "UpdateOrderExecutionLimits must reject an unsupported asset")
	errEx := newErrorReplyTestExchange(t)
	// The cases share errEx and its server in order, so each also checks that a call keeps nothing from the last
	for _, a := range []asset.Item{asset.Spot, asset.Futures} {
		t.Run(a.String()+" request error", func(t *testing.T) {
			assert.ErrorIsf(t, errEx.UpdateOrderExecutionLimits(t.Context(), a), errAPIResponse, "UpdateOrderExecutionLimits should return the %s request's error", a)
		})
	}

	t.Run("expired futures", func(t *testing.T) {
		t.Parallel()
		if ex.HTTPRecording {
			t.Skip("the expired listing follows the recorded instruments")
		}
		expiredEx := newRouteTestExchange(t, map[string][]byte{"/derivatives/api/v3/instruments": listedAndExpiredInstruments(t)})
		require.NoError(t, expiredEx.UpdateOrderExecutionLimits(t.Context(), asset.Futures), "UpdateOrderExecutionLimits must not error")
		_, err := expiredEx.GetOrderExecutionLimits(asset.Futures, piXBTUSDPair)
		require.NoError(t, err, "UpdateOrderExecutionLimits must load a listed contract's limits")
		_, err = expiredEx.GetOrderExecutionLimits(asset.Futures, fiXBTUSD260828Pair)
		assert.ErrorIs(t, err, limits.ErrOrderLimitNotFound, "UpdateOrderExecutionLimits should not load an expired contract's limits")
	})
	t.Run("spot pairs without a websocket name", func(t *testing.T) {
		t.Parallel()
		var listed strings.Builder
		listed.WriteString(`"XXBTZUSD":{"altname":"XBTUSD","wsname":"XBT/USD"},"XETHZUSD":{"altname":"ETHUSD","wsname":"ETH/USD"}`)
		// Pairs are read in no set order, so most here have no websocket name and they are read three times, to catch a read
		// that ends at one
		for i := range 50 {
			name := "OLD" + strconv.Itoa(i) + "USD"
			listed.WriteString(`,"` + name + `":{"altname":"` + name + `"}`)
		}
		unnamed := newRouteTestExchange(t, map[string][]byte{"/0/public/AssetPairs": []byte(`{"error":[],"result":{` + listed.String() + `}}`)})
		for range 3 {
			started := time.Now()
			require.NoError(t, unnamed.UpdateOrderExecutionLimits(t.Context(), asset.Spot), "UpdateOrderExecutionLimits must not error")
			for _, p := range (currency.Pairs{spotTestPair, ordersETHUSDPair}) {
				l, err := unnamed.GetOrderExecutionLimits(asset.Spot, p)
				require.NoErrorf(t, err, "UpdateOrderExecutionLimits must load the limits of %s, which has a websocket name", p)
				assert.WithinRangef(t, l.UpdatedAt, started, time.Now(), "UpdateOrderExecutionLimits should update the limits of %s", p)
			}
		}
	})
	t.Run("futures expired, suspended and dated", func(t *testing.T) {
		t.Parallel()
		listed := newRouteTestExchange(t, map[string][]byte{"/derivatives/api/v3/instruments": []byte(`{"result":"success","instruments":[{"symbol":"FI_XBTUSD_260828","tradeable":true,"isExpired":true},` +
			`{"symbol":"PF_XBTUSD","tradeable":true,"suspended":true},{"symbol":"FI_XBTUSD_270326","tradeable":true,"lastTradingTime":"2027-03-26T15:00:00Z"}],"serverTime":"2026-10-09T00:35:07.66Z"}`)})
		require.NoError(t, listed.UpdateOrderExecutionLimits(t.Context(), asset.Futures), "UpdateOrderExecutionLimits must not error")
		_, err := listed.GetOrderExecutionLimits(asset.Futures, futuresTestPair)
		assert.NoError(t, err, "UpdateOrderExecutionLimits should load a suspended contract's limits")
		l, err := listed.GetOrderExecutionLimits(asset.Futures, currency.NewPairWithDelimiter("FI", "XBTUSD_270326", currency.UnderscoreDelimiter))
		require.NoError(t, err, "UpdateOrderExecutionLimits must load a dated contract's limits")
		assert.Equal(t, time.Date(2027, 3, 26, 15, 0, 0, 0, time.UTC), l.Expiry, "UpdateOrderExecutionLimits should load when a dated contract last trades")
	})

	if !mockTests {
		// The cases share ex in order, so each also checks that a call keeps nothing from the last
		for a, p := range map[asset.Item]currency.Pair{asset.Spot: spotTestPair, asset.Futures: futuresTestPair} {
			t.Run("live "+a.String(), func(t *testing.T) {
				require.NoErrorf(t, ex.UpdateOrderExecutionLimits(t.Context(), a), "UpdateOrderExecutionLimits must not error for %s", a)
				l, err := ex.GetOrderExecutionLimits(a, p)
				require.NoErrorf(t, err, "GetOrderExecutionLimits must not error for %s", a)
				assert.Positivef(t, l.PriceStepIncrementSize, "UpdateOrderExecutionLimits should load the %s tick size", a)
			})
		}
		return
	}

	// Every listed pair's limits are loaded, whatever its status
	spotKey := func(base, quote currency.Code) key.ExchangeAssetPair {
		return key.NewExchangeAssetPair(ex.Name, asset.Spot, currency.NewPair(base, quote))
	}
	futuresKey := func(p currency.Pair) key.ExchangeAssetPair {
		return key.NewExchangeAssetPair(ex.Name, asset.Futures, p)
	}
	for _, tc := range []struct {
		a   asset.Item
		exp []limits.MinMaxLevel
	}{
		{
			a: asset.Spot,
			exp: []limits.MinMaxLevel{
				{Key: spotKey(currency.XBT, currency.USD), PriceStepIncrementSize: 0.1, MinimumBaseAmount: 0.00005, MinimumQuoteAmount: 0.5, AmountStepIncrementSize: 1e-8, QuoteStepIncrementSize: 1e-5},
				{Key: spotKey(currency.XDG, currency.USD), PriceStepIncrementSize: 1e-7, MinimumBaseAmount: 50, MinimumQuoteAmount: 0.5, AmountStepIncrementSize: 1e-8, QuoteStepIncrementSize: 1e-9},
				{Key: spotKey(currency.ETH, currency.XBT), PriceStepIncrementSize: 1e-6, MinimumBaseAmount: 0.001, MinimumQuoteAmount: 0.00002, AmountStepIncrementSize: 1e-8, QuoteStepIncrementSize: 1e-10},
				{Key: spotKey(currency.ACA, currency.USD), PriceStepIncrementSize: 1e-5, MinimumBaseAmount: 12000, MinimumQuoteAmount: 0.5, AmountStepIncrementSize: 1e-8, QuoteStepIncrementSize: 1e-5},
				{Key: spotKey(currency.NewCode("AIO"), currency.EUR), PriceStepIncrementSize: 1e-5, MinimumBaseAmount: 130, MinimumQuoteAmount: 0.45, AmountStepIncrementSize: 1e-5, QuoteStepIncrementSize: 1e-5},
			},
		},
		{
			// A contract's precision is its minimum and step size, and a negative precision a power of ten
			a: asset.Futures,
			exp: []limits.MinMaxLevel{
				{Key: futuresKey(pfAnthropicXUSDPair), PriceStepIncrementSize: 0.01, MinimumBaseAmount: 0.01, AmountStepIncrementSize: 0.01, Listed: time.Date(2026, 6, 15, 11, 21, 55, 0, time.UTC)},
				{Key: futuresKey(piXBTUSDPair), PriceStepIncrementSize: 0.5, MinimumBaseAmount: 1, AmountStepIncrementSize: 1, Listed: time.Date(2018, 8, 31, 0, 0, 0, 0, time.UTC)},
				{Key: futuresKey(pfEURUSDPair), PriceStepIncrementSize: 1e-5, MinimumBaseAmount: 10, AmountStepIncrementSize: 10, Listed: time.Date(2025, 4, 17, 12, 59, 47, 0, time.UTC)},
			},
		},
	} {
		t.Run(tc.a.String(), func(t *testing.T) {
			t.Parallel()
			started := time.Now()
			require.NoError(t, ex.UpdateOrderExecutionLimits(t.Context(), tc.a), "UpdateOrderExecutionLimits must not error")
			if ex.HTTPRecording {
				return
			}
			loaded := make([]limits.MinMaxLevel, len(tc.exp))
			for i := range tc.exp {
				l, err := limits.GetOrderExecutionLimits(tc.exp[i].Key)
				require.NoErrorf(t, err, "GetOrderExecutionLimits must not error for %s", tc.exp[i].Key.Pair())
				assert.WithinRangef(t, l.UpdatedAt, started, time.Now(), "UpdateOrderExecutionLimits should stamp the %s limits when loading them", tc.exp[i].Key.Pair())
				l.UpdatedAt = time.Time{}
				loaded[i] = l
			}
			assert.Equal(t, tc.exp, loaded, "UpdateOrderExecutionLimits should load every pair's limits")
		})
	}
}

func TestSpotPairFromWebsocketName(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		exp  currency.Pair
		ok   bool
	}{
		{name: "XBT/USD", exp: currency.NewPair(currency.XBT, currency.USD), ok: true},
		{name: "XDG/USD", exp: currency.NewPair(currency.XDG, currency.USD), ok: true},
		{name: "ETH/XBT", exp: currency.NewPair(currency.ETH, currency.XBT), ok: true},
		{name: "XBTUSD"},
		{name: "/USD"},
		{name: "XBT/"},
		{name: ""},
	} {
		t.Run(strconv.Quote(tc.name), func(t *testing.T) {
			t.Parallel()
			pair, ok := spotPairFromWebsocketName(tc.name)
			assert.Equalf(t, tc.ok, ok, "spotPairFromWebsocketName should report whether %q names a pair", tc.name)
			assert.Equalf(t, tc.exp, pair, "spotPairFromWebsocketName should return the pair %q names", tc.name)
		})
	}
}

func TestFetchTradablePairs(t *testing.T) {
	t.Parallel()
	_, err := e.FetchTradablePairs(t.Context(), asset.Margin)
	require.ErrorIs(t, err, asset.ErrNotSupported, "FetchTradablePairs must reject an unsupported asset")
	errEx := newErrorReplyTestExchange(t)
	// The cases share errEx, its server and err in order, so each also checks that a call keeps nothing from the last
	for _, a := range []asset.Item{asset.Spot, asset.Futures} {
		t.Run(a.String()+" request error", func(t *testing.T) {
			_, err = errEx.FetchTradablePairs(t.Context(), a)
			assert.ErrorIsf(t, err, errAPIResponse, "FetchTradablePairs should return the %s request's error", a)
		})
	}

	for _, tc := range []struct {
		a   asset.Item
		exp currency.Pairs
	}{
		// Spot pairs are named as their websocket names name them, and those whose status is not online are left out
		{a: asset.Spot, exp: currency.Pairs{currency.NewPair(currency.ETH, currency.XBT), currency.NewPair(currency.XBT, currency.USD), currency.NewPair(currency.XDG, currency.USD)}},
		{a: asset.Futures, exp: currency.Pairs{pfAnthropicXUSDPair, pfEURUSDPair, piXBTUSDPair}},
	} {
		t.Run(tc.a.String(), func(t *testing.T) {
			t.Parallel()
			result, err := e.FetchTradablePairs(t.Context(), tc.a)
			require.NoError(t, err, "FetchTradablePairs must not error")
			if !mockTests || e.HTTPRecording {
				assert.NotEmpty(t, result, "FetchTradablePairs should return pairs")
				return
			}
			assert.Equal(t, tc.exp, common.SortStrings(result), "FetchTradablePairs should return every tradable pair")
		})
	}

	t.Run("expired futures", func(t *testing.T) {
		t.Parallel()
		if e.HTTPRecording {
			t.Skip("the expired listing follows the recorded instruments")
		}
		ex := newRouteTestExchange(t, map[string][]byte{"/derivatives/api/v3/instruments": listedAndExpiredInstruments(t)})
		result, err := ex.FetchTradablePairs(t.Context(), asset.Futures)
		require.NoError(t, err, "FetchTradablePairs must not error")
		assert.Equal(t, currency.Pairs{pfAnthropicXUSDPair, piXBTUSDPair, pfEURUSDPair}, result, "FetchTradablePairs should leave out an expired contract")
	})
}

func TestUpdateTradablePairs(t *testing.T) {
	t.Parallel()

	for _, tc := range []struct {
		name        string
		newExchange func(*testing.T) *Exchange
		errs        []error
	}{
		{name: "every asset's request failing leaves the pairs as they were", newExchange: newErrorReplyTestExchange, errs: []error{errAPIResponse}},
		{
			name: "every asset returning no pairs leaves the pairs as they were",
			newExchange: func(t *testing.T) *Exchange {
				t.Helper()
				return newRouteTestExchange(t, map[string][]byte{
					"/0/public/AssetPairs":            []byte(`{"error":[],"result":{}}`),
					"/derivatives/api/v3/instruments": []byte(`{"result":"success","instruments":[],"serverTime":"2026-10-09T00:34:13.523Z"}`),
				})
			},
			errs: []error{currency.ErrCurrencyPairsEmpty},
		},
		{
			name: "every asset failing for its own reason leaves the pairs as they were",
			newExchange: func(t *testing.T) *Exchange {
				t.Helper()
				return newRouteTestExchange(t, map[string][]byte{
					"/0/public/AssetPairs":            []byte(`{"error":["EService:Unavailable"]}`),
					"/derivatives/api/v3/instruments": []byte(`{"result":"success","instruments":[],"serverTime":"2026-10-09T00:34:13.523Z"}`),
				})
			},
			errs: []error{errAPIResponse, currency.ErrCurrencyPairsEmpty},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := tc.newExchange(t)
			// With no pair enabled, a pair enabled from those still available would change the pairs though none updated
			assets := ex.GetAssetTypes(false)
			available := make(map[asset.Item]currency.Pairs, len(assets))
			for _, a := range assets {
				require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, nil, true), "StorePairs must not error for %s", a)
				pairs, err := ex.GetAvailablePairs(a)
				require.NoErrorf(t, err, "GetAvailablePairs must not error for %s", a)
				require.NotEmptyf(t, pairs, "%s pairs must be available to enable", a)
				available[a] = pairs
			}
			err := ex.UpdateTradablePairs(t.Context())
			for _, want := range tc.errs {
				assert.ErrorIsf(t, err, want, "UpdateTradablePairs should return the %v error", want)
			}
			for _, a := range assets {
				assert.ErrorContainsf(t, err, a.String()+": ", "UpdateTradablePairs should return the %s error", a)
				pairs, err := ex.GetAvailablePairs(a)
				require.NoErrorf(t, err, "GetAvailablePairs must not error for %s", a)
				assert.Equalf(t, available[a], pairs, "UpdateTradablePairs should leave the %s pairs available", a)
				enabled, err := ex.GetEnabledPairs(a)
				require.NoErrorf(t, err, "GetEnabledPairs must not error for %s", a)
				assert.Emptyf(t, enabled, "UpdateTradablePairs should enable no %s pair", a)
			}
		})
	}

	ex := newTestExchange(t)
	// newPartialEx returns an exchange with no spot pair stored and none enabled, whose spot pairs Kraken refuses to list
	newPartialEx := func(t *testing.T) *Exchange {
		t.Helper()
		if ex.HTTPRecording {
			t.Skip("the pairs follow the recorded instruments")
		}
		partialEx := newRouteTestExchange(t, map[string][]byte{
			"/0/public/AssetPairs":            []byte(`{"error":["EService:Unavailable"]}`),
			"/derivatives/api/v3/instruments": recordedResponse(t, "/derivatives/api/v3/instruments", ""),
		})
		require.NoError(t, partialEx.CurrencyPairs.StorePairs(asset.Spot, nil, false), "StorePairs must not error")
		for _, a := range partialEx.GetAssetTypes(false) {
			require.NoErrorf(t, partialEx.CurrencyPairs.StorePairs(a, nil, true), "StorePairs must not error for %s", a)
		}
		return partialEx
	}
	t.Run("one asset failing still enables a pair from those updated", func(t *testing.T) {
		t.Parallel()
		// The pair enabled can only come from the futures pairs that updated
		partialEx := newPartialEx(t)
		err := partialEx.UpdateTradablePairs(t.Context())
		assert.ErrorIs(t, err, errAPIResponse, "UpdateTradablePairs should return the spot request's error")
		assert.ErrorContains(t, err, "spot: ", "UpdateTradablePairs should name the asset that failed")
		enabled, err := partialEx.GetEnabledPairs(asset.Futures)
		require.NoError(t, err, "GetEnabledPairs must not error")
		require.Len(t, enabled, 1, "UpdateTradablePairs must enable a futures pair")
		assert.Contains(t, currency.Pairs{pfAnthropicXUSDPair, pfEURUSDPair, piXBTUSDPair}, enabled[0], "UpdateTradablePairs should enable one of the futures pairs it updated")
	})

	t.Run("one asset failing returns its error though no pair could be enabled", func(t *testing.T) {
		t.Parallel()
		// Futures is disabled, so no pair can be enabled from the futures pairs that update
		partialEx := newPartialEx(t)
		require.NoError(t, partialEx.CurrencyPairs.SetAssetEnabled(asset.Futures, false), "SetAssetEnabled must not error")
		err := partialEx.UpdateTradablePairs(t.Context())
		assert.ErrorIs(t, err, errAPIResponse, "UpdateTradablePairs should return the spot request's error")
		assert.NotErrorIs(t, err, currency.ErrCurrencyPairsEmpty, "UpdateTradablePairs should not return the error from enabling a pair")
		pairs, err := partialEx.GetAvailablePairs(asset.Futures)
		require.NoError(t, err, "GetAvailablePairs must not error")
		assert.Equal(t, currency.Pairs{pfAnthropicXUSDPair, pfEURUSDPair, piXBTUSDPair}, common.SortStrings(pairs), "UpdateTradablePairs should update the disabled futures pairs")
	})

	t.Run("spot in maintenance", func(t *testing.T) {
		t.Parallel()
		if ex.HTTPRecording {
			t.Skip("the pairs follow the recorded instruments")
		}
		// During maintenance no spot pair is online, which leaves no spot pairs to update
		var assetPairs struct {
			Error  []string                   `json:"error"`
			Result map[string]json.RawMessage `json:"result"`
		}
		require.NoError(t, json.Unmarshal(recordedResponse(t, "/0/public/AssetPairs", ""), &assetPairs), "Unmarshal must not error")
		for name, info := range assetPairs.Result {
			if status, err := jsonparser.GetString(info, "status"); err == nil && status == "online" {
				delete(assetPairs.Result, name)
			}
		}
		offline, err := json.Marshal(&assetPairs)
		require.NoError(t, err, "Marshal must not error")
		maintenanceEx := newRouteTestExchange(t, map[string][]byte{
			"/0/public/AssetPairs":            offline,
			"/derivatives/api/v3/instruments": recordedResponse(t, "/derivatives/api/v3/instruments", ""),
		})
		err = maintenanceEx.UpdateTradablePairs(t.Context())
		assert.ErrorIs(t, err, currency.ErrCurrencyPairsEmpty, "UpdateTradablePairs should report that no spot pair is tradable")
		pairs, err := maintenanceEx.GetAvailablePairs(asset.Futures)
		require.NoError(t, err, "GetAvailablePairs must not error")
		assert.Equal(t, currency.Pairs{pfAnthropicXUSDPair, pfEURUSDPair, piXBTUSDPair}, common.SortStrings(pairs), "UpdateTradablePairs should still update the futures pairs")
	})

	if !mockTests {
		require.NoError(t, ex.UpdateTradablePairs(t.Context()), "UpdateTradablePairs must not error")
		// The cases share ex in order, so each also checks that a call keeps nothing from the last
		for _, a := range ex.GetAssetTypes(false) {
			t.Run("live "+a.String(), func(t *testing.T) {
				available, err := ex.GetAvailablePairs(a)
				require.NoErrorf(t, err, "GetAvailablePairs must not error for %s", a)
				assert.NotEmptyf(t, available, "UpdateTradablePairs should store %s pairs", a)
				enabled, err := ex.GetEnabledPairs(a)
				require.NoErrorf(t, err, "GetEnabledPairs must not error for %s", a)
				assert.NotEmptyf(t, enabled, "UpdateTradablePairs should leave a %s pair enabled", a)
			})
		}
		return
	}
	// PF_XBTUSD is not among the recorded instruments, so it is disabled while PI_XBTUSD stays enabled
	require.NoError(t, ex.CurrencyPairs.EnablePair(asset.Futures, piXBTUSDPair), "EnablePair must not error")
	require.NoError(t, ex.UpdateTradablePairs(t.Context()), "UpdateTradablePairs must not error")
	if ex.HTTPRecording {
		return
	}
	type pairs struct {
		available, enabled currency.Pairs
	}
	exp := map[asset.Item]pairs{
		asset.Spot:    {available: currency.Pairs{ethXBTPair, wsTestPair, wsTestDOGEPair}, enabled: currency.Pairs{wsTestPair}},
		asset.Futures: {available: currency.Pairs{pfAnthropicXUSDPair, pfEURUSDPair, piXBTUSDPair}, enabled: currency.Pairs{piXBTUSDPair}},
	}
	stored := make(map[asset.Item]pairs, len(exp))
	for a := range exp {
		available, err := ex.GetAvailablePairs(a)
		require.NoErrorf(t, err, "GetAvailablePairs must not error for %s", a)
		enabled, err := ex.GetEnabledPairs(a)
		require.NoErrorf(t, err, "GetEnabledPairs must not error for %s", a)
		stored[a] = pairs{available: common.SortStrings(available), enabled: common.SortStrings(enabled)}
	}
	assert.Equal(t, exp, stored, "UpdateTradablePairs should store each asset's tradable pairs, keeping the enabled pairs still listed")
}

// spotTickers returns the spot tickers the recorded tickers update for the test configuration's available pairs
func spotTickers(exchangeName string) map[currency.Pair]*ticker.Price {
	return map[currency.Pair]*ticker.Price{
		wsTestPair: {
			Last: 82052.5, LastSize: 0.05117595, VolumeWeightedAveragePrice: 81847.63078, High: 83234.8, Low: 80328.6,
			Bid: 82052.4, BidSize: 1, Ask: 82052.5, AskSize: 3, BaseVolume: 4071.87007428, Open: 81683.8,
			Pair: wsTestPair, ExchangeName: exchangeName, AssetType: asset.Spot,
		},
		wsTestDOGEPair: {
			Last: 0.0848564, LastSize: 2984.51301529, VolumeWeightedAveragePrice: 0.08513219, High: 0.0892476, Low: 0.0810467,
			Bid: 0.0848346, BidSize: 1688, Ask: 0.0848406, AskSize: 13040, BaseVolume: 126427370.85487261, Open: 0.0839854,
			Pair: wsTestDOGEPair, ExchangeName: exchangeName, AssetType: asset.Spot,
		},
		ethXBTPair: {
			Last: 0.030282, LastSize: 0.01194053, VolumeWeightedAveragePrice: 0.030249, High: 0.031068, Low: 0.02981,
			Bid: 0.030276, BidSize: 1, Ask: 0.030277, AskSize: 3, BaseVolume: 994.3151442, Open: 0.030291,
			Pair: ethXBTPair, ExchangeName: exchangeName, AssetType: asset.Spot,
		},
		solUSDPair: {
			Last: 109.79, LastSize: 0.03102377, VolumeWeightedAveragePrice: 110.17342, High: 116.67, Low: 105.57,
			Bid: 109.78, BidSize: 10, Ask: 109.79, AskSize: 135, BaseVolume: 692573.12208018, Open: 109.52,
			Pair: solUSDPair, ExchangeName: exchangeName, AssetType: asset.Spot,
		},
	}
}

// futuresTicker returns the PF_XBTUSD ticker the recorded futures tickers update
func futuresTicker(exchangeName string) *ticker.Price {
	return &ticker.Price{
		Last: 81783, LastSize: 0.0099, VolumeWeightedAveragePrice: 81911.2221714, High: 83487, Low: 80320,
		Bid: 81782, BidSize: 0.0225, Ask: 81784, AskSize: 0.0873, BaseVolume: 8076.6192, QuoteVolume: 661565749.685,
		Open: 83241, PercentChange24Hour: -1.75, OpenInterest: 2357.1126, MarkPrice: 81780.434623335, IndexPrice: 81770.17,
		Pair: futuresTestPair, ExchangeName: exchangeName, AssetType: asset.Futures,
		LastUpdated: futuresTradingTestTime(0, 34, 8, 878),
	}
}

// storedTickers returns the tickers an exchange stored for an asset, sorted by pair
func storedTickers(t *testing.T, exchangeName string, a asset.Item) []*ticker.Price {
	t.Helper()
	tickers, err := ticker.GetExchangeTickers(exchangeName)
	require.NoError(t, err, "GetExchangeTickers must not error")
	tickers = slices.DeleteFunc(tickers, func(p *ticker.Price) bool { return p.AssetType != a })
	slices.SortFunc(tickers, func(a, b *ticker.Price) int { return strings.Compare(a.Pair.String(), b.Pair.String()) })
	return tickers
}

func TestUpdateTickers(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, e.UpdateTickers(t.Context(), asset.Margin), asset.ErrNotSupported, "UpdateTickers must reject an unsupported asset")
	errEx := newErrorReplyTestExchange(t)
	assert.ErrorIs(t, errEx.UpdateTickers(t.Context(), asset.Spot), errAPIResponse, "UpdateTickers should return the spot request's error with the assets unseeded")
	assert.ErrorIs(t, errEx.UpdateTickers(t.Context(), asset.Futures), errAPIResponse, "UpdateTickers should return the futures request's error")
	seedTestAssetNames(errEx)
	assert.ErrorIs(t, errEx.UpdateTickers(t.Context(), asset.Spot), errAPIResponse, "UpdateTickers should return the spot request's error")

	ex := newTestExchange(t)
	spot := spotTickers(ex.Name)
	for _, tc := range []struct {
		a   asset.Item
		exp []*ticker.Price
	}{
		// The tickers of the Bitnomial venue's BTC/USD:BTNL and of AI/USD, which is not an available pair, are left out
		{a: asset.Spot, exp: []*ticker.Price{spot[ethXBTPair], spot[solUSDPair], spot[wsTestPair], spot[wsTestDOGEPair]}},
		// FF_XBTUSD_261225's ticker is left out, as it is not an available pair
		{a: asset.Futures, exp: []*ticker.Price{futuresTicker(ex.Name)}},
	} {
		t.Run(tc.a.String(), func(t *testing.T) {
			t.Parallel()
			started := time.Now()
			require.NoError(t, ex.UpdateTickers(t.Context(), tc.a), "UpdateTickers must not error")
			assert.False(t, ex.assetNames.seeded(), "UpdateTickers should leave the asset names unseeded")
			result := storedTickers(t, ex.Name, tc.a)
			if !mockTests || ex.HTTPRecording {
				assert.NotEmpty(t, result, "UpdateTickers should store tickers")
				return
			}
			if tc.a == asset.Spot {
				// Spot tickers carry no time, so they are stamped when stored
				for _, p := range result {
					assert.WithinRangef(t, p.LastUpdated, started, time.Now(), "UpdateTickers should stamp the %s ticker when storing it", p.Pair)
					p.LastUpdated = time.Time{}
				}
			}
			assert.Equal(t, tc.exp, result, "UpdateTickers should store every field of the available pairs' tickers")
		})
	}

	t.Run("crossed books", func(t *testing.T) {
		t.Parallel()
		if ex.HTTPRecording {
			t.Skip("the crossed books follow the recorded tickers")
		}
		// As Kraken served some books on 25 September 2026, the ETH/BTC and SOL/USD asks are below their bids
		tickers := recordedResponse(t, "/0/public/Ticker", "assetVersion=1")
		var err error
		for symbol, ask := range map[string]string{"ETH/BTC": `"0.030270"`, "SOL/USD": `"109.70000"`} {
			tickers, err = jsonparser.Set(tickers, []byte(ask), "result", symbol, "a", "[0]")
			require.NoErrorf(t, err, "Set must not error for %s", symbol)
		}
		crossedEx := newRouteTestExchange(t, map[string][]byte{"/0/public/Ticker": tickers})
		seedTestAssetNames(crossedEx)
		started := time.Now()
		err = crossedEx.UpdateTickers(t.Context(), asset.Spot)
		for _, p := range []currency.Pair{ethXBTPair, solUSDPair} {
			t.Run(p.String(), func(t *testing.T) {
				t.Parallel()
				assert.ErrorContainsf(t, err, p.String(), "UpdateTickers should report the %s ticker it rejects", p)
			})
		}
		result := storedTickers(t, crossedEx.Name, asset.Spot)
		for _, p := range result {
			assert.WithinRangef(t, p.LastUpdated, started, time.Now(), "UpdateTickers should stamp the %s ticker when storing it", p.Pair)
			p.LastUpdated = time.Time{}
		}
		stored := spotTickers(crossedEx.Name)
		assert.Equal(t, []*ticker.Price{stored[wsTestPair], stored[wsTestDOGEPair]}, result, "UpdateTickers should store every ticker it does not reject")
	})

	t.Run("several futures", func(t *testing.T) {
		t.Parallel()
		if ex.HTTPRecording {
			t.Skip("the prices follow the recorded tickers")
		}
		severalEx := newRouteTestExchange(t, map[string][]byte{"/derivatives/api/v3/tickers": severalFuturesTickers(t)})
		require.NoError(t, severalEx.UpdateTickers(t.Context(), asset.Futures), "UpdateTickers must not error")
		assert.Equal(t, []*ticker.Price{
			{
				Last: 1.12332, LastSize: 350, VolumeWeightedAveragePrice: 1.12332, High: 1.12345, Low: 1.12298,
				Bid: 1.1218, BidSize: 336, Ask: 1.12603, AskSize: 24644, BaseVolume: 356, QuoteVolume: 399.90192,
				Open: 1.12301, PercentChange24Hour: 0.03, OpenInterest: 4330, MarkPrice: 1.12250993857, IndexPrice: 1.121,
				Pair: pfEURUSDPair, ExchangeName: severalEx.Name, AssetType: asset.Futures,
				LastUpdated: futuresTradingTestTime(0, 34, 8, 878),
			},
			futuresTicker(severalEx.Name),
			{
				Last: 81641.5, LastSize: 1, VolumeWeightedAveragePrice: 82633.52771491, High: 83324, Low: 80576,
				Bid: 81746, BidSize: 81, Ask: 81904.5, AskSize: 95, QuoteVolume: 596102,
				Open: 83224, PercentChange24Hour: -1.9, OpenInterest: 2162910, MarkPrice: 81807.156629089, IndexPrice: 81738.9,
				Pair: piXBTUSDPair, ExchangeName: severalEx.Name, AssetType: asset.Futures,
				LastUpdated: futuresTradingTestTime(0, 34, 8, 878),
			},
		}, storedTickers(t, severalEx.Name, asset.Futures), "UpdateTickers should store each available contract's own ticker")
	})

	t.Run("unreadable symbols", func(t *testing.T) {
		t.Parallel()
		if ex.HTTPRecording {
			t.Skip("the unreadable symbols follow the recorded tickers")
		}
		spotTicker, _, _, err := jsonparser.Get(recordedResponse(t, "/0/public/Ticker", "assetVersion=1"), "result", "BTC/USD")
		require.NoError(t, err, "Get must not error")
		futuresTickers, err := jsonparser.Set(recordedResponse(t, "/derivatives/api/v3/tickers", ""), []byte(`""`), "tickers", "[0]", "symbol")
		require.NoError(t, err, "Set must not error")
		unreadableEx := newRouteTestExchange(t, map[string][]byte{
			"/0/public/Ticker":            []byte(`{"error":[],"result":{"XBTUSD":` + string(spotTicker) + `}}`),
			"/derivatives/api/v3/tickers": futuresTickers,
		})
		seedTestAssetNames(unreadableEx)
		assert.ErrorIs(t, unreadableEx.UpdateTickers(t.Context(), asset.Spot), errInvalidSymbol, "UpdateTickers should reject a spot ticker whose symbol names no pair")
		assert.ErrorIs(t, unreadableEx.UpdateTickers(t.Context(), asset.Futures), currency.ErrSymbolStringEmpty, "UpdateTickers should return the error matching a futures ticker's symbol")
	})
}

func TestUpdateTicker(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	_, err := ex.UpdateTicker(t.Context(), spotTestPair, asset.Margin)
	require.ErrorIs(t, err, asset.ErrNotSupported, "UpdateTicker must reject an unsupported asset")
	_, err = ex.UpdateTicker(t.Context(), currency.EMPTYPAIR, asset.Futures)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "UpdateTicker must reject an empty pair")
	_, err = newErrorReplyTestExchange(t).UpdateTicker(t.Context(), futuresTestPair, asset.Futures)
	assert.ErrorIs(t, err, errAPIResponse, "UpdateTicker should return the request's error")
	_, err = ex.UpdateTicker(t.Context(), currency.NewPair(currency.NewCode("AI"), currency.USD), asset.Spot)
	assert.ErrorIs(t, err, ticker.ErrTickerNotFound, "UpdateTicker should not find the ticker of a pair that is not available")

	for _, tc := range []struct {
		a    asset.Item
		pair currency.Pair
		exp  *ticker.Price
	}{
		{a: asset.Spot, pair: spotTestPair, exp: spotTickers(ex.Name)[wsTestPair]},
		{a: asset.Futures, pair: futuresTestPair, exp: futuresTicker(ex.Name)},
	} {
		t.Run(tc.a.String(), func(t *testing.T) {
			t.Parallel()
			started := time.Now()
			result, err := ex.UpdateTicker(t.Context(), tc.pair, tc.a)
			require.NoError(t, err, "UpdateTicker must not error")
			if !mockTests || ex.HTTPRecording {
				assert.Positive(t, result.Last, "UpdateTicker should return the last price")
				return
			}
			if tc.a == asset.Spot {
				assert.WithinRange(t, result.LastUpdated, started, time.Now(), "UpdateTicker should stamp a spot ticker when storing it")
				result.LastUpdated = time.Time{}
			}
			assert.Equal(t, tc.exp, result, "UpdateTicker should return every field of the ticker")
		})
	}
}

func TestFuturesTickerVolumes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		ticker            FuturesTicker
		expBase, expQuote float64
	}{
		{FuturesTicker{Symbol: "PF_XBTUSD", Volume24Hour: 8076.6192, QuoteVolume24Hour: 661565749.685}, 8076.6192, 661565749.685},
		{FuturesTicker{Symbol: "FF_XBTUSD_261225", Volume24Hour: 48.2406, QuoteVolume24Hour: 3976515.2019}, 48.2406, 3976515.2019},
		// An inverse contract is worth one unit of its quote currency, so its vol24h counts quote currency
		{FuturesTicker{Symbol: "PI_XBTUSD", Volume24Hour: 596069, QuoteVolume24Hour: 596102}, 0, 596102},
		{FuturesTicker{Symbol: "PI_ETHUSD", Volume24Hour: 93853, QuoteVolume24Hour: 93853}, 0, 93853},
	} {
		t.Run(tc.ticker.Symbol, func(t *testing.T) {
			t.Parallel()
			base, quote := futuresTickerVolumes(tc.ticker.Symbol, tc.ticker.Volume24Hour, tc.ticker.QuoteVolume24Hour)
			assert.Equalf(t, [2]float64{tc.expBase, tc.expQuote}, [2]float64{base, quote}, "futuresTickerVolumes should map %s's base and quote volumes", tc.ticker.Symbol)
		})
	}
}

func TestInverseFuturesSymbol(t *testing.T) {
	t.Parallel()
	for symbol, exp := range map[string]bool{
		"PI_XBTUSD":        true,
		"pi_ethusd":        true,
		"FI_XBTUSD_261030": true,
		"PF_XBTUSD":        false,
		"FF_XBTUSD_261225": false,
		"PF_PIUSD":         false,
		"in_xbtusd":        false,
		"":                 false,
	} {
		t.Run(strconv.Quote(symbol), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, inverseFuturesSymbol(symbol), "inverseFuturesSymbol should report whether %q is an inverse contract", symbol)
		})
	}
}

func TestUpdateOrderbook(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	_, err := ex.UpdateOrderbook(t.Context(), currency.EMPTYPAIR, asset.Spot)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "UpdateOrderbook must reject an empty pair")
	_, err = ex.UpdateOrderbook(t.Context(), spotTestPair, asset.Margin)
	require.ErrorIs(t, err, asset.ErrNotSupported, "UpdateOrderbook must reject an asset without pairs")
	_, err = newMarginTestExchange(t).UpdateOrderbook(t.Context(), spotTestPair, asset.Margin)
	require.ErrorIs(t, err, asset.ErrNotSupported, "UpdateOrderbook must reject an unsupported asset")
	disabled := newTestExchange(t)
	require.NoError(t, disabled.CurrencyPairs.SetAssetEnabled(asset.Futures, false), "SetAssetEnabled must not error")
	_, err = disabled.UpdateOrderbook(t.Context(), futuresTestPair, asset.Futures)
	require.ErrorIs(t, err, asset.ErrNotEnabled, "UpdateOrderbook must reject a disabled asset")
	errEx := newErrorReplyTestExchange(t)
	// The cases share errEx, its server and err in order, so each also checks that a call keeps nothing from the last
	for a, p := range map[asset.Item]currency.Pair{asset.Spot: spotTestPair, asset.Futures: futuresTestPair} {
		t.Run(a.String()+" request error", func(t *testing.T) {
			_, err = errEx.UpdateOrderbook(t.Context(), p, a)
			assert.ErrorIsf(t, err, errAPIResponse, "UpdateOrderbook should return the %s request's error", a)
		})
	}

	for _, tc := range []struct {
		a   asset.Item
		exp *orderbook.Book
	}{
		{
			a: asset.Spot,
			exp: &orderbook.Book{
				Bids: orderbook.Levels{{Price: 81854.5, Amount: 0.04}, {Price: 81854.3, Amount: 0.001}, {Price: 81852.3, Amount: 0.001}},
				Asks: orderbook.Levels{{Price: 81854.6, Amount: 2.209}, {Price: 81854.9, Amount: 0.025}, {Price: 81855.4, Amount: 0.118}},
				Pair: spotTestPair,
				// A level's timestamp is when it last changed, so the latest is when the book last changed
				LastUpdated: time.Unix(1791513068, 0),
			},
		},
		{
			a: asset.Futures,
			exp: &orderbook.Book{
				// Kraken sends the bids in ascending price order
				Bids:        orderbook.Levels{{Price: 81783, Amount: 0.1323}, {Price: 81782, Amount: 0.0413}, {Price: 81781, Amount: 0.5012}},
				Asks:        orderbook.Levels{{Price: 81784, Amount: 0.0001}, {Price: 81787, Amount: 0.0267}, {Price: 81788, Amount: 0.0079}},
				Pair:        futuresTestPair,
				LastUpdated: time.Date(2026, 10, 9, 0, 34, 10, 410000000, time.UTC),
			},
		},
	} {
		t.Run(tc.a.String(), func(t *testing.T) {
			t.Parallel()
			started := time.Now()
			result, err := ex.UpdateOrderbook(t.Context(), tc.exp.Pair, tc.a)
			require.NoError(t, err, "UpdateOrderbook must not error")
			if !mockTests || ex.HTTPRecording {
				assert.NotEmpty(t, result.Bids, "UpdateOrderbook should return bids")
				assert.NotEmpty(t, result.Asks, "UpdateOrderbook should return asks")
				return
			}
			assert.WithinRange(t, result.InsertedAt, started, time.Now(), "UpdateOrderbook should insert the book now")
			tc.exp.InsertedAt = result.InsertedAt
			tc.exp.Exchange, tc.exp.Asset, tc.exp.ValidateOrderbook, tc.exp.RestSnapshot = ex.Name, tc.a, true, true
			assert.Equal(t, tc.exp, result, "UpdateOrderbook should return every level of the book")
		})
	}
}

func TestGetRecentTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetRecentTrades(t.Context(), spotTestPair, asset.Margin)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetRecentTrades must reject an unsupported asset")
	errEx := newErrorReplyTestExchange(t)
	// The cases share errEx, its server and err in order, so each also checks that a call keeps nothing from the last
	for a, p := range map[asset.Item]currency.Pair{asset.Spot: spotTestPair, asset.Futures: futuresTestPair} {
		t.Run(a.String()+" request error", func(t *testing.T) {
			_, err = errEx.GetRecentTrades(t.Context(), p, a)
			assert.ErrorIsf(t, err, errAPIResponse, "GetRecentTrades should return the %s request's error", a)
		})
	}

	for _, tc := range []struct {
		a    asset.Item
		pair currency.Pair
		exp  []trade.Data
	}{
		{
			a:    asset.Spot,
			pair: spotTestPair,
			exp: []trade.Data{
				{TID: "110774605", Side: order.Buy, Price: 81854.6, Amount: 0.01158006, Timestamp: time.Unix(0, 1791513068908400500)},
				{TID: "110774606", Side: order.Buy, Price: 81854.6, Amount: 0.00022645, Timestamp: time.Unix(0, 1791513070181931300)},
				{TID: "110774607", Side: order.Buy, Price: 81854.6, Amount: 0.00043336, Timestamp: time.Unix(0, 1791513070542724100)},
			},
		},
		{
			// A liquidation is a trade too
			a:    asset.Futures,
			pair: futuresTestPair,
			exp: []trade.Data{
				{TID: "2a615649-9ca2-4239-99fa-5c6f4a3186f2", Side: order.Buy, Price: 81830, Amount: 0.8988, Timestamp: time.Date(2026, 10, 9, 0, 33, 31, 277047879, time.UTC)},
				{TID: "6469aaa4-09a7-43ab-bc48-29e0021df4d9", Side: order.Sell, Price: 81831, Amount: 0.0357, Timestamp: time.Date(2026, 10, 9, 0, 33, 31, 283564147, time.UTC)},
			},
		},
	} {
		t.Run(tc.a.String(), func(t *testing.T) {
			t.Parallel()
			result, err := e.GetRecentTrades(t.Context(), tc.pair, tc.a)
			require.NoError(t, err, "GetRecentTrades must not error")
			if !mockTests || e.HTTPRecording {
				assert.NotEmpty(t, result, "GetRecentTrades should return trades")
				return
			}
			for i := range tc.exp {
				tc.exp[i].Exchange, tc.exp[i].CurrencyPair, tc.exp[i].AssetType = e.Name, tc.pair, tc.a
			}
			assert.Equal(t, tc.exp, result, "GetRecentTrades should return every trade")
		})
	}
}

// futuresTestExecutions returns the recorded PF_XBTUSD trades of 2026-10-09 00:00:00 UTC, each executed at 455ms
func futuresTestExecutions(exchangeName string) []trade.Data {
	executions := []trade.Data{
		{TID: "9cef6672-8ab8-4d34-8aed-0fd45a9c9851", Price: 81689, Amount: 0.0001},
		{TID: "c75bf7bf-c56e-4434-b1f8-809dfdae866b", Price: 81689, Amount: 0.0002},
		{TID: "e713e9a5-45fe-4668-9631-3b6e0dad20bc", Price: 81689, Amount: 0.0001},
		{TID: "34328430-c402-427f-a339-37c452655b90", Price: 81689, Amount: 0.0001},
		{TID: "81428c1d-82fa-4c9b-9135-668bda674df3", Price: 81689, Amount: 0.0001},
		{TID: "d44890bf-1c7d-4911-8ebd-a618c9f399e2", Price: 81689, Amount: 0.0001},
		{TID: "7a953137-ddab-47f6-94ac-82ffc2eb8bba", Price: 81690, Amount: 0.0002},
		{TID: "fef1801e-6278-40be-bd5f-c79621b65e9d", Price: 81690, Amount: 0.0001},
	}
	for i := range executions {
		executions[i].Exchange, executions[i].CurrencyPair, executions[i].AssetType = exchangeName, futuresTestPair, asset.Futures
		executions[i].Side, executions[i].Timestamp = order.Buy, time.UnixMilli(1791504000455)
	}
	return executions
}

func TestGetHistoricTrades(t *testing.T) {
	t.Parallel()
	now := time.Now()
	_, err := e.GetHistoricTrades(t.Context(), spotTestPair, asset.Spot, time.Time{}, now)
	require.ErrorIs(t, err, common.ErrDateUnset, "GetHistoricTrades must reject a window without a start")
	_, err = e.GetHistoricTrades(t.Context(), spotTestPair, asset.Spot, now, now.Add(-time.Minute))
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetHistoricTrades must reject a window ending before it starts")
	_, err = e.GetHistoricTrades(t.Context(), spotTestPair, asset.Margin, now.Add(-time.Minute), now)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetHistoricTrades must reject an unsupported asset")
	errEx := newErrorReplyTestExchange(t)
	// The cases share errEx, its server and err in order, so each also checks that a call keeps nothing from the last
	for a, p := range map[asset.Item]currency.Pair{asset.Spot: spotTestPair, asset.Futures: futuresTestPair} {
		t.Run(a.String()+" request error", func(t *testing.T) {
			_, err = errEx.GetHistoricTrades(t.Context(), p, a, now.Add(-time.Minute), now)
			assert.ErrorIsf(t, err, errAPIResponse, "GetHistoricTrades should return the %s request's error", a)
		})
	}

	t.Run("futures token repeated", func(t *testing.T) {
		t.Parallel()
		if e.HTTPRecording {
			t.Skip("the pages follow the recorded executions")
		}
		const token = "MTc5MTUwNDAwMDQ1NS82MTcyNzE4Nzc0Njk="
		path := "/api/history/v3/market/PF_XBTUSD/executions"
		firstPage := recordedResponse(t, path, "before=1791504001000&since=1791504000000&sort=asc")
		// A page holding the token it was requested with would be requested again forever
		repeatedPage, err := jsonparser.Set(recordedResponse(t, path, "before=1791504001000&continuation_token="+token+"&since=1791504000000&sort=asc"), []byte(`"`+token+`"`), "continuationToken")
		require.NoError(t, err, "Set must not error")
		var requests atomic.Int32
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			n := requests.Add(1)
			assert.Equal(t, path, r.URL.Path, "GetHistoricTrades should request the market's executions")
			body := firstPage
			switch {
			case n > 2:
				w.WriteHeader(http.StatusBadRequest)
				body = []byte(`{"status":"bad_request","reason":"the listing should have stopped"}`)
			case r.URL.Query().Get("continuation_token") == token:
				body = repeatedPage
			}
			_, err := w.Write(body)
			assert.NoError(t, err, "Write should not error")
		})
		result, err := ex.GetHistoricTrades(t.Context(), futuresTestPair, asset.Futures, time.UnixMilli(1791504000000), time.UnixMilli(1791504001000))
		require.NoError(t, err, "GetHistoricTrades must not error")
		assert.Equal(t, futuresTestExecutions(ex.Name), result, "GetHistoricTrades should stop listing once the continuation token repeats")
	})

	t.Run("futures direction unknown", func(t *testing.T) {
		t.Parallel()
		if e.HTTPRecording {
			t.Skip("the pages follow the recorded executions")
		}
		path := "/api/history/v3/market/PF_XBTUSD/executions"
		page, err := jsonparser.Set(recordedResponse(t, path, "before=1791504001000&since=1791504000000&sort=asc"), []byte(`"Unknown"`), "elements", "[1]", "event", "Execution", "execution", "takerOrder", "direction")
		require.NoError(t, err, "Set must not error")
		page = jsonparser.Delete(page, "continuationToken")
		ex := newRouteTestExchange(t, map[string][]byte{path: page})
		result, err := ex.GetHistoricTrades(boundedContext(t), futuresTestPair, asset.Futures, time.UnixMilli(1791504000000), time.UnixMilli(1791504001000))
		require.NoError(t, err, "GetHistoricTrades must not error")
		exp := futuresTestExecutions(ex.Name)[:2]
		exp[1].Side = order.UnknownSide
		assert.Equal(t, exp, result, "GetHistoricTrades should keep a trade whose side Kraken could not decode")
	})

	spotTestTrades := []string{
		`["76938.50000","0.00006000",1793700290.5141885,"b","l","",114019115]`,
		`["76938.50000","0.00010000",1793700290.5141885,"b","l","",114019116]`,
		`["76938.50000","0.00039811",1793700290.5141885,"b","l","",114019117]`,
		`["76938.50000","0.00060189",1793700298.7861497,"b","m","",114019118]`,
		`["76938.50000","0.00006000",1793700298.7861497,"b","m","",114019119]`,
		`["76938.50000","0.00048741",1793700298.7861497,"b","m","",114019120]`,
		`["76940.70000","0.00006120",1793700298.7861497,"b","m","",114019121]`,
		`["76944.50000","0.00006120",1793700298.78615,"b","m","",114019122]`,
	}
	page := func(last string, trades ...string) string {
		return `{"error":[],"result":{"BTC/USD":[` + strings.Join(trades, ",") + `],"last":"` + last + `"}}`
	}
	for _, tc := range []struct {
		name  string
		pages map[string]string // each page by the cursor it follows
		exp   []string
	}{
		{
			// Paged as Kraken paged XBT/USD's trades on 3 November 2026, where each page ending on the shared time has
			// its cursor past it
			name: "spot window ending on a time trades share across pages",
			pages: map[string]string{
				"1793700290514188418": page("1793700298786149820", spotTestTrades[0:4]...),
				"1793700298786149820": page("1793700298786149832", spotTestTrades[3:5]...),
				"1793700298786149832": page("1793700298786149844", spotTestTrades[4:6]...),
				"1793700298786149844": page("1793700298786149868", spotTestTrades[5:8]...),
			},
			exp: []string{"114019115", "114019116", "114019117", "114019118", "114019119", "114019120", "114019121"},
		},
		{
			name:  "spot page whose cursor does not advance",
			pages: map[string]string{"1793700290514188418": page("1793700290514188418", spotTestTrades[0])},
			exp:   []string{"114019115"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int32
			ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				since := r.URL.Query().Get("since")
				body, ok := tc.pages[since]
				if !assert.Truef(t, ok && int(requests.Add(1)) <= len(tc.pages), "GetHistoricTrades should ask for each page once, not for trades since %s", since) {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				_, _ = w.Write([]byte(body))
			})
			got, err := ex.GetHistoricTrades(boundedContext(t), spotTestPair, asset.Spot, time.Unix(0, 1793700290514188418), time.Unix(0, 1793700298786149700))
			require.NoError(t, err, "GetHistoricTrades must not error")
			ids := make([]string, len(got))
			for i := range got {
				ids[i] = got[i].TID
			}
			slices.Sort(ids)
			assert.Equal(t, tc.exp, ids, "GetHistoricTrades should return every trade up to the window's end")
		})
	}

	if !mockTests {
		end := time.Now().Truncate(time.Second)
		start := end.Add(-time.Minute)
		// The cases share e in order, so each also checks that a call keeps nothing from the last
		for a, p := range map[asset.Item]currency.Pair{asset.Spot: spotTestPair, asset.Futures: futuresTestPair} {
			t.Run("live "+a.String(), func(t *testing.T) {
				result, err := e.GetHistoricTrades(t.Context(), p, a, start, end)
				require.NoErrorf(t, err, "GetHistoricTrades must not error for %s", a)
				for i := range result {
					assert.WithinRangef(t, result[i].Timestamp, start, end, "GetHistoricTrades should return %s trade %d from the window", a, i)
				}
			})
		}
		return
	}

	adiEUR := currency.NewPairWithDelimiter("ADI", "EUR", currency.UnderscoreDelimiter)
	spotTrade := func(pair currency.Pair, id string, side order.Side, price, amount float64, nanoseconds int64) trade.Data {
		return trade.Data{TID: id, Exchange: e.Name, CurrencyPair: pair, AssetType: asset.Spot, Side: side, Price: price, Amount: amount, Timestamp: time.Unix(0, nanoseconds)}
	}
	for _, tc := range []struct {
		name       string
		pair       currency.Pair
		a          asset.Item
		start, end time.Time
		exp        []trade.Data
	}{
		{
			// Since is inclusive, so the second page starts with the trade the first ended on. The window ends before the
			// second page's last trade, which ends the paging
			name:  "spot pages",
			pair:  spotTestPair,
			a:     asset.Spot,
			start: time.Unix(1791512024, 0),
			end:   time.Unix(1791512024, 210000000),
			exp: []trade.Data{
				spotTrade(spotTestPair, "110772754", order.Buy, 81967.1, 0.00646718, 1791512024048369200),
				spotTrade(spotTestPair, "110772755", order.Buy, 81967.1, 0.00117618, 1791512024098315700),
				spotTrade(spotTestPair, "110772756", order.Buy, 81967.1, 0.00058718, 1791512024145396000),
				spotTrade(spotTestPair, "110772757", order.Buy, 81967.1, 0.00364788, 1791512024202772100),
			},
		},
		{
			// Polling from the last trade returns it again without advancing the cursor, which ends the paging
			name:  "spot pages ending at the last trade",
			pair:  adiEUR,
			a:     asset.Spot,
			start: time.Unix(1791395250, 0),
			end:   time.Unix(1791417600, 0),
			exp: []trade.Data{
				spotTrade(adiEUR, "61409", order.Buy, 7.2683, 2.75228, 1791395250093427200),
				spotTrade(adiEUR, "61410", order.Sell, 7.2387, 2.75228, 1791401645809510000),
				spotTrade(adiEUR, "61411", order.Buy, 7.2448, 1.3803, 1791417503590423600),
				spotTrade(adiEUR, "61412", order.Sell, 7.216, 1.3803, 1791417573349830400),
			},
		},
		{
			// A window starting at the last trade's cursor gets that trade on a page whose cursor does not advance, which
			// ends the paging
			name:  "spot window starting at the last trade",
			pair:  adiEUR,
			a:     asset.Spot,
			start: time.Unix(0, 1791417573349830302),
			end:   time.Unix(1791417600, 0),
			exp:   []trade.Data{spotTrade(adiEUR, "61412", order.Sell, 7.216, 1.3803, 1791417573349830400)},
		},
		{
			// An empty page ends the paging
			name:  "spot window after the last trade",
			pair:  adiEUR,
			a:     asset.Spot,
			start: time.Unix(0, 1791417573349830303),
			end:   time.Unix(1791417600, 0),
		},
		{
			// The last page carries no continuation token
			name:  "futures pages",
			pair:  futuresTestPair,
			a:     asset.Futures,
			start: time.UnixMilli(1791504000000),
			end:   time.UnixMilli(1791504001000),
			exp:   futuresTestExecutions(e.Name),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetHistoricTrades(boundedContext(t), tc.pair, tc.a, tc.start, tc.end)
			require.NoError(t, err, "GetHistoricTrades must not error")
			if !e.HTTPRecording {
				assert.Equal(t, tc.exp, result, "GetHistoricTrades should return every trade of the window once")
			}
		})
	}
}

// raiseCandleLimit lifts the exchange's limit on how far back spot candles can be requested, so recorded candles stay
// requestable as they age
func raiseCandleLimit(ex *Exchange) {
	ex.Features.Enabled.Kline.GlobalResultLimit = 1000000
}

func TestGetHistoricCandles(t *testing.T) {
	t.Parallel()
	t.Run("converted interval's current period", func(t *testing.T) {
		t.Parallel()
		// A 12 hour candle is built from three 4 hour candles, which the current period holds only in its last 4 hours
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			from, err := strconv.ParseInt(r.URL.Query().Get("from"), 10, 64)
			assert.NoError(t, err, "ParseInt should not error for the time requested from")
			_, _ = w.Write([]byte(`{"candles":[{"time":` + strconv.FormatInt(from*1000, 10) + `,"open":"100","high":"101","low":"99","close":"100","volume":"1"}],"more_candles":false}`))
		})
		// A period that turned during the request can leave it a past period's, which holds enough, so it is made again
		for {
			start := time.Now().UTC().Truncate(12 * time.Hour)
			_, err := ex.GetHistoricCandles(t.Context(), futuresTestPair, asset.Futures, kline.TwelveHour, start, start.Add(12*time.Hour))
			if time.Now().UTC().Truncate(12 * time.Hour).Equal(start) {
				assert.ErrorIs(t, err, kline.ErrInsufficientCandleData, "GetHistoricCandles should return an error for a converted interval's current period while it holds too few candles")
				return
			}
		}
	})

	// Each asks for three candles a second before the next of those Kraken serves opens
	for _, tc := range []struct {
		name     string
		interval kline.Interval // one minute if unset
		from     kline.Interval // the interval of the candles it is built from, one minute if unset
		back     int            // how many of Kraken's candles back the start is
		limit    uint64         // the GlobalResultLimit a program sets, if any
		built    time.Duration  // how long after the request Kraken builds its reply
		sent     time.Duration  // how long after that it sends it
		listed   int            // how many candles after the start the pair was listed, if not before it
		unsent   bool           // whether the start is refused without asking Kraken
		err      error
	}{
		{name: "spot reply from before the start", back: 719},
		{name: "spot reply built before a candle opens", back: 720, built: time.Second - time.Nanosecond},
		{name: "spot reply sent after a candle opens", back: 720, sent: time.Second},
		{name: "spot start lost as a candle opens", back: 720, built: time.Second, err: kline.ErrRequestExceedsExchangeLimits},
		{name: "spot start lost as one of the candles an interval is built from opens", interval: kline.TenMin, from: kline.FiveMin, back: 720, built: time.Second, err: kline.ErrRequestExceedsExchangeLimits},
		{name: "spot start just out of Kraken's reach", back: 721, unsent: true, err: kline.ErrRequestExceedsExchangeLimits},
		{name: "spot start out of Kraken's reach at a raised limit", back: 800, limit: 1000, err: kline.ErrRequestExceedsExchangeLimits},
		{name: "spot pair listed after the start", back: 720, built: time.Second, listed: 2},
		{name: "spot pair listed a candle after the start, whose reply is that of a start lost", back: 720, built: time.Second, listed: 1, err: kline.ErrRequestExceedsExchangeLimits},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				interval, from := cmp.Or(tc.interval, kline.OneMin).Duration(), cmp.Or(tc.from, kline.OneMin).Duration()
				current := time.Date(2026, 10, 23, 5, 0, 0, 0, time.UTC)
				time.Sleep(time.Until(current.Add(from - time.Second)))
				start := current.Add(-time.Duration(tc.back) * from)
				var listed int64
				if tc.listed != 0 {
					listed = start.Add(time.Duration(tc.listed) * from).Unix()
				}
				ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					assert.False(t, tc.unsent, "GetHistoricCandles should not ask Kraken for candles it does not serve")
					query, step := r.URL.Query(), int64(from.Seconds())
					assert.Equal(t, strconv.FormatInt(step/60, 10), query.Get("interval"), "GetHistoricCandles should ask for the candles the interval is built from")
					since, err := strconv.ParseInt(query.Get("since"), 10, 64)
					assert.NoError(t, err, "ParseInt should not error for the time requested from")
					time.Sleep(tc.built)
					// Kraken serves the current candle and the 720 before it, from the one opening at since
					current := time.Now().Truncate(from).Unix()
					var rows []string
					for at := max(since, current-720*step, listed); at <= current; at += step {
						rows = append(rows, fmt.Sprintf(`[%d,"1","3","0.5","2","1.5","10",4]`, at))
					}
					time.Sleep(tc.sent)
					_, err = fmt.Fprintf(w, `{"error":[],"result":{"BTC/USD":[%s],"last":%d}}`, strings.Join(rows, ","), current-step)
					assert.NoError(t, err, "Fprintf should not error")
				})
				if tc.limit != 0 {
					ex.Features.Enabled.Kline.GlobalResultLimit = tc.limit
				}
				result, err := ex.GetHistoricCandles(t.Context(), spotTestPair, asset.Spot, kline.Interval(interval), start, start.Add(3*interval))
				require.ErrorIs(t, err, tc.err, "GetHistoricCandles must return the expected error")
				if tc.err != nil {
					return
				}
				require.Len(t, result.Candles, 3, "GetHistoricCandles must return every candle of the window")
				for i, c := range result.Candles {
					c.Time = c.Time.UTC()
					exp := kline.Candle{Time: start.Add(time.Duration(i) * time.Minute)}
					if i >= tc.listed {
						exp.Open, exp.High, exp.Low, exp.Close, exp.Volume = 1, 3, 0.5, 2, 10
					}
					assert.Equalf(t, exp, c, "candle %d should be Kraken's, or empty before the pair was listed", i)
				}
			})
		})
	}

	ex := newTestExchange(t)
	end := time.Now().Truncate(time.Hour)
	start := end.Add(-3 * time.Hour)
	_, err := ex.GetHistoricCandles(t.Context(), currency.EMPTYPAIR, asset.Spot, kline.OneHour, start, end)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetHistoricCandles must reject an empty pair")
	_, err = ex.GetHistoricCandles(t.Context(), currency.NewPairWithDelimiter("ETH", "USD", currency.UnderscoreDelimiter), asset.Spot, kline.OneHour, start, end)
	require.ErrorIs(t, err, currency.ErrPairNotEnabled, "GetHistoricCandles must reject a pair that is not enabled")
	_, err = ex.GetHistoricCandles(t.Context(), spotTestPair, asset.Spot, kline.ThirtySecond, start, end)
	require.ErrorIs(t, err, kline.ErrCannotConstructInterval, "GetHistoricCandles must reject an interval it cannot build")
	_, err = ex.GetHistoricCandles(t.Context(), spotTestPair, asset.Spot, kline.OneDay, end.AddDate(0, 0, -1000), end.AddDate(0, 0, -998))
	require.ErrorIs(t, err, kline.ErrRequestExceedsExchangeLimits, "GetHistoricCandles must reject spot candles older than the 720 most recent committed ones")
	_, err = newMarginTestExchange(t).GetHistoricCandles(t.Context(), spotTestPair, asset.Margin, kline.OneHour, start, end)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetHistoricCandles must reject an unsupported asset")
	errEx := newErrorReplyTestExchange(t)
	_, err = errEx.GetHistoricCandles(t.Context(), spotTestPair, asset.Spot, kline.OneHour, start, end)
	assert.ErrorIs(t, err, errAPIResponse, "GetHistoricCandles should return the spot request's error")
	_, err = errEx.GetHistoricCandles(t.Context(), futuresTestPair, asset.Futures, kline.OneHour, start, end)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetHistoricCandles should return the futures request's error")

	if !mockTests {
		// The cases share ex in order, so each also checks that a call keeps nothing from the last
		for a, p := range map[asset.Item]currency.Pair{asset.Spot: spotTestPair, asset.Futures: futuresTestPair} {
			t.Run("live "+a.String(), func(t *testing.T) {
				result, err := ex.GetHistoricCandles(t.Context(), p, a, kline.OneHour, start, end)
				require.NoErrorf(t, err, "GetHistoricCandles must not error for %s", a)
				assert.Lenf(t, result.Candles, 3, "GetHistoricCandles should return every %s candle of the window", a)
			})
		}
		return
	}

	raised := newTestExchange(t)
	raiseCandleLimit(raised)
	candle := func(seconds int64, o, h, l, c, v float64) kline.Candle {
		return kline.Candle{Time: time.Unix(seconds, 0), Open: o, High: h, Low: l, Close: c, Volume: v}
	}
	// Weekly candles start on Mondays, each built from its days' candles
	week := func(days []kline.Candle) kline.Candle {
		w := kline.Candle{Time: days[0].Time, Open: days[0].Open, Low: days[0].Low, Close: days[len(days)-1].Close}
		for i := range days {
			w.High, w.Low, w.Volume = max(w.High, days[i].High), min(w.Low, days[i].Low), w.Volume+days[i].Volume
		}
		return w
	}
	for _, tc := range []struct {
		name       string
		ex         *Exchange
		pair       currency.Pair
		a          asset.Item
		interval   kline.Interval
		start, end time.Time
		exp        []kline.Candle
	}{
		{
			// The day before the window and the days from its end, which the request also returns, are left out
			name:     "spot",
			ex:       raised,
			pair:     spotTestPair,
			a:        asset.Spot,
			interval: kline.OneDay,
			start:    time.Unix(1791158400, 0),
			end:      time.Unix(1791417600, 0),
			exp: []kline.Candle{
				candle(1791158400, 86506.6, 86973.6, 84965.7, 85751.5, 2531.71421762),
				candle(1791244800, 85751.5, 86683.4, 85110.1, 85542.1, 2145.39290006),
				candle(1791331200, 85542.0, 85588.9, 82720.3, 83276.1, 3278.10115136),
			},
		},
		{
			name:     "spot weeks",
			ex:       raised,
			pair:     spotTestPair,
			a:        asset.Spot,
			interval: kline.OneWeek,
			start:    time.Unix(1789344000, 0),
			end:      time.Unix(1790553600, 0),
			exp: []kline.Candle{
				week([]kline.Candle{
					candle(1789344000, 76800.2, 79581.2, 76349.8, 78193.1, 3875.65840124),
					candle(1789430400, 78184.2, 78242.1, 74891.5, 75585.1, 3929.44425693),
					candle(1789516800, 75585.1, 76475.0, 74957.2, 76146.1, 2837.98106161),
					candle(1789603200, 76146.2, 77095.3, 75936.5, 76354.8, 1857.39349184),
					candle(1789689600, 76354.7, 81373.8, 76231.0, 80878.1, 4498.72182339),
					candle(1789776000, 80878.1, 81915.0, 80823.7, 81226.5, 1676.12921419),
					candle(1789862400, 81234.9, 81458.4, 80101.0, 81164.0, 1573.99717196),
				}),
				week([]kline.Candle{
					candle(1789948800, 81164.0, 87446.7, 80839.5, 86593.8, 5026.76127235),
					candle(1790035200, 86598.0, 86705.3, 85100.0, 86196.7, 3199.34411042),
					candle(1790121600, 86199.4, 87274.4, 83501.0, 84384.6, 3504.64548619),
					candle(1790208000, 84384.5, 84914.8, 82832.3, 84380.0, 3362.85864323),
					candle(1790294400, 84380.0, 85247.4, 83163.6, 84090.5, 3084.16569499),
					candle(1790380800, 84090.5, 84451.3, 83777.0, 84426.7, 950.99825725),
					candle(1790467200, 84426.8, 85142.8, 84122.8, 84444.2, 1317.7453689),
				}),
			},
		},
		{
			name:     "futures",
			ex:       raised,
			pair:     futuresTestPair,
			a:        asset.Futures,
			interval: kline.OneHour,
			start:    time.Unix(1791489600, 0),
			end:      time.Unix(1791500400, 0),
			exp: []kline.Candle{
				{Time: time.UnixMilli(1791489600000), Open: 81726, High: 81849, Low: 81640, Close: 81773, Volume: 195.9643},
				{Time: time.UnixMilli(1791493200000), Open: 81773, High: 81773, Low: 81561, Close: 81652, Volume: 82.449},
				{Time: time.UnixMilli(1791496800000), Open: 81652, High: 81898, Low: 81632, Close: 81840, Volume: 83.9653},
			},
		},
		{
			// Get OHLC Data serves only the current candle and up to the 720 most recent committed ones, while the
			// futures charts serve older candles too
			name:     "futures older than the 720 most recent",
			ex:       ex,
			pair:     futuresTestPair,
			a:        asset.Futures,
			interval: kline.OneHour,
			start:    time.Unix(1760000400, 0),
			end:      time.Unix(1760007600, 0),
			exp: []kline.Candle{
				{Time: time.UnixMilli(1760000400000), Open: 121314, High: 121925, Low: 121312, Close: 121869, Volume: 125.4147},
				{Time: time.UnixMilli(1760004000000), Open: 121869, High: 122430, Low: 121714, Close: 122253, Volume: 192.7009000000001},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := tc.ex.GetHistoricCandles(t.Context(), tc.pair, tc.a, tc.interval, tc.start, tc.end)
			require.NoError(t, err, "GetHistoricCandles must not error")
			if tc.ex.HTTPRecording {
				return
			}
			exp := &kline.Item{Exchange: tc.ex.Name, Pair: tc.pair, Asset: tc.a, Interval: tc.interval, Candles: tc.exp}
			assert.Equal(t, exp, result, "GetHistoricCandles should return every candle of the window")
		})
	}
}

func TestGetHistoricCandlesExtended(t *testing.T) {
	t.Parallel()
	start, end := time.Unix(1791489600, 0), time.Unix(1791507600, 0)
	_, err := e.GetHistoricCandlesExtended(t.Context(), spotTestPair, asset.Spot, kline.OneHour, start, end)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetHistoricCandlesExtended must reject spot, whose candles are limited to the current one and up to the 720 most recent committed ones")
	_, err = e.GetHistoricCandlesExtended(t.Context(), futuresTestPair, asset.Futures, kline.ThirtySecond, start, end)
	require.ErrorIs(t, err, kline.ErrCannotConstructInterval, "GetHistoricCandlesExtended must reject an interval it cannot build")
	_, err = newErrorReplyTestExchange(t).GetHistoricCandlesExtended(t.Context(), futuresTestPair, asset.Futures, kline.OneHour, start, end)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetHistoricCandlesExtended should return the request's error")

	ex := newTestExchange(t)
	if !mockTests {
		recent := time.Now().Truncate(time.Hour)
		result, err := ex.GetHistoricCandlesExtended(t.Context(), futuresTestPair, asset.Futures, kline.OneHour, recent.Add(-6*time.Hour), recent)
		require.NoError(t, err, "GetHistoricCandlesExtended must not error")
		assert.Len(t, result.Candles, 6, "GetHistoricCandlesExtended should return every candle of the window")
		return
	}
	// Two candles a request split the window's five into three requests, the last for a single candle
	ex.Features.Enabled.Kline.GlobalResultLimit = 2
	result, err := ex.GetHistoricCandlesExtended(t.Context(), futuresTestPair, asset.Futures, kline.OneHour, start, end)
	require.NoError(t, err, "GetHistoricCandlesExtended must not error")
	if ex.HTTPRecording {
		return
	}
	exp := &kline.Item{
		Exchange: ex.Name,
		Pair:     futuresTestPair,
		Asset:    asset.Futures,
		Interval: kline.OneHour,
		Candles: []kline.Candle{
			{Time: time.UnixMilli(1791489600000), Open: 81726, High: 81849, Low: 81640, Close: 81773, Volume: 195.9643},
			{Time: time.UnixMilli(1791493200000), Open: 81773, High: 81773, Low: 81561, Close: 81652, Volume: 82.449},
			{Time: time.UnixMilli(1791496800000), Open: 81652, High: 81898, Low: 81632, Close: 81840, Volume: 83.9653},
			{Time: time.UnixMilli(1791500400000), Open: 81840, High: 81886, Low: 81639, Close: 81688, Volume: 56.1316},
			{Time: time.UnixMilli(1791504000000), Open: 81688, High: 81862, Low: 81640, Close: 81749, Volume: 103.3696},
		},
	}
	assert.Equal(t, exp, result, "GetHistoricCandlesExtended should return the candles of every request")
}

func TestGetServerTime(t *testing.T) { //nolint:tparallel // the cases share e, whose live requests draw on one request budget
	t.Parallel()
	_, err := newErrorReplyTestExchange(t).GetServerTime(t.Context(), asset.Spot)
	assert.ErrorIs(t, err, errAPIResponse, "GetServerTime should return the request's error")
	// Kraken's server time is the same for every asset. The cases share e in order, as its live requests draw on one
	// request budget
	for _, a := range []asset.Item{asset.Spot, asset.Futures} {
		t.Run(a.String(), func(t *testing.T) {
			asked := time.Now()
			result, err := e.GetServerTime(t.Context(), a)
			require.NoErrorf(t, err, "GetServerTime must not error for %s", a)
			if !mockTests || e.HTTPRecording {
				assert.WithinRangef(t, result, asked.Add(-time.Minute), time.Now().Add(time.Minute), "GetServerTime should return the current time for %s", a)
				return
			}
			assert.Equalf(t, time.Unix(1791504602, 0), result, "GetServerTime should return the server time for %s", a)
		})
	}
}

func TestGetFuturesContractDetails(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesContractDetails(t.Context(), asset.Spot)
	require.ErrorIs(t, err, futures.ErrNotFuturesAsset, "GetFuturesContractDetails must reject a spot asset")
	_, err = e.GetFuturesContractDetails(t.Context(), asset.USDTMarginedFutures)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetFuturesContractDetails must reject an unsupported futures asset")
	_, err = newErrorReplyTestExchange(t).GetFuturesContractDetails(t.Context(), asset.Futures)
	assert.ErrorIs(t, err, errAPIResponse, "GetFuturesContractDetails should return the request's error")

	// The maximum leverage is that of the first retail margin level
	maxLeverage := func(initialMargin float64) float64 { return 1 / initialMargin }
	listed := func(exchangeName string) []futures.Contract {
		return []futures.Contract{
			{
				Exchange:           exchangeName,
				Name:               pfAnthropicXUSDPair,
				Underlying:         currency.NewPair(currency.NewCode("ANTHROPICx"), currency.USD),
				Asset:              asset.Futures,
				StartDate:          time.Date(2026, 6, 15, 11, 21, 55, 0, time.UTC),
				IsActive:           true,
				Type:               futures.Perpetual,
				SettlementType:     futures.Linear,
				SettlementCurrency: currency.USD,
				Multiplier:         1,
				MaxLeverage:        maxLeverage(0.15),
				// A pre-IPO perpetual's funding rate has a floor of its own
				FundingRateFloor:   decimal.MustFromFloat(6.25e-06),
				FundingRateCeiling: decimal.MustFromFloat(7e-06),
			},
			{
				Exchange:           exchangeName,
				Name:               piXBTUSDPair,
				Underlying:         currency.NewPair(currency.XBT, currency.USD),
				Asset:              asset.Futures,
				StartDate:          time.Date(2018, 8, 31, 0, 0, 0, 0, time.UTC),
				IsActive:           true,
				Type:               futures.Perpetual,
				SettlementType:     futures.Inverse,
				SettlementCurrency: currency.XBT,
				Multiplier:         1,
				MaxLeverage:        maxLeverage(0.5),
				FundingRateFloor:   decimal.MustFromFloat(-0.005),
				FundingRateCeiling: decimal.MustFromFloat(0.005),
			},
			{
				Exchange:           exchangeName,
				Name:               pfEURUSDPair,
				Underlying:         currency.NewPair(currency.EUR, currency.USD),
				Asset:              asset.Futures,
				StartDate:          time.Date(2025, 4, 17, 12, 59, 47, 0, time.UTC),
				IsActive:           true,
				Type:               futures.Perpetual,
				SettlementType:     futures.Linear,
				SettlementCurrency: currency.USD,
				Multiplier:         1,
				MaxLeverage:        maxLeverage(0.03),
				FundingRateFloor:   decimal.MustFromFloat(-0.001),
				FundingRateCeiling: decimal.MustFromFloat(0.001),
			},
		}
	}

	t.Run("listed", func(t *testing.T) {
		t.Parallel()
		result, err := e.GetFuturesContractDetails(t.Context(), asset.Futures)
		require.NoError(t, err, "GetFuturesContractDetails must not error")
		if !mockTests || e.HTTPRecording {
			assert.NotEmpty(t, result, "GetFuturesContractDetails should return contracts")
			return
		}
		assert.Equal(t, listed(e.Name), result, "GetFuturesContractDetails should return every contract")
	})

	t.Run("expired", func(t *testing.T) {
		t.Parallel()
		if e.HTTPRecording {
			t.Skip("the expired listing follows the recorded instruments")
		}
		ex := newRouteTestExchange(t, map[string][]byte{"/derivatives/api/v3/instruments": listedAndExpiredInstruments(t)})
		result, err := ex.GetFuturesContractDetails(t.Context(), asset.Futures)
		require.NoError(t, err, "GetFuturesContractDetails must not error")
		exp := append(listed(ex.Name), futures.Contract{
			Exchange:           ex.Name,
			Name:               fiXBTUSD260828Pair,
			Underlying:         currency.NewPair(currency.XBT, currency.USD),
			Asset:              asset.Futures,
			StartDate:          time.Date(2026, 7, 31, 15, 0, 46, 0, time.UTC),
			EndDate:            time.Date(2026, 8, 28, 15, 0, 0, 0, time.UTC),
			Type:               futures.Monthly,
			SettlementType:     futures.Inverse,
			SettlementCurrency: currency.XBT,
			Multiplier:         1,
			MaxLeverage:        maxLeverage(0.5),
		})
		assert.Equal(t, exp, result, "GetFuturesContractDetails should return an expired contract as inactive")
	})

	t.Run("bases the spot pairs name otherwise", func(t *testing.T) {
		t.Parallel()
		ex := newRouteTestExchange(t, map[string][]byte{"/derivatives/api/v3/instruments": []byte(`{"result":"success","instruments":[` +
			`{"symbol":"PF_XBTUSD","type":"flexible_futures","base":"BTC","quote":"USD","tradeable":true},` +
			`{"symbol":"PF_DOGEUSD","type":"flexible_futures","base":"DOGE","quote":"USD","tradeable":true}],"serverTime":"2026-12-24T18:00:00.000Z"}`)})
		result, err := ex.GetFuturesContractDetails(t.Context(), asset.Futures)
		require.NoError(t, err, "GetFuturesContractDetails must not error")
		require.Len(t, result, 2, "GetFuturesContractDetails must return both contracts")
		for i, base := range []currency.Code{currency.XBT, currency.XDG} {
			t.Run(base.String(), func(t *testing.T) {
				t.Parallel()
				assert.Equal(t, currency.NewPair(base, currency.USD), result[i].Underlying, "GetFuturesContractDetails should name the underlying as its spot pair")
				assert.Equal(t, currency.USD, result[i].SettlementCurrency, "GetFuturesContractDetails should return a multi-collateral contract's settlement currency")
			})
		}
	})
}

func TestFuturesContractType(t *testing.T) {
	t.Parallel()
	// Kraken lists a fixed maturity future well before its cycle starts: weekly futures expire on Fridays, monthly ones
	// on a month's last Friday and quarterly ones on the last Friday of March, June, September and December
	for _, tc := range []struct {
		name        string
		lastTrading time.Time
		exp         futures.ContractType
	}{
		{name: "perpetual", exp: futures.Perpetual},
		// FF_XBTUSD_261009, listed a week before it expired
		{name: "weekly", lastTrading: time.Date(2026, 10, 9, 8, 0, 0, 0, time.UTC), exp: futures.Weekly},
		// FI_XBTUSD_260828, listed four weeks before it expired
		{name: "monthly", lastTrading: time.Date(2026, 8, 28, 15, 0, 0, 0, time.UTC), exp: futures.Monthly},
		// FI_XBTUSD_261030, listed five weeks before it expires
		{name: "monthly listed early", lastTrading: time.Date(2026, 10, 30, 16, 0, 0, 0, time.UTC), exp: futures.Monthly},
		// FF_XBTUSD_261225, listed seven months before it expires
		{name: "quarterly", lastTrading: time.Date(2026, 12, 25, 8, 0, 0, 0, time.UTC), exp: futures.Quarterly},
		// FF_XBTUSD_270326, which Kraken tags semiannual while a nearer quarterly future trades
		{name: "next quarterly", lastTrading: time.Date(2027, 3, 26, 8, 0, 0, 0, time.UTC), exp: futures.Quarterly},
		// A weekly future expiring on the first of May is still the last of April west of UTC
		{name: "weekly in another zone", lastTrading: time.Date(2026, 5, 1, 2, 0, 0, 0, time.UTC).In(time.FixedZone("UTC-7", -7*60*60)), exp: futures.Weekly},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, futuresContractType(tc.lastTrading), "futuresContractType should return the contract's cycle")
		})
	}
}

func TestGetLatestFundingRates(t *testing.T) {
	t.Parallel()
	_, err := e.GetLatestFundingRates(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetLatestFundingRates must reject a nil request")
	_, err = e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Spot})
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetLatestFundingRates must reject an unsupported asset")
	_, err = e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Futures, Pair: pfAnthropicXUSDPair})
	require.ErrorIs(t, err, currency.ErrPairNotContainedInAvailablePairs, "GetLatestFundingRates must reject a pair that is not available")
	_, err = newErrorReplyTestExchange(t).GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Futures})
	assert.ErrorIs(t, err, errAPIResponse, "GetLatestFundingRates should return the request's error")

	t.Run("fixed maturity", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Futures, Pair: currency.NewPairWithDelimiter("FF", "XBTUSD_260925", currency.UnderscoreDelimiter)})
		assert.ErrorIs(t, err, futures.ErrNotPerpetualFuture, "GetLatestFundingRates should reject a fixed maturity future")
	})

	// Kraken's relative funding rate is a fraction of the price. Funding is hourly, so the latest rate applies from the
	// start of the server's hour and the predicted rate from the next
	checked := time.Date(2026, 10, 9, 0, 34, 8, 878000000, time.UTC)
	next := time.Date(2026, 10, 9, 1, 0, 0, 0, time.UTC)
	rate := func(exchangeName string, pair currency.Pair, latest, predicted float64) fundingrate.LatestRateResponse {
		r := fundingrate.LatestRateResponse{
			Exchange:       exchangeName,
			Asset:          asset.Futures,
			Pair:           pair,
			LatestRate:     fundingrate.Rate{Time: next.Add(-time.Hour), Rate: decimal.MustFromFloat(latest)},
			TimeOfNextRate: next,
			TimeChecked:    checked,
		}
		if predicted != 0 {
			r.PredictedUpcomingRate = fundingrate.Rate{Time: next, Rate: decimal.MustFromFloat(predicted)}
		}
		return r
	}

	t.Run("enabled perpetuals", func(t *testing.T) {
		t.Parallel()
		if e.HTTPRecording {
			t.Skip("the rates follow the recorded tickers")
		}
		ex := newRouteTestExchange(t, map[string][]byte{"/derivatives/api/v3/tickers": severalFuturesTickers(t)})
		result, err := ex.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Futures})
		require.NoError(t, err, "GetLatestFundingRates must not error")
		assert.Equal(t, []fundingrate.LatestRateResponse{rate(ex.Name, futuresTestPair, 1.8166270833333e-05, 0)}, result, "GetLatestFundingRates should return the rates of the enabled perpetuals")
		// A pair requested need only be available
		result, err = ex.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Futures, Pair: piXBTUSDPair})
		require.NoError(t, err, "GetLatestFundingRates must not error for PI_XBTUSD")
		assert.Equal(t, []fundingrate.LatestRateResponse{rate(ex.Name, piXBTUSDPair, 0.000107753595833333, 0)}, result, "GetLatestFundingRates should return the rate of the pair requested")
	})

	t.Run("three enabled perpetuals", func(t *testing.T) {
		t.Parallel()
		if e.HTTPRecording {
			t.Skip("the rates follow the recorded tickers")
		}
		ex := newRouteTestExchange(t, map[string][]byte{"/derivatives/api/v3/tickers": severalFuturesTickers(t)})
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, currency.Pairs{futuresTestPair, pfEURUSDPair, piXBTUSDPair}, true), "StorePairs must not error")
		result, err := ex.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Futures, IncludePredictedRate: true})
		require.NoError(t, err, "GetLatestFundingRates must not error")
		assert.Equal(t, []fundingrate.LatestRateResponse{
			rate(ex.Name, futuresTestPair, 1.8166270833333e-05, 1.5901875e-05),
			rate(ex.Name, pfEURUSDPair, 0.000167120229166667, 0.000167070091666667),
			rate(ex.Name, piXBTUSDPair, 0.000107753595833333, 0.00010987885),
		}, result, "GetLatestFundingRates should return the latest and predicted rates of each enabled perpetual")
	})

	// The fixed maturity FF_XBTUSD_261225 is left out
	for _, tc := range []struct {
		name string
		req  *fundingrate.LatestRateRequest
		exp  []fundingrate.LatestRateResponse
	}{
		{name: "perpetuals", req: &fundingrate.LatestRateRequest{Asset: asset.Futures}, exp: []fundingrate.LatestRateResponse{rate(e.Name, futuresTestPair, 1.8166270833333e-05, 0)}},
		{
			name: "pair with predicted rate",
			req:  &fundingrate.LatestRateRequest{Asset: asset.Futures, Pair: futuresTestPair, IncludePredictedRate: true},
			exp:  []fundingrate.LatestRateResponse{rate(e.Name, futuresTestPair, 1.8166270833333e-05, 1.5901875e-05)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetLatestFundingRates(t.Context(), tc.req)
			require.NoError(t, err, "GetLatestFundingRates must not error")
			if !mockTests || e.HTTPRecording {
				assert.NotEmpty(t, result, "GetLatestFundingRates should return rates")
				return
			}
			assert.Equal(t, tc.exp, result, "GetLatestFundingRates should return each perpetual's rate")
		})
	}
}

func TestIsPerpetualFutureCurrency(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		a    asset.Item
		pair currency.Pair
		exp  bool
	}{
		{name: "spot pair", a: asset.Spot, pair: spotTestPair},
		{name: "perpetual's pair as spot", a: asset.Spot, pair: futuresTestPair},
		{name: "linear perpetual", a: asset.Futures, pair: futuresTestPair, exp: true},
		{name: "inverse perpetual", a: asset.Futures, pair: piXBTUSDPair, exp: true},
		{name: "perpetual in lower case", a: asset.Futures, pair: currency.NewPairWithDelimiter("pf", "ethusd", currency.UnderscoreDelimiter), exp: true},
		{name: "linear fixed maturity future", a: asset.Futures, pair: currency.NewPairWithDelimiter("FF", "XBTUSD_261225", currency.UnderscoreDelimiter)},
		{name: "inverse fixed maturity future", a: asset.Futures, pair: fiXBTUSD260828Pair},
		{name: "empty pair", a: asset.Futures},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.IsPerpetualFutureCurrency(tc.a, tc.pair)
			require.NoErrorf(t, err, "IsPerpetualFutureCurrency must not error for %s %s", tc.a, tc.pair)
			assert.Equalf(t, tc.exp, result, "IsPerpetualFutureCurrency should report whether %s %s is a perpetual", tc.a, tc.pair)
		})
	}
}

func TestGetOpenInterest(t *testing.T) {
	t.Parallel()
	futuresKey := key.NewPairAsset(asset.Futures, futuresTestPair)
	_, err := e.GetOpenInterest(t.Context(), key.PairAsset{Base: currency.XBT.Item, Quote: currency.USD.Item, Asset: asset.Spot})
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetOpenInterest must reject an unsupported asset")
	_, err = newErrorReplyTestExchange(t).GetOpenInterest(t.Context())
	assert.ErrorIs(t, err, errAPIResponse, "GetOpenInterest should return the request's error")

	exp := []futures.OpenInterest{{Key: key.NewExchangeAssetPair(e.Name, asset.Futures, futuresTestPair), OpenInterest: 2357.1126}}
	for _, tc := range []struct {
		name string
		keys []key.PairAsset
		exp  []futures.OpenInterest
	}{
		// FF_XBTUSD_261225's ticker is left out, as it is not an available pair
		{name: "enabled pairs", exp: exp},
		{name: "requested pair", keys: []key.PairAsset{futuresKey}, exp: exp},
		{name: "other pair", keys: []key.PairAsset{key.NewPairAsset(asset.Futures, piXBTUSDPair)}, exp: []futures.OpenInterest{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetOpenInterest(t.Context(), tc.keys...)
			require.NoError(t, err, "GetOpenInterest must not error")
			if !mockTests || e.HTTPRecording {
				if len(tc.keys) == 0 || tc.keys[0] == futuresKey {
					require.Len(t, result, 1, "GetOpenInterest must return PF_XBTUSD's open interest")
					assert.Positive(t, result[0].OpenInterest, "GetOpenInterest should return PF_XBTUSD's open interest")
				}
				return
			}
			assert.Equal(t, tc.exp, result, "GetOpenInterest should return the open interest of the enabled pairs requested")
		})
	}
	t.Run("several enabled pairs", func(t *testing.T) {
		t.Parallel()
		if e.HTTPRecording {
			t.Skip("the open interest follows the recorded tickers")
		}
		ex := newRouteTestExchange(t, map[string][]byte{"/derivatives/api/v3/tickers": severalFuturesTickers(t)})
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, currency.Pairs{futuresTestPair, pfEURUSDPair, piXBTUSDPair}, true), "StorePairs must not error")
		exp := []futures.OpenInterest{
			{Key: key.NewExchangeAssetPair(ex.Name, asset.Futures, futuresTestPair), OpenInterest: 2357.1126},
			{Key: key.NewExchangeAssetPair(ex.Name, asset.Futures, pfEURUSDPair), OpenInterest: 4330},
			{Key: key.NewExchangeAssetPair(ex.Name, asset.Futures, piXBTUSDPair), OpenInterest: 2162910},
		}
		result, err := ex.GetOpenInterest(t.Context())
		require.NoError(t, err, "GetOpenInterest must not error")
		assert.Equal(t, exp, result, "GetOpenInterest should return the open interest of each enabled pair")
		result, err = ex.GetOpenInterest(t.Context(), key.NewPairAsset(asset.Futures, pfEURUSDPair), key.NewPairAsset(asset.Futures, piXBTUSDPair))
		require.NoError(t, err, "GetOpenInterest must not error for two pairs")
		assert.Equal(t, exp[1:], result, "GetOpenInterest should return the open interest of each pair requested")
	})
}

func TestGetCurrencyTradeURL(t *testing.T) { //nolint:tparallel // the cases share e's pair store in order
	t.Parallel()
	_, err := e.GetCurrencyTradeURL(t.Context(), asset.Spot, currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetCurrencyTradeURL must reject an empty pair")
	_, err = e.GetCurrencyTradeURL(t.Context(), asset.Margin, spotTestPair)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetCurrencyTradeURL must reject an asset without pairs")
	_, err = newMarginTestExchange(t).GetCurrencyTradeURL(t.Context(), asset.Margin, spotTestPair)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetCurrencyTradeURL must reject an unsupported asset")

	// The cases share e's pair store in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		a    asset.Item
		pair currency.Pair
		exp  string
	}{
		{a: asset.Spot, pair: spotTestPair, exp: "https://pro.kraken.com/app/trade/xbt-usd"},
		{a: asset.Spot, pair: currency.NewPairWithDelimiter("XDG", "USD", "/"), exp: "https://pro.kraken.com/app/trade/xdg-usd"},
		{a: asset.Futures, pair: futuresTestPair, exp: "https://futures.kraken.com/trade/futures/PF_XBTUSD"},
		{a: asset.Futures, pair: currency.NewPairWithDelimiter("pi", "xbtusd", "-"), exp: "https://futures.kraken.com/trade/futures/PI_XBTUSD"},
	} {
		t.Run(tc.pair.String(), func(t *testing.T) {
			result, err := e.GetCurrencyTradeURL(t.Context(), tc.a, tc.pair)
			require.NoErrorf(t, err, "GetCurrencyTradeURL must not error for %s %s", tc.a, tc.pair)
			assert.Equalf(t, tc.exp, result, "GetCurrencyTradeURL should return the trade page of %s %s", tc.a, tc.pair)
		})
	}
}

func TestPrivateWebsocketAvailable(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	useTestCredentials(ex)
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	assert.False(t, ex.privateWebsocketAvailable(t.Context()), "privateWebsocketAvailable should be false while the websocket is not connected")

	private := newWsTradingTestExchange(t, "")
	private.Websocket.SetCanUseAuthenticatedEndpoints(true)
	assert.False(t, private.privateWebsocketAvailable(t.Context()), "privateWebsocketAvailable should be false while the private connection holds no subscription")
	holdTestExecutionsSubscription(t, private)
	assert.True(t, private.privateWebsocketAvailable(t.Context()), "privateWebsocketAvailable should be true while the private connection holds a subscription")
	another := &accounts.Credentials{Key: "another-key", Secret: testSecret}
	assert.False(t, private.privateWebsocketAvailable(accounts.DeployCredentialsToContext(t.Context(), another)), "privateWebsocketAvailable should be false for an account other than the private connection's")
	private.Websocket.SetCanUseAuthenticatedEndpoints(false)
	assert.False(t, private.privateWebsocketAvailable(t.Context()), "privateWebsocketAvailable should be false without authenticated websocket use")
	private.Websocket.SetCanUseAuthenticatedEndpoints(true)
	private.SetCredentials(another)
	assert.False(t, private.privateWebsocketAvailable(t.Context()), "privateWebsocketAvailable should be false once another account is configured, until the private connection is dialled again")
	private.SkipAuthCheck = false
	private.SetCredentials(nil)
	assert.False(t, private.privateWebsocketAvailable(t.Context()), "privateWebsocketAvailable should be false without credentials")

	// The private connection connects only with private subscriptions, so credentials alone leave it unconnected
	public := newTestExchange(t)
	seedTestAssetNames(public)
	useTestCredentials(public)
	public.Features.Subscriptions = subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel}}
	useTestWebsocket(t, public, newMockWebsocketURL(t, new(mockSubscriptionServer).handle), wsPublicConnection, wsPrivateConnection)
	require.NoError(t, public.Websocket.Connect(t.Context()), "Connect must not error")
	require.True(t, public.Websocket.CanUseAuthenticatedEndpoints(), "authenticated websocket use must be allowed")
	assert.False(t, public.privateWebsocketAvailable(t.Context()), "privateWebsocketAvailable should be false while only the public connection is connected")

	for name, call := range map[string]func(context.Context, *Exchange) error{
		"SubmitOrder": func(ctx context.Context, ex *Exchange) error {
			_, err := ex.SubmitOrder(ctx, &order.Submit{Exchange: ex.Name, AssetType: asset.Spot, Pair: wsTestPair, Side: order.Buy, Type: order.Limit, Price: 80000, Amount: 0.5})
			return err
		},
		"ModifyOrder": func(ctx context.Context, ex *Exchange) error {
			_, err := ex.ModifyOrder(ctx, &order.Modify{Exchange: ex.Name, AssetType: asset.Spot, Pair: wsTestPair, OrderID: "OUF4EM-FRGI2-MQMWZD", Price: 80001, Amount: 0.5})
			return err
		},
		"CancelOrder": func(ctx context.Context, ex *Exchange) error {
			return ex.CancelOrder(ctx, &order.Cancel{Exchange: ex.Name, AssetType: asset.Spot, Pair: wsTestPair, OrderID: "OUF4EM-FRGI2-MQMWZD"})
		},
		"CancelBatchOrders": func(ctx context.Context, ex *Exchange) error {
			resp, err := ex.CancelBatchOrders(ctx, []order.Cancel{{Exchange: ex.Name, AssetType: asset.Spot, Pair: wsTestPair, OrderID: "OUF4EM-FRGI2-MQMWZD"}})
			if err == nil && strings.Contains(resp.Status["OUF4EM-FRGI2-MQMWZD"], "Permission denied") {
				return request.ErrAuthRequestFailed
			}
			return err
		},
		"CancelAllOrders": func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelAllOrders(ctx, &order.Cancel{Exchange: ex.Name, AssetType: asset.Spot})
			return err
		},
		"SubmitOrder, futures": func(ctx context.Context, ex *Exchange) error {
			_, err := ex.SubmitOrder(ctx, &order.Submit{Exchange: ex.Name, AssetType: asset.Futures, Pair: futuresTestPair, Side: order.Buy, Type: order.Market, Amount: 0.5})
			return err
		},
		"ModifyOrder, futures": func(ctx context.Context, ex *Exchange) error {
			_, err := ex.ModifyOrder(ctx, &order.Modify{Exchange: ex.Name, AssetType: asset.Futures, Pair: futuresTestPair, OrderID: "1c4bb72a-7afe-4b9b-9b9b-50e772c06e89", Amount: 0.5})
			return err
		},
		"CancelOrder, futures": func(ctx context.Context, ex *Exchange) error {
			return ex.CancelOrder(ctx, &order.Cancel{Exchange: ex.Name, AssetType: asset.Futures, Pair: futuresTestPair, OrderID: "1c4bb72a-7afe-4b9b-9b9b-50e772c06e89"})
		},
		"CancelAllOrders, futures": func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelAllOrders(ctx, &order.Cancel{Exchange: ex.Name, AssetType: asset.Futures})
			return err
		},
		"GetActiveOrders": func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetActiveOrders(ctx, &order.MultiOrderRequest{AssetType: asset.Spot, Type: order.AnyType, Side: order.AnySide})
			return err
		},
		"GetActiveOrders, futures": func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetActiveOrders(ctx, &order.MultiOrderRequest{AssetType: asset.Futures, Type: order.AnyType, Side: order.AnySide})
			return err
		},
		"GetWithdrawalsHistory": func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetWithdrawalsHistory(ctx, currency.XBT, asset.Spot)
			return err
		},
		"WithdrawCryptocurrencyFunds": func(ctx context.Context, ex *Exchange) error {
			_, err := ex.WithdrawCryptocurrencyFunds(ctx, &withdraw.Request{Exchange: "Kraken", Currency: currency.XBT, Amount: 0.725, Type: withdraw.Crypto, TradePassword: "btc-wallet-1", Crypto: withdraw.CryptoRequest{Address: "bc1qxdsh4sdd29h6ldehz0se5c61asq8cgwyjf2y3z"}})
			return err
		},
		"WithdrawFiatFundsToInternationalBank": func(ctx context.Context, ex *Exchange) error {
			_, err := ex.WithdrawFiatFundsToInternationalBank(ctx, &withdraw.Request{Exchange: "Kraken", Currency: currency.USD, Amount: 2500, Type: withdraw.Fiat, TradePassword: "swift-business", Fiat: withdraw.FiatRequest{Bank: accountTestBankAccount(currency.USD)}})
			return err
		},
	} {
		for _, tc := range []struct {
			name, key string
			down      bool
		}{
			{name: "for another account", key: "another-key"},
			{name: "with only the public connection up", key: "test-key", down: true},
		} {
			t.Run(name+" "+tc.name, func(t *testing.T) {
				t.Parallel()
				var m sync.Mutex
				var signed []string
				ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					assert.NotEqualf(t, "/0/private/GetWebSocketsToken", r.URL.Path, "%s should not ask for a websocket token", name)
					m.Lock()
					signed = append(signed, r.Header.Get("API-Key")+r.Header.Get("APIKey"))
					m.Unlock()
					reply := `{"error":["EGeneral:Permission denied"]}`
					if strings.HasPrefix(r.URL.Path, "/derivatives/") {
						reply = `{"result":"error","error":"authenticationError"}`
					}
					_, err := w.Write([]byte(reply))
					assert.NoError(t, err, "Write should not error")
				})
				if tc.down {
					// It still holds the token
					seedTestAssetNames(ex)
					useTestWebsocketToken(ex)
					connectTestWebsocket(t, ex, wsPublicConnection, new(mockSubscriptionServer).handle)
					ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
				} else {
					// It expects no request
					useOrdersTestWebsocket(t, ex)
				}
				err := call(accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: tc.key, Secret: testSecret}), ex)
				require.ErrorIsf(t, err, request.ErrAuthRequestFailed, "%s must return the REST refusal", name)
				m.Lock()
				defer m.Unlock()
				require.NotEmptyf(t, signed, "%s must go over REST", name)
				for _, k := range signed {
					assert.Equalf(t, tc.key, k, "%s should be signed with its own account's key", name)
				}
			})
		}
	}
}

// accountTestMarginAccounts is Kraken's documented Get wallets example, whose XBT margin account also holds no XRP, with
// two margin accounts added: one whose unrealised profit takes its available funds beyond its balance, and one short of
// margin
const accountTestMarginAccounts = `{"accounts":{` +
	`"cash":{"type":"cashAccount","balances":{"xbt":"141.31756797","xrp":"52465.1254"}},` +
	`"fi_xbtusd":{"type":"marginAccount","currency":"xbt",` +
	`"balances":{"FI_XBTUSD_171215":"50000","FI_XBTUSD_180615":"-15000","xbt":"141.31756797","xrp":"0"},` +
	`"auxiliary":{"usd":0,"pv":153.73891563,"pnl":12.42134766,"af":100.73891563,"funding":100.73891563},` +
	`"marginRequirements":{"im":52.8,"mm":23.76,"lt":39.6,"tt":15.84},` +
	`"triggerEstimates":{"im":3110,"mm":3000,"lt":2890,"tt":2830}},` +
	`"fi_ethusd":{"type":"marginAccount","currency":"eth","balances":{"FI_ETHUSD_261030":"20000","eth":"10.5"},` +
	`"auxiliary":{"usd":0,"pv":13.15,"pnl":2.65,"af":12.6,"funding":0},` +
	`"marginRequirements":{"im":0.55,"mm":0.275,"lt":0.206,"tt":0.1375},` +
	`"triggerEstimates":{"im":2410,"mm":2390,"lt":2380,"tt":2370}},` +
	`"fi_xrpusd":{"type":"marginAccount","currency":"xrp","balances":{"FI_XRPUSD_261030":"-25000","xrp":"6000"},` +
	`"auxiliary":{"usd":0,"pv":3849.5,"pnl":-2150.5,"af":-150.25,"funding":0},` +
	`"marginRequirements":{"im":3999.75,"mm":1999.88,"lt":1499.91,"tt":999.94},` +
	`"triggerEstimates":{"im":0.66,"mm":0.69,"lt":0.7,"tt":0.71}},` +
	`"flex":{"type":"multiCollateralMarginAccount","currencies":{` +
	`"XBT":{"quantity":0.1185308247,"value":4998.721054420551,"collateral":4886.49976674881,"available":0.1185308247},` +
	`"USD":{"quantity":5000,"value":5000,"collateral":5000,"available":5000},` +
	`"EUR":{"quantity":4540.5837374453,"value":4999.137289089901,"collateral":4886.906656949836,"available":4540.5837374453}},` +
	`"balanceValue":34995.52,"portfolioValue":34995.52,"collateralValue":34122.66,"initialMargin":0,` +
	`"initialMarginWithOrders":0,"maintenanceMargin":0,"pnl":0,"unrealizedFunding":0,"totalUnrealized":0,` +
	`"totalUnrealizedAsMargin":0,"marginEquity":34122.66,"availableMargin":34122.66}},` +
	`"result":"success","serverTime":"2016-02-25T09:45:53.818Z"}`

// accountTestFlexWallet returns a Get wallets reply holding an empty cash account and a multi-collateral wallet of
// currencies, a JSON object of each currency's quantity, value, collateral and available margin
func accountTestFlexWallet(currencies string) string {
	return `{"accounts":{"cash":{"type":"cashAccount","balances":{}},` +
		`"flex":{"type":"multiCollateralMarginAccount","currencies":` + currencies + `}},` +
		`"result":"success","serverTime":"2026-10-09T08:30:00.250Z"}`
}

// newAccountTestExchange returns an exchange named after the test, holding the test asset names, whose server answers
// each request to path with the next of replies, repeating the last
func newAccountTestExchange(t *testing.T, path string, replies ...string) *Exchange {
	t.Helper()
	var (
		m    sync.Mutex
		sent int
	)
	ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, path, r.URL.Path, "request should be sent to the expected endpoint")
		m.Lock()
		reply := replies[min(sent, len(replies)-1)]
		sent++
		m.Unlock()
		_, err := w.Write([]byte(reply))
		assert.NoError(t, err, "Write should not error")
	})
	seedTestAssetNames(ex)
	return ex
}

// accountTestSubAccounts checks that saving stamped each balance between earliest and latest, then clears the stamps and
// sorts the sub-accounts by ID, as Kraken's accounts are keyed by name and come in no order, so they compare with an
// expected value
func accountTestSubAccounts(t *testing.T, subAccts accounts.SubAccounts, earliest, latest time.Time) accounts.SubAccounts {
	t.Helper()
	for _, s := range subAccts {
		for c, b := range s.Balances {
			assert.WithinRangef(t, b.UpdatedAt, earliest, latest, "%s %s balance should be stamped when it is saved", s.ID, c)
			b.UpdatedAt = time.Time{}
			s.Balances[c] = b
		}
	}
	slices.SortFunc(subAccts, func(a, b *accounts.SubAccount) int { return strings.Compare(a.ID, b.ID) })
	return subAccts
}

func TestPinCredentials(t *testing.T) {
	t.Parallel()

	t.Run("credentials are missing", func(t *testing.T) {
		t.Parallel()
		ex := newKeylessTestExchange(t)
		assert.Equal(t, t.Context(), ex.pinCredentials(t.Context()), "pinCredentials should leave a context it has no credentials for as it is")
		_, err := ex.UpdateAccountBalances(ex.pinCredentials(t.Context()), asset.Futures)
		assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "the first request should report the missing credentials")
	})

	const (
		futuresID       = "1c4bb72a-7afe-4b9b-9b9b-50e772c06e89"
		filledFuturesID = "61ca5732-3478-42fe-8362-abbfd9465294"
		futuresReply    = `{"result":"success","serverTime":"2026-12-24T00:07:39.15Z",`
		noEvents        = `{"accountUid":"f7d5571c-6d10-4cf1-944a-048d25682ed0","len":0,"elements":[]}`
	)
	replies := map[string]string{
		"/0/private/BalanceEx":              `{"error":[],"result":{"XXBT":{"balance":"1.5","hold_trade":"0"}}}`,
		"/0/private/CancelOrder":            `{"error":[],"result":{"count":1}}`,
		"/0/private/CancelOrderBatch":       `{"error":[],"result":{"count":2}}`,
		"/0/private/ClosedOrders":           `{"error":[],"result":{"closed":{},"count":2,"cursor":{"next":"n2"}}}`,
		"/0/private/DepositAddresses":       `{"error":[],"result":[{"address":"2N9fRkx5JTWXWHmXzZtvhQsufvoYRMq9ExV","expiretm":"0","new":true}]}`,
		"/0/private/DepositMethods":         `{"error":[],"result":[{"method":"Bitcoin","limit":false,"fee":"0.0000000000","gen-address":true}]}`,
		"/0/private/DepositStatus":          `{"error":[],"result":[]}`,
		"/0/private/OpenOrders":             `{"error":[],"result":{"open":{"` + finishedSpotOrderID + `":{"status":"open","descr":{"pair":"XBTUSD","type":"buy","ordertype":"limit","price":"26599.9"},"vol":"10","vol_exec":"0"}}}}`,
		"/0/private/QueryOrders":            strings.Replace(queryOrdersReply(t, "canceled", 4, 0.2766), `"status"`, `"trades":["TCWJEG-FL4SZ-3FKGH6"],"status"`, 1),
		"/0/private/QueryTrades":            `{"error":[],"result":{"TCWJEG-FL4SZ-3FKGH6":{"ordertxid":"` + finishedSpotOrderID + `","pair":"XXBTZUSD","time":1695378786.7,"type":"buy","ordertype":"limit","price":"26599.9","cost":"106399.6","fee":"0.2766","vol":"4"}}}`,
		"/0/private/WithdrawStatus":         `{"error":[],"result":[]}`,
		"/api/history/v3/orders":            noEvents,
		"/api/history/v3/triggers":          noEvents,
		"/derivatives/api/v3/accounts":      futuresReply + `"accounts":{"cash":{"type":"cashAccount","balances":{"xbt":1.5}}}}`,
		"/derivatives/api/v3/batchorder":    futuresReply + `"batchStatus":[{"status":"cancelled","order_id":"` + futuresID + `","cancelledIds":[]}]}`,
		"/derivatives/api/v3/fills":         futuresReply + `"fills":[{"fill_id":"98f7c5a8-7a5c-4e0b-9a4e-6f0b7e3f5a11","symbol":"PF_XBTUSD","side":"buy","order_id":"` + filledFuturesID + `","size":1,"price":50,"fillTime":"2026-12-24T00:00:00.000Z","fillType":"maker"}]}`,
		"/derivatives/api/v3/openorders":    futuresReply + `"openOrders":[{"order_id":"` + futuresID + `","symbol":"PF_XBTUSD","side":"buy","orderType":"lmt","limitPrice":50,"unfilledSize":1,"filledSize":0,"receivedTime":"2026-12-01T00:00:00.000Z","status":"untouched","reduceOnly":false,"lastUpdateTime":"2026-12-01T00:00:00.000Z"}]}`,
		"/derivatives/api/v3/orders/status": futuresReply + `"orders":[]}`,
	}
	everyOrder := func(a asset.Item) *order.MultiOrderRequest {
		return &order.MultiOrderRequest{AssetType: a, Type: order.AnyType, Side: order.AnySide}
	}
	for _, tc := range []struct {
		name string
		call func(context.Context, *Exchange) error
		// signed holds the paths of the call's signed requests, those it leaves to the background included
		signed []string
		// stored is the asset and account the call stores a balance for
		stored     asset.Item
		subAccount string
		// replies are the call's own, by path, in place of those above
		replies map[string]string
		err     error
	}{
		{
			name: "UpdateAccountBalances, spot",
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.UpdateAccountBalances(ctx, asset.Spot)
				return err
			},
			signed: []string{"/0/private/BalanceEx"},
			stored: asset.Spot,
		},
		{
			name: "UpdateAccountBalances, futures",
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.UpdateAccountBalances(ctx, asset.Futures)
				return err
			},
			signed:     []string{"/derivatives/api/v3/accounts"},
			stored:     asset.Futures,
			subAccount: "cash",
		},
		{
			name: "GetAccountFundingHistory",
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.GetAccountFundingHistory(ctx)
				return err
			},
			signed: []string{"/0/private/DepositStatus", "/0/private/WithdrawStatus"},
		},
		{
			name: "GetDepositAddress",
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.GetDepositAddress(ctx, currency.XBT, "", "")
				return err
			},
			signed: []string{"/0/private/DepositMethods", "/0/private/DepositAddresses"},
		},
		{
			name: "GetDepositAddress, no address yet",
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.GetDepositAddress(ctx, currency.XBT, "", "")
				return err
			},
			signed:  []string{"/0/private/DepositMethods", "/0/private/DepositAddresses", "/0/private/DepositAddresses"},
			replies: map[string]string{"/0/private/DepositAddresses": `{"error":[],"result":[]}`},
			err:     common.ErrNoResponse,
		},
		{
			name: "CancelOrder, spot",
			call: func(ctx context.Context, ex *Exchange) error {
				return ex.CancelOrder(ctx, &order.Cancel{Exchange: ex.Name, OrderID: finishedSpotOrderID, AssetType: asset.Spot, Pair: spotTestPair})
			},
			signed: []string{"/0/private/CancelOrder", "/0/private/QueryOrders"},
		},
		{
			name: "CancelBatchOrders, spot and futures",
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.CancelBatchOrders(ctx, []order.Cancel{
					{OrderID: finishedSpotOrderID, AssetType: asset.Spot},
					{OrderID: futuresID, AssetType: asset.Futures},
				})
				return err
			},
			signed: []string{"/0/private/CancelOrder", "/0/private/QueryOrders", "/derivatives/api/v3/batchorder"},
		},
		{
			name: "CancelBatchOrders, two spot orders",
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.CancelBatchOrders(ctx, []order.Cancel{{OrderID: finishedSpotOrderID, AssetType: asset.Spot}, {OrderID: "OAIYAU-LGI3M-PFM5VW", AssetType: asset.Spot}})
				return err
			},
			// The batch cancels one order and the look-up shows which, so the other is sent by itself
			signed: []string{"/0/private/CancelOrderBatch", "/0/private/QueryOrders", "/0/private/CancelOrder", "/0/private/QueryOrders"},
			replies: map[string]string{
				"/0/private/CancelOrderBatch": `{"error":[],"result":{"count":1}}`,
				"/0/private/QueryOrders": finishedOrdersReply(
					[2]string{finishedSpotOrderID, `{"status":"canceled","descr":{"pair":"XBTUSD","type":"buy","ordertype":"limit","price":"26599.9"},"vol":"1","vol_exec":"0"}`},
					[2]string{"OAIYAU-LGI3M-PFM5VW", `{"status":"closed","descr":{"pair":"XBTUSD","type":"buy","ordertype":"limit","price":"26599.9"},"vol":"1","vol_exec":"1"}`},
				),
			},
		},
		{
			name: "CancelAllOrders, spot buys",
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.CancelAllOrders(ctx, &order.Cancel{Exchange: ex.Name, AssetType: asset.Spot, Side: order.Buy})
				return err
			},
			signed: []string{"/0/private/OpenOrders", "/0/private/CancelOrder", "/0/private/QueryOrders"},
		},
		{
			name: "CancelAllOrders, futures buys",
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.CancelAllOrders(ctx, &order.Cancel{Exchange: ex.Name, AssetType: asset.Futures, Side: order.Buy})
				return err
			},
			signed: []string{"/derivatives/api/v3/openorders", "/derivatives/api/v3/batchorder"},
		},
		{
			name: "GetOrderInfo, spot",
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.GetOrderInfo(ctx, finishedSpotOrderID, currency.EMPTYPAIR, asset.Spot)
				return err
			},
			signed: []string{"/0/private/QueryOrders", "/0/private/QueryTrades"},
		},
		{
			name: "GetOrderInfo, futures",
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.GetOrderInfo(ctx, filledFuturesID, currency.EMPTYPAIR, asset.Futures)
				return err
			},
			signed: []string{"/derivatives/api/v3/openorders", "/derivatives/api/v3/orders/status", "/derivatives/api/v3/fills", "/api/history/v3/orders"},
		},
		{
			name: "GetOrderHistory, spot",
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.GetOrderHistory(ctx, everyOrder(asset.Spot))
				return err
			},
			signed: []string{"/0/private/ClosedOrders", "/0/private/ClosedOrders"},
		},
		{
			name: "GetOrderHistory, futures",
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.GetOrderHistory(ctx, everyOrder(asset.Futures))
				return err
			},
			signed: []string{"/api/history/v3/orders", "/api/history/v3/triggers"},
		},
	} {
		// The credentials change as the call's first signed request is answered, set on the exchange or given in the context
		for changed, held := range map[string]struct{ inContext, alone bool }{
			"the exchange's credentials changed":                   {},
			"the context's credentials changed":                    {inContext: true},
			"the context's credentials changed, the only ones set": {inContext: true, alone: true},
		} {
			t.Run(tc.name+", "+changed, func(t *testing.T) {
				t.Parallel()
				first := &accounts.Credentials{Key: "first-key", Secret: testSecret}
				second := &accounts.Credentials{Key: "second-key", Secret: testSecret}
				var (
					mu     sync.Mutex
					signed []string
					change func()
				)
				ex := newRESTCancelTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					reply, ok := replies[r.URL.Path]
					if !assert.Truef(t, ok, "%s should not be requested", r.URL.Path) {
						return
					}
					mu.Lock()
					defer mu.Unlock()
					signed = append(signed, r.Header.Get("API-Key")+r.Header.Get("APIKey")+" "+r.URL.Path)
					if len(signed) == 1 {
						change()
					}
					if own := tc.replies[r.URL.Path]; own != "" {
						reply = own
					}
					_, _ = w.Write([]byte(reply))
				})
				ctx := boundedContext(t)
				if held.alone {
					ex.SetCredentials(nil)
					ex.SkipAuthCheck = false
				}
				if held.inContext {
					store := new(accounts.ContextCredentialsStore)
					store.Load(first)
					ctx = context.WithValue(ctx, accounts.ContextCredentialsFlag, store)
					change = func() { store.Load(second) }
				} else {
					ex.SetCredentials(first)
					change = func() { ex.SetCredentials(second) }
				}
				require.ErrorIs(t, tc.call(ctx, ex), tc.err, "the call must return the expected error")
				exp := make([]string, len(tc.signed))
				for i, path := range tc.signed {
					exp[i] = "first-key " + path
				}
				require.Eventually(t, func() bool {
					mu.Lock()
					defer mu.Unlock()
					return len(signed) >= len(exp)
				}, testWaitTimeout, time.Millisecond, "every request must be sent")
				mu.Lock()
				defer mu.Unlock()
				assert.ElementsMatch(t, exp, signed, "every request should be signed with the credentials the call began with")
				if tc.stored == asset.Empty {
					return
				}
				creds, err := ex.GetCredentials(accounts.DeployCredentialsToContext(t.Context(), first))
				require.NoError(t, err, "GetCredentials must not error")
				b, err := ex.Accounts.GetBalance(tc.subAccount, creds, tc.stored, currency.XBT)
				require.NoError(t, err, "GetBalance must not error for the account the balances were read for")
				assert.Equal(t, 1.5, b.Total, "the balances should be stored for the account they were read for")
			})
		}
	}

	for _, tc := range []struct {
		name string
		call func(context.Context, *Exchange) error
		trip ordersWsRoundTrip
	}{
		{
			name: "SubmitOrder",
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.SubmitOrder(ctx, &order.Submit{Exchange: ex.Name, Pair: spotTestPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Market, Amount: 0.1})
				return err
			},
			trip: ordersWsRoundTrip{
				request: ordersWsRequest("add_order", `"order_type":"market","side":"buy","order_qty":0.1,"symbol":"BTC/USD"`),
				replies: []string{ordersWsReply("add_order", `{"order_id":"OAIYAU-LGI3M-PFM5VW"}`)},
			},
		},
		{
			name: "ModifyOrder",
			call: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.ModifyOrder(ctx, &order.Modify{Exchange: ex.Name, Pair: spotTestPair, AssetType: asset.Spot, OrderID: "OAIYAU-LGI3M-PFM5VW", Amount: 1.2})
				return err
			},
			trip: ordersWsRoundTrip{
				request: ordersWsRequest("amend_order", `"order_id":"OAIYAU-LGI3M-PFM5VW","order_qty":1.2`),
				replies: []string{ordersWsReply("amend_order", `{"amend_id":"TT5UW6-KUTGP-TQBUPM","order_id":"OAIYAU-LGI3M-PFM5VW"}`)},
			},
		},
	} {
		t.Run(tc.name+" over the private websocket, the credentials changed once they are looked up", func(t *testing.T) {
			t.Parallel()
			ex := newOrdersWsTestExchange(t, tc.trip)
			creds, err := ex.GetCredentials(t.Context())
			require.NoError(t, err, "GetCredentials must not error")
			ex.SetCredentials(&accounts.Credentials{Key: "later-key", Secret: testSecret})
			ctx := &credentialsOnceContext{Context: accounts.DeployCredentialsToContext(t.Context(), creds)}
			require.NoError(t, tc.call(ctx, ex), "the order must go over the connection of the account the call began with")
			assert.True(t, ctx.looked.Load(), "the call should look its account up as it begins")
		})
	}
}

func TestUpdateAccountBalances(t *testing.T) {
	t.Parallel()
	_, err := e.UpdateAccountBalances(t.Context(), asset.Margin)
	require.ErrorIs(t, err, asset.ErrNotSupported, "UpdateAccountBalances must reject an unsupported asset")

	t.Run("spot", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
		started := time.Now()
		result, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		ended := time.Now()
		stored, err := ex.GetCachedSubAccounts(t.Context(), asset.Spot)
		require.NoError(t, err, "GetCachedSubAccounts must not error")
		if !mockTests || ex.HTTPRecording {
			assert.Len(t, result, 1, "UpdateAccountBalances should return the spot account")
			return
		}
		// Kraken keys balances by internal names, which the seeded asset names translate; they do not know USDT, which
		// keeps its own name. The balance available for trading counts what remains of USD's credit line, which is
		// borrowed from as it is used
		exp := accounts.SubAccounts{
			{
				AssetType: asset.Spot,
				Balances: accounts.CurrencyBalances{
					currency.XBT:  {Currency: currency.XBT, Total: 1.2435, Hold: 0.8423, Free: 0.4012, AvailableWithoutBorrow: 0.4012},
					currency.USD:  {Currency: currency.USD, Total: 25435.21, Hold: 8249.76, Free: 20984.95, AvailableWithoutBorrow: 17185.45, Borrowed: 1200.5},
					currency.USDT: {Currency: currency.USDT, Total: 1500, Hold: 250, Free: 1250, AvailableWithoutBorrow: 1250},
				},
			},
		}
		assert.Equal(t, exp, accountTestSubAccounts(t, result, started, ended), "UpdateAccountBalances should return every balance")
		assert.Equal(t, exp, accountTestSubAccounts(t, stored, started, ended), "UpdateAccountBalances should save every balance")
	})

	for _, tc := range []struct {
		a           asset.Item
		path, reply string
	}{
		{a: asset.Spot, path: "/0/private/BalanceEx", reply: `{"error":[],"result":{"ZUSD":{"balance":"100.0000","hold_trade":"0.0000"}}}`},
		{a: asset.Futures, path: "/derivatives/api/v3/accounts", reply: `{"result":"success","accounts":{"cash":{"balances":{"xbt":"1"}},"flex":{"currencies":{}}},"serverTime":"2026-10-09T00:07:39.15Z"}`},
	} {
		t.Run(tc.a.String()+" balances that cannot be saved", func(t *testing.T) {
			t.Parallel()
			ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, tc.path, r.URL.Path, "UpdateAccountBalances should read the balances alone")
				_, _ = w.Write([]byte(tc.reply))
			})
			seedTestAssetNames(ex)
			ex.Accounts = nil
			_, err := ex.UpdateAccountBalances(t.Context(), tc.a)
			assert.ErrorIsf(t, err, common.ErrNilPointer, "UpdateAccountBalances should return the error saving the %s balances", tc.a)
		})
	}

	t.Run("spot credit line limits", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, balance string
			asset         string // Kraken's name for the balance's asset, or ZUSD when unset
			exp           accounts.Balance
		}{
			{
				// Open orders hold more than the balance, drawing on the credit line
				name:    "orders beyond the balance",
				balance: `{"balance":"100.0000","credit":"5000.0000","credit_used":"0.0000","hold_trade":"1200.0000"}`,
				exp:     accounts.Balance{Currency: currency.USD, Total: 100, Hold: 1200, Free: 3900},
			},
			{
				// A credit line reduced below what is used leaves nothing available
				name:    "credit line reduced below its use",
				balance: `{"balance":"0.0000","credit":"1000.0000","credit_used":"1200.5000","hold_trade":"0.0000"}`,
				exp:     accounts.Balance{Currency: currency.USD, Borrowed: 1200.5},
			},
			{
				// What is used beyond the credit line comes out of the balance, leaving none of it available
				name:    "credit line reduced below its use with a balance it takes in full",
				balance: `{"balance":"100.0000","credit":"1000.0000","credit_used":"1200.0000","hold_trade":"0.0000"}`,
				exp:     accounts.Balance{Currency: currency.USD, Total: 100, Borrowed: 1200},
			},
			{
				name:    "credit line reduced below its use with a balance it takes in part",
				balance: `{"balance":"300.0000","credit":"1000.0000","credit_used":"1200.0000","hold_trade":"50.0000"}`,
				exp:     accounts.Balance{Currency: currency.USD, Total: 300, Hold: 50, Free: 50, AvailableWithoutBorrow: 50, Borrowed: 1200},
			},
			{
				// The balance covers what is used beyond the credit line, which still comes out of it
				name:    "credit line exceeded by less than the balance",
				balance: `{"balance":"300.0000","credit":"100.0000","credit_used":"150.0000","hold_trade":"50.0000"}`,
				exp:     accounts.Balance{Currency: currency.USD, Total: 300, Hold: 50, Free: 200, AvailableWithoutBorrow: 200, Borrowed: 150},
			},
			{
				// The credit used beyond the line takes the balance in full
				name:    "credit line reduced below its use by the balance exactly",
				balance: `{"balance":"0.2000","credit":"0.1000","credit_used":"0.3000","hold_trade":"0.0000"}`,
				exp:     accounts.Balance{Currency: currency.USD, Total: 0.2, Borrowed: 0.3},
			},
			{
				// Kraken gives balances to as many as ten decimal places
				name:    "amounts to ten decimal places",
				balance: `{"balance":"0.3000000001","credit":"0.1000000005","credit_used":"0.1000000000","hold_trade":"0.2000000000"}`,
				exp:     accounts.Balance{Currency: currency.USD, Total: 0.3000000001, Hold: 0.2, Free: 0.1000000006, AvailableWithoutBorrow: 0.1000000001, Borrowed: 0.1},
			},
			{
				name:    "credit line exceeded, amounts to ten decimal places",
				balance: `{"balance":"0.3000000051","credit":"0.1000000000","credit_used":"0.2000000000","hold_trade":"0.1000000000"}`,
				exp:     accounts.Balance{Currency: currency.USD, Total: 0.3000000051, Hold: 0.1, Free: 0.1000000051, AvailableWithoutBorrow: 0.1000000051, Borrowed: 0.2},
			},
			{
				name:    "no credit line",
				balance: `{"balance":"0.3000000000","hold_trade":"0.1000000000"}`,
				exp:     accounts.Balance{Currency: currency.USD, Total: 0.3, Hold: 0.1, Free: 0.2, AvailableWithoutBorrow: 0.2},
			},
			{
				name:    "XBT without a credit line, to ten decimal places",
				asset:   "XXBT",
				balance: `{"balance":"0.3000000001","hold_trade":"0.1000000000"}`,
				exp:     accounts.Balance{Currency: currency.XBT, Total: 0.3000000001, Hold: 0.1, Free: 0.2000000001, AvailableWithoutBorrow: 0.2000000001},
			},
			{
				// The unused credit counts towards what is available for trading even when the balance is negative
				name:    "negative balance with an unused credit line",
				balance: `{"balance":"-1.0000","credit":"3.0000","credit_used":"0.0000","hold_trade":"0.0000"}`,
				exp:     accounts.Balance{Currency: currency.USD, Total: -1, Free: 2},
			},
			{
				// A line used in full leaves the balance as it is
				name:    "credit line used in full",
				balance: `{"balance":"0.3000","credit":"4.0000","credit_used":"4.0000","hold_trade":"0.0000"}`,
				exp:     accounts.Balance{Currency: currency.USD, Total: 0.3, Free: 0.3, AvailableWithoutBorrow: 0.3, Borrowed: 4},
			},
			{
				// Credit still used after its line is reduced to nothing comes out of the balance too
				name:    "credit line reduced to nothing while used",
				balance: `{"balance":"100.0000","credit":"0.0000","credit_used":"200.0000","hold_trade":"0.0000"}`,
				exp:     accounts.Balance{Currency: currency.USD, Total: 100, Borrowed: 200},
			},
			{
				name:    "credit line reduced to nothing while partly used",
				balance: `{"balance":"100.0000","credit":"0.0000","credit_used":"40.0000","hold_trade":"10.0000"}`,
				exp:     accounts.Balance{Currency: currency.USD, Total: 100, Hold: 10, Free: 50, AvailableWithoutBorrow: 50, Borrowed: 40},
			},
			{
				// Unused credit adds to what is available for trading, but not to what is available without borrowing
				name:    "credit line partly used",
				balance: `{"balance":"300.0000","credit":"1000.0000","credit_used":"400.0000","hold_trade":"50.0000"}`,
				exp:     accounts.Balance{Currency: currency.USD, Total: 300, Hold: 50, Free: 850, AvailableWithoutBorrow: 250, Borrowed: 400},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newAccountTestExchange(t, "/0/private/BalanceEx", `{"error":[],"result":{"`+cmp.Or(tc.asset, "ZUSD")+`":`+tc.balance+`}}`)
				started := time.Now()
				result, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
				require.NoError(t, err, "UpdateAccountBalances must not error")
				exp := accounts.SubAccounts{{AssetType: asset.Spot, Balances: accounts.CurrencyBalances{tc.exp.Currency: tc.exp}}}
				assert.Equalf(t, exp, accountTestSubAccounts(t, result, started, time.Now()), "UpdateAccountBalances should report what is available, never negative, for %s", tc.name)
			})
		}
	})

	t.Run("futures", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
		reportSeparateFlexWallet(ex)
		started := time.Now()
		result, err := ex.UpdateAccountBalances(t.Context(), asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		ended := time.Now()
		stored, err := ex.GetCachedSubAccounts(t.Context(), asset.Futures)
		require.NoError(t, err, "GetCachedSubAccounts must not error")
		if !mockTests || ex.HTTPRecording {
			assert.NotEmpty(t, result, "UpdateAccountBalances should return the cash account")
			return
		}
		exp := accounts.SubAccounts{
			{
				ID:        "cash",
				AssetType: asset.Futures,
				Balances: accounts.CurrencyBalances{
					currency.XBT: {Currency: currency.XBT, Total: 141.31756797, Free: 141.31756797},
					currency.XRP: {Currency: currency.XRP, Total: 52465.1254, Free: 52465.1254},
				},
			},
			{
				// The contract symbols beside XBT key positions, which are not balances. The account's available funds
				// are free, and the rest of its balance is held as margin
				ID:        "fi_xbtusd",
				AssetType: asset.Futures,
				Balances: accounts.CurrencyBalances{
					currency.XBT: {Currency: currency.XBT, Total: 2.01451296, Hold: 0.10109334, Free: 1.91341962},
				},
			},
			{
				// The margin available in each currency is free, and the rest of its quantity held
				ID:        "flex",
				AssetType: asset.Futures,
				Balances: accounts.CurrencyBalances{
					currency.USD: {Currency: currency.USD, Total: 5000, Hold: 124.5, Free: 4875.5},
					currency.XBT: {Currency: currency.XBT, Total: 0.1185308247, Hold: 0.005, Free: 0.1135308247},
				},
			},
		}
		assert.Equal(t, exp, accountTestSubAccounts(t, result, started, ended), "UpdateAccountBalances should return every account")
		assert.Equal(t, exp, accountTestSubAccounts(t, stored, started, ended), "UpdateAccountBalances should save every account")
	})

	t.Run("futures flex limits", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, currencies string
			exp              accounts.CurrencyBalances
		}{
			{
				// Unrealised profit takes the margin available beyond each quantity, all of which is then free
				name: "unrealised profit",
				currencies: `{"USD":{"quantity":5000,"value":5000,"collateral":5000,"available":5250.75},` +
					`"XBT":{"quantity":0.1185308247,"value":9699.62,"collateral":9481.38,"available":0.1215984214}}`,
				exp: accounts.CurrencyBalances{
					currency.USD: {Currency: currency.USD, Total: 5000, Free: 5000},
					currency.XBT: {Currency: currency.XBT, Total: 0.1185308247, Free: 0.1185308247},
				},
			},
			{
				// A margin shortfall leaves no margin available, so each quantity is held
				name: "margin shortfall",
				currencies: `{"USD":{"quantity":5000,"value":5000,"collateral":5000,"available":-310.4},` +
					`"XBT":{"quantity":0.1185308247,"value":9699.62,"collateral":9481.38,"available":-0.0037932468}}`,
				exp: accounts.CurrencyBalances{
					currency.USD: {Currency: currency.USD, Total: 5000, Hold: 5000},
					currency.XBT: {Currency: currency.XBT, Total: 0.1185308247, Hold: 0.1185308247},
				},
			},
			{
				name: "margin in use, amounts to ten decimal places",
				currencies: `{"USD":{"quantity":0.3,"value":0.3,"collateral":0.3,"available":0.1},` +
					`"XBT":{"quantity":0.3000000003,"value":24.6,"collateral":24.1,"available":0.1000000001},` +
					`"ETH":{"quantity":0.5,"value":1650.2,"collateral":1600.1,"available":0.49999966035931903}}`,
				exp: accounts.CurrencyBalances{
					currency.USD: {Currency: currency.USD, Total: 0.3, Hold: 0.2, Free: 0.1},
					currency.XBT: {Currency: currency.XBT, Total: 0.3000000003, Hold: 0.2000000002, Free: 0.1000000001},
					currency.ETH: {Currency: currency.ETH, Total: 0.5, Hold: 0.00000033964068097, Free: 0.49999966035931903},
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newAccountTestExchange(t, "/derivatives/api/v3/accounts", accountTestFlexWallet(tc.currencies))
				reportSeparateFlexWallet(ex)
				started := time.Now()
				result, err := ex.UpdateAccountBalances(t.Context(), asset.Futures)
				require.NoError(t, err, "UpdateAccountBalances must not error")
				exp := accounts.SubAccounts{
					{ID: "cash", AssetType: asset.Futures, Balances: accounts.CurrencyBalances{}},
					{ID: "flex", AssetType: asset.Futures, Balances: tc.exp},
				}
				assert.Equal(t, exp, accountTestSubAccounts(t, result, started, time.Now()), "UpdateAccountBalances should keep each free balance within its quantity")
			})
		}
	})

	t.Run("futures margin hold, amounts to ten decimal places", func(t *testing.T) {
		t.Parallel()
		ex := newAccountTestExchange(t, "/derivatives/api/v3/accounts", `{"accounts":{"fi_xbtusd":{"type":"marginAccount","currency":"xbt",`+
			`"balances":{"xbt":"0.3000000003"},"auxiliary":{"usd":0,"pv":0.3000000003,"pnl":0,"af":0.1000000001,"funding":0.1000000001}}},`+
			`"result":"success","serverTime":"2026-10-09T08:42:00.000Z"}`)
		reportSeparateFlexWallet(ex)
		result, err := ex.UpdateAccountBalances(t.Context(), asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		wallets := futuresWalletBalances(result)
		assert.Equal(t, 0.2000000002, wallets["fi_xbtusd"][currency.XBT].Hold, "UpdateAccountBalances should hold exactly what is unavailable of a margin account's balance")
		assert.Equal(t, 0.1000000001, wallets["fi_xbtusd"][currency.XBT].Free, "UpdateAccountBalances should free the margin account's available funds")
	})

	t.Run("futures wallets all in use", func(t *testing.T) {
		t.Parallel()
		ex := newAccountTestExchange(t, "/derivatives/api/v3/accounts", `{"accounts":{"fi_xbtusd":{"type":"marginAccount","currency":"xbt",`+
			`"balances":{"xbt":"0.5"},"auxiliary":{"usd":0,"pv":0.5,"pnl":0,"af":0,"funding":0}},"flex":{"type":"multiCollateralMarginAccount",`+
			`"currencies":{"USD":{"quantity":5000,"value":5000,"collateral":5000,"available":0}}}},"result":"success","serverTime":"2026-10-09T08:42:00.000Z"}`)
		reportSeparateFlexWallet(ex)
		result, err := ex.UpdateAccountBalances(t.Context(), asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		assert.Equal(t, map[string]accounts.CurrencyBalances{
			"cash":      {},
			"fi_xbtusd": {currency.XBT: {Currency: currency.XBT, Total: 0.5, Hold: 0.5}},
			"flex":      {currency.USD: {Currency: currency.USD, Total: 5000, Hold: 5000}},
		}, futuresWalletBalances(result), "UpdateAccountBalances should hold a balance with nothing available")
	})

	t.Run("futures margin limits", func(t *testing.T) {
		t.Parallel()
		ex := newAccountTestExchange(t, "/derivatives/api/v3/accounts", accountTestMarginAccounts)
		reportSeparateFlexWallet(ex)
		started := time.Now()
		result, err := ex.UpdateAccountBalances(t.Context(), asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		exp := accounts.SubAccounts{
			{
				ID:        "cash",
				AssetType: asset.Futures,
				Balances: accounts.CurrencyBalances{
					currency.XBT: {Currency: currency.XBT, Total: 141.31756797, Free: 141.31756797},
					currency.XRP: {Currency: currency.XRP, Total: 52465.1254, Free: 52465.1254},
				},
			},
			{
				// Unrealised profit takes the available funds beyond the balance, all of which is then free
				ID:        "fi_ethusd",
				AssetType: asset.Futures,
				Balances:  accounts.CurrencyBalances{currency.ETH: {Currency: currency.ETH, Total: 10.5, Free: 10.5}},
			},
			{
				// The available funds are in XBT, the account's currency, so they free none of its XRP
				ID:        "fi_xbtusd",
				AssetType: asset.Futures,
				Balances: accounts.CurrencyBalances{
					currency.XBT: {Currency: currency.XBT, Total: 141.31756797, Hold: 40.57865234, Free: 100.73891563},
					currency.XRP: {Currency: currency.XRP},
				},
			},
			{
				// A margin shortfall leaves no funds available, so the balance is held
				ID:        "fi_xrpusd",
				AssetType: asset.Futures,
				Balances:  accounts.CurrencyBalances{currency.XRP: {Currency: currency.XRP, Total: 6000, Hold: 6000}},
			},
			{
				ID:        "flex",
				AssetType: asset.Futures,
				Balances: accounts.CurrencyBalances{
					currency.XBT: {Currency: currency.XBT, Total: 0.1185308247, Free: 0.1185308247},
					currency.USD: {Currency: currency.USD, Total: 5000, Free: 5000},
					currency.EUR: {Currency: currency.EUR, Total: 4540.5837374453, Free: 4540.5837374453},
				},
			},
		}
		assert.Equal(t, exp, accountTestSubAccounts(t, result, started, time.Now()), "UpdateAccountBalances should keep each free balance within its balance")
	})

	t.Run("futures flex emptied", func(t *testing.T) {
		t.Parallel()
		ex := newAccountTestExchange(t, "/derivatives/api/v3/accounts",
			accountTestFlexWallet(`{"USD":{"quantity":5000,"value":5000,"collateral":5000,"available":5000}}`),
			accountTestFlexWallet(`{}`),
		)
		reportSeparateFlexWallet(ex)
		_, err := ex.UpdateAccountBalances(t.Context(), asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error for the funded wallet")
		started := time.Now()
		result, err := ex.UpdateAccountBalances(t.Context(), asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error for the emptied wallet")
		ended := time.Now()
		stored, err := ex.GetCachedSubAccounts(t.Context(), asset.Futures)
		require.NoError(t, err, "GetCachedSubAccounts must not error")
		exp := accounts.SubAccounts{
			{ID: "cash", AssetType: asset.Futures, Balances: accounts.CurrencyBalances{}},
			{ID: "flex", AssetType: asset.Futures, Balances: accounts.CurrencyBalances{}},
		}
		assert.Equal(t, exp, accountTestSubAccounts(t, result, started, ended), "UpdateAccountBalances should return the emptied wallet")
		assert.Equal(t, exp, accountTestSubAccounts(t, stored, started, ended), "UpdateAccountBalances should clear the emptied wallet's balances")
	})

	t.Run("error replies", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, path, reply string
			a                 asset.Item
			err               error
		}{
			{name: "asset names", path: "/0/public/Assets", reply: `{"error":["EService:Unavailable"]}`, a: asset.Spot, err: errAPIResponse},
			{name: "spot balances", path: "/0/private/BalanceEx", reply: `{"error":["EAPI:Invalid key"]}`, a: asset.Spot, err: request.ErrAuthRequestFailed},
			{
				name:  "futures wallets",
				path:  "/derivatives/api/v3/accounts",
				reply: `{"result":"error","error":"authenticationError","serverTime":"2026-10-09T08:30:00.250Z"}`,
				a:     asset.Futures,
				err:   request.ErrAuthRequestFailed,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					assert.Equal(t, tc.path, r.URL.Path, "UpdateAccountBalances should stop at the failed request")
					_, err := w.Write([]byte(tc.reply))
					assert.NoError(t, err, "Write should not error")
				})
				if tc.path != "/0/public/Assets" {
					seedTestAssetNames(ex)
				}
				_, err := ex.UpdateAccountBalances(t.Context(), tc.a)
				require.ErrorIs(t, err, tc.err, "UpdateAccountBalances must return the error Kraken replied with")
				_, err = ex.GetCachedSubAccounts(t.Context(), tc.a)
				assert.ErrorIs(t, err, accounts.ErrNoSubAccounts, "UpdateAccountBalances should save nothing after an error")
			})
		}
	})

	t.Run("futures without credentials", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		ex.SkipAuthCheck = false
		sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{})
		_, err := ex.UpdateAccountBalances(t.Context(), asset.Futures)
		assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "UpdateAccountBalances should not read the futures wallets without credentials")
	})

	t.Run("spot read overtaken by a newer one", func(t *testing.T) {
		t.Parallel()
		firstArrived, releaseFirst := make(chan struct{}), make(chan struct{})
		var requests atomic.Int32
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			if !assert.Equal(t, "/0/private/BalanceEx", r.URL.Path, "only the extended balances should be read") {
				http.Error(w, "unexpected request", http.StatusNotFound)
				return
			}
			reply := `{"error":[],"result":{"ZUSD":{"balance":"50","hold_trade":"0"}}}`
			if requests.Add(1) == 1 {
				close(firstArrived)
				<-releaseFirst
				reply = `{"error":[],"result":{"ZUSD":{"balance":"100","hold_trade":"0"}}}`
			}
			_, err := w.Write([]byte(reply))
			assert.NoError(t, err, "Write should not error")
		})
		// The older read is held for as long as the newer one takes
		require.NoError(t, ex.SetHTTPClientTimeout(testOperationTimeout), "SetHTTPClientTimeout must not error")
		var releaseOnce sync.Once
		release := func() { releaseOnce.Do(func() { close(releaseFirst) }) }
		t.Cleanup(release)
		seedTestAssetNames(ex)

		var older accounts.SubAccounts
		olderDone := make(chan error, 1)
		started := time.Now()
		go func() {
			var err error
			older, err = ex.UpdateAccountBalances(t.Context(), asset.Spot)
			olderDone <- err
		}()
		awaitClosed(t, firstArrived, "the first read must reach the server")
		newerDone := make(chan error, 1)
		go func() {
			_, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
			newerDone <- err
		}()
		require.NoError(t, awaitError(t, newerDone, "the newer read must finish while the older one is held"), "the newer UpdateAccountBalances must not error")
		release()
		require.NoError(t, awaitError(t, olderDone, "the older read must finish once released"), "the older UpdateAccountBalances must not error")
		b, err := ex.Accounts.GetBalance("", ex.GetDefaultCredentials(), asset.Spot, currency.USD)
		require.NoError(t, err, "GetBalance must not error")
		assert.Equal(t, 50.0, b.Total, "a read requested before the stored one should not be stored over it")
		require.Len(t, older, 1, "the older read must return one account")
		returned := older[0].Balances[currency.USD]
		assert.Equal(t, 100.0, returned.Total, "the older read should return the balance it read")
		assert.WithinRange(t, returned.UpdatedAt, started, b.UpdatedAt, "the older read's balance should carry a time no later than the newer one's")
	})
}

func TestStampUnstoredBalances(t *testing.T) {
	t.Parallel()
	requested := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	stored := requested.Add(time.Second)
	subAccts := accounts.SubAccounts{
		{ID: "cash", AssetType: asset.Futures, Balances: accounts.CurrencyBalances{
			currency.USD: {Currency: currency.USD, Total: 1000, Hold: 400, Free: 600},
			currency.EUR: {Currency: currency.EUR, Total: 20, Free: 20, UpdatedAt: stored},
		}},
		{ID: "flex", AssetType: asset.Futures, Balances: accounts.CurrencyBalances{}},
		{ID: "fi_xbtusd", AssetType: asset.Futures, Balances: accounts.CurrencyBalances{
			currency.XBT: {Currency: currency.XBT, Total: 2, Free: 2},
			currency.XRP: {Currency: currency.XRP},
		}},
	}
	stampUnstoredBalances(subAccts, requested)
	assert.Equal(t, accounts.SubAccounts{
		{ID: "cash", AssetType: asset.Futures, Balances: accounts.CurrencyBalances{
			currency.USD: {Currency: currency.USD, Total: 1000, Hold: 400, Free: 600, UpdatedAt: requested},
			currency.EUR: {Currency: currency.EUR, Total: 20, Free: 20, UpdatedAt: stored},
		}},
		{ID: "flex", AssetType: asset.Futures, Balances: accounts.CurrencyBalances{}},
		{ID: "fi_xbtusd", AssetType: asset.Futures, Balances: accounts.CurrencyBalances{
			currency.XBT: {Currency: currency.XBT, Total: 2, Free: 2, UpdatedAt: requested},
			currency.XRP: {Currency: currency.XRP, UpdatedAt: requested},
		}},
	}, subAccts, "stampUnstoredBalances should time only the balances the store left without one")

	t.Run("a stored account while its subscriber reads it", func(t *testing.T) {
		t.Parallel()
		// Save publishes the balances it is given, so writing even the same value back would race with a subscriber
		balances := accounts.CurrencyBalances{currency.USD: {Currency: currency.USD, Total: 50, Free: 50, UpdatedAt: stored}}
		synctest.Test(t, func(t *testing.T) {
			go func() {
				assert.Equal(t, stored, balances[currency.USD].UpdatedAt, "a stored balance should keep its time")
			}()
			stampUnstoredBalances(accounts.SubAccounts{{AssetType: asset.Spot, Balances: balances}}, requested)
			synctest.Wait()
		})
	})
}

// newHeldFuturesAccountsTestExchange returns an exchange named after the test whose server answers its futures accounts
// reads with replies in turn, holding the first read until release is called. arrived is closed when the first read
// reaches the server
func newHeldFuturesAccountsTestExchange(t *testing.T, replies ...string) (ex *Exchange, arrived <-chan struct{}, release func()) {
	t.Helper()
	first, held := make(chan struct{}), make(chan struct{})
	var reads atomic.Int32
	ex = newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		if !assert.Equal(t, "/derivatives/api/v3/accounts", r.URL.Path, "only the futures accounts should be requested") {
			http.Error(w, "unexpected request", http.StatusNotFound)
			return
		}
		read := int(reads.Add(1))
		if read == 1 {
			close(first)
			<-held
		}
		_, err := w.Write([]byte(replies[min(read, len(replies))-1]))
		assert.NoError(t, err, "Write should not error")
	})
	// The first read is held for as long as what the test does meanwhile takes
	require.NoError(t, ex.SetHTTPClientTimeout(testOperationTimeout), "SetHTTPClientTimeout must not error")
	var once sync.Once
	release = func() { once.Do(func() { close(held) }) }
	t.Cleanup(release)
	return ex, first, release
}

// futuresWalletBalances returns the balances of futures sub-accounts by wallet, without the times they were stored, so
// they compare with an expected value
func futuresWalletBalances(subAccts accounts.SubAccounts) map[string]accounts.CurrencyBalances {
	wallets := make(map[string]accounts.CurrencyBalances, len(subAccts))
	for _, s := range subAccts {
		balances := make(accounts.CurrencyBalances, len(s.Balances))
		for c, b := range s.Balances {
			b.UpdatedAt = time.Time{}
			balances[c] = b
		}
		wallets[s.ID] = balances
	}
	return wallets
}

// storedFuturesWallets returns the futures balances stored for the default credentials by wallet, without the times
// they were stored
func storedFuturesWallets(t *testing.T, ex *Exchange) map[string]accounts.CurrencyBalances {
	t.Helper()
	subAccts, err := ex.Accounts.SubAccounts(ex.GetDefaultCredentials(), asset.Futures)
	require.NoError(t, err, "SubAccounts must not error")
	return futuresWalletBalances(subAccts)
}

// reportSeparateFlexWallet records that the balances feed reported the multi-collateral wallet as a separate wallet for
// ex's default credentials, so that their futures reads and feed updates store it as they hold it while spot is enabled
func reportSeparateFlexWallet(ex *Exchange) {
	ex.futuresBalancesMu.Lock()
	defer ex.futuresBalancesMu.Unlock()
	ex.futuresUnifiedWallets = map[accounts.Credentials]bool{*ex.GetDefaultCredentials(): false}
}

// awaitClosed fails the test with msg unless ch is closed within testWaitTimeout
func awaitClosed(t *testing.T, ch <-chan struct{}, msg string) {
	t.Helper()
	select {
	case <-ch:
	case <-time.After(testWaitTimeout):
		require.FailNow(t, msg)
	}
}

// awaitError returns the error sent on ch, failing the test with msg unless one is sent within testOperationTimeout
func awaitError(t *testing.T, ch <-chan error, msg string) error {
	t.Helper()
	select {
	case err := <-ch:
		return err
	case <-time.After(testOperationTimeout):
		require.FailNow(t, msg)
		return nil
	}
}

func TestUpdateAccountBalancesKeepsNewerFuturesBalances(t *testing.T) {
	t.Parallel()
	const (
		olderRead = `{"result":"success","accounts":{"cash":{"type":"cashAccount","balances":{"usd":"1000","eur":"20"}},` +
			`"flex":{"type":"multiCollateralMarginAccount","currencies":{"USD":{"quantity":1000,"available":1000},"ETH":{"quantity":20,"available":20}}},` +
			`"fi_xbtusd":{"type":"marginAccount","currency":"xbt","balances":{"xbt":"2","xrp":"20"},"auxiliary":{"af":2},` +
			`"marginRequirements":{},"triggerEstimates":{}}},"serverTime":"2026-10-19T00:00:00.000Z"}`
		newerRead = `{"result":"success","accounts":{"cash":{"type":"cashAccount","balances":{"usd":"500"}},` +
			`"flex":{"type":"multiCollateralMarginAccount","currencies":{"USD":{"quantity":500,"available":500}}},` +
			`"fi_xbtusd":{"type":"marginAccount","currency":"xbt","balances":{"xbt":"5","xrp":"50"},"auxiliary":{"af":5},` +
			`"marginRequirements":{},"triggerEstimates":{}},"fi_ethusd":{"type":"marginAccount","currency":"eth","balances":{"eth":"3"},` +
			`"auxiliary":{"af":3},"marginRequirements":{},"triggerEstimates":{}}},"serverTime":"2026-10-19T00:00:01.000Z"}`
	)
	read := map[string]accounts.CurrencyBalances{
		"cash": {
			currency.USD: {Currency: currency.USD, Total: 1000, Free: 1000},
			currency.EUR: {Currency: currency.EUR, Total: 20, Free: 20},
		},
		"flex": {
			currency.USD: {Currency: currency.USD, Total: 1000, Free: 1000},
			currency.ETH: {Currency: currency.ETH, Total: 20, Free: 20},
		},
		"fi_xbtusd": {
			currency.XBT: {Currency: currency.XBT, Total: 2, Free: 2},
			currency.XRP: {Currency: currency.XRP, Total: 20, Free: 20},
		},
	}
	readWith := func(wallet string, balances accounts.CurrencyBalances) map[string]accounts.CurrencyBalances {
		exp := maps.Clone(read)
		exp[wallet] = balances
		return exp
	}
	readMarginCurrencies := map[string]currency.Code{"fi_xbtusd": currency.NewCode("xbt")}
	feed := func(msg string, creds *accounts.Credentials) func(context.Context, *Exchange) error {
		return func(ctx context.Context, ex *Exchange) error {
			if creds != nil {
				ctx = accounts.DeployCredentialsToContext(ctx, creds)
			}
			return ex.wsFuturesHandleData(ctx, nil, []byte(msg))
		}
	}
	for _, tc := range []struct {
		name                string
		newer               func(context.Context, *Exchange) error
		exp                 map[string]accounts.CurrencyBalances
		expMarginCurrencies map[string]currency.Code
	}{
		{
			name:  "cash update",
			newer: feed(`{"feed":"balances","account":"DemoUser","holding":{"USD":500,"GBP":7},"timestamp":1640995200000,"seq":2}`, nil),
			exp: readWith("cash", accounts.CurrencyBalances{
				currency.USD: {Currency: currency.USD, Total: 500, Free: 500},
				currency.EUR: read["cash"][currency.EUR],
				currency.GBP: {Currency: currency.GBP, Total: 7, Free: 7},
			}),
			expMarginCurrencies: readMarginCurrencies,
		},
		{
			name: "multi-collateral update",
			newer: feed(`{"feed":"balances","account":"DemoUser","flex_futures":{"currencies":{"USD":{"quantity":500,"available":250}}},`+
				`"timestamp":1640995200000,"seq":2}`, nil),
			exp: readWith("flex", accounts.CurrencyBalances{
				currency.USD: {Currency: currency.USD, Total: 500, Hold: 250, Free: 250},
				currency.ETH: read["flex"][currency.ETH],
			}),
			expMarginCurrencies: readMarginCurrencies,
		},
		{
			name: "margin account update",
			newer: feed(`{"feed":"balances","account":"DemoUser","futures":{"F-XBT:USD":{"name":"F-XBT:USD","pair":"XBT/USD","unit":"XBT",`+
				`"balance":0.75,"available":0.5}},"timestamp":1640995200000,"seq":2}`, nil),
			exp: readWith("fi_xbtusd", accounts.CurrencyBalances{
				currency.XBT: {Currency: currency.XBT, Total: 0.75, Hold: 0.25, Free: 0.5},
				currency.XRP: read["fi_xbtusd"][currency.XRP],
			}),
			expMarginCurrencies: readMarginCurrencies,
		},
		{
			name:                "cash snapshot",
			newer:               feed(`{"feed":"balances_snapshot","account":"DemoUser","holding":{"USD":500},"timestamp":1640995200000,"seq":1}`, nil),
			exp:                 readWith("cash", accounts.CurrencyBalances{currency.USD: {Currency: currency.USD, Total: 500, Free: 500}}),
			expMarginCurrencies: readMarginCurrencies,
		},
		{
			name:                "empty cash snapshot",
			newer:               feed(`{"feed":"balances_snapshot","account":"DemoUser","holding":{},"timestamp":1640995200000,"seq":1}`, nil),
			exp:                 readWith("cash", accounts.CurrencyBalances{}),
			expMarginCurrencies: readMarginCurrencies,
		},
		{
			name: "empty multi-collateral snapshot",
			newer: feed(`{"feed":"balances_snapshot","account":"DemoUser","flex_futures":{"currencies":{}},"timestamp":1640995200000,"seq":1}`,
				nil),
			exp:                 readWith("flex", accounts.CurrencyBalances{}),
			expMarginCurrencies: readMarginCurrencies,
		},
		{
			name: "update leaving every wallet out",
			newer: feed(`{"feed":"balances","account":"DemoUser","holding":{},"futures":{},"flex_futures":{"currencies":{}},`+
				`"timestamp":1640995200000,"seq":2}`, nil),
			exp:                 read,
			expMarginCurrencies: readMarginCurrencies,
		},
		{
			name: "other credentials' update",
			newer: feed(`{"feed":"balances","account":"DemoUser","holding":{"USD":500},"timestamp":1640995200000,"seq":2}`,
				&accounts.Credentials{Key: "other-key", Secret: testSecret}),
			exp:                 read,
			expMarginCurrencies: readMarginCurrencies,
		},
		{
			name: "newer read",
			newer: func(ctx context.Context, ex *Exchange) error {
				_, err := ex.UpdateAccountBalances(ctx, asset.Futures)
				return err
			},
			exp: map[string]accounts.CurrencyBalances{
				"cash": {currency.USD: {Currency: currency.USD, Total: 500, Free: 500}},
				"flex": {currency.USD: {Currency: currency.USD, Total: 500, Free: 500}},
				"fi_xbtusd": {
					currency.XBT: {Currency: currency.XBT, Total: 5, Free: 5},
					currency.XRP: {Currency: currency.XRP, Total: 50, Free: 50},
				},
				"fi_ethusd": {currency.ETH: {Currency: currency.ETH, Total: 3, Free: 3}},
			},
			expMarginCurrencies: map[string]currency.Code{"fi_xbtusd": currency.NewCode("xbt"), "fi_ethusd": currency.NewCode("eth")},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, arrived, release := newHeldFuturesAccountsTestExchange(t, olderRead, newerRead)
			reportSeparateFlexWallet(ex)
			require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{
				{ID: "cash", AssetType: asset.Futures, Balances: accounts.CurrencyBalances{currency.USD: {Total: 1, Free: 1}, currency.EUR: {Total: 1, Free: 1}}},
				{ID: "flex", AssetType: asset.Futures, Balances: accounts.CurrencyBalances{currency.USD: {Total: 1, Free: 1}, currency.ETH: {Total: 1, Free: 1}}},
				{ID: "fi_xbtusd", AssetType: asset.Futures, Balances: accounts.CurrencyBalances{currency.XBT: {Total: 1, Free: 1}, currency.XRP: {Total: 1, Free: 1}}},
			}, true), "Save must not error")
			setFuturesMarginCurrencies(ex, map[string]currency.Code{"fi_xbtusd": currency.XBT})
			type result struct {
				subAccts accounts.SubAccounts
				err      error
			}
			older := make(chan result, 1)
			started := time.Now()
			go func() {
				subAccts, err := ex.UpdateAccountBalances(t.Context(), asset.Futures)
				older <- result{subAccts, err}
			}()
			awaitClosed(t, arrived, "the older read must reach the server")
			reached := time.Now()
			newer := make(chan error, 1)
			go func() { newer <- tc.newer(t.Context(), ex) }()
			require.NoError(t, awaitError(t, newer, "the newer store must finish while the older read is held"), "the newer store must not error")
			relayed(ex)
			release()
			var r result
			select {
			case r = <-older:
			case <-time.After(testOperationTimeout):
				require.FailNow(t, "the older read must finish once released")
			}
			require.NoError(t, r.err, "the older UpdateAccountBalances must not error")
			assert.Equal(t, read, futuresWalletBalances(r.subAccts), "UpdateAccountBalances should return the balances it read")
			for _, s := range r.subAccts {
				for c, b := range s.Balances {
					latest := reached
					stored, err := ex.Accounts.GetBalance(s.ID, ex.GetDefaultCredentials(), asset.Futures, c)
					if err == nil {
						latest = stored.UpdatedAt
					} else {
						require.ErrorIsf(t, err, accounts.ErrNoBalances, "the %s wallet's %s must be stored or missing", s.ID, c)
					}
					assert.WithinRangef(t, b.UpdatedAt, started, latest, "the %s wallet's %s should carry a time no later than the one stored for it, or than its read's arrival without one", s.ID, c)
				}
			}
			assert.Equal(t, tc.exp, storedFuturesWallets(t, ex), "UpdateAccountBalances should not store balances over ones stored after it was requested")
			ex.futuresMarginCurrenciesMu.Lock()
			marginCurrencies := ex.futuresMarginCurrencies[*ex.GetDefaultCredentials()].currencies
			ex.futuresMarginCurrenciesMu.Unlock()
			assert.Equal(t, tc.expMarginCurrencies, marginCurrencies, "UpdateAccountBalances should not replace the margin accounts a newer read recorded")
		})
	}
}

func TestSaveFuturesBalances(t *testing.T) {
	t.Parallel()
	ex := newHTTPTestExchange(t, func(http.ResponseWriter, *http.Request) {
		assert.Fail(t, "saveFuturesBalances should make no request")
	})
	noCreds := newTestExchange(t)
	noCreds.SkipAuthCheck = false
	sharedtestvalues.SetTestCredentials(noCreds, &accounts.Credentials{})
	assert.ErrorIs(t, noCreds.saveFuturesBalances(t.Context(), 1, nil), exchange.ErrCredentialsAreEmpty, "saveFuturesBalances should reject missing credentials")

	creds := ex.GetDefaultCredentials()
	reportSeparateFlexWallet(ex)
	require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{
		{ID: "cash", AssetType: asset.Futures, Balances: accounts.CurrencyBalances{currency.USD: {Total: 1, Free: 1}, currency.EUR: {Total: 1, Free: 1}}},
		{ID: "flex", AssetType: asset.Futures, Balances: accounts.CurrencyBalances{currency.USD: {Total: 1, Free: 1}}},
		{ID: "fi_xbtusd", AssetType: asset.Futures, Balances: accounts.CurrencyBalances{currency.XBT: {Total: 1, Free: 1}, currency.XRP: {Total: 1, Free: 1}}},
	}, true), "Save must not error")
	requested := uint64(2)
	before, after := requested-1, requested+1
	ex.futuresBalancesMu.Lock()
	ex.futuresWalletStored(creds, "flex").whole = after
	// EUR is kept although the read does not list it, and GBP is left out, as none is stored
	ex.futuresWalletStored(creds, "cash").currencies[currency.EUR] = after
	ex.futuresWalletStored(creds, "cash").currencies[currency.GBP] = after
	ex.futuresWalletStored(creds, "fi_xbtusd").currencies[currency.XBT] = after
	ex.futuresWalletStored(creds, "fi_xbtusd").currencies[currency.XRP] = before
	ex.futuresBalancesMu.Unlock()
	read := accounts.SubAccounts{
		{ID: "cash", AssetType: asset.Futures, Balances: accounts.CurrencyBalances{
			currency.USD: {Currency: currency.USD, Total: 10, Free: 10},
			currency.GBP: {Currency: currency.GBP, Total: 10, Free: 10},
		}},
		{ID: "flex", AssetType: asset.Futures, Balances: accounts.CurrencyBalances{currency.USD: {Currency: currency.USD, Total: 10, Free: 10}}},
		{ID: "fi_xbtusd", AssetType: asset.Futures, Balances: accounts.CurrencyBalances{
			currency.XBT: {Currency: currency.XBT, Total: 10, Free: 10},
			currency.XRP: {Currency: currency.XRP, Total: 10, Free: 10},
		}},
		{ID: "fi_ethusd", AssetType: asset.Futures, Balances: accounts.CurrencyBalances{currency.ETH: {Currency: currency.ETH, Total: 10, Free: 10}}},
	}
	expRead := futuresWalletBalances(read)
	require.NoError(t, ex.saveFuturesBalances(t.Context(), requested, read), "saveFuturesBalances must not error")
	exp := map[string]accounts.CurrencyBalances{
		"cash": {
			currency.USD: {Currency: currency.USD, Total: 10, Free: 10},
			currency.EUR: {Currency: currency.EUR, Total: 1, Free: 1},
		},
		"flex": {currency.USD: {Currency: currency.USD, Total: 1, Free: 1}},
		"fi_xbtusd": {
			currency.XBT: {Currency: currency.XBT, Total: 1, Free: 1},
			currency.XRP: {Currency: currency.XRP, Total: 10, Free: 10},
		},
		"fi_ethusd": {currency.ETH: {Currency: currency.ETH, Total: 10, Free: 10}},
	}
	assert.Equal(t, exp, storedFuturesWallets(t, ex), "saveFuturesBalances should store the read's balances, except those stored after it was requested")
	assert.Equal(t, expRead, futuresWalletBalances(read), "saveFuturesBalances should leave the read's balances as read")
	expStored := map[string]*futuresWalletStores{
		"cash":      {whole: requested, currencies: map[currency.Code]uint64{currency.EUR: after, currency.GBP: after}},
		"flex":      {whole: after, currencies: map[currency.Code]uint64{}},
		"fi_xbtusd": {whole: requested, currencies: map[currency.Code]uint64{currency.XBT: after, currency.XRP: before}},
		"fi_ethusd": {whole: requested, currencies: map[currency.Code]uint64{}},
	}
	ex.futuresBalancesMu.Lock()
	assert.Equal(t, expStored, ex.futuresWalletsStored[*creds], "saveFuturesBalances should record the read each wallet it stored came from")
	ex.futuresBalancesMu.Unlock()

	// The balances feed's word that the multi-collateral wallet is the unified wallet empties it, whatever was stored
	// after the read was requested, as spot lists its funds
	ex.futuresBalancesMu.Lock()
	ex.futuresUnifiedWallets = map[accounts.Credentials]bool{*creds: true}
	ex.futuresBalancesMu.Unlock()
	unifiedRead := accounts.SubAccounts{{ID: "flex", AssetType: asset.Futures, Balances: accounts.CurrencyBalances{currency.USD: {Currency: currency.USD, Total: 10, Free: 10}}}}
	require.NoError(t, ex.saveFuturesBalances(t.Context(), requested, unifiedRead), "saveFuturesBalances must not error for the unified wallet")
	assert.Equal(t, map[string]accounts.CurrencyBalances{"flex": {}}, futuresWalletBalances(unifiedRead), "saveFuturesBalances should replace the read's unified wallet with the emptied one it stores")
	assert.Empty(t, storedFuturesWallets(t, ex)["flex"], "saveFuturesBalances should store the unified wallet emptied")
	ex.futuresBalancesMu.Lock()
	assert.Equal(t, futuresWalletStores{currencies: map[currency.Code]uint64{}}, *ex.futuresWalletStored(creds, "flex"),
		"saveFuturesBalances should forget the reads and messages the emptied wallet's balances came from")
	ex.futuresBalancesMu.Unlock()
	onceCtx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "once-key", Secret: testSecret})
	onceCreds, err := noCreds.GetCredentials(onceCtx)
	require.NoError(t, err, "GetCredentials must not error for context credentials")
	noCreds.futuresUnifiedWallets = map[accounts.Credentials]bool{*onceCreds: true}
	assert.ErrorIs(t, noCreds.saveFuturesBalances(&credentialsOnceContext{Context: onceCtx}, requested, accounts.SubAccounts{accounts.NewSubAccount(asset.Futures, "flex")}),
		exchange.ErrCredentialsAreEmpty, "saveFuturesBalances should return the error storing the unified wallet emptied")

	unsupported := accounts.SubAccounts{{ID: "unsupported", AssetType: asset.Empty, Balances: accounts.CurrencyBalances{currency.USD: {Total: 10, Free: 10}}}}
	assert.ErrorIs(t, ex.saveFuturesBalances(t.Context(), requested, unsupported), asset.ErrNotSupported, "saveFuturesBalances should return the error saving the read")
	ex.futuresBalancesMu.Lock()
	ex.futuresWalletStored(creds, "unsupported").currencies[currency.USD] = after
	ex.futuresBalancesMu.Unlock()
	assert.ErrorIs(t, ex.saveFuturesBalances(t.Context(), requested, unsupported), asset.ErrNotSupported, "saveFuturesBalances should return the error reading a balance it keeps")
	ex.futuresBalancesMu.Lock()
	assert.Zero(t, ex.futuresWalletStored(creds, "unsupported").whole, "saveFuturesBalances should record nothing of a read it could not save")
	ex.futuresBalancesMu.Unlock()
}

func TestFuturesWalletStored(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	creds, other := &accounts.Credentials{Key: "test-key"}, &accounts.Credentials{Key: "other-key"}
	ex.futuresBalancesMu.Lock()
	defer ex.futuresBalancesMu.Unlock()
	cash := ex.futuresWalletStored(creds, "cash")
	assert.Equal(t, &futuresWalletStores{currencies: map[currency.Code]uint64{}}, cash, "futuresWalletStored should add an empty record for a wallet without one")
	cash.whole = 1
	assert.Same(t, cash, ex.futuresWalletStored(creds, "cash"), "futuresWalletStored should return the wallet's record")
	assert.NotSame(t, cash, ex.futuresWalletStored(creds, "flex"), "futuresWalletStored should keep each wallet's record apart")
	assert.NotSame(t, cash, ex.futuresWalletStored(other, "cash"), "futuresWalletStored should keep each credentials' records apart")
}

func TestFuturesWalletToStore(t *testing.T) { //nolint:tparallel // the cases share ex's wallet records in order, under the lock the test holds
	t.Parallel()
	ex := newHTTPTestExchange(t, func(http.ResponseWriter, *http.Request) {
		assert.Fail(t, "futuresWalletToStore should make no request")
	})
	creds := ex.GetDefaultCredentials()
	require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{
		{ID: "cash", AssetType: asset.Futures, Balances: accounts.CurrencyBalances{currency.USD: {Total: 1, Free: 1}, currency.EUR: {Total: 1, Free: 1}}},
	}, true), "Save must not error")
	read := &accounts.SubAccount{ID: "cash", AssetType: asset.Futures, Balances: accounts.CurrencyBalances{
		currency.USD: {Currency: currency.USD, Total: 10, Free: 10},
		currency.EUR: {Currency: currency.EUR, Total: 10, Free: 10},
		currency.GBP: {Currency: currency.GBP, Total: 10, Free: 10},
	}}
	expRead := futuresWalletBalances(accounts.SubAccounts{read})
	ex.futuresBalancesMu.Lock()
	defer ex.futuresBalancesMu.Unlock()
	cash := ex.futuresWalletStored(creds, "cash")
	cash.whole = 2
	// GBP was stored on its own but is no longer stored, so a store before it leaves it out
	cash.currencies = map[currency.Code]uint64{currency.USD: 4, currency.EUR: 3, currency.GBP: 4}
	// The cases share ex, cash and read in order, under the lock held above, so each also checks that a call keeps
	// nothing from the last
	for _, tc := range []struct {
		n   uint64
		exp map[string]accounts.CurrencyBalances
	}{
		{n: 1},
		{n: 2, exp: map[string]accounts.CurrencyBalances{"cash": {
			currency.USD: {Currency: currency.USD, Total: 1, Free: 1},
			currency.EUR: {Currency: currency.EUR, Total: 1, Free: 1},
		}}},
		{n: 3, exp: map[string]accounts.CurrencyBalances{"cash": {
			currency.USD: {Currency: currency.USD, Total: 1, Free: 1},
			currency.EUR: {Currency: currency.EUR, Total: 10, Free: 10},
		}}},
	} {
		t.Run("store numbered "+strconv.FormatUint(tc.n, 10), func(t *testing.T) {
			s, err := ex.futuresWalletToStore(creds, tc.n, read)
			require.NoErrorf(t, err, "futuresWalletToStore must not error for a store numbered %d", tc.n)
			if tc.exp == nil {
				assert.Nilf(t, s, "futuresWalletToStore should leave a wallet stored whole after a store numbered %d as stored", tc.n)
				return
			}
			require.NotNilf(t, s, "futuresWalletToStore must return the wallet a store numbered %d stores", tc.n)
			assert.Equalf(t, tc.exp, futuresWalletBalances(accounts.SubAccounts{s}), "futuresWalletToStore should keep only the balances stored after a store numbered %d", tc.n)
		})
	}
	s, err := ex.futuresWalletToStore(creds, 4, read)
	require.NoError(t, err, "futuresWalletToStore must not error")
	assert.Same(t, read, s, "futuresWalletToStore should store a wallet nothing newer stored as read")
	assert.Equal(t, expRead, futuresWalletBalances(accounts.SubAccounts{read}), "futuresWalletToStore should leave the read's balances as read")

	ex.futuresWalletStored(creds, "unsupported").currencies[currency.USD] = 9
	_, err = ex.futuresWalletToStore(creds, 1, &accounts.SubAccount{ID: "unsupported", AssetType: asset.Empty, Balances: accounts.CurrencyBalances{}})
	assert.ErrorIs(t, err, asset.ErrNotSupported, "futuresWalletToStore should return the error reading a balance it keeps")
}

func TestFuturesWalletStoresRecordWhole(t *testing.T) { //nolint:tparallel // each case records after the cases before it
	t.Parallel()
	s := &futuresWalletStores{currencies: map[currency.Code]uint64{}}
	// The cases record into s in turn, each checking the number the records before it left
	for _, tc := range []struct {
		name   string
		n, exp uint64
	}{
		{name: "first record", n: 3, exp: 3},
		{name: "lower number", n: 1, exp: 3},
		{name: "same number", n: 3, exp: 3},
		{name: "higher number", n: 5, exp: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.recordWhole(tc.n)
			assert.Equalf(t, tc.exp, s.whole, "recordWhole should keep the highest number after recording %d", tc.n)
		})
	}
}

func TestFuturesWalletStoresRecordCurrency(t *testing.T) { //nolint:tparallel // each case records after the cases before it
	t.Parallel()
	s := &futuresWalletStores{currencies: map[currency.Code]uint64{}}
	// The cases record into s in turn, each checking the number the records before it left
	for _, tc := range []struct {
		name   string
		n, exp uint64
	}{
		{name: "first record", n: 3, exp: 3},
		{name: "lower number", n: 1, exp: 3},
		{name: "same number", n: 3, exp: 3},
		{name: "higher number", n: 5, exp: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s.recordCurrency(currency.USD, tc.n)
			assert.Equalf(t, tc.exp, s.currencies[currency.USD], "recordCurrency should keep the highest number after recording %d", tc.n)
		})
	}
	s.recordCurrency(currency.EUR, 2)
	assert.Equal(t, map[currency.Code]uint64{currency.USD: 5, currency.EUR: 2}, s.currencies, "recordCurrency should record each currency apart")
}

func TestFuturesWalletStoresCurrencyStoredAfter(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name               string
		whole, usd, eur, n uint64
		exp                bool
	}{
		{name: "wallet stored whole after", whole: 3, n: 2, exp: true},
		{name: "wallet stored whole by the same store", whole: 3, n: 3},
		{name: "currency stored after", usd: 3, n: 2, exp: true},
		{name: "currency stored by the same store", usd: 3, n: 3},
		{name: "wallet and currency stored before", whole: 1, usd: 2, n: 3},
		{name: "another currency stored after", eur: 5, n: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := &futuresWalletStores{whole: tc.whole, currencies: map[currency.Code]uint64{currency.USD: tc.usd, currency.EUR: tc.eur}}
			assert.Equalf(t, tc.exp, s.currencyStoredAfter(currency.USD, tc.n), "currencyStoredAfter should report USD stored after %d for %+v", tc.n, tc)
		})
	}
}

func TestSaveFuturesMarginCurrencies(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	creds, other := &accounts.Credentials{Key: "test-key"}, &accounts.Credentials{Key: "other-key"}
	xbt, eth := map[string]currency.Code{"fi_xbtusd": currency.XBT}, map[string]currency.Code{"fi_ethusd": currency.ETH}
	ex.saveFuturesMarginCurrencies(creds, 2, xbt)
	ex.saveFuturesMarginCurrencies(creds, 1, eth)
	ex.saveFuturesMarginCurrencies(other, 1, eth)
	exp := map[accounts.Credentials]futuresMarginRead{
		*creds: {requested: 2, currencies: xbt},
		*other: {requested: 1, currencies: eth},
	}
	assert.Equal(t, exp, ex.futuresMarginCurrencies, "saveFuturesMarginCurrencies should keep the margin accounts of a read requested later")
	ex.saveFuturesMarginCurrencies(creds, 3, eth)
	exp[*creds] = futuresMarginRead{requested: 3, currencies: eth}
	assert.Equal(t, exp, ex.futuresMarginCurrencies, "saveFuturesMarginCurrencies should let a read requested later replace the margin accounts")
	ex.saveFuturesMarginCurrencies(creds, 3, xbt)
	exp[*creds] = futuresMarginRead{requested: 3, currencies: xbt}
	assert.Equal(t, exp, ex.futuresMarginCurrencies, "saveFuturesMarginCurrencies should let a read numbered the same replace the margin accounts")
}

func TestAssetCode(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	seedTestAssetNames(ex)
	names := []string{"XXBT", "BTC", "ZUSD", "USD", "XXDG", "DOGE", "SOL"}
	codes := make(map[string]currency.Code, len(names))
	for _, name := range names {
		codes[name] = ex.assetCode(name)
	}
	// SOL stands for a recently listed asset, which the seeded names do not know and whose name is its own alternative
	exp := map[string]currency.Code{
		"XXBT": currency.XBT,
		"BTC":  currency.XBT,
		"ZUSD": currency.USD,
		"USD":  currency.USD,
		"XXDG": currency.XDG,
		"DOGE": currency.XDG,
		"SOL":  currency.SOL,
	}
	assert.Equal(t, exp, codes, "assetCode should return the alternative name of each internal or display name")
}

func TestEnsureAssetNames(t *testing.T) {
	t.Parallel()
	t.Run("seeded", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(http.ResponseWriter, *http.Request) {
			assert.Fail(t, "ensureAssetNames should not request the names it holds")
		})
		seedTestAssetNames(ex)
		assert.NoError(t, ex.ensureAssetNames(t.Context()), "ensureAssetNames should not error")
	})

	t.Run("error reply", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/0/public/Assets", r.URL.Path, "ensureAssetNames should request the asset names")
			_, err := w.Write([]byte(`{"error":["EService:Unavailable"]}`))
			assert.NoError(t, err, "Write should not error")
		})
		require.ErrorIs(t, ex.ensureAssetNames(t.Context()), errAPIResponse, "ensureAssetNames must return the error Kraken replied with")
		assert.False(t, ex.assetNames.seeded(), "ensureAssetNames should leave the names unseeded, so they are requested again")
	})

	ex := newTestExchange(t)
	require.NoError(t, ex.ensureAssetNames(t.Context()), "ensureAssetNames must not error")
	if !mockTests || ex.HTTPRecording {
		alt, ok := ex.assetNames.alternativeName("XXBT")
		assert.True(t, ok, "ensureAssetNames should seed XXBT")
		assert.Equal(t, "XBT", alt, "ensureAssetNames should seed XXBT's alternative name")
		return
	}
	type seededNames struct {
		alternative, display map[string]string
	}
	// Internal names and display names both translate to alternative names, and only the display names that differ
	// translate back
	exp := seededNames{
		alternative: map[string]string{
			"XBT.M": "XBT.M",
			"XETH":  "ETH",
			"XXBT":  "XBT",
			"XXDG":  "XDG",
			"ZUSD":  "USD",
			"BTC":   "XBT",
			"BTC.M": "XBT.M",
			"DOGE":  "XDG",
			"ETH":   "ETH",
			"USD":   "USD",
		},
		display: map[string]string{"XBT": "BTC", "XBT.M": "BTC.M", "XDG": "DOGE"},
	}
	assert.Equal(t, exp, seededNames{ex.assetNames.alternative, ex.assetNames.display}, "ensureAssetNames should seed every asset name")
}

func TestGetAccountFundingHistory(t *testing.T) {
	t.Parallel()
	t.Run("error replies", func(t *testing.T) {
		t.Parallel()
		for name, failed := range map[string]string{
			"asset names": "/0/public/Assets",
			"deposits":    "/0/private/DepositStatus",
			"withdrawals": "/0/private/WithdrawStatus",
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					reply := `{"error":[],"result":[]}`
					switch r.URL.Path {
					case failed:
						reply = `{"error":["EService:Unavailable"]}`
					case "/0/public/Assets":
						reply = `{"error":[],"result":{"XXBT":{"aclass":"currency","altname":"XBT","decimals":10,"display_decimals":5,"status":"enabled"}}}`
					}
					_, err := w.Write([]byte(reply))
					assert.NoError(t, err, "Write should not error")
				})
				_, err := ex.GetAccountFundingHistory(t.Context())
				assert.ErrorIs(t, err, errAPIResponse, "GetAccountFundingHistory should return the error Kraken replied with")
			})
		}
	})

	ex := newTestExchange(t)
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
	result, err := ex.GetAccountFundingHistory(t.Context())
	require.NoError(t, err, "GetAccountFundingHistory must not error")
	if !mockTests || ex.HTTPRecording {
		assert.NotNil(t, result, "GetAccountFundingHistory should return the recent deposits and withdrawals")
		return
	}
	// Kraken names assets by their internal names, which the seeded asset names translate; they do not know USDT, which
	// keeps its own name
	exp := []exchange.FundingHistory{
		{
			ExchangeName:    ex.Name,
			Status:          "Success",
			TransferID:      "FTRbJ2s-Wc8pQ4rKmzVy56xTGa7Lh",
			Description:     "Bitcoin",
			Timestamp:       time.Unix(1791031122, 0),
			Currency:        "XBT",
			Amount:          0.78125,
			Fee:             0.00001,
			TransferType:    "deposit",
			CryptoToAddress: "2Myd4eaAW96ojk38A2uDK4FbioCayvkEgVq",
			CryptoTxID:      "6544b41b607d8b2512baf801755a3a87b6890eacdb451be8a94059fb11f0a8d9",
		},
		{
			ExchangeName:    ex.Name,
			Status:          "Settled",
			TransferID:      "FTQcuak-V6Za8qrPnhsTx47yYLz8Tg",
			Description:     "Ether (Hex)",
			Timestamp:       time.Unix(1790328722, 0),
			Currency:        "ETH",
			Amount:          0.1383862742,
			Fee:             0.00005,
			TransferType:    "deposit",
			CryptoToAddress: "0xca210f4121dc891c9154026c3ae3d1832a005048",
			CryptoTxID:      "0x339c505eba389bf2c6bebb982cc30c6d82d0bd6a37521fa292890b6b180affc0",
		},
		{
			ExchangeName:    ex.Name,
			Status:          "Success",
			TransferID:      "FTRk9Pq-Wd2sLm7vXcB4nZy31QaHf",
			Description:     "Tether USD (TRC20)",
			Timestamp:       time.Unix(1789712722, 0),
			Currency:        "USDT",
			Amount:          500,
			TransferType:    "deposit",
			CryptoToAddress: "TNVTdTSPRnXkZVAXk1Tq9mW8tT1tqZ8JFr",
			CryptoTxID:      "a1c3e5f7091b2d4f6a8c0e2b4d6f8a0c2e4b6d8f0a2c4e6b8d0f2a4c6e8b0d2f",
		},
		{
			ExchangeName:    ex.Name,
			Status:          "Success",
			TransferID:      "BSNFZU2-MEFN4G-J3NEZV",
			Description:     "Tether USD (TRC20)",
			Timestamp:       time.Unix(1791421057, 0),
			Currency:        "USDT",
			Amount:          1996.5,
			Fee:             2.5,
			TransferType:    "withdrawal",
			CryptoToAddress: "TQmdxSuC16EhFg8FZWtYgrfFRosoRF7bCp",
			CryptoTxID:      "1c7a642fb7387bbc2c6a2c509fd1ae146937f4cf793b4079a4f0715e3a02615a",
			CryptoChain:     "Tron",
		},
		{
			ExchangeName:    ex.Name,
			Status:          "Success",
			TransferID:      "A2BF34S-O7LBNQ-UE4Y4O",
			Description:     "Ether",
			Timestamp:       time.Unix(1791416477, 0),
			Currency:        "ETH",
			Amount:          9.995,
			Fee:             0.005,
			TransferType:    "withdrawal",
			CryptoToAddress: "0x7cb275a5e07ba943fee972e165d80daa67cb2dd0",
			CryptoTxID:      "0x288b83c6b0904d8400ef44e1c9e2187b5c8f7ea3d838222d53f701a15b5c274d",
			CryptoChain:     "Ethereum",
		},
		{
			ExchangeName:    ex.Name,
			Status:          "Pending",
			TransferID:      "FTQcuak-V6Za8qrWnhzTx67yYHz8Tg",
			Description:     "Bitcoin",
			Timestamp:       time.Unix(1790269786, 0),
			Currency:        "XBT",
			Amount:          0.72485,
			Fee:             0.0002,
			TransferType:    "withdrawal",
			CryptoToAddress: "bc1qm32pq4zk7ldx3ewt0j37s2gk8r6dv5e3hq9ka0",
			CryptoTxID:      "29323ce235cee8dae22503caba7a4a5a2ae8ad3a506879a03b1e87992923d804",
			CryptoChain:     "Bitcoin",
		},
	}
	assert.Equal(t, exp, result, "GetAccountFundingHistory should return every recent deposit and withdrawal")
}

func TestGetWithdrawalsHistory(t *testing.T) {
	t.Parallel()
	t.Run("every asset", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
		result, err := ex.GetWithdrawalsHistory(t.Context(), currency.EMPTYCODE, asset.Spot)
		require.NoError(t, err, "GetWithdrawalsHistory must not error")
		if !mockTests || ex.HTTPRecording {
			assert.NotNil(t, result, "GetWithdrawalsHistory should return the recent withdrawals")
			return
		}
		// Kraken returns every asset's withdrawals without an asset filter, each under its internal name
		exp := []exchange.WithdrawalHistory{
			{
				Status:          "Success",
				TransferID:      "BSNFZU2-MEFN4G-J3NEZV",
				Description:     "Tether USD (TRC20)",
				Timestamp:       time.Unix(1791421057, 0),
				Currency:        "USDT",
				Amount:          1996.5,
				Fee:             2.5,
				TransferType:    "withdrawal",
				CryptoToAddress: "TQmdxSuC16EhFg8FZWtYgrfFRosoRF7bCp",
				CryptoTxID:      "1c7a642fb7387bbc2c6a2c509fd1ae146937f4cf793b4079a4f0715e3a02615a",
				CryptoChain:     "Tron",
			},
			{
				Status:          "Success",
				TransferID:      "A2BF34S-O7LBNQ-UE4Y4O",
				Description:     "Ether",
				Timestamp:       time.Unix(1791416477, 0),
				Currency:        "ETH",
				Amount:          9.995,
				Fee:             0.005,
				TransferType:    "withdrawal",
				CryptoToAddress: "0x7cb275a5e07ba943fee972e165d80daa67cb2dd0",
				CryptoTxID:      "0x288b83c6b0904d8400ef44e1c9e2187b5c8f7ea3d838222d53f701a15b5c274d",
				CryptoChain:     "Ethereum",
			},
			{
				Status:          "Pending",
				TransferID:      "FTQcuak-V6Za8qrWnhzTx67yYHz8Tg",
				Description:     "Bitcoin",
				Timestamp:       time.Unix(1790269786, 0),
				Currency:        "XBT",
				Amount:          0.72485,
				Fee:             0.0002,
				TransferType:    "withdrawal",
				CryptoToAddress: "bc1qm32pq4zk7ldx3ewt0j37s2gk8r6dv5e3hq9ka0",
				CryptoTxID:      "29323ce235cee8dae22503caba7a4a5a2ae8ad3a506879a03b1e87992923d804",
				CryptoChain:     "Bitcoin",
			},
		}
		assert.Equal(t, exp, result, "GetWithdrawalsHistory should name each withdrawal's own asset")
	})
	t.Run("asset names that cannot be read", func(t *testing.T) {
		t.Parallel()
		ex := newRouteTestExchange(t, map[string][]byte{"/0/public/Assets": []byte(`{"error":["EService:Unavailable"]}`)})
		_, err := ex.GetWithdrawalsHistory(t.Context(), currency.XBT, asset.Spot)
		assert.ErrorIs(t, err, errAPIResponse, "GetWithdrawalsHistory should return the error reading the names it gives the withdrawals' assets")
	})
	t.Run("withdrawals that cannot be read", func(t *testing.T) {
		t.Parallel()
		ex := newAccountTestExchange(t, "/0/private/WithdrawStatus", `{"error":["EGeneral:Permission denied"]}`)
		_, err := ex.GetWithdrawalsHistory(t.Context(), currency.XBT, asset.Spot)
		assert.ErrorIs(t, err, errAPIResponse, "GetWithdrawalsHistory should return the withdrawals request's error")
	})

	ex := newTestExchange(t)
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
	result, err := ex.GetWithdrawalsHistory(t.Context(), currency.XBT, asset.Spot)
	require.NoError(t, err, "GetWithdrawalsHistory must not error")
	if !mockTests || ex.HTTPRecording {
		assert.NotNil(t, result, "GetWithdrawalsHistory should return the recent withdrawals")
		return
	}
	exp := []exchange.WithdrawalHistory{
		{
			Status:          "Failure",
			TransferID:      "FTQcuak-V6Za8qrPnhsTx47yYLz8Tg",
			Description:     "Bitcoin",
			Timestamp:       time.Unix(1790270623, 0),
			Currency:        "XBT",
			Amount:          0.5,
			Fee:             0.00015,
			TransferType:    "withdrawal",
			CryptoToAddress: "bc1qa35lsx7r4d2tw0e9ufk63egf0872h3wq6n8yp5",
			CryptoTxID:      "29323ce212ceb2daf81255cbea8a5e1fd2ad7a626471e05e1f82929501e82934",
			CryptoChain:     "Bitcoin",
		},
		{
			Status:          "Pending",
			TransferID:      "FTQcuak-V6Za8qrWnhzTx67yYHz8Tg",
			Description:     "Bitcoin",
			Timestamp:       time.Unix(1790269786, 0),
			Currency:        "XBT",
			Amount:          0.72485,
			Fee:             0.0002,
			TransferType:    "withdrawal",
			CryptoToAddress: "bc1qm32pq4zk7ldx3ewt0j37s2gk8r6dv5e3hq9ka0",
			CryptoTxID:      "29323ce235cee8dae22503caba7a4a5a2ae8ad3a506879a03b1e87992923d804",
			CryptoChain:     "Bitcoin",
		},
	}
	assert.Equal(t, exp, result, "GetWithdrawalsHistory should return every recent withdrawal of the currency")
}

func TestGetDepositAddress(t *testing.T) {
	t.Parallel()
	_, err := e.GetDepositAddress(t.Context(), currency.EMPTYCODE, "", "")
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetDepositAddress must reject an empty currency")

	t.Run("address requests", func(t *testing.T) {
		t.Parallel()
		const (
			methods = `{"error":[],"result":[{"method":"Ether (Hex)","limit":false,"fee":"0.0000000000","gen-address":true,"minimum":"0.0001000000"}]}`
			none    = `{"error":[],"result":[]}`
			denied  = `{"error":["EGeneral:Permission denied"]}`
		)
		listed := map[string]any{"asset": "ETH", "method": "Ether (Hex)"}
		generated := map[string]any{"asset": "ETH", "method": "Ether (Hex)", "new": true}
		for _, tc := range []struct {
			name, chain string
			// methods answers the methods request, and replies the address requests in turn
			methods string
			replies []string
			exp     []map[string]any
			address *deposit.Address
			err     error
		}{
			{name: "no address generated", methods: methods, replies: []string{none, none}, exp: []map[string]any{listed, generated}, err: common.ErrNoResponse},
			{name: "addresses refused", methods: methods, replies: []string{denied}, exp: []map[string]any{listed}, err: request.ErrAuthRequestFailed},
			{name: "new address refused", methods: methods, replies: []string{none, denied}, exp: []map[string]any{listed, generated}, err: request.ErrAuthRequestFailed},
			{name: "methods the API key may not list, chain named", chain: "Ether (Hex)", methods: denied, replies: []string{none, `{"error":[],"result":[{"address":"0xca210f4121dc891c9154026c3ae3d1832a005048","expiretm":"0","tag":"1361101127"}]}`}, exp: []map[string]any{listed, generated}, address: &deposit.Address{Address: "0xca210f4121dc891c9154026c3ae3d1832a005048", Tag: "1361101127", Chain: "Ether (Hex)"}},
			{name: "methods the API key may not list, no chain named", methods: denied, err: errPermissionDenied},
			{name: "methods refused for another reason, chain named", chain: "Ether (Hex)", methods: `{"error":["EAPI:Invalid key"]}`, err: request.ErrAuthRequestFailed},
			{name: "no methods, chain named", chain: "Ether (Hex)", methods: none, err: errNoDepositMethods},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var (
					m        sync.Mutex
					requests []map[string]any
				)
				ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					reply := tc.methods
					if r.URL.Path == "/0/private/DepositAddresses" {
						body, err := io.ReadAll(r.Body)
						assert.NoError(t, err, "ReadAll should not error")
						var params map[string]any
						assert.NoError(t, json.Unmarshal(body, &params), "Unmarshal should not error")
						delete(params, "nonce")
						m.Lock()
						requests = append(requests, params)
						reply = none
						if len(requests) <= len(tc.replies) {
							reply = tc.replies[len(requests)-1]
						}
						m.Unlock()
					}
					_, err := w.Write([]byte(reply))
					assert.NoError(t, err, "Write should not error")
				})
				result, err := ex.GetDepositAddress(t.Context(), currency.ETH, "", tc.chain)
				require.ErrorIs(t, err, tc.err, "GetDepositAddress must return the expected error")
				assert.Equal(t, tc.address, result, "GetDepositAddress should return the address of the chain named")
				m.Lock()
				defer m.Unlock()
				assert.Equal(t, tc.exp, requests, "GetDepositAddress should request a new address only when the method has none")
			})
		}
	})

	t.Run("unanswered request for a new address", func(t *testing.T) {
		t.Parallel()
		// The method lists no address before a new one is asked for
		testUnansweredRequest(t, []string{"/0/private/DepositMethods", "/0/private/DepositAddresses", "/0/private/DepositAddresses"}, func(ctx context.Context, ex *Exchange) error {
			address, err := ex.GetDepositAddress(ctx, currency.ETH, "", "")
			assert.Nil(t, address, "GetDepositAddress should return no address")
			return err
		}, `{"error":[],"result":[{"method":"Ether (Hex)","limit":false,"gen-address":true}]}`, `{"error":[],"result":[]}`)
	})

	t.Run("unanswered request for the methods, chain named", func(t *testing.T) {
		t.Parallel()
		// The client's timeout passes in the bubble's time
		synctest.Test(t, func(t *testing.T) {
			ex := newHTTPTestExchange(t, func(_ http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/0/private/DepositMethods", r.URL.Path, "no address should be requested when Kraken doesn't refuse to list the methods")
				// The server learns that the client has given up only once the body is read
				_, err := io.Copy(io.Discard, r.Body)
				assert.NoError(t, err, "reading the request body should not error")
				<-r.Context().Done()
			})
			_, err := ex.GetDepositAddress(t.Context(), currency.ETH, "", "Ether (Hex)")
			require.ErrorIs(t, err, context.DeadlineExceeded, "GetDepositAddress must return the timeout")
		})
	})

	if !mockTests || e.HTTPRecording {
		// GetDepositAddress generates an address for a method without one, which changes the account
		sharedtestvalues.SkipTestIfCredentialsUnset(t, e, canManipulateRealOrders)
		result, err := e.GetDepositAddress(t.Context(), currency.XBT, "", "")
		require.NoError(t, err, "GetDepositAddress must not error")
		assert.NotEmpty(t, result.Address, "GetDepositAddress should return an address")
		return
	}
	for _, tc := range []struct {
		name  string
		c     currency.Code
		chain string
		exp   *deposit.Address
		err   error
	}{
		{name: "first method", c: currency.XBT, exp: &deposit.Address{Address: "2N9fRkx5JTWXWHmXzZtvhQsufvoYRMq9ExV", Chain: "Bitcoin"}},
		// Chains are deposit methods, named in any case
		{name: "named chain", c: currency.USDT, chain: "tether usd (trc20)", exp: &deposit.Address{Address: "TNVTdTSPRnXkZVAXk1Tq9mW8tT1tqZ8JFr", Chain: "Tether USD (TRC20)"}},
		{name: "tag", c: currency.XRP, exp: &deposit.Address{Address: "rLHzPsX3oXdzU2qP17kHCH2G4csZv1rAJh", Tag: "1361101127", Chain: "Ripple XRP"}},
		// Kraken sends an EOS address's memo apart from its tag
		{name: "memo", c: currency.EOS, exp: &deposit.Address{Address: "krakenkraken", Tag: "4150096490", Chain: "EOS"}},
		// Ether (Hex) has no address yet, so one is generated
		{name: "new address", c: currency.ETH, exp: &deposit.Address{Address: "0xca210f4121dc891c9154026c3ae3d1832a005048", Chain: "Ether (Hex)"}},
		{name: "unknown chain", c: currency.XBT, chain: "Ethereum", err: errDepositMethodUnknown},
		// XBT.M, an opt-in rewards balance, cannot be deposited
		{name: "no methods", c: currency.NewCode("XBT.M"), err: errNoDepositMethods},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetDepositAddress(t.Context(), tc.c, "", tc.chain)
			if tc.err != nil {
				assert.ErrorIs(t, err, tc.err, "GetDepositAddress should return the expected error")
				return
			}
			require.NoError(t, err, "GetDepositAddress must not error")
			assert.Equal(t, tc.exp, result, "GetDepositAddress should return the method's first address")
		})
	}
}

// testUnansweredRequest checks that a call whose request gets no reply before the client gives up sends it once and
// returns the timeout, which leaves open whether Kraken acted on it, rather than report it refused. The call must send
// its requests to paths, in order: the last is the unanswered one, and those before it get the replies given
func testUnansweredRequest(t *testing.T, paths []string, call func(context.Context, *Exchange) error, replies ...string) {
	t.Helper()
	// The client's timeout passes in the bubble's time
	synctest.Test(t, func(t *testing.T) {
		var (
			m         sync.Mutex
			requested []string
		)
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			// The server learns that the client has given up only once the body is read
			_, err := io.Copy(io.Discard, r.Body)
			assert.NoError(t, err, "reading the request body should not error")
			m.Lock()
			requested = append(requested, r.URL.Path)
			n := len(requested)
			m.Unlock()
			if n <= len(replies) {
				_, _ = w.Write([]byte(replies[n-1]))
				return
			}
			<-r.Context().Done()
		})
		err := call(t.Context(), ex)
		assert.ErrorIs(t, err, context.DeadlineExceeded, "an unanswered request should return the timeout")
		assert.NotErrorIs(t, err, order.ErrPlaceFailed, "an unanswered request should not return a failed placement")
		assert.NotErrorIs(t, err, errAPIResponse, "an unanswered request should not return a refusal")
		m.Lock()
		defer m.Unlock()
		assert.Equal(t, paths, requested, "the requests should go to their endpoints in turn, the unanswered one once")
	})
}

// accountTestWithdrawal tests a withdrawal method of a request: its validation, the parameters it sends, which must be
// exp as JSON without the nonce, and the reference ID it returns
func accountTestWithdrawal(t *testing.T, name string, withdrawFunds func(*Exchange, context.Context, *withdraw.Request) (*withdraw.ExchangeResponse, error), req *withdraw.Request, exp, referenceID string) {
	t.Helper()
	_, err := withdrawFunds(e, t.Context(), nil)
	require.ErrorIsf(t, err, withdraw.ErrRequestCannotBeNil, "%s must reject a nil request", name)
	withoutKey := *req
	withoutKey.TradePassword = ""
	_, err = withdrawFunds(e, t.Context(), &withoutKey)
	require.ErrorIsf(t, err, errWithdrawalKeyRequired, "%s must reject a request without a withdrawal key name", name)

	// The recorded responses cannot check the withdrawal key, which the mock server only requires to be present
	t.Run("request", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/0/private/Withdraw", r.URL.Path, "the withdrawal should be sent to Withdraw Funds")
			body, err := io.ReadAll(r.Body)
			assert.NoError(t, err, "ReadAll should not error")
			assert.JSONEqf(t, exp, string(jsonparser.Delete(body, "nonce")), "%s should send the request's trade password as the withdrawal key name", name)
			_, err = w.Write([]byte(`{"error":[],"result":{"refid":"` + referenceID + `"}}`))
			assert.NoError(t, err, "Write should not error")
		})
		result, err := withdrawFunds(ex, t.Context(), req)
		require.NoErrorf(t, err, "%s must not error", name)
		assert.Equalf(t, &withdraw.ExchangeResponse{ID: referenceID}, result, "%s should return the reference ID", name)
	})

	t.Run("unanswered request", func(t *testing.T) {
		t.Parallel()
		testUnansweredRequest(t, []string{"/0/private/Withdraw"}, func(ctx context.Context, ex *Exchange) error {
			resp, err := withdrawFunds(ex, ctx, req)
			assert.Nilf(t, resp, "%s should return no withdrawal", name)
			return err
		})
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	result, err := withdrawFunds(e, t.Context(), req)
	require.NoErrorf(t, err, "%s must not error", name)
	if mockTests && !e.HTTPRecording {
		assert.Equalf(t, &withdraw.ExchangeResponse{ID: referenceID}, result, "%s should return the recorded reference ID", name)
		return
	}
	assert.NotEmptyf(t, result.ID, "%s should return a reference ID", name)
}

// accountTestBankAccount returns a bank account a fiat withdrawal of c validates against
func accountTestBankAccount(c currency.Code) banking.Account {
	return banking.Account{
		Enabled:             true,
		BankName:            "Commerzbank",
		AccountName:         "GoCryptoTrader Test",
		AccountNumber:       "0532013000",
		IBAN:                "DE89370400440532013000",
		SWIFTCode:           "COBADEFFXXX",
		SupportedCurrencies: c.String(),
		SupportedExchanges:  "Kraken",
	}
}

func TestWithdrawCryptocurrencyFunds(t *testing.T) {
	t.Parallel()
	accountTestWithdrawal(t, "WithdrawCryptocurrencyFunds", (*Exchange).WithdrawCryptocurrencyFunds, &withdraw.Request{
		Exchange:      "Kraken",
		Currency:      currency.XBT,
		Amount:        0.725,
		Type:          withdraw.Crypto,
		TradePassword: "btc-wallet-1",
		Crypto:        withdraw.CryptoRequest{Address: "bc1qxdsh4sdd29h6ldehz0se5c61asq8cgwyjf2y3z"},
	}, `{"asset":"XBT","key":"btc-wallet-1","address":"bc1qxdsh4sdd29h6ldehz0se5c61asq8cgwyjf2y3z","amount":"0.725"}`, "FTQcuak-V6Za8qrWnhzTx67yYHz8Tg")
}

func TestWithdrawFiatFunds(t *testing.T) {
	t.Parallel()
	accountTestWithdrawal(t, "WithdrawFiatFunds", (*Exchange).WithdrawFiatFunds, &withdraw.Request{
		Exchange:      "Kraken",
		Currency:      currency.EUR,
		Amount:        1500,
		Type:          withdraw.Fiat,
		TradePassword: "sepa-personal",
		Fiat:          withdraw.FiatRequest{Bank: accountTestBankAccount(currency.EUR)},
	}, `{"asset":"EUR","key":"sepa-personal","amount":"1500"}`, "AGBXF2K-QH7RNT-M3VCZP")
}

func TestWithdrawFiatFundsToInternationalBank(t *testing.T) {
	t.Parallel()
	accountTestWithdrawal(t, "WithdrawFiatFundsToInternationalBank", (*Exchange).WithdrawFiatFundsToInternationalBank, &withdraw.Request{
		Exchange:      "Kraken",
		Currency:      currency.USD,
		Amount:        2500,
		Type:          withdraw.Fiat,
		TradePassword: "swift-business",
		Fiat:          withdraw.FiatRequest{Bank: accountTestBankAccount(currency.USD)},
	}, `{"asset":"USD","key":"swift-business","amount":"2500"}`, "AGCMW4Q-PL2XVB-K8TNRD")
}

func TestGetFeeByType(t *testing.T) {
	t.Parallel()
	_, err := e.GetFeeByType(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFeeByType must reject a nil fee builder")

	t.Run("without credentials", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		ex.SetCredentials(&accounts.Credentials{})
		builder := &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: spotTestPair, PurchasePrice: 85000, Amount: 0.5}
		result, err := ex.GetFeeByType(t.Context(), builder)
		require.NoError(t, err, "GetFeeByType must not error without credentials")
		// Kraken Pro's lowest volume tier charges takers 0.4 percent, the most a spot trade is charged
		assert.Equal(t, 170.0, result, "GetFeeByType should estimate the trade fee without credentials")
		assert.Equal(t, exchange.OfflineTradeFee, builder.FeeType, "GetFeeByType should mark the trade fee as estimated offline")
	})

	t.Run("trade fee missing", func(t *testing.T) {
		t.Parallel()
		ex := newAccountTestExchange(t, "/0/private/TradeVolume", `{"error":[],"result":{"asset_class":"currency","currency":"ZUSD","volume":"200709587.4223",`+
			`"inputs":{"domain_assets_on_platform":"35000000.0000","domain_futures_volume_30d":"1500000.0000","domain_spot_volume_30d":"200709587.4223"}}}`)
		_, err := ex.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: spotTestPair, PurchasePrice: 85000, Amount: 0.5})
		assert.ErrorIs(t, err, errTradeFeeMissing, "GetFeeByType should report a reply without the pair's fee")
	})

	for _, tc := range []struct {
		name    string
		builder *exchange.FeeBuilder
		exp     float64
		err     error
	}{
		{name: "offline trade fee", builder: &exchange.FeeBuilder{FeeType: exchange.OfflineTradeFee, Pair: spotTestPair, PurchasePrice: 85000, Amount: 0.5}, exp: 170},
		// XBT/USD's taker fee is 0.1 percent and its maker fee 0.02 percent
		{name: "taker trade fee", builder: &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: spotTestPair, PurchasePrice: 85000, Amount: 0.5}, exp: 42.5},
		{name: "maker trade fee", builder: &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: spotTestPair, IsMaker: true, PurchasePrice: 85000, Amount: 0.5}, exp: 8.5},
		// EUR/USD is not on a maker/taker schedule, so makers pay its 0.2 percent fee too
		{
			name:    "maker trade fee without a maker schedule",
			builder: &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: currency.NewPair(currency.EUR, currency.USD), IsMaker: true, PurchasePrice: 1.1725, Amount: 1000},
			exp:     2.345,
		},
		{name: "trade fee of an empty pair", builder: &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, PurchasePrice: 85000, Amount: 0.5}, err: currency.ErrCurrencyPairEmpty},
		// PAX Gold charges Kraken's flat 0.005 and Paxos's 0.02 percent of the amount
		{name: "cryptocurrency withdrawal fee", builder: &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyWithdrawalFee, Pair: currency.NewPair(currency.PAXG, currency.USD), Amount: 10}, exp: 0.007},
		// SEPA (Bank Frick), EUR's first withdrawal method, charges a flat 1 EUR
		{name: "international bank withdrawal fee", builder: &exchange.FeeBuilder{FeeType: exchange.InternationalBankWithdrawalFee, FiatCurrency: currency.EUR, Amount: 1500}, exp: 1},
		// Bitcoin, XBT's first deposit method, charges a flat 0.00001
		{name: "cryptocurrency deposit fee", builder: &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyDepositFee, Pair: spotTestPair, Amount: 0.5}, exp: 0.00001},
		// A debit card, EUR's first deposit method, charges 0.25 EUR and 3.75 percent of the amount
		{name: "international bank deposit fee", builder: &exchange.FeeBuilder{FeeType: exchange.InternationalBankDepositFee, FiatCurrency: currency.EUR, Amount: 250}, exp: 9.625},
		{name: "unsupported fee type", builder: &exchange.FeeBuilder{FeeType: exchange.BankFee}, err: common.ErrFunctionNotSupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			requested := tc.builder.FeeType != exchange.OfflineTradeFee && tc.builder.FeeType != exchange.BankFee
			if requested {
				sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
			}
			result, err := e.GetFeeByType(t.Context(), tc.builder)
			if tc.err != nil {
				assert.ErrorIs(t, err, tc.err, "GetFeeByType should return the expected error")
				return
			}
			require.NoError(t, err, "GetFeeByType must not error")
			if (mockTests && !e.HTTPRecording) || !requested {
				assert.Equal(t, tc.exp, result, "GetFeeByType should return the fee")
				return
			}
			assert.GreaterOrEqual(t, result, 0.0, "GetFeeByType should return a fee")
		})
	}
}

func TestWithdrawalFee(t *testing.T) {
	t.Parallel()
	t.Run("empty currency", func(t *testing.T) {
		t.Parallel()
		_, err := e.withdrawalFee(t.Context(), currency.EMPTYCODE, 1)
		assert.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "withdrawalFee should reject an empty currency")
	})
	t.Run("methods request refused", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/0/private/WithdrawMethods", r.URL.Path, "withdrawalFee should request the withdrawal methods")
			_, err := w.Write([]byte(`{"error":["EGeneral:Permission denied"]}`))
			assert.NoError(t, err, "Write should not error")
		})
		_, err := ex.withdrawalFee(t.Context(), currency.XBT, 1)
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "withdrawalFee should return the withdrawal methods request's error")
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	if !mockTests {
		result, err := e.withdrawalFee(t.Context(), currency.XBT, 0.725)
		require.NoError(t, err, "withdrawalFee must not error")
		assert.GreaterOrEqual(t, result, 0.0, "withdrawalFee should return a fee")
		return
	}
	for _, tc := range []struct {
		c      currency.Code
		amount float64
		exp    float64
		err    error
	}{
		// Bitcoin, XBT's first method, charges a flat fee, while its second, Lightning, would charge a percentage
		{c: currency.XBT, amount: 0.725, exp: 0.000015},
		// PAX Gold charges Kraken's flat 0.005 and Paxos's 0.02 percent of the amount
		{c: currency.PAXG, amount: 10, exp: 0.007},
		// XBT.M, an opt-in rewards balance, cannot be withdrawn
		{c: currency.NewCode("XBT.M"), amount: 1, err: errNoWithdrawalMethods},
	} {
		t.Run(tc.c.String(), func(t *testing.T) {
			t.Parallel()
			result, err := e.withdrawalFee(t.Context(), tc.c, tc.amount)
			if e.HTTPRecording {
				if err != nil {
					assert.ErrorIs(t, err, errNoWithdrawalMethods, "withdrawalFee should return a fee or no withdrawal methods")
				}
				return
			}
			if tc.err != nil {
				assert.ErrorIs(t, err, tc.err, "withdrawalFee should return the expected error")
				return
			}
			require.NoError(t, err, "withdrawalFee must not error")
			assert.Equal(t, tc.exp, result, "withdrawalFee should return the first method's fee")
		})
	}
}

func TestDepositFee(t *testing.T) {
	t.Parallel()
	_, err := e.depositFee(t.Context(), currency.EMPTYCODE, 1)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "depositFee must reject an empty currency")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	if !mockTests {
		result, err := e.depositFee(t.Context(), currency.XBT, 0.5)
		require.NoError(t, err, "depositFee must not error")
		assert.GreaterOrEqual(t, result, 0.0, "depositFee should return a fee")
		return
	}
	for _, tc := range []struct {
		c      currency.Code
		amount float64
		exp    float64
		err    error
	}{
		// Bitcoin, XBT's first method, charges a flat fee, while its second, Lightning, charges a percentage
		{c: currency.XBT, amount: 0.5, exp: 0.00001},
		// A debit card, EUR's first method, charges 0.25 EUR and 3.75 percent of the amount
		{c: currency.EUR, amount: 250, exp: 9.625},
		// XBT.M, an opt-in rewards balance, cannot be deposited
		{c: currency.NewCode("XBT.M"), amount: 1, err: errNoDepositMethods},
	} {
		t.Run(tc.c.String(), func(t *testing.T) {
			t.Parallel()
			result, err := e.depositFee(t.Context(), tc.c, tc.amount)
			if e.HTTPRecording {
				if err != nil {
					assert.ErrorIs(t, err, errNoDepositMethods, "depositFee should return a fee or no deposit methods")
				}
				return
			}
			if tc.err != nil {
				assert.ErrorIs(t, err, tc.err, "depositFee should return the expected error")
				return
			}
			require.NoError(t, err, "depositFee must not error")
			assert.Equal(t, tc.exp, result, "depositFee should return the first method's fee")
		})
	}
}

func TestGetAvailableTransferChains(t *testing.T) { //nolint:tparallel // the cases share e in order
	t.Parallel()
	_, err := e.GetAvailableTransferChains(t.Context(), currency.EMPTYCODE)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetAvailableTransferChains must reject an empty currency")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	if !mockTests {
		result, err := e.GetAvailableTransferChains(t.Context(), currency.XBT)
		require.NoError(t, err, "GetAvailableTransferChains must not error")
		assert.NotEmpty(t, result, "GetAvailableTransferChains should return XBT's deposit methods")
		return
	}
	// The cases share e in order, so each also checks that a call keeps nothing from the last
	for c, exp := range map[currency.Code][]string{
		currency.XBT:  {"Bitcoin", "Bitcoin Lightning"},
		currency.USDT: {"Tether USD (ERC20)", "Tether USD (TRC20)"},
		// XBT.M, an opt-in rewards balance, cannot be deposited
		currency.NewCode("XBT.M"): {},
	} {
		t.Run(c.String(), func(t *testing.T) {
			result, err := e.GetAvailableTransferChains(t.Context(), c)
			require.NoErrorf(t, err, "GetAvailableTransferChains must not error for %s", c)
			if !e.HTTPRecording {
				assert.Equalf(t, exp, result, "GetAvailableTransferChains should return every deposit method of %s", c)
			}
		})
	}
}

func TestValidateAPICredentials(t *testing.T) {
	t.Parallel()
	err := e.ValidateAPICredentials(t.Context(), asset.Margin)
	require.ErrorIs(t, err, asset.ErrNotSupported, "ValidateAPICredentials must reject an unsupported asset")

	t.Run("rejected key", func(t *testing.T) {
		t.Parallel()
		ex := newAccountTestExchange(t, "/0/private/BalanceEx", `{"error":["EAPI:Invalid key"]}`)
		assert.ErrorIs(t, ex.ValidateAPICredentials(t.Context(), asset.Spot), request.ErrAuthRequestFailed, "ValidateAPICredentials should reject a key Kraken does not know")
	})

	ex := newTestExchange(t)
	// The cases share ex in order, so each also checks that a call keeps nothing from the last
	for _, a := range []asset.Item{asset.Spot, asset.Futures} {
		t.Run(a.String(), func(t *testing.T) {
			sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
			assert.NoErrorf(t, ex.ValidateAPICredentials(t.Context(), a), "ValidateAPICredentials should accept the %s credentials", a)
		})
	}
}

func TestAuthenticateWebsocket(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, reply string
		err         error
	}{
		{name: "rejected key", reply: `{"error":["EAPI:Invalid key"]}`, err: request.ErrAuthRequestFailed},
		{name: "empty token", reply: `{"error":[],"result":{"token":"","expires":900}}`, err: errWebsocketTokenEmpty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newAccountTestExchange(t, "/0/private/GetWebSocketsToken", tc.reply)
			assert.ErrorIs(t, ex.AuthenticateWebsocket(t.Context()), tc.err, "AuthenticateWebsocket should return the error")
		})
	}

	ex := newTestExchange(t)
	if ex.HTTPRecording {
		t.Skip("the recorded replies are checked in mock mode")
	}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
	// Authenticating replaces a token held already, even one not due to be replaced
	ex.wsToken = heldWebsocketToken{token: "earlier-token", renewAt: time.Now().Add(time.Hour)}
	require.NoError(t, ex.AuthenticateWebsocket(t.Context()), "AuthenticateWebsocket must not error")
	if mockTests {
		assert.Equal(t, wsTestToken, ex.wsToken.token, "AuthenticateWebsocket should hold the new token")
		return
	}
	assert.NotEqual(t, "earlier-token", ex.wsToken.token, "AuthenticateWebsocket should hold a new token")
}

var (
	// ordersTestExpiry is 2026-10-10T00:00:00Z, given in another zone to prove expiries are sent in UTC
	ordersTestExpiry = time.Date(2026, 10, 10, 10, 0, 0, 0, time.FixedZone("AEST", 10*60*60))

	// ordersETHUSDPair and ordersXBTGBPPair are spot pairs in the test configuration's format
	ordersETHUSDPair = currency.NewPairWithDelimiter("ETH", "USD", "_")
	ordersXBTGBPPair = currency.NewPairWithDelimiter("XBT", "GBP", "_")
)

// ordersWsRoundTrip is a request the private connection's mock expects, without its req_id, and the replies it sends
type ordersWsRoundTrip struct {
	request string
	replies []string
}

// newOrdersWsTestExchange returns an exchange named after the test whose private connection is served by a mock
// expecting the round trips' requests in turn. Its REST requests are served from the recorded responses in mock tests
// and fail the test in live tests
func newOrdersWsTestExchange(t *testing.T, trips ...ordersWsRoundTrip) *Exchange {
	t.Helper()
	var ex *Exchange
	if mockTests {
		ex = newTestExchange(t)
	} else {
		ex = newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Failf(t, "no REST request should be sent", "%s", r.URL.Path)
			_, _ = w.Write([]byte(`{"error":["EGeneral:Permission denied"]}`))
		})
	}
	useOrdersTestWebsocket(t, ex, trips...)
	return ex
}

// useOrdersTestWebsocket connects an exchange's private connection to a mock expecting the round trips' requests in
// turn, holding the executions subscription on it, and allows authenticated websocket use, so the wrapper routes spot
// orders over it. Any other request fails the test and is refused, and every round trip must be made by the end of the test
func useOrdersTestWebsocket(t *testing.T, ex *Exchange, trips ...ordersWsRoundTrip) {
	t.Helper()
	seedTestAssetNames(ex)
	useTestWebsocketToken(ex)
	var mu sync.Mutex
	remaining := slices.Clone(trips)
	handler := func(tb testing.TB, msg []byte, w *gws.Conn) error {
		tb.Helper()
		reqID, err := jsonparser.GetInt(msg, "req_id")
		if err != nil {
			return err
		}
		mu.Lock()
		var trip ordersWsRoundTrip
		if len(remaining) != 0 {
			trip, remaining = remaining[0], remaining[1:]
		}
		mu.Unlock()
		if !assert.NotEmptyf(tb, trip.request, "no further websocket request should be sent: %s", msg) ||
			!assert.JSONEq(tb, trip.request, string(jsonparser.Delete(slices.Clone(msg), "req_id")), "request should be the expected one") {
			// Refused for each order it names too, as the caller waits for a reply to each, and longer the more it names
			trip.replies = []string{ordersWsRejection("", "EGeneral:Unexpected request")}
			_, _ = jsonparser.ArrayEach(msg, func([]byte, jsonparser.ValueType, int, error) { trip.replies = append(trip.replies, trip.replies[0]) }, "params", "order_id")
		}
		for _, r := range trip.replies {
			reply, err := jsonparser.Set([]byte(r), []byte(strconv.FormatInt(reqID, 10)), "req_id")
			if err != nil {
				return err
			}
			if err := w.WriteMessage(gws.TextMessage, reply); err != nil {
				return err
			}
		}
		return nil
	}
	connectTestWebsocket(t, ex, wsPrivateConnection, handler)
	// Disabling the websocket before it shuts down stops its connection monitor redialling the mock
	t.Cleanup(func() {
		if ex.Websocket.IsEnabled() {
			assert.NoError(t, ex.Websocket.Disable(), "Disable should not error")
		}
	})
	holdTestExecutionsSubscription(t, ex)
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		assert.Empty(t, remaining, "every expected websocket request should be sent")
	})
}

// holdTestExecutionsSubscription adds the executions subscription, for the exchange's account, to the store of its
// connected private connection, as the wrapper places spot orders over the connection only while it holds a subscription
func holdTestExecutionsSubscription(t *testing.T, ex *Exchange) {
	t.Helper()
	conn, err := ex.Websocket.GetConnection(wsPrivateConnection)
	require.NoError(t, err, "GetConnection must not error")
	executions := &subscription.Subscription{Channel: subscription.MyOrdersChannel, QualifiedChannel: wsChannelExecutions, Authenticated: true}
	require.NoError(t, conn.Subscriptions().Add(executions), "Add must not error")
	ex.wsPrivateAccount.Store(ex.GetDefaultCredentials())
}

// ordersWsRequest returns a private request of method carrying params, the request's parameters without its token
func ordersWsRequest(method, params string) string {
	return `{"method":"` + method + `","params":{` + params + `,"token":"` + wsTradingTestToken + `"}}`
}

// ordersWsReply returns a successful reply of method carrying result
func ordersWsReply(method, result string) string {
	return `{"method":"` + method + `","result":` + result + `,"success":true,"time_in":"2026-10-09T08:40:00.112305Z","time_out":"2026-10-09T08:40:00.118210Z"}`
}

// ordersWsRejection returns a reply of method rejecting a request with Kraken's reason
func ordersWsRejection(method, reason string) string {
	return `{"error":"` + reason + `","method":"` + method + `","success":false,"time_in":"2026-10-09T08:40:00.112305Z","time_out":"2026-10-09T08:40:00.118210Z"}`
}

// ordersClearSubmitTimes asserts that the Date and LastUpdated DeriveSubmitResponse sets from the clock fall between
// the submission and now, then clears them so the rest of the response can be compared
func ordersClearSubmitTimes(tb testing.TB, resp *order.SubmitResponse, submitted time.Time) {
	tb.Helper()
	now := time.Now()
	assert.WithinRange(tb, resp.Date, submitted, now, "Date should be when the order was submitted")
	assert.WithinRange(tb, resp.LastUpdated, submitted, now, "LastUpdated should be when the order was submitted")
	resp.Date, resp.LastUpdated = time.Time{}, time.Time{}
}

// newOrdersFailingExchange returns an exchange named after the test whose REST requests Kraken refuses: spot requests
// with a rate limit error and futures requests with apiLimitExceeded
func newOrdersFailingExchange(t *testing.T) *Exchange {
	t.Helper()
	return newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/derivatives/") {
			_, _ = w.Write([]byte(`{"result":"error","error":"apiLimitExceeded","serverTime":"2026-10-09T08:42:00.001Z"}`))
			return
		}
		_, _ = w.Write([]byte(`{"error":["EAPI:Rate limit exceeded"]}`))
	})
}

// ordersStopLossLimitDetail returns the recorded open stop loss limit order OQCLML-BW3P3-BUCMWZ as an exchange named
// exch converts it: partially filled, with its trigger and limit prices taken from its description
func ordersStopLossLimitDetail(exch string) order.Detail {
	openTime := time.UnixMicro(1780582233729133)
	return order.Detail{
		Exchange:             exch,
		AssetType:            asset.Spot,
		OrderID:              "OQCLML-BW3P3-BUCMWZ",
		Pair:                 wsTestPair,
		Side:                 order.Buy,
		Type:                 order.StopLimit,
		Status:               order.PartiallyFilled,
		TimeInForce:          order.GoodTillTime,
		ReduceOnly:           true,
		Price:                30020,
		TriggerPrice:         30010,
		AverageExecutedPrice: 30012.5,
		Amount:               1.25,
		ExecutedAmount:       0.375,
		RemainingAmount:      0.875,
		Cost:                 11254.6875,
		CostAsset:            currency.USD,
		Fee:                  29.26219,
		FeeAsset:             currency.USD,
		Date:                 openTime,
	}
}

// ordersFuturesLimitDetail returns the recorded open futures limit order e7f8a9b0-c1d2-4e3f-8a4b-5c6d7e8f9a0b as an
// exchange named exch converts it
func ordersFuturesLimitDetail(exch string) order.Detail {
	return order.Detail{
		Exchange:        exch,
		AssetType:       asset.Futures,
		OrderID:         "e7f8a9b0-c1d2-4e3f-8a4b-5c6d7e8f9a0b",
		ClientOrderID:   "gct-batch-1",
		Pair:            futuresTestPair,
		Side:            order.Buy,
		Type:            order.Limit,
		Status:          order.PartiallyFilled,
		ReduceOnly:      true,
		Price:           81450,
		Amount:          0.0007,
		ExecutedAmount:  0.0003,
		RemainingAmount: 0.0004,
		Date:            time.Date(2026, 10, 9, 8, 24, 59, 120000000, time.UTC),
		LastUpdated:     time.Date(2026, 10, 9, 8, 26, 14, 982000000, time.UTC),
	}
}

// ordersFuturesUnlistedDetail returns the recorded history's order a0a9cb93-9edd-4493-a0ab-ffc731aedff5, which is on a
// contract the available pairs lack, as an exchange named exch converts it
func ordersFuturesUnlistedDetail(exch string) order.Detail {
	return order.Detail{
		Exchange:        exch,
		AssetType:       asset.Futures,
		OrderID:         "a0a9cb93-9edd-4493-a0ab-ffc731aedff5",
		Pair:            futuresUnlistedPair,
		Side:            order.Buy,
		Type:            order.Limit,
		Status:          order.Open,
		Price:           0.0821,
		Amount:          2500,
		RemainingAmount: 2500,
		Date:            time.UnixMilli(1791504095000),
		LastUpdated:     time.UnixMilli(1791504095000),
	}
}

func TestSubmitOrder(t *testing.T) {
	t.Parallel()
	_, err := e.SubmitOrder(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrSubmissionIsNil, "SubmitOrder must reject a nil submission")
	for _, tc := range []struct {
		name   string
		submit *order.Submit
		err    error
	}{
		{"an unsupported asset", &order.Submit{AssetType: asset.Margin, Type: order.Market, Side: order.Buy, Amount: 1}, asset.ErrNotSupported},
		{"a limit order without a price", &order.Submit{AssetType: asset.Spot, Type: order.Limit, Side: order.Buy, Amount: 1}, order.ErrPriceMustBeSetIfLimitOrder},
		{"a spot OCO order", &order.Submit{AssetType: asset.Spot, Type: order.OCO, Side: order.Sell, Price: 90000, TriggerPrice: 70000, Amount: 1}, order.ErrUnsupportedOrderType},
		{"a spot OCO order that tracks the market", &order.Submit{AssetType: asset.Spot, Type: order.OCO, Side: order.Sell, Price: 90000, TriggerPrice: 70000, Amount: 1, TrackingMode: order.Distance, TrackingValue: 50}, order.ErrUnsupportedOrderType},
		{"a spot good till day order", &order.Submit{AssetType: asset.Spot, Type: order.Limit, Side: order.Buy, Price: 80000, Amount: 1, TimeInForce: order.GoodTillDay}, order.ErrUnsupportedTimeInForce},
		{"a spot good till crossing order", &order.Submit{AssetType: asset.Spot, Type: order.Limit, Side: order.Buy, Price: 80000, Amount: 1, TimeInForce: order.GoodTillCrossing}, order.ErrUnsupportedTimeInForce},
		{"a spot order triggered by the mark price", &order.Submit{AssetType: asset.Spot, Type: order.Stop, Side: order.Sell, TriggerPrice: 75000, Amount: 1, TriggerPriceType: order.MarkPrice}, order.ErrUnknownPriceType},
		{"a spot good till time order without an end time", &order.Submit{AssetType: asset.Spot, Type: order.Limit, Side: order.Buy, Price: 80000, Amount: 1, TimeInForce: order.GoodTillTime}, order.ErrInvalidTimeInForce},
		{"a spot limit order sized in the quote currency", &order.Submit{AssetType: asset.Spot, Type: order.Limit, Side: order.Buy, Price: 80000, QuoteAmount: 100}, order.ErrAmountIsInvalid},
		{"a spot market sell sized in the quote currency", &order.Submit{AssetType: asset.Spot, Type: order.Market, Side: order.Sell, QuoteAmount: 100}, order.ErrAmountMustBeSet},
		{"a futures OCO order", &order.Submit{AssetType: asset.Futures, Type: order.OCO, Side: order.Sell, Price: 90000, TriggerPrice: 70000, Amount: 1}, order.ErrUnsupportedOrderType},
		{"a futures trailing stop without a tracking mode", &order.Submit{AssetType: asset.Futures, Type: order.TrailingStop, Side: order.Sell, Amount: 1, TrackingValue: 1.5}, order.ErrUnknownTrackingMode},
		{"a futures trailing stop without a deviation", &order.Submit{AssetType: asset.Futures, Type: order.TrailingStop, Side: order.Sell, Amount: 1, TrackingMode: order.Percentage}, errFuturesTrailingStopDeviationRequired},
		{"a futures trailing stop deviating more than 50 percent", &order.Submit{AssetType: asset.Futures, Type: order.TrailingStop, Side: order.Sell, Amount: 1, TrackingMode: order.Percentage, TrackingValue: 60}, errFuturesInvalidTrailingStopDeviation},
		{"a futures stop without a trigger price", &order.Submit{AssetType: asset.Futures, Type: order.Stop, Side: order.Sell, Amount: 1}, errFuturesStopPriceRequired},
		{"a futures order triggered by more than one price", &order.Submit{AssetType: asset.Futures, Type: order.Stop, Side: order.Sell, TriggerPrice: 79000, Amount: 1, TriggerPriceType: order.IndexPrice | order.MarkPrice}, order.ErrUnknownPriceType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.submit.Exchange, tc.submit.Pair = e.Name, spotTestPair
			if tc.submit.AssetType == asset.Futures {
				tc.submit.Pair = futuresTestPair
			}
			_, err := e.SubmitOrder(t.Context(), tc.submit)
			assert.ErrorIs(t, err, tc.err, "SubmitOrder should reject the submission")
		})
	}

	t.Run("spot over the private websocket", func(t *testing.T) {
		t.Parallel()
		ex := newOrdersWsTestExchange(t, ordersWsRoundTrip{
			request: ordersWsRequest("add_order", `"order_type":"limit","side":"buy","order_qty":0.5,"limit_price":80000,"symbol":"BTC/USD"`),
			replies: []string{ordersWsReply("add_order", `{"order_id":"O3DEHV-GK5TH-0L91EW"}`)},
		})
		submitted := time.Now()
		resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: spotTestPair, AssetType: asset.Spot, Type: order.Limit, Side: order.Buy, Price: 80000, Amount: 0.5})
		require.NoError(t, err, "SubmitOrder must not error")
		ordersClearSubmitTimes(t, resp, submitted)
		exp := &order.SubmitResponse{
			Exchange:  ex.Name,
			Type:      order.Limit,
			Side:      order.Buy,
			Pair:      spotTestPair,
			AssetType: asset.Spot,
			Price:     80000,
			Amount:    0.5,
			Status:    order.New,
			OrderID:   "O3DEHV-GK5TH-0L91EW",
		}
		assert.Equal(t, exp, resp, "SubmitOrder should place the order over the private websocket")
	})

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		for _, tc := range []struct {
			name   string
			submit *order.Submit
			exp    *order.SubmitResponse
		}{
			{
				name:   "spot over REST",
				submit: &order.Submit{Exchange: e.Name, Pair: spotTestPair, AssetType: asset.Spot, Type: order.Stop, Side: order.Sell, TriggerPrice: 75000, Amount: 0.25},
				exp: &order.SubmitResponse{
					Exchange:     e.Name,
					Type:         order.Stop,
					Side:         order.Sell,
					Pair:         spotTestPair,
					AssetType:    asset.Spot,
					Amount:       0.25,
					TriggerPrice: 75000,
					Status:       order.New,
					OrderID:      "OM3IVF-M83OG-3QQVT8",
				},
			},
			{
				name:   "futures",
				submit: &order.Submit{Exchange: e.Name, Pair: futuresTestPair, AssetType: asset.Futures, Type: order.Stop, Side: order.Sell, TriggerPrice: 79000, Amount: 0.001},
				exp: &order.SubmitResponse{
					Exchange:     e.Name,
					Type:         order.Stop,
					Side:         order.Sell,
					Pair:         futuresTestPair,
					AssetType:    asset.Futures,
					Amount:       0.001,
					TriggerPrice: 79000,
					Status:       order.New,
					OrderID:      "770a8a11-d8a4-4525-b292-8b3d4ee2e308",
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				submitted := time.Now()
				resp, err := e.SubmitOrder(t.Context(), tc.submit)
				require.NoError(t, err, "SubmitOrder must not error")
				if !mockTests || e.HTTPRecording {
					assert.NotEmpty(t, resp.OrderID, "SubmitOrder should return the order ID")
					return
				}
				ordersClearSubmitTimes(t, resp, submitted)
				assert.Equal(t, tc.exp, resp, "SubmitOrder should return the placed order")
			})
		}
	})

	t.Run("futures leverage other than 1 rejected", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(_ http.ResponseWriter, r *http.Request) {
			assert.Failf(t, "no futures order should be placed", "%s", r.URL.Path)
		})
		// The cases share ex in order, so each also checks that a call keeps nothing from the last
		for _, leverage := range []float64{3, 2.5, 1.5, 0.5, -2, math.NaN(), math.Inf(1)} {
			t.Run(strconv.FormatFloat(leverage, 'f', -1, 64), func(t *testing.T) {
				_, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: futuresTestPair, AssetType: asset.Futures, Type: order.Limit, Side: order.Buy, Price: 80000, Amount: 0.001, Leverage: leverage})
				assert.ErrorIsf(t, err, order.ErrSubmitLeverageNotSupported, "SubmitOrder should reject leverage %v, as Kraken's Send order takes none", leverage)
			})
		}
	})

	t.Run("futures order with a leverage of 1 placed", func(t *testing.T) {
		t.Parallel()
		ex := newOrdersRequestCheckExchange(t, "/derivatives/api/v3/sendorder", "limitPrice=80000&orderType=lmt&side=buy&size=0.001&symbol=PF_XBTUSD",
			`{"result":"success","sendStatus":{"order_id":"o-1","orderEvents":[],"receivedTime":"2026-10-09T08:33:01.104Z","status":"placed"},"serverTime":"2026-10-09T08:33:01.107Z"}`)
		resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: futuresTestPair, AssetType: asset.Futures, Type: order.Limit, Side: order.Buy, Price: 80000, Amount: 0.001, Leverage: 1})
		require.NoError(t, err, "SubmitOrder must place an order asking for a leverage of 1, as other exchanges do")
		assert.Equal(t, "o-1", resp.OrderID, "SubmitOrder should return the placed order's ID")
	})

	t.Run("triggered limit orders' limit price", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(_ http.ResponseWriter, r *http.Request) {
			assert.Failf(t, "no order should be placed", "%s", r.URL.Path)
		})
		wsEx := newHTTPTestExchange(t, func(_ http.ResponseWriter, r *http.Request) {
			assert.Failf(t, "no order should be placed", "%s", r.URL.Path)
		})
		// Without round trips the mock fails the test on any websocket request
		useOrdersTestWebsocket(t, wsEx)
		// The cases share ex and wsEx in order, so each also checks that a call keeps nothing from the last
		for _, tc := range []struct {
			name      string
			orderType order.Type
			side      order.Side
			price     float64
			tif       order.TimeInForce
			trigger   order.PriceType
			leverage  float64
			assets    []asset.Item
		}{
			{name: "stop limit", orderType: order.StopLimit, side: order.Sell},
			{name: "take profit limit", orderType: order.TakeProfit | order.Limit, side: order.Buy},
			{name: "stop limit", orderType: order.StopLimit, side: order.Buy, price: -1},
			{name: "take profit limit", orderType: order.TakeProfit | order.Limit, side: order.Sell, price: -1},
			{name: "good till cancelled stop limit", orderType: order.StopLimit, side: order.Sell, tif: order.GoodTillCancel},
			{name: "index price stop limit", orderType: order.StopLimit, side: order.Buy, trigger: order.IndexPrice},
			{name: "leveraged stop limit", orderType: order.StopLimit, side: order.Sell, leverage: 1},
			{name: "mark price stop limit", orderType: order.StopLimit, side: order.Buy, trigger: order.MarkPrice, assets: []asset.Item{asset.Futures}},
		} {
			t.Run(tc.side.String()+" "+tc.name+" with a limit price of "+strconv.FormatFloat(tc.price, 'f', -1, 64), func(t *testing.T) {
				assets := tc.assets
				if assets == nil {
					assets = []asset.Item{asset.Spot, asset.Futures}
				}
				for _, a := range assets {
					t.Run(a.String(), func(t *testing.T) {
						s := order.Submit{Exchange: ex.Name, Pair: spotTestPair, AssetType: a, Type: tc.orderType, Side: tc.side, Amount: 0.5, TriggerPrice: 70000, TriggerPriceType: tc.trigger, Price: tc.price, TimeInForce: tc.tif, Leverage: tc.leverage}
						if a == asset.Futures {
							s.Pair = futuresTestPair
						}
						_, err := ex.SubmitOrder(t.Context(), &s)
						assert.ErrorIsf(t, err, order.ErrPriceMustBeSetIfLimitOrder, "SubmitOrder should refuse a %s %s %s order with a limit price of %v", a, tc.side, tc.name, tc.price)
						if a == asset.Spot {
							s.Exchange = wsEx.Name
							_, err = wsEx.SubmitOrder(t.Context(), &s)
							assert.ErrorIsf(t, err, order.ErrPriceMustBeSetIfLimitOrder, "SubmitOrder should refuse a spot %s %s order with a limit price of %v over the private websocket", tc.side, tc.name, tc.price)
						}
					})
				}
			})
		}

		futuresPlaced := newOrdersRequestCheckExchange(t, "/derivatives/api/v3/sendorder",
			url.Values{"limitPrice": {"0.5"}, "orderType": {"stp"}, "side": {"sell"}, "size": {"0.5"}, "stopPrice": {"0.6"}, "symbol": {"PF_XBTUSD"}, "triggerSignal": {"last"}}.Encode(),
			`{"result":"success","sendStatus":{"order_id":"f-stop-limit","status":"placed","receivedTime":"2026-10-09T08:33:01.104Z","orderEvents":[]},"serverTime":"2026-10-09T08:33:01.107Z"}`)
		resp, err := futuresPlaced.SubmitOrder(t.Context(), &order.Submit{Exchange: futuresPlaced.Name, Pair: futuresTestPair, AssetType: asset.Futures, Type: order.StopLimit, Side: order.Sell, Amount: 0.5, TriggerPrice: 0.6, Price: 0.5})
		require.NoError(t, err, "SubmitOrder must place a futures stop limit order with a limit price below 1")
		assert.Equal(t, "f-stop-limit", resp.OrderID, "SubmitOrder should return the futures stop limit order's ID")

		spotPlaced := newOrdersRequestCheckExchange(t, "/0/private/AddOrder", `{"ordertype":"take-profit-limit","pair":"XBTUSD","price":"0.6","price2":"0.5","trigger":"last","type":"buy","volume":"0.5"}`,
			`{"error":[],"result":{"descr":{"order":"buy 0.50000000 XBTUSD @ take profit 0.6 -> limit 0.5"},"txid":["OTPL5-UOSK2-KOFH7X"]}}`)
		resp, err = spotPlaced.SubmitOrder(t.Context(), &order.Submit{Exchange: spotPlaced.Name, Pair: spotTestPair, AssetType: asset.Spot, Type: order.TakeProfit | order.Limit, Side: order.Buy, Amount: 0.5, TriggerPrice: 0.6, Price: 0.5})
		require.NoError(t, err, "SubmitOrder must place a spot take profit limit order with a limit price below 1")
		assert.Equal(t, "OTPL5-UOSK2-KOFH7X", resp.OrderID, "SubmitOrder should return the spot take profit limit order's ID")
	})

	t.Run("unsupported fields", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(_ http.ResponseWriter, r *http.Request) {
			assert.Failf(t, "no order should be placed", "%s", r.URL.Path)
		})
		wsEx := newHTTPTestExchange(t, func(_ http.ResponseWriter, r *http.Request) {
			assert.Failf(t, "no order should be placed", "%s", r.URL.Path)
		})
		// Without round trips the mock fails the test on any websocket request
		useOrdersTestWebsocket(t, wsEx)
		type refusal struct {
			name   string
			submit order.Submit
			assets []asset.Item
			// only names the one order type below that refuses the field, unless each does
			only order.Type
			err  error
		}
		refuses := func(t *testing.T, tc refusal) {
			t.Helper()
			// The refusals share ex and wsEx in order, so each also checks that a call keeps nothing from the last
			t.Run(tc.name, func(t *testing.T) {
				for _, a := range tc.assets {
					t.Run(a.String(), func(t *testing.T) {
						for _, kind := range []struct {
							orderType  order.Type
							side       order.Side
							reduceOnly bool
						}{
							{orderType: order.Limit, side: order.Buy},
							{orderType: order.Market, side: order.Sell},
							{orderType: order.Stop, side: order.Buy},
							{orderType: order.StopLimit, side: order.Sell, reduceOnly: true},
						} {
							if tc.only != order.UnknownType && tc.only != kind.orderType {
								continue
							}
							t.Run(kind.side.String()+" "+kind.orderType.String(), func(t *testing.T) {
								s := tc.submit
								s.Exchange, s.AssetType, s.Type, s.Side, s.ReduceOnly, s.Amount, s.Pair = ex.Name, a, kind.orderType, kind.side, kind.reduceOnly, 0.5, spotTestPair
								if a == asset.Futures {
									s.Pair = futuresTestPair
								}
								if kind.orderType.Is(order.Limit) {
									s.Price = 80000
								}
								if kind.orderType.Is(order.Stop) {
									s.TriggerPrice = 90000
								}
								_, err := ex.SubmitOrder(t.Context(), &s)
								assert.ErrorIsf(t, err, tc.err, "SubmitOrder should refuse %s for a %s %s %s order rather than place it without", tc.name, a, kind.side, kind.orderType)
								// A spot order with leverage goes over REST whether the private websocket is connected or not
								if a == asset.Spot && s.Leverage == 0 {
									s.Exchange = wsEx.Name
									_, err = wsEx.SubmitOrder(t.Context(), &s)
									assert.ErrorIsf(t, err, tc.err, "SubmitOrder should refuse %s for a spot %s %s order over the private websocket rather than place it without", tc.name, kind.side, kind.orderType)
								}
							})
						}
					})
				}
			})
		}
		both := []asset.Item{asset.Spot, asset.Futures}
		for _, tc := range []refusal{
			{name: "isolated margin", submit: order.Submit{MarginType: margin.Isolated}, assets: both, err: margin.ErrMarginTypeUnsupported},
			{name: "cross margin", submit: order.Submit{MarginType: margin.Multi}, assets: both, err: margin.ErrMarginTypeUnsupported},
			{name: "spot isolated margin", submit: order.Submit{MarginType: margin.SpotIsolated}, assets: both, err: margin.ErrMarginTypeUnsupported},
			{name: "an unknown margin type", submit: order.Submit{MarginType: margin.Unknown}, assets: both, err: margin.ErrMarginTypeUnsupported},
			{name: "isolated margin with leverage", submit: order.Submit{MarginType: margin.Isolated, Leverage: 2}, assets: both, err: margin.ErrMarginTypeUnsupported},
			{name: "cash with leverage", submit: order.Submit{MarginType: margin.NoMargin, Leverage: 2}, assets: []asset.Item{asset.Spot}, err: margin.ErrMarginTypeUnsupported},
			{name: "cash with leverage of 1", submit: order.Submit{MarginType: margin.NoMargin, Leverage: 1}, assets: []asset.Item{asset.Spot}, err: margin.ErrMarginTypeUnsupported},
			{name: "cash", submit: order.Submit{MarginType: margin.NoMargin}, assets: []asset.Item{asset.Futures}, err: margin.ErrMarginTypeUnsupported},
			{name: "isolated margin on a good till cancelled order triggered by the index price", submit: order.Submit{MarginType: margin.Isolated, TimeInForce: order.GoodTillCancel, TriggerPriceType: order.IndexPrice}, assets: both, err: margin.ErrMarginTypeUnsupported},
			{name: "a risk management mode", submit: order.Submit{RiskManagementModes: order.RiskManagementModes{Mode: "full"}}, assets: both, err: errRiskManagementUnsupported},
			{name: "a risk management mode with leverage", submit: order.Submit{RiskManagementModes: order.RiskManagementModes{Mode: "full"}, Leverage: 2}, assets: both, err: errRiskManagementUnsupported},
			{name: "a risk management mode on a good till cancelled order triggered by the index price", submit: order.Submit{RiskManagementModes: order.RiskManagementModes{Mode: "full"}, TimeInForce: order.GoodTillCancel, TriggerPriceType: order.IndexPrice}, assets: both, err: errRiskManagementUnsupported},
			{name: "a slippage tolerance", submit: order.Submit{SlippageTolerance: 0.0001}, assets: both, err: errSlippageUnsupported},
			{name: "a slippage tolerance with leverage", submit: order.Submit{SlippageTolerance: 0.0001, Leverage: 2}, assets: both, err: errSlippageUnsupported},
			{name: "a slippage tolerance on a good till cancelled order triggered by the index price", submit: order.Submit{SlippageTolerance: 0.0001, TimeInForce: order.GoodTillCancel, TriggerPriceType: order.IndexPrice}, assets: both, err: errSlippageUnsupported},
			{name: "a negative slippage tolerance", submit: order.Submit{SlippageTolerance: -0.0001}, assets: both, err: errSlippageUnsupported},
			{name: "the smallest slippage tolerance", submit: order.Submit{SlippageTolerance: math.SmallestNonzeroFloat64}, assets: both, err: errSlippageUnsupported},
			{name: "a trigger price on a limit order", submit: order.Submit{TriggerPrice: 77}, assets: both, only: order.Limit, err: errTriggerPriceUnsupported},
			{name: "a tracking value", submit: order.Submit{TrackingValue: 1.5}, assets: both, err: errTrackingUnsupported},
			{name: "a limit price that tracks the market", submit: order.Submit{LimitTrackingMode: order.Distance, LimitTrackingValue: 50}, assets: both, err: errTrackingUnsupported},
			{name: "an end time on an order that rests", submit: order.Submit{EndTime: ordersTestExpiry}, assets: both, only: order.Stop, err: order.ErrUnsupportedTimeInForce},
			{name: "a rising trigger on a sell stop", submit: order.Submit{StopDirection: order.StopUp}, assets: both, only: order.StopLimit, err: errStopDirectionUnsupported},
			{name: "automatic borrowing", submit: order.Submit{AutoBorrow: true}, assets: both, err: errAutoBorrowUnsupported},
			{name: "automatic repayment with leverage", submit: order.Submit{AutoRepay: true, Leverage: 2}, assets: []asset.Item{asset.Spot}, err: errAutoBorrowUnsupported},
			// Spot triggers take no mark price, so these are futures orders alone
			{name: "isolated margin on an order triggered by the mark price", submit: order.Submit{MarginType: margin.Isolated, TriggerPriceType: order.MarkPrice}, assets: []asset.Item{asset.Futures}, err: margin.ErrMarginTypeUnsupported},
			{name: "a risk management mode on an order triggered by the mark price", submit: order.Submit{RiskManagementModes: order.RiskManagementModes{Mode: "full"}, TriggerPriceType: order.MarkPrice}, assets: []asset.Item{asset.Futures}, err: errRiskManagementUnsupported},
			{name: "a slippage tolerance on an order triggered by the mark price", submit: order.Submit{SlippageTolerance: 0.0001, TriggerPriceType: order.MarkPrice}, assets: []asset.Item{asset.Futures}, err: errSlippageUnsupported},
		} {
			refuses(t, tc)
		}
		// Each field of a take profit, stop loss or stop entry asks for one, set alone
		for _, kind := range []struct {
			name string
			of   func(*order.RiskManagementModes) *order.RiskManagement
		}{
			{name: "take profit", of: func(m *order.RiskManagementModes) *order.RiskManagement { return &m.TakeProfit }},
			{name: "stop loss", of: func(m *order.RiskManagementModes) *order.RiskManagement { return &m.StopLoss }},
			{name: "stop entry", of: func(m *order.RiskManagementModes) *order.RiskManagement { return &m.StopEntry }},
		} {
			for _, field := range []struct {
				name string
				set  func(*order.RiskManagement)
			}{
				{name: "enabled flag", set: func(r *order.RiskManagement) { r.Enabled = true }},
				{name: "trigger price type", set: func(r *order.RiskManagement) { r.TriggerPriceType = order.MarkPrice }},
				{name: "price", set: func(r *order.RiskManagement) { r.Price = 70000 }},
				{name: "limit price", set: func(r *order.RiskManagement) { r.LimitPrice = 69000 }},
				{name: "order type", set: func(r *order.RiskManagement) { r.OrderType = order.Market }},
			} {
				var modes order.RiskManagementModes
				field.set(kind.of(&modes))
				refuses(t, refusal{name: "a " + kind.name + "'s " + field.name, submit: order.Submit{RiskManagementModes: modes}, assets: both, err: errRiskManagementUnsupported})
			}
		}

		// A cash spot order without leverage is the order SubmitOrder places, whatever its type, side or size. The cases
		// run in order, so the cash order placed over the private websocket below still follows them
		for _, tc := range []struct {
			submit order.Submit
			body   string
		}{
			{submit: order.Submit{Type: order.Limit, Side: order.Buy, Price: 80000, Amount: 0.5}, body: `{"ordertype":"limit","pair":"XBTUSD","price":"80000","type":"buy","volume":"0.5"}`},
			{submit: order.Submit{Type: order.Market, Side: order.Sell, Amount: 0.5}, body: `{"ordertype":"market","pair":"XBTUSD","type":"sell","volume":"0.5"}`},
			{submit: order.Submit{Type: order.Stop, Side: order.Buy, TriggerPrice: 90000, Amount: 0.5}, body: `{"ordertype":"stop-loss","pair":"XBTUSD","price":"90000","trigger":"last","type":"buy","volume":"0.5"}`},
			{submit: order.Submit{Type: order.Market, Side: order.Buy, QuoteAmount: 100}, body: `{"oflags":"viqc","ordertype":"market","pair":"XBTUSD","type":"buy","volume":"100"}`},
		} {
			t.Run("cash spot "+tc.submit.Side.String()+" "+tc.submit.Type.String(), func(t *testing.T) {
				cash := newOrdersRequestCheckExchange(t, "/0/private/AddOrder", tc.body, `{"error":[],"result":{"descr":{"order":"cash"},"txid":["OCASH5-UOSK2-KOFH7X"]}}`)
				s := tc.submit
				s.Exchange, s.Pair, s.AssetType, s.MarginType = cash.Name, spotTestPair, asset.Spot, margin.NoMargin
				resp, err := cash.SubmitOrder(t.Context(), &s)
				require.NoErrorf(t, err, "SubmitOrder must place a cash spot %s %s order without leverage", s.Side, s.Type)
				assert.Equalf(t, "OCASH5-UOSK2-KOFH7X", resp.OrderID, "SubmitOrder should return the cash spot %s %s order's ID", s.Side, s.Type)
			})
		}
		wsCash := newOrdersWsTestExchange(t, ordersWsRoundTrip{
			request: ordersWsRequest("add_order", `"order_type":"limit","side":"buy","order_qty":0.5,"limit_price":80000,"symbol":"BTC/USD"`),
			replies: []string{ordersWsReply("add_order", `{"order_id":"OCASH6-UOSK2-KOFH7X"}`)},
		})
		resp, err := wsCash.SubmitOrder(t.Context(), &order.Submit{Exchange: wsCash.Name, Pair: spotTestPair, AssetType: asset.Spot, Type: order.Limit, Side: order.Buy, Price: 80000, Amount: 0.5, MarginType: margin.NoMargin})
		require.NoError(t, err, "SubmitOrder must place a cash spot order without leverage over the private websocket")
		assert.Equal(t, "OCASH6-UOSK2-KOFH7X", resp.OrderID, "SubmitOrder should return the cash spot order's ID placed over the private websocket")
	})

	t.Run("market buy sized in the quote currency", func(t *testing.T) {
		t.Parallel()
		ex := newOrdersRequestCheckExchange(t, "/0/private/AddOrder",
			`{"oflags":"viqc","ordertype":"market","pair":"XBTUSD","type":"buy","volume":"100"}`,
			`{"error":[],"result":{"descr":{"order":"buy 100.00000000 XBTUSD @ market"},"txid":["ODV663-X7J9B-IUFH4O"]}}`)
		// Without round trips the mock fails the test on any websocket request
		useOrdersTestWebsocket(t, ex)
		submitted := time.Now()
		resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: spotTestPair, AssetType: asset.Spot, Type: order.Market, Side: order.Buy, QuoteAmount: 100})
		require.NoError(t, err, "SubmitOrder must not error")
		ordersClearSubmitTimes(t, resp, submitted)
		exp := &order.SubmitResponse{
			Exchange:    ex.Name,
			Type:        order.Market,
			Side:        order.Buy,
			Pair:        spotTestPair,
			AssetType:   asset.Spot,
			QuoteAmount: 100,
			Status:      order.Filled,
			OrderID:     "ODV663-X7J9B-IUFH4O",
		}
		assert.Equal(t, exp, resp, "SubmitOrder should place a quote-sized market buy over REST while the private websocket is connected")
	})

	t.Run("leveraged spot order", func(t *testing.T) {
		t.Parallel()
		ex := newOrdersRequestCheckExchange(t, "/0/private/AddOrder",
			`{"leverage":"3","ordertype":"limit","pair":"XBTUSD","price":"80000","type":"buy","volume":"0.5"}`,
			`{"error":[],"result":{"descr":{"order":"buy 0.50000000 XBTUSD @ limit 80000.0 with 3:1 leverage"},"txid":["OLV3TB-ZQ9KD-4XWBRM"]}}`)
		// Without round trips the mock fails the test on any websocket request
		useOrdersTestWebsocket(t, ex)
		submitted := time.Now()
		resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: spotTestPair, AssetType: asset.Spot, Type: order.Limit, Side: order.Buy, Price: 80000, Amount: 0.5, Leverage: 3})
		require.NoError(t, err, "SubmitOrder must not error")
		ordersClearSubmitTimes(t, resp, submitted)
		exp := &order.SubmitResponse{
			Exchange:  ex.Name,
			Type:      order.Limit,
			Side:      order.Buy,
			Pair:      spotTestPair,
			AssetType: asset.Spot,
			Leverage:  3,
			Price:     80000,
			Amount:    0.5,
			Status:    order.New,
			OrderID:   "OLV3TB-ZQ9KD-4XWBRM",
		}
		assert.Equal(t, exp, resp, "SubmitOrder should place a leveraged spot order over REST, which takes its leverage, while the private websocket is connected")
	})

	t.Run("spot order without a base amount", func(t *testing.T) {
		t.Parallel()
		type baseAmountCase struct {
			name      string
			submit    order.Submit
			websocket bool
		}
		cases := []baseAmountCase{
			{name: "leveraged limit buy", submit: order.Submit{Type: order.Limit, Side: order.Buy, Price: 25000, QuoteAmount: 100, Leverage: 2}},
			{name: "leveraged limit sell", submit: order.Submit{Type: order.Limit, Side: order.Sell, Price: 125000, QuoteAmount: 100, Leverage: 2}},
			{name: "leveraged stop limit sell", submit: order.Submit{Type: order.StopLimit, Side: order.Sell, Price: 24000, TriggerPrice: 24500, QuoteAmount: 100, Leverage: 3}},
			{name: "leveraged take profit buy", submit: order.Submit{Type: order.TakeProfit, Side: order.Buy, TriggerPrice: 24500, QuoteAmount: 100, Leverage: 2}},
			{name: "leveraged stop market sell", submit: order.Submit{Type: order.StopMarket, Side: order.Sell, TriggerPrice: 24500, QuoteAmount: 100, Leverage: 2}},
			{name: "leveraged take profit market buy", submit: order.Submit{Type: order.TakeProfitMarket, Side: order.Buy, TriggerPrice: 24500, QuoteAmount: 100, Leverage: 2}},
			{name: "leveraged reduce-only limit sell", submit: order.Submit{Type: order.Limit, Side: order.Sell, Price: 125000, QuoteAmount: 100, Leverage: 2, ReduceOnly: true}},
			{name: "leveraged trailing stop sell", submit: order.Submit{Type: order.TrailingStop, Side: order.Sell, TrackingMode: order.Distance, TrackingValue: 500, QuoteAmount: 100, Leverage: 2}},
			{name: "leveraged limit ask", submit: order.Submit{Type: order.Limit, Side: order.Ask, Price: 125000, QuoteAmount: 100, Leverage: 2}},
			{name: "leveraged limit bid", submit: order.Submit{Type: order.Limit, Side: order.Bid, Price: 25000, QuoteAmount: 100, Leverage: 2}},
			{name: "leveraged stop buy", submit: order.Submit{Type: order.Stop, Side: order.Buy, TriggerPrice: 25500, QuoteAmount: 100, Leverage: 2}},
			{name: "limit buy at 1:1 leverage", submit: order.Submit{Type: order.Limit, Side: order.Buy, Price: 25000, QuoteAmount: 100, Leverage: 1}},
			{name: "leveraged take profit limit sell", submit: order.Submit{Type: order.TakeProfit | order.Limit, Side: order.Sell, Price: 125500, TriggerPrice: 125000, QuoteAmount: 100, Leverage: 2}},
			{name: "limit buy without leverage", submit: order.Submit{Type: order.Limit, Side: order.Buy, Price: 25000, QuoteAmount: 100}},
			{name: "limit buy over the private websocket", submit: order.Submit{Type: order.Limit, Side: order.Buy, Price: 25000, QuoteAmount: 100}, websocket: true},
			{name: "leveraged limit buy while the private websocket is connected", submit: order.Submit{Type: order.Limit, Side: order.Buy, Price: 25000, QuoteAmount: 100, Leverage: 2}, websocket: true},
		}
		// Every leverage Kraken lists for XBT/USD
		for leverage := 2; leverage <= 10; leverage++ {
			cases = append(cases, baseAmountCase{
				name:   "limit buy at " + strconv.Itoa(leverage) + ":1 leverage",
				submit: order.Submit{Type: order.Limit, Side: order.Buy, Price: 25000, QuoteAmount: 100, Leverage: float64(leverage)},
			})
		}
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					assert.Failf(t, "no spot order should be placed", "%s", r.URL.Path)
					_, _ = w.Write([]byte(`{"error":["EGeneral:Invalid arguments"]}`))
				})
				if tc.websocket {
					// Without round trips the mock fails the test on any websocket request
					useOrdersTestWebsocket(t, ex)
				}
				s := tc.submit
				s.Exchange, s.Pair, s.AssetType = ex.Name, spotTestPair, asset.Spot
				resp, err := ex.SubmitOrder(t.Context(), &s)
				assert.ErrorIsf(t, err, order.ErrAmountIsInvalid, "SubmitOrder should refuse a %s without a base amount", tc.name)
				assert.Nilf(t, resp, "SubmitOrder should return no response for a %s without a base amount", tc.name)
			})
		}
	})

	t.Run("spot limit order with a base amount and a quote amount", func(t *testing.T) {
		t.Parallel()
		ex := newOrdersRequestCheckExchange(t, "/0/private/AddOrder",
			`{"leverage":"2","ordertype":"limit","pair":"XBTUSD","price":"25000","type":"buy","volume":"0.5"}`,
			`{"error":[],"result":{"descr":{"order":"buy 0.50000000 XBTUSD @ limit 25000.0 with 2:1 leverage"},"txid":["OLV3TB-ZQ9KD-4XWBRM"]}}`)
		resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: spotTestPair, AssetType: asset.Spot, Type: order.Limit, Side: order.Buy, Price: 25000, Amount: 0.5, QuoteAmount: 100, Leverage: 2})
		require.NoError(t, err, "SubmitOrder must place a limit order given a base amount beside a quote amount")
		assert.Equal(t, "OLV3TB-ZQ9KD-4XWBRM", resp.OrderID, "SubmitOrder should place a limit order sized by its base amount")
	})

	t.Run("spot market buy with a base amount and a quote amount", func(t *testing.T) {
		t.Parallel()
		for _, side := range []order.Side{order.Buy, order.Bid, order.Long} {
			t.Run(side.String(), func(t *testing.T) {
				t.Parallel()
				ex := newOrdersRequestCheckExchange(t, "/0/private/AddOrder",
					`{"oflags":"viqc","ordertype":"market","pair":"XBTUSD","type":"buy","volume":"100"}`,
					`{"error":[],"result":{"descr":{"order":"buy 100.00000000 XBTUSD @ market"},"txid":["O5XWBQ-7MTRC-KD2HZN"]}}`)
				submit := &order.Submit{Exchange: ex.Name, Pair: spotTestPair, AssetType: asset.Spot, Type: order.Market, Side: side, Amount: 0.00125, QuoteAmount: 100}
				resp, err := ex.SubmitOrder(t.Context(), submit)
				require.NoError(t, err, "SubmitOrder must place a market buy given a base amount beside a quote amount")
				assert.Zero(t, resp.Amount, "SubmitOrder should leave out the base amount Kraken is not sent")
				assert.Equal(t, 100.0, resp.QuoteAmount, "SubmitOrder should return the quote amount it placed")
				assert.Equal(t, 0.00125, submit.Amount, "SubmitOrder should leave the caller's order as it was")
			})
		}
	})

	t.Run("spot market bid sized in the quote currency", func(t *testing.T) {
		t.Parallel()
		ex := newOrdersRequestCheckExchange(t, "/0/private/AddOrder",
			`{"oflags":"viqc","ordertype":"market","pair":"XBTUSD","type":"buy","volume":"100"}`,
			`{"error":[],"result":{"descr":{"order":"buy 100.00000000 XBTUSD @ market"},"txid":["ODV663-X7J9B-IUFH4O"]}}`)
		resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: spotTestPair, AssetType: asset.Spot, Type: order.Market, Side: order.Bid, QuoteAmount: 100})
		require.NoError(t, err, "SubmitOrder must place a market bid sized in the quote currency")
		assert.Equal(t, "ODV663-X7J9B-IUFH4O", resp.OrderID, "SubmitOrder should place a market bid sized in the quote currency as a market buy")
	})

	t.Run("spot leverage Kraken does not take", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Failf(t, "no spot order should be placed", "%s", r.URL.Path)
			_, _ = w.Write([]byte(`{"error":["EGeneral:Invalid arguments"]}`))
		})
		// The cases share ex in order, so each also checks that a call keeps nothing from the last
		for _, leverage := range []float64{0.5, 2.5, -2, math.NaN(), math.Inf(1), math.MaxUint32 + 1} {
			t.Run(strconv.FormatFloat(leverage, 'f', -1, 64), func(t *testing.T) {
				_, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: spotTestPair, AssetType: asset.Spot, Type: order.Limit, Side: order.Buy, Price: 80000, Amount: 0.5, Leverage: leverage})
				assert.ErrorIsf(t, err, errInvalidLeverage, "SubmitOrder should reject leverage %v, as Kraken takes a whole number", leverage)
			})
		}
		_, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: spotTestPair, AssetType: asset.Spot, Type: order.Market, Side: order.Buy, QuoteAmount: 100, Leverage: 2})
		assert.ErrorIs(t, err, order.ErrSubmitLeverageNotSupported, "SubmitOrder should reject a leveraged market buy sized in the quote currency, which Kraken does not take")
	})

	t.Run("websocket token", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			// tokenReply is Get Websockets Token's reply to the token request the executions subscription makes at connect
			tokenReply string
			connectErr error
			paths      []string
			requests   []string
			orderID    string
		}{
			{
				name:       "refused",
				tokenReply: `{"error":["EGeneral:Permission denied"]}`,
				connectErr: request.ErrAuthRequestFailed,
				paths:      []string{"/0/private/GetWebSocketsToken", "/0/private/AddOrder"},
				orderID:    "OT83XF-1Y4TH-OTWZWB",
			},
			{
				name:       "granted",
				tokenReply: `{"error":[],"result":{"token":"` + wsTestToken + `","expires":900}}`,
				paths:      []string{"/0/private/GetWebSocketsToken"},
				requests: []string{
					`{"method":"subscribe","params":{"channel":"executions","snap_orders":true,"snap_trades":false,"token":"` + wsTestToken + `"}}`,
					`{"method":"add_order","params":{"order_type":"limit","side":"buy","order_qty":0.5,"limit_price":80000,"symbol":"BTC/USD","token":"` + wsTestToken + `"}}`,
				},
				orderID: "OPS23M-VS41G-DDE5Z2",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var mu sync.Mutex
				var paths, requests []string
				ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					paths = append(paths, r.URL.Path)
					mu.Unlock()
					reply := tc.tokenReply
					if r.URL.Path == "/0/private/AddOrder" {
						assert.JSONEq(t, `{"ordertype":"limit","pair":"XBTUSD","price":"80000","type":"buy","volume":"0.5"}`, tradingRequestBody(t, r), "Add Order should be sent the order")
						reply = `{"error":[],"result":{"descr":{"order":"buy 0.50000000 XBTUSD @ limit 80000.0"},"txid":["OT83XF-1Y4TH-OTWZWB"]}}`
					}
					_, err := w.Write([]byte(reply))
					assert.NoError(t, err, "Write should not error")
				})
				seedTestAssetNames(ex)
				useTestCredentials(ex)
				ex.Features.Subscriptions = subscription.List{{Enabled: true, Channel: subscription.MyOrdersChannel, Authenticated: true}}
				useTestWebsocket(t, ex, newMockWebsocketURL(t, func(_ testing.TB, msg []byte, w *gws.Conn) error {
					reqID, err := jsonparser.GetInt(msg, "req_id")
					if err != nil {
						return err
					}
					method, err := jsonparser.GetString(msg, "method")
					if err != nil {
						return err
					}
					mu.Lock()
					requests = append(requests, string(jsonparser.Delete(slices.Clone(msg), "req_id")))
					mu.Unlock()
					reply := ordersWsReply(method, `{"channel":"executions","maxratecount":125,"snap_orders":true,"snap_trades":false}`)
					if method == "add_order" {
						reply = ordersWsReply(method, `{"order_id":"OPS23M-VS41G-DDE5Z2"}`)
					}
					b, err := jsonparser.Set([]byte(reply), []byte(strconv.FormatInt(reqID, 10)), "req_id")
					if err != nil {
						return err
					}
					return w.WriteMessage(gws.TextMessage, b)
				}), wsPrivateConnection)
				err := ex.Websocket.Connect(t.Context())
				if tc.connectErr != nil {
					require.ErrorIs(t, err, tc.connectErr, "Connect must return the token's refusal")
				} else {
					require.NoError(t, err, "Connect must not error")
				}
				_, err = ex.Websocket.GetConnection(wsPrivateConnection)
				require.NoError(t, err, "the private connection must stay connected")

				submitted := time.Now()
				resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: spotTestPair, AssetType: asset.Spot, Type: order.Limit, Side: order.Buy, Price: 80000, Amount: 0.5})
				require.NoError(t, err, "SubmitOrder must not error")
				ordersClearSubmitTimes(t, resp, submitted)
				exp := &order.SubmitResponse{Exchange: ex.Name, Type: order.Limit, Side: order.Buy, Pair: spotTestPair, AssetType: asset.Spot, Price: 80000, Amount: 0.5, Status: order.New, OrderID: tc.orderID}
				assert.Equal(t, exp, resp, "SubmitOrder should place the order")
				mu.Lock()
				defer mu.Unlock()
				assert.Equal(t, tc.paths, paths, "SubmitOrder should place the order over REST only while the private connection holds no subscription")
				assertRequests(t, tc.requests, requests)
			})
		}
	})

	t.Run("untriggered orders", func(t *testing.T) {
		t.Parallel()
		futuresPlaced := func(orderID, orderType, side string, quantity, limitPrice float64) string {
			order := `{"algoId":null,"cliOrdId":null,"filled":0,"lastUpdateTimestamp":"2026-10-09T08:33:01.104Z","limitPrice":` + strconv.FormatFloat(limitPrice, 'f', -1, 64) +
				`,"orderId":"` + orderID + `","quantity":` + strconv.FormatFloat(quantity, 'f', -1, 64) + `,"reduceOnly":false,"side":"` + side +
				`","symbol":"PF_XBTUSD","timestamp":"2026-10-09T08:33:01.104Z","type":"` + orderType + `"}`
			return `{"result":"success","sendStatus":{"order_id":"` + orderID + `","orderEvents":[{"order":` + order + `,"reducedQuantity":null,"type":"PLACE"}],` +
				`"receivedTime":"2026-10-09T08:33:01.104Z","status":"placed"},"serverTime":"2026-10-09T08:33:01.107Z"}`
		}
		futuresExecuted := func(orderID, clientOrderID, orderType, side string, quantity, limitPrice, price float64, reduceOnly bool) string {
			client := "null"
			if clientOrderID != "" {
				client = `"` + clientOrderID + `"`
			}
			order := `{"algoId":null,"cliOrdId":` + client + `,"filled":0,"lastUpdateTimestamp":"2026-10-09T08:34:12.551Z","limitPrice":` + strconv.FormatFloat(limitPrice, 'f', -1, 64) +
				`,"orderId":"` + orderID + `","quantity":` + strconv.FormatFloat(quantity, 'f', -1, 64) + `,"reduceOnly":` + strconv.FormatBool(reduceOnly) + `,"side":"` + side +
				`","symbol":"PF_XBTUSD","timestamp":"2026-10-09T08:34:12.551Z","type":"` + orderType + `"}`
			return `{"result":"success","sendStatus":{"order_id":"` + orderID + `","orderEvents":[{"amount":` + strconv.FormatFloat(quantity, 'f', -1, 64) +
				`,"executionId":"0c7d1e5a-3f2b-4a96-8e1d-6b4c9a2f7e30","orderPriorEdit":null,"orderPriorExecution":` + order + `,"price":` + strconv.FormatFloat(price, 'f', -1, 64) +
				`,"takerReducedQuantity":null,"type":"EXECUTION"}],"receivedTime":"2026-10-09T08:34:12.551Z","status":"placed"},"serverTime":"2026-10-09T08:34:12.554Z"}`
		}
		spotPlaced := func(txid, descr string) string {
			return `{"error":[],"result":{"descr":{"order":"` + descr + `"},"txid":["` + txid + `"]}}`
		}
		// executed is the trade futuresExecuted reports, its exchange set by each test
		executed := func(orderType order.Type, side order.Side, price, amount float64) []order.TradeHistory {
			return []order.TradeHistory{{
				TID:       "0c7d1e5a-3f2b-4a96-8e1d-6b4c9a2f7e30",
				Price:     price,
				Amount:    amount,
				Type:      orderType,
				Side:      side,
				Timestamp: time.Date(2026, 10, 9, 8, 34, 12, 551000000, time.UTC),
			}}
		}
		for _, tc := range []struct {
			name    string
			submit  *order.Submit
			path    string
			request string
			reply   string
			exp     *order.SubmitResponse
			err     error
		}{
			{
				name:    "spot limit order",
				submit:  &order.Submit{AssetType: asset.Spot, Type: order.Limit, Side: order.Buy, Price: 80000, Amount: 0.5, TimeInForce: order.GoodTillCancel},
				path:    "/0/private/AddOrder",
				request: `{"ordertype":"limit","pair":"XBTUSD","price":"80000","type":"buy","volume":"0.5"}`,
				reply:   spotPlaced("OT83XF-1Y4TH-OTWZWB", "buy 0.50000000 XBTUSD @ limit 80000.0"),
				exp:     &order.SubmitResponse{Type: order.Limit, Side: order.Buy, TimeInForce: order.GoodTillCancel, Price: 80000, Amount: 0.5, Status: order.New, OrderID: "OT83XF-1Y4TH-OTWZWB"},
			},
			{
				name:    "spot post only order with a client order ID",
				submit:  &order.Submit{AssetType: asset.Spot, Type: order.Limit, Side: order.Sell, Price: 90000, Amount: 0.5, TimeInForce: order.PostOnly, ClientOrderID: "gct-post-1"},
				path:    "/0/private/AddOrder",
				request: `{"cl_ord_id":"gct-post-1","oflags":"post","ordertype":"limit","pair":"XBTUSD","price":"90000","type":"sell","volume":"0.5"}`,
				reply:   spotPlaced("OIPJSD-XXGKZ-RTDNG1", "sell 0.50000000 XBTUSD @ limit 90000.0"),
				exp:     &order.SubmitResponse{Type: order.Limit, Side: order.Sell, TimeInForce: order.PostOnly, Price: 90000, Amount: 0.5, ClientOrderID: "gct-post-1", Status: order.New, OrderID: "OIPJSD-XXGKZ-RTDNG1"},
			},
			{
				name:    "spot post only good till cancelled order",
				submit:  &order.Submit{AssetType: asset.Spot, Type: order.Limit, Side: order.Sell, Price: 90000, Amount: 0.5, TimeInForce: order.GoodTillCancel | order.PostOnly},
				path:    "/0/private/AddOrder",
				request: `{"oflags":"post","ordertype":"limit","pair":"XBTUSD","price":"90000","type":"sell","volume":"0.5"}`,
				reply:   spotPlaced("OIPJSD-XXGKZ-RTDNG2", "sell 0.50000000 XBTUSD @ limit 90000.0"),
				exp:     &order.SubmitResponse{Type: order.Limit, Side: order.Sell, TimeInForce: order.GoodTillCancel | order.PostOnly, Price: 90000, Amount: 0.5, Status: order.New, OrderID: "OIPJSD-XXGKZ-RTDNG2"},
			},
			{
				name:    "spot immediate or cancel order",
				submit:  &order.Submit{AssetType: asset.Spot, Type: order.Limit, Side: order.Buy, Price: 81000, Amount: 0.5, TimeInForce: order.ImmediateOrCancel},
				path:    "/0/private/AddOrder",
				request: `{"ordertype":"limit","pair":"XBTUSD","price":"81000","timeinforce":"IOC","type":"buy","volume":"0.5"}`,
				reply:   spotPlaced("O6ILXG-WV335-W1H72M", "buy 0.50000000 XBTUSD @ limit 81000.0"),
				exp:     &order.SubmitResponse{Type: order.Limit, Side: order.Buy, TimeInForce: order.ImmediateOrCancel, Price: 81000, Amount: 0.5, Status: order.New, OrderID: "O6ILXG-WV335-W1H72M"},
			},
			{
				name:    "spot fill or kill order",
				submit:  &order.Submit{AssetType: asset.Spot, Type: order.Limit, Side: order.Buy, Price: 81000, Amount: 0.5, TimeInForce: order.FillOrKill},
				path:    "/0/private/AddOrder",
				request: `{"ordertype":"limit","pair":"XBTUSD","price":"81000","timeinforce":"FOK","type":"buy","volume":"0.5"}`,
				reply:   spotPlaced("O6XQV8-FNDCO-0DF6F7", "buy 0.50000000 XBTUSD @ limit 81000.0"),
				exp:     &order.SubmitResponse{Type: order.Limit, Side: order.Buy, TimeInForce: order.FillOrKill, Price: 81000, Amount: 0.5, Status: order.New, OrderID: "O6XQV8-FNDCO-0DF6F7"},
			},
			{
				name:    "spot good till time order",
				submit:  &order.Submit{AssetType: asset.Spot, Type: order.Limit, Side: order.Sell, Price: 90000, Amount: 0.5, TimeInForce: order.GoodTillTime, EndTime: ordersTestExpiry},
				path:    "/0/private/AddOrder",
				request: `{"expiretm":"1791590400","ordertype":"limit","pair":"XBTUSD","price":"90000","timeinforce":"GTD","type":"sell","volume":"0.5"}`,
				reply:   spotPlaced("OR0CEN-TWHE5-ZJOOFV", "sell 0.50000000 XBTUSD @ limit 90000.0"),
				exp:     &order.SubmitResponse{Type: order.Limit, Side: order.Sell, TimeInForce: order.GoodTillTime, Price: 90000, Amount: 0.5, Status: order.New, OrderID: "OR0CEN-TWHE5-ZJOOFV"},
			},
			{
				name:    "spot market order",
				submit:  &order.Submit{AssetType: asset.Spot, Type: order.Market, Side: order.Sell, Amount: 0.25},
				path:    "/0/private/AddOrder",
				request: `{"ordertype":"market","pair":"XBTUSD","type":"sell","volume":"0.25"}`,
				reply:   spotPlaced("OZD33P-8CG44-9E2SMV", "sell 0.25000000 XBTUSD @ market"),
				exp:     &order.SubmitResponse{Type: order.Market, Side: order.Sell, Amount: 0.25, Status: order.Filled, OrderID: "OZD33P-8CG44-9E2SMV"},
			},
			{
				name:    "spot market buy sized in the quote currency",
				submit:  &order.Submit{AssetType: asset.Spot, Type: order.Market, Side: order.Buy, QuoteAmount: 100},
				path:    "/0/private/AddOrder",
				request: `{"oflags":"viqc","ordertype":"market","pair":"XBTUSD","type":"buy","volume":"100"}`,
				reply:   spotPlaced("OFCPM1-37ISG-FU08H6", "buy 100.00000000 XBTUSD @ market"),
				exp:     &order.SubmitResponse{Type: order.Market, Side: order.Buy, QuoteAmount: 100, Status: order.Filled, OrderID: "OFCPM1-37ISG-FU08H6"},
			},
			{
				// Add Order takes a quote amount for market buys alone
				name:    "spot market sell carrying a quote amount",
				submit:  &order.Submit{AssetType: asset.Spot, Type: order.Market, Side: order.Sell, Amount: 0.25, QuoteAmount: 20000},
				path:    "/0/private/AddOrder",
				request: `{"ordertype":"market","pair":"XBTUSD","type":"sell","volume":"0.25"}`,
				reply:   spotPlaced("OBHC5N-U3V9W-KDTAAS", "sell 0.25000000 XBTUSD @ market"),
				exp:     &order.SubmitResponse{Type: order.Market, Side: order.Sell, Amount: 0.25, QuoteAmount: 20000, Status: order.Filled, OrderID: "OBHC5N-U3V9W-KDTAAS"},
			},
			{
				name:    "futures limit order",
				submit:  &order.Submit{AssetType: asset.Futures, Type: order.Limit, Side: order.Buy, Price: 81500, Amount: 0.0005},
				path:    "/derivatives/api/v3/sendorder",
				request: "limitPrice=81500&orderType=lmt&side=buy&size=0.0005&symbol=PF_XBTUSD",
				reply:   futuresPlaced("1c4bb72a-7afe-4b9b-9b9b-50e772c06e89", "lmt", "buy", 0.0005, 81500),
				exp:     &order.SubmitResponse{Type: order.Limit, Side: order.Buy, Price: 81500, Amount: 0.0005, Status: order.New, OrderID: "1c4bb72a-7afe-4b9b-9b9b-50e772c06e89"},
			},
			{
				name:    "futures post only order",
				submit:  &order.Submit{AssetType: asset.Futures, Type: order.Limit, Side: order.Sell, Price: 82500, Amount: 0.0005, TimeInForce: order.PostOnly},
				path:    "/derivatives/api/v3/sendorder",
				request: "limitPrice=82500&orderType=post&side=sell&size=0.0005&symbol=PF_XBTUSD",
				reply:   futuresPlaced("64e79f53-8422-4bbc-8a65-2f6a879ccff1", "post", "sell", 0.0005, 82500),
				exp:     &order.SubmitResponse{Type: order.Limit, Side: order.Sell, TimeInForce: order.PostOnly, Price: 82500, Amount: 0.0005, Status: order.New, OrderID: "64e79f53-8422-4bbc-8a65-2f6a879ccff1"},
			},
			{
				name:    "futures immediate or cancel order",
				submit:  &order.Submit{AssetType: asset.Futures, Type: order.Limit, Side: order.Buy, Price: 81600, Amount: 0.0005, TimeInForce: order.ImmediateOrCancel},
				path:    "/derivatives/api/v3/sendorder",
				request: "limitPrice=81600&orderType=ioc&side=buy&size=0.0005&symbol=PF_XBTUSD",
				reply:   futuresExecuted("1cd7f466-fba0-4fbc-84e6-6c72fe725b6f", "", "ioc", "buy", 0.0005, 81600, 81588, false),
				exp: &order.SubmitResponse{
					Type:                 order.Limit,
					Side:                 order.Buy,
					TimeInForce:          order.ImmediateOrCancel,
					Price:                81600,
					Amount:               0.0005,
					ExecutedAmount:       0.0005,
					AverageExecutedPrice: 81588,
					Status:               order.Filled,
					OrderID:              "1cd7f466-fba0-4fbc-84e6-6c72fe725b6f",
					Trades:               executed(order.Limit, order.Buy, 81588, 0.0005),
				},
			},
			{
				name:    "futures fill or kill order",
				submit:  &order.Submit{AssetType: asset.Futures, Type: order.Limit, Side: order.Buy, Price: 81600, Amount: 0.0005, TimeInForce: order.FillOrKill},
				path:    "/derivatives/api/v3/sendorder",
				request: "limitPrice=81600&orderType=fok&side=buy&size=0.0005&symbol=PF_XBTUSD",
				reply:   futuresExecuted("25f378e1-7598-40f4-a5e0-0ac669661081", "", "fok", "buy", 0.0005, 81600, 81591, false),
				exp: &order.SubmitResponse{
					Type:                 order.Limit,
					Side:                 order.Buy,
					TimeInForce:          order.FillOrKill,
					Price:                81600,
					Amount:               0.0005,
					ExecutedAmount:       0.0005,
					AverageExecutedPrice: 81591,
					Status:               order.Filled,
					OrderID:              "25f378e1-7598-40f4-a5e0-0ac669661081",
					Trades:               executed(order.Limit, order.Buy, 81591, 0.0005),
				},
			},
			{
				name:    "futures reduce only market order with a client order ID",
				submit:  &order.Submit{AssetType: asset.Futures, Type: order.Market, Side: order.Sell, Amount: 0.001, ReduceOnly: true, ClientOrderID: "gct-market-1"},
				path:    "/derivatives/api/v3/sendorder",
				request: "cliOrdId=gct-market-1&orderType=mkt&reduceOnly=true&side=sell&size=0.001&symbol=PF_XBTUSD",
				reply:   futuresExecuted("4a762a34-dffa-48db-b7f1-4cce43a94fa1", "gct-market-1", "ioc", "sell", 0.001, 80784, 81590, true),
				exp: &order.SubmitResponse{
					Type:                 order.Market,
					Side:                 order.Sell,
					ReduceOnly:           true,
					Amount:               0.001,
					ExecutedAmount:       0.001,
					ClientOrderID:        "gct-market-1",
					AverageExecutedPrice: 81590,
					Status:               order.Filled,
					OrderID:              "4a762a34-dffa-48db-b7f1-4cce43a94fa1",
					Trades:               executed(order.Market, order.Sell, 81590, 0.001),
				},
			},
			{
				name:    "futures post only order that would execute",
				submit:  &order.Submit{AssetType: asset.Futures, Type: order.Limit, Side: order.Buy, Price: 81900, Amount: 0.0005, TimeInForce: order.PostOnly},
				path:    "/derivatives/api/v3/sendorder",
				request: "limitPrice=81900&orderType=post&side=buy&size=0.0005&symbol=PF_XBTUSD",
				reply: `{"result":"success","sendStatus":{"orderEvents":[{"order":{"algoId":null,"cliOrdId":null,"filled":0,"lastUpdateTimestamp":"2026-10-09T08:18:10.005Z",` +
					`"limitPrice":81900,"orderId":"c5d6e7f8-a9b0-4c3d-8e4f-5a6b7c8d9e0f","quantity":0.0005,"reduceOnly":false,"side":"buy","symbol":"PF_XBTUSD",` +
					`"timestamp":"2026-10-09T08:18:10.004Z","type":"post"},"reason":"POST_WOULD_EXECUTE","type":"REJECT","uid":"c5d6e7f8-a9b0-4c3d-8e4f-5a6b7c8d9e0f"}],` +
					`"order_id":"c5d6e7f8-a9b0-4c3d-8e4f-5a6b7c8d9e0f","receivedTime":"2026-10-09T08:18:10.004Z","status":"postWouldExecute"},"serverTime":"2026-10-09T08:18:10.006Z"}`,
				err: order.ErrPlaceFailed,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newOrdersRequestCheckExchange(t, tc.path, tc.request, tc.reply)
				tc.submit.Exchange, tc.submit.Pair = ex.Name, spotTestPair
				if tc.submit.AssetType == asset.Futures {
					tc.submit.Pair = futuresTestPair
				}
				submitted := time.Now()
				resp, err := ex.SubmitOrder(t.Context(), tc.submit)
				if tc.err != nil {
					assert.ErrorIs(t, err, tc.err, "SubmitOrder should return Kraken's refusal")
					return
				}
				require.NoError(t, err, "SubmitOrder must not error")
				ordersClearSubmitTimes(t, resp, submitted)
				tc.exp.Exchange, tc.exp.Pair, tc.exp.AssetType = ex.Name, tc.submit.Pair, tc.submit.AssetType
				for i := range tc.exp.Trades {
					tc.exp.Trades[i].Exchange = ex.Name
				}
				assert.Equal(t, tc.exp, resp, "SubmitOrder should place the order without a trigger reference, with what it executed as placed")
			})
		}
	})

	t.Run("unanswered placement", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			path   string
			submit *order.Submit
		}{
			{
				name:   "spot order",
				path:   "/0/private/AddOrder",
				submit: &order.Submit{Pair: spotTestPair, AssetType: asset.Spot, Type: order.Limit, Side: order.Buy, Price: 80000, Amount: 0.5},
			},
			{
				name:   "spot market buy sized in the quote currency",
				path:   "/0/private/AddOrder",
				submit: &order.Submit{Pair: spotTestPair, AssetType: asset.Spot, Type: order.Market, Side: order.Buy, QuoteAmount: 5},
			},
			{
				name:   "futures order",
				path:   "/derivatives/api/v3/sendorder",
				submit: &order.Submit{Pair: futuresTestPair, AssetType: asset.Futures, Type: order.Limit, Side: order.Buy, Price: 81500, Amount: 0.0005},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				testUnansweredRequest(t, []string{tc.path}, func(ctx context.Context, ex *Exchange) error {
					tc.submit.Exchange = ex.Name
					resp, err := ex.SubmitOrder(ctx, tc.submit)
					assert.Nil(t, resp, "SubmitOrder should return no response for a placement whose outcome is unknown")
					return err
				})
			})
		}
	})

	t.Run("spot trailing stop without a tracking mode", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Failf(t, "no order should be placed", "%s", r.URL.Path)
			_, _ = w.Write([]byte(`{"error":["EGeneral:Invalid arguments"]}`))
		})
		_, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: spotTestPair, AssetType: asset.Spot, Type: order.TrailingStop, Side: order.Sell, Amount: 0.3, TrackingValue: 2.5})
		assert.ErrorIs(t, err, order.ErrUnknownTrackingMode, "SubmitOrder should reject a spot trailing stop without a tracking mode over REST")
		ws := newOrdersWsTestExchange(t)
		_, err = ws.SubmitOrder(t.Context(), &order.Submit{Exchange: ws.Name, Pair: spotTestPair, AssetType: asset.Spot, Type: order.TrailingStop, Side: order.Sell, Amount: 0.3, TrackingValue: 2.5})
		assert.ErrorIs(t, err, order.ErrUnknownTrackingMode, "SubmitOrder should reject a spot trailing stop without a tracking mode over the private websocket")
	})

	t.Run("position sides", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			submit  *order.Submit
			path    string
			request string
			reply   string
			orderID string
		}{
			{
				name:    "spot bid over REST",
				submit:  &order.Submit{AssetType: asset.Spot, Type: order.Stop, Side: order.Bid, TriggerPrice: 90000, Amount: 0.1},
				path:    "/0/private/AddOrder",
				request: `{"ordertype":"stop-loss","pair":"XBTUSD","price":"90000","trigger":"last","type":"buy","volume":"0.1"}`,
				reply:   `{"error":[],"result":{"descr":{"order":"buy 0.10000000 XBTUSD @ stop loss 90000.0"},"txid":["OSIQRP-BJZQK-3R5CPS"]}}`,
				orderID: "OSIQRP-BJZQK-3R5CPS",
			},
			{
				name:    "futures long",
				submit:  &order.Submit{AssetType: asset.Futures, Type: order.Stop, Side: order.Long, TriggerPrice: 84000, Amount: 0.001},
				path:    "/derivatives/api/v3/sendorder",
				request: "orderType=stp&side=buy&size=0.001&stopPrice=84000&symbol=PF_XBTUSD&triggerSignal=last",
				reply: `{"result":"success","sendStatus":{"orderEvents":[{"orderTrigger":{"clientId":null,"lastUpdateTimestamp":"2026-10-09T08:35:02.441Z","limitPrice":null,` +
					`"quantity":0.001,"reduceOnly":false,"side":"buy","startTime":null,"symbol":"PF_XBTUSD","timestamp":"2026-10-09T08:35:02.441Z","triggerPrice":84000,` +
					`"triggerSide":"trigger_above","triggerSignal":"last_price","type":"lmt","uid":"7e2b9c41-5d8a-4f36-b1e7-3a9c0d6f2b58"},"type":"PLACE"}],` +
					`"order_id":"7e2b9c41-5d8a-4f36-b1e7-3a9c0d6f2b58","receivedTime":"2026-10-09T08:35:02.441Z","status":"placed"},"serverTime":"2026-10-09T08:35:02.444Z"}`,
				orderID: "7e2b9c41-5d8a-4f36-b1e7-3a9c0d6f2b58",
			},
			{
				name:    "futures short",
				submit:  &order.Submit{AssetType: asset.Futures, Type: order.Stop, Side: order.Short, TriggerPrice: 79000, Amount: 0.001},
				path:    "/derivatives/api/v3/sendorder",
				request: "orderType=stp&side=sell&size=0.001&stopPrice=79000&symbol=PF_XBTUSD&triggerSignal=last",
				reply: `{"result":"success","sendStatus":{"orderEvents":[{"orderTrigger":{"clientId":null,"lastUpdateTimestamp":"2026-10-09T08:35:14.902Z","limitPrice":null,` +
					`"quantity":0.001,"reduceOnly":false,"side":"sell","startTime":null,"symbol":"PF_XBTUSD","timestamp":"2026-10-09T08:35:14.902Z","triggerPrice":79000,` +
					`"triggerSide":"trigger_below","triggerSignal":"last_price","type":"lmt","uid":"9f4d2a7e-0b6c-4e15-a8d3-5c1e7b9f4a26"},"type":"PLACE"}],` +
					`"order_id":"9f4d2a7e-0b6c-4e15-a8d3-5c1e7b9f4a26","receivedTime":"2026-10-09T08:35:14.902Z","status":"placed"},"serverTime":"2026-10-09T08:35:14.905Z"}`,
				orderID: "9f4d2a7e-0b6c-4e15-a8d3-5c1e7b9f4a26",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newOrdersRequestCheckExchange(t, tc.path, tc.request, tc.reply)
				tc.submit.Exchange, tc.submit.Pair = ex.Name, spotTestPair
				if tc.submit.AssetType == asset.Futures {
					tc.submit.Pair = futuresTestPair
				}
				resp, err := ex.SubmitOrder(t.Context(), tc.submit)
				require.NoError(t, err, "SubmitOrder must not error")
				assert.Equal(t, tc.orderID, resp.OrderID, "SubmitOrder should place the order")
			})
		}
		t.Run("spot ask over the private websocket", func(t *testing.T) {
			t.Parallel()
			ex := newOrdersWsTestExchange(t, ordersWsRoundTrip{
				request: ordersWsRequest("add_order", `"order_type":"limit","side":"sell","order_qty":0.5,"limit_price":90000,"symbol":"BTC/USD"`),
				replies: []string{ordersWsReply("add_order", `{"order_id":"OOSYBA-N7T1K-2E5PUZ"}`)},
			})
			resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: spotTestPair, AssetType: asset.Spot, Type: order.Limit, Side: order.Ask, Price: 90000, Amount: 0.5})
			require.NoError(t, err, "SubmitOrder must not error")
			assert.Equal(t, "OOSYBA-N7T1K-2E5PUZ", resp.OrderID, "SubmitOrder should place the order")
		})
	})

	t.Run("unsupported futures time in force", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Failf(t, "no futures order should be placed", "%s", r.URL.RawQuery)
			_, _ = w.Write([]byte(`{"result":"error","error":"invalidArgument","serverTime":"2026-10-09T08:42:00.001Z"}`))
		})
		// The cases share ex in order, so each also checks that a call keeps nothing from the last
		for _, tc := range []struct {
			orderType order.Type
			tif       order.TimeInForce
		}{
			{order.Limit, order.GoodTillTime},
			{order.Limit, order.GoodTillDay},
			{order.Limit, order.GoodTillCrossing},
			{order.Market, order.PostOnly},
			{order.Market, order.FillOrKill},
			{order.Stop, order.ImmediateOrCancel},
			{order.TakeProfit, order.PostOnly},
			{order.TrailingStop, order.FillOrKill},
		} {
			t.Run(tc.orderType.String()+" good for "+tc.tif.String(), func(t *testing.T) {
				_, err := ex.SubmitOrder(t.Context(), &order.Submit{
					Exchange:      ex.Name,
					Pair:          futuresTestPair,
					AssetType:     asset.Futures,
					Type:          tc.orderType,
					Side:          order.Buy,
					Price:         81500,
					TriggerPrice:  84000,
					Amount:        0.001,
					TrackingMode:  order.Percentage,
					TrackingValue: 1,
					TimeInForce:   tc.tif,
					EndTime:       ordersTestExpiry,
				})
				assert.ErrorIsf(t, err, order.ErrUnsupportedTimeInForce, "SubmitOrder should reject a futures %s order good for %s", tc.orderType, tc.tif)
			})
		}
	})
}

func TestCheckSubmitSettings(t *testing.T) {
	t.Parallel()
	type setting struct {
		// kind is what an order's refused lists the setting under
		kind, name string
		set        func(*order.Submit)
		err        error
	}
	values := []float64{77, -7, math.SmallestNonzeroFloat64, math.NaN()}
	settings := make([]setting, 0, 6+3*len(values))
	for _, v := range values {
		value := " of " + strconv.FormatFloat(v, 'g', -1, 64)
		settings = append(settings,
			setting{kind: "trigger price", name: "a trigger price" + value, set: func(s *order.Submit) { s.TriggerPrice = v }, err: errTriggerPriceUnsupported},
			setting{kind: "tracking", name: "a tracking value" + value, set: func(s *order.Submit) { s.TrackingValue = v }, err: errTrackingUnsupported},
			setting{kind: "limit tracking", name: "a limit tracking value" + value, set: func(s *order.Submit) { s.LimitTrackingValue = v }, err: errTrackingUnsupported})
	}
	settings = append(settings,
		setting{kind: "tracking", name: "a tracking mode", set: func(s *order.Submit) { s.TrackingMode = order.Distance }, err: errTrackingUnsupported},
		setting{kind: "limit tracking", name: "a limit tracking mode", set: func(s *order.Submit) { s.LimitTrackingMode = order.Percentage }, err: errTrackingUnsupported},
		setting{kind: "end time", name: "an end time", set: func(s *order.Submit) { s.EndTime = ordersTestExpiry }, err: order.ErrUnsupportedTimeInForce},
		setting{kind: "rising trigger", name: "a rising trigger", set: func(s *order.Submit) { s.StopDirection = order.StopUp }, err: errStopDirectionUnsupported},
		setting{kind: "borrowing", name: "automatic borrowing", set: func(s *order.Submit) { s.AutoBorrow = true }, err: errAutoBorrowUnsupported},
		setting{kind: "borrowing", name: "automatic repayment", set: func(s *order.Submit) { s.AutoRepay = true }, err: errAutoBorrowUnsupported})
	for _, tc := range []struct {
		submit order.Submit
		// refused lists the kinds of setting an order of the type, side and time in force would lose
		refused []string
	}{
		{submit: order.Submit{Type: order.Market, Side: order.Buy}, refused: []string{"trigger price", "tracking", "limit tracking", "borrowing"}},
		{submit: order.Submit{Type: order.Market, Side: order.Sell, TimeInForce: order.ImmediateOrCancel}, refused: []string{"trigger price", "tracking", "limit tracking", "borrowing"}},
		{submit: order.Submit{Type: order.Limit, Side: order.Buy}, refused: []string{"trigger price", "tracking", "limit tracking", "end time", "borrowing"}},
		{submit: order.Submit{Type: order.Limit, Side: order.Sell, TimeInForce: order.GoodTillCancel}, refused: []string{"trigger price", "tracking", "limit tracking", "end time", "borrowing"}},
		{submit: order.Submit{Type: order.Limit, Side: order.Buy, TimeInForce: order.PostOnly}, refused: []string{"trigger price", "tracking", "limit tracking", "end time", "borrowing"}},
		{submit: order.Submit{Type: order.Limit, Side: order.Sell, TimeInForce: order.GoodTillTime | order.PostOnly}, refused: []string{"trigger price", "tracking", "limit tracking", "borrowing"}},
		{submit: order.Submit{Type: order.Limit, Side: order.Buy, TimeInForce: order.ImmediateOrCancel}, refused: []string{"trigger price", "tracking", "limit tracking", "borrowing"}},
		{submit: order.Submit{Type: order.Limit, Side: order.Sell, TimeInForce: order.FillOrKill}, refused: []string{"trigger price", "tracking", "limit tracking", "borrowing"}},
		{submit: order.Submit{Type: order.Stop, Side: order.Buy, TriggerPrice: 90000}, refused: []string{"tracking", "limit tracking", "end time", "borrowing"}},
		{submit: order.Submit{Type: order.StopMarket, Side: order.Bid, TriggerPrice: 90000, TimeInForce: order.ImmediateOrCancel}, refused: []string{"tracking", "limit tracking", "end time", "borrowing"}},
		{submit: order.Submit{Type: order.StopLimit, Side: order.Long, TriggerPrice: 90000, TimeInForce: order.GoodTillTime}, refused: []string{"tracking", "limit tracking", "borrowing"}},
		{submit: order.Submit{Type: order.Stop, Side: order.Sell, TriggerPrice: 70000}, refused: []string{"tracking", "limit tracking", "end time", "rising trigger", "borrowing"}},
		{submit: order.Submit{Type: order.StopMarket, Side: order.Ask, TriggerPrice: 70000}, refused: []string{"tracking", "limit tracking", "end time", "rising trigger", "borrowing"}},
		{submit: order.Submit{Type: order.StopLimit, Side: order.Buy, TriggerPrice: 90000, TimeInForce: order.ImmediateOrCancel}, refused: []string{"tracking", "limit tracking", "end time", "borrowing"}},
		{submit: order.Submit{Type: order.StopLimit, Side: order.Short, TriggerPrice: 70000}, refused: []string{"tracking", "limit tracking", "end time", "rising trigger", "borrowing"}},
		{submit: order.Submit{Type: order.TakeProfit, Side: order.Sell, TriggerPrice: 90000, TimeInForce: order.FillOrKill}, refused: []string{"tracking", "limit tracking", "end time", "borrowing"}},
		{submit: order.Submit{Type: order.TakeProfit, Side: order.Buy, TriggerPrice: 70000}, refused: []string{"tracking", "limit tracking", "end time", "rising trigger", "borrowing"}},
		{submit: order.Submit{Type: order.TakeProfitMarket, Side: order.Bid, TriggerPrice: 70000}, refused: []string{"tracking", "limit tracking", "end time", "rising trigger", "borrowing"}},
		{submit: order.Submit{Type: order.TakeProfit | order.Limit, Side: order.Long, TriggerPrice: 70000}, refused: []string{"tracking", "limit tracking", "end time", "rising trigger", "borrowing"}},
		{submit: order.Submit{Type: order.TrailingStop, Side: order.Buy, TrackingMode: order.Percentage, TrackingValue: 1.5, TimeInForce: order.ImmediateOrCancel}, refused: []string{"trigger price", "limit tracking", "end time", "borrowing"}},
		{submit: order.Submit{Type: order.TrailingStop, Side: order.Sell, TrackingMode: order.Percentage, TrackingValue: 1.5}, refused: []string{"trigger price", "limit tracking", "end time", "rising trigger", "borrowing"}},
	} {
		t.Run(strings.TrimSpace(tc.submit.Side.String()+" "+tc.submit.Type.String()+" "+tc.submit.TimeInForce.String()), func(t *testing.T) {
			t.Parallel()
			s := tc.submit
			require.NoError(t, checkSubmitSettings(&s), "checkSubmitSettings must take an order giving none of the settings")
			for _, given := range settings {
				t.Run(given.name, func(t *testing.T) {
					t.Parallel()
					s := tc.submit
					given.set(&s)
					err := checkSubmitSettings(&s)
					if !slices.Contains(tc.refused, given.kind) {
						assert.NoError(t, err, "checkSubmitSettings should take a setting the order is placed with, or does not need")
						return
					}
					assert.ErrorIs(t, err, given.err, "checkSubmitSettings should refuse a setting the order would be placed without")
				})
			}
		})
	}
}

func TestSubmitSpotOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		submit  *order.Submit
		params  string
		orderID string
		exp     *order.SubmitResponse
	}{
		{
			name:    "limit order with a client order ID",
			submit:  &order.Submit{Type: order.Limit, Side: order.Buy, Price: 80000, Amount: 0.5, ClientOrderID: "6d1b345e-2821-40e2-ad83-4ecb18a06876"},
			params:  `"order_type":"limit","side":"buy","order_qty":0.5,"limit_price":80000,"cl_ord_id":"6d1b345e-2821-40e2-ad83-4ecb18a06876"`,
			orderID: "ODANKU-453KT-QMF7LM",
			exp:     &order.SubmitResponse{Type: order.Limit, Side: order.Buy, Price: 80000, Amount: 0.5, ClientOrderID: "6d1b345e-2821-40e2-ad83-4ecb18a06876", Status: order.New},
		},
		{
			name:    "market order",
			submit:  &order.Submit{Type: order.Market, Side: order.Sell, Amount: 0.25},
			params:  `"order_type":"market","side":"sell","order_qty":0.25`,
			orderID: "OL51OD-S5OLC-C50IJ7",
			exp:     &order.SubmitResponse{Type: order.Market, Side: order.Sell, Amount: 0.25, Status: order.Filled},
		},
		{
			name:    "post only order",
			submit:  &order.Submit{Type: order.Limit, Side: order.Sell, Price: 90000, Amount: 0.5, TimeInForce: order.PostOnly},
			params:  `"order_type":"limit","side":"sell","order_qty":0.5,"limit_price":90000,"post_only":true`,
			orderID: "OWHZKD-EBBFR-15PV06",
			exp:     &order.SubmitResponse{Type: order.Limit, Side: order.Sell, TimeInForce: order.PostOnly, Price: 90000, Amount: 0.5, Status: order.New},
		},
		{
			name:    "good till cancelled order",
			submit:  &order.Submit{Type: order.Limit, Side: order.Sell, Price: 90000, Amount: 0.5, TimeInForce: order.GoodTillCancel},
			params:  `"order_type":"limit","side":"sell","order_qty":0.5,"limit_price":90000`,
			orderID: "OWHZKD-EBBFR-15PV07",
			exp:     &order.SubmitResponse{Type: order.Limit, Side: order.Sell, TimeInForce: order.GoodTillCancel, Price: 90000, Amount: 0.5, Status: order.New},
		},
		{
			name:    "post only good till cancelled order",
			submit:  &order.Submit{Type: order.Limit, Side: order.Sell, Price: 90000, Amount: 0.5, TimeInForce: order.GoodTillCancel | order.PostOnly},
			params:  `"order_type":"limit","side":"sell","order_qty":0.5,"limit_price":90000,"post_only":true`,
			orderID: "OWHZKD-EBBFR-15PV05",
			exp:     &order.SubmitResponse{Type: order.Limit, Side: order.Sell, TimeInForce: order.GoodTillCancel | order.PostOnly, Price: 90000, Amount: 0.5, Status: order.New},
		},
		{
			name:    "immediate or cancel order",
			submit:  &order.Submit{Type: order.Limit, Side: order.Buy, Price: 81000, Amount: 0.5, TimeInForce: order.ImmediateOrCancel},
			params:  `"order_type":"limit","side":"buy","order_qty":0.5,"limit_price":81000,"time_in_force":"ioc"`,
			orderID: "OML2DK-TZ1PZ-WBOUPX",
			exp:     &order.SubmitResponse{Type: order.Limit, Side: order.Buy, TimeInForce: order.ImmediateOrCancel, Price: 81000, Amount: 0.5, Status: order.New},
		},
		{
			name:    "fill or kill order",
			submit:  &order.Submit{Type: order.Limit, Side: order.Buy, Price: 81000, Amount: 0.5, TimeInForce: order.FillOrKill},
			params:  `"order_type":"limit","side":"buy","order_qty":0.5,"limit_price":81000,"time_in_force":"fok"`,
			orderID: "OXDWIB-YOFPG-79PWEO",
			exp:     &order.SubmitResponse{Type: order.Limit, Side: order.Buy, TimeInForce: order.FillOrKill, Price: 81000, Amount: 0.5, Status: order.New},
		},
		{
			name:    "good till time order",
			submit:  &order.Submit{Type: order.Limit, Side: order.Sell, Price: 90000, Amount: 0.5, TimeInForce: order.GoodTillTime, EndTime: ordersTestExpiry},
			params:  `"order_type":"limit","side":"sell","order_qty":0.5,"limit_price":90000,"time_in_force":"gtd","expire_time":"2026-10-10T00:00:00Z"`,
			orderID: "OYD1DW-N84FE-0IZF0B",
			exp:     &order.SubmitResponse{Type: order.Limit, Side: order.Sell, TimeInForce: order.GoodTillTime, Price: 90000, Amount: 0.5, Status: order.New},
		},
		{
			name:    "stop loss order",
			submit:  &order.Submit{Type: order.Stop, Side: order.Sell, TriggerPrice: 75000, Amount: 0.25},
			params:  `"order_type":"stop-loss","side":"sell","order_qty":0.25,"triggers":{"reference":"last","price":75000}`,
			orderID: "OY7Q2T-47IUR-JMWFFS",
			exp:     &order.SubmitResponse{Type: order.Stop, Side: order.Sell, Amount: 0.25, TriggerPrice: 75000, Status: order.New},
		},
		{
			name:    "reduce only stop loss limit order on the index price",
			submit:  &order.Submit{Type: order.StopLimit, Side: order.Buy, Price: 90500, TriggerPrice: 90000, TriggerPriceType: order.IndexPrice, Amount: 0.1, ReduceOnly: true},
			params:  `"order_type":"stop-loss-limit","side":"buy","order_qty":0.1,"limit_price":90500,"triggers":{"reference":"index","price":90000},"reduce_only":true`,
			orderID: "OSRZMP-OYD5R-4AEIS4",
			exp:     &order.SubmitResponse{Type: order.StopLimit, Side: order.Buy, ReduceOnly: true, Price: 90500, Amount: 0.1, TriggerPrice: 90000, Status: order.New},
		},
		{
			name:    "take profit market order",
			submit:  &order.Submit{Type: order.TakeProfitMarket, Side: order.Sell, TriggerPrice: 95000, Amount: 0.2},
			params:  `"order_type":"take-profit","side":"sell","order_qty":0.2,"triggers":{"reference":"last","price":95000}`,
			orderID: "OJ3ON6-HT2FG-S3036Z",
			exp:     &order.SubmitResponse{Type: order.TakeProfitMarket, Side: order.Sell, Amount: 0.2, TriggerPrice: 95000, Status: order.New},
		},
		{
			name:    "take profit limit order",
			submit:  &order.Submit{Type: order.TakeProfit | order.Limit, Side: order.Sell, Price: 94800, TriggerPrice: 95000, Amount: 0.2},
			params:  `"order_type":"take-profit-limit","side":"sell","order_qty":0.2,"limit_price":94800,"triggers":{"reference":"last","price":95000}`,
			orderID: "O2YB4X-9MSBG-WGMMQX",
			exp:     &order.SubmitResponse{Type: order.TakeProfit | order.Limit, Side: order.Sell, Price: 94800, Amount: 0.2, TriggerPrice: 95000, Status: order.New},
		},
		{
			name:    "trailing stop order by percentage",
			submit:  &order.Submit{Type: order.TrailingStop, Side: order.Sell, Amount: 0.3, TrackingMode: order.Percentage, TrackingValue: 2.5},
			params:  `"order_type":"trailing-stop","side":"sell","order_qty":0.3,"triggers":{"reference":"last","price":2.5,"price_type":"pct"}`,
			orderID: "OELZN4-5N04J-M3BR2D",
			exp:     &order.SubmitResponse{Type: order.TrailingStop, Side: order.Sell, Amount: 0.3, Status: order.New},
		},
		{
			name:    "trailing stop order by distance on the index price",
			submit:  &order.Submit{Type: order.TrailingStop, Side: order.Buy, Amount: 0.3, TrackingMode: order.Distance, TrackingValue: 1500, TriggerPriceType: order.IndexPrice},
			params:  `"order_type":"trailing-stop","side":"buy","order_qty":0.3,"triggers":{"reference":"index","price":1500,"price_type":"quote"}`,
			orderID: "O4TULE-1NM2Q-HXXCZH",
			exp:     &order.SubmitResponse{Type: order.TrailingStop, Side: order.Buy, Amount: 0.3, Status: order.New},
		},
		{
			name:    "stop loss order given a price",
			submit:  &order.Submit{Type: order.Stop, Side: order.Sell, Price: 74000, TriggerPrice: 75000, Amount: 0.25},
			params:  `"order_type":"stop-loss","side":"sell","order_qty":0.25,"triggers":{"reference":"last","price":75000}`,
			orderID: "OY7Q2T-47IUR-JMWFFS",
			exp:     &order.SubmitResponse{Type: order.Stop, Side: order.Sell, Price: 74000, Amount: 0.25, TriggerPrice: 75000, Status: order.New},
		},
		{
			name:    "market buy sized in the base currency",
			submit:  &order.Submit{Type: order.Market, Side: order.Buy, Amount: 0.25},
			params:  `"order_type":"market","side":"buy","order_qty":0.25`,
			orderID: "OAIYAU-LGI3M-PFM5VW",
			exp:     &order.SubmitResponse{Type: order.Market, Side: order.Buy, Amount: 0.25, Status: order.Filled},
		},
		{
			name:    "market order given a price",
			submit:  &order.Submit{Type: order.Market, Side: order.Sell, Price: 80000, Amount: 0.25},
			params:  `"order_type":"market","side":"sell","order_qty":0.25`,
			orderID: "OAIYAU-LGI3M-PFM5VX",
			exp:     &order.SubmitResponse{Type: order.Market, Side: order.Sell, Price: 80000, Amount: 0.25, Status: order.Filled},
		},
		{
			name:    "immediate or cancel order given an end time",
			submit:  &order.Submit{Type: order.Limit, Side: order.Buy, Price: 81000, Amount: 0.5, TimeInForce: order.ImmediateOrCancel, EndTime: ordersTestExpiry},
			params:  `"order_type":"limit","side":"buy","order_qty":0.5,"limit_price":81000,"time_in_force":"ioc"`,
			orderID: "OAIYAU-LGI3M-PFM5VY",
			exp:     &order.SubmitResponse{Type: order.Limit, Side: order.Buy, TimeInForce: order.ImmediateOrCancel, Price: 81000, Amount: 0.5, Status: order.New},
		},
	} {
		t.Run(tc.name+" over the private websocket", func(t *testing.T) {
			t.Parallel()
			ex := newOrdersWsTestExchange(t, ordersWsRoundTrip{
				request: ordersWsRequest("add_order", tc.params+`,"symbol":"BTC/USD"`),
				replies: []string{ordersWsReply("add_order", `{"order_id":"`+tc.orderID+`"}`)},
			})
			tc.submit.Exchange, tc.submit.Pair, tc.submit.AssetType = ex.Name, spotTestPair, asset.Spot
			submitted := time.Now()
			resp, err := ex.submitSpotOrder(t.Context(), tc.submit)
			require.NoError(t, err, "submitSpotOrder must not error")
			ordersClearSubmitTimes(t, resp, submitted)
			tc.exp.Exchange, tc.exp.Pair, tc.exp.AssetType, tc.exp.OrderID = ex.Name, spotTestPair, asset.Spot, tc.orderID
			assert.Equal(t, tc.exp, resp, "submitSpotOrder should place the order over the private websocket")
		})
	}

	t.Run("rejected over the private websocket", func(t *testing.T) {
		t.Parallel()
		ex := newOrdersWsTestExchange(t, ordersWsRoundTrip{
			request: ordersWsRequest("add_order", `"order_type":"limit","side":"buy","order_qty":1.2,"limit_price":26500.4,"symbol":"BTC/USD"`),
			replies: []string{ordersWsRejection("add_order", "EOrder:Insufficient funds")},
		})
		_, err := ex.submitSpotOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: spotTestPair, AssetType: asset.Spot, Type: order.Limit, Side: order.Buy, Price: 26500.4, Amount: 1.2})
		require.ErrorIs(t, err, errAPIResponse, "submitSpotOrder must return the rejection as an API error")
		assert.ErrorContains(t, err, "EOrder:Insufficient funds", "the error should carry Kraken's reason")
	})

	for _, tc := range []struct {
		name   string
		submit *order.Submit
	}{
		{name: "trailing stop order at a negative distance", submit: &order.Submit{Type: order.TrailingStop, Side: order.Sell, Amount: 0.3, TrackingMode: order.Distance, TrackingValue: -100}},
		{name: "trailing stop order at a negative percentage", submit: &order.Submit{Type: order.TrailingStop, Side: order.Sell, Amount: 0.3, TrackingMode: order.Percentage, TrackingValue: -2}},
		{name: "stop loss order with a negative trigger price", submit: &order.Submit{Type: order.Stop, Side: order.Sell, Amount: 0.3, TriggerPrice: -100}},
		{name: "stop loss limit order with a negative limit price", submit: &order.Submit{Type: order.StopLimit, Side: order.Sell, Amount: 0.3, TriggerPrice: 100, Price: -1}},
		{name: "limit order with a negative price", submit: &order.Submit{Type: order.Limit, Side: order.Buy, Amount: 0.3, Price: -1}},
	} {
		t.Run(tc.name+" refused before the private websocket", func(t *testing.T) {
			t.Parallel()
			ex := newOrdersWsTestExchange(t)
			tc.submit.Exchange, tc.submit.Pair, tc.submit.AssetType = ex.Name, spotTestPair, asset.Spot
			_, err := ex.submitSpotOrder(t.Context(), tc.submit)
			assert.ErrorIs(t, err, errInvalidOrderPrice, "submitSpotOrder should refuse the price before sending, as Add Order does over REST")
		})
	}

	for _, tc := range []struct {
		name   string
		submit order.Submit
	}{
		{name: "stop loss order", submit: order.Submit{Type: order.Stop, Side: order.Sell, Price: 75000}},
		{name: "stop loss market order", submit: order.Submit{Type: order.StopMarket, Side: order.Buy}},
		{name: "stop loss limit order", submit: order.Submit{Type: order.StopLimit, Side: order.Sell, Price: 75000}},
		{name: "take profit order", submit: order.Submit{Type: order.TakeProfit, Side: order.Sell, Price: 95000}},
		{name: "take profit market order", submit: order.Submit{Type: order.TakeProfitMarket, Side: order.Buy}},
		{name: "take profit limit order", submit: order.Submit{Type: order.TakeProfit | order.Limit, Side: order.Sell, Price: 95000}},
		{name: "trailing stop order by percentage", submit: order.Submit{Type: order.TrailingStop, Side: order.Sell, TrackingMode: order.Percentage}},
		{name: "trailing stop order by distance", submit: order.Submit{Type: order.TrailingStop, Side: order.Buy, TrackingMode: order.Distance}},
	} {
		t.Run(tc.name+" without a trigger", func(t *testing.T) {
			t.Parallel()
			rest := newHTTPTestExchange(t, func(_ http.ResponseWriter, r *http.Request) {
				assert.Failf(t, "no order should be sent", "%s", r.URL.Path)
			})
			for _, ex := range []*Exchange{rest, newOrdersWsTestExchange(t)} {
				s := tc.submit
				s.Exchange, s.Pair, s.AssetType, s.Amount = ex.Name, spotTestPair, asset.Spot, 0.3
				_, err := ex.submitSpotOrder(t.Context(), &s)
				assert.ErrorIs(t, err, errInvalidOrderPrice, "submitSpotOrder should refuse an order with nothing to trigger it rather than send a trigger of 0")
			}
		})
	}

	for _, tc := range []struct {
		name   string
		submit *order.Submit
		body   string
	}{
		{name: "market order given a price", submit: &order.Submit{Type: order.Market, Side: order.Sell, Price: 80000, Amount: 0.25}, body: `{"ordertype":"market","type":"sell","volume":"0.25","pair":"XBTUSD"}`},
		{name: "stop loss order given a price", submit: &order.Submit{Type: order.Stop, Side: order.Sell, Price: 74000, TriggerPrice: 75000, Amount: 0.25}, body: `{"ordertype":"stop-loss","type":"sell","volume":"0.25","price":"75000","trigger":"last","pair":"XBTUSD"}`},
		{name: "immediate or cancel order given an end time", submit: &order.Submit{Type: order.Limit, Side: order.Buy, Price: 81000, Amount: 0.5, TimeInForce: order.ImmediateOrCancel, EndTime: ordersTestExpiry}, body: `{"ordertype":"limit","type":"buy","volume":"0.5","price":"81000","timeinforce":"IOC","pair":"XBTUSD"}`},
	} {
		t.Run(tc.name+" over REST", func(t *testing.T) {
			t.Parallel()
			ex := newTradingRequestServer(t, "/0/private/AddOrder", tc.body, `{"error":[],"result":{"descr":{"order":""},"txid":["OM3IVF-M83OG-3QQVT8"]}}`)
			tc.submit.Exchange, tc.submit.Pair, tc.submit.AssetType = ex.Name, spotTestPair, asset.Spot
			resp, err := ex.submitSpotOrder(t.Context(), tc.submit)
			require.NoErrorf(t, err, "submitSpotOrder must not error for a %s", tc.name)
			assert.Equal(t, "OM3IVF-M83OG-3QQVT8", resp.OrderID, "submitSpotOrder should return the order ID")
		})
	}

	t.Run("REST reply without a transaction ID", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/0/private/AddOrder", r.URL.Path, "submitSpotOrder should call Add Order")
			assert.JSONEq(t, `{"ordertype":"stop-loss","type":"sell","volume":"0.25","price":"75000","trigger":"last","pair":"XBTUSD"}`, tradingRequestBody(t, r), "submitSpotOrder should send the order")
			_, _ = w.Write([]byte(`{"error":[],"result":{"descr":{"order":"sell 0.25000000 XBTUSD @ stop loss 75000.0"}}}`))
		})
		_, err := ex.submitSpotOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: spotTestPair, AssetType: asset.Spot, Type: order.Stop, Side: order.Sell, TriggerPrice: 75000, Amount: 0.25})
		assert.ErrorIs(t, err, order.ErrPlaceFailed, "submitSpotOrder should report an order Kraken returned no transaction ID for as not placed")
	})

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		for _, tc := range []struct {
			name   string
			submit *order.Submit
			exp    *order.SubmitResponse
		}{
			{
				name:   "stop loss order",
				submit: &order.Submit{Type: order.Stop, Side: order.Sell, TriggerPrice: 75000, Amount: 0.25},
				exp:    &order.SubmitResponse{Type: order.Stop, Side: order.Sell, Amount: 0.25, TriggerPrice: 75000, Status: order.New, OrderID: "OM3IVF-M83OG-3QQVT8"},
			},
			{
				name:   "reduce only stop loss market order with a client order ID",
				submit: &order.Submit{Type: order.StopMarket, Side: order.Sell, TriggerPrice: 74000, Amount: 0.5, ReduceOnly: true, ClientOrderID: "gct-stop-market-1"},
				exp: &order.SubmitResponse{
					Type:          order.StopMarket,
					Side:          order.Sell,
					ReduceOnly:    true,
					Amount:        0.5,
					TriggerPrice:  74000,
					ClientOrderID: "gct-stop-market-1",
					Status:        order.New,
					OrderID:       "OYY4C7-3ZM21-M7RV93",
				},
			},
			{
				name:   "good till time stop loss limit order on the index price",
				submit: &order.Submit{Type: order.StopLimit, Side: order.Buy, Price: 90500, TriggerPrice: 90000, TriggerPriceType: order.IndexPrice, Amount: 0.1, TimeInForce: order.GoodTillTime, EndTime: ordersTestExpiry},
				exp: &order.SubmitResponse{
					Type:         order.StopLimit,
					Side:         order.Buy,
					TimeInForce:  order.GoodTillTime,
					Price:        90500,
					Amount:       0.1,
					TriggerPrice: 90000,
					Status:       order.New,
					OrderID:      "OXVM50-FN48W-18YG0H",
				},
			},
			{
				name:   "take profit order",
				submit: &order.Submit{Type: order.TakeProfit, Side: order.Sell, TriggerPrice: 95000, Amount: 0.2},
				exp:    &order.SubmitResponse{Type: order.TakeProfit, Side: order.Sell, Amount: 0.2, TriggerPrice: 95000, Status: order.New, OrderID: "OG0AY1-66MB6-W8XFSL"},
			},
			{
				name:   "take profit market order on the index price",
				submit: &order.Submit{Type: order.TakeProfitMarket, Side: order.Buy, TriggerPrice: 70000, TriggerPriceType: order.IndexPrice, Amount: 0.2},
				exp:    &order.SubmitResponse{Type: order.TakeProfitMarket, Side: order.Buy, Amount: 0.2, TriggerPrice: 70000, Status: order.New, OrderID: "OU8BAY-V7GMS-7FHIZP"},
			},
			{
				name:   "immediate or cancel take profit limit order",
				submit: &order.Submit{Type: order.TakeProfit | order.Limit, Side: order.Sell, Price: 94800, TriggerPrice: 95000, Amount: 0.2, TimeInForce: order.ImmediateOrCancel},
				exp: &order.SubmitResponse{
					Type:         order.TakeProfit | order.Limit,
					Side:         order.Sell,
					TimeInForce:  order.ImmediateOrCancel,
					Price:        94800,
					Amount:       0.2,
					TriggerPrice: 95000,
					Status:       order.New,
					OrderID:      "OXCEYT-TOWNO-UY89O5",
				},
			},
			{
				name:   "trailing stop order by percentage",
				submit: &order.Submit{Type: order.TrailingStop, Side: order.Sell, Amount: 0.3, TrackingMode: order.Percentage, TrackingValue: 2.5},
				exp:    &order.SubmitResponse{Type: order.TrailingStop, Side: order.Sell, Amount: 0.3, Status: order.New, OrderID: "OZHICX-5LU6D-JJX22M"},
			},
			{
				name:   "trailing stop order by distance on the index price",
				submit: &order.Submit{Type: order.TrailingStop, Side: order.Buy, Amount: 0.3, TrackingMode: order.Distance, TrackingValue: 1500, TriggerPriceType: order.IndexPrice},
				exp:    &order.SubmitResponse{Type: order.TrailingStop, Side: order.Buy, Amount: 0.3, Status: order.New, OrderID: "O67Q7H-A6HTI-P4Y25B"},
			},
		} {
			t.Run(tc.name+" over REST", func(t *testing.T) {
				t.Parallel()
				tc.submit.Exchange, tc.submit.Pair, tc.submit.AssetType = e.Name, spotTestPair, asset.Spot
				submitted := time.Now()
				resp, err := e.submitSpotOrder(t.Context(), tc.submit)
				require.NoError(t, err, "submitSpotOrder must not error")
				if !mockTests || e.HTTPRecording {
					assert.NotEmpty(t, resp.OrderID, "submitSpotOrder should return the order ID")
					return
				}
				ordersClearSubmitTimes(t, resp, submitted)
				tc.exp.Exchange, tc.exp.Pair, tc.exp.AssetType = e.Name, spotTestPair, asset.Spot
				assert.Equal(t, tc.exp, resp, "submitSpotOrder should place the order over REST")
			})
		}
		if !mockTests || e.HTTPRecording {
			return
		}
		_, err := e.submitSpotOrder(t.Context(), &order.Submit{Exchange: e.Name, Pair: spotTestPair, AssetType: asset.Spot, Type: order.Stop, Side: order.Sell, TriggerPrice: 75000, Amount: 25})
		require.ErrorIs(t, err, errAPIResponse, "submitSpotOrder must return Kraken's rejection as an API error")
		assert.ErrorContains(t, err, "EOrder:Insufficient funds", "the error should carry Kraken's reason")
	})

	t.Run("side neither long nor short", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(_ http.ResponseWriter, r *http.Request) {
			assert.Failf(t, "no spot order should be placed", "%s", r.URL.Path)
		})
		_, err := ex.submitSpotOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: spotTestPair, AssetType: asset.Spot, Type: order.Limit, Side: order.UnknownSide, Price: 80000, Amount: 0.5})
		assert.ErrorIs(t, err, order.ErrSideIsInvalid, "submitSpotOrder should reject a side that is neither long nor short")
	})
}

func TestSpotOrderTypeString(t *testing.T) {
	t.Parallel()
	for orderType, exp := range map[order.Type]string{
		order.Market:                   "market",
		order.Limit:                    "limit",
		order.Stop:                     "stop-loss",
		order.StopMarket:               "stop-loss",
		order.StopLimit:                "stop-loss-limit",
		order.TakeProfit:               "take-profit",
		order.TakeProfitMarket:         "take-profit",
		order.TakeProfit | order.Limit: "take-profit-limit",
		order.TrailingStop:             "trailing-stop",
	} {
		name := orderType.String()
		// order.Type has no name for the composite take profit limit type, so that case is named by what it converts to
		if orderType == order.TakeProfit|order.Limit {
			name = exp
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := spotOrderTypeString(orderType)
			require.NoErrorf(t, err, "spotOrderTypeString must not error for %s", orderType)
			assert.Equalf(t, exp, got, "spotOrderTypeString should convert %s", orderType)
		})
	}
	for _, orderType := range []order.Type{order.OCO, order.IOS, order.Liquidation} {
		t.Run(orderType.String(), func(t *testing.T) {
			t.Parallel()
			_, err := spotOrderTypeString(orderType)
			assert.ErrorIsf(t, err, order.ErrUnsupportedOrderType, "spotOrderTypeString should reject %s", orderType)
		})
	}
}

func TestSpotTimeInForceString(t *testing.T) {
	t.Parallel()
	for tif, exp := range map[order.TimeInForce]string{
		order.UnknownTIF:                      "",
		order.GoodTillCancel:                  "",
		order.PostOnly:                        "",
		order.GoodTillCancel | order.PostOnly: "",
		order.ImmediateOrCancel:               timeInForceIOC,
		order.FillOrKill:                      timeInForceFOK,
		order.GoodTillTime:                    timeInForceGTD,
		order.GoodTillTime | order.PostOnly:   timeInForceGTD,
	} {
		t.Run(cmp.Or(tif.String(), "unknown"), func(t *testing.T) {
			t.Parallel()
			got, err := spotTimeInForceString(tif)
			require.NoErrorf(t, err, "spotTimeInForceString must not error for %s", tif)
			assert.Equalf(t, exp, got, "spotTimeInForceString should convert %s", tif)
		})
	}
	for _, tif := range []order.TimeInForce{
		order.GoodTillDay, order.GoodTillCrossing, order.StopOrReduce,
		order.GoodTillCancel | order.GoodTillDay, order.GoodTillCancel | order.GoodTillTime, order.GoodTillCancel | order.GoodTillCrossing, order.GoodTillCancel | order.StopOrReduce,
		order.GoodTillTime | order.GoodTillDay, order.GoodTillTime | order.GoodTillCrossing, order.GoodTillTime | order.StopOrReduce,
	} {
		t.Run(tif.String(), func(t *testing.T) {
			t.Parallel()
			_, err := spotTimeInForceString(tif)
			assert.ErrorIsf(t, err, order.ErrUnsupportedTimeInForce, "spotTimeInForceString should reject %s", tif)
		})
	}
}

func TestSpotTriggerReference(t *testing.T) {
	t.Parallel()
	for priceType, exp := range map[order.PriceType]string{
		order.UnknownPriceType: "",
		order.LastPrice:        "last",
		order.IndexPrice:       "index",
	} {
		t.Run(cmp.Or(priceType.String(), "unknown"), func(t *testing.T) {
			t.Parallel()
			got, err := spotTriggerReference(priceType)
			require.NoErrorf(t, err, "spotTriggerReference must not error for %s", priceType)
			assert.Equalf(t, exp, got, "spotTriggerReference should convert %s", priceType)
		})
	}
	_, err := spotTriggerReference(order.MarkPrice)
	assert.ErrorIs(t, err, order.ErrUnknownPriceType, "spotTriggerReference should reject the mark price, which spot orders cannot trigger on")
}

func TestSubmitFuturesOrder(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		for _, tc := range []struct {
			name   string
			submit *order.Submit
			exp    *order.SubmitResponse
		}{
			{
				name:   "stop order",
				submit: &order.Submit{Type: order.Stop, Side: order.Sell, TriggerPrice: 79000, Amount: 0.001},
				exp:    &order.SubmitResponse{Type: order.Stop, Side: order.Sell, Amount: 0.001, TriggerPrice: 79000, Status: order.New, OrderID: "770a8a11-d8a4-4525-b292-8b3d4ee2e308"},
			},
			{
				name: "reduce only stop limit order on the mark price with a client order ID",
				submit: &order.Submit{
					Type:             order.StopLimit,
					Side:             order.Sell,
					Price:            78900,
					TriggerPrice:     79000,
					TriggerPriceType: order.MarkPrice,
					Amount:           0.002,
					ReduceOnly:       true,
					ClientOrderID:    "gct-stop-limit-1",
				},
				exp: &order.SubmitResponse{
					Type:          order.StopLimit,
					Side:          order.Sell,
					ReduceOnly:    true,
					Price:         78900,
					Amount:        0.002,
					TriggerPrice:  79000,
					ClientOrderID: "gct-stop-limit-1",
					Status:        order.New,
					OrderID:       "517184b8-317e-4cd6-a794-ef3e69ee42bf",
				},
			},
			{
				name:   "stop market order on the index price",
				submit: &order.Submit{Type: order.StopMarket, Side: order.Buy, TriggerPrice: 84000, TriggerPriceType: order.IndexPrice, Amount: 0.001},
				exp:    &order.SubmitResponse{Type: order.StopMarket, Side: order.Buy, Amount: 0.001, TriggerPrice: 84000, Status: order.New, OrderID: "63d3a362-edfc-4f1b-b420-8a0b172bac98"},
			},
			{
				name:   "take profit order",
				submit: &order.Submit{Type: order.TakeProfit, Side: order.Sell, TriggerPrice: 86000, Amount: 0.001},
				exp:    &order.SubmitResponse{Type: order.TakeProfit, Side: order.Sell, Amount: 0.001, TriggerPrice: 86000, Status: order.New, OrderID: "cd1adc0e-2cbe-4c9c-9b0c-7526b5c7c567"},
			},
			{
				name:   "take profit market order",
				submit: &order.Submit{Type: order.TakeProfitMarket, Side: order.Buy, TriggerPrice: 76000, Amount: 0.001},
				exp:    &order.SubmitResponse{Type: order.TakeProfitMarket, Side: order.Buy, Amount: 0.001, TriggerPrice: 76000, Status: order.New, OrderID: "f6564232-dcf9-48c5-803b-8ae160fb6d85"},
			},
			{
				name:   "take profit limit order on the index price",
				submit: &order.Submit{Type: order.TakeProfit | order.Limit, Side: order.Sell, Price: 85900, TriggerPrice: 86000, TriggerPriceType: order.IndexPrice, Amount: 0.001},
				exp:    &order.SubmitResponse{Type: order.TakeProfit | order.Limit, Side: order.Sell, Price: 85900, Amount: 0.001, TriggerPrice: 86000, Status: order.New, OrderID: "4fd39d86-4af5-4b7a-9bc5-7495be737079"},
			},
			{
				name:   "trailing stop order by distance",
				submit: &order.Submit{Type: order.TrailingStop, Side: order.Sell, Amount: 0.002, TrackingMode: order.Distance, TrackingValue: 300},
				exp:    &order.SubmitResponse{Type: order.TrailingStop, Side: order.Sell, Amount: 0.002, Status: order.New, OrderID: "faf96f13-3aef-495d-8b35-a7dbe3417f93"},
			},
			{
				name:   "trailing stop order by percentage on the mark price",
				submit: &order.Submit{Type: order.TrailingStop, Side: order.Buy, Amount: 0.002, TrackingMode: order.Percentage, TrackingValue: 1.5, TriggerPriceType: order.MarkPrice},
				exp:    &order.SubmitResponse{Type: order.TrailingStop, Side: order.Buy, Amount: 0.002, Status: order.New, OrderID: "6bbd67fd-65cd-4527-88cf-39ebed970483"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				tc.submit.Exchange, tc.submit.Pair, tc.submit.AssetType = e.Name, futuresTestPair, asset.Futures
				submitted := time.Now()
				resp, err := e.submitFuturesOrder(t.Context(), tc.submit)
				require.NoError(t, err, "submitFuturesOrder must not error")
				if !mockTests || e.HTTPRecording {
					assert.NotEmpty(t, resp.OrderID, "submitFuturesOrder should return the order ID")
					return
				}
				ordersClearSubmitTimes(t, resp, submitted)
				tc.exp.Exchange, tc.exp.Pair, tc.exp.AssetType = e.Name, futuresTestPair, asset.Futures
				assert.Equal(t, tc.exp, resp, "submitFuturesOrder should place the order")
			})
		}
		if !mockTests || e.HTTPRecording {
			return
		}
		_, err := e.submitFuturesOrder(t.Context(), &order.Submit{
			Exchange:      e.Name,
			Pair:          futuresTestPair,
			AssetType:     asset.Futures,
			Type:          order.TrailingStop,
			Side:          order.Sell,
			Amount:        0.002,
			TrackingMode:  order.Percentage,
			TrackingValue: 1.5,
			ClientOrderID: "gct-trailing-1",
		})
		require.ErrorIs(t, err, order.ErrPlaceFailed, "submitFuturesOrder must report a placement Kraken refused as failed")
		assert.ErrorContains(t, err, "insufficientAvailableFunds", "the error should carry Kraken's status")
	})

	t.Run("side neither long nor short", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(_ http.ResponseWriter, r *http.Request) {
			assert.Failf(t, "no futures order should be placed", "%s", r.URL.Path)
		})
		_, err := ex.submitFuturesOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: futuresTestPair, AssetType: asset.Futures, Type: order.Limit, Side: order.UnknownSide, Price: 80000, Amount: 0.001})
		assert.ErrorIs(t, err, order.ErrSideIsInvalid, "submitFuturesOrder should reject a side that is neither long nor short")
	})

	for _, tc := range []struct {
		name           string
		submit         *order.Submit
		params, events string
		status         order.Status
	}{
		{name: "stop market order given a price", submit: &order.Submit{Type: order.StopMarket, Side: order.Sell, Price: 78900, TriggerPrice: 79000, Amount: 0.3}, params: "orderType=stp&side=sell&size=0.3&stopPrice=79000&symbol=PF_XBTUSD&triggerSignal=last", status: order.New},
		{name: "market order given a price", submit: &order.Submit{Type: order.Market, Side: order.Sell, Price: 80000, Amount: 0.3}, params: "orderType=mkt&side=sell&size=0.3&symbol=PF_XBTUSD", status: order.Filled},
		{
			name:   "market order partly filled as placed",
			submit: &order.Submit{Type: order.Market, Side: order.Sell, Amount: 0.3},
			params: "orderType=mkt&side=sell&size=0.3&symbol=PF_XBTUSD",
			events: `{"type":"EXECUTION","executionId":"0c7d1e5a-3f2b-4a96-8e1d-6b4c9a2f7e30","price":80000,"amount":0.1,"orderPriorExecution":{"orderId":"` + ordersFillsOrderID + `","quantity":0.3,"filled":0}}`,
			status: order.PartiallyFilledCancelled,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newOrdersRequestCheckExchange(t, "/derivatives/api/v3/sendorder", tc.params,
				`{"result":"success","sendStatus":{"order_id":"`+ordersFillsOrderID+`","orderEvents":[`+tc.events+`],"receivedTime":"2026-10-09T08:33:01.104Z","status":"placed"},"serverTime":"2026-10-09T08:33:01.107Z"}`)
			tc.submit.Exchange, tc.submit.Pair, tc.submit.AssetType = ex.Name, futuresTestPair, asset.Futures
			resp, err := ex.submitFuturesOrder(t.Context(), tc.submit)
			require.NoErrorf(t, err, "submitFuturesOrder must not error for a %s", tc.name)
			assert.Equalf(t, tc.status, resp.Status, "submitFuturesOrder should return the status of a %s", tc.name)
		})
	}

	t.Run("placement reported without an order ID", func(t *testing.T) {
		t.Parallel()
		ex := newOrdersRequestCheckExchange(t, "/derivatives/api/v3/sendorder", "limitPrice=80000&orderType=lmt&side=buy&size=0.001&symbol=PF_XBTUSD",
			`{"result":"success","sendStatus":{"orderEvents":[],"receivedTime":"2026-10-09T08:33:01.104Z","status":"placed"},"serverTime":"2026-10-09T08:33:01.107Z"}`)
		_, err := ex.submitFuturesOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: futuresTestPair, AssetType: asset.Futures, Type: order.Limit, Side: order.Buy, Price: 80000, Amount: 0.001})
		assert.ErrorIs(t, err, order.ErrOrderIDNotSet, "submitFuturesOrder should reject a placement Kraken reports without an order ID")
	})
}

func TestFuturesOrderTypeString(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		orderType order.Type
		tif       order.TimeInForce
		exp       string
	}{
		{"limit", order.Limit, order.UnknownTIF, "lmt"},
		{"good till cancelled limit", order.Limit, order.GoodTillCancel, "lmt"},
		{"post only limit", order.Limit, order.PostOnly, "post"},
		{"post only good till cancelled limit", order.Limit, order.GoodTillCancel | order.PostOnly, "post"},
		{"immediate or cancel limit", order.Limit, order.ImmediateOrCancel, "ioc"},
		{"fill or kill limit", order.Limit, order.FillOrKill, "fok"},
		{"market", order.Market, order.UnknownTIF, "mkt"},
		{"immediate or cancel market", order.Market, order.ImmediateOrCancel, "mkt"},
		{"stop", order.Stop, order.UnknownTIF, "stp"},
		{"good till cancelled stop", order.Stop, order.GoodTillCancel, "stp"},
		{"stop market", order.StopMarket, order.UnknownTIF, "stp"},
		{"stop limit", order.StopLimit, order.UnknownTIF, "stp"},
		{"take profit", order.TakeProfit, order.UnknownTIF, "take_profit"},
		{"take profit market", order.TakeProfitMarket, order.UnknownTIF, "take_profit"},
		{"take profit limit", order.TakeProfit | order.Limit, order.UnknownTIF, "take_profit"},
		{"trailing stop", order.TrailingStop, order.UnknownTIF, "trailing_stop"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := futuresOrderTypeString(tc.orderType, tc.tif)
			require.NoErrorf(t, err, "futuresOrderTypeString must not error for %s %s", tc.orderType, tc.tif)
			assert.Equalf(t, tc.exp, got, "futuresOrderTypeString should convert %s %s", tc.orderType, tc.tif)
		})
	}
	for _, orderType := range []order.Type{order.OCO, order.IOS, order.Liquidation} {
		t.Run(orderType.String(), func(t *testing.T) {
			t.Parallel()
			_, err := futuresOrderTypeString(orderType, order.UnknownTIF)
			assert.ErrorIsf(t, err, order.ErrUnsupportedOrderType, "futuresOrderTypeString should reject %s", orderType)
		})
	}
}

func TestFuturesTriggerSignal(t *testing.T) {
	t.Parallel()
	for priceType, exp := range map[order.PriceType]string{
		order.UnknownPriceType: "",
		order.LastPrice:        "last",
		order.MarkPrice:        "mark",
		order.IndexPrice:       "index",
	} {
		t.Run(cmp.Or(priceType.String(), "unknown"), func(t *testing.T) {
			t.Parallel()
			got, err := futuresTriggerSignal(priceType)
			require.NoErrorf(t, err, "futuresTriggerSignal must not error for %s", priceType)
			assert.Equalf(t, exp, got, "futuresTriggerSignal should convert %s", priceType)
		})
	}
	_, err := futuresTriggerSignal(order.IndexPrice | order.MarkPrice)
	assert.ErrorIs(t, err, order.ErrUnknownPriceType, "futuresTriggerSignal should reject a price type that is not one price")
}

func TestModifyOrder(t *testing.T) {
	t.Parallel()
	_, err := e.ModifyOrder(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrModifyOrderIsNil, "ModifyOrder must reject a nil modification")
	// The cases share e in order, as a spot modification reaches its websocket state
	for _, tc := range []struct {
		name   string
		modify *order.Modify
		err    error
	}{
		{"a modification without a pair", &order.Modify{AssetType: asset.Spot, OrderID: "OHYO67-6LP66-HMQ437", Amount: 1}, order.ErrPairIsEmpty},
		{"a modification without an asset", &order.Modify{Pair: spotTestPair, OrderID: "OHYO67-6LP66-HMQ437", Amount: 1}, order.ErrAssetNotSet},
		{"a modification without an order identifier", &order.Modify{Pair: spotTestPair, AssetType: asset.Spot, Amount: 1}, order.ErrOrderIDNotSet},
		{"an unsupported asset", &order.Modify{Pair: spotTestPair, AssetType: asset.Margin, OrderID: "OHYO67-6LP66-HMQ437", Amount: 1}, asset.ErrNotSupported},
		{"a negative spot quantity", &order.Modify{Pair: spotTestPair, AssetType: asset.Spot, OrderID: "OHYO67-6LP66-HMQ437", Amount: -1}, order.ErrAmountIsInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err = e.ModifyOrder(t.Context(), tc.modify)
			assert.ErrorIsf(t, err, tc.err, "ModifyOrder should reject %s", tc.name)
		})
	}

	for _, tc := range []struct {
		name   string
		modify *order.Modify
		trip   ordersWsRoundTrip
		exp    *order.ModifyResponse
	}{
		{
			name: "by order ID",
			modify: &order.Modify{
				OrderID:       "OAIYAU-LGI3M-PFM5VW",
				ClientOrderID: "2c6be801-1f53-4f79-a0bb-4ea1c95dfae9",
				Type:          order.StopLimit,
				Side:          order.Buy,
				Amount:        1.2,
				Price:         61031.3,
				TriggerPrice:  61000,
			},
			trip: ordersWsRoundTrip{
				request: ordersWsRequest("amend_order", `"order_id":"OAIYAU-LGI3M-PFM5VW","order_qty":1.2,"limit_price":61031.3,"trigger_price":61000`),
				replies: []string{ordersWsReply("amend_order", `{"amend_id":"TTW6PD-RC36L-ZZSWNU","order_id":"OAIYAU-LGI3M-PFM5VW","cl_ord_id":"2c6be801-1f53-4f79-a0bb-4ea1c95dfae9"}`)},
			},
			exp: &order.ModifyResponse{
				OrderID:       "OAIYAU-LGI3M-PFM5VW",
				ClientOrderID: "2c6be801-1f53-4f79-a0bb-4ea1c95dfae9",
				Type:          order.StopLimit,
				Side:          order.Buy,
				Price:         61031.3,
				Amount:        1.2,
				TriggerPrice:  61000,
			},
		},
		{
			name:   "by client order ID",
			modify: &order.Modify{ClientOrderID: "2c6be801-1f53-4f79-a0bb-4ea1c95dfae9", Type: order.Limit, Side: order.Buy, Amount: 1.2, Price: 490795},
			trip: ordersWsRoundTrip{
				request: ordersWsRequest("amend_order", `"cl_ord_id":"2c6be801-1f53-4f79-a0bb-4ea1c95dfae9","order_qty":1.2,"limit_price":490795`),
				replies: []string{ordersWsReply("amend_order", `{"amend_id":"TTW6PD-RC36L-ZZSWNU","cl_ord_id":"2c6be801-1f53-4f79-a0bb-4ea1c95dfae9"}`)},
			},
			exp: &order.ModifyResponse{ClientOrderID: "2c6be801-1f53-4f79-a0bb-4ea1c95dfae9", Type: order.Limit, Side: order.Buy, Price: 490795, Amount: 1.2},
		},
		{
			name:   "post only price change",
			modify: &order.Modify{OrderID: "OAIYAU-LGI3M-PFM5VW", Type: order.Limit, Side: order.Buy, TimeInForce: order.PostOnly, Price: 61031.3},
			trip: ordersWsRoundTrip{
				request: ordersWsRequest("amend_order", `"order_id":"OAIYAU-LGI3M-PFM5VW","limit_price":61031.3,"post_only":true`),
				replies: []string{ordersWsReply("amend_order", `{"amend_id":"TTW6PD-RC36L-ZZSWNU","order_id":"OAIYAU-LGI3M-PFM5VW"}`)},
			},
			exp: &order.ModifyResponse{OrderID: "OAIYAU-LGI3M-PFM5VW", Type: order.Limit, Side: order.Buy, TimeInForce: order.PostOnly, Price: 61031.3},
		},
		{
			name:   "post only good till cancelled price change",
			modify: &order.Modify{OrderID: "OAIYAU-LGI3M-PFM5VW", Type: order.Limit, Side: order.Buy, TimeInForce: order.GoodTillCancel | order.PostOnly, Price: 61031.3},
			trip: ordersWsRoundTrip{
				request: ordersWsRequest("amend_order", `"order_id":"OAIYAU-LGI3M-PFM5VW","limit_price":61031.3,"post_only":true`),
				replies: []string{ordersWsReply("amend_order", `{"amend_id":"TTW6PD-RC36L-ZZSWNU","order_id":"OAIYAU-LGI3M-PFM5VW"}`)},
			},
			exp: &order.ModifyResponse{OrderID: "OAIYAU-LGI3M-PFM5VW", Type: order.Limit, Side: order.Buy, TimeInForce: order.GoodTillCancel | order.PostOnly, Price: 61031.3},
		},
		{
			name:   "of an unknown trigger price type",
			modify: &order.Modify{OrderID: "OAIYAU-LGI3M-PFM5VW", Type: order.Stop, Side: order.Sell, TriggerPrice: 61000, TriggerPriceType: order.UnknownPriceType},
			trip: ordersWsRoundTrip{
				request: ordersWsRequest("amend_order", `"order_id":"OAIYAU-LGI3M-PFM5VW","trigger_price":61000`),
				replies: []string{ordersWsReply("amend_order", `{"amend_id":"TTW6PD-RC36L-ZZSWNU","order_id":"OAIYAU-LGI3M-PFM5VW"}`)},
			},
			exp: &order.ModifyResponse{OrderID: "OAIYAU-LGI3M-PFM5VW", Type: order.Stop, Side: order.Sell, TriggerPrice: 61000},
		},
		{
			// Kraken takes post_only with a limit price change alone
			name:   "post only quantity change",
			modify: &order.Modify{OrderID: "OAIYAU-LGI3M-PFM5VW", Type: order.Limit, Side: order.Buy, TimeInForce: order.PostOnly, Amount: 1.2},
			trip: ordersWsRoundTrip{
				request: ordersWsRequest("amend_order", `"order_id":"OAIYAU-LGI3M-PFM5VW","order_qty":1.2`),
				replies: []string{ordersWsReply("amend_order", `{"amend_id":"TTW6PD-RC36L-ZZSWNU","order_id":"OAIYAU-LGI3M-PFM5VW"}`)},
			},
			exp: &order.ModifyResponse{OrderID: "OAIYAU-LGI3M-PFM5VW", Type: order.Limit, Side: order.Buy, TimeInForce: order.PostOnly, Amount: 1.2},
		},
	} {
		t.Run("spot "+tc.name+" over the private websocket", func(t *testing.T) {
			t.Parallel()
			ex := newOrdersWsTestExchange(t, tc.trip)
			tc.modify.Exchange, tc.modify.Pair, tc.modify.AssetType = ex.Name, spotTestPair, asset.Spot
			sent := *tc.modify
			resp, err := ex.ModifyOrder(t.Context(), tc.modify)
			require.NoError(t, err, "ModifyOrder must not error")
			tc.exp.Exchange, tc.exp.Pair, tc.exp.AssetType = ex.Name, spotTestPair, asset.Spot
			assert.Equal(t, tc.exp, resp, "ModifyOrder should amend the order over the private websocket")
			assert.Equal(t, &sent, tc.modify, "ModifyOrder should leave the caller's modification as it was")
		})
	}

	t.Run("spot negative trigger price refused before the private websocket", func(t *testing.T) {
		t.Parallel()
		ex := newOrdersWsTestExchange(t)
		_, err := ex.ModifyOrder(t.Context(), &order.Modify{Exchange: ex.Name, Pair: spotTestPair, AssetType: asset.Spot, OrderID: "OAIYAU-LGI3M-PFM5VW", TriggerPrice: -2})
		assert.ErrorIs(t, err, errInvalidOrderPrice, "ModifyOrder should refuse a negative trigger price before sending, as Amend Order does over REST")
	})

	t.Run("spot trailing stop limit offset below the trigger over the private websocket", func(t *testing.T) {
		t.Parallel()
		// Kraken takes a trailing stop limit order's limit price as a signed offset from its trigger price
		ex := newOrdersWsTestExchange(t, ordersWsRoundTrip{
			request: ordersWsRequest("amend_order", `"order_id":"OAIYAU-LGI3M-PFM5VW","limit_price":-150`),
			replies: []string{ordersWsReply("amend_order", `{"amend_id":"TTW6PD-RC36L-ZZSWNU","order_id":"OAIYAU-LGI3M-PFM5VW"}`)},
		})
		modify := &order.Modify{Exchange: ex.Name, Pair: spotTestPair, AssetType: asset.Spot, OrderID: "OAIYAU-LGI3M-PFM5VW", Type: order.TrailingStopLimit, Side: order.Sell, Price: -150}
		sent := *modify
		resp, err := ex.ModifyOrder(t.Context(), modify)
		require.NoError(t, err, "ModifyOrder must send a negative limit price offset")
		assert.Equal(t, &order.ModifyResponse{Exchange: ex.Name, OrderID: "OAIYAU-LGI3M-PFM5VW", Pair: spotTestPair, Type: order.TrailingStopLimit, Side: order.Sell, AssetType: asset.Spot, Price: -150}, resp, "ModifyOrder should return the amendment")
		assert.Equal(t, &sent, modify, "ModifyOrder should leave the caller's modification as it was")
	})

	for _, tc := range []struct {
		name   string
		modify order.Modify
		body   string
	}{
		{"post only price change", order.Modify{Price: 2655.5, TimeInForce: order.PostOnly}, `{"txid":"OHYO67-6LP66-HMQ437","limit_price":"2655.5","post_only":true}`},
		{"post only good till cancelled price change", order.Modify{Price: 2655.5, TimeInForce: order.GoodTillCancel | order.PostOnly}, `{"txid":"OHYO67-6LP66-HMQ437","limit_price":"2655.5","post_only":true}`},
		// Kraken takes post_only with a limit price change alone
		{"post only quantity change", order.Modify{Amount: 8, TimeInForce: order.PostOnly}, `{"txid":"OHYO67-6LP66-HMQ437","order_qty":"8"}`},
	} {
		t.Run("spot "+tc.name+" over REST", func(t *testing.T) {
			t.Parallel()
			ex := newOrdersRequestCheckExchange(t, "/0/private/AmendOrder", tc.body, `{"error":[],"result":{"amend_id":"TTW6PD-RC36L-ZZSWNU"}}`)
			tc.modify.Exchange, tc.modify.Pair, tc.modify.AssetType, tc.modify.OrderID = ex.Name, spotTestPair, asset.Spot, "OHYO67-6LP66-HMQ437"
			_, err := ex.ModifyOrder(t.Context(), &tc.modify)
			require.NoError(t, err, "ModifyOrder must not error")
		})
	}

	t.Run("futures edit failing", func(t *testing.T) {
		t.Parallel()
		ex := newOrdersFailingExchange(t)
		_, err := ex.ModifyOrder(t.Context(), &order.Modify{Exchange: ex.Name, Pair: futuresTestPair, AssetType: asset.Futures, OrderID: "4f1c3a5e-7b2d-4e8f-9a6b-1c2d3e4f5a6b", Price: 81520})
		assert.ErrorIs(t, err, errAPIResponse, "ModifyOrder should return Edit order's error")
	})

	t.Run("spot order rejected over the private websocket", func(t *testing.T) {
		t.Parallel()
		ex := newOrdersWsTestExchange(t, ordersWsRoundTrip{
			request: ordersWsRequest("amend_order", `"order_id":"OZJW0T-MIQ3C-5NATAU","order_qty":1`),
			replies: []string{ordersWsRejection("amend_order", "EOrder:Unknown order")},
		})
		_, err := ex.ModifyOrder(t.Context(), &order.Modify{Exchange: ex.Name, Pair: spotTestPair, AssetType: asset.Spot, OrderID: "OZJW0T-MIQ3C-5NATAU", Amount: 1})
		assert.ErrorIs(t, err, order.ErrOrderNotFound, "ModifyOrder should report an order Kraken does not know as not found")
	})

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		for _, tc := range []struct {
			name   string
			modify *order.Modify
			exp    *order.ModifyResponse
		}{
			{
				name: "spot order by order ID over REST",
				modify: &order.Modify{
					Exchange:      e.Name,
					OrderID:       "OHYO67-6LP66-HMQ437",
					ClientOrderID: "6d1b345e-2821-40e2-ad83-4ecb18a06876",
					Type:          order.Limit,
					Side:          order.Sell,
					AssetType:     asset.Spot,
					Pair:          ordersETHUSDPair,
					Price:         2655.5,
					Amount:        8,
				},
				exp: &order.ModifyResponse{
					Exchange:      e.Name,
					OrderID:       "OHYO67-6LP66-HMQ437",
					ClientOrderID: "6d1b345e-2821-40e2-ad83-4ecb18a06876",
					Pair:          ordersETHUSDPair,
					Type:          order.Limit,
					Side:          order.Sell,
					AssetType:     asset.Spot,
					Price:         2655.5,
					Amount:        8,
				},
			},
			{
				name:   "spot order by client order ID over REST",
				modify: &order.Modify{Exchange: e.Name, ClientOrderID: "gct-stop-market-1", Type: order.StopMarket, Side: order.Sell, AssetType: asset.Spot, Pair: spotTestPair, TriggerPrice: 73500},
				exp: &order.ModifyResponse{
					Exchange:      e.Name,
					ClientOrderID: "gct-stop-market-1",
					Pair:          spotTestPair,
					Type:          order.StopMarket,
					Side:          order.Sell,
					AssetType:     asset.Spot,
					TriggerPrice:  73500,
				},
			},
			{
				name:   "futures order's prices",
				modify: &order.Modify{Exchange: e.Name, ClientOrderID: "gct-stop-3", Type: order.StopLimit, Side: order.Sell, AssetType: asset.Futures, Pair: futuresTestPair, Price: 79000, TriggerPrice: 79100},
				exp: &order.ModifyResponse{
					Exchange:        e.Name,
					ClientOrderID:   "gct-stop-3",
					Pair:            futuresTestPair,
					Type:            order.StopLimit,
					Side:            order.Sell,
					AssetType:       asset.Futures,
					Price:           79000,
					Amount:          0.0005,
					TriggerPrice:    79100,
					ExecutedAmount:  0.0002,
					RemainingAmount: 0.0003,
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				sent := *tc.modify
				resp, err := e.ModifyOrder(t.Context(), tc.modify)
				require.NoError(t, err, "ModifyOrder must not error")
				assert.Equal(t, &sent, tc.modify, "ModifyOrder should leave the caller's modification as it was")
				if !mockTests || e.HTTPRecording {
					assert.Equal(t, tc.exp.ClientOrderID, resp.ClientOrderID, "ModifyOrder should return the modified order's client order ID")
					return
				}
				assert.Equal(t, tc.exp, resp, "ModifyOrder should return the modification")
			})
		}
		if !mockTests || e.HTTPRecording {
			return
		}
		t.Run("spot order Kraken does not know over REST", func(t *testing.T) {
			t.Parallel()
			_, err := e.ModifyOrder(t.Context(), &order.Modify{Exchange: e.Name, Pair: spotTestPair, AssetType: asset.Spot, OrderID: "OZJW0T-MIQ3C-5NATAU", Amount: 1})
			assert.ErrorIs(t, err, order.ErrOrderNotFound, "ModifyOrder should report an order Kraken does not know as not found")
		})
		t.Run("futures edit Kraken refuses", func(t *testing.T) {
			t.Parallel()
			_, err := e.ModifyOrder(t.Context(), &order.Modify{Exchange: e.Name, Pair: futuresTestPair, AssetType: asset.Futures, OrderID: "4d75883e-9327-4827-9256-023fc4b50f35", Price: 81600})
			require.ErrorIs(t, err, errOrderEditFailed, "ModifyOrder must report an edit Kraken refused as failed")
			assert.ErrorContains(t, err, "orderForEditNotFound", "the error should carry Kraken's status")
		})
	})

	t.Run("unsupported fields", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(_ http.ResponseWriter, r *http.Request) {
			assert.Failf(t, "no order should be edited", "%s", r.URL.Path)
		})
		wsEx := newHTTPTestExchange(t, func(_ http.ResponseWriter, r *http.Request) {
			assert.Failf(t, "no order should be edited", "%s", r.URL.Path)
		})
		// Without round trips the mock fails the test on any websocket request
		useOrdersTestWebsocket(t, wsEx)
		refuses := func(t *testing.T, name string, m order.Modify, exp error) {
			t.Helper()
			// The refusals share ex, wsEx and m in order, so each also checks that a call keeps nothing from the last
			t.Run(name, func(t *testing.T) {
				for _, a := range []asset.Item{asset.Spot, asset.Futures} {
					t.Run(a.String(), func(t *testing.T) {
						for _, kind := range []struct {
							orderType order.Type
							side      order.Side
							tif       order.TimeInForce
							trigger   order.PriceType
						}{
							{orderType: order.Limit, side: order.Buy},
							{orderType: order.Limit, side: order.Sell, tif: order.GoodTillCancel},
							{orderType: order.StopLimit, side: order.Sell, trigger: order.MarkPrice},
							{orderType: order.Stop, side: order.Buy, tif: order.GoodTillCancel, trigger: order.IndexPrice},
						} {
							t.Run(kind.side.String()+" "+kind.orderType.String(), func(t *testing.T) {
								m.Exchange, m.AssetType, m.OrderID, m.Pair, m.Type, m.Side, m.Amount = ex.Name, a, "OQCLML-BW3P3-BUCMWZ", spotTestPair, kind.orderType, kind.side, 0.5
								m.TimeInForce, m.TriggerPriceType, m.Price, m.TriggerPrice = kind.tif, kind.trigger, 0, 0
								if kind.orderType.Is(order.Limit) {
									m.Price = 80000
								}
								if kind.orderType.Is(order.Stop) {
									m.TriggerPrice = 90000
								}
								if a == asset.Futures {
									m.OrderID, m.Pair = "4f1c3a5e-7b2d-4e8f-9a6b-1c2d3e4f5a6b", futuresTestPair
								}
								_, err := ex.ModifyOrder(t.Context(), &m)
								assert.ErrorIsf(t, err, exp, "ModifyOrder should refuse %s for a %s %s %s order rather than edit it without", name, a, kind.side, kind.orderType)
								if a == asset.Spot {
									m.Exchange = wsEx.Name
									_, err = wsEx.ModifyOrder(t.Context(), &m)
									assert.ErrorIsf(t, err, exp, "ModifyOrder should refuse %s for a spot %s %s order over the private websocket rather than amend it without", name, kind.side, kind.orderType)
								}
							})
						}
					})
				}
			})
		}
		refuses(t, "a risk management mode", order.Modify{RiskManagementModes: order.RiskManagementModes{Mode: "full"}}, errRiskManagementUnsupported)
		refuses(t, "a slippage tolerance", order.Modify{SlippageTolerance: 0.0001}, errSlippageUnsupported)
		refuses(t, "a negative slippage tolerance", order.Modify{SlippageTolerance: -0.0001}, errSlippageUnsupported)
		refuses(t, "the smallest slippage tolerance", order.Modify{SlippageTolerance: math.SmallestNonzeroFloat64}, errSlippageUnsupported)
		refuses(t, "a new client order ID", order.Modify{NewClientOrderID: "gct-new-1"}, errNewClientOrderIDUnsupported)
		refuses(t, "a new client order ID the same as the order's", order.Modify{ClientOrderID: "gct-limit-1", NewClientOrderID: "gct-limit-1"}, errNewClientOrderIDUnsupported)
		// refuses gives each edit its order type's trigger price type, so these give their own
		t.Run("a trigger on another price than the last", func(t *testing.T) {
			// The cases share ex and wsEx in order, so each also checks that a call keeps nothing from the last
			for _, tc := range []struct {
				name string
				m    order.Modify
			}{
				{name: "spot edit of the trigger price, to the index price", m: order.Modify{AssetType: asset.Spot, Pair: spotTestPair, OrderID: "OQCLML-BW3P3-BUCMWZ", TriggerPrice: 70000, TriggerPriceType: order.IndexPrice}},
				{name: "spot edit of the amount alone, to the mark price", m: order.Modify{AssetType: asset.Spot, Pair: spotTestPair, OrderID: "OQCLML-BW3P3-BUCMWZ", Amount: 0.5, TriggerPriceType: order.MarkPrice}},
				{name: "futures edit of the trigger price, to the mark price", m: order.Modify{AssetType: asset.Futures, Pair: futuresTestPair, OrderID: "4f1c3a5e-7b2d-4e8f-9a6b-1c2d3e4f5a6b", TriggerPrice: 70000, TriggerPriceType: order.MarkPrice}},
				{name: "futures edit of the amount alone, to more than one price", m: order.Modify{AssetType: asset.Futures, Pair: futuresTestPair, OrderID: "4f1c3a5e-7b2d-4e8f-9a6b-1c2d3e4f5a6b", Amount: 0.5, TriggerPriceType: order.IndexPrice | order.MarkPrice}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					m := tc.m
					m.Exchange = ex.Name
					_, err := ex.ModifyOrder(t.Context(), &m)
					assert.ErrorIs(t, err, errTriggerPriceTypeUnsupported, "ModifyOrder should refuse a trigger price type rather than edit the order without it")
					if m.AssetType == asset.Spot {
						m.Exchange = wsEx.Name
						_, err = wsEx.ModifyOrder(t.Context(), &m)
						assert.ErrorIs(t, err, errTriggerPriceTypeUnsupported, "ModifyOrder should refuse a trigger price type over the private websocket rather than amend the order without it")
					}
				})
			}
		})
		// refuses gives each edit an order ID and an amount, which these edits leave out
		t.Run("a new client order ID on an edit of the price alone, or naming the order by its client order ID", func(t *testing.T) {
			// The cases share ex, wsEx and ctx in order, so each also checks that a call keeps nothing from the last
			ctx := t.Context()
			for _, tc := range []struct {
				name string
				m    order.Modify
			}{
				{name: "spot edit of the price alone", m: order.Modify{AssetType: asset.Spot, Pair: spotTestPair, OrderID: "OQCLML-BW3P3-BUCMWZ", Price: 80000}},
				{name: "spot edit naming the order by its client order ID", m: order.Modify{AssetType: asset.Spot, Pair: spotTestPair, ClientOrderID: "gct-limit-1", Amount: 0.5}},
				{name: "futures edit of the price alone", m: order.Modify{AssetType: asset.Futures, Pair: futuresTestPair, OrderID: "4f1c3a5e-7b2d-4e8f-9a6b-1c2d3e4f5a6b", Price: 80000}},
				{name: "futures edit naming the order by its client order ID", m: order.Modify{AssetType: asset.Futures, Pair: futuresTestPair, ClientOrderID: "gct-limit-1", Amount: 0.5}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					m := tc.m
					m.NewClientOrderID = "gct-new-1"
					m.Exchange = ex.Name
					_, err := ex.ModifyOrder(ctx, &m)
					assert.ErrorIsf(t, err, errNewClientOrderIDUnsupported, "ModifyOrder should refuse a new client order ID for %+v rather than edit the order without", m)
					if m.AssetType == asset.Spot {
						m.Exchange = wsEx.Name
						_, err = wsEx.ModifyOrder(ctx, &m)
						assert.ErrorIsf(t, err, errNewClientOrderIDUnsupported, "ModifyOrder should refuse a new client order ID for %+v over the private websocket rather than amend the order without", m)
					}
				})
			}
		})
		// Each field of a take profit, stop loss or stop entry asks for one, set alone
		for _, kind := range []struct {
			name string
			of   func(*order.RiskManagementModes) *order.RiskManagement
		}{
			{name: "take profit", of: func(m *order.RiskManagementModes) *order.RiskManagement { return &m.TakeProfit }},
			{name: "stop loss", of: func(m *order.RiskManagementModes) *order.RiskManagement { return &m.StopLoss }},
			{name: "stop entry", of: func(m *order.RiskManagementModes) *order.RiskManagement { return &m.StopEntry }},
		} {
			for _, field := range []struct {
				name string
				set  func(*order.RiskManagement)
			}{
				{name: "enabled flag", set: func(r *order.RiskManagement) { r.Enabled = true }},
				{name: "trigger price type", set: func(r *order.RiskManagement) { r.TriggerPriceType = order.MarkPrice }},
				{name: "price", set: func(r *order.RiskManagement) { r.Price = 70000 }},
				{name: "limit price", set: func(r *order.RiskManagement) { r.LimitPrice = 69000 }},
				{name: "order type", set: func(r *order.RiskManagement) { r.OrderType = order.Market }},
			} {
				var modes order.RiskManagementModes
				field.set(kind.of(&modes))
				refuses(t, "a "+kind.name+"'s "+field.name, order.Modify{RiskManagementModes: modes}, errRiskManagementUnsupported)
			}
		}
	})

	t.Run("futures total size", func(t *testing.T) {
		t.Parallel()
		reply := `{"editStatus":{"cliOrdId":"gct-limit-1","orderEvents":[{"new":{"algoId":"gct-algo-1","cliOrdId":"gct-limit-1","filled":0.0002,` +
			`"lastUpdateTimestamp":"2026-10-09T08:19:58.730Z","limitPrice":81520,"orderId":"4f1c3a5e-7b2d-4e8f-9a6b-1c2d3e4f5a6b","quantity":0.0006,"reduceOnly":true,` +
			`"side":"buy","symbol":"PF_XBTUSD","timestamp":"2026-10-09T08:15:30.412Z","type":"lmt"},"old":{"algoId":"gct-algo-1","cliOrdId":"gct-limit-1","filled":0.0002,` +
			`"lastUpdateTimestamp":"2026-10-09T08:15:30.413Z","limitPrice":81500,"orderId":"4f1c3a5e-7b2d-4e8f-9a6b-1c2d3e4f5a6b","quantity":0.0004,"reduceOnly":true,` +
			`"side":"buy","symbol":"PF_XBTUSD","timestamp":"2026-10-09T08:15:30.412Z","type":"lmt"},"reducedQuantity":null,"type":"EDIT"}],` +
			`"orderId":"4f1c3a5e-7b2d-4e8f-9a6b-1c2d3e4f5a6b","receivedTime":"2026-10-09T08:19:58.729Z","status":"edited"},"result":"success","serverTime":"2026-10-09T08:19:58.735Z"}`
		for _, tc := range []struct {
			status      string
			err, notErr error
		}{
			{status: "edited"},
			// The edit filled the order in full
			{status: "filled"},
			// The edit made the order immediate or cancel, and what did not fill was removed
			{status: "iocWouldNotExecute", err: errOrderEditImmediateOrCancel, notErr: errOrderEditFailed},
			// Kraken documents every other status as an edit it did not apply
			{status: "invalidSize", err: errOrderEditFailed, notErr: errOrderEditImmediateOrCancel},
			{status: "invalidPrice", err: errOrderEditFailed, notErr: errOrderEditImmediateOrCancel},
			{status: "insufficientAvailableFunds", err: errOrderEditFailed, notErr: errOrderEditImmediateOrCancel},
			{status: "selfFill", err: errOrderEditFailed, notErr: errOrderEditImmediateOrCancel},
			{status: "tooManySmallOrders", err: errOrderEditFailed, notErr: errOrderEditImmediateOrCancel},
			{status: "outsidePriceCollar", err: errOrderEditFailed, notErr: errOrderEditImmediateOrCancel},
			{status: "postWouldExecute", err: errOrderEditFailed, notErr: errOrderEditImmediateOrCancel},
			{status: "wouldNotReducePosition", err: errOrderEditFailed, notErr: errOrderEditImmediateOrCancel},
			{status: "orderForEditNotFound", err: errOrderEditFailed, notErr: errOrderEditImmediateOrCancel},
			{status: "orderForEditNotAStop", err: errOrderEditFailed, notErr: errOrderEditImmediateOrCancel},
			{status: "editAlreadyHeld", err: errOrderEditFailed, notErr: errOrderEditImmediateOrCancel},
		} {
			t.Run(tc.status, func(t *testing.T) {
				t.Parallel()
				ex := newOrdersRequestCheckExchange(t, "/derivatives/api/v3/editorder",
					"limitPrice=81520&orderId=4f1c3a5e-7b2d-4e8f-9a6b-1c2d3e4f5a6b&qtyMode=ABSOLUTE&size=0.0006",
					strings.Replace(reply, `"status":"edited"`, `"status":"`+tc.status+`"`, 1))
				resp, err := ex.ModifyOrder(t.Context(), &order.Modify{
					Exchange:      ex.Name,
					OrderID:       "4f1c3a5e-7b2d-4e8f-9a6b-1c2d3e4f5a6b",
					ClientOrderID: "gct-limit-1",
					Type:          order.Limit,
					Side:          order.Buy,
					AssetType:     asset.Futures,
					Pair:          futuresTestPair,
					Price:         81520,
					Amount:        0.0006,
				})
				if tc.err != nil {
					require.ErrorIs(t, err, tc.err, "ModifyOrder must report what Kraken's status says of the edit")
					assert.NotErrorIs(t, err, tc.notErr, "ModifyOrder should not report the edit as another status would")
					assert.ErrorContains(t, err, tc.status, "the error should carry Kraken's status")
					assert.Nil(t, resp, "ModifyOrder should return no modification with its error")
					return
				}
				require.NoError(t, err, "ModifyOrder must not error")
				exp := &order.ModifyResponse{
					Exchange:      ex.Name,
					OrderID:       "4f1c3a5e-7b2d-4e8f-9a6b-1c2d3e4f5a6b",
					ClientOrderID: "gct-limit-1",
					Pair:          futuresTestPair,
					Type:          order.Limit,
					Side:          order.Buy,
					AssetType:     asset.Futures,
					Price:         81520,
					Amount:        0.0006,
				}
				// An edit that filled the order is reported filled, and an edited order's sizes are the edited order's
				if tc.status == "filled" {
					exp.Status, exp.ExecutedAmount = order.Filled, 0.0006
				} else {
					exp.ExecutedAmount, exp.RemainingAmount = 0.0002, 0.0004
				}
				assert.Equal(t, exp, resp, "ModifyOrder should set the futures order's total size, as a spot amend does, and return what has executed and what remains of it")
			})
		}
	})
}

func TestClientOrderIDWithoutOrderID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, orderID, clientOrderID, exp string
	}{
		{"both identifiers", "OHYO67-6LP66-HMQ437", "6d1b345e-2821-40e2-ad83-4ecb18a06876", ""},
		{"an order ID alone", "OHYO67-6LP66-HMQ437", "", ""},
		{"a client order ID alone", "", "6d1b345e-2821-40e2-ad83-4ecb18a06876", "6d1b345e-2821-40e2-ad83-4ecb18a06876"},
		{"neither identifier", "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, clientOrderIDWithoutOrderID(tc.orderID, tc.clientOrderID), "clientOrderIDWithoutOrderID should send %q for order ID %q and client order ID %q", tc.exp, tc.orderID, tc.clientOrderID)
		})
	}
}

// newRESTCancelTestExchange returns an exchange whose REST requests handler serves, with its websocket connected over the
// public connection alone and allowed authenticated use, as it is while its private connection is down, so spot orders
// are cancelled over REST and read once cancelled
func newRESTCancelTestExchange(t *testing.T, handler http.HandlerFunc) *Exchange {
	t.Helper()
	ex := newHTTPTestExchange(t, handler)
	seedTestAssetNames(ex)
	connectTestWebsocket(t, ex, wsPublicConnection, func(testing.TB, []byte, *gws.Conn) error { return nil })
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	ex.spotOrders.interval = time.Millisecond
	return ex
}

// newConnectingRESTCancelTestExchange returns an exchange as newRESTCancelTestExchange does, but with its websocket still
// connecting until the test ends, as it is through a reconnection
func newConnectingRESTCancelTestExchange(t *testing.T, handler http.HandlerFunc) *Exchange {
	t.Helper()
	ex := newHTTPTestExchange(t, handler)
	connectHeldWebsocket(t, ex)
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	ex.spotOrders.interval = time.Millisecond
	return ex
}

func TestCancelOrder(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, e.CancelOrder(t.Context(), nil), order.ErrCancelOrderIsNil, "CancelOrder must reject a nil cancellation")
	err := e.CancelOrder(t.Context(), &order.Cancel{Exchange: e.Name, AssetType: asset.Spot, Pair: spotTestPair})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CancelOrder must reject a cancellation without an order identifier")
	err = e.CancelOrder(t.Context(), &order.Cancel{Exchange: e.Name, AssetType: asset.Margin, Pair: spotTestPair, OrderID: "OYVGEW-VYV5B-UUEXSK"})
	require.ErrorIs(t, err, asset.ErrNotSupported, "CancelOrder must reject an unsupported asset")

	for _, tc := range []struct {
		name   string
		cancel *order.Cancel
		trip   ordersWsRoundTrip
		err    error
	}{
		{
			name:   "by order ID",
			cancel: &order.Cancel{OrderID: "OM5CRX-N2HAL-GFGWE9", ClientOrderID: "6d1b345e-2821-40e2-ad83-4ecb18a06876"},
			trip: ordersWsRoundTrip{
				request: ordersWsRequest("cancel_order", `"order_id":["OM5CRX-N2HAL-GFGWE9"]`),
				replies: []string{ordersWsReply("cancel_order", `{"order_id":"OM5CRX-N2HAL-GFGWE9","cl_ord_id":"6d1b345e-2821-40e2-ad83-4ecb18a06876"}`)},
			},
		},
		{
			name:   "by client order ID",
			cancel: &order.Cancel{ClientOrderID: "6d1b345e-2821-40e2-ad83-4ecb18a06876"},
			trip: ordersWsRoundTrip{
				request: ordersWsRequest("cancel_order", `"cl_ord_id":["6d1b345e-2821-40e2-ad83-4ecb18a06876"]`),
				replies: []string{ordersWsReply("cancel_order", `{"order_id":"OLUMT4-UTEGU-ZYM7E9","cl_ord_id":"6d1b345e-2821-40e2-ad83-4ecb18a06876"}`)},
			},
		},
		{
			name:   "Kraken does not know",
			cancel: &order.Cancel{OrderID: "OZJW0T-MIQ3C-5NATAU"},
			trip: ordersWsRoundTrip{
				request: ordersWsRequest("cancel_order", `"order_id":["OZJW0T-MIQ3C-5NATAU"]`),
				replies: []string{ordersWsRejection("cancel_order", "EOrder:Unknown order")},
			},
			err: order.ErrOrderNotFound,
		},
	} {
		t.Run("spot order "+tc.name+" over the private websocket", func(t *testing.T) {
			t.Parallel()
			ex := newOrdersWsTestExchange(t, tc.trip)
			tc.cancel.Exchange, tc.cancel.AssetType, tc.cancel.Pair = ex.Name, asset.Spot, spotTestPair
			err := ex.CancelOrder(t.Context(), tc.cancel)
			if tc.err == nil {
				assert.NoError(t, err, "CancelOrder should cancel the order")
				return
			}
			assert.ErrorIs(t, err, tc.err, "CancelOrder should return the cancellation's error")
		})
	}

	t.Run("spot cancellation failing over the private websocket", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/0/private/GetWebSocketsToken", r.URL.Path, "only the websocket token should be requested")
			_, _ = w.Write([]byte(`{"error":["EAPI:Invalid key"]}`))
		})
		useOrdersTestWebsocket(t, ex)
		ex.wsToken = heldWebsocketToken{}
		err := ex.CancelOrder(t.Context(), &order.Cancel{Exchange: ex.Name, AssetType: asset.Spot, Pair: spotTestPair, OrderID: "OM5CRX-N2HAL-GFGWE9"})
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "CancelOrder should return the request's error")
	})

	t.Run("futures cancellation failing", func(t *testing.T) {
		t.Parallel()
		ex := newOrdersFailingExchange(t)
		err := ex.CancelOrder(t.Context(), &order.Cancel{Exchange: ex.Name, AssetType: asset.Futures, Pair: futuresTestPair, OrderID: "e7f8a9b0-c1d2-4e3f-8a4b-5c6d7e8f9a0b"})
		assert.ErrorIs(t, err, errAPIResponse, "CancelOrder should return Cancel order's error")
	})

	t.Run("spot order cancelled over REST read for its totals", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name        string
			cancel      order.Cancel
			cancelReply string
			err         error
			connecting  bool
			down        bool
			read        bool
		}{
			{name: "by order ID", cancel: order.Cancel{OrderID: finishedSpotOrderID}, read: true},
			{name: "by order ID while the websocket is not connected", cancel: order.Cancel{OrderID: finishedSpotOrderID}, down: true},
			{name: "by order ID while the websocket is still connecting", cancel: order.Cancel{OrderID: finishedSpotOrderID}, connecting: true, read: true},
			{name: "by order ID with a client order ID", cancel: order.Cancel{OrderID: finishedSpotOrderID, ClientOrderID: "6d1b345e-2821-40e2-ad83-4ecb18a06876"}, read: true},
			{name: "by client order ID", cancel: order.Cancel{ClientOrderID: "6d1b345e-2821-40e2-ad83-4ecb18a06876"}},
			{name: "Kraken refusing to cancel it", cancel: order.Cancel{OrderID: finishedSpotOrderID}, cancelReply: `{"error":["EOrder:Unknown order"]}`, err: order.ErrOrderNotFound},
			{name: "Kraken cancelling none", cancel: order.Cancel{OrderID: finishedSpotOrderID}, cancelReply: `{"error":[],"result":{"count":0}}`, err: order.ErrCancelFailed},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var cancels, reads atomic.Int32
				newExchange := newRESTCancelTestExchange
				switch {
				case tc.connecting:
					newExchange = newConnectingRESTCancelTestExchange
				case tc.down:
					newExchange = newHTTPTestExchange
				}
				ex := newExchange(t, func(w http.ResponseWriter, r *http.Request) {
					_ = tradingRequestBody(t, r)
					switch r.URL.Path {
					case "/0/private/CancelOrder":
						cancels.Add(1)
						_, _ = w.Write([]byte(cmp.Or(tc.cancelReply, `{"error":[],"result":{"count":1}}`)))
					case "/0/private/QueryOrders":
						reads.Add(1)
						_, _ = w.Write([]byte(queryOrdersReply(t, "canceled", 4, 0.2766)))
					default:
						assert.Failf(t, "only Cancel Order and Query Orders Info should be called", "%s", r.URL.Path)
					}
				})
				tc.cancel.Exchange, tc.cancel.AssetType, tc.cancel.Pair = ex.Name, asset.Spot, spotTestPair
				require.ErrorIs(t, ex.CancelOrder(t.Context(), &tc.cancel), tc.err, "CancelOrder must return the cancellation's error")
				assert.EqualValues(t, 1, cancels.Load(), "CancelOrder should call Cancel Order once")
				assert.Equal(t, tc.read || tc.down, ex.finishedSpotOrders.Contains(finishedSpotOrderID), "CancelOrder should remember only an order Kraken cancelled by its ID")
				if !tc.read {
					ex.spotOrders.mu.Lock()
					defer ex.spotOrders.mu.Unlock()
					assert.Empty(t, ex.spotOrders.accounts, "CancelOrder should ask for no read of the order")
					return
				}
				var fee float64
				assert.Eventually(t, func() bool {
					for _, payload := range relayed(ex) {
						if d, ok := payload.(*order.Detail); ok && d.OrderID == finishedSpotOrderID {
							fee = d.Fee
						}
					}
					return fee != 0
				}, testOperationTimeout, time.Millisecond, "the read should relay the cancelled order")
				assert.Equal(t, 0.2766, fee, "the read should relay the order's fee")
				assert.EqualValues(t, 1, reads.Load(), "the order should be read once")
			})
		}
	})

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		for _, tc := range []struct {
			name   string
			cancel *order.Cancel
			err    error
		}{
			{"spot order by order ID over REST", &order.Cancel{AssetType: asset.Spot, Pair: spotTestPair, OrderID: "OYVGEW-VYV5B-UUEXSK", ClientOrderID: "6d1b345e-2821-40e2-ad83-4ecb18a06876"}, nil},
			{"spot order by client order ID over REST", &order.Cancel{AssetType: asset.Spot, Pair: spotTestPair, ClientOrderID: "6d1b345e-2821-40e2-ad83-4ecb18a06876"}, nil},
			{"spot order Kraken does not know over REST", &order.Cancel{AssetType: asset.Spot, Pair: spotTestPair, OrderID: "OZJW0T-MIQ3C-5NATAU"}, order.ErrOrderNotFound},
			{"futures order by order ID", &order.Cancel{AssetType: asset.Futures, Pair: futuresTestPair, OrderID: "e7f8a9b0-c1d2-4e3f-8a4b-5c6d7e8f9a0b", ClientOrderID: "gct-batch-1"}, nil},
			{"futures order by client order ID", &order.Cancel{AssetType: asset.Futures, Pair: futuresTestPair, ClientOrderID: "gct-stop-1"}, nil},
			{"futures order Kraken does not find", &order.Cancel{AssetType: asset.Futures, Pair: futuresTestPair, OrderID: "9ac37735-a838-4323-9dd2-5c672bd97b54"}, order.ErrOrderNotFound},
			{"futures order already filled", &order.Cancel{AssetType: asset.Futures, Pair: futuresTestPair, OrderID: "d31f46d3-c3c1-4411-ab5d-a6b1e81ea6c9"}, order.ErrCancelFailed},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				tc.cancel.Exchange = e.Name
				err := e.CancelOrder(t.Context(), tc.cancel)
				if tc.err == nil || !mockTests {
					assert.NoError(t, err, "CancelOrder should cancel the order")
					return
				}
				assert.ErrorIs(t, err, tc.err, "CancelOrder should return the cancellation's error")
			})
		}
	})
}

func TestFuturesCancelStatusError(t *testing.T) {
	t.Parallel()
	assert.NoError(t, futuresCancelStatusError("cancelled"), "futuresCancelStatusError should accept a cancelled order")
	assert.ErrorIs(t, futuresCancelStatusError("notFound"), order.ErrOrderNotFound, "futuresCancelStatusError should report an order Kraken did not find as not found")
	err := futuresCancelStatusError("filled")
	require.ErrorIs(t, err, order.ErrCancelFailed, "futuresCancelStatusError must report a filled order as not cancelled")
	assert.ErrorContains(t, err, "filled", "the error should carry Kraken's status")
}

func TestCancelBatchOrders(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		cancels []order.Cancel
		err     error
	}{
		{"an order without an identifier", []order.Cancel{{AssetType: asset.Spot, Pair: spotTestPair}}, order.ErrOrderIDNotSet},
		{"an order identified by its client order ID alone", []order.Cancel{{AssetType: asset.Spot, Pair: spotTestPair, ClientOrderID: "6d1b345e-2821-40e2-ad83-4ecb18a06876"}}, order.ErrOrderIDNotSet},
		{
			name: "an unsupported asset after a valid order",
			cancels: []order.Cancel{
				{AssetType: asset.Spot, Pair: spotTestPair, OrderID: "OP5V2Y-RYKVL-ET3V3B"},
				{AssetType: asset.Margin, Pair: spotTestPair, OrderID: "OP5V2Y-7YKVL-ET3V3B"},
			},
			err: asset.ErrNotSupported,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := e.CancelBatchOrders(t.Context(), tc.cancels)
			assert.ErrorIsf(t, err, tc.err, "CancelBatchOrders should reject %s before cancelling any order", tc.name)
		})
	}

	t.Run("spot orders over the private websocket", func(t *testing.T) {
		t.Parallel()
		ex := newRouteTestExchange(t, map[string][]byte{"/0/private/QueryOrders": []byte(`{"error":[],"result":{"OM5CRX-N2HAL-GFGWE9":{"status":"canceled"}}}`)})
		useOrdersTestWebsocket(
			t, ex,
			ordersWsRoundTrip{
				request: ordersWsRequest("batch_cancel", `"orders":["OM5CRX-N2HAL-GFGWE9","OZJW0T-MIQ3C-5NATAU"]`),
				replies: []string{ordersWsReply("batch_cancel", `{"count":1}`)},
			},
			ordersWsRoundTrip{
				request: ordersWsRequest("cancel_order", `"order_id":["OZJW0T-MIQ3C-5NATAU"]`),
				replies: []string{ordersWsRejection("cancel_order", "EOrder:Unknown order")},
			},
		)
		resp, err := ex.CancelBatchOrders(t.Context(), []order.Cancel{
			{Exchange: ex.Name, AssetType: asset.Spot, Pair: spotTestPair, OrderID: "OM5CRX-N2HAL-GFGWE9"},
			{Exchange: ex.Name, AssetType: asset.Spot, Pair: spotTestPair, OrderID: "OZJW0T-MIQ3C-5NATAU"},
		})
		require.NoError(t, err, "CancelBatchOrders must not error")
		exp := &order.CancelBatchResponse{Status: map[string]string{
			"OM5CRX-N2HAL-GFGWE9": order.Cancelled.String(),
			"OZJW0T-MIQ3C-5NATAU": "API error response: EOrder:Unknown order",
		}}
		assert.Equal(t, exp, resp, "CancelBatchOrders should report each order's outcome")
	})

	t.Run("spot orders over the private websocket, the request for the last failing", func(t *testing.T) {
		t.Parallel()
		const batched, alsoBatched, last = "OM5CRX-N2HAL-GFGWE9", "OP5V2Y-RYKVL-ET3V3B", "OZJW0T-MIQ3C-5NATAU"
		var ex *Exchange
		ex = newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/0/private/QueryOrders" {
				// Without a token, the request after the lookup asks for another
				ex.wsTokenMu.Lock()
				ex.wsToken = heldWebsocketToken{}
				ex.wsTokenMu.Unlock()
				_, _ = w.Write([]byte(`{"error":[],"result":{"` + batched + `":{"status":"canceled"},"` + alsoBatched + `":{"status":"canceled"},"` + last + `":{"status":"open"}}}`))
				return
			}
			assert.Equal(t, "/0/private/GetWebSocketsToken", r.URL.Path, "only the orders' statuses and a websocket token should be requested")
			_, _ = w.Write([]byte(`{"error":["EAPI:Invalid key"]}`))
		})
		useOrdersTestWebsocket(t, ex, ordersWsRoundTrip{
			request: ordersWsRequest("batch_cancel", `"orders":["`+batched+`","`+alsoBatched+`","`+last+`"]`),
			replies: []string{ordersWsReply("batch_cancel", `{"count":2}`)},
		})
		resp, err := ex.CancelBatchOrders(t.Context(), []order.Cancel{
			{Exchange: ex.Name, AssetType: asset.Spot, Pair: spotTestPair, OrderID: batched},
			{Exchange: ex.Name, AssetType: asset.Spot, Pair: spotTestPair, OrderID: alsoBatched},
			{Exchange: ex.Name, AssetType: asset.Spot, Pair: spotTestPair, OrderID: last},
		})
		require.ErrorIs(t, err, request.ErrAuthRequestFailed, "CancelBatchOrders must return the error of the request that failed")
		require.NotNil(t, resp, "CancelBatchOrders must return the outcomes it has with the error")
		assert.Equal(t, map[string]string{batched: order.Cancelled.String(), alsoBatched: order.Cancelled.String()}, resp.Status, "CancelBatchOrders should report the orders cancelled before the request that failed")
	})

	t.Run("spot orders over the private websocket replied to in any order", func(t *testing.T) {
		t.Parallel()
		// Kraken's replies follow no set order, and only a cancellation's reply names its order
		const a, b, c = "OM5CRX-N2HAL-GFGWE9", "OZJW0T-MIQ3C-5NATAU", "OAIYAU-LGI3M-PFM5VW"
		unknown, internal := "API error response: EOrder:Unknown order", "API error response: EGeneral:Internal error"
		for _, tc := range []struct {
			name    string
			ids     []string
			replies []string
			exp     map[string]string
		}{
			{
				name:    "a rejection first",
				ids:     []string{a, b},
				replies: []string{ordersWsRejection("cancel_order", "EOrder:Unknown order"), ordersWsReply("cancel_order", `{"order_id":"`+a+`"}`)},
				exp:     map[string]string{a: order.Cancelled.String(), b: unknown},
			},
			{
				name: "rejections alone",
				ids:  []string{a, b, c},
				replies: []string{
					ordersWsRejection("cancel_order", "EOrder:Unknown order"), ordersWsRejection("cancel_order", "EOrder:Unknown order"),
					ordersWsRejection("cancel_order", "EGeneral:Internal error"),
				},
				exp: map[string]string{a: unknown + "; " + internal, b: unknown + "; " + internal, c: unknown + "; " + internal},
			},
			{
				name:    "a success naming no order",
				ids:     []string{a, b},
				replies: []string{ordersWsReply("cancel_order", `{}`), ordersWsReply("cancel_order", `{"order_id":"`+a+`"}`)},
				exp:     map[string]string{a: order.Cancelled.String(), b: order.ErrCancelFailed.Error() + ": no reply named the order"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ids, err := json.Marshal(tc.ids)
				require.NoErrorf(t, err, "Marshal must not error for %s", tc.name)
				// The batch cancels none of the orders, which leaves each to be cancelled on its own
				ex := newRouteTestExchange(t, map[string][]byte{"/0/private/QueryOrders": []byte(`{"error":[],"result":{}}`)})
				useOrdersTestWebsocket(
					t, ex,
					ordersWsRoundTrip{request: ordersWsRequest("batch_cancel", `"orders":`+string(ids)), replies: []string{ordersWsReply("batch_cancel", `{"count":0}`)}},
					ordersWsRoundTrip{request: ordersWsRequest("cancel_order", `"order_id":`+string(ids)), replies: tc.replies},
				)
				cancels := make([]order.Cancel, len(tc.ids))
				for i, id := range tc.ids {
					cancels[i] = order.Cancel{Exchange: ex.Name, AssetType: asset.Spot, Pair: spotTestPair, OrderID: id}
				}
				resp, err := ex.CancelBatchOrders(t.Context(), cancels)
				require.NoErrorf(t, err, "CancelBatchOrders must not error for %s", tc.name)
				assert.Equalf(t, tc.exp, resp.Status, "CancelBatchOrders should report each order's outcome for %s", tc.name)
			})
		}
	})

	t.Run("futures batch reporting some orders", func(t *testing.T) {
		t.Parallel()
		// The reply reports the first order as cancelled and the second as not found, and leaves out the third
		ex := newOrdersRequestCheckExchange(t, "/derivatives/api/v3/batchorder",
			url.Values{"json": {`{"batchOrder":[{"order":"cancel","order_id":"e7f8a9b0-c1d2-4e3f-8a4b-5c6d7e8f9a0b"},` +
				`{"order":"cancel","order_id":"9ac37735-a838-4323-9dd2-5c672bd97b54"},{"order":"cancel","order_id":"d31f46d3-c3c1-4411-ab5d-a6b1e81ea6c9"}]}`}}.Encode(),
			`{"batchStatus":[{"order_id":"e7f8a9b0-c1d2-4e3f-8a4b-5c6d7e8f9a0b","orderEvents":[],"status":"cancelled"},`+
				`{"order_id":"9ac37735-a838-4323-9dd2-5c672bd97b54","orderEvents":[],"status":"notFound"}],"result":"success","serverTime":"2026-10-09T08:42:00.003Z"}`)
		resp, err := ex.CancelBatchOrders(t.Context(), []order.Cancel{
			{Exchange: ex.Name, AssetType: asset.Futures, Pair: futuresTestPair, OrderID: "e7f8a9b0-c1d2-4e3f-8a4b-5c6d7e8f9a0b"},
			{Exchange: ex.Name, AssetType: asset.Futures, Pair: futuresTestPair, OrderID: "9ac37735-a838-4323-9dd2-5c672bd97b54"},
			{Exchange: ex.Name, AssetType: asset.Futures, Pair: futuresTestPair, OrderID: "d31f46d3-c3c1-4411-ab5d-a6b1e81ea6c9"},
		})
		require.NoError(t, err, "CancelBatchOrders must not error")
		exp := &order.CancelBatchResponse{Status: map[string]string{
			"e7f8a9b0-c1d2-4e3f-8a4b-5c6d7e8f9a0b": order.Cancelled.String(),
			"9ac37735-a838-4323-9dd2-5c672bd97b54": order.ErrOrderNotFound.Error(),
			"d31f46d3-c3c1-4411-ab5d-a6b1e81ea6c9": order.ErrCancelFailed.Error() + ": no status returned",
		}}
		assert.Equal(t, exp, resp, "CancelBatchOrders should report each order's outcome, and an order Kraken reports nothing for as not cancelled")
	})

	t.Run("futures orders in one batch of up to 500", func(t *testing.T) {
		t.Parallel()
		const a, b, unknown = "e7f8a9b0-c1d2-4e3f-8a4b-5c6d7e8f9a0b", "9ac37735-a838-4323-9dd2-5c672bd97b54", "d31f46d3-c3c1-4411-ab5d-a6b1e81ea6c9"
		orders := make([]string, 1001)
		for i := range orders {
			orders[i] = "d31f46d3-c3c1-4411-ab5d-" + strconv.FormatInt(100000000000+int64(i), 10)
		}
		cancel := func(ids ...string) []order.Cancel {
			cancels := make([]order.Cancel, len(ids))
			for i, id := range ids {
				cancels[i] = order.Cancel{AssetType: asset.Futures, Pair: futuresTestPair, OrderID: id}
			}
			return cancels
		}
		cancelled := func(ids ...string) map[string]string {
			status := make(map[string]string, len(ids))
			for _, id := range ids {
				status[id] = order.Cancelled.String()
			}
			return status
		}
		renamed := cancel(a, a)
		renamed[1].Pair, renamed[1].ClientOrderID = currency.NewPairWithDelimiter("PF", "ETHUSD", currency.UnderscoreDelimiter), "gct-repeat"
		for _, tc := range []struct {
			name    string
			cancels []order.Cancel
			refused int // the request Kraken refuses, counting from 1, or 0 for none
			sent    [][]string
			status  map[string]string
			unknown bool // whether the status of the order Kraken doesn't know follows the reply
			err     error
		}{
			{name: "an order named twice, the second time with another pair and client order ID", cancels: renamed, sent: [][]string{{a}}, status: cancelled(a)},
			{name: "repeats that are not adjacent", cancels: cancel(a, b, a, b, a), sent: [][]string{{a, b}}, status: cancelled(a, b)},
			{name: "a repeat between orders", cancels: cancel(a, b, a, orders[0], orders[1]), sent: [][]string{{a, b, orders[0], orders[1]}}, status: cancelled(a, b, orders[0], orders[1])},
			{name: "500 orders", cancels: cancel(orders[:500]...), sent: [][]string{orders[:500]}, status: cancelled(orders[:500]...)},
			{name: "501 orders", cancels: cancel(orders[:501]...), err: errTooManyIDs},
			{name: "1001 orders", cancels: cancel(orders...), err: errTooManyIDs},
			{name: "500 orders and a repeat of the first", cancels: cancel(append(slices.Clone(orders[:500]), orders[0])...), err: errTooManyIDs},
			{name: "500 orders and a repeat of the last", cancels: cancel(append(slices.Clone(orders[:500]), orders[499])...), err: errTooManyIDs},
			{name: "1001 orders and an unsupported asset", cancels: append(cancel(orders...), order.Cancel{AssetType: asset.Margin, Pair: spotTestPair, OrderID: "OP5V2Y-7YKVL-ET3V3B"}), err: asset.ErrNotSupported},
			{
				name:    "501 orders on two contracts",
				cancels: append(cancel(orders[:500]...), order.Cancel{AssetType: asset.Futures, Pair: currency.NewPairWithDelimiter("PF", "ETHUSD", currency.UnderscoreDelimiter), OrderID: orders[500]}),
				err:     errTooManyIDs,
			},
			{name: "501 orders, the last without an ID", cancels: append(cancel(orders[:500]...), order.Cancel{AssetType: asset.Futures, Pair: futuresTestPair, ClientOrderID: "gct-without-id"}), err: order.ErrOrderIDNotSet},
			{name: "an order Kraken does not know, named twice, between two it does", cancels: cancel(a, unknown, unknown, b), sent: [][]string{{a, unknown, b}}, status: cancelled(a, b), unknown: true},
			{name: "an order Kraken does not know, before one it does", cancels: cancel(unknown, a), sent: [][]string{{unknown, a}}, status: cancelled(a), unknown: true},
			{name: "500 orders, Kraken refusing them", cancels: cancel(orders[:500]...), refused: 1, sent: [][]string{orders[:500]}, err: errAPIResponse},
		} {
			// Kraken's recorded not found cancellation names no order, while the batch fixture above names it
			for _, reply := range []struct {
				name          string
				namesNotFound bool
				unknownStatus string
			}{
				{name: "not found naming no order", unknownStatus: order.ErrCancelFailed.Error() + ": no status returned"},
				{name: "not found naming the order", namesNotFound: true, unknownStatus: order.ErrOrderNotFound.Error()},
			} {
				t.Run(tc.name+", "+reply.name, func(t *testing.T) {
					t.Parallel()
					var mu sync.Mutex
					var sent [][]string
					done := make(map[string]bool)
					// The fake cancels an order it knows once, and answers a later cancellation of it not found. It
					// refuses any request past those expected, so a batching loop that never ends fails rather than hangs
					ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
						ids := batchOrderIDs(t, r)
						mu.Lock()
						defer mu.Unlock()
						sent = append(sent, ids)
						if len(sent) == tc.refused || len(sent) > len(tc.sent) {
							_, err := w.Write([]byte(`{"result":"error","error":"apiLimitExceeded","serverTime":"2026-10-09T08:42:00.001Z"}`))
							assert.NoError(t, err, "Write should not error")
							return
						}
						statuses := make([]string, len(ids))
						for i, id := range ids {
							switch {
							case id != unknown && !done[id]:
								statuses[i] = `{"order_id":"` + id + `","orderEvents":[],"status":"cancelled"}`
							case reply.namesNotFound:
								statuses[i] = `{"order_id":"` + id + `","orderEvents":[],"status":"notFound"}`
							default:
								statuses[i] = `{"orderEvents":[],"status":"notFound"}`
							}
							done[id] = true
						}
						_, err := w.Write([]byte(`{"batchStatus":[` + strings.Join(statuses, ",") + `],"result":"success","serverTime":"2026-10-09T08:42:00.003Z"}`))
						assert.NoError(t, err, "Write should not error")
					})
					cancels := slices.Clone(tc.cancels)
					for i := range cancels {
						cancels[i].Exchange = ex.Name
					}
					given := slices.Clone(cancels)
					resp, err := ex.CancelBatchOrders(t.Context(), cancels)
					assert.Equalf(t, given, cancels, "CancelBatchOrders should leave the cancellations it was given unchanged for %s", tc.name)
					mu.Lock()
					defer mu.Unlock()
					assert.Equalf(t, tc.sent, sent, "CancelBatchOrders should send each order once, in one batch, for %s", tc.name)
					if tc.err != nil {
						assert.ErrorIsf(t, err, tc.err, "CancelBatchOrders should refuse %s", tc.name)
						if tc.refused != 0 {
							assert.ErrorContainsf(t, err, "apiLimitExceeded", "CancelBatchOrders should return Kraken's error for %s", tc.name)
						}
						assert.Nilf(t, resp, "CancelBatchOrders should return no response for %s", tc.name)
						return
					}
					require.NoErrorf(t, err, "CancelBatchOrders must not error for %s", tc.name)
					exp := tc.status
					if tc.unknown {
						exp = maps.Clone(tc.status)
						exp[unknown] = reply.unknownStatus
					}
					assert.Equalf(t, exp, resp.Status, "CancelBatchOrders should report each order's outcome for %s", tc.name)
				})
			}
		}
	})

	t.Run("spot orders in one batch of up to 50", func(t *testing.T) {
		t.Parallel()
		spotIDs := make([]string, 100)
		for i := range spotIDs {
			spotIDs[i] = "OC" + string(rune('A'+i/26)) + string(rune('A'+i%26)) + "XY-PZQ2L-VF3GJA"
		}
		futuresIDs := make([]string, 501)
		for i := range futuresIDs {
			futuresIDs[i] = "d31f46d3-c3c1-4411-ab5d-" + strconv.FormatInt(100000000000+int64(i), 10)
		}
		cancel := func(a asset.Item, ids ...string) []order.Cancel {
			cancels := make([]order.Cancel, len(ids))
			for i, id := range ids {
				cancels[i] = order.Cancel{AssetType: a, Pair: spotTestPair, OrderID: id}
				if a == asset.Futures {
					cancels[i].Pair = futuresTestPair
				}
			}
			return cancels
		}
		otherPair := func(cancels []order.Cancel) []order.Cancel {
			for i := range cancels {
				cancels[i].Pair = ordersETHUSDPair
			}
			return cancels
		}
		type sentRequest struct {
			path string
			ids  []string
		}
		for _, tc := range []struct {
			name          string
			cancels       []order.Cancel
			websocket     bool                // whether the private websocket is connected
			trips         []ordersWsRoundTrip // the private websocket's round trips; any other request fails the test
			pendingSpot   bool                // whether Kraken leaves a spot order cancelled on its own pending cancellation
			unknownSpot   bool                // whether Kraken does not know a spot order cancelled on its own
			partialSpot   bool                // whether Cancel Order Batch cancels only the first spot order
			refuseFutures string              // the error Kraken refuses the futures request with, if any
			nullFutures   bool                // whether Kraken answers the futures request with null
			failFutures   bool                // whether the futures request fails with 502 Bad Gateway
			endFutures    bool                // whether the caller's context ends during the futures request
			expireFutures bool                // whether the caller's deadline passes during the futures request
			sent          []sentRequest
			err           error
			kept          map[string]string // the outcomes returned with the error, if any
		}{
			{name: "no orders"},
			{name: "an order", cancels: cancel(asset.Spot, spotIDs[0]), sent: []sentRequest{{"/0/private/CancelOrder", spotIDs[:1]}}},
			{name: "50 orders", cancels: cancel(asset.Spot, spotIDs[:50]...), sent: []sentRequest{{"/0/private/CancelOrderBatch", spotIDs[:50]}}},
			{name: "50 orders on two pairs", cancels: slices.Concat(cancel(asset.Spot, spotIDs[:25]...), otherPair(cancel(asset.Spot, spotIDs[25:50]...))), sent: []sentRequest{{"/0/private/CancelOrderBatch", spotIDs[:50]}}},
			{name: "orders named more than once", cancels: cancel(asset.Spot, spotIDs[0], spotIDs[1], spotIDs[0]), sent: []sentRequest{{"/0/private/CancelOrderBatch", spotIDs[:2]}}},
			{name: "51 orders", cancels: cancel(asset.Spot, spotIDs[:51]...), err: errTooManyIDs},
			{name: "100 orders", cancels: cancel(asset.Spot, spotIDs...), err: errTooManyIDs},
			{name: "51 orders on two pairs", cancels: slices.Concat(cancel(asset.Spot, spotIDs[:26]...), otherPair(cancel(asset.Spot, spotIDs[26:51]...))), err: errTooManyIDs},
			{name: "50 orders and a repeat of the first", cancels: cancel(asset.Spot, append(slices.Clone(spotIDs[:50]), spotIDs[0])...), err: errTooManyIDs},
			{name: "50 orders and a repeat of the last", cancels: cancel(asset.Spot, append(slices.Clone(spotIDs[:50]), spotIDs[49])...), err: errTooManyIDs},
			{name: "51 orders and an unsupported asset", cancels: append(cancel(asset.Spot, spotIDs[:51]...), order.Cancel{AssetType: asset.Margin, Pair: spotTestPair, OrderID: "OP5V2Y-7YKVL-ET3V3B"}), err: asset.ErrNotSupported},
			{name: "51 orders, the last without an ID", cancels: append(cancel(asset.Spot, spotIDs[:50]...), order.Cancel{AssetType: asset.Spot, Pair: spotTestPair}), err: order.ErrOrderIDNotSet},
			{
				name:    "a spot order and a futures order without an ID",
				cancels: append(cancel(asset.Spot, spotIDs[0]), order.Cancel{AssetType: asset.Futures, Pair: futuresTestPair, ClientOrderID: "gct-without-id"}),
				err:     order.ErrOrderIDNotSet,
			},
			{
				name:    "51 spot orders around a futures order",
				cancels: slices.Concat(cancel(asset.Spot, spotIDs[:26]...), cancel(asset.Futures, futuresIDs[0]), cancel(asset.Spot, spotIDs[26:51]...)),
				err:     errTooManyIDs,
			},
			{
				name:    "50 spot and 500 futures orders",
				cancels: slices.Concat(cancel(asset.Spot, spotIDs[:50]...), cancel(asset.Futures, futuresIDs[:500]...)),
				sent:    []sentRequest{{"/0/private/CancelOrderBatch", spotIDs[:50]}, {"/derivatives/api/v3/batchorder", futuresIDs[:500]}},
			},
			{
				name:    "500 futures and 50 spot orders",
				cancels: slices.Concat(cancel(asset.Futures, futuresIDs[:500]...), cancel(asset.Spot, spotIDs[:50]...)),
				sent:    []sentRequest{{"/0/private/CancelOrderBatch", spotIDs[:50]}, {"/derivatives/api/v3/batchorder", futuresIDs[:500]}},
			},
			{
				name:          "spot orders and futures orders Kraken refuses",
				cancels:       slices.Concat(cancel(asset.Spot, spotIDs[:2]...), cancel(asset.Futures, futuresIDs[:2]...)),
				refuseFutures: "apiLimitExceeded",
				sent:          []sentRequest{{"/0/private/CancelOrderBatch", spotIDs[:2]}, {"/derivatives/api/v3/batchorder", futuresIDs[:2]}},
				err:           errAPIResponse,
				kept:          map[string]string{spotIDs[0]: order.Cancelled.String(), spotIDs[1]: order.Cancelled.String()},
			},
			{
				name:          "a spot order pending cancellation and a futures order Kraken refuses",
				cancels:       slices.Concat(cancel(asset.Spot, spotIDs[0]), cancel(asset.Futures, futuresIDs[0])),
				pendingSpot:   true,
				refuseFutures: "apiLimitExceeded",
				sent:          []sentRequest{{"/0/private/CancelOrder", spotIDs[:1]}, {"/derivatives/api/v3/batchorder", futuresIDs[:1]}},
				err:           errAPIResponse,
				kept:          map[string]string{spotIDs[0]: order.PendingCancel.String()},
			},
			{
				name:          "a spot order Kraken does not know and a futures order Kraken refuses",
				cancels:       slices.Concat(cancel(asset.Spot, spotIDs[0]), cancel(asset.Futures, futuresIDs[0])),
				unknownSpot:   true,
				refuseFutures: "apiLimitExceeded",
				sent:          []sentRequest{{"/0/private/CancelOrder", spotIDs[:1]}, {"/derivatives/api/v3/batchorder", futuresIDs[:1]}},
				err:           errAPIResponse,
				kept:          map[string]string{spotIDs[0]: errAPIResponse.Error() + ": EOrder:Unknown order"},
			},
			{
				name:          "futures orders Kraken refuses listed before spot orders, one named twice",
				cancels:       slices.Concat(cancel(asset.Futures, futuresIDs[:2]...), cancel(asset.Spot, spotIDs[0], spotIDs[1], spotIDs[0])),
				refuseFutures: "apiLimitExceeded",
				sent:          []sentRequest{{"/0/private/CancelOrderBatch", spotIDs[:2]}, {"/derivatives/api/v3/batchorder", futuresIDs[:2]}},
				err:           errAPIResponse,
				kept:          map[string]string{spotIDs[0]: order.Cancelled.String(), spotIDs[1]: order.Cancelled.String()},
			},
			{
				name:       "spot orders and a futures request the caller's context ends during",
				cancels:    slices.Concat(cancel(asset.Spot, spotIDs[:2]...), cancel(asset.Futures, futuresIDs[:2]...)),
				endFutures: true,
				sent:       []sentRequest{{"/0/private/CancelOrderBatch", spotIDs[:2]}, {"/derivatives/api/v3/batchorder", futuresIDs[:2]}},
				err:        context.Canceled,
				kept:       map[string]string{spotIDs[0]: order.Cancelled.String(), spotIDs[1]: order.Cancelled.String()},
			},
			{
				name:          "spot orders and a futures request the caller's deadline passes during",
				cancels:       slices.Concat(cancel(asset.Spot, spotIDs[:2]...), cancel(asset.Futures, futuresIDs[:2]...)),
				expireFutures: true,
				sent:          []sentRequest{{"/0/private/CancelOrderBatch", spotIDs[:2]}, {"/derivatives/api/v3/batchorder", futuresIDs[:2]}},
				err:           context.DeadlineExceeded,
				kept:          map[string]string{spotIDs[0]: order.Cancelled.String(), spotIDs[1]: order.Cancelled.String()},
			},
			{
				name:        "spot orders and a futures request failing with Bad Gateway",
				cancels:     slices.Concat(cancel(asset.Spot, spotIDs[:2]...), cancel(asset.Futures, futuresIDs[:2]...)),
				failFutures: true,
				sent:        []sentRequest{{"/0/private/CancelOrderBatch", spotIDs[:2]}, {"/derivatives/api/v3/batchorder", futuresIDs[:2]}},
				err:         request.ErrBadStatus,
				kept:        map[string]string{spotIDs[0]: order.Cancelled.String(), spotIDs[1]: order.Cancelled.String()},
			},
			{
				name:        "spot orders and a futures request Kraken answers with null",
				cancels:     slices.Concat(cancel(asset.Spot, spotIDs[:2]...), cancel(asset.Futures, futuresIDs[:2]...)),
				nullFutures: true,
				sent:        []sentRequest{{"/0/private/CancelOrderBatch", spotIDs[:2]}, {"/derivatives/api/v3/batchorder", futuresIDs[:2]}},
				err:         common.ErrNoResponse,
				kept:        map[string]string{spotIDs[0]: order.Cancelled.String(), spotIDs[1]: order.Cancelled.String()},
			},
			{
				name:          "spot orders Kraken cancels one of, not knowing the other, and futures orders Kraken refuses",
				cancels:       slices.Concat(cancel(asset.Spot, spotIDs[:2]...), cancel(asset.Futures, futuresIDs[:2]...)),
				partialSpot:   true,
				unknownSpot:   true,
				refuseFutures: "apiLimitExceeded",
				sent: []sentRequest{
					{"/0/private/CancelOrderBatch", spotIDs[:2]},
					{"/0/private/QueryOrders", spotIDs[:2]},
					{"/0/private/CancelOrder", spotIDs[1:2]},
					{"/derivatives/api/v3/batchorder", futuresIDs[:2]},
				},
				err:  errAPIResponse,
				kept: map[string]string{spotIDs[0]: order.Cancelled.String(), spotIDs[1]: errAPIResponse.Error() + ": EOrder:Unknown order"},
			},
			{
				name:          "spot orders Kraken cancels one of, leaving the other pending cancellation, and futures orders Kraken refuses",
				cancels:       slices.Concat(cancel(asset.Spot, spotIDs[:2]...), cancel(asset.Futures, futuresIDs[:2]...)),
				partialSpot:   true,
				pendingSpot:   true,
				refuseFutures: "apiLimitExceeded",
				sent: []sentRequest{
					{"/0/private/CancelOrderBatch", spotIDs[:2]},
					{"/0/private/QueryOrders", spotIDs[:2]},
					{"/0/private/CancelOrder", spotIDs[1:2]},
					{"/derivatives/api/v3/batchorder", futuresIDs[:2]},
				},
				err:  errAPIResponse,
				kept: map[string]string{spotIDs[0]: order.Cancelled.String(), spotIDs[1]: order.PendingCancel.String()},
			},
			{
				name:          "spot orders and futures orders Kraken refuses for the key's authentication",
				cancels:       slices.Concat(cancel(asset.Spot, spotIDs[:2]...), cancel(asset.Futures, futuresIDs[:2]...)),
				refuseFutures: "authenticationError",
				sent:          []sentRequest{{"/0/private/CancelOrderBatch", spotIDs[:2]}, {"/derivatives/api/v3/batchorder", futuresIDs[:2]}},
				err:           request.ErrAuthRequestFailed,
				kept:          map[string]string{spotIDs[0]: order.Cancelled.String(), spotIDs[1]: order.Cancelled.String()},
			},
			{name: "a spot order and 501 futures orders", cancels: slices.Concat(cancel(asset.Spot, spotIDs[0]), cancel(asset.Futures, futuresIDs...)), err: errTooManyIDs},
			{name: "51 spot orders and a futures order", cancels: slices.Concat(cancel(asset.Spot, spotIDs[:51]...), cancel(asset.Futures, futuresIDs[0])), err: errTooManyIDs},
			{name: "51 spot orders while the private websocket is connected", cancels: cancel(asset.Spot, spotIDs[:51]...), websocket: true, err: errTooManyIDs},
			{
				name:      "spot orders the private websocket fails to cancel, and futures orders Kraken refuses",
				cancels:   slices.Concat(cancel(asset.Spot, spotIDs[1:3]...), cancel(asset.Futures, futuresIDs[:2]...)),
				websocket: true,
				trips: []ordersWsRoundTrip{
					{
						request: ordersWsRequest("batch_cancel", `"orders":["`+spotIDs[1]+`","`+spotIDs[2]+`"]`),
						replies: []string{ordersWsReply("batch_cancel", `{"count":0}`)},
					},
					{
						request: ordersWsRequest("cancel_order", `"order_id":["`+spotIDs[1]+`","`+spotIDs[2]+`"]`),
						replies: []string{ordersWsRejection("cancel_order", "EOrder:Unknown order"), ordersWsRejection("cancel_order", "EGeneral:Internal error")},
					},
				},
				refuseFutures: "apiLimitExceeded",
				sent:          []sentRequest{{"/0/private/QueryOrders", spotIDs[1:3]}, {"/derivatives/api/v3/batchorder", futuresIDs[:2]}},
				err:           errAPIResponse,
				kept: map[string]string{
					spotIDs[1]: errAPIResponse.Error() + ": EOrder:Unknown order; " + errAPIResponse.Error() + ": EGeneral:Internal error",
					spotIDs[2]: errAPIResponse.Error() + ": EOrder:Unknown order; " + errAPIResponse.Error() + ": EGeneral:Internal error",
				},
			},
			{name: "501 futures orders while the private websocket is connected", cancels: cancel(asset.Futures, futuresIDs...), websocket: true, err: errTooManyIDs},
			{
				name:      "500 futures orders while the private websocket is connected",
				cancels:   cancel(asset.Futures, futuresIDs[:500]...),
				websocket: true,
				sent:      []sentRequest{{"/derivatives/api/v3/batchorder", futuresIDs[:500]}},
			},
		} {
			check := func(t *testing.T) {
				t.Helper()
				var mu sync.Mutex
				var sent []sentRequest
				ctx, cancelRequest := context.WithCancel(t.Context())
				defer cancelRequest()
				if tc.expireFutures {
					var cancelDeadline context.CancelFunc
					ctx, cancelDeadline = context.WithTimeout(ctx, 5*time.Second)
					defer cancelDeadline()
				}
				ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					defer mu.Unlock()
					// Any request past those expected is refused, so a batching loop that never ends fails rather than hangs
					refused := len(sent) >= len(tc.sent)
					switch r.URL.Path {
					case "/0/private/CancelOrder":
						var req struct {
							TransactionID string `json:"txid"`
						}
						assert.NoError(t, json.Unmarshal([]byte(tradingRequestBody(t, r)), &req), "Unmarshal should not error")
						sent = append(sent, sentRequest{r.URL.Path, []string{req.TransactionID}})
						if refused {
							_, _ = w.Write([]byte(`{"error":["EGeneral:Invalid arguments"]}`))
							return
						}
						if tc.unknownSpot {
							_, _ = w.Write([]byte(`{"error":["EOrder:Unknown order"]}`))
							return
						}
						_, _ = w.Write([]byte(`{"error":[],"result":{"count":1,"pending":` + strconv.FormatBool(tc.pendingSpot) + `}}`))
					case "/0/private/CancelOrderBatch":
						var req struct {
							Orders []string `json:"orders"`
						}
						assert.NoError(t, json.Unmarshal([]byte(tradingRequestBody(t, r)), &req), "Unmarshal should not error")
						sent = append(sent, sentRequest{r.URL.Path, req.Orders})
						if refused {
							_, _ = w.Write([]byte(`{"error":["EGeneral:Invalid arguments"]}`))
							return
						}
						count := len(req.Orders)
						if tc.partialSpot {
							count = 1
						}
						_, _ = w.Write([]byte(`{"error":[],"result":{"count":` + strconv.Itoa(count) + `}}`))
					case "/0/private/QueryOrders":
						var req struct {
							TransactionIDs string `json:"txid"`
						}
						assert.NoError(t, json.Unmarshal([]byte(tradingRequestBody(t, r)), &req), "Unmarshal should not error")
						ids := strings.Split(req.TransactionIDs, ",")
						sent = append(sent, sentRequest{r.URL.Path, ids})
						if refused {
							_, _ = w.Write([]byte(`{"error":["EGeneral:Invalid arguments"]}`))
							return
						}
						statuses := make([]string, len(ids))
						for i, id := range ids {
							status := "open"
							if id == spotIDs[0] {
								status = "canceled"
							}
							statuses[i] = `"` + id + `":{"status":"` + status + `"}`
						}
						_, _ = w.Write([]byte(`{"error":[],"result":{` + strings.Join(statuses, ",") + `}}`))
					case "/derivatives/api/v3/batchorder":
						ids := batchOrderIDs(t, r)
						sent = append(sent, sentRequest{r.URL.Path, ids})
						if tc.failFutures && !refused {
							http.Error(w, "Bad Gateway", http.StatusBadGateway)
							return
						}
						if tc.nullFutures && !refused {
							_, _ = w.Write([]byte(`null`))
							return
						}
						if (tc.endFutures || tc.expireFutures) && !refused {
							// The reply is held until the client gives up on it, and for no longer than a call may take
							if tc.endFutures {
								cancelRequest()
							}
							select {
							case <-r.Context().Done():
							case <-time.After(testWaitTimeout):
							}
							return
						}
						if refused || tc.refuseFutures != "" {
							_, _ = w.Write([]byte(`{"result":"error","error":"` + cmp.Or(tc.refuseFutures, "apiLimitExceeded") + `","serverTime":"2026-10-09T08:42:00.001Z"}`))
							return
						}
						_, _ = w.Write(batchCancelledReply(ids))
					default:
						sent = append(sent, sentRequest{path: r.URL.Path})
						assert.Failf(t, "only Cancel Order, Cancel Order Batch and Batch order management should be called", "%s", r.URL.Path)
					}
				})
				if tc.websocket {
					useOrdersTestWebsocket(t, ex, tc.trips...)
				}
				given := slices.Clone(tc.cancels)
				resp, err := ex.CancelBatchOrders(ctx, tc.cancels)
				assert.Equalf(t, given, tc.cancels, "CancelBatchOrders should leave the cancellations it was given unchanged for %s", tc.name)
				mu.Lock()
				defer mu.Unlock()
				assert.Equalf(t, tc.sent, sent, "CancelBatchOrders should send each asset's orders in one request, in the order given, for %s", tc.name)
				if tc.err != nil {
					assert.ErrorIsf(t, err, tc.err, "CancelBatchOrders should refuse %s", tc.name)
					if tc.refuseFutures != "" {
						assert.ErrorContainsf(t, err, tc.refuseFutures, "CancelBatchOrders should return Kraken's error for %s", tc.name)
					}
					if tc.kept == nil {
						assert.Nilf(t, resp, "CancelBatchOrders should return no response for %s", tc.name)
						return
					}
					require.NotNilf(t, resp, "CancelBatchOrders must return the outcomes it has for %s", tc.name)
					assert.Equalf(t, tc.kept, resp.Status, "CancelBatchOrders should report each spot outcome recorded before the futures request failed for %s", tc.name)
					return
				}
				require.NoErrorf(t, err, "CancelBatchOrders must not error for %s", tc.name)
				exp := make(map[string]string, len(tc.cancels))
				for i := range tc.cancels {
					exp[tc.cancels[i].OrderID] = order.Cancelled.String()
				}
				assert.Equalf(t, exp, resp.Status, "CancelBatchOrders should report each order cancelled for %s", tc.name)
			}
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				if tc.expireFutures {
					// The bubble's clock waits for the requests before it, so the deadline passes during the futures request
					// however loaded the host is
					synctest.Test(t, check)
					return
				}
				check(t)
			})
		}
	})

	for _, tc := range []struct {
		name    string
		cancels []order.Cancel
	}{
		{"spot", []order.Cancel{{AssetType: asset.Spot, Pair: spotTestPair, OrderID: "OP5V2Y-RYKVL-ET3V3B"}, {AssetType: asset.Spot, Pair: spotTestPair, OrderID: "OP5V2Y-7YKVL-ET3V3B"}}},
		{"futures", []order.Cancel{{AssetType: asset.Futures, Pair: futuresTestPair, OrderID: "e7f8a9b0-c1d2-4e3f-8a4b-5c6d7e8f9a0b"}}},
	} {
		t.Run(tc.name+" batch failing", func(t *testing.T) {
			t.Parallel()
			ex := newOrdersFailingExchange(t)
			resp, err := ex.CancelBatchOrders(t.Context(), tc.cancels)
			assert.ErrorIs(t, err, errAPIResponse, "CancelBatchOrders should return the batch request's error")
			assert.Nil(t, resp, "CancelBatchOrders should return no response when the batch request fails before any outcome is recorded")
		})
	}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		spotOrders := []order.Cancel{
			{AssetType: asset.Spot, Pair: spotTestPair, OrderID: "OP5V2Y-RYKVL-ET3V3B"},
			{AssetType: asset.Spot, Pair: spotTestPair, OrderID: "OP5V2Y-7YKVL-ET3V3B"},
		}
		futuresOrders := []order.Cancel{
			{AssetType: asset.Futures, Pair: futuresTestPair, OrderID: "e7f8a9b0-c1d2-4e3f-8a4b-5c6d7e8f9a0b"},
			{AssetType: asset.Futures, Pair: futuresTestPair, OrderID: "1a2b3c4d-5e6f-4a7b-9c8d-0e1f2a3b4c5d"},
		}
		for _, tc := range []struct {
			name    string
			cancels []order.Cancel
			exp     map[string]string
		}{
			{
				name:    "spot orders cancelled by one Cancel Order Batch",
				cancels: spotOrders,
				exp:     map[string]string{"OP5V2Y-RYKVL-ET3V3B": order.Cancelled.String(), "OP5V2Y-7YKVL-ET3V3B": order.Cancelled.String()},
			},
			{
				name:    "a spot order cancelled on its own",
				cancels: []order.Cancel{{AssetType: asset.Spot, Pair: spotTestPair, OrderID: "OYVGEW-VYV5B-UUEXSK"}},
				exp:     map[string]string{"OYVGEW-VYV5B-UUEXSK": order.PendingCancel.String()},
			},
			{
				name:    "futures orders",
				cancels: futuresOrders,
				exp:     map[string]string{"e7f8a9b0-c1d2-4e3f-8a4b-5c6d7e8f9a0b": order.Cancelled.String(), "1a2b3c4d-5e6f-4a7b-9c8d-0e1f2a3b4c5d": order.Cancelled.String()},
			},
			{
				name:    "spot and futures orders",
				cancels: slices.Concat(spotOrders, futuresOrders),
				exp: map[string]string{
					"OP5V2Y-RYKVL-ET3V3B":                  order.Cancelled.String(),
					"OP5V2Y-7YKVL-ET3V3B":                  order.Cancelled.String(),
					"e7f8a9b0-c1d2-4e3f-8a4b-5c6d7e8f9a0b": order.Cancelled.String(),
					"1a2b3c4d-5e6f-4a7b-9c8d-0e1f2a3b4c5d": order.Cancelled.String(),
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				resp, err := e.CancelBatchOrders(t.Context(), tc.cancels)
				require.NoError(t, err, "CancelBatchOrders must not error")
				if !mockTests || e.HTTPRecording {
					assert.Len(t, resp.Status, len(tc.cancels), "CancelBatchOrders should report each order's outcome")
					return
				}
				assert.Equal(t, &order.CancelBatchResponse{Status: tc.exp}, resp, "CancelBatchOrders should report each order's outcome")
			})
		}
	})

	t.Run("spot batch cancelling some of its orders", func(t *testing.T) {
		t.Parallel()
		const stopLoss, iceberg, unknown = "OQCLML-BW3P3-BUCMWZ", "OHYO67-6LP66-HMQ437", "OZJW0T-MIQ3C-5NATAU"
		var mu sync.Mutex
		// open holds whether each order Kraken knows is still open; Kraken does not know a cancelled order to cancel it again
		open := map[string]bool{stopLoss: true, iceberg: true}
		// orderInfo holds each order as Query Orders Info returns it, with STATUS standing for its status
		orderInfo := map[string]string{
			stopLoss: `{"cl_ord_id":null,"cost":"11254.68750","descr":{"aclass":"forex","close":"","leverage":"5:1","order":"buy 1.25000000 XBTUSD @ stop loss 30010.0 -> limit 30020.0 with 5:1 leverage",` +
				`"ordertype":"stop-loss-limit","pair":"XBTUSD","price":"30010.0","price2":"30020.0","type":"buy"},"expiretm":1780668660,"fee":"29.26219","limitprice":"30020.0",` +
				`"misc":"stopped,partial","oflags":"fciq","opentm":1780582233.729133,"price":"30012.5","reduce_only":true,"refid":null,"starttm":1780582260,"status":"STATUS",` +
				`"stopprice":"30010.0","time_in_force":"gtd","userref":45326,"vol":"1.25000000","vol_exec":"0.37500000"}`,
			iceberg: `{"cl_ord_id":"6d1b345e-2821-40e2-ad83-4ecb18a06876","cost":"5301.40","descr":{"aclass":"forex","close":"","leverage":"none","order":"sell 10.00000000 ETHUSD @ limit 2650.50",` +
				`"ordertype":"iceberg","pair":"ETHUSD","price":"2650.50","price2":"0","type":"sell"},"displayvol":"1.00000000","expiretm":0,"fee":"8.48224","limitprice":"0.00000",` +
				`"misc":"partial","oflags":"post,fcib","opentm":1780582311.512449,"price":"2650.70","refid":null,"starttm":0,"status":"STATUS","stopprice":"0.00000","time_in_force":"gtc",` +
				`"userref":null,"vol":"10.00000000","vol_exec":"2.00000000"}`,
		}
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			var req struct {
				Orders        []string `json:"orders"`
				TransactionID string   `json:"txid"`
			}
			assert.NoError(t, json.Unmarshal([]byte(tradingRequestBody(t, r)), &req), "Unmarshal should not error")
			mu.Lock()
			defer mu.Unlock()
			switch r.URL.Path {
			case "/0/private/CancelOrderBatch":
				var count int
				for _, id := range req.Orders {
					if open[id] {
						open[id] = false
						count++
					}
				}
				_, _ = w.Write([]byte(`{"error":[],"result":{"count":` + strconv.Itoa(count) + `}}`))
			case "/0/private/CancelOrder":
				if !open[req.TransactionID] {
					_, _ = w.Write([]byte(`{"error":["EOrder:Unknown order"]}`))
					return
				}
				open[req.TransactionID] = false
				_, _ = w.Write([]byte(`{"error":[],"result":{"count":1,"pending":false}}`))
			case "/0/private/QueryOrders":
				result := make([]string, 0, len(open))
				for id := range strings.SplitSeq(req.TransactionID, ",") {
					isOpen, known := open[id]
					if !known {
						continue
					}
					status := "canceled"
					if isOpen {
						status = "open"
					}
					result = append(result, `"`+id+`":`+strings.Replace(orderInfo[id], "STATUS", status, 1))
				}
				_, _ = w.Write([]byte(`{"error":[],"result":{` + strings.Join(result, ",") + `}}`))
			default:
				assert.Failf(t, "only Cancel Order Batch, Cancel Order and Query Orders Info should be called", "%s", r.URL.Path)
			}
		})
		resp, err := ex.CancelBatchOrders(t.Context(), []order.Cancel{
			{Exchange: ex.Name, AssetType: asset.Spot, Pair: spotTestPair, OrderID: stopLoss},
			{Exchange: ex.Name, AssetType: asset.Spot, Pair: ordersETHUSDPair, OrderID: iceberg},
			{Exchange: ex.Name, AssetType: asset.Spot, Pair: spotTestPair, OrderID: unknown},
		})
		require.NoError(t, err, "CancelBatchOrders must not error")
		assert.NotEqual(t, order.Cancelled.String(), resp.Status[unknown], "CancelBatchOrders should not report an order Kraken does not know as cancelled")
		delete(resp.Status, unknown)
		assert.Equal(t, map[string]string{stopLoss: order.Cancelled.String(), iceberg: order.Cancelled.String()}, resp.Status, "CancelBatchOrders should report the orders the batch cancelled as cancelled")
	})
}

func TestSpotCancelBatches(t *testing.T) {
	t.Parallel()
	ids := make([]string, 151)
	for i := range ids {
		ids[i] = "O" + strconv.Itoa(i)
	}
	for n, exp := range map[int][]int{0: nil, 1: {1}, 2: {2}, 49: {49}, 50: {50}, 51: {49, 2}, 52: {50, 2}, 100: {50, 50}, 101: {50, 49, 2}, 151: {50, 50, 49, 2}} {
		t.Run(strconv.Itoa(n)+" orders", func(t *testing.T) {
			t.Parallel()
			var sizes []int
			got := []string{}
			for _, batch := range spotCancelBatches(ids[:n]) {
				assert.Zero(t, batch.cancelled, "spotCancelBatches should count no order as cancelled")
				sizes, got = append(sizes, len(batch.ids)), append(got, batch.ids...)
			}
			assert.Equal(t, exp, sizes, "spotCancelBatches should leave no order alone beside others")
			assert.Equal(t, ids[:n], got, "spotCancelBatches should keep every order once, in order")
		})
	}
}

func TestCancelSpotBatch(t *testing.T) {
	t.Parallel()
	ids := []string{"OM5CRX-N2HAL-GFGWE9", "OZJW0T-MIQ3C-5NATAU", "OAIYAU-LGI3M-PFM5VW"}
	orders, err := json.Marshal(ids)
	require.NoError(t, err, "Marshal must not error")
	for _, tc := range []struct {
		name    string
		ids     []string
		refusal string
		count   uint64
		err     error
	}{
		{name: "an order alone", ids: ids[:1]},
		{name: "every order cancelled", ids: ids, count: 3},
		{name: "some orders cancelled", ids: ids, count: 2},
		{name: "orders Kraken does not know", ids: ids, refusal: "EOrder:Unknown order"},
		{name: "a batch Kraken refuses", ids: ids, refusal: "EOrder:Rate limit exceeded", err: errAPIResponse},
	} {
		for transport, overWebsocket := range map[string]bool{"REST": false, "the private websocket": true} {
			t.Run(tc.name+" over "+transport, func(t *testing.T) {
				t.Parallel()
				count := strconv.FormatUint(tc.count, 10)
				trip := ordersWsRoundTrip{request: ordersWsRequest("batch_cancel", `"orders":`+string(orders)), replies: []string{ordersWsReply("batch_cancel", `{"count":`+count+`}`)}}
				reply := `{"error":[],"result":{"count":` + count + `}}`
				if tc.refusal != "" {
					trip.replies, reply = []string{ordersWsRejection("batch_cancel", tc.refusal)}, `{"error":["`+tc.refusal+`"]}`
				}
				ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					assert.Equal(t, "/0/private/CancelOrderBatch", r.URL.Path, "cancelSpotBatch should send one batch")
					assert.False(t, overWebsocket || len(tc.ids) == 1, "cancelSpotBatch should send no batch over REST for the websocket's orders or one alone")
					_, _ = w.Write([]byte(reply))
				})
				if overWebsocket && len(tc.ids) > 1 {
					useOrdersTestWebsocket(t, ex, trip)
				}
				batch := spotCancelBatch{ids: tc.ids}
				require.ErrorIs(t, ex.cancelSpotBatch(t.Context(), &batch, overWebsocket), tc.err, "cancelSpotBatch must return the expected error")
				assert.Equal(t, spotCancelBatch{ids: tc.ids, cancelled: tc.count}, batch, "cancelSpotBatch should record how many of the batch's orders Kraken cancelled")
			})
		}
	}
}

// newSpotLookupTestExchange returns an exchange whose server answers up to limit lookups of spot orders with the statuses
// reply gives them, leaving out an order it gives none, or with its refusal, a context whose credentials must sign the
// lookups, and a function listing the orders of each
func newSpotLookupTestExchange(t *testing.T, limit int, reply func(asked []string, lookup int) (statuses map[string]string, refusal string)) (ctx context.Context, ex *Exchange, asked func() [][]string) {
	t.Helper()
	const callersKey = "callers-key"
	var mu sync.Mutex
	var lookups [][]string
	ex = newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, "/0/private/QueryOrders", r.URL.Path, "the orders should be looked up alone")
		assert.Equal(t, callersKey, r.Header.Get("API-Key"), "the orders should be looked up with the call's credentials")
		var req struct {
			OrderIDs string `json:"txid"`
		}
		assert.NoError(t, json.NewDecoder(r.Body).Decode(&req), "Decode should not error")
		ids := strings.Split(req.OrderIDs, ",")
		lookups = append(lookups, ids)
		if !assert.LessOrEqual(t, len(lookups), limit, "the orders should be looked up no more often than expected") {
			// Refused, as the lookups could otherwise repeat for ever
			_, _ = w.Write([]byte(`{"error":["EGeneral:Internal error"]}`))
			return
		}
		statuses, refusal := reply(ids, len(lookups))
		if refusal != "" {
			_, _ = w.Write([]byte(`{"error":["` + refusal + `"]}`))
			return
		}
		result := map[string]any{}
		for _, id := range ids {
			if status, ok := statuses[id]; ok {
				result[id] = map[string]string{"status": status}
			}
		}
		body, err := json.Marshal(map[string]any{"error": []string{}, "result": result})
		assert.NoError(t, err, "Marshal should not error")
		_, _ = w.Write(body)
	})
	ctx = accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: callersKey, Secret: testSecret})
	return ctx, ex, func() [][]string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(lookups)
	}
}

func TestSettleSpotBatches(t *testing.T) {
	t.Parallel()
	ids := []string{"OA", "OB", "OC", "OD"}
	cancelled := order.Cancelled.String()
	const unconfirmed = "cancellation unconfirmed: "
	const lagging = unconfirmed + "Kraken cancelled 3 of a batch of 4, and has not shown this order cancelled"
	for _, tc := range []struct {
		name    string
		batches []spotCancelBatch
		reply   func(asked []string, lookup int) (statuses map[string]string, refusal string)
		lookups [][]string
		left    []string
		status  map[string]string
	}{
		{
			name:    "a full batch, one with an order that had filled, and an order alone",
			batches: []spotCancelBatch{{ids: ids[:2], cancelled: 2}, {ids: ids[2:], cancelled: 1}, {ids: []string{"OE"}}},
			reply: func([]string, int) (map[string]string, string) {
				return map[string]string{"OC": "canceled", "OD": "closed"}, ""
			},
			lookups: [][]string{ids[2:]},
			left:    []string{"OD", "OE"},
			status:  map[string]string{"OA": cancelled, "OB": cancelled, "OC": cancelled},
		},
		{
			name:    "a batch that cancelled none of its orders, one of which was cancelled before",
			batches: []spotCancelBatch{{ids: ids}},
			reply:   func([]string, int) (map[string]string, string) { return map[string]string{"OB": "canceled"}, "" },
			lookups: [][]string{ids},
			left:    []string{"OA", "OC", "OD"},
			status:  map[string]string{"OB": cancelled},
		},
		{
			name:    "a batch that cancelled none of its orders, one of which Kraken refuses to look up",
			batches: []spotCancelBatch{{ids: ids}},
			reply: func(asked []string, _ int) (map[string]string, string) {
				if slices.Contains(asked, "OB") {
					return nil, "EOrder:Invalid order"
				}
				return map[string]string{"OA": "open", "OC": "canceled", "OD": "open"}, ""
			},
			lookups: [][]string{ids, ids[:2], ids[:1], ids[1:2], ids[2:]},
			left:    []string{"OA", "OB", "OD"},
			status:  map[string]string{"OB": unconfirmed + "API error response: EOrder:Invalid order", "OC": cancelled},
		},
		{
			name:    "lookups that lag the batch",
			batches: []spotCancelBatch{{ids: ids, cancelled: 3}},
			reply: func(_ []string, lookup int) (map[string]string, string) {
				return map[string]string{ids[lookup-1]: "canceled"}, ""
			},
			lookups: [][]string{ids, ids[1:], ids[2:]},
			left:    ids[3:],
			status:  map[string]string{"OA": cancelled, "OB": cancelled, "OC": cancelled},
		},
		{
			name:    "lookups that lag two batches, each twice",
			batches: []spotCancelBatch{{ids: ids[:2], cancelled: 1}, {ids: ids[2:], cancelled: 1}},
			reply: func(asked []string, lookup int) (map[string]string, string) {
				if lookup%3 != 0 {
					return nil, ""
				}
				return map[string]string{asked[0]: "canceled"}, ""
			},
			lookups: [][]string{ids[:2], ids[:2], ids[:2], ids[2:], ids[2:], ids[2:]},
			left:    []string{"OB", "OD"},
			status:  map[string]string{"OA": cancelled, "OC": cancelled},
		},
		{
			name:    "lookups that never show every order cancelled",
			batches: []spotCancelBatch{{ids: ids, cancelled: 3}, {ids: []string{"OE", "OF"}, cancelled: 1}},
			reply: func([]string, int) (map[string]string, string) {
				return map[string]string{"OA": "canceled", "OE": "canceled"}, ""
			},
			lookups: [][]string{ids, ids[1:], ids[1:], ids[1:], ids[1:], {"OE", "OF"}},
			left:    []string{"OF"},
			status:  map[string]string{"OA": cancelled, "OB": lagging, "OC": lagging, "OD": lagging, "OE": cancelled},
		},
		{
			name:    "a repeated lookup Kraken refuses",
			batches: []spotCancelBatch{{ids: ids, cancelled: 3}},
			reply: func(_ []string, lookup int) (map[string]string, string) {
				if lookup == 1 {
					return map[string]string{"OA": "canceled", "OB": "canceled"}, ""
				}
				return nil, "EAPI:Rate limit exceeded"
			},
			lookups: [][]string{ids, ids[2:]},
			status: map[string]string{
				"OA": cancelled, "OB": cancelled,
				"OC": unconfirmed + "API error response: EAPI:Rate limit exceeded", "OD": unconfirmed + "API error response: EAPI:Rate limit exceeded",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, ex, lookups := newSpotLookupTestExchange(t, len(tc.lookups), tc.reply)
			status := map[string]string{}
			assert.Equal(t, tc.left, ex.settleSpotBatches(ctx, tc.batches, status), "settleSpotBatches should return the orders not cancelled")
			assert.Equal(t, tc.status, status, "settleSpotBatches should record the orders cancelled, and those never shown cancelled as unconfirmed")
			assert.Equal(t, tc.lookups, lookups(), "settleSpotBatches should look up again only the orders not shown cancelled, while fewer are than the batch reported")
		})
	}
}

func TestLookUpSpotBatch(t *testing.T) {
	t.Parallel()
	ids := []string{"OA", "OB", "OC", "OD"}
	const unconfirmed = "cancellation unconfirmed: API error response: "
	for _, tc := range []struct {
		name      string
		reply     func(asked []string, lookup int) (statuses map[string]string, refusal string)
		lookups   [][]string
		left      []string
		cancelled uint64
		status    map[string]string
	}{
		{
			name: "orders cancelled, filled, open and missing",
			reply: func([]string, int) (map[string]string, string) {
				return map[string]string{"OA": "canceled", "OB": "closed", "OC": "open"}, ""
			},
			lookups:   [][]string{ids},
			left:      ids[1:],
			cancelled: 1,
			status:    map[string]string{"OA": order.Cancelled.String()},
		},
		{
			name: "orders cancelled, expired and pending",
			reply: func([]string, int) (map[string]string, string) {
				return map[string]string{"OA": "canceled", "OB": "expired", "OC": "pending", "OD": "canceled"}, ""
			},
			lookups:   [][]string{ids},
			left:      ids[1:3],
			cancelled: 2,
			status:    map[string]string{"OA": order.Cancelled.String(), "OD": order.Cancelled.String()},
		},
		{
			name: "an order that fails the lookup of the others",
			reply: func(asked []string, _ int) (map[string]string, string) {
				if slices.Contains(asked, "OB") {
					return nil, "EOrder:Invalid order"
				}
				return map[string]string{"OA": "canceled", "OC": "canceled", "OD": "canceled"}, ""
			},
			lookups:   [][]string{ids, ids[:2], ids[:1], ids[1:2], ids[2:]},
			cancelled: 3,
			status:    map[string]string{"OA": order.Cancelled.String(), "OB": unconfirmed + "EOrder:Invalid order", "OC": order.Cancelled.String(), "OD": order.Cancelled.String()},
		},
		{
			name: "an order that fails the lookup, with an order left in each half",
			reply: func(asked []string, _ int) (map[string]string, string) {
				if slices.Contains(asked, "OD") {
					return nil, "EOrder:Invalid order"
				}
				return map[string]string{"OA": "canceled", "OB": "closed", "OC": "closed"}, ""
			},
			lookups:   [][]string{ids, ids[:2], ids[2:], ids[2:3], ids[3:]},
			left:      ids[1:3],
			cancelled: 1,
			status:    map[string]string{"OA": order.Cancelled.String(), "OD": unconfirmed + "EOrder:Invalid order"},
		},
		{
			name:    "a lookup refused past the call limit",
			reply:   func([]string, int) (map[string]string, string) { return nil, "EAPI:Rate limit exceeded" },
			lookups: [][]string{ids},
			status: map[string]string{
				"OA": unconfirmed + "EAPI:Rate limit exceeded", "OB": unconfirmed + "EAPI:Rate limit exceeded",
				"OC": unconfirmed + "EAPI:Rate limit exceeded", "OD": unconfirmed + "EAPI:Rate limit exceeded",
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, ex, lookups := newSpotLookupTestExchange(t, len(tc.lookups), tc.reply)
			status := map[string]string{}
			left, cancelled := ex.lookUpSpotBatch(ctx, ids, status)
			assert.Equal(t, tc.left, left, "lookUpSpotBatch should return the orders not shown cancelled")
			assert.Equal(t, tc.cancelled, cancelled, "lookUpSpotBatch should count the orders shown cancelled")
			assert.Equal(t, tc.status, status, "lookUpSpotBatch should record the orders cancelled, and those it could not look up as unconfirmed")
			assert.Equal(t, tc.lookups, lookups(), "lookUpSpotBatch should look the orders up together, and halve them only when one fails the others")
		})
	}
}

func TestCancelSpotOrders(t *testing.T) {
	t.Parallel()
	ids := make([]string, 51)
	for i := range ids {
		ids[i] = "OC" + string(rune('A'+i/26)) + string(rune('A'+i%26)) + "XY-PZQ2L-VF3GJA"
	}
	firstChunk, err := json.Marshal(ids[:50])
	require.NoError(t, err, "Marshal must not error")
	most, err := json.Marshal(ids[:49])
	require.NoError(t, err, "Marshal must not error")
	rest, err := json.Marshal(ids[49:])
	require.NoError(t, err, "Marshal must not error")
	// cancelledReply returns Query Orders Info's reply showing orders cancelled before they filled
	cancelledReply := func(orderIDs []string) string {
		orders := make([][2]string, len(orderIDs))
		for i, id := range orderIDs {
			orders[i] = [2]string{id, `{"status":"canceled","vol":"10","vol_exec":"0","cost":"0","fee":"0","price":"0","descr":{"pair":"XBTUSD","type":"buy","ordertype":"limit","price":"26599.9"}}`}
		}
		return finishedOrdersReply(orders...)
	}
	// allCancelled returns the outcomes expected of orders that were all cancelled
	allCancelled := func(orderIDs []string) map[string]string {
		status := make(map[string]string, len(orderIDs))
		for _, id := range orderIDs {
			status[id] = order.Cancelled.String()
		}
		return status
	}

	t.Run("in batches of up to 50 over the private websocket", func(t *testing.T) {
		t.Parallel()
		ex := newOrdersWsTestExchange(t,
			ordersWsRoundTrip{request: ordersWsRequest("batch_cancel", `"orders":`+string(most)), replies: []string{ordersWsReply("batch_cancel", `{"count":49}`)}},
			ordersWsRoundTrip{request: ordersWsRequest("batch_cancel", `"orders":`+string(rest)), replies: []string{ordersWsReply("batch_cancel", `{"count":2}`)}},
		)
		status := make(map[string]string)
		require.NoError(t, ex.cancelSpotOrders(t.Context(), ids, status), "cancelSpotOrders must not error")
		assert.Equal(t, allCancelled(ids), status, "cancelSpotOrders should record each order's outcome")
		ex.spotOrders.mu.Lock()
		defer ex.spotOrders.mu.Unlock()
		assert.Empty(t, ex.spotOrders.accounts, "cancelSpotOrders should read no order the private websocket cancelled, as its report follows")
	})

	t.Run("over 50 left by their batches over the private websocket", func(t *testing.T) {
		t.Parallel()
		ex := newRouteTestExchange(t, map[string][]byte{"/0/private/QueryOrders": []byte(`{"error":[],"result":{}}`)})
		trips := []ordersWsRoundTrip{
			{request: ordersWsRequest("batch_cancel", `"orders":`+string(most)), replies: []string{ordersWsReply("batch_cancel", `{"count":0}`)}},
			{request: ordersWsRequest("batch_cancel", `"orders":`+string(rest)), replies: []string{ordersWsReply("batch_cancel", `{"count":0}`)}},
			{request: ordersWsRequest("cancel_order", `"order_id":`+string(firstChunk))},
			{request: ordersWsRequest("cancel_order", `"order_id":["`+ids[50]+`"]`), replies: []string{ordersWsRejection("cancel_order", "EOrder:Unknown order")}},
		}
		for _, id := range ids[:50] {
			trips[2].replies = append(trips[2].replies, ordersWsReply("cancel_order", `{"order_id":"`+id+`"}`))
		}
		useOrdersTestWebsocket(t, ex, trips...)
		exp := allCancelled(ids)
		exp[ids[50]] = "API error response: EOrder:Unknown order"
		status := make(map[string]string)
		require.NoError(t, ex.cancelSpotOrders(t.Context(), ids, status), "cancelSpotOrders must not error")
		assert.Equal(t, exp, status, "cancelSpotOrders should cancel on their own the orders their batches left, up to 50 to a request")
	})

	t.Run("request failing over the private websocket", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/0/private/GetWebSocketsToken", r.URL.Path, "only the websocket token should be requested")
			_, _ = w.Write([]byte(`{"error":["EAPI:Invalid key"]}`))
		})
		useOrdersTestWebsocket(t, ex)
		ex.wsToken = heldWebsocketToken{}
		status := make(map[string]string)
		err := ex.cancelSpotOrders(t.Context(), ids[:2], status)
		require.ErrorIs(t, err, request.ErrAuthRequestFailed, "cancelSpotOrders must return the request's error")
		assert.Empty(t, status, "cancelSpotOrders should record no outcome for orders it could not ask Kraken to cancel")
	})

	t.Run("in batches of up to 50 over REST", func(t *testing.T) {
		t.Parallel()
		var (
			mu    sync.Mutex
			paths []string
		)
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			body := tradingRequestBody(t, r)
			mu.Lock()
			defer mu.Unlock()
			paths = append(paths, r.URL.Path)
			if len(paths) == 1 {
				assert.JSONEq(t, `{"orders":`+string(most)+`}`, body, "Cancel Order Batch should leave two orders for the second batch")
				_, _ = w.Write([]byte(`{"error":[],"result":{"count":49}}`))
				return
			}
			assert.JSONEq(t, `{"orders":`+string(rest)+`}`, body, "Cancel Order Batch should cancel the last two orders together")
			_, _ = w.Write([]byte(`{"error":[],"result":{"count":2}}`))
		})
		status := make(map[string]string)
		require.NoError(t, ex.cancelSpotOrders(t.Context(), ids, status), "cancelSpotOrders must not error")
		assert.Equal(t, allCancelled(ids), status, "cancelSpotOrders should record each order as cancelled")
		for _, id := range ids {
			assert.Truef(t, ex.finishedSpotOrders.Contains(id), "cancelSpotOrders should remember cancelled order %s, though no websocket is connected", id)
		}
		mu.Lock()
		defer mu.Unlock()
		assert.Equal(t, []string{"/0/private/CancelOrderBatch", "/0/private/CancelOrderBatch"}, paths, "cancelSpotOrders should cancel no order on its own")
	})

	t.Run("every batch sent before an order is looked up", func(t *testing.T) {
		t.Parallel()
		orderIDs := append(slices.Clone(ids), "OCZZXY-PZQ2L-VF3GJA")
		secondChunk, err := json.Marshal(orderIDs[50:])
		require.NoError(t, err, "Marshal must not error")
		const unknown, refusal = "EOrder:Unknown order", "EOrder:Rate limit exceeded"
		orders := map[string]any{ids[0]: map[string]string{"status": "closed"}}
		first := map[string]string{ids[0]: "API error response: " + unknown}
		for _, id := range ids[1:50] {
			orders[id] = map[string]string{"status": "canceled"}
			first[id] = order.Cancelled.String()
		}
		lookup, err := json.Marshal(map[string]any{"error": []string{}, "result": orders})
		require.NoError(t, err, "Marshal must not error")
		both := maps.Clone(first)
		both[orderIDs[50]], both[orderIDs[51]] = order.Cancelled.String(), order.Cancelled.String()
		for _, tc := range []struct {
			name    string
			refused int
			exp     map[string]string
			err     error
		}{
			{name: "both accepted", exp: both},
			{name: "the first refused", refused: 1, exp: map[string]string{}, err: errAPIResponse},
			{name: "the second refused", refused: 2, exp: first, err: errAPIResponse},
		} {
			for transport, overWebsocket := range map[string]bool{"REST": false, "the private websocket": true} {
				t.Run(tc.name+" over "+transport, func(t *testing.T) {
					t.Parallel()
					var mu sync.Mutex
					paths := []string{}
					ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
						mu.Lock()
						defer mu.Unlock()
						paths = append(paths, r.URL.Path)
						switch {
						case r.URL.Path == "/0/private/QueryOrders":
							_, _ = w.Write(lookup)
						case r.URL.Path == "/0/private/CancelOrder":
							_, _ = w.Write([]byte(`{"error":["` + unknown + `"]}`))
						case len(paths) == tc.refused:
							_, _ = w.Write([]byte(`{"error":["` + refusal + `"]}`))
						case len(paths) == 1:
							_, _ = w.Write([]byte(`{"error":[],"result":{"count":49}}`))
						default:
							_, _ = w.Write([]byte(`{"error":[],"result":{"count":2}}`))
						}
					})
					exp := []string{"/0/private/CancelOrderBatch", "/0/private/CancelOrderBatch", "/0/private/QueryOrders", "/0/private/CancelOrder"}
					trips := []ordersWsRoundTrip{
						{request: ordersWsRequest("batch_cancel", `"orders":`+string(firstChunk)), replies: []string{ordersWsReply("batch_cancel", `{"count":49}`)}},
						{request: ordersWsRequest("batch_cancel", `"orders":`+string(secondChunk)), replies: []string{ordersWsReply("batch_cancel", `{"count":2}`)}},
						{request: ordersWsRequest("cancel_order", `"order_id":["`+ids[0]+`"]`), replies: []string{ordersWsRejection("cancel_order", unknown)}},
					}
					if tc.refused != 0 {
						trips[tc.refused-1].replies = []string{ordersWsRejection("batch_cancel", refusal)}
					}
					if tc.refused == 1 {
						exp, trips = exp[:1], trips[:1]
					}
					if overWebsocket {
						exp = slices.DeleteFunc(exp, func(path string) bool { return path != "/0/private/QueryOrders" })
						useOrdersTestWebsocket(t, ex, trips...)
					}
					status := make(map[string]string)
					require.ErrorIs(t, ex.cancelSpotOrders(t.Context(), orderIDs, status), tc.err, "cancelSpotOrders must return the expected error")
					assert.Equal(t, tc.exp, status, "cancelSpotOrders should record the outcome of each order of the batches Kraken accepted")
					mu.Lock()
					defer mu.Unlock()
					assert.Equal(t, exp, paths, "cancelSpotOrders should send every batch until one is refused, then look up and cancel alone the orders left")
				})
			}
		}
	})

	t.Run("batch over REST cancelling fewer than its two orders", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			count int
			// lookup answers Query Orders Info and alone Cancel Order, which a case without one must not call
			lookup, alone string
			status        string
		}{
			{name: "neither, unknown to Kraken", lookup: `{"error":[],"result":{}}`, alone: `{"error":["EOrder:Unknown order"]}`, status: "API error response: EOrder:Unknown order"},
			{name: "neither, which cannot be looked up", lookup: `{"error":["EService:Unavailable"]}`, alone: `{"error":[],"result":{"count":1}}`, status: order.Cancelled.String()},
			{name: "one, neither of which can be looked up", count: 1, lookup: `{"error":["EService:Unavailable"]}`, status: "cancellation unconfirmed: API error response: EService:Unavailable"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					_ = tradingRequestBody(t, r)
					switch r.URL.Path {
					case "/0/private/CancelOrderBatch":
						_, _ = w.Write([]byte(`{"error":[],"result":{"count":` + strconv.Itoa(tc.count) + `}}`))
					case "/0/private/QueryOrders":
						_, _ = w.Write([]byte(tc.lookup))
					case "/0/private/CancelOrder":
						assert.NotEmpty(t, tc.alone, "cancelSpotOrders should not cancel an order again that its batch may have cancelled")
						_, _ = w.Write([]byte(tc.alone))
					default:
						assert.Failf(t, "only Cancel Order Batch, Cancel Order and Query Orders Info should be called", "%s", r.URL.Path)
					}
				})
				status := make(map[string]string)
				require.NoError(t, ex.cancelSpotOrders(t.Context(), ids[:2], status), "cancelSpotOrders must not error")
				assert.Equal(t, map[string]string{ids[0]: tc.status, ids[1]: tc.status}, status, "cancelSpotOrders should record what became of each order")
			})
		}
	})

	t.Run("Cancel Order Batch failing", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/0/private/CancelOrderBatch", r.URL.Path, "cancelSpotOrders should call Cancel Order Batch")
			_, _ = w.Write([]byte(`{"error":["EGeneral:Invalid arguments"]}`))
		})
		status := make(map[string]string)
		err := ex.cancelSpotOrders(t.Context(), ids[:2], status)
		require.ErrorIs(t, err, errAPIResponse, "cancelSpotOrders must return Cancel Order Batch's error")
		assert.Empty(t, status, "cancelSpotOrders should record no outcome when the batch request fails")
	})

	t.Run("orders cancelled over REST read for their totals", func(t *testing.T) {
		t.Parallel()
		t.Run("a batch cancelled before a later one failed", func(t *testing.T) {
			t.Parallel()
			orderIDs := append(slices.Clone(ids), "OCZZXY-PZQ2L-VF3GJA")
			server := &finishedSpotOrdersServer{replies: []string{cancelledReply(ids[:50])}}
			read := server.handle(t)
			var batches atomic.Int32
			ex := newRESTCancelTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/0/private/QueryOrders" {
					read(w, r)
					return
				}
				assert.Equal(t, "/0/private/CancelOrderBatch", r.URL.Path, "cancelSpotOrders should call Cancel Order Batch")
				_ = tradingRequestBody(t, r)
				if batches.Add(1) == 1 {
					_, _ = w.Write([]byte(`{"error":[],"result":{"count":50}}`))
					return
				}
				_, _ = w.Write([]byte(`{"error":["EGeneral:Invalid arguments"]}`))
			})
			status := make(map[string]string)
			require.ErrorIs(t, ex.cancelSpotOrders(t.Context(), orderIDs, status), errAPIResponse, "cancelSpotOrders must return the failing batch's error")
			assert.Equal(t, [][]string{slices.Sorted(slices.Values(ids[:50]))}, server.allReads(t, ex), "the read should ask for the orders the first batch cancelled alone")
		})

		t.Run("orders a batch left open, each cancelled on its own", func(t *testing.T) {
			t.Parallel()
			// The orders are looked up before each is cancelled on its own; the read that follows finds the one cancelled
			server := &finishedSpotOrdersServer{replies: []string{`{"error":[],"result":{}}`, strings.ReplaceAll(queryOrdersReply(t, "canceled", 0, 0), finishedSpotOrderID, ids[0])}}
			read := server.handle(t)
			ex := newRESTCancelTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/0/private/QueryOrders" {
					read(w, r)
					return
				}
				body := tradingRequestBody(t, r)
				switch r.URL.Path {
				case "/0/private/CancelOrderBatch":
					_, _ = w.Write([]byte(`{"error":[],"result":{"count":0}}`))
				case "/0/private/CancelOrder":
					if strings.Contains(body, ids[1]) {
						_, _ = w.Write([]byte(`{"error":["EOrder:Unknown order"]}`))
						return
					}
					_, _ = w.Write([]byte(`{"error":[],"result":{"count":1}}`))
				default:
					assert.Failf(t, "only Cancel Order Batch, Cancel Order and Query Orders Info should be called", "%s", r.URL.Path)
				}
			})
			status := make(map[string]string)
			require.NoError(t, ex.cancelSpotOrders(t.Context(), ids[:2], status), "cancelSpotOrders must not error")
			assert.Equal(t, [][]string{{ids[0], ids[1]}, {ids[0]}}, server.allReads(t, ex), "the orders should be looked up together, then the one cancelled read alone")
		})

		t.Run("an order Kraken reported pending cancellation", func(t *testing.T) {
			t.Parallel()
			server := &finishedSpotOrdersServer{replies: []string{queryOrdersReply(t, "canceled", 0, 0)}}
			read := server.handle(t)
			ex := newRESTCancelTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/0/private/QueryOrders" {
					read(w, r)
					return
				}
				assert.Equal(t, "/0/private/CancelOrder", r.URL.Path, "cancelSpotOrders should call Cancel Order")
				assert.JSONEq(t, `{"txid":"`+finishedSpotOrderID+`"}`, tradingRequestBody(t, r), "Cancel Order should cancel the order")
				_, _ = w.Write([]byte(`{"error":[],"result":{"count":1,"pending":true}}`))
			})
			status := make(map[string]string)
			require.NoError(t, ex.cancelSpotOrders(t.Context(), []string{finishedSpotOrderID}, status), "cancelSpotOrders must not error")
			assert.Equal(t, map[string]string{finishedSpotOrderID: order.PendingCancel.String()}, status, "cancelSpotOrders should record the order pending cancellation")
			assert.Equal(t, [][]string{{finishedSpotOrderID}}, server.allReads(t, ex), "the read should ask for the order pending cancellation")
		})

		t.Run("a batch cancelled while the websocket is still connecting", func(t *testing.T) {
			t.Parallel()
			server := &finishedSpotOrdersServer{replies: []string{cancelledReply(ids[:2])}}
			read := server.handle(t)
			ex := newConnectingRESTCancelTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/0/private/QueryOrders" {
					read(w, r)
					return
				}
				assert.Equal(t, "/0/private/CancelOrderBatch", r.URL.Path, "cancelSpotOrders should call Cancel Order Batch")
				_ = tradingRequestBody(t, r)
				_, _ = w.Write([]byte(`{"error":[],"result":{"count":2}}`))
			})
			status := make(map[string]string)
			require.NoError(t, ex.cancelSpotOrders(t.Context(), ids[:2], status), "cancelSpotOrders must not error")
			assert.Equal(t, [][]string{slices.Sorted(slices.Values(ids[:2]))}, server.allReads(t, ex), "the read should ask for the orders the batch cancelled")
		})
	})

	t.Run("an order named more than once cancelled once", func(t *testing.T) {
		t.Parallel()
		t.Run("over REST", func(t *testing.T) {
			t.Parallel()
			server := &finishedSpotOrdersServer{replies: []string{cancelledReply(ids[:50])}}
			read := server.handle(t)
			var (
				mu    sync.Mutex
				paths []string
			)
			ex := newRESTCancelTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				paths = append(paths, r.URL.Path)
				mu.Unlock()
				switch r.URL.Path {
				case "/0/private/QueryOrders":
					read(w, r)
				case "/0/private/CancelOrderBatch":
					assert.JSONEq(t, `{"orders":`+string(firstChunk)+`}`, tradingRequestBody(t, r), "Cancel Order Batch should cancel each order once, in the order first named")
					_, _ = w.Write([]byte(`{"error":[],"result":{"count":50}}`))
				default:
					_ = tradingRequestBody(t, r)
					_, _ = w.Write([]byte(`{"error":["EOrder:Unknown order"]}`))
				}
			})
			status := make(map[string]string)
			require.NoError(t, ex.cancelSpotOrders(t.Context(), append(slices.Clone(ids[:50]), ids[0]), status), "cancelSpotOrders must not error")
			assert.Equal(t, allCancelled(ids[:50]), status, "cancelSpotOrders should record the repeated order as cancelled")
			assert.Equal(t, [][]string{slices.Sorted(slices.Values(ids[:50]))}, server.allReads(t, ex), "the read should ask for each cancelled order, the repeated one included")
			mu.Lock()
			defer mu.Unlock()
			assert.Equal(t, []string{"/0/private/CancelOrderBatch", "/0/private/QueryOrders"}, paths, "cancelSpotOrders should not cancel the repeated order again")
		})

		t.Run("over the private websocket within a request", func(t *testing.T) {
			t.Parallel()
			ex := newOrdersWsTestExchange(t, ordersWsRoundTrip{
				request: ordersWsRequest("batch_cancel", `"orders":["`+ids[0]+`","`+ids[1]+`"]`),
				replies: []string{ordersWsReply("batch_cancel", `{"count":2}`)},
			})
			status := make(map[string]string)
			named := []string{ids[0], ids[1], ids[0]}
			require.NoError(t, ex.cancelSpotOrders(t.Context(), named, status), "cancelSpotOrders must not error")
			assert.Equal(t, map[string]string{ids[0]: order.Cancelled.String(), ids[1]: order.Cancelled.String()}, status, "cancelSpotOrders should cancel each order once")
			assert.Equal(t, []string{ids[0], ids[1], ids[0]}, named, "cancelSpotOrders should leave the caller's IDs as they are")
		})

		t.Run("over the private websocket across requests", func(t *testing.T) {
			t.Parallel()
			ex := newOrdersWsTestExchange(t, ordersWsRoundTrip{request: ordersWsRequest("batch_cancel", `"orders":`+string(firstChunk)), replies: []string{ordersWsReply("batch_cancel", `{"count":50}`)}})
			status := make(map[string]string)
			require.NoError(t, ex.cancelSpotOrders(t.Context(), append(slices.Clone(ids[:50]), ids[0]), status), "cancelSpotOrders must not error")
			assert.Equal(t, allCancelled(ids[:50]), status, "cancelSpotOrders should cancel the repeated order once, in the first request")
		})
	})

	if !mockTests || e.HTTPRecording {
		return
	}
	t.Run("order Kraken does not know cancelled on its own over REST", func(t *testing.T) {
		t.Parallel()
		status := make(map[string]string)
		require.NoError(t, e.cancelSpotOrders(t.Context(), []string{"OZJW0T-MIQ3C-5NATAU"}, status), "cancelSpotOrders must not error")
		assert.Equal(t, map[string]string{"OZJW0T-MIQ3C-5NATAU": "API error response: EOrder:Unknown order"}, status, "cancelSpotOrders should record Kraken's error")
	})
}

func TestCancelEverySpotOrder(t *testing.T) {
	t.Parallel()
	const listed, denied = "OZJW0T-MIQ3C-5NATAU", `{"error":["EGeneral:Permission denied"]}`
	accepted := func(count int) []ordersWsRoundTrip {
		return []ordersWsRoundTrip{{
			request: `{"method":"cancel_all","params":{"token":"` + wsTradingTestToken + `"}}`,
			replies: []string{ordersWsReply("cancel_all", `{"count":`+strconv.Itoa(count)+`}`)},
		}}
	}
	refused := accepted(0)
	refused[0].replies = []string{ordersWsRejection("cancel_all", "EGeneral:Internal error")}
	for _, tc := range []struct {
		name   string
		listed []string
		// reply is Cancel All Orders', and trips what is sent over the private websocket, which holds the token of
		// another account when key is set
		reply string
		trips []ordersWsRoundTrip
		key   string
		exp   map[string]string
		err   error
	}{
		{name: "orders not listed", reply: `{"error":[],"result":{"count":2}}`, exp: map[string]string{"Unknown:1": order.Cancelled.String(), "Unknown:2": order.Cancelled.String()}},
		{name: "orders pending cancellation", reply: `{"error":[],"result":{"count":1,"pending":true}}`, exp: map[string]string{"Unknown:1": order.PendingCancel.String()}},
		{name: "the order listed", listed: []string{listed}, reply: `{"error":[],"result":{"count":1}}`, exp: map[string]string{listed: order.Cancelled.String()}},
		{name: "the order listed and one placed since", listed: []string{listed}, reply: `{"error":[],"result":{"count":2}}`, exp: map[string]string{listed: order.Cancelled.String(), "Unknown:2": order.Cancelled.String()}},
		{name: "the order listed, which has finished", listed: []string{listed}, reply: `{"error":[],"result":{"count":0}}`, exp: map[string]string{listed: order.ErrOrderNotFound.Error()}},
		{name: "a request refused over REST", listed: []string{listed}, reply: denied, trips: accepted(1), exp: map[string]string{listed: order.Cancelled.String()}},
		{name: "a request refused over both", reply: denied, trips: refused, exp: map[string]string{}, err: errPermissionDenied},
		{name: "a request refused over REST, the websocket's token another account's", reply: denied, trips: accepted(0)[:0], key: "another-key", exp: map[string]string{}, err: errPermissionDenied},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/0/private/CancelAll", r.URL.Path, "cancelEverySpotOrder should call Cancel All Orders")
				_, _ = w.Write([]byte(tc.reply))
			})
			if tc.trips != nil {
				useOrdersTestWebsocket(t, ex, tc.trips...)
				creds, err := ex.GetCredentials(t.Context())
				require.NoError(t, err, "GetCredentials must not error")
				ex.wsToken.credentials = *creds
				if tc.key != "" {
					ex.wsToken.credentials.Key = tc.key
				}
				// The token decides, whether or not the connection streams the account's feeds
				ex.wsPrivateAccount.Store(nil)
			}
			status := make(map[string]string)
			err := ex.cancelEverySpotOrder(t.Context(), tc.listed, status)
			require.ErrorIs(t, err, tc.err, "cancelEverySpotOrder must return the expected error")
			if tc.err != nil && len(tc.trips) != 0 {
				assert.ErrorContains(t, err, "EGeneral:Internal error", "cancelEverySpotOrder should return the websocket's refusal too")
			}
			assert.Equal(t, tc.exp, status, "cancelEverySpotOrder should record as many orders cancelled as Kraken reports, those listed first")
			assert.Equal(t, tc.trips == nil && len(tc.listed) != 0, ex.finishedSpotOrders.Contains(listed), "cancelEverySpotOrder should remember an order listed once REST has cancelled every order")
		})
	}

	t.Run("a request refused over REST while the private connection is down", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte(denied)) })
		creds, err := ex.GetCredentials(t.Context())
		require.NoError(t, err, "GetCredentials must not error")
		ex.wsToken.credentials = *creds
		err = ex.cancelEverySpotOrder(t.Context(), nil, make(map[string]string))
		require.ErrorIs(t, err, errPermissionDenied, "cancelEverySpotOrder must return Kraken's refusal")
		assert.NotContains(t, err.Error(), "websocket", "cancelEverySpotOrder should send nothing over a connection that is down")
	})

	t.Run("the order listed read for its totals", func(t *testing.T) {
		t.Parallel()
		server := &finishedSpotOrdersServer{replies: []string{queryOrdersReply(t, "canceled", 4, 0.2766)}}
		read := server.handle(t)
		ex := newRESTCancelTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/0/private/CancelAll" {
				_, _ = w.Write([]byte(`{"error":[],"result":{"count":1}}`))
				return
			}
			read(w, r)
		})
		require.NoError(t, ex.cancelEverySpotOrder(t.Context(), []string{finishedSpotOrderID}, make(map[string]string)), "cancelEverySpotOrder must not error")
		assert.Equal(t, [][]string{{finishedSpotOrderID}}, server.allReads(t, ex), "an order cancelled over REST should be read")
	})
}

func TestHoldsWebsocketToken(t *testing.T) {
	t.Parallel()
	ex := newHTTPTestExchange(t, func(_ http.ResponseWriter, r *http.Request) {
		assert.Failf(t, "holdsWebsocketToken should request nothing", "%s", r.URL.Path)
	})
	assert.False(t, ex.holdsWebsocketToken(t.Context()), "holdsWebsocketToken should be false without a token")
	creds, err := ex.GetCredentials(t.Context())
	require.NoError(t, err, "GetCredentials must not error")
	ex.wsToken.credentials = *creds
	assert.True(t, ex.holdsWebsocketToken(t.Context()), "holdsWebsocketToken should be true with a token of the request's account")
	anotherKey, anotherSecret := *creds, *creds
	anotherKey.Key, anotherSecret.Secret = "another-key", "another-secret"
	for name, other := range map[string]*accounts.Credentials{"another key": &anotherKey, "another secret": &anotherSecret} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ctx := accounts.DeployCredentialsToContext(t.Context(), other)
			_, err := ex.GetCredentials(ctx)
			require.NoError(t, err, "GetCredentials must not error")
			assert.False(t, ex.holdsWebsocketToken(ctx), "holdsWebsocketToken should be false for a request of another account")
		})
	}

	t.Run("credentials are missing", func(t *testing.T) {
		t.Parallel()
		assert.False(t, newKeylessTestExchange(t).holdsWebsocketToken(t.Context()), "holdsWebsocketToken should be false for a request without credentials")
	})
}

func TestCancelAllOrders(t *testing.T) { //nolint:tparallel // serial, so cancelling every order cannot cancel one that a parallel test placed
	_, err := e.CancelAllOrders(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrCancelOrderIsNil, "CancelAllOrders must reject a nil cancellation")
	_, err = e.CancelAllOrders(t.Context(), &order.Cancel{Exchange: e.Name, AssetType: asset.Margin})
	require.ErrorIs(t, err, asset.ErrNotSupported, "CancelAllOrders must reject an unsupported asset")
	failing := newOrdersFailingExchange(t)
	// The cases share failing in order, so each also checks that a call keeps nothing from the last
	for _, a := range []asset.Item{asset.Spot, asset.Futures} {
		t.Run(a.String()+" request failing", func(t *testing.T) {
			_, err = failing.CancelAllOrders(t.Context(), &order.Cancel{Exchange: failing.Name, AssetType: a})
			assert.ErrorIsf(t, err, errAPIResponse, "CancelAllOrders should return the %s request's error", a)
		})
	}

	t.Run("every spot order in one request", func(t *testing.T) {
		t.Parallel()
		const denied, open = `{"error":["EGeneral:Permission denied"]}`, `{"error":[],"result":{"open":{"OZJW0T-MIQ3C-5NATAU":{"status":"open"}}}}`
		const accepted, limited = `{"error":[],"result":{"count":1}}`, `{"error":["EOrder:Rate limit exceeded"]}`
		for _, tc := range []struct {
			name    string
			cancel  order.Cancel
			listing string
			// alone answers Cancel Order and reply Cancel All Orders, which a case without one must not call
			alone, reply string
			exp          map[string]string
			err          error
		}{
			{name: "a listing the API key lacks the permission for", listing: denied, reply: `{"error":[],"result":{"count":2}}`, exp: map[string]string{"Unknown:1": order.Cancelled.String(), "Unknown:2": order.Cancelled.String()}},
			{name: "a listing refused for its rate", cancel: order.Cancel{Side: order.AnySide, Type: order.AnyType}, listing: `{"error":["EAPI:Rate limit exceeded"]}`, reply: `{"error":[],"result":{"count":1,"pending":true}}`, exp: map[string]string{"Unknown:1": order.PendingCancel.String()}},
			{name: "a listing and cancellation refused", listing: denied, reply: denied, exp: map[string]string{}, err: errPermissionDenied},
			{name: "one order listed", listing: open, alone: accepted, exp: map[string]string{"OZJW0T-MIQ3C-5NATAU": order.Cancelled.String()}},
			{name: "one order listed, which has filled", listing: open, alone: `{"error":["EOrder:Unknown order"]}`, exp: map[string]string{"OZJW0T-MIQ3C-5NATAU": errAPIResponse.Error() + ": EOrder:Unknown order"}},
			{name: "one order listed, whose cancellation Kraken counts as none", listing: open, alone: `{"error":[],"result":{"count":0}}`, exp: map[string]string{"OZJW0T-MIQ3C-5NATAU": order.ErrCancelFailed.Error() + ": Kraken cancelled no order"}},
			{name: "one order listed, past its pair's trading limit", listing: open, alone: limited, reply: accepted, exp: map[string]string{"OZJW0T-MIQ3C-5NATAU": order.Cancelled.String()}},
			{name: "one order listed, past the limit on calls", listing: open, alone: `{"error":["EAPI:Rate limit exceeded"]}`, exp: map[string]string{"OZJW0T-MIQ3C-5NATAU": errAPIResponse.Error() + ": EAPI:Rate limit exceeded"}},
			{name: "one order listed, past its pair's trading limit, and Cancel All Orders refused", listing: open, alone: limited, reply: denied, exp: map[string]string{"OZJW0T-MIQ3C-5NATAU": errAPIResponse.Error() + ": EOrder:Rate limit exceeded"}, err: errPermissionDenied},
			{name: "no order listed", listing: `{"error":[],"result":{"open":{}}}`, exp: map[string]string{}},
			{name: "a pair's orders not listed", cancel: order.Cancel{Pair: spotTestPair}, listing: denied, exp: map[string]string{}, err: errPermissionDenied},
			{name: "a base's orders not listed", cancel: order.Cancel{Pair: partialTestPairs[0]}, listing: denied, exp: map[string]string{}, err: errPermissionDenied},
			{name: "a quote's orders not listed", cancel: order.Cancel{Pair: partialTestPairs[1]}, listing: denied, exp: map[string]string{}, err: errPermissionDenied},
			{name: "a side's orders not listed", cancel: order.Cancel{Side: order.Buy}, listing: denied, exp: map[string]string{}, err: errPermissionDenied},
			{name: "an order type's orders not listed", cancel: order.Cancel{Type: order.Limit}, listing: denied, exp: map[string]string{}, err: errPermissionDenied},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					assert.Equal(t, "callers-key", r.Header.Get("API-Key"), "CancelAllOrders should sign every request with the call's credentials")
					switch r.URL.Path {
					case "/0/private/CancelAll":
						assert.NotEmpty(t, tc.reply, "CancelAllOrders should cancel no orders but those asked for")
						_, _ = w.Write([]byte(tc.reply))
					case "/0/private/CancelOrder":
						assert.NotEmpty(t, tc.alone, "CancelAllOrders should cancel on its own only an order that is the only one")
						_, _ = w.Write([]byte(tc.alone))
					default:
						assert.Equal(t, "/0/private/OpenOrders", r.URL.Path, "CancelAllOrders should list the open orders")
						_, _ = w.Write([]byte(tc.listing))
					}
				})
				tc.cancel.Exchange, tc.cancel.AssetType = ex.Name, asset.Spot
				ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "callers-key", Secret: testSecret})
				resp, err := ex.CancelAllOrders(ctx, &tc.cancel)
				require.ErrorIs(t, err, tc.err, "CancelAllOrders must return the expected error")
				assert.Equal(t, tc.exp, resp.Status, "CancelAllOrders should report as many orders as Kraken cancelled, and any it refused to")
			})
		}
	})

	t.Run("every spot order over the private websocket", func(t *testing.T) {
		t.Parallel()
		every := ordersWsRoundTrip{request: `{"method":"cancel_all","params":{"token":"` + wsTradingTestToken + `"}}`}
		accepted, none, refused := every, every, every
		accepted.replies, none.replies = []string{ordersWsReply("cancel_all", `{"count":2}`)}, []string{ordersWsReply("cancel_all", `{"count":0}`)}
		refused.replies = []string{ordersWsRejection("cancel_all", "EGeneral:Internal error")}
		alone := ordersWsRoundTrip{
			request: `{"method":"cancel_order","params":{"order_id":["OZJW0T-MIQ3C-5NATAU"],"token":"` + wsTradingTestToken + `"}}`,
			replies: []string{ordersWsReply("cancel_order", `{"order_id":"OZJW0T-MIQ3C-5NATAU"}`)},
		}
		for _, tc := range []struct {
			name     string
			cancel   order.Cancel
			trips    []ordersWsRoundTrip
			listings int32
			exp      map[string]string
			err      error
		}{
			{name: "accepted", trips: []ordersWsRoundTrip{accepted}, exp: map[string]string{"Unknown:1": order.Cancelled.String(), "Unknown:2": order.Cancelled.String()}},
			{name: "accepted for any side and type", cancel: order.Cancel{Side: order.AnySide, Type: order.AnyType}, trips: []ordersWsRoundTrip{accepted}, exp: map[string]string{"Unknown:1": order.Cancelled.String(), "Unknown:2": order.Cancelled.String()}},
			{name: "accepted with none open", trips: []ordersWsRoundTrip{none}, exp: map[string]string{}},
			{name: "refused, and the order listed cancelled", trips: []ordersWsRoundTrip{refused, alone}, listings: 1, exp: map[string]string{"OZJW0T-MIQ3C-5NATAU": order.Cancelled.String()}},
			{name: "a base alone", cancel: order.Cancel{Pair: partialTestPairs[0]}, listings: 1, exp: map[string]string{}, err: currency.ErrCurrencyNotSupported},
			{name: "a quote alone", cancel: order.Cancel{Pair: partialTestPairs[1]}, listings: 1, exp: map[string]string{}, err: currency.ErrCurrencyNotSupported},
			{name: "a side without open orders", cancel: order.Cancel{Side: order.Sell}, listings: 1, exp: map[string]string{}},
			{name: "an order type without open orders", cancel: order.Cancel{Type: order.StopLimit}, listings: 1, exp: map[string]string{}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var listings atomic.Int32
				ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					listings.Add(1)
					assert.Equal(t, "/0/private/OpenOrders", r.URL.Path, "CancelAllOrders should ask over REST only for the open orders")
					_, _ = w.Write([]byte(`{"error":[],"result":{"open":{"OZJW0T-MIQ3C-5NATAU":{"descr":{"pair":"XBTUSD","ordertype":"limit","type":"buy"},"status":"open"}}}}`))
				})
				useOrdersTestWebsocket(t, ex, tc.trips...)
				tc.cancel.Exchange, tc.cancel.AssetType = ex.Name, asset.Spot
				resp, err := ex.CancelAllOrders(t.Context(), &tc.cancel)
				require.ErrorIs(t, err, tc.err, "CancelAllOrders must return the expected error")
				assert.Equal(t, tc.exp, resp.Status, "CancelAllOrders should report as many orders as Kraken cancelled")
				assert.Equal(t, tc.listings, listings.Load(), "CancelAllOrders should list the open orders once, unless it cancels every one")
			})
		}
	})

	t.Run("every spot order over a private websocket that leaves the request unanswered", func(t *testing.T) {
		t.Parallel()
		// The wait for a reply passes in the bubble's time
		synctest.Test(t, func(t *testing.T) {
			ex := newHTTPTestExchange(t, func(_ http.ResponseWriter, r *http.Request) {
				assert.Failf(t, "CancelAllOrders should not go on to orders placed since", "%s", r.URL.Path)
			})
			useTestWebsocketToken(ex)
			var sent atomic.Int32
			useBubbleWebsocket(t, ex, wsPrivateConnection, func(testing.TB, []byte, *gws.Conn) error {
				sent.Add(1)
				return nil
			})
			holdTestExecutionsSubscription(t, ex)
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Exchange: ex.Name, AssetType: asset.Spot})
			assert.ErrorIs(t, err, websocket.ErrSignatureTimeout, "CancelAllOrders should return the timeout, as Kraken may have cancelled the orders")
			assert.Empty(t, resp.Status, "CancelAllOrders should report no order as cancelled without a reply")
			assert.EqualValues(t, 1, sent.Load(), "CancelAllOrders should ask once, as asking again could cancel orders placed since")
		})
	})

	t.Run("several spot orders listed, their batch cancelling none and each past its pair's trading limit", func(t *testing.T) {
		t.Parallel()
		ex := newRouteTestExchange(t, map[string][]byte{
			"/0/private/OpenOrders":       []byte(`{"error":[],"result":{"open":{"OZJW0T-MIQ3C-5NATAU":{"status":"open"},"OM5CRX-N2HAL-GFGWE9":{"status":"open"}}}}`),
			"/0/private/CancelOrderBatch": []byte(`{"error":[],"result":{"count":0}}`),
			"/0/private/QueryOrders":      []byte(`{"error":[],"result":{}}`),
			"/0/private/CancelOrder":      []byte(`{"error":["EOrder:Rate limit exceeded"]}`),
		})
		resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Exchange: ex.Name, AssetType: asset.Spot})
		require.NoError(t, err, "CancelAllOrders must not error")
		limited := errAPIResponse.Error() + ": EOrder:Rate limit exceeded"
		assert.Equal(t, map[string]string{"OZJW0T-MIQ3C-5NATAU": limited, "OM5CRX-N2HAL-GFGWE9": limited}, resp.Status, "CancelAllOrders should report each refusal, as Cancel All Orders would not say which orders it cancelled")
	})

	t.Run("one spot order listed, whose cancellation does not reach Kraken", func(t *testing.T) {
		t.Parallel()
		var listings atomic.Int32
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/0/private/OpenOrders" {
				listings.Add(1)
				_, _ = w.Write([]byte(`{"error":[],"result":{"open":{"OZJW0T-MIQ3C-5NATAU":{"status":"open"}}}}`))
				return
			}
			assert.Equal(t, "/0/private/GetWebSocketsToken", r.URL.Path, "only the websocket token should be requested")
			_, _ = w.Write([]byte(`{"error":["EAPI:Invalid key"]}`))
		})
		useOrdersTestWebsocket(t, ex)
		ex.wsToken = heldWebsocketToken{}
		_, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Exchange: ex.Name, AssetType: asset.Spot})
		require.ErrorIs(t, err, request.ErrAuthRequestFailed, "CancelAllOrders must return the error of a request it could not send")
		assert.EqualValues(t, 1, listings.Load(), "CancelAllOrders should list the open orders once Kraken refuses a token for cancelling every one")
	})

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		for _, tc := range []struct {
			name   string
			cancel *order.Cancel
			exp    map[string]string
		}{
			{
				name:   "every spot order",
				cancel: &order.Cancel{AssetType: asset.Spot},
				exp:    map[string]string{"OQCLML-BW3P3-BUCMWZ": order.Cancelled.String(), "OHYO67-6LP66-HMQ437": order.Cancelled.String()},
			},
			{
				name:   "a spot pair's orders",
				cancel: &order.Cancel{AssetType: asset.Spot, Pair: spotTestPair},
				exp:    map[string]string{"OQCLML-BW3P3-BUCMWZ": order.Cancelled.String()},
			},
			{
				name:   "every futures order",
				cancel: &order.Cancel{AssetType: asset.Futures},
				exp: map[string]string{
					"d6e7f8a9-b0c1-4d2e-9f3a-4b5c6d7e8f90": order.Cancelled.String(),
					"a3b4c5d6-e7f8-4a1b-8c2d-3e4f5a6b7c8d": order.Cancelled.String(),
				},
			},
			{
				name:   "a futures pair without open orders",
				cancel: &order.Cancel{AssetType: asset.Futures, Pair: futuresTestPair},
				exp:    map[string]string{},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				tc.cancel.Exchange = e.Name
				resp, err := e.CancelAllOrders(t.Context(), tc.cancel)
				require.NoError(t, err, "CancelAllOrders must not error")
				if !mockTests || e.HTTPRecording {
					assert.NotNil(t, resp.Status, "CancelAllOrders should report the cancelled orders")
					return
				}
				assert.Equal(t, order.CancelAllResponse{Status: tc.exp}, resp, "CancelAllOrders should report each cancelled order")
			})
		}
		if !mockTests {
			return
		}
		t.Run("a spot pair's orders over the private websocket", func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			if ex.HTTPRecording {
				return
			}
			useOrdersTestWebsocket(t, ex, ordersWsRoundTrip{
				request: ordersWsRequest("cancel_order", `"order_id":["OQCLML-BW3P3-BUCMWZ"]`),
				replies: []string{ordersWsReply("cancel_order", `{"order_id":"OQCLML-BW3P3-BUCMWZ"}`)},
			})
			resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Exchange: ex.Name, AssetType: asset.Spot, Pair: spotTestPair})
			require.NoError(t, err, "CancelAllOrders must not error")
			assert.Equal(t, order.CancelAllResponse{Status: map[string]string{"OQCLML-BW3P3-BUCMWZ": order.Cancelled.String()}}, resp, "CancelAllOrders should cancel the pair's open orders over the private websocket")
		})
	})

	t.Run("orders of an ID, a time in force or a margin type alone", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(_ http.ResponseWriter, r *http.Request) {
			assert.Failf(t, "no order should be listed or cancelled", "%s", r.URL.Path)
		})
		for _, tc := range []struct {
			name   string
			cancel order.Cancel
			err    error
		}{
			{name: "order ID", cancel: order.Cancel{OrderID: "1"}, err: order.ErrCancelAllByOrderID},
			{name: "client order ID", cancel: order.Cancel{ClientOrderID: "1"}, err: order.ErrCancelAllByOrderID},
			{name: "order ID and client order ID", cancel: order.Cancel{OrderID: "1", ClientOrderID: "1"}, err: order.ErrCancelAllByOrderID},
			{name: "good till cancelled orders", cancel: order.Cancel{TimeInForce: order.GoodTillCancel}, err: order.ErrUnsupportedTimeInForce},
			{name: "a side's post only limit orders", cancel: order.Cancel{Side: order.Sell, Type: order.Limit, TimeInForce: order.PostOnly}, err: order.ErrUnsupportedTimeInForce},
			{name: "isolated margin orders", cancel: order.Cancel{MarginType: margin.Isolated}, err: margin.ErrMarginTypeUnsupported},
			{name: "a side's cross margin limit orders", cancel: order.Cancel{Side: order.Buy, Type: order.Limit, MarginType: margin.Multi}, err: margin.ErrMarginTypeUnsupported},
			{name: "cash orders", cancel: order.Cancel{MarginType: margin.NoMargin}, err: margin.ErrMarginTypeUnsupported},
		} {
			for _, a := range []asset.Item{asset.Spot, asset.Futures} {
				t.Run(a.String()+" "+tc.name, func(t *testing.T) {
					t.Parallel()
					c := tc.cancel
					c.Exchange, c.AssetType = ex.Name, a
					resp, err := ex.CancelAllOrders(t.Context(), &c)
					assert.ErrorIs(t, err, tc.err, "CancelAllOrders should refuse a cancellation it would widen to every order")
					assert.Empty(t, resp.Status, "CancelAllOrders should report no order when it refuses to cancel any")
				})
			}
		}
	})

	t.Run("orders of a side and type", func(t *testing.T) {
		t.Parallel()
		ethFutures := currency.NewPairWithDelimiter("PF", "ETHUSD", currency.UnderscoreDelimiter)
		for _, tc := range []struct {
			name   string
			cancel order.Cancel
			exp    []string
		}{
			{name: "a pair's buy limit orders, an iceberg order among them", cancel: order.Cancel{AssetType: asset.Spot, Pair: spotTestPair, Side: order.Buy, Type: order.Limit}, exp: []string{"OBUY-ICEBERG-XBT", "OBUY-LIMIT-XBT"}},
			{name: "sell orders, a cancel only pair's among them", cancel: order.Cancel{AssetType: asset.Spot, Side: order.Sell}, exp: []string{"OSELL-LIMIT-WAVES", "OSELL-SETTLE-ETH", "OSELL-STOP-XBT", "OSELL-TP-ETH", "OSELL-TPL-ETH", "OSELL-TRAIL-XBT"}},
			{name: "limit orders, a cancel only pair's among them", cancel: order.Cancel{AssetType: asset.Spot, Type: order.Limit}, exp: []string{"OBUY-ICEBERG-XBT", "OBUY-LIMIT-ETH", "OBUY-LIMIT-XBT", "OSELL-LIMIT-WAVES"}},
			{name: "stop orders, which a stop limit order is not", cancel: order.Cancel{AssetType: asset.Spot, Type: order.Stop}, exp: []string{"OSELL-STOP-XBT"}},
			{name: "stop market orders, which Kraken lists as stop losses", cancel: order.Cancel{AssetType: asset.Spot, Type: order.StopMarket}, exp: []string{"OSELL-STOP-XBT"}},
			{name: "stop limit orders", cancel: order.Cancel{AssetType: asset.Spot, Type: order.StopLimit}, exp: []string{"OBUY-STOPLMT-ETH"}},
			{name: "take profit orders", cancel: order.Cancel{AssetType: asset.Spot, Type: order.TakeProfit}, exp: []string{"OSELL-TP-ETH"}},
			{name: "take profit market orders, which Kraken lists as take profits", cancel: order.Cancel{AssetType: asset.Spot, Type: order.TakeProfitMarket}, exp: []string{"OSELL-TP-ETH"}},
			{name: "take profit limit orders", cancel: order.Cancel{AssetType: asset.Spot, Type: order.TakeProfit | order.Limit}, exp: []string{"OSELL-TPL-ETH"}},
			{name: "market orders, a settle position order among them", cancel: order.Cancel{AssetType: asset.Spot, Type: order.Market}, exp: []string{"OSELL-SETTLE-ETH"}},
			{name: "trailing stop orders, which a trailing stop limit order is not", cancel: order.Cancel{AssetType: asset.Spot, Type: order.TrailingStop}},
			{name: "trailing stop limit orders, which the wrapper does not place", cancel: order.Cancel{AssetType: asset.Spot, Type: order.TrailingStopLimit}, exp: []string{"OSELL-TRAIL-XBT"}},
			{name: "bids, which are buys, one of a type GCT does not know among them", cancel: order.Cancel{AssetType: asset.Spot, Side: order.Bid}, exp: []string{"OBUY-ICEBERG-XBT", "OBUY-LIMIT-ETH", "OBUY-LIMIT-XBT", "OBUY-PEGGED-ETH", "OBUY-STOPLMT-ETH"}},
			{name: "asks of a type no ask has", cancel: order.Cancel{AssetType: asset.Spot, Side: order.Ask, Type: order.StopLimit}},
			{name: "a pair's orders of any side and type", cancel: order.Cancel{AssetType: asset.Spot, Pair: spotTestPair, Side: order.AnySide, Type: order.AnyType}, exp: []string{"OBUY-ICEBERG-XBT", "OBUY-LIMIT-XBT", "OSELL-STOP-XBT", "OSELL-TRAIL-XBT"}},
			{name: "a pair's sell orders named quote first", cancel: order.Cancel{AssetType: asset.Spot, Pair: spotTestPair.Swap(), Side: order.Sell}, exp: []string{"OSELL-STOP-XBT", "OSELL-TRAIL-XBT"}},
			{name: "futures long orders, one of a type GCT does not know among them", cancel: order.Cancel{AssetType: asset.Futures, Side: order.Long}, exp: []string{"f-buy-limit-xbt", "f-buy-pegged-eth", "f-buy-post-xbt", "f-buy-tp-eth", "f-buy-tp-limit-eth"}},
			{name: "futures limit orders, a post only order among them", cancel: order.Cancel{AssetType: asset.Futures, Type: order.Limit}, exp: []string{"f-buy-limit-xbt", "f-buy-post-xbt", "f-sell-limit-eth", "f-sell-limit-gct"}},
			{name: "futures short orders, an unlisted product's among them", cancel: order.Cancel{AssetType: asset.Futures, Side: order.Short}, exp: []string{"f-sell-limit-eth", "f-sell-limit-gct", "f-sell-stop-limit-xbt", "f-sell-stop-xbt"}},
			{name: "futures buy limit orders, a post only order among them", cancel: order.Cancel{AssetType: asset.Futures, Side: order.Buy, Type: order.Limit}, exp: []string{"f-buy-limit-xbt", "f-buy-post-xbt"}},
			{name: "a futures product's short limit orders", cancel: order.Cancel{AssetType: asset.Futures, Pair: ethFutures, Side: order.Short, Type: order.Limit}, exp: []string{"f-sell-limit-eth"}},
			{name: "a futures product's stop limit orders, which have a limit price", cancel: order.Cancel{AssetType: asset.Futures, Pair: futuresTestPair, Type: order.StopLimit}, exp: []string{"f-sell-stop-limit-xbt"}},
			{name: "futures stop orders, which have none", cancel: order.Cancel{AssetType: asset.Futures, Type: order.Stop}, exp: []string{"f-sell-stop-xbt"}},
			{name: "futures stop market orders", cancel: order.Cancel{AssetType: asset.Futures, Type: order.StopMarket}, exp: []string{"f-sell-stop-xbt"}},
			{name: "futures take profit orders", cancel: order.Cancel{AssetType: asset.Futures, Type: order.TakeProfit}, exp: []string{"f-buy-tp-eth"}},
			{name: "futures take profit market orders", cancel: order.Cancel{AssetType: asset.Futures, Type: order.TakeProfitMarket}, exp: []string{"f-buy-tp-eth"}},
			{name: "futures take profit limit orders", cancel: order.Cancel{AssetType: asset.Futures, Type: order.TakeProfit | order.Limit}, exp: []string{"f-buy-tp-limit-eth"}},
			{name: "a futures product's short orders", cancel: order.Cancel{AssetType: asset.Futures, Pair: ethFutures, Side: order.Short}, exp: []string{"f-sell-limit-eth"}},
			{name: "a futures product's short orders named quote first", cancel: order.Cancel{AssetType: asset.Futures, Pair: ethFutures.Swap(), Side: order.Short}, exp: []string{"f-sell-limit-eth"}},
			{name: "futures limit orders of any side", cancel: order.Cancel{AssetType: asset.Futures, Side: order.AnySide, Type: order.Limit}, exp: []string{"f-buy-limit-xbt", "f-buy-post-xbt", "f-sell-limit-eth", "f-sell-limit-gct"}},
			{name: "futures short orders of any type", cancel: order.Cancel{AssetType: asset.Futures, Side: order.Short, Type: order.AnyType}, exp: []string{"f-sell-limit-eth", "f-sell-limit-gct", "f-sell-stop-limit-xbt", "f-sell-stop-xbt"}},
			{name: "futures market orders, which none is", cancel: order.Cancel{AssetType: asset.Futures, Type: order.Market}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var mu sync.Mutex
				var cancelled []string
				ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					defer mu.Unlock()
					switch r.URL.Path {
					case "/0/private/OpenOrders":
						_, _ = w.Write([]byte(ordersSideAndTypeOpenOrders))
					case "/0/private/CancelOrder":
						var req struct {
							OrderID string `json:"txid"`
						}
						assert.NoError(t, json.Unmarshal([]byte(tradingRequestBody(t, r)), &req), "Unmarshal should not error")
						cancelled = append(cancelled, req.OrderID)
						_, _ = w.Write([]byte(`{"error":[],"result":{"count":1}}`))
					case "/0/private/CancelOrderBatch":
						var req struct {
							Orders []string `json:"orders"`
						}
						assert.NoError(t, json.Unmarshal([]byte(tradingRequestBody(t, r)), &req), "Unmarshal should not error")
						cancelled = append(cancelled, req.Orders...)
						_, _ = w.Write([]byte(`{"error":[],"result":{"count":` + strconv.Itoa(len(req.Orders)) + `}}`))
					case "/derivatives/api/v3/openorders":
						_, _ = w.Write([]byte(ordersSideAndTypeFuturesOpenOrders))
					case "/derivatives/api/v3/batchorder":
						ids := batchOrderIDs(t, r)
						cancelled = append(cancelled, ids...)
						_, _ = w.Write(batchCancelledReply(ids, "f-buy-post-xbt"))
					default:
						assert.Failf(t, "only open orders should be listed and cancelled", "%s", r.URL.Path)
					}
				})
				c := tc.cancel
				c.Exchange = ex.Name
				resp, err := ex.CancelAllOrders(t.Context(), &c)
				require.NoError(t, err, "CancelAllOrders must not error")
				mu.Lock()
				defer mu.Unlock()
				slices.Sort(cancelled)
				assert.Equal(t, tc.exp, cancelled, "CancelAllOrders should cancel the open orders matching the pair, side and order type alone")
				// Kraken reports the post only order as not found, as it would one filled meanwhile
				exp := map[string]string{}
				for _, id := range tc.exp {
					exp[id] = order.Cancelled.String()
					if id == "f-buy-post-xbt" {
						exp[id] = order.ErrOrderNotFound.Error()
					}
				}
				assert.Equal(t, order.CancelAllResponse{Status: exp}, resp, "CancelAllOrders should report each order's outcome")
			})
		}

		for _, tc := range []struct {
			name      string
			orders    int
			batches   []int
			cancelled int
			err       error
		}{
			{name: "450 futures orders", orders: 450, batches: []int{450}, cancelled: 450},
			{name: "451 futures orders", orders: 451, batches: []int{450, 1}, cancelled: 451},
			{name: "1001 futures orders, the third batch of them failing", orders: 1001, batches: []int{450, 450, 101}, cancelled: 900, err: errAPIResponse},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				orders := make([]string, tc.orders)
				for i := range orders {
					orders[i] = `{"order_id":"f-` + strconv.Itoa(i) + `","symbol":"PF_XBTUSD","side":"buy","orderType":"lmt","limitPrice":80000,"unfilledSize":1,"filledSize":0,"receivedTime":"2026-10-09T08:33:01.104Z","status":"untouched"}`
				}
				var mu sync.Mutex
				var batches []int
				ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					mu.Lock()
					defer mu.Unlock()
					switch r.URL.Path {
					case "/derivatives/api/v3/openorders":
						_, _ = w.Write([]byte(`{"result":"success","openOrders":[` + strings.Join(orders, ",") + `],"serverTime":"2026-10-09T08:33:01.107Z"}`))
					case "/derivatives/api/v3/batchorder":
						ids := batchOrderIDs(t, r)
						batches = append(batches, len(ids))
						if len(batches) > 2 {
							_, _ = w.Write([]byte(`{"result":"error","error":"apiLimitExceeded","serverTime":"2026-10-09T08:42:00.001Z"}`))
							return
						}
						_, _ = w.Write(batchCancelledReply(ids))
					default:
						assert.Failf(t, "only open orders should be listed and cancelled", "%s", r.URL.Path)
					}
				})
				resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Exchange: ex.Name, AssetType: asset.Futures, Side: order.Buy})
				require.ErrorIs(t, err, tc.err, "CancelAllOrders must return the failed batch's error")
				mu.Lock()
				defer mu.Unlock()
				assert.Equal(t, tc.batches, batches, "CancelAllOrders should cancel 450 orders at a time")
				exp := make(map[string]string, tc.cancelled)
				for i := range tc.cancelled {
					exp["f-"+strconv.Itoa(i)] = order.Cancelled.String()
				}
				assert.Equal(t, exp, resp.Status, "CancelAllOrders should report each order of the batches sent before the failed one")
			})
		}

		t.Run("futures orders over two batches, the context ending in the second", func(t *testing.T) {
			t.Parallel()
			orders := make([]string, 501)
			for i := range orders {
				orders[i] = `{"order_id":"f-` + strconv.Itoa(i) + `","symbol":"PF_XBTUSD","side":"buy","orderType":"lmt","limitPrice":80000,"unfilledSize":1,"filledSize":0,"receivedTime":"2026-10-09T08:33:01.104Z","status":"untouched"}`
			}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var batches atomic.Int32
			ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/derivatives/api/v3/openorders":
					_, _ = w.Write([]byte(`{"result":"success","openOrders":[` + strings.Join(orders, ",") + `],"serverTime":"2026-10-09T08:33:01.107Z"}`))
				case "/derivatives/api/v3/batchorder":
					if batches.Add(1) > 1 {
						// The caller gives up while the second batch is in flight
						cancel()
						select {
						case <-r.Context().Done():
						case <-time.After(time.Minute):
						}
						return
					}
					_, _ = w.Write(batchCancelledReply(batchOrderIDs(t, r)))
				default:
					assert.Failf(t, "only open orders should be listed and cancelled", "%s", r.URL.Path)
				}
			})
			resp, err := ex.CancelAllOrders(ctx, &order.Cancel{Exchange: ex.Name, AssetType: asset.Futures, Side: order.Buy})
			require.ErrorIs(t, err, context.Canceled, "CancelAllOrders must return the context's error")
			assert.Len(t, resp.Status, 450, "CancelAllOrders should report the outcomes of the batch sent before the context ended")
		})

		t.Run("spot orders over a batch, the second failing", func(t *testing.T) {
			t.Parallel()
			orders := make([]string, 102)
			for i := range orders {
				orders[i] = `"OSPOT-` + strconv.Itoa(i) + `":{"status":"open","opentm":1791421234.5512,"descr":{"pair":"XBTUSD","type":"buy","ordertype":"limit","price":"80000"},"vol":"1","vol_exec":"0"}`
			}
			var mu sync.Mutex
			var batches int
			ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				mu.Lock()
				defer mu.Unlock()
				switch r.URL.Path {
				case "/0/private/OpenOrders":
					_, _ = w.Write([]byte(`{"error":[],"result":{"open":{` + strings.Join(orders, ",") + `}}}`))
				case "/0/private/CancelOrderBatch":
					var req struct {
						Orders []string `json:"orders"`
					}
					assert.NoError(t, json.Unmarshal([]byte(tradingRequestBody(t, r)), &req), "Unmarshal should not error")
					batches++
					if batches > 1 {
						_, _ = w.Write([]byte(`{"error":["EAPI:Rate limit exceeded"]}`))
						return
					}
					_, _ = w.Write([]byte(`{"error":[],"result":{"count":` + strconv.Itoa(len(req.Orders)) + `}}`))
				default:
					assert.Failf(t, "only open orders should be listed and cancelled", "%s", r.URL.Path)
				}
			})
			resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Exchange: ex.Name, AssetType: asset.Spot, Side: order.Buy})
			require.ErrorIs(t, err, errAPIResponse, "CancelAllOrders must return the failed batch's error")
			assert.Len(t, resp.Status, 50, "CancelAllOrders should report the outcomes of the batch sent before the failed one")
		})

		t.Run("pairs missing from the available pairs, named", func(t *testing.T) {
			t.Parallel()
			// Of the pairs these orders are on, XBT/USD, TGBP/USD unless a row says otherwise, and PF_XBTUSD alone are
			// available: the other spot pairs stand for those Kraken lists as cancel only or post only, modelled here with open
			// orders, such as OBOL/USD and XBT/USDR, which it keys XXBTUSDR, and for MATIC/USD, which it no longer lists
			const spotOrders = `{"error":[],"result":{"open":{` +
				`"OSELL-LIMIT-WAVES":{"status":"open","opentm":1791421234.5512,"descr":{"pair":"WAVESUSD","type":"sell","ordertype":"limit","price":"1.2250"},"vol":"500","vol_exec":"0"},` +
				`"OBUY-STOP-WAVES":{"status":"open","opentm":1791421234.5512,"descr":{"pair":"WAVESUSD","type":"buy","ordertype":"stop-loss","price":"1.5000"},"vol":"500","vol_exec":"0"},` +
				`"OSELL-LIMIT-WAVESEUR":{"status":"open","opentm":1791421234.5512,"descr":{"pair":"WAVESEUR","type":"sell","ordertype":"limit","price":"1.1000"},"vol":"500","vol_exec":"0"},` +
				`"OSELL-LIMIT-ICX":{"status":"open","opentm":1791421234.5512,"descr":{"pair":"ICXUSD","type":"sell","ordertype":"limit","price":"0.1500"},"vol":"500","vol_exec":"0"},` +
				`"OSELL-LIMIT-SCA":{"status":"open","opentm":1791421234.5512,"descr":{"pair":"SCAUSD","type":"sell","ordertype":"limit","price":"0.0500"},"vol":"500","vol_exec":"0"},` +
				`"OSELL-LIMIT-USDTGBP":{"status":"open","opentm":1791421234.5512,"descr":{"pair":"USDTGBP","type":"sell","ordertype":"limit","price":"0.7600"},"vol":"500","vol_exec":"0"},` +
				`"OSELL-LIMIT-TGBP":{"status":"open","opentm":1791421234.5512,"descr":{"pair":"TGBPUSD","type":"sell","ordertype":"limit","price":"1.3100"},"vol":"500","vol_exec":"0"},` +
				`"OSELL-LIMIT-XBTUSDR":{"status":"open","opentm":1791421234.5512,"descr":{"pair":"XBTUSDR","type":"sell","ordertype":"limit","price":"81000"},"vol":"1","vol_exec":"0"},` +
				`"OSELL-LIMIT-OBOL":{"status":"open","opentm":1791421234.5512,"descr":{"pair":"OBOLUSD","type":"sell","ordertype":"limit","price":"0.3000"},"vol":"500","vol_exec":"0"},` +
				`"OSELL-LIMIT-OBOLUSDT":{"status":"open","opentm":1791421234.5512,"descr":{"pair":"OBOLUSDT","type":"sell","ordertype":"limit","price":"0.3000"},"vol":"500","vol_exec":"0"},` +
				`"OSELL-LIMIT-IR":{"status":"open","opentm":1791421234.5512,"descr":{"pair":"IRUSD","type":"sell","ordertype":"limit","price":"0.0200"},"vol":"500","vol_exec":"0"},` +
				`"OSELL-LIMIT-MIR":{"status":"open","opentm":1791421234.5512,"descr":{"pair":"MIRUSD","type":"sell","ordertype":"limit","price":"0.0100"},"vol":"500","vol_exec":"0"},` +
				`"OSELL-LIMIT-MATIC":{"status":"open","opentm":1791421234.5512,"descr":{"pair":"MATICUSD","type":"sell","ordertype":"limit","price":"0.6000"},"vol":"500","vol_exec":"0"},` +
				`"OBUY-LIMIT-XBT":{"status":"open","opentm":1791421234.5512,"descr":{"pair":"XBTUSD","type":"buy","ordertype":"limit","price":"80000"},"vol":"1","vol_exec":"0"}}}}`
			const assetPairs = `{"error":[],"result":{` +
				`"WAVESUSD":{"altname":"WAVESUSD","wsname":"WAVES/USD","status":"cancel_only"},` +
				`"WAVESEUR":{"altname":"WAVESEUR","wsname":"WAVES/EUR","status":"cancel_only"},` +
				`"ICXUSD":{"altname":"ICXUSD","wsname":"ICX/USD","status":"cancel_only"},` +
				`"SCAUSD":{"altname":"SCAUSD","wsname":"SCA/USD","status":"cancel_only"},` +
				`"USDTGBP":{"altname":"USDTGBP","wsname":"USDT/GBP","status":"post_only"},` +
				`"XXBTUSDR":{"altname":"XBTUSDR","wsname":"XBT/USDR","status":"post_only"},` +
				`"OBOLUSD":{"altname":"OBOLUSD","wsname":"OBOL/USD","status":"cancel_only"},` +
				`"OBOLUSDT":{"altname":"OBOLUSDT","wsname":"OBOL/USDT","status":"cancel_only"},` +
				`"IRUSD":{"altname":"IRUSD","wsname":"IR/USD","status":"cancel_only"},` +
				`"MIRUSD":{"altname":"MIRUSD","wsname":"MIR/USD","status":"cancel_only"},` +
				`"TGBPUSD":{"altname":"TGBPUSD","wsname":"TGBP/USD","status":"online"},` +
				`"XXBTZUSD":{"altname":"XBTUSD","wsname":"XBT/USD","status":"online"}}}`
			const futuresOrders = `{"result":"success","openOrders":[` +
				`{"order_id":"f-sell-limit-gct","symbol":"PF_GCTUSD","side":"sell","orderType":"lmt","limitPrice":5,"unfilledSize":1,"filledSize":0,"receivedTime":"2026-10-09T08:33:01.104Z","status":"untouched"},` +
				`{"order_id":"f-buy-stop-gct","symbol":"PF_GCTUSD","side":"buy","orderType":"stop","stopPrice":6,"unfilledSize":1,"filledSize":0,"receivedTime":"2026-10-09T08:33:01.104Z","status":"untouched"},` +
				`{"order_id":"f-sell-limit-gcteur","symbol":"PF_GCTEUR","side":"sell","orderType":"lmt","limitPrice":5,"unfilledSize":1,"filledSize":0,"receivedTime":"2026-10-09T08:33:01.104Z","status":"untouched"},` +
				`{"order_id":"f-sell-limit-icx","symbol":"PF_ICXUSD","side":"sell","orderType":"lmt","limitPrice":0.2,"unfilledSize":1,"filledSize":0,"receivedTime":"2026-10-09T08:33:01.104Z","status":"untouched"},` +
				`{"order_id":"f-sell-limit-gct-dated","symbol":"FF_GCTUSD_261225","side":"sell","orderType":"lmt","limitPrice":5,"unfilledSize":1,"filledSize":0,"receivedTime":"2026-10-09T08:33:01.104Z","status":"untouched"},` +
				`{"order_id":"f-sell-limit-gct-inverse-dated","symbol":"FI_GCTUSD_261225","side":"sell","orderType":"lmt","limitPrice":5,"unfilledSize":1,"filledSize":0,"receivedTime":"2026-10-09T08:33:01.104Z","status":"untouched"},` +
				`{"order_id":"f-sell-limit-gct-later","symbol":"FF_GCTUSD_270326","side":"sell","orderType":"lmt","limitPrice":5,"unfilledSize":1,"filledSize":0,"receivedTime":"2026-10-09T08:33:01.104Z","status":"untouched"},` +
				`{"order_id":"f-buy-limit-xbt","symbol":"PF_XBTUSD","side":"buy","orderType":"lmt","limitPrice":80000,"unfilledSize":1,"filledSize":0,"receivedTime":"2026-10-09T08:33:01.104Z","status":"untouched"}],"serverTime":"2026-10-09T08:33:01.107Z"}`
			waves := currency.NewPair(currency.NewCode("WAVES"), currency.USD)
			tgbp := currency.NewPair(currency.NewCode("TGBP"), currency.USD)
			gct := currency.NewPairWithDelimiter("PF", "GCTUSD", currency.UnderscoreDelimiter)
			for _, tc := range []struct {
				name      string
				cancel    order.Cancel
				available currency.Pairs
				exp       []string
				err       error
			}{
				{name: "a cancel only pair's orders", cancel: order.Cancel{AssetType: asset.Spot, Pair: waves}, exp: []string{"OBUY-STOP-WAVES", "OSELL-LIMIT-WAVES"}},
				{name: "a cancel only pair's sell orders", cancel: order.Cancel{AssetType: asset.Spot, Pair: waves, Side: order.Sell}, exp: []string{"OSELL-LIMIT-WAVES"}},
				{name: "a cancel only pair's stop orders named quote first", cancel: order.Cancel{AssetType: asset.Spot, Pair: waves.Swap(), Type: order.Stop}, exp: []string{"OBUY-STOP-WAVES"}},
				{name: "a cancel only pair's limit orders named in lower case", cancel: order.Cancel{AssetType: asset.Spot, Pair: currency.NewPair(currency.NewCode("waves"), currency.NewCode("usd")), Type: order.Limit}, exp: []string{"OSELL-LIMIT-WAVES"}},
				{name: "an available pair's sell orders, which a pair listed under its name quote first is not", cancel: order.Cancel{AssetType: asset.Spot, Pair: tgbp, Side: order.Sell}, exp: []string{"OSELL-LIMIT-TGBP"}},
				{name: "a missing pair's sell orders, which another listed under its name quote first is not", cancel: order.Cancel{AssetType: asset.Spot, Pair: tgbp, Side: order.Sell}, available: currency.Pairs{spotTestPair}, exp: []string{"OSELL-LIMIT-TGBP"}},
				{name: "the sell orders of a pair Kraken does not list, named as another is listed", cancel: order.Cancel{AssetType: asset.Spot, Pair: currency.NewPair(currency.NewCode("SC"), currency.NewCode("AUSD")), Side: order.Sell}, err: currency.ErrCurrencyNotSupported},
				{name: "a cancel only pair's sell orders, which those of one named after it plus a currency are not", cancel: order.Cancel{AssetType: asset.Spot, Pair: currency.NewPair(currency.NewCode("OBOL"), currency.USD), Side: order.Sell}, exp: []string{"OSELL-LIMIT-OBOL"}},
				{name: "a cancel only pair's sell orders, which those of one named with a currency before it are not", cancel: order.Cancel{AssetType: asset.Spot, Pair: currency.NewPair(currency.NewCode("IR"), currency.USD), Side: order.Sell}, exp: []string{"OSELL-LIMIT-IR"}},
				{name: "a cancel only pair's sell orders, which those of one whose name begins its name are not", cancel: order.Cancel{AssetType: asset.Spot, Pair: currency.NewPair(currency.NewCode("OBOL"), currency.USDT), Side: order.Sell}, exp: []string{"OSELL-LIMIT-OBOLUSDT"}},
				{name: "a cancel only pair's sell orders, which those of one whose name ends its name are not", cancel: order.Cancel{AssetType: asset.Spot, Pair: currency.NewPair(currency.NewCode("MIR"), currency.USD), Side: order.Sell}, exp: []string{"OSELL-LIMIT-MIR"}},
				{name: "a post only pair's sell orders, keyed apart from its name", cancel: order.Cancel{AssetType: asset.Spot, Pair: currency.NewPair(currency.XBT, currency.NewCode("USDR")), Side: order.Sell}, exp: []string{"OSELL-LIMIT-XBTUSDR"}},
				{name: "a pair no longer listed's sell orders", cancel: order.Cancel{AssetType: asset.Spot, Pair: currency.NewPair(currency.NewCode("MATIC"), currency.USD), Side: order.Sell}, exp: []string{"OSELL-LIMIT-MATIC"}},
				{name: "a pair no longer listed's orders named quote first in lower case", cancel: order.Cancel{AssetType: asset.Spot, Pair: currency.NewPair(currency.NewCode("usd"), currency.NewCode("matic"))}, exp: []string{"OSELL-LIMIT-MATIC"}},
				{name: "an available pair's buy orders", cancel: order.Cancel{AssetType: asset.Spot, Pair: spotTestPair, Side: order.Buy}, exp: []string{"OBUY-LIMIT-XBT"}},
				{name: "half a pair's orders, its base a cancel only pair's name", cancel: order.Cancel{AssetType: asset.Spot, Pair: currency.Pair{Base: currency.NewCode("WAVESUSD")}}, err: currency.ErrCurrencyNotSupported},
				{name: "half a pair's orders, its quote the name of a pair no longer listed", cancel: order.Cancel{AssetType: asset.Spot, Pair: currency.Pair{Quote: currency.NewCode("MATICUSD")}}, err: currency.ErrCurrencyNotSupported},
				{name: "an unlisted product's short orders", cancel: order.Cancel{AssetType: asset.Futures, Pair: gct, Side: order.Short}, exp: []string{"f-sell-limit-gct"}},
				{name: "an unlisted product's stop orders named quote first", cancel: order.Cancel{AssetType: asset.Futures, Pair: gct.Swap(), Type: order.Stop}, exp: []string{"f-buy-stop-gct"}},
				{name: "an unlisted dated product's short orders, which those of one dated alike or maturing later are not", cancel: order.Cancel{AssetType: asset.Futures, Pair: currency.NewPairWithDelimiter("FF", "GCTUSD_261225", currency.UnderscoreDelimiter), Side: order.Short}, exp: []string{"f-sell-limit-gct-dated"}},
				{name: "an unlisted inverse dated product's short orders, which those of a linear one dated alike are not", cancel: order.Cancel{AssetType: asset.Futures, Pair: currency.NewPairWithDelimiter("FI", "GCTUSD_261225", currency.UnderscoreDelimiter), Side: order.Short}, exp: []string{"f-sell-limit-gct-inverse-dated"}},
				{name: "the short orders of a product named with its currencies split elsewhere", cancel: order.Cancel{AssetType: asset.Futures, Pair: currency.NewPairWithDelimiter("PFGCT", "USD", currency.UnderscoreDelimiter), Side: order.Short}, err: currency.ErrCurrencyNotSupported},
				{name: "the short orders of a dated product named split at its last underscore", cancel: order.Cancel{AssetType: asset.Futures, Pair: currency.NewPairWithDelimiter("FF_GCTUSD", "261225", currency.UnderscoreDelimiter), Side: order.Short}, err: currency.ErrCurrencyNotSupported},
				{name: "an available product's long orders", cancel: order.Cancel{AssetType: asset.Futures, Pair: futuresTestPair, Side: order.Long}, exp: []string{"f-buy-limit-xbt"}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					var mu sync.Mutex
					var cancelled []string
					var assetPairsRequests int
					ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
						mu.Lock()
						defer mu.Unlock()
						switch r.URL.Path {
						case "/0/private/OpenOrders":
							_, _ = w.Write([]byte(spotOrders))
						case "/0/public/AssetPairs":
							assetPairsRequests++
							_, _ = w.Write([]byte(assetPairs))
						case "/0/private/CancelOrder":
							var req struct {
								OrderID string `json:"txid"`
							}
							assert.NoError(t, json.Unmarshal([]byte(tradingRequestBody(t, r)), &req), "Unmarshal should not error")
							cancelled = append(cancelled, req.OrderID)
							_, _ = w.Write([]byte(`{"error":[],"result":{"count":1}}`))
						case "/0/private/CancelOrderBatch":
							var req struct {
								Orders []string `json:"orders"`
							}
							assert.NoError(t, json.Unmarshal([]byte(tradingRequestBody(t, r)), &req), "Unmarshal should not error")
							cancelled = append(cancelled, req.Orders...)
							_, _ = w.Write([]byte(`{"error":[],"result":{"count":` + strconv.Itoa(len(req.Orders)) + `}}`))
						case "/derivatives/api/v3/openorders":
							_, _ = w.Write([]byte(futuresOrders))
						case "/derivatives/api/v3/batchorder":
							ids := batchOrderIDs(t, r)
							cancelled = append(cancelled, ids...)
							_, _ = w.Write(batchCancelledReply(ids))
						default:
							assert.Failf(t, "only open orders should be listed and cancelled", "%s", r.URL.Path)
						}
					})
					available := tc.available
					if available == nil {
						available = currency.Pairs{spotTestPair, tgbp}
					}
					require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, available, false), "StorePairs must not error")
					require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, currency.Pairs{futuresTestPair}, false), "StorePairs must not error")
					c := tc.cancel
					c.Exchange = ex.Name
					resp, err := ex.CancelAllOrders(t.Context(), &c)
					require.ErrorIs(t, err, tc.err, "CancelAllOrders must return the expected error")
					mu.Lock()
					defer mu.Unlock()
					slices.Sort(cancelled)
					assert.Equal(t, tc.exp, cancelled, "CancelAllOrders should cancel the open orders matching the pair, side and order type alone")
					lookups := 0
					if c.AssetType == asset.Spot && !available.Contains(c.Pair, false) {
						lookups = 1
					}
					assert.Equal(t, lookups, assetPairsRequests, "CancelAllOrders should look Kraken's asset pairs up once for a missing pair, and not for an available one")
					exp := map[string]string{}
					for _, id := range tc.exp {
						exp[id] = order.Cancelled.String()
					}
					assert.Equal(t, order.CancelAllResponse{Status: exp}, resp, "CancelAllOrders should report each order cancelled")
				})
			}
		})

		t.Run("lookup of a named pair missing from the available pairs", func(t *testing.T) {
			t.Parallel()
			var lookups atomic.Int32
			ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				switch r.URL.Path {
				case "/0/private/OpenOrders":
					_, _ = w.Write([]byte(ordersUnlistedOpenOrders))
				case "/0/public/AssetPairs":
					lookups.Add(1)
					_, _ = w.Write([]byte(`{"error":["EQuery:Unknown asset pair"]}`))
				default:
					assert.Failf(t, "no order should be cancelled", "%s", r.URL.Path)
				}
			})
			// The order on the missing pair is a sell one
			resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Exchange: ex.Name, AssetType: asset.Spot, Pair: ordersCancelOnlyPair, Side: order.Buy})
			require.ErrorIs(t, err, currency.ErrCurrencyNotSupported, "CancelAllOrders must not look a pair up for an order of another side")
			assert.Empty(t, resp.Status, "CancelAllOrders should cancel nothing")
			assert.Zero(t, lookups.Load(), "CancelAllOrders should look a pair up only for an order of the side asked for")
			_, err = ex.CancelAllOrders(t.Context(), &order.Cancel{Exchange: ex.Name, AssetType: asset.Spot, Pair: ordersCancelOnlyPair, Side: order.Sell})
			assert.ErrorIs(t, err, errReadingAssetPairs, "CancelAllOrders should return a failed lookup's error rather than leave the order open")
		})

		ex := newHTTPTestExchange(t, func(_ http.ResponseWriter, r *http.Request) {
			assert.Failf(t, "no order should be listed or cancelled", "%s", r.URL.Path)
		})
		// The cases share ex in order, so each also checks that a call keeps nothing from the last
		for _, a := range []asset.Item{asset.Spot, asset.Futures} {
			t.Run(a.String()+" side and type refused before any request", func(t *testing.T) {
				_, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Exchange: ex.Name, AssetType: a, Side: order.ClosePosition})
				assert.ErrorIsf(t, err, order.ErrSideIsInvalid, "CancelAllOrders should refuse a %s side neither long nor short before any request", a)
				_, err = ex.CancelAllOrders(t.Context(), &order.Cancel{Exchange: ex.Name, AssetType: a, Type: order.Liquidation})
				assert.ErrorIsf(t, err, order.ErrUnsupportedOrderType, "CancelAllOrders should refuse a %s order type no open order is read as before any request", a)
			})
		}
		_, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Exchange: ex.Name, AssetType: asset.Futures, Type: order.TrailingStopLimit})
		assert.ErrorIs(t, err, order.ErrUnsupportedOrderType, "CancelAllOrders should refuse futures trailing stop limit orders, which no listed futures order is read as, before any request")

		failing := newOrdersFailingExchange(t)
		_, err = failing.CancelAllOrders(t.Context(), &order.Cancel{Exchange: failing.Name, AssetType: asset.Futures, Side: order.Buy})
		assert.ErrorIs(t, err, errAPIResponse, "CancelAllOrders should return the futures open orders request's error")

		unnamed := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/0/private/OpenOrders":
				_, _ = w.Write([]byte(`{"error":[],"result":{"open":{"OBUY-NOPAIR":{"status":"open","opentm":1791421234.5512,"descr":{"pair":"","type":"buy","ordertype":"limit","price":"80000"},"vol":"1","vol_exec":"0"}}}}`))
			case "/derivatives/api/v3/openorders":
				_, _ = w.Write([]byte(`{"result":"success","openOrders":[{"order_id":"f-nopair","symbol":"","side":"buy","orderType":"lmt","limitPrice":80000,"unfilledSize":1,"filledSize":0,"receivedTime":"2026-10-09T08:33:01.104Z","status":"untouched"}],"serverTime":"2026-10-09T08:33:01.107Z"}`))
			default:
				assert.Failf(t, "no order should be cancelled", "%s", r.URL.Path)
			}
		})
		// The cases share unnamed in order, so each also checks that a call keeps nothing from the last
		for _, c := range []order.Cancel{{AssetType: asset.Spot, Pair: spotTestPair}, {AssetType: asset.Futures, Pair: futuresTestPair, Side: order.Buy}} {
			t.Run(c.AssetType.String()+" listed order without a pair", func(t *testing.T) {
				c.Exchange = unnamed.Name
				_, err = unnamed.CancelAllOrders(t.Context(), &c)
				assert.ErrorIsf(t, err, currency.ErrSymbolStringEmpty, "CancelAllOrders should return the error of a listed %s order whose pair cannot be read when a pair is named", c.AssetType)
			})
		}
	})

	t.Run("a futures product Kraken does not list, with orders open on others", func(t *testing.T) {
		t.Parallel()
		ex := newRouteTestExchange(t, map[string][]byte{"/derivatives/api/v3/cancelallorders": []byte(`{"result":"success","cancelStatus":{"receivedTime":"2026-10-09T08:42:00.001Z","cancelOnly":"PF_BTCUSD","status":"noOrdersToCancel","cancelledOrders":[],"orderEvents":[]},"serverTime":"2026-10-09T08:42:00.003Z"}`)})
		resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Exchange: ex.Name, AssetType: asset.Futures, Pair: currency.NewPairWithDelimiter("PF", "BTCUSD", currency.UnderscoreDelimiter)})
		require.ErrorIs(t, err, currency.ErrCurrencyNotSupported, "CancelAllOrders must report a pair that names no product when it cancels nothing")
		assert.Empty(t, resp.Status, "CancelAllOrders should report no order")
	})

	t.Run("every spot order, an unlisted pair's among them", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/0/private/OpenOrders":
				_, _ = w.Write([]byte(ordersUnlistedOpenOrders))
			case "/0/private/CancelOrderBatch":
				var req struct {
					Orders []string `json:"orders"`
				}
				assert.NoError(t, json.Unmarshal([]byte(tradingRequestBody(t, r)), &req), "Unmarshal should not error")
				assert.ElementsMatch(t, []string{"O0IJNX-TWAD7-W21QA7", "OQCLML-BW3P3-BUCMWZ"}, req.Orders, "Cancel Order Batch should cancel every open order")
				_, _ = w.Write([]byte(`{"error":[],"result":{"count":2}}`))
			default:
				assert.Failf(t, "only Get Open Orders and Cancel Order Batch should be called", "%s", r.URL.Path)
			}
		})
		resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Exchange: ex.Name, AssetType: asset.Spot})
		require.NoError(t, err, "CancelAllOrders must not error")
		exp := order.CancelAllResponse{Status: map[string]string{"O0IJNX-TWAD7-W21QA7": order.Cancelled.String(), "OQCLML-BW3P3-BUCMWZ": order.Cancelled.String()}}
		assert.Equal(t, exp, resp, "CancelAllOrders should cancel every open spot order")
	})
}

// ordersSideAndTypeOpenOrders is Get Open Orders' reply holding XBTUSD's buy limit, iceberg buy, sell stop loss and sell
// trailing stop limit, ETHUSD's buy limit, buy stop loss limit, settle position sell, sell take profit, sell take profit
// limit and a buy of a type GCT does not know, and a sell limit on WAVESUSD, which the available pairs lack
const ordersSideAndTypeOpenOrders = `{"error":[],"result":{"open":{` +
	`"OBUY-LIMIT-XBT":{"status":"open","opentm":1791421234.5512,"descr":{"pair":"XBTUSD","type":"buy","ordertype":"limit","price":"80000"},"vol":"1","vol_exec":"0"},` +
	`"OBUY-ICEBERG-XBT":{"status":"open","opentm":1791421234.5512,"descr":{"pair":"XBTUSD","type":"buy","ordertype":"iceberg","price":"79000"},"vol":"1","vol_exec":"0"},` +
	`"OSELL-STOP-XBT":{"status":"open","opentm":1791421234.5512,"descr":{"pair":"XBTUSD","type":"sell","ordertype":"stop-loss","price":"70000"},"vol":"1","vol_exec":"0"},` +
	`"OSELL-TRAIL-XBT":{"status":"open","opentm":1791421234.5512,"descr":{"pair":"XBTUSD","type":"sell","ordertype":"trailing-stop-limit","price":"+500.0","price2":"-100.0"},"vol":"1","vol_exec":"0"},` +
	`"OBUY-STOPLMT-ETH":{"status":"open","opentm":1791421234.5512,"descr":{"pair":"ETHUSD","type":"buy","ordertype":"stop-loss-limit","price":"2600","price2":"2610"},"vol":"1","vol_exec":"0"},` +
	`"OSELL-SETTLE-ETH":{"status":"open","opentm":1791421234.5512,"descr":{"pair":"ETHUSD","type":"sell","ordertype":"settle-position","price":"0"},"vol":"1","vol_exec":"0"},` +
	`"OSELL-TP-ETH":{"status":"open","opentm":1791421234.5512,"descr":{"pair":"ETHUSD","type":"sell","ordertype":"take-profit","price":"2500"},"vol":"1","vol_exec":"0"},` +
	`"OSELL-TPL-ETH":{"status":"open","opentm":1791421234.5512,"descr":{"pair":"ETHUSD","type":"sell","ordertype":"take-profit-limit","price":"2500","price2":"2490"},"vol":"1","vol_exec":"0"},` +
	`"OBUY-LIMIT-ETH":{"status":"open","opentm":1791421234.5512,"descr":{"pair":"ETHUSD","type":"buy","ordertype":"limit","price":"2000"},"vol":"1","vol_exec":"0"},` +
	`"OBUY-PEGGED-ETH":{"status":"open","opentm":1791421234.5512,"descr":{"pair":"ETHUSD","type":"buy","ordertype":"pegged","price":"1900"},"vol":"1","vol_exec":"0"},` +
	`"OSELL-LIMIT-WAVES":{"status":"open","opentm":1791421234.5512,"descr":{"pair":"WAVESUSD","type":"sell","ordertype":"limit","price":"1.2250"},"vol":"500","vol_exec":"0"}}}}`

// ordersSideAndTypeFuturesOpenOrders is Get Open Orders' futures reply holding PF_XBTUSD's buy limit, post only buy, sell
// stop limit and sell stop, PF_ETHUSD's sell limit, buy take profit, buy take profit limit and a buy of a type GCT does
// not know, and a sell limit on PF_GCTUSD, which the available pairs lack. Kraken lists a stop or take profit order with
// a limit price under the same type as one without
const ordersSideAndTypeFuturesOpenOrders = `{"result":"success","openOrders":[` +
	`{"order_id":"f-buy-limit-xbt","symbol":"PF_XBTUSD","side":"buy","orderType":"lmt","limitPrice":80000,"unfilledSize":1,"filledSize":0,"receivedTime":"2026-10-09T08:33:01.104Z","status":"untouched"},` +
	`{"order_id":"f-buy-post-xbt","symbol":"PF_XBTUSD","side":"buy","orderType":"post","limitPrice":79000,"unfilledSize":1,"filledSize":0,"receivedTime":"2026-10-09T08:33:01.104Z","status":"untouched"},` +
	`{"order_id":"f-sell-stop-limit-xbt","symbol":"PF_XBTUSD","side":"sell","orderType":"stop","limitPrice":69000,"stopPrice":70000,"unfilledSize":1,"filledSize":0,"receivedTime":"2026-10-09T08:33:01.104Z","status":"untouched"},` +
	`{"order_id":"f-sell-stop-xbt","symbol":"PF_XBTUSD","side":"sell","orderType":"stop","stopPrice":68000,"unfilledSize":1,"filledSize":0,"receivedTime":"2026-10-09T08:33:01.104Z","status":"untouched"},` +
	`{"order_id":"f-sell-limit-eth","symbol":"PF_ETHUSD","side":"sell","orderType":"lmt","limitPrice":2100,"unfilledSize":1,"filledSize":0,"receivedTime":"2026-10-09T08:33:01.104Z","status":"untouched"},` +
	`{"order_id":"f-buy-tp-eth","symbol":"PF_ETHUSD","side":"buy","orderType":"take_profit","stopPrice":1900,"unfilledSize":1,"filledSize":0,"receivedTime":"2026-10-09T08:33:01.104Z","status":"untouched"},` +
	`{"order_id":"f-buy-tp-limit-eth","symbol":"PF_ETHUSD","side":"buy","orderType":"take_profit","limitPrice":1905,"stopPrice":1900,"unfilledSize":1,"filledSize":0,"receivedTime":"2026-10-09T08:33:01.104Z","status":"untouched"},` +
	`{"order_id":"f-buy-pegged-eth","symbol":"PF_ETHUSD","side":"buy","orderType":"pegged","limitPrice":1900,"unfilledSize":1,"filledSize":0,"receivedTime":"2026-10-09T08:33:01.104Z","status":"untouched"},` +
	`{"order_id":"f-sell-limit-gct","symbol":"PF_GCTUSD","side":"sell","orderType":"lmt","limitPrice":5,"unfilledSize":1,"filledSize":0,"receivedTime":"2026-10-09T08:33:01.104Z","status":"untouched"}],"serverTime":"2026-10-09T08:33:01.107Z"}`

func TestCheckCancelledPair(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "testexch.Setup must not error")
	disabled := currency.NewPair(currency.ADA, currency.USD)
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{spotTestPair, disabled}, false), "StorePairs must not error")
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, currency.Pairs{futuresTestPair}, false), "StorePairs must not error")
	for _, tc := range []struct {
		name   string
		asset  asset.Item
		pair   currency.Pair
		status map[string]string
		err    error
	}{
		{name: "no pair", asset: asset.Spot},
		{name: "an available pair", asset: asset.Spot, pair: spotTestPair},
		{name: "an available pair that is not enabled", asset: asset.Spot, pair: disabled},
		{name: "an available pair named quote first", asset: asset.Spot, pair: spotTestPair.Swap()},
		{name: "a pair naming a currency otherwise than Kraken does", asset: asset.Spot, pair: currency.NewBTCUSD(), err: currency.ErrCurrencyNotSupported},
		{name: "half a pair", asset: asset.Spot, pair: currency.Pair{Base: currency.XBT}, err: currency.ErrCurrencyNotSupported},
		{name: "a missing pair whose order was cancelled", asset: asset.Spot, pair: ordersCancelOnlyPair, status: map[string]string{"OQCLML-BW3P3-BUCMWZ": order.Cancelled.String()}},
		{name: "a missing pair whose order was not cancelled", asset: asset.Spot, pair: ordersCancelOnlyPair, status: map[string]string{"OQCLML-BW3P3-BUCMWZ": "EOrder:Unknown order"}},
		{name: "an available product", asset: asset.Futures, pair: futuresTestPair},
		{name: "an available product named quote first", asset: asset.Futures, pair: futuresTestPair.Swap(), err: currency.ErrCurrencyNotSupported},
		{name: "another asset's pair", asset: asset.Futures, pair: spotTestPair, err: currency.ErrCurrencyNotSupported},
		{name: "an asset the exchange doesn't have", asset: asset.Options, pair: spotTestPair, err: asset.ErrNotSupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := ex.checkCancelledPair(&order.Cancel{AssetType: tc.asset, Pair: tc.pair}, tc.status)
			assert.ErrorIs(t, err, tc.err, "checkCancelledPair should report a pair that is not available only when it matched no order")
		})
	}
}

func TestCancelAllOrderType(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		asset     asset.Item
		orderType order.Type
		exp       order.Type
	}{
		{name: "spot without a type", asset: asset.Spot, orderType: order.UnknownType, exp: order.UnknownType},
		{name: "futures of any type", asset: asset.Futures, orderType: order.AnyType, exp: order.UnknownType},
		{name: "spot limit", asset: asset.Spot, orderType: order.Limit, exp: order.Limit},
		{name: "futures market", asset: asset.Futures, orderType: order.Market, exp: order.Market},
		{name: "spot stop market", asset: asset.Spot, orderType: order.StopMarket, exp: order.Stop},
		{name: "futures stop market", asset: asset.Futures, orderType: order.StopMarket, exp: order.Stop},
		{name: "spot take profit market", asset: asset.Spot, orderType: order.TakeProfitMarket, exp: order.TakeProfit},
		{name: "futures take profit market", asset: asset.Futures, orderType: order.TakeProfitMarket, exp: order.TakeProfit},
		{name: "futures stop limit", asset: asset.Futures, orderType: order.StopLimit, exp: order.StopLimit},
		{name: "spot take profit limit", asset: asset.Spot, orderType: order.TakeProfit | order.Limit, exp: order.TakeProfit | order.Limit},
		{name: "futures trailing stop", asset: asset.Futures, orderType: order.TrailingStop, exp: order.TrailingStop},
		{name: "spot trailing stop limit", asset: asset.Spot, orderType: order.TrailingStopLimit, exp: order.TrailingStopLimit},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := cancelAllOrderType(tc.asset, tc.orderType)
			require.NoErrorf(t, err, "cancelAllOrderType must not error for %s %s orders", tc.asset, tc.orderType)
			assert.Equalf(t, tc.exp, got, "cancelAllOrderType should return the order type %s %s orders are listed as", tc.asset, tc.orderType)
		})
	}
	for _, tc := range []struct {
		asset     asset.Item
		orderType order.Type
	}{
		{asset: asset.Spot, orderType: order.Liquidation},
		{asset: asset.Futures, orderType: order.Liquidation},
		{asset: asset.Spot, orderType: order.OCO},
		{asset: asset.Futures, orderType: order.TrailingStopLimit},
	} {
		t.Run(tc.asset.String()+" "+tc.orderType.String(), func(t *testing.T) {
			t.Parallel()
			_, err := cancelAllOrderType(tc.asset, tc.orderType)
			assert.ErrorIsf(t, err, order.ErrUnsupportedOrderType, "cancelAllOrderType should refuse %s %s orders, which no listed order is read as", tc.asset, tc.orderType)
		})
	}
}

func TestListedOrderType(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		orderType, exp order.Type
	}{
		{order.StopMarket, order.Stop},
		{order.TakeProfitMarket, order.TakeProfit},
		{order.Stop, order.Stop},
		{order.TakeProfit, order.TakeProfit},
		{order.StopLimit, order.StopLimit},
		{order.Limit, order.Limit},
		{order.AnyType, order.AnyType},
		{order.UnknownType, order.UnknownType},
		{order.Market, order.Market},
		{order.TrailingStop, order.TrailingStop},
		{order.TrailingStopLimit, order.TrailingStopLimit},
		{order.TakeProfit | order.Limit, order.TakeProfit | order.Limit},
		{order.LimitMaker, order.LimitMaker},
		{order.IOS, order.IOS},
		{order.Liquidation, order.Liquidation},
		{order.Trigger, order.Trigger},
		{order.OCO, order.OCO},
		{order.ConditionalStop, order.ConditionalStop},
		{order.TWAP, order.TWAP},
		{order.Chase, order.Chase},
		{order.OptimalLimit, order.OptimalLimit},
		{order.MarketMakerProtection, order.MarketMakerProtection},
		{order.Bracket, order.Bracket},
	} {
		t.Run(tc.orderType.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, listedOrderType(tc.orderType), "listedOrderType should return the type to filter Kraken's listings by for %s orders", tc.orderType)
		})
	}
}

func TestFilterOrders(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	buys := []order.Detail{
		{OrderID: "buy limit", Pair: spotTestPair, Side: order.Buy, Type: order.Limit},
		{OrderID: "buy stop", Pair: spotTestPair, Side: order.Buy, Type: order.Stop},
		{OrderID: "buy stop on another pair", Pair: ordersETHUSDPair, Side: order.Buy, Type: order.Stop},
	}
	sells := []order.Detail{
		{OrderID: "sell limit", Pair: spotTestPair, Side: order.Sell, Type: order.Limit},
		{OrderID: "sell stop", Pair: spotTestPair, Side: order.Sell, Type: order.Stop},
		{OrderID: "sell stop on another pair", Pair: ordersETHUSDPair, Side: order.Sell, Type: order.Stop},
	}
	listed := slices.Concat(buys, sells)
	for _, tc := range []struct {
		side order.Side
		exp  []order.Detail
	}{
		{side: order.AnySide, exp: listed},
		{side: order.Buy, exp: buys},
		{side: order.Bid, exp: buys},
		{side: order.Long, exp: buys},
		{side: order.Sell, exp: sells},
		{side: order.Ask, exp: sells},
		{side: order.Short, exp: sells},
		{side: order.UnknownSide},
	} {
		t.Run(tc.side.String(), func(t *testing.T) {
			t.Parallel()
			req := order.MultiOrderRequest{AssetType: asset.Spot, Side: tc.side, Type: order.AnyType}
			assert.ElementsMatch(t, tc.exp, ex.filterOrders(&req, listed), "filterOrders should return the side's orders")
			assert.Equal(t, tc.side, req.Side, "filterOrders should leave the request's side as it was")
			req.Type, req.Pairs = order.StopMarket, currency.Pairs{spotTestPair}
			var exp []order.Detail
			for i := range tc.exp {
				if tc.exp[i].Type == order.Stop && tc.exp[i].Pair.Equal(spotTestPair) {
					exp = append(exp, tc.exp[i])
				}
			}
			assert.ElementsMatch(t, exp, ex.filterOrders(&req, listed), "filterOrders should return the side's orders of the type and pair alone")
			assert.Equal(t, order.StopMarket, req.Type, "filterOrders should leave the request's order type as it was")
		})
	}
}

func TestGetOrderInfo(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrderInfo(t.Context(), "", spotTestPair, asset.Spot)
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetOrderInfo must reject an empty order ID")
	_, err = e.GetOrderInfo(t.Context(), "OQCLML-BW3P3-BUCMWZ", spotTestPair, asset.Margin)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetOrderInfo must reject an unsupported asset")
	failing := newOrdersFailingExchange(t)
	// The cases share failing, its server and err in order, so each also checks that a call keeps nothing from the last
	for _, a := range []asset.Item{asset.Spot, asset.Futures} {
		t.Run(a.String()+" request error", func(t *testing.T) {
			_, err = failing.GetOrderInfo(t.Context(), "OQCLML-BW3P3-BUCMWZ", currency.EMPTYPAIR, a)
			assert.ErrorIsf(t, err, errAPIResponse, "GetOrderInfo should return the %s request's error", a)
		})
	}
	var asked atomic.Bool
	ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/0/private/QueryTrades" {
			assert.JSONEq(t, `{"txid":"TVDNBH-CIQGX-SO4L12"}`, tradingRequestBody(t, r), "GetOrderInfo should ask for the order's trades")
			asked.Store(true)
			_, _ = w.Write([]byte(`{"error":["EAPI:Rate limit exceeded"]}`))
			return
		}
		_, _ = w.Write([]byte(`{"error":[],"result":{"O6KIO9-Y73RV-6LFAIX":{"cl_ord_id":"gct-history-1","closetm":1791421301.0127,"cost":"3250.00000","descr":{"aclass":"forex","close":"","leverage":"none","order":"buy 0.04000000 XBTUSD @ limit 81250.0","ordertype":"limit","pair":"XBTUSD","price":"81250.0","price2":"0","type":"buy"},"expiretm":0,"fee":"8.45000","limitprice":"0.00000","misc":"","oflags":"fciq","opentm":1791421234.5512,"price":"81250.0","reason":null,"refid":null,"sender_sub_id":null,"starttm":0,"status":"closed","stopprice":"0.00000","time_in_force":"gtc","trades":["TVDNBH-CIQGX-SO4L12"],"userref":null,"vol":"0.04000000","vol_exec":"0.04000000"}}}`))
	})
	unread, err := ex.GetOrderInfo(t.Context(), "O6KIO9-Y73RV-6LFAIX", currency.EMPTYPAIR, asset.Spot)
	require.NoError(t, err, "GetOrderInfo must not error when a spot order's trades cannot be read")
	assert.True(t, asked.Load(), "GetOrderInfo should ask for a filled order's trades")
	assert.Equal(t, order.Filled, unread.Status, "GetOrderInfo should return the order's status without its trades")
	assert.Equal(t, 0.04, unread.ExecutedAmount, "GetOrderInfo should return what the order executed without its trades")
	assert.Equal(t, 8.45, unread.Fee, "GetOrderInfo should return the order's fee without its trades")
	assert.Equal(t, []order.TradeHistory{{TID: "TVDNBH-CIQGX-SO4L12", Exchange: ex.Name}}, unread.Trades, "GetOrderInfo should return the IDs of trades it cannot read")

	for _, tc := range []struct {
		name, altname string
		exp           currency.Pair
	}{
		{"a post only pair", "RLUSDEUR", ordersPostOnlyPair},
		{"a pair no longer listed", "MATICUSD", ordersUnlistedPair},
	} {
		t.Run("a spot order on "+tc.name, func(t *testing.T) {
			t.Parallel()
			var lookups atomic.Int32
			restricted := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Path == "/0/public/AssetPairs" {
					if lookups.Add(1) == 1 {
						_, _ = w.Write([]byte(`{"error":["EQuery:Unknown asset pair"]}`))
						return
					}
					_, _ = w.Write([]byte(ordersUnavailableAssetPairs))
					return
				}
				assert.Equal(t, "/0/private/QueryOrders", r.URL.Path, "only the order and asset pairs should be requested")
				_, _ = w.Write([]byte(`{"error":[],"result":{"OK3SN7-GFU3V-6E3ZBM":{"status":"open","opentm":1791480200.3381,"descr":{"pair":"` + tc.altname + `","type":"sell","ordertype":"limit","price":"0.8560"},"vol":"500","vol_exec":"0"}}}`))
			})
			_, err := restricted.GetOrderInfo(t.Context(), "OK3SN7-GFU3V-6E3ZBM", spotTestPair, asset.Spot)
			assert.ErrorIs(t, err, errReadingAssetPairs, "GetOrderInfo should return a failed lookup's error")
			assert.ErrorIs(t, err, errAPIResponse, "GetOrderInfo should return the lookup's own error with it")
			assert.ErrorIs(t, err, currency.ErrPairNotFound, "GetOrderInfo should return the pair error Kraken's reply maps to")
			got, err := restricted.GetOrderInfo(t.Context(), "OK3SN7-GFU3V-6E3ZBM", spotTestPair, asset.Spot)
			require.NoError(t, err, "GetOrderInfo must not error for an order on a pair missing from the available pairs")
			assert.Equal(t, tc.exp, got.Pair, "GetOrderInfo should name the order's own pair, not the one it is given")
		})
	}

	for status, finished := range map[string]bool{"open": false, "closed": true, "canceled": true, "expired": true} {
		t.Run("a spot order Kraken lists as "+status, func(t *testing.T) {
			t.Parallel()
			server := &finishedSpotOrdersServer{replies: []string{queryOrdersReply(t, status, 4, 0.2766)}}
			spot := newHTTPTestExchange(t, server.handle(t))
			_, err := spot.GetOrderInfo(t.Context(), finishedSpotOrderID, spotTestPair, asset.Spot)
			require.NoError(t, err, "GetOrderInfo must not error")
			assert.Equal(t, finished, spot.finishedSpotOrders.Contains(finishedSpotOrderID), "GetOrderInfo should remember only an order that has finished")
		})
	}

	ex = newOrdersFillsExchange(t, "", ordersFuturesFills, newHistoryListing([]string{}))
	got, err := ex.GetOrderInfo(t.Context(), ordersFillsOrderID, currency.EMPTYPAIR, asset.Futures)
	require.NoError(t, err, "GetOrderInfo must not error for a futures order known by its fills alone")
	exp := &order.Detail{
		Exchange:      ex.Name,
		AssetType:     asset.Futures,
		OrderID:       ordersFillsOrderID,
		ClientOrderID: "gct-fills-1",
		Pair:          futuresTestPair,
		Side:          order.Buy,
		LastUpdated:   time.Date(2026, 10, 9, 8, 41, 7, 335000000, time.UTC),
		Trades:        ordersFuturesFillTrades(ex.Name),
	}
	assert.Equal(t, exp, got, "GetOrderInfo should return a futures order no longer open or cached, whose order events do not show how it ended, as its trades alone")
	got, err = ex.GetOrderInfo(t.Context(), ordersFillsOrderID, fiXBTUSD260828Pair, asset.Futures)
	require.NoError(t, err, "GetOrderInfo must not error for a futures order asked for with another contract")
	assert.Equal(t, exp, got, "GetOrderInfo should return a futures order on its own contract, whichever it is asked for with")
	// The order was of 2, partly filled; its fills alone must not finish it or shrink it to what they hold
	placed := time.Date(2026, 10, 9, 8, 40, 0, 50000000, time.UTC)
	stored := order.Detail{
		Exchange:        ex.Name,
		AssetType:       asset.Futures,
		OrderID:         ordersFillsOrderID,
		ClientOrderID:   "gct-fills-1",
		Pair:            futuresTestPair,
		Side:            order.Buy,
		Type:            order.Limit,
		Status:          order.PartiallyFilled,
		Price:           81450,
		Amount:          2,
		ExecutedAmount:  0.5,
		RemainingAmount: 1.5,
		Date:            placed,
		LastUpdated:     time.Date(2026, 10, 9, 8, 40, 12, 118000000, time.UTC),
	}
	expStored := stored
	expStored.LastUpdated, expStored.Trades = exp.LastUpdated, exp.Trades
	require.NoError(t, stored.UpdateOrderFromDetail(got), "UpdateOrderFromDetail must not error")
	assert.Equal(t, expStored, stored, "an order store merging the order should keep its size, status and amounts, adding its trades")

	if !mockTests {
		// The cases share e in order, so each also checks that a call keeps nothing from the last
		for _, a := range e.GetAssetTypes(false) {
			t.Run("live "+a.String(), func(t *testing.T) {
				sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
				orders, err := e.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: a, Side: order.AnySide, Type: order.AnyType})
				require.NoErrorf(t, err, "GetActiveOrders must not error for %s", a)
				if len(orders) == 0 {
					return
				}
				d, err := e.GetOrderInfo(t.Context(), orders[0].OrderID, orders[0].Pair, a)
				require.NoErrorf(t, err, "GetOrderInfo must not error for %s", a)
				assert.Equalf(t, orders[0].OrderID, d.OrderID, "GetOrderInfo should return the %s order requested", a)
			})
		}
		return
	}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	spotOrder := ordersStopLossLimitDetail(e.Name)
	spotOrder.Trades = []order.TradeHistory{
		{
			TID:       "TCCCTY-WE2O6-P3NB37",
			Price:     30012.5,
			Amount:    0.25,
			Fee:       19.50813,
			FeeAsset:  "USD",
			Exchange:  e.Name,
			Type:      order.StopLimit,
			Side:      order.Buy,
			Timestamp: time.UnixMicro(1780582261442100),
			Total:     7503.125,
		},
		{
			TID:       "TJUW2K-FLX2N-AR2FLU",
			Price:     30012.5,
			Amount:    0.125,
			Fee:       9.75406,
			FeeAsset:  "USD",
			Exchange:  e.Name,
			Type:      order.StopLimit,
			Side:      order.Buy,
			Timestamp: time.UnixMicro(1780582262015300),
			IsMaker:   true,
			Total:     3751.5625,
		},
	}
	futuresOrder := ordersFuturesLimitDetail(e.Name)
	for _, tc := range []struct {
		name    string
		orderID string
		a       asset.Item
		exp     *order.Detail
	}{
		{"spot order with its trades", "OQCLML-BW3P3-BUCMWZ", asset.Spot, &spotOrder},
		{"open futures order", "e7f8a9b0-c1d2-4e3f-8a4b-5c6d7e8f9a0b", asset.Futures, &futuresOrder},
		{
			name:    "futures order from its status",
			orderID: "1a2b3c4d-5e6f-4a7b-9c8d-0e1f2a3b4c5d",
			a:       asset.Futures,
			exp: &order.Detail{
				Exchange:        e.Name,
				AssetType:       asset.Futures,
				OrderID:         "1a2b3c4d-5e6f-4a7b-9c8d-0e1f2a3b4c5d",
				ClientOrderID:   "gct-trailing-3",
				Pair:            futuresTestPair,
				Side:            order.Sell,
				Status:          order.PartiallyFilledCancelled,
				ReduceOnly:      true,
				Price:           80400,
				TriggerPrice:    80650,
				Amount:          0.0005,
				ExecutedAmount:  0.0001,
				RemainingAmount: 0.0004,
				Date:            time.Date(2026, 10, 9, 8, 12, 31, 448000000, time.UTC),
				LastUpdated:     time.Date(2026, 10, 9, 8, 27, 41, 302000000, time.UTC),
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := e.GetOrderInfo(t.Context(), tc.orderID, currency.EMPTYPAIR, tc.a)
			if e.HTTPRecording {
				if err != nil {
					assert.ErrorIs(t, err, order.ErrOrderNotFound, "GetOrderInfo should return the order or report it not found")
				}
				return
			}
			require.NoError(t, err, "GetOrderInfo must not error")
			assert.Equal(t, tc.exp, got, "GetOrderInfo should return the order")
		})
	}
	// The cases share e and err in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		orderID string
		a       asset.Item
	}{
		{"O7VICR-5EPZ6-VHTP7B", asset.Spot},
		{"89408aa3-845e-4a0f-bd6a-b44dcf4361a5", asset.Futures},
	} {
		t.Run(tc.a.String()+" order not found", func(t *testing.T) {
			_, err = e.GetOrderInfo(t.Context(), tc.orderID, currency.EMPTYPAIR, tc.a)
			if !e.HTTPRecording || err != nil {
				assert.ErrorIsf(t, err, order.ErrOrderNotFound, "GetOrderInfo should report a %s order Kraken does not return as not found", tc.a)
			}
		})
	}
}

// remainingAmountCases are quantities ordered and filled whose float differences carry residues, with what remains
var remainingAmountCases = []struct {
	name                       string
	quantity, filled, expected float64
}{
	{name: "0.3 ordered, 0.1 filled", quantity: 0.3, filled: 0.1, expected: 0.2},
	{name: "0.3000000003 ordered, 0.1000000001 filled", quantity: 0.3000000003, filled: 0.1000000001, expected: 0.2000000002},
	{name: "0.5 ordered, 0.49999966035931903 filled", quantity: 0.5, filled: 0.49999966035931903, expected: 0.00000033964068097},
}

func TestSpotOrderDetail(t *testing.T) { //nolint:tparallel // the cases share e's pair matcher in order
	t.Parallel()
	openTime, closeTime := time.UnixMicro(1791421234551200), time.UnixMicro(1791421301012700)
	// quoteSized returns a market buy sized in dollars, what executed being in bitcoin
	quoteSized := func(status, flags string, closed time.Time, volume, executed, average, cost types.Number) *OrderInfoResponse {
		return &OrderInfoResponse{
			Status:         status,
			OpenTime:       types.Time(openTime),
			CloseTime:      types.Time(closed),
			Description:    OrderDescription{Pair: "XBTUSD", Side: "buy", OrderType: "market"},
			Volume:         volume,
			VolumeExecuted: executed,
			Cost:           cost,
			AveragePrice:   average,
			OrderFlags:     flags,
		}
	}
	quoteSizedDetail := func(status order.Status, closed time.Time, quoteAmount, amount, executed, remaining, average, cost float64) *order.Detail {
		return &order.Detail{
			Exchange:             e.Name,
			AssetType:            asset.Spot,
			OrderID:              "O6KIO9-Y73RV-6LFAIX",
			Pair:                 wsTestPair,
			Side:                 order.Buy,
			Type:                 order.Market,
			Status:               status,
			AverageExecutedPrice: average,
			Amount:               amount,
			QuoteAmount:          quoteAmount,
			ExecutedAmount:       executed,
			RemainingAmount:      remaining,
			Cost:                 cost,
			CostAsset:            currency.USD,
			FeeAsset:             currency.USD,
			Date:                 openTime,
			CloseTime:            closed,
			LastUpdated:          closed,
		}
	}
	for _, tc := range remainingAmountCases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := e.spotOrderDetail("O6KIO9-Y73RV-6LFAIX", &OrderInfoResponse{
				Status:         "open",
				OpenTime:       types.Time(openTime),
				Description:    OrderDescription{Pair: "XBTUSD", Side: "buy", OrderType: "limit", Price: OrderPrice{Value: 81250}},
				Volume:         types.Number(tc.quantity),
				VolumeExecuted: types.Number(tc.filled),
			}, e.spotOrderPairs(t.Context(), currency.Pairs{spotTestPair}))
			require.NoErrorf(t, err, "spotOrderDetail must not error for %s", tc.name)
			assert.Equalf(t, tc.expected, got.RemainingAmount, "spotOrderDetail should report exactly what remains with %s", tc.name)
		})
	}
	// The cases share e's pair matcher in order, so each also checks that a conversion keeps nothing from the last
	for _, tc := range []struct {
		name string
		info *OrderInfoResponse
		exp  *order.Detail
	}{
		{name: "filled buy sized in the quote currency", info: quoteSized("closed", "viqc,fciq", closeTime, 5, 0.00007816, 63963.2, 4.99936), exp: quoteSizedDetail(order.Filled, closeTime, 5, 0.00007816, 0.00007816, 0, 63963.2, 4.99936)},
		{name: "filled buy sized in the quote currency with no average price", info: quoteSized("closed", "viqc", closeTime, 5, 0.00007816, 0, 4.99936), exp: quoteSizedDetail(order.Filled, closeTime, 5, 0.00007816, 0.00007816, 0, 0, 4.99936)},
		{name: "partly filled open buy sized in the quote currency", info: quoteSized("open", "nompp,fciq,viqc", time.Time{}, 24000, 0.1, 80000, 8000), exp: quoteSizedDetail(order.PartiallyFilled, time.Time{}, 24000, 0, 0.1, 0, 80000, 8000)},
		{name: "partly filled open buy sized in the quote currency with no average price", info: quoteSized("open", "viqc,fciq", time.Time{}, 100, 0.0005, 0, 0), exp: quoteSizedDetail(order.PartiallyFilled, time.Time{}, 100, 0, 0.0005, 0, 0, 0)},
		{name: "partly filled cancelled buy sized in the quote currency", info: quoteSized("canceled", "viqc", closeTime, 24000, 0.1, 80000, 8000), exp: quoteSizedDetail(order.PartiallyFilledCancelled, closeTime, 24000, 0.3, 0.1, 0.2, 80000, 8000)},
		{name: "partly filled expired buy sized in the quote currency at a price below 1", info: quoteSized("expired", "fciq,viqc,nompp", closeTime, 100, 160, 0.25, 40), exp: quoteSizedDetail(order.Expired, closeTime, 100, 400, 160, 240, 0.25, 40)},
		{name: "cancelled buy sized in the quote currency that filled to its volume at a rounded price", info: quoteSized("canceled", "viqc,fciq", closeTime, 100, 0.00125, 80000.1, 100), exp: quoteSizedDetail(order.PartiallyFilledCancelled, closeTime, 100, 0.00125, 0.00125, 0, 80000.1, 100)},
		{name: "partly filled cancelled buy sized in the quote currency with no average price", info: quoteSized("canceled", "viqc,fciq", closeTime, 100, 0.0005, 0, 0), exp: quoteSizedDetail(order.PartiallyFilledCancelled, closeTime, 100, 0, 0.0005, 0, 0, 0)},
		{name: "open buy sized in the quote currency with nothing filled", info: quoteSized("open", "viqc,fciq", time.Time{}, 5, 0, 0, 0), exp: quoteSizedDetail(order.Open, time.Time{}, 5, 0, 0, 0, 0, 0)},
		{name: "cancelled buy sized in the quote currency with nothing filled", info: quoteSized("canceled", "viqc,fciq", closeTime, 5, 0, 0, 0), exp: quoteSizedDetail(order.Cancelled, closeTime, 5, 0, 0, 0, 0, 0)},
		{name: "partly filled open market buy sized in the base currency", info: quoteSized("open", "fciq", time.Time{}, 0.3, 0.1, 80000, 8000), exp: quoteSizedDetail(order.PartiallyFilled, time.Time{}, 0, 0.3, 0.1, 0.2, 80000, 8000)},
		{
			name: "partly filled open post only order",
			info: &OrderInfoResponse{
				ClientOrderID:  "gct-detail-1",
				Status:         "open",
				OpenTime:       types.Time(openTime),
				Description:    OrderDescription{Pair: "XBTUSD", Side: "buy", OrderType: "limit", Price: OrderPrice{Value: 81250}},
				TimeInForce:    "gtc",
				Volume:         0.04,
				VolumeExecuted: 0.01,
				Cost:           812.5,
				Fee:            1.3,
				AveragePrice:   81250,
				OrderFlags:     "post,fciq",
			},
			exp: &order.Detail{
				Exchange:             e.Name,
				AssetType:            asset.Spot,
				OrderID:              "O6KIO9-Y73RV-6LFAIX",
				ClientOrderID:        "gct-detail-1",
				Pair:                 wsTestPair,
				Side:                 order.Buy,
				Type:                 order.Limit,
				Status:               order.PartiallyFilled,
				TimeInForce:          order.GoodTillCancel | order.PostOnly,
				Price:                81250,
				AverageExecutedPrice: 81250,
				Amount:               0.04,
				ExecutedAmount:       0.01,
				RemainingAmount:      0.03,
				Cost:                 812.5,
				CostAsset:            currency.USD,
				Fee:                  1.3,
				FeeAsset:             currency.USD,
				Date:                 openTime,
			},
		},
		{
			name: "partly filled cancelled stop loss order without a time in force",
			info: &OrderInfoResponse{
				Status:         "canceled",
				OpenTime:       types.Time(openTime),
				CloseTime:      types.Time(closeTime),
				Description:    OrderDescription{Pair: "XBTUSD", Side: "sell", OrderType: "stop-loss", Price: OrderPrice{Value: 75000}},
				Volume:         0.5,
				VolumeExecuted: 0.25,
				Cost:           18750,
				Fee:            48.75,
				AveragePrice:   75000,
				ReduceOnly:     true,
			},
			exp: &order.Detail{
				Exchange:             e.Name,
				AssetType:            asset.Spot,
				OrderID:              "O6KIO9-Y73RV-6LFAIX",
				Pair:                 wsTestPair,
				Side:                 order.Sell,
				Type:                 order.Stop,
				Status:               order.PartiallyFilledCancelled,
				ReduceOnly:           true,
				TriggerPrice:         75000,
				AverageExecutedPrice: 75000,
				Amount:               0.5,
				ExecutedAmount:       0.25,
				RemainingAmount:      0.25,
				Cost:                 18750,
				CostAsset:            currency.USD,
				Fee:                  48.75,
				FeeAsset:             currency.USD,
				Date:                 openTime,
				CloseTime:            closeTime,
				LastUpdated:          closeTime,
			},
		},
		{
			name: "closed take profit limit order",
			info: &OrderInfoResponse{
				Status:         "closed",
				OpenTime:       types.Time(openTime),
				CloseTime:      types.Time(closeTime),
				Description:    OrderDescription{Pair: "XBTGBP", Side: "buy", OrderType: "take-profit-limit", Price: OrderPrice{Value: 60000}, SecondaryPrice: OrderPrice{Value: 60100}},
				TimeInForce:    "ioc",
				Volume:         0.5,
				VolumeExecuted: 0.5,
				Cost:           30050,
				Fee:            78.13,
				AveragePrice:   60100,
				OrderFlags:     "fcib",
			},
			exp: &order.Detail{
				Exchange:             e.Name,
				AssetType:            asset.Spot,
				OrderID:              "O6KIO9-Y73RV-6LFAIX",
				Pair:                 ordersXBTGBPPair,
				Side:                 order.Buy,
				Type:                 order.TakeProfit | order.Limit,
				Status:               order.Filled,
				TimeInForce:          order.ImmediateOrCancel,
				Price:                60100,
				TriggerPrice:         60000,
				AverageExecutedPrice: 60100,
				Amount:               0.5,
				ExecutedAmount:       0.5,
				Cost:                 30050,
				CostAsset:            currency.GBP,
				Fee:                  78.13,
				FeeAsset:             currency.GBP,
				Date:                 openTime,
				CloseTime:            closeTime,
				LastUpdated:          closeTime,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := e.spotOrderDetail("O6KIO9-Y73RV-6LFAIX", tc.info, e.spotOrderPairs(t.Context(), currency.Pairs{spotTestPair}))
			require.NoErrorf(t, err, "spotOrderDetail must not error for a %s", tc.name)
			assert.Equalf(t, tc.exp, got, "spotOrderDetail should convert a %s", tc.name)
		})
	}

	// A trailing stop's description prices are offsets from the market, as an open trailing stop Kraken returned shows,
	// so its trigger and limit prices are those it holds now
	xrpEUR := currency.NewPairWithDelimiter("XRP", "EUR", "_")
	trailingOpenTime := time.Unix(1706893367, 465664900)
	// The cases share e's pair matcher in order, so each also checks that a conversion keeps nothing from the last
	for _, tc := range []struct {
		name, orderType, price, secondaryPrice string
		exp                                    *order.Detail
	}{
		{
			name:      "trailing stop",
			orderType: "trailing-stop",
			price:     "+50.0000%",
			exp:       &order.Detail{Type: order.TrailingStop, TriggerPrice: 0.23424},
		},
		{
			name:           "trailing stop limit",
			orderType:      "trailing-stop-limit",
			price:          "+50.0000%",
			secondaryPrice: "-0.0100",
			exp:            &order.Detail{Type: order.TrailingStopLimit, TriggerPrice: 0.23424, Price: 0.46847},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var info OrderInfoResponse
			require.NoErrorf(t, json.Unmarshal([]byte(`{"refid":null,"userref":0,"status":"open","opentm":1706893367.4656649,"starttm":0,"expiretm":0,`+
				`"descr":{"pair":"XRPEUR","type":"sell","ordertype":"`+tc.orderType+`","price":"`+tc.price+`","price2":"`+cmp.Or(tc.secondaryPrice, "0")+`","leverage":"none",`+
				`"order":"sell 10.00000000 XRPEUR @ trailing stop `+tc.price+`","close":""},"vol":"10.00000000","vol_exec":"0.00000000","cost":"0.00000000",`+
				`"fee":"0.00000000","price":"0.00000000","stopprice":"0.23424000","limitprice":"0.46847000","misc":"","oflags":"fciq","trigger":"index"}`), &info),
				"Unmarshal must not error for a %s", tc.name)
			got, err := e.spotOrderDetail("OKKB2W-DFVLB-P3NNO6", &info, e.spotOrderPairs(t.Context(), currency.Pairs{spotTestPair}))
			require.NoErrorf(t, err, "spotOrderDetail must not error for a %s", tc.name)
			exp := &order.Detail{
				Exchange:        e.Name,
				AssetType:       asset.Spot,
				OrderID:         "OKKB2W-DFVLB-P3NNO6",
				Pair:            xrpEUR,
				Side:            order.Sell,
				Type:            tc.exp.Type,
				Status:          order.Open,
				Price:           tc.exp.Price,
				TriggerPrice:    tc.exp.TriggerPrice,
				Amount:          10,
				RemainingAmount: 10,
				CostAsset:       currency.EUR,
				FeeAsset:        currency.EUR,
				Date:            trailingOpenTime,
			}
			assert.Equalf(t, exp, got, "spotOrderDetail should convert a %s", tc.name)
		})
	}

	t.Run("partly filled trailing stop", func(t *testing.T) {
		info := OrderInfoResponse{Status: "open", Description: OrderDescription{Pair: "XBTUSD", Side: "sell", OrderType: "trailing-stop", Price: OrderPrice{Value: 500, Offset: "+"}}, Volume: 1, VolumeExecuted: 0.25, AveragePrice: 79050, StopPrice: 79100}
		got, err := e.spotOrderDetail("O6KIO9-Y73RV-6LFAIX", &info, e.spotOrderPairs(t.Context(), currency.Pairs{spotTestPair}))
		require.NoError(t, err, "spotOrderDetail must not error for a partly filled trailing stop")
		assert.Equal(t, 79100.0, got.TriggerPrice, "spotOrderDetail should give a trailing stop's trigger price once some of it has filled")
	})

	valid := OrderInfoResponse{Status: "open", Description: OrderDescription{Pair: "XBTUSD", Side: "buy", OrderType: "limit", Price: OrderPrice{Value: 81250}}, TimeInForce: "gtc"}
	// The cases share e's pair matcher in order, so each also checks that a conversion keeps nothing from the last
	for _, tc := range []struct {
		name   string
		modify func(*OrderInfoResponse)
		err    error
	}{
		{"an order on a pair the request leaves out", func(o *OrderInfoResponse) { o.Description.Pair = "WAVESUSD" }, currency.ErrPairNotFound},
		{"an order without a side", func(o *OrderInfoResponse) { o.Description.Side = "" }, order.ErrSideIsInvalid},
		{"an unknown order type", func(o *OrderInfoResponse) { o.Description.OrderType = "moon" }, errUnknownOrderType},
		{"an unknown status", func(o *OrderInfoResponse) { o.Status = "moon" }, errUnknownOrderStatus},
		{"an unknown time in force", func(o *OrderInfoResponse) { o.TimeInForce = "gtx" }, order.ErrInvalidTimeInForce},
	} {
		t.Run(tc.name, func(t *testing.T) {
			info := valid
			tc.modify(&info)
			_, err := e.spotOrderDetail("O6KIO9-Y73RV-6LFAIX", &info, e.spotOrderPairs(t.Context(), currency.Pairs{spotTestPair}))
			assert.ErrorIsf(t, err, tc.err, "spotOrderDetail should reject %s", tc.name)
		})
	}
}

func TestSpotOrderTrades(t *testing.T) {
	t.Parallel()
	ids := make([]string, 41)
	for i := range ids {
		ids[i] = "TNP" + strconv.Itoa(100+i*7%41) + "-HV7VA-9AD78E" // unsorted, so that sorting them shows
	}
	// The reply leaves this trade out, so only its ID is known
	missing := ids[6]
	var (
		mu        sync.Mutex
		requested []string
	)
	ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/0/private/QueryTrades", r.URL.Path, "spotOrderTrades should call Query Trades Info")
		var req struct {
			TradeIDs string `json:"txid"`
		}
		assert.NoError(t, json.Unmarshal([]byte(tradingRequestBody(t, r)), &req), "Unmarshal should not error")
		mu.Lock()
		requested = append(requested, req.TradeIDs)
		mu.Unlock()
		trades := make(map[string]any)
		for id := range strings.SplitSeq(req.TradeIDs, ",") {
			if id == missing {
				continue
			}
			i := slices.Index(ids, id)
			trades[id] = map[string]any{
				"aclass": "forex", "cost": "810.00000", "ext_exec_id": "EXEC-" + strconv.Itoa(56000+i), "fee": "2.10600", "maker": i%2 == 0,
				"misc": "", "ordertxid": "O6KIO9-Y73RV-6LFAIX", "ordertype": "limit", "pair": "XXBTZUSD", "price": "81000.00000",
				"time": float64(1791530000+i) + 0.5, "trade_id": 40300000 + i, "tradeordertype": "limit", "type": "buy", "vol": "0.01000000",
			}
		}
		resp, err := json.Marshal(map[string]any{"error": []string{}, "result": trades})
		assert.NoError(t, err, "Marshal should not error")
		_, _ = w.Write(resp)
	})
	d := &order.Detail{Type: order.Limit, Side: order.Buy, FeeAsset: currency.USD}
	got := ex.spotOrderTrades(t.Context(), &OrderInfoResponse{TradeIDs: slices.Clone(ids)}, d)
	exp := make([]order.TradeHistory, 0, len(ids))
	for i, id := range ids {
		if id == missing {
			exp = append(exp, order.TradeHistory{TID: id, Exchange: ex.Name})
			continue
		}
		exp = append(exp, order.TradeHistory{
			TID:       id,
			Price:     81000,
			Amount:    0.01,
			Fee:       2.106,
			FeeAsset:  "USD",
			Exchange:  ex.Name,
			Type:      order.Limit,
			Side:      order.Buy,
			Timestamp: time.UnixMilli(int64(1791530000+i)*1000 + 500),
			IsMaker:   i%2 == 0,
			Total:     810,
		})
	}
	assert.Equal(t, exp, got, "spotOrderTrades should return each trade in the order's order, by its ID alone when Kraken leaves it out")
	mu.Lock()
	assert.Equal(t, []string{strings.Join(ids[:20], ","), strings.Join(ids[20:40], ","), ids[40]}, requested, "spotOrderTrades should query the trades 20 at a time")
	mu.Unlock()

	for _, tc := range []struct {
		refusal string // Kraken's error, or Bad Gateway for a request that fails with that status
		first   string // the reply to the first request, if it is not refused too
	}{
		{refusal: "EGeneral:Permission denied"},
		{refusal: "EGeneral:Permission denied", first: `{"error":[],"result":{"` + ids[0] + `":{"price":"81000.00000","vol":"0.01000000"}}}`},
		{refusal: "EGeneral:Invalid arguments"},
		{refusal: "EAPI:Invalid nonce"},
		{refusal: "Bad Gateway", first: `{"error":[],"result":{"` + ids[0] + `":{"price":"81000.00000","vol":"0.01000000"}}}`},
	} {
		t.Run(fmt.Sprintf("%s, after a reply %t", tc.refusal, tc.first != ""), func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int32
			ex := newHTTPTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
				if requests.Add(1) == 1 && tc.first != "" {
					_, _ = w.Write([]byte(tc.first))
					return
				}
				if tc.refusal == "Bad Gateway" {
					http.Error(w, tc.refusal, http.StatusBadGateway)
					return
				}
				_, _ = w.Write([]byte(`{"error":["` + tc.refusal + `"]}`))
			})
			exp, asked := make([]order.TradeHistory, len(ids)), int32(1)
			for i, id := range ids {
				exp[i] = order.TradeHistory{TID: id, Exchange: ex.Name}
			}
			if tc.first != "" {
				exp[0] = order.TradeHistory{TID: ids[0], Price: 81000, Amount: 0.01, FeeAsset: "USD", Exchange: ex.Name, Type: order.Limit, Side: order.Buy}
				asked = 2
			}
			assert.Equal(t, exp, ex.spotOrderTrades(t.Context(), &OrderInfoResponse{TradeIDs: ids}, d), "spotOrderTrades should return the IDs alone of the trades it cannot read")
			assert.Equal(t, asked, requests.Load(), "spotOrderTrades should ask for no more trades once a request fails")
		})
	}
}

// ordersFillsOrderID is the futures order whose fills ordersFuturesFills holds, which is neither open nor still
// cached by Get Specific Orders' Status
const ordersFillsOrderID = "bd229873-78e4-45f7-ad1e-5b84a8a2c87a"

// ordersFuturesFills is Get fills' reply holding two fills of ordersFillsOrderID, newest first, around another order's
const ordersFuturesFills = `{"fills":[` +
	`{"cliOrdId":"gct-fills-1","fillTime":"2026-10-09T08:41:07.335Z","fillType":"taker","fill_id":"5c0e9a1f-2b7d-4e36-8f41-9d2a6c3b8e70","order_id":"` + ordersFillsOrderID +
	`","price":81447,"realized_pnl":0,"sequence_id":"57","side":"buy","size":0.25,"symbol":"PF_XBTUSD"},` +
	`{"cliOrdId":null,"fillTime":"2026-10-09T08:40:51.902Z","fillType":"maker","fill_id":"8a4f2d6b-1c9e-4b7a-a3f5-0e6d8c2b4a91","order_id":"d6e7f8a9-b0c1-4d2e-9f3a-4b5c6d7e8f90",` +
	`"price":81460,"realized_pnl":0.0012,"sequence_id":"55","side":"sell","size":0.0004,"symbol":"PF_XBTUSD"},` +
	`{"cliOrdId":"gct-fills-1","fillTime":"2026-10-09T08:40:12.118Z","fillType":"maker","fill_id":"3e7b1c5d-9a2f-4d68-b0e4-7f1a3c9d5b26","order_id":"` + ordersFillsOrderID +
	`","price":81450,"realized_pnl":0,"sequence_id":"51","side":"buy","size":0.5,"symbol":"PF_XBTUSD"}` +
	`],"result":"success","serverTime":"2026-10-09T08:42:00.004Z"}`

// ordersFuturesFillTrades returns the trades of ordersFillsOrderID that ordersFuturesFills holds, newest first
func ordersFuturesFillTrades(exchangeName string) []order.TradeHistory {
	return []order.TradeHistory{
		{TID: "5c0e9a1f-2b7d-4e36-8f41-9d2a6c3b8e70", Price: 81447, Amount: 0.25, Exchange: exchangeName, Side: order.Buy, Timestamp: time.Date(2026, 10, 9, 8, 41, 7, 335000000, time.UTC)},
		{TID: "3e7b1c5d-9a2f-4d68-b0e4-7f1a3c9d5b26", Price: 81450, Amount: 0.5, Exchange: exchangeName, Side: order.Buy, Timestamp: time.Date(2026, 10, 9, 8, 40, 12, 118000000, time.UTC), IsMaker: true},
	}
}

// historyListing is a Derivatives history listing serving its pages by the continuation token requesting them, "" for
// the first, which records each request's query. A token requested twice, or one it holds no page for, is refused with
// a 400, so a pager that does not advance fails instead of looping
type historyListing struct {
	pages     map[string]string
	mu        sync.Mutex
	requested []url.Values
}

// newHistoryListing returns a listing whose pages hold these events, each page but the last continued to the next
func newHistoryListing(pages ...[]string) *historyListing {
	l := &historyListing{pages: make(map[string]string, len(pages))}
	var token string
	for i, elements := range pages {
		var next string
		if i < len(pages)-1 {
			next = "page" + strconv.Itoa(i+2)
		}
		l.pages[token] = futuresHistoryPage(next, elements...)
		token = next
	}
	return l
}

// serve answers a request with the page of its continuation token
func (l *historyListing) serve(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	token := q.Get("continuation_token")
	l.mu.Lock()
	repeated := slices.ContainsFunc(l.requested, func(v url.Values) bool { return v.Get("continuation_token") == token })
	l.requested = append(l.requested, q)
	l.mu.Unlock()
	page, ok := l.pages[token]
	if repeated || !ok {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"status":"bad_request","reason":"The continuation token was requested before or never given."}`))
		return
	}
	_, _ = w.Write([]byte(page))
}

// queries returns the encoded queries of the requests made so far
func (l *historyListing) queries() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	queries := make([]string, len(l.requested))
	for i := range l.requested {
		queries[i] = l.requested[i].Encode()
	}
	return queries
}

// futuresHistoryPage returns a page of a Derivatives account history listing holding elements, continued by next when
// it is set
func futuresHistoryPage(next string, elements ...string) string {
	page := `{"accountUid":"` + futuresHistoryTestAccount + `","len":` + strconv.Itoa(len(elements)) + `,"serverTime":"2026-10-09T08:42:00.010Z","elements":[` + strings.Join(elements, ",") + `]`
	if next != "" {
		page += `,"continuationToken":"` + next + `"`
	}
	return page + `}`
}

// futuresHistoryElement returns an account history event of kind holding body, which happened at
func futuresHistoryElement(uid string, at time.Time, kind, body string) string {
	return `{"uid":"` + uid + `","timestamp":` + strconv.FormatInt(at.UnixMilli(), 10) + `,"event":{"` + kind + `":` + body + `}}`
}

// futuresHistoryOrderJSON returns a PF_XBTUSD order as order events report it
func futuresHistoryOrderJSON(id, clientID, direction, orderType, quantity, filled string, placed, updated time.Time) string {
	return `{"uid":"` + id + `","accountUid":"` + futuresHistoryTestAccount + `","tradeable":"PF_XBTUSD","direction":"` + direction + `","quantity":"` + quantity +
		`","filled":"` + filled + `","timestamp":` + strconv.FormatInt(placed.UnixMilli(), 10) + `,"limitPrice":"81450","orderType":"` + orderType +
		`","clientId":"` + clientID + `","reduceOnly":false,"lastUpdateTimestamp":` + strconv.FormatInt(updated.UnixMilli(), 10) + `}`
}

// newOrdersFillsExchange returns an exchange named after the test whose futures endpoints hold no open orders, no
// cached status of ordersFillsOrderID, fills and the order events orderEvents serves, and refuse the request to
// failingPath
func newOrdersFillsExchange(t *testing.T, failingPath, fills string, orderEvents *historyListing) *Exchange {
	t.Helper()
	return newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == failingPath {
			_, _ = w.Write([]byte(`{"result":"error","error":"apiLimitExceeded","serverTime":"2026-10-09T08:42:00.001Z"}`))
			return
		}
		switch r.URL.Path {
		case "/derivatives/api/v3/openorders":
			_, _ = w.Write([]byte(`{"openOrders":[],"result":"success","serverTime":"2026-10-09T08:42:00.001Z"}`))
		case "/derivatives/api/v3/orders/status":
			assert.Equal(t, "orderIds="+ordersFillsOrderID, r.URL.RawQuery, "the order's status should be asked for")
			_, _ = w.Write([]byte(`{"orders":[],"result":"success","serverTime":"2026-10-09T08:42:00.002Z"}`))
		case "/derivatives/api/v3/fills":
			_, _ = w.Write([]byte(fills))
		case "/api/history/v3/orders":
			orderEvents.serve(w, r)
		default:
			assert.Failf(t, "only the open orders, order status, fills and order events endpoints should be called", "%s", r.URL.Path)
		}
	})
}

func TestFuturesOrderInfo(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"/derivatives/api/v3/openorders", "/derivatives/api/v3/orders/status", "/derivatives/api/v3/fills"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			ex := newOrdersFillsExchange(t, path, ordersFuturesFills, newHistoryListing([]string{}))
			_, err := ex.futuresOrderInfo(t.Context(), ordersFillsOrderID)
			assert.ErrorIsf(t, err, errAPIResponse, "futuresOrderInfo should return the error of %s", path)
		})
	}
	for _, tc := range []struct {
		name, field, value string
		err                error
	}{
		{"side", `"side":"buy"`, `"side":"moon"`, order.ErrSideIsInvalid},
		{"symbol", `"symbol":"PF_XBTUSD"`, `"symbol":""`, currency.ErrSymbolStringEmpty},
	} {
		t.Run("fills without a valid "+tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newOrdersFillsExchange(t, "", strings.ReplaceAll(ordersFuturesFills, tc.field, tc.value), newHistoryListing([]string{}))
			_, err := ex.futuresOrderInfo(t.Context(), ordersFillsOrderID)
			assert.ErrorIsf(t, err, tc.err, "futuresOrderInfo should return the error of a fill without a valid %s", tc.name)
		})
	}
	for _, tc := range []struct {
		name, open, status string
		err                error
	}{
		{"an open order of an unknown type", `{"order_id":"o-1","symbol":"PF_XBTUSD","side":"buy","orderType":"odd","status":"untouched"}`, "", errUnknownOrderType},
		{"an order of an unknown status", "", `{"order":{"orderId":"o-1","symbol":"PF_XBTUSD","side":"buy","type":"ORDER"},"status":"ODD"}`, errUnknownOrderStatus},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newRouteTestExchange(t, map[string][]byte{
				"/derivatives/api/v3/openorders":    []byte(`{"result":"success","openOrders":[` + tc.open + `]}`),
				"/derivatives/api/v3/orders/status": []byte(`{"result":"success","orders":[` + tc.status + `]}`),
			})
			_, err := ex.futuresOrderInfo(t.Context(), "o-1")
			assert.ErrorIs(t, err, tc.err, "futuresOrderInfo should return why it cannot convert the order")
		})
	}
	t.Run("listed last of the open orders", func(t *testing.T) {
		t.Parallel()
		ex := newRouteTestExchange(t, map[string][]byte{"/derivatives/api/v3/openorders": []byte(ordersFuturesStopAndTakeProfitListing)})
		got, err := ex.futuresOrderInfo(t.Context(), "9ac37735-a838-4323-9dd2-5c672bd97b54")
		require.NoError(t, err, "futuresOrderInfo must find the order listed last")
		assert.Equal(t, "9ac37735-a838-4323-9dd2-5c672bd97b54", got.OrderID, "futuresOrderInfo should return the order listed last")
	})
	// The order events only add how the order ended, so its fills are returned when they cannot be read
	ex := newOrdersFillsExchange(t, "/api/history/v3/orders", ordersFuturesFills, newHistoryListing([]string{}))
	fillsOnly, err := ex.futuresOrderInfo(t.Context(), ordersFillsOrderID)
	require.NoError(t, err, "futuresOrderInfo must not error when the order events cannot be read")
	assert.Equal(t, order.UnknownStatus, fillsOnly.Status, "futuresOrderInfo should return no status when the order events cannot be read")
	assert.Equal(t, ordersFuturesFillTrades(ex.Name), fillsOnly.Trades, "futuresOrderInfo should return the order's fills when the order events cannot be read")

	// Order events are timed in milliseconds, which decode to local times, at the times of the order's fills. They give
	// an order's quantity as what remains of it: this order of 2 fills 0.5, then 0.25
	placed, firstFill, lastFill, cancelled := time.UnixMilli(1791535200050), time.UnixMilli(1791535212118), time.UnixMilli(1791535267335), time.UnixMilli(1791535290000)
	afterFirstFill := futuresHistoryOrderJSON(ordersFillsOrderID, "gct-fills-1", "Buy", "Limit", "1.5", "0.5", placed, firstFill)
	afterLastFill := futuresHistoryOrderJSON(ordersFillsOrderID, "gct-fills-1", "Buy", "Limit", "1.25", "0.75", placed, lastFill)
	lastFillEvent := futuresHistoryElement("e1a2b3c4-0001-4000-8000-000000000001", lastFill, "OrderUpdated",
		`{"oldOrder":`+afterFirstFill+`,"newOrder":`+afterLastFill+`,"reason":"partial_fill","reducedQuantity":"0"}`)
	// An order of 0.75, which the same fills fill in full
	fullFillEvent := futuresHistoryElement("e1a2b3c4-0001-4000-8000-000000000002", lastFill, "OrderUpdated",
		`{"oldOrder":`+futuresHistoryOrderJSON(ordersFillsOrderID, "gct-fills-1", "Buy", "Limit", "0.25", "0.5", placed, firstFill)+
			`,"newOrder":`+futuresHistoryOrderJSON(ordersFillsOrderID, "gct-fills-1", "Buy", "Limit", "0", "0.75", placed, lastFill)+`,"reason":"full_fill","reducedQuantity":"0"}`)
	cancelEvent := futuresHistoryElement("e1a2b3c4-0001-4000-8000-000000000003", cancelled, "OrderCancelled", `{"order":`+afterLastFill+`,"reason":"cancelled_by_user"}`)
	// An order of 2 whose last fill is 0.75 has less of it left open than its fills hold
	largerFills := strings.Replace(ordersFuturesFills, `"size":0.25`, `"size":0.75`, 1)
	largerTrades := func(exchangeName string) []order.TradeHistory {
		trades := ordersFuturesFillTrades(exchangeName)
		trades[0].Amount = 0.75
		return trades
	}
	afterLargerFill := futuresHistoryOrderJSON(ordersFillsOrderID, "gct-fills-1", "Buy", "Limit", "0.75", "1.25", placed, lastFill)
	largerFillEvent := futuresHistoryElement("e1a2b3c4-0001-4000-8000-000000000006", lastFill, "OrderUpdated",
		`{"oldOrder":`+afterFirstFill+`,"newOrder":`+afterLargerFill+`,"reason":"partial_fill","reducedQuantity":"0"}`)
	largerCancelEvent := futuresHistoryElement("e1a2b3c4-0001-4000-8000-000000000007", cancelled, "OrderCancelled", `{"order":`+afterLargerFill+`,"reason":"cancelled_by_user"}`)
	// An immediate or cancel order of 2 fills 0.5 and 0.75 as it is placed, and its unfilled 0.75 is rejected
	iocFills := strings.Replace(largerFills, "2026-10-09T08:40:12.118Z", "2026-10-09T08:41:07.335Z", 1)
	iocTrades := func(exchangeName string) []order.TradeHistory {
		trades := largerTrades(exchangeName)
		trades[1].Timestamp = trades[0].Timestamp
		return trades
	}
	iocRejectedEvent := futuresHistoryElement("e1a2b3c4-0001-4000-8000-000000000008", lastFill, "OrderRejected",
		`{"order":`+futuresHistoryOrderJSON(ordersFillsOrderID, "gct-fills-1", "Buy", "IoC", "0.75", "1.25", lastFill, lastFill)+
			`,"orderError":"ioc_would_enter_book","reason":"new_user_order"}`)
	// Events of other orders on the market, including one closing and one Kraken sent with a type it could not name
	otherOrder := futuresHistoryOrderJSON("d6e7f8a9-b0c1-4d2e-9f3a-4b5c6d7e8f90", "", "Sell", "Post", "0.5", "0.0004", placed, lastFill)
	otherCancelEvent := futuresHistoryElement("e1a2b3c4-0001-4000-8000-000000000004", lastFill.Add(time.Second), "OrderCancelled", `{"order":`+otherOrder+`,"reason":"cancelled_by_user"}`)
	undecodedEvent := futuresHistoryElement("e1a2b3c4-0001-4000-8000-000000000005", lastFill.Add(2*time.Second), "OrderPlaced",
		`{"order":`+futuresHistoryOrderJSON("1f2e3d4c-5b6a-4978-8695-a4b3c2d1e0f9", "", "Buy", "Moon", "1", "0", lastFill, lastFill)+`,"reason":"new_user_order","reducedQuantity":""}`)
	// The order's final event cannot come before its last fill, a second before which the search starts
	query := "count=1000&since=1791535266335&sort=asc&tradeable=PF_XBTUSD"
	for _, tc := range []struct {
		name    string
		fills   string
		pages   [][]string
		exp     func(exchangeName string) *order.Detail
		queries []string
	}{
		{
			name:  "cancelled after its last fill",
			fills: ordersFuturesFills,
			pages: [][]string{{lastFillEvent, otherCancelEvent, cancelEvent}},
			exp: func(exchangeName string) *order.Detail {
				return &order.Detail{
					Exchange:        exchangeName,
					AssetType:       asset.Futures,
					OrderID:         ordersFillsOrderID,
					ClientOrderID:   "gct-fills-1",
					Pair:            futuresTestPair,
					Side:            order.Buy,
					Type:            order.Limit,
					Status:          order.PartiallyFilledCancelled,
					Price:           81450,
					Amount:          2,
					ExecutedAmount:  0.75,
					RemainingAmount: 1.25,
					Date:            placed,
					LastUpdated:     cancelled,
					Trades:          ordersFuturesFillTrades(exchangeName),
				}
			},
			queries: []string{query},
		},
		{
			name:  "cancelled with less of it open than its fills hold, on a later page",
			fills: largerFills,
			pages: [][]string{{largerFillEvent, otherCancelEvent}, {largerCancelEvent}},
			exp: func(exchangeName string) *order.Detail {
				return &order.Detail{
					Exchange:        exchangeName,
					AssetType:       asset.Futures,
					OrderID:         ordersFillsOrderID,
					ClientOrderID:   "gct-fills-1",
					Pair:            futuresTestPair,
					Side:            order.Buy,
					Type:            order.Limit,
					Status:          order.PartiallyFilledCancelled,
					Price:           81450,
					Amount:          2,
					ExecutedAmount:  1.25,
					RemainingAmount: 0.75,
					Date:            placed,
					LastUpdated:     cancelled,
					Trades:          largerTrades(exchangeName),
				}
			},
			queries: []string{query, "continuation_token=page2&" + query},
		},
		{
			name:  "immediate or cancel order rejected after its fills",
			fills: iocFills,
			pages: [][]string{{iocRejectedEvent}},
			exp: func(exchangeName string) *order.Detail {
				return &order.Detail{
					Exchange:        exchangeName,
					AssetType:       asset.Futures,
					OrderID:         ordersFillsOrderID,
					ClientOrderID:   "gct-fills-1",
					Pair:            futuresTestPair,
					Side:            order.Buy,
					Type:            order.Limit,
					TimeInForce:     order.ImmediateOrCancel,
					Status:          order.PartiallyFilledCancelled,
					Price:           81450,
					Amount:          2,
					ExecutedAmount:  1.25,
					RemainingAmount: 0.75,
					Date:            lastFill,
					LastUpdated:     lastFill,
					Trades:          iocTrades(exchangeName),
				}
			},
			queries: []string{query},
		},
		{
			name:  "filled by its last fill",
			fills: ordersFuturesFills,
			pages: [][]string{{fullFillEvent}},
			exp: func(exchangeName string) *order.Detail {
				return &order.Detail{
					Exchange:       exchangeName,
					AssetType:      asset.Futures,
					OrderID:        ordersFillsOrderID,
					ClientOrderID:  "gct-fills-1",
					Pair:           futuresTestPair,
					Side:           order.Buy,
					Type:           order.Limit,
					Status:         order.Filled,
					Price:          81450,
					Amount:         0.75,
					ExecutedAmount: 0.75,
					Date:           placed,
					LastUpdated:    lastFill,
					Trades:         ordersFuturesFillTrades(exchangeName),
				}
			},
			queries: []string{query},
		},
		{
			name:  "cancelled on a contract no longer listed",
			fills: strings.ReplaceAll(ordersFuturesFills, `"PF_XBTUSD"`, `"PF_ZORAUSD"`),
			pages: [][]string{{strings.ReplaceAll(lastFillEvent, `"PF_XBTUSD"`, `"PF_ZORAUSD"`), strings.ReplaceAll(cancelEvent, `"PF_XBTUSD"`, `"PF_ZORAUSD"`)}},
			exp: func(exchangeName string) *order.Detail {
				return &order.Detail{
					Exchange:        exchangeName,
					AssetType:       asset.Futures,
					OrderID:         ordersFillsOrderID,
					ClientOrderID:   "gct-fills-1",
					Pair:            futuresUnlistedPair,
					Side:            order.Buy,
					Type:            order.Limit,
					Status:          order.PartiallyFilledCancelled,
					Price:           81450,
					Amount:          2,
					ExecutedAmount:  0.75,
					RemainingAmount: 1.25,
					Date:            placed,
					LastUpdated:     cancelled,
					Trades:          ordersFuturesFillTrades(exchangeName),
				}
			},
			queries: []string{strings.Replace(query, "PF_XBTUSD", "PF_ZORAUSD", 1)},
		},
		{
			name: "fills on a contract no longer listed, with a newer fill of another order on a listed one and no order events",
			fills: strings.Replace(strings.ReplaceAll(ordersFuturesFills, `"PF_XBTUSD"`, `"PF_ZORAUSD"`), `"fills":[`, `"fills":[{"cliOrdId":null,"fillTime":"2026-10-09T08:41:30.417Z",`+
				`"fillType":"maker","fill_id":"4b9d2e7c-6f18-4a53-9c0b-2d7e5f8a1c36","order_id":"a7c3e5d1-4f82-4b96-8e0d-1c5f7a9b3d24","price":81460,"realized_pnl":0,"sequence_id":"58",`+
				`"side":"sell","size":0.0004,"symbol":"PF_XBTUSD"},`, 1),
			pages: [][]string{{}},
			exp: func(exchangeName string) *order.Detail {
				return &order.Detail{
					Exchange:      exchangeName,
					AssetType:     asset.Futures,
					OrderID:       ordersFillsOrderID,
					ClientOrderID: "gct-fills-1",
					Pair:          futuresUnlistedPair,
					Side:          order.Buy,
					LastUpdated:   time.Date(2026, 10, 9, 8, 41, 7, 335000000, time.UTC),
					Trades:        ordersFuturesFillTrades(exchangeName),
				}
			},
			queries: []string{strings.Replace(query, "PF_XBTUSD", "PF_ZORAUSD", 1)},
		},
		{
			name:    "fills on a listed contract named in lower case, with no order events",
			fills:   strings.ReplaceAll(ordersFuturesFills, `"PF_XBTUSD"`, `"pf_xbtusd"`),
			pages:   [][]string{{}},
			queries: []string{query},
		},
		{
			name:    "order events showing no end",
			fills:   ordersFuturesFills,
			pages:   [][]string{{lastFillEvent, otherCancelEvent}},
			queries: []string{query},
		},
		{
			name:  "ending on the last page searched",
			fills: ordersFuturesFills,
			pages: [][]string{{lastFillEvent}, {otherCancelEvent}, {undecodedEvent, cancelEvent}},
			exp: func(exchangeName string) *order.Detail {
				return &order.Detail{
					Exchange:        exchangeName,
					AssetType:       asset.Futures,
					OrderID:         ordersFillsOrderID,
					ClientOrderID:   "gct-fills-1",
					Pair:            futuresTestPair,
					Side:            order.Buy,
					Type:            order.Limit,
					Status:          order.PartiallyFilledCancelled,
					Price:           81450,
					Amount:          2,
					ExecutedAmount:  0.75,
					RemainingAmount: 1.25,
					Date:            placed,
					LastUpdated:     cancelled,
					Trades:          ordersFuturesFillTrades(exchangeName),
				}
			},
			queries: []string{query, "continuation_token=page2&" + query, "continuation_token=page3&" + query},
		},
		{
			name:    "ending past the pages searched",
			fills:   ordersFuturesFills,
			pages:   [][]string{{lastFillEvent}, {otherCancelEvent}, {undecodedEvent}, {cancelEvent}},
			queries: []string{query, "continuation_token=page2&" + query, "continuation_token=page3&" + query},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			events := newHistoryListing(tc.pages...)
			ex := newOrdersFillsExchange(t, "", tc.fills, events)
			got, err := ex.futuresOrderInfo(t.Context(), ordersFillsOrderID)
			require.NoError(t, err, "futuresOrderInfo must not error")
			assert.Equal(t, tc.queries, events.queries(), "futuresOrderInfo should search the order's market from its last fill, a bounded number of pages")
			if tc.exp != nil {
				assert.Equal(t, tc.exp(ex.Name), got, "futuresOrderInfo should return the order as its final event left it, with its trades")
				return
			}
			assert.Equal(t, &order.Detail{
				Exchange:      ex.Name,
				AssetType:     asset.Futures,
				OrderID:       ordersFillsOrderID,
				ClientOrderID: "gct-fills-1",
				Pair:          futuresTestPair,
				Side:          order.Buy,
				LastUpdated:   time.Date(2026, 10, 9, 8, 41, 7, 335000000, time.UTC),
				Trades:        ordersFuturesFillTrades(ex.Name),
			}, got, "futuresOrderInfo should return an order whose order events do not show how it ended as its trades alone")
		})
	}
}

func TestFuturesOrderFinalState(t *testing.T) {
	t.Parallel()

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("no order events are recorded at the search's count")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		got, err := e.futuresOrderFinalState(t.Context(), "00000000-0000-4000-8000-000000000000", futuresTestPair, time.Now().Add(-time.Hour))
		require.NoError(t, err, "futuresOrderFinalState must not error")
		assert.Nil(t, got, "futuresOrderFinalState should find no event closing an order ID assumed unused")
	})

	// Order events give an order's quantity as what remains of it: this order of 2 has filled 0.5 at its last fill
	placed, lastFill, closed := time.UnixMilli(1791535200050), time.UnixMilli(1791535267335), time.UnixMilli(1791535290000)
	const otherOrderID = "d6e7f8a9-b0c1-4d2e-9f3a-4b5c6d7e8f90"
	partlyFilled := futuresHistoryOrderJSON(ordersFillsOrderID, "gct-final-1", "Buy", "Limit", "1.5", "0.5", placed, lastFill)
	openEvent := futuresHistoryElement("e2b3c4d5-0001-4000-8000-000000000001", lastFill, "OrderUpdated",
		`{"oldOrder":`+futuresHistoryOrderJSON(ordersFillsOrderID, "gct-final-1", "Buy", "Limit", "2", "0", placed, placed)+`,"newOrder":`+partlyFilled+`,"reason":"partial_fill","reducedQuantity":"0"}`)
	cancelEvent := futuresHistoryElement("e2b3c4d5-0001-4000-8000-000000000002", closed, "OrderCancelled", `{"order":`+partlyFilled+`,"reason":"cancelled_by_user"}`)
	fullFillEvent := futuresHistoryElement("e2b3c4d5-0001-4000-8000-000000000003", closed, "OrderUpdated",
		`{"oldOrder":`+partlyFilled+`,"newOrder":`+futuresHistoryOrderJSON(ordersFillsOrderID, "gct-final-1", "Buy", "Limit", "0", "2", placed, closed)+`,"reason":"full_fill","reducedQuantity":"0"}`)
	rejectedEvent := futuresHistoryElement("e2b3c4d5-0001-4000-8000-000000000004", closed, "OrderRejected",
		`{"order":`+futuresHistoryOrderJSON(ordersFillsOrderID, "gct-final-1", "Buy", "Post", "2", "0", lastFill, lastFill)+`,"orderError":"post_would_execute","reason":"new_user_order"}`)
	notFoundEvent := futuresHistoryElement("e2b3c4d5-0001-4000-8000-000000000005", lastFill, "OrderNotFound", `{"accountUid":"`+futuresHistoryTestAccount+`","orderId":"Uuid(uuid=`+ordersFillsOrderID+`)"}`)
	otherCancelEvent := futuresHistoryElement("e2b3c4d5-0001-4000-8000-000000000006", lastFill.Add(time.Second), "OrderCancelled",
		`{"order":`+futuresHistoryOrderJSON(otherOrderID, "", "Sell", "Post", "0.5", "0", placed, lastFill)+`,"reason":"cancelled_by_user"}`)
	otherUndecodedEvent := futuresHistoryElement("e2b3c4d5-0001-4000-8000-000000000007", lastFill.Add(time.Second), "OrderCancelled",
		`{"order":`+futuresHistoryOrderJSON(otherOrderID, "", "Sell", "Moon", "0.5", "0", placed, lastFill)+`,"reason":"cancelled_by_user"}`)
	undecodedCancelEvent := futuresHistoryElement("e2b3c4d5-0001-4000-8000-000000000008", closed, "OrderCancelled",
		`{"order":`+futuresHistoryOrderJSON(ordersFillsOrderID, "gct-final-1", "Buy", "Moon", "1.5", "0.5", placed, lastFill)+`,"reason":"cancelled_by_user"}`)
	otherLaterCancelEvent := futuresHistoryElement("e2b3c4d5-0001-4000-8000-000000000009", closed.Add(time.Second), "OrderCancelled",
		`{"order":`+futuresHistoryOrderJSON(otherOrderID, "", "Sell", "Post", "0.5", "0", placed, lastFill)+`,"reason":"cancelled_by_user"}`)
	unfilledCancelEvent := futuresHistoryElement("e2b3c4d5-0001-4000-8000-00000000000a", closed, "OrderCancelled",
		`{"order":`+futuresHistoryOrderJSON(ordersFillsOrderID, "gct-final-1", "Buy", "Limit", "2", "0", placed, placed)+`,"reason":"cancelled_by_user"}`)
	fullFillAtLastFillEvent := futuresHistoryElement("e2b3c4d5-0001-4000-8000-00000000000b", lastFill, "OrderUpdated",
		`{"oldOrder":`+futuresHistoryOrderJSON(ordersFillsOrderID, "gct-final-1", "Buy", "Limit", "2", "0", placed, placed)+`,"newOrder":`+futuresHistoryOrderJSON(ordersFillsOrderID, "gct-final-1", "Buy", "Limit", "0", "2", placed, lastFill)+`,"reason":"full_fill","reducedQuantity":"0"}`)
	quickPlaced := lastFill.Add(-500 * time.Millisecond)
	quickPlacedOrder := futuresHistoryOrderJSON(ordersFillsOrderID, "gct-final-1", "Buy", "Limit", "2", "0", quickPlaced, quickPlaced)
	quickPartlyFilled := futuresHistoryOrderJSON(ordersFillsOrderID, "gct-final-1", "Buy", "Limit", "1.5", "0.5", quickPlaced, lastFill)
	quickPlacedEvent := futuresHistoryElement("e2b3c4d5-0001-4000-8000-00000000000c", quickPlaced, "OrderPlaced", `{"order":`+quickPlacedOrder+`,"reason":"new_user_order","reducedQuantity":""}`)
	quickFillEvent := futuresHistoryElement("e2b3c4d5-0001-4000-8000-00000000000d", lastFill, "OrderUpdated",
		`{"oldOrder":`+quickPlacedOrder+`,"newOrder":`+quickPartlyFilled+`,"reason":"partial_fill","reducedQuantity":"0"}`)
	quickCancelEvent := futuresHistoryElement("e2b3c4d5-0001-4000-8000-00000000000e", closed, "OrderCancelled", `{"order":`+quickPartlyFilled+`,"reason":"cancelled_by_user"}`)
	immediateRejectedEvent := futuresHistoryElement("e2b3c4d5-0001-4000-8000-00000000000f", lastFill, "OrderRejected",
		`{"order":`+futuresHistoryOrderJSON(ordersFillsOrderID, "gct-final-1", "Buy", "IoC", "1.5", "0.5", quickPlaced, lastFill)+`,"reason":"new_user_order"}`)
	editRejectedEvent := futuresHistoryElement("e2b3c4d5-0001-4000-8000-000000000011", lastFill.Add(time.Second), "OrderEditRejected",
		`{"oldOrder":`+partlyFilled+`,"attemptedOrder":`+futuresHistoryOrderJSON(ordersFillsOrderID, "gct-final-1", "Buy", "Limit", "4.5", "0.5", placed, lastFill.Add(time.Second))+`,"orderError":"insufficient_available_funds"}`)
	undecodedRejectedEvent := futuresHistoryElement("e2b3c4d5-0001-4000-8000-000000000012", closed, "OrderRejected",
		`{"order":`+futuresHistoryOrderJSON(ordersFillsOrderID, "gct-final-1", "Buy", "Moon", "2", "0", lastFill, lastFill)+`,"orderError":"post_would_execute","reason":"new_user_order"}`)
	mostlyFilledCancelEvent := futuresHistoryElement("e2b3c4d5-0001-4000-8000-000000000013", closed, "OrderCancelled",
		`{"order":`+futuresHistoryOrderJSON(ordersFillsOrderID, "gct-final-1", "Buy", "Limit", "0.5", "1.5", placed, lastFill)+`,"reason":"cancelled_by_user"}`)
	cancelAtLastFillEvent := futuresHistoryElement("e2b3c4d5-0001-4000-8000-000000000014", lastFill, "OrderCancelled", `{"order":`+partlyFilled+`,"reason":"cancelled_by_user"}`)
	sellCancelEvent := futuresHistoryElement("e2b3c4d5-0001-4000-8000-000000000015", closed, "OrderCancelled",
		`{"order":`+futuresHistoryOrderJSON(ordersFillsOrderID, "", "Sell", "Limit", "1.5", "0.5", time.UnixMilli(0), lastFill)+`,"reason":"cancelled_by_user"}`)
	undecodedSideCancelEvent := futuresHistoryElement("e2b3c4d5-0001-4000-8000-000000000016", closed, "OrderCancelled",
		`{"order":`+strings.Replace(partlyFilled, `"direction":"Buy"`, `"direction":"Sideways"`, 1)+`,"reason":"cancelled_by_user"}`)
	reduceOnlyMarket := func(quantity, filled string) string {
		return strings.NewReplacer(`"limitPrice":"81450",`, "", `"reduceOnly":false`, `"reduceOnly":true`).
			Replace(futuresHistoryOrderJSON(ordersFillsOrderID, "gct-final-1", "Sell", "Market", quantity, filled, lastFill, lastFill))
	}
	reduceOnlyMarketFillEvent := futuresHistoryElement("e2b3c4d5-0001-4000-8000-000000000017", lastFill, "OrderUpdated",
		`{"oldOrder":`+reduceOnlyMarket("2", "0")+`,"newOrder":`+reduceOnlyMarket("0", "2")+`,"reason":"full_fill","reducedQuantity":"0"}`)
	// Continuation tokens are base64, whose order is not that of what they encode, so a later page's can sort first
	const earlierToken, laterToken = "MTc5MTUwNDEzOTAwMC82MTcyNzE4NzcxNDg=", "MTc5MTUwNDE0MDAwMC82MTcyNzE4NzcxNDk="
	detail := func(exchangeName string, status order.Status, executed float64, date, lastUpdated time.Time) *order.Detail {
		return &order.Detail{
			Exchange:        exchangeName,
			AssetType:       asset.Futures,
			OrderID:         ordersFillsOrderID,
			ClientOrderID:   "gct-final-1",
			Pair:            futuresTestPair,
			Side:            order.Buy,
			Type:            order.Limit,
			Status:          status,
			Price:           81450,
			Amount:          2,
			ExecutedAmount:  executed,
			RemainingAmount: 2 - executed,
			Date:            date,
			LastUpdated:     lastUpdated,
		}
	}
	// The order's final event cannot come before its last fill, a second before which the search starts
	query := "count=1000&since=1791535266335&sort=asc&tradeable=PF_XBTUSD"
	page := func(n int) string { return "continuation_token=page" + strconv.Itoa(n) + "&" + query }
	unclosedPages := make([][]string, futuresOrderSearchPages+1)
	closedOnLastPages := make([][]string, futuresOrderSearchPages+1)
	unclosedQueries := []string{query}
	for i := range unclosedPages {
		unclosedPages[i], closedOnLastPages[i] = []string{openEvent}, []string{openEvent}
		if i > 0 && i < futuresOrderSearchPages {
			unclosedQueries = append(unclosedQueries, page(i+1))
		}
	}
	closedOnLastPages[futuresOrderSearchPages-1] = []string{cancelEvent}
	for _, tc := range []struct {
		name    string
		listing *historyListing
		exp     func(exchangeName string) *order.Detail
		errs    []error
		queries []string
	}{
		{
			name:    "cancelled after other events",
			listing: newHistoryListing([]string{openEvent, notFoundEvent, otherCancelEvent, cancelEvent}),
			exp: func(exchangeName string) *order.Detail {
				return detail(exchangeName, order.PartiallyFilledCancelled, 0.5, placed, closed)
			},
			queries: []string{query},
		},
		{
			name:    "cancelled on a later page",
			listing: newHistoryListing([]string{openEvent}, []string{cancelEvent}),
			exp: func(exchangeName string) *order.Detail {
				return detail(exchangeName, order.PartiallyFilledCancelled, 0.5, placed, closed)
			},
			queries: []string{query, page(2)},
		},
		{
			name:    "filled",
			listing: newHistoryListing([]string{openEvent, fullFillEvent}),
			exp: func(exchangeName string) *order.Detail {
				return detail(exchangeName, order.Filled, 2, placed, closed)
			},
			queries: []string{query},
		},
		{
			name:    "rejected",
			listing: newHistoryListing([]string{rejectedEvent}),
			exp: func(exchangeName string) *order.Detail {
				d := detail(exchangeName, order.Rejected, 0, lastFill, lastFill)
				d.TimeInForce = order.PostOnly
				return d
			},
			queries: []string{query},
		},
		{
			name:    "not closed by the events listed",
			listing: newHistoryListing([]string{openEvent, otherCancelEvent}),
			queries: []string{query},
		},
		{
			name:    "not closed within the pages searched",
			listing: newHistoryListing(unclosedPages...),
			queries: unclosedQueries,
		},
		{
			name:    "not closed by a page repeating its continuation token",
			listing: &historyListing{pages: map[string]string{"": futuresHistoryPage("page2", openEvent), "page2": futuresHistoryPage("page2", openEvent)}},
			queries: []string{query, page(2)},
		},
		{
			name:    "cancelled after another order's event that cannot be converted",
			listing: newHistoryListing([]string{otherUndecodedEvent, cancelEvent}),
			exp: func(exchangeName string) *order.Detail {
				return detail(exchangeName, order.PartiallyFilledCancelled, 0.5, placed, closed)
			},
			queries: []string{query},
		},
		{
			name:    "closed by an event that cannot be converted",
			listing: newHistoryListing([]string{openEvent, undecodedCancelEvent}),
			errs:    []error{errUnknownOrderType},
			queries: []string{query},
		},
		{
			name:    "filled in full at its last fill",
			listing: newHistoryListing([]string{fullFillAtLastFillEvent}),
			exp: func(exchangeName string) *order.Detail {
				return detail(exchangeName, order.Filled, 2, placed, lastFill)
			},
			queries: []string{query},
		},
		{
			name:    "cancelled on a page repeating its continuation token",
			listing: &historyListing{pages: map[string]string{"": futuresHistoryPage("page2", openEvent), "page2": futuresHistoryPage("page2", cancelEvent)}},
			exp: func(exchangeName string) *order.Detail {
				return detail(exchangeName, order.PartiallyFilledCancelled, 0.5, placed, closed)
			},
			queries: []string{query, page(2)},
		},
		{
			name:    "cancelled before another order's event",
			listing: newHistoryListing([]string{openEvent, cancelEvent, otherLaterCancelEvent}),
			exp: func(exchangeName string) *order.Detail {
				return detail(exchangeName, order.PartiallyFilledCancelled, 0.5, placed, closed)
			},
			queries: []string{query},
		},
		{
			name:    "cancelled by the first event of a page, before another order's",
			listing: newHistoryListing([]string{cancelEvent, otherLaterCancelEvent}),
			exp: func(exchangeName string) *order.Detail {
				return detail(exchangeName, order.PartiallyFilledCancelled, 0.5, placed, closed)
			},
			queries: []string{query},
		},
		{
			name:    "cancelled on a page after one holding only another order's event",
			listing: newHistoryListing([]string{otherCancelEvent}, []string{cancelEvent}),
			exp: func(exchangeName string) *order.Detail {
				return detail(exchangeName, order.PartiallyFilledCancelled, 0.5, placed, closed)
			},
			queries: []string{query, page(2)},
		},
		{
			name:    "cancelled on a page continued by another",
			listing: newHistoryListing([]string{openEvent, cancelEvent}, []string{otherLaterCancelEvent}),
			exp: func(exchangeName string) *order.Detail {
				return detail(exchangeName, order.PartiallyFilledCancelled, 0.5, placed, closed)
			},
			queries: []string{query},
		},
		{
			name:    "cancelled on the last page searched, which is continued by another",
			listing: newHistoryListing(closedOnLastPages...),
			exp: func(exchangeName string) *order.Detail {
				return detail(exchangeName, order.PartiallyFilledCancelled, 0.5, placed, closed)
			},
			queries: unclosedQueries,
		},
		{
			name:    "placed within the second before its last fill, then cancelled",
			listing: newHistoryListing([]string{quickPlacedEvent, quickFillEvent, quickCancelEvent}),
			exp: func(exchangeName string) *order.Detail {
				return detail(exchangeName, order.PartiallyFilledCancelled, 0.5, quickPlaced, closed)
			},
			queries: []string{query},
		},
		{
			name:    "an immediate or cancel order whose remainder was rejected after its fill",
			listing: newHistoryListing([]string{immediateRejectedEvent}),
			exp: func(exchangeName string) *order.Detail {
				d := detail(exchangeName, order.PartiallyFilledCancelled, 0.5, quickPlaced, lastFill)
				d.TimeInForce = order.ImmediateOrCancel
				return d
			},
			queries: []string{query},
		},
		{
			name:    "cancelled before it filled",
			listing: newHistoryListing([]string{unfilledCancelEvent}),
			exp: func(exchangeName string) *order.Detail {
				return detail(exchangeName, order.Cancelled, 0, placed, closed)
			},
			queries: []string{query},
		},
		{
			name:    "closed by an event that cannot be converted, on a later page",
			listing: newHistoryListing([]string{openEvent}, []string{undecodedCancelEvent}),
			errs:    []error{errUnknownOrderType},
			queries: []string{query, page(2)},
		},
		{
			name:    "a later page that cannot be read",
			listing: &historyListing{pages: map[string]string{"": futuresHistoryPage("page2", openEvent)}},
			errs:    []error{request.ErrAuthRequestFailed, errAPIResponse},
			queries: []string{query, page(2)},
		},
		{
			name:    "no events",
			listing: newHistoryListing([]string{}),
			queries: []string{query},
		},
		{
			name:    "a first page that cannot be read",
			listing: &historyListing{pages: map[string]string{}},
			errs:    []error{request.ErrAuthRequestFailed, errAPIResponse},
			queries: []string{query},
		},
		{
			name:    "cancelled on a page after one ending with an event naming no order",
			listing: newHistoryListing([]string{openEvent, notFoundEvent}, []string{cancelEvent}),
			exp: func(exchangeName string) *order.Detail {
				return detail(exchangeName, order.PartiallyFilledCancelled, 0.5, placed, closed)
			},
			queries: []string{query, page(2)},
		},
		{
			name:    "cancelled on a page after an empty page",
			listing: newHistoryListing([]string{openEvent}, []string{}, []string{cancelEvent}),
			exp: func(exchangeName string) *order.Detail {
				return detail(exchangeName, order.PartiallyFilledCancelled, 0.5, placed, closed)
			},
			queries: []string{query, page(2), page(3)},
		},
		{
			name:    "cancelled after an edit was rejected",
			listing: newHistoryListing([]string{openEvent, editRejectedEvent, cancelEvent}),
			exp: func(exchangeName string) *order.Detail {
				return detail(exchangeName, order.PartiallyFilledCancelled, 0.5, placed, closed)
			},
			queries: []string{query},
		},
		{
			name:    "rejected by an event that cannot be converted",
			listing: newHistoryListing([]string{undecodedRejectedEvent}),
			errs:    []error{errUnknownOrderType},
			queries: []string{query},
		},
		{
			name:    "cancelled after most of it filled",
			listing: newHistoryListing([]string{openEvent, mostlyFilledCancelEvent}),
			exp: func(exchangeName string) *order.Detail {
				return detail(exchangeName, order.PartiallyFilledCancelled, 1.5, placed, closed)
			},
			queries: []string{query},
		},
		{
			name:    "cancelled in the millisecond of its last fill",
			listing: newHistoryListing([]string{openEvent, cancelAtLastFillEvent}),
			exp: func(exchangeName string) *order.Detail {
				return detail(exchangeName, order.PartiallyFilledCancelled, 0.5, placed, lastFill)
			},
			queries: []string{query},
		},
		{
			name:    "a sell order cancelled, its event carrying no client order ID or placement time",
			listing: newHistoryListing([]string{sellCancelEvent}),
			exp: func(exchangeName string) *order.Detail {
				d := detail(exchangeName, order.PartiallyFilledCancelled, 0.5, time.Time{}, closed)
				d.ClientOrderID, d.Side = "", order.Sell
				return d
			},
			queries: []string{query},
		},
		{
			name:    "closed by an event whose direction cannot be converted",
			listing: newHistoryListing([]string{openEvent, undecodedSideCancelEvent}),
			errs:    []error{order.ErrSideIsInvalid},
			queries: []string{query},
		},
		{
			name:    "cancelled on a page continued by a token a query escapes",
			listing: &historyListing{pages: map[string]string{"": futuresHistoryPage("cGFn+ZTI/w==", openEvent), "cGFn+ZTI/w==": futuresHistoryPage("", cancelEvent)}},
			exp: func(exchangeName string) *order.Detail {
				return detail(exchangeName, order.PartiallyFilledCancelled, 0.5, placed, closed)
			},
			queries: []string{query, "continuation_token=cGFn%2BZTI%2Fw%3D%3D&" + query},
		},
		{
			name: "cancelled on a page reached by a continuation token sorting before the previous one",
			listing: &historyListing{pages: map[string]string{
				"":           futuresHistoryPage(earlierToken, openEvent),
				earlierToken: futuresHistoryPage(laterToken, otherCancelEvent),
				laterToken:   futuresHistoryPage("", cancelEvent),
			}},
			exp: func(exchangeName string) *order.Detail {
				return detail(exchangeName, order.PartiallyFilledCancelled, 0.5, placed, closed)
			},
			queries: []string{query, "continuation_token=" + url.QueryEscape(earlierToken) + "&" + query, "continuation_token=" + url.QueryEscape(laterToken) + "&" + query},
		},
		{
			name:    "a reduce-only market order filled in full",
			listing: newHistoryListing([]string{reduceOnlyMarketFillEvent}),
			exp: func(exchangeName string) *order.Detail {
				d := detail(exchangeName, order.Filled, 2, lastFill, lastFill)
				d.Side, d.Type, d.ReduceOnly, d.Price = order.Sell, order.Market, true, 0
				return d
			},
			queries: []string{query},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newFuturesHistoryExchange(t, tc.listing, newHistoryListing([]string{}))
			got, err := ex.futuresOrderFinalState(boundedContext(t), ordersFillsOrderID, futuresTestPair, lastFill)
			assert.Equal(t, tc.queries, tc.listing.queries(), "futuresOrderFinalState should search the order's market from a second before its last fill, page by page")
			if len(tc.errs) == 0 {
				require.NoError(t, err, "futuresOrderFinalState must not error")
			}
			for _, want := range tc.errs {
				require.ErrorIs(t, err, want, "futuresOrderFinalState must return the expected error")
			}
			if tc.exp == nil {
				assert.Nil(t, got, "futuresOrderFinalState should return no order when none of the events searched closes it")
			} else {
				assert.Equal(t, tc.exp(ex.Name), got, "futuresOrderFinalState should return the order as the event closing it left it")
			}
		})
	}

	t.Run("order events that cannot be read", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/api/history/v3/orders", r.URL.Path, "futuresOrderFinalState should read order events")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"status":"unauthorized","reason":"You are not authorized to access this endpoint."}`))
		})
		got, err := ex.futuresOrderFinalState(boundedContext(t), ordersFillsOrderID, futuresTestPair, lastFill)
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "futuresOrderFinalState should return Get order events' error")
		assert.ErrorIs(t, err, errAPIResponse, "futuresOrderFinalState should return the error Kraken replied with")
		assert.Nil(t, got, "futuresOrderFinalState should return no order when the order events cannot be read")
	})

	t.Run("a cancelled context", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesHistoryExchange(t, newHistoryListing([]string{cancelEvent}), newHistoryListing([]string{}))
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		got, err := ex.futuresOrderFinalState(ctx, ordersFillsOrderID, futuresTestPair, lastFill)
		assert.ErrorIs(t, err, context.Canceled, "futuresOrderFinalState should return the context's error")
		assert.Nil(t, got, "futuresOrderFinalState should return no order when its context is cancelled")
	})

	for _, tc := range []struct {
		name  string
		pair  currency.Pair
		pages int
	}{
		{"an order on an inverse contract", piXBTUSDPair, 1},
		{"an order on an inverse contract, across pages", piXBTUSDPair, 2},
		{"an order on another underlying's contract, across pages", currency.NewPairWithDelimiter("PF", "ETHUSD", currency.UnderscoreDelimiter), 2},
		{"an order on a contract no longer listed", futuresUnlistedPair, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pages := make([][]string, tc.pages)
			marketQuery := "count=1000&since=1791535266335&sort=asc&tradeable=" + tc.pair.String()
			queries := []string{marketQuery}
			for i := range pages {
				pages[i] = []string{}
				if i > 0 {
					queries = append(queries, "continuation_token=page"+strconv.Itoa(i+1)+"&"+marketQuery)
				}
			}
			listing := newHistoryListing(pages...)
			ex := newFuturesHistoryExchange(t, listing, newHistoryListing([]string{}))
			got, err := ex.futuresOrderFinalState(boundedContext(t), ordersFillsOrderID, tc.pair, lastFill)
			require.NoError(t, err, "futuresOrderFinalState must not error")
			assert.Nil(t, got, "futuresOrderFinalState should return no order when no event closes it")
			assert.Equal(t, queries, listing.queries(), "futuresOrderFinalState should search the order's own market on every page")
		})
	}
}

func TestFuturesOpenOrderDetail(t *testing.T) { //nolint:tparallel // the cases share e's pair matcher in order
	t.Parallel()
	received, updated := time.Date(2026, 10, 9, 8, 24, 59, 122000000, time.UTC), time.Date(2026, 10, 9, 8, 26, 15, 4000000, time.UTC)
	// The cases share e's pair matcher in order, so each also checks that a conversion keeps nothing from the last
	for _, tc := range []struct {
		name  string
		order *FuturesOpenOrder
		exp   *order.Detail
	}{
		{
			name: "untouched take profit order",
			order: &FuturesOpenOrder{
				OrderID:        "cd1adc0e-2cbe-4c9c-9b0c-7526b5c7c567",
				Symbol:         "pf_xbtusd",
				Side:           "sell",
				OrderType:      "take_profit",
				Status:         "untouched",
				StopPrice:      86000,
				UnfilledSize:   0.001,
				TriggerSignal:  "last",
				ReceivedTime:   received,
				LastUpdateTime: received,
			},
			exp: &order.Detail{
				Exchange:        e.Name,
				AssetType:       asset.Futures,
				OrderID:         "cd1adc0e-2cbe-4c9c-9b0c-7526b5c7c567",
				Pair:            futuresTestPair,
				Side:            order.Sell,
				Type:            order.TakeProfit,
				Status:          order.Open,
				TriggerPrice:    86000,
				Amount:          0.001,
				RemainingAmount: 0.001,
				Date:            received,
				LastUpdated:     received,
			},
		},
		{
			name: "untouched take profit limit order",
			order: &FuturesOpenOrder{
				OrderID:        "4fd39d86-4af5-4b7a-9bc5-7495be737079",
				Symbol:         "PF_XBTUSD",
				Side:           "sell",
				OrderType:      "take_profit",
				Status:         "untouched",
				LimitPrice:     85900,
				StopPrice:      86000,
				UnfilledSize:   0.001,
				TriggerSignal:  "index",
				ReceivedTime:   received,
				LastUpdateTime: received,
			},
			exp: &order.Detail{
				Exchange:        e.Name,
				AssetType:       asset.Futures,
				OrderID:         "4fd39d86-4af5-4b7a-9bc5-7495be737079",
				Pair:            futuresTestPair,
				Side:            order.Sell,
				Type:            order.TakeProfit | order.Limit,
				Status:          order.Open,
				Price:           85900,
				TriggerPrice:    86000,
				Amount:          0.001,
				RemainingAmount: 0.001,
				Date:            received,
				LastUpdated:     received,
			},
		},
		{
			name: "partly filled stop order",
			order: &FuturesOpenOrder{
				OrderID:        "f8a9b0c1-d2e3-4f4a-9b5c-6d7e8f9a0b1c",
				ClientOrderID:  "gct-stop-3",
				Symbol:         "PF_XBTUSD",
				Side:           "sell",
				OrderType:      "stp",
				Status:         "partiallyFilled",
				LimitPrice:     79000,
				StopPrice:      79100,
				FilledSize:     0.0002,
				UnfilledSize:   0.0003,
				ReduceOnly:     true,
				TriggerSignal:  "mark",
				ReceivedTime:   received,
				LastUpdateTime: updated,
			},
			exp: &order.Detail{
				Exchange:        e.Name,
				AssetType:       asset.Futures,
				OrderID:         "f8a9b0c1-d2e3-4f4a-9b5c-6d7e8f9a0b1c",
				ClientOrderID:   "gct-stop-3",
				Pair:            futuresTestPair,
				Side:            order.Sell,
				Type:            order.StopLimit,
				Status:          order.PartiallyFilled,
				ReduceOnly:      true,
				Price:           79000,
				TriggerPrice:    79100,
				Amount:          0.0005,
				ExecutedAmount:  0.0002,
				RemainingAmount: 0.0003,
				Date:            received,
				LastUpdated:     updated,
			},
		},
		{
			name: "limit order with 0.1 filled and 0.2 unfilled",
			order: &FuturesOpenOrder{
				OrderID:        "e7f8a9b0-c1d2-4e3f-8a4b-5c6d7e8f9a0b",
				Symbol:         "PF_XBTUSD",
				Side:           "buy",
				OrderType:      "lmt",
				Status:         "partiallyFilled",
				LimitPrice:     81450,
				FilledSize:     0.1,
				UnfilledSize:   0.2,
				ReceivedTime:   received,
				LastUpdateTime: updated,
			},
			exp: &order.Detail{
				Exchange:        e.Name,
				AssetType:       asset.Futures,
				OrderID:         "e7f8a9b0-c1d2-4e3f-8a4b-5c6d7e8f9a0b",
				Pair:            futuresTestPair,
				Side:            order.Buy,
				Type:            order.Limit,
				Status:          order.PartiallyFilled,
				Price:           81450,
				Amount:          0.3,
				ExecutedAmount:  0.1,
				RemainingAmount: 0.2,
				Date:            received,
				LastUpdated:     updated,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := e.futuresOpenOrderDetail(tc.order)
			require.NoErrorf(t, err, "futuresOpenOrderDetail must not error for a %s", tc.name)
			assert.Equalf(t, tc.exp, got, "futuresOpenOrderDetail should convert a %s", tc.name)
		})
	}
	// The cases share e's pair matcher in order
	for _, tc := range []struct {
		name, orderType string
		limit, stop     float64
		tif             order.TimeInForce
	}{
		{name: "limit", orderType: "lmt", limit: 81450},
		{name: "post-only limit", orderType: "post", limit: 81450, tif: order.PostOnly},
		{name: "stop", orderType: "stp", stop: 79100},
		{name: "stop limit", orderType: "stp", limit: 79000, stop: 79100},
		{name: "take profit", orderType: "take_profit", stop: 86000},
		{name: "take profit limit", orderType: "take_profit", limit: 85900, stop: 86000},
		{name: "trailing stop", orderType: "trailing_stop", stop: 79100},
	} {
		t.Run(tc.name+" order with 0.1 filled and 0.2 unfilled", func(t *testing.T) {
			o := FuturesOpenOrder{
				OrderID:      "e7f8a9b0-c1d2-4e3f-8a4b-5c6d7e8f9a0b",
				Symbol:       "PF_XBTUSD",
				Side:         "sell",
				OrderType:    tc.orderType,
				LimitPrice:   tc.limit,
				StopPrice:    tc.stop,
				FilledSize:   0.1,
				UnfilledSize: 0.2,
			}
			got, err := e.futuresOpenOrderDetail(&o)
			require.NoErrorf(t, err, "futuresOpenOrderDetail must not error for the %s order", tc.name)
			assert.Equalf(t, 0.3, got.Amount, "futuresOpenOrderDetail should sum the %s order's filled and unfilled sizes exactly", tc.name)
			assert.Equalf(t, tc.tif, got.TimeInForce, "futuresOpenOrderDetail should give the %s order's time in force", tc.name)
		})
	}
	valid := FuturesOpenOrder{OrderID: "e7f8a9b0-c1d2-4e3f-8a4b-5c6d7e8f9a0b", Symbol: "PF_XBTUSD", Side: "buy", OrderType: "lmt", LimitPrice: 81450, UnfilledSize: 0.0004}
	// The cases share e's pair matcher in order, so each also checks that a conversion keeps nothing from the last
	for _, tc := range []struct {
		name   string
		modify func(*FuturesOpenOrder)
		err    error
	}{
		{"an order without a side", func(o *FuturesOpenOrder) { o.Side = "" }, order.ErrSideIsInvalid},
		{"an unknown order type", func(o *FuturesOpenOrder) { o.OrderType = "moon" }, errUnknownOrderType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := valid
			tc.modify(&o)
			_, err := e.futuresOpenOrderDetail(&o)
			assert.ErrorIsf(t, err, tc.err, "futuresOpenOrderDetail should reject %s", tc.name)
		})
	}
	t.Run("an order on a contract no longer listed", func(t *testing.T) {
		o := valid
		o.Symbol = "PF_ZORAUSD"
		got, err := e.futuresOpenOrderDetail(&o)
		require.NoError(t, err, "futuresOpenOrderDetail must not error for an order on a contract no longer listed")
		assert.Equal(t, futuresUnlistedPair, got.Pair, "futuresOpenOrderDetail should name a contract no longer listed by its symbol")
	})
}

func TestFuturesOrderStatusDetail(t *testing.T) { //nolint:tparallel // the cases share e's pair matcher in order
	t.Parallel()
	placed, updated := time.Date(2026, 10, 9, 8, 24, 59, 120000000, time.UTC), time.Date(2026, 10, 9, 8, 26, 14, 982000000, time.UTC)
	cached := FuturesCachedOrder{
		Type:           "ORDER",
		OrderID:        "e7f8a9b0-c1d2-4e3f-8a4b-5c6d7e8f9a0b",
		ClientOrderID:  "gct-batch-1",
		Symbol:         "PF_XBTUSD",
		Side:           "buy",
		Quantity:       0.0007,
		LimitPrice:     81450,
		ReduceOnly:     true,
		PlacedTime:     placed,
		LastUpdateTime: updated,
	}
	trigger := &FuturesPriceTriggerOptions{TriggerPrice: 81500, TriggerSide: "TRIGGER_ABOVE", TriggerSignal: "MARK_PRICE"}
	// The cases share e's pair matcher in order, so each also checks that a conversion keeps nothing from the last
	for _, tc := range []struct {
		status       string
		quantity     float64
		filled       float64
		reduceOnly   bool
		trigger      *FuturesPriceTriggerOptions
		exp          order.Status
		remaining    float64
		triggerPrice float64
	}{
		{"ENTERED_BOOK", 0.0007, 0, true, nil, order.Open, 0.0007, 0},
		{"ENTERED_BOOK", 0.0007, 0.0003, true, nil, order.PartiallyFilled, 0.0004, 0},
		{"TRIGGER_PLACED", 0.0007, 0, true, trigger, order.Open, 0.0007, 81500},
		{"FULLY_EXECUTED", 0.0007, 0.0007, true, nil, order.Filled, 0, 0},
		{"REJECTED", 0.0007, 0, true, nil, order.Rejected, 0.0007, 0},
		{"REJECTED", 0.0007, 0.0003, true, nil, order.PartiallyFilledCancelled, 0.0004, 0},
		{"REJECTED", 0.0992, 0.0001, false, nil, order.PartiallyFilledCancelled, 0.0991, 0},
		{"REJECTED", 0.0177, 0.0172, false, nil, order.PartiallyFilledCancelled, 0.0005, 0},
		{"REJECTED", 5, 3, false, nil, order.PartiallyFilledCancelled, 2, 0},
		{"REJECTED", 2, 0.0001, false, nil, order.PartiallyFilledCancelled, 1.9999, 0},
		{"REJECTED", 0.1, 0.0999, false, nil, order.PartiallyFilledCancelled, 0.0001, 0},
		{"REJECTED", 2, 1, false, nil, order.PartiallyFilledCancelled, 1, 0},
		{"REJECTED", 0.3, 0.1, false, nil, order.PartiallyFilledCancelled, 0.2, 0},
		{"TRIGGER_ACTIVATION_FAILURE", 0.0007, 0, true, trigger, order.Rejected, 0.0007, 81500},
		{"TRIGGER_ACTIVATION_FAILURE", 0.0007, 0.0003, true, trigger, order.PartiallyFilledCancelled, 0.0004, 81500},
		{"TRIGGER_ACTIVATION_FAILURE", 0.0992, 0.0001, false, trigger, order.PartiallyFilledCancelled, 0.0991, 81500},
		{"TRIGGER_ACTIVATION_FAILURE", 0.0177, 0.0172, false, trigger, order.PartiallyFilledCancelled, 0.0005, 81500},
		{"TRIGGER_ACTIVATION_FAILURE", 5, 3, false, trigger, order.PartiallyFilledCancelled, 2, 81500},
		{"CANCELLED", 0.0007, 0, true, nil, order.Cancelled, 0.0007, 0},
		{"CANCELLED", 0.0007, 0.0003, true, nil, order.PartiallyFilledCancelled, 0.0004, 0},
	} {
		t.Run(tc.status+" with "+strconv.FormatFloat(tc.filled, 'g', -1, 64)+" of "+strconv.FormatFloat(tc.quantity, 'g', -1, 64)+" filled", func(t *testing.T) {
			o := cached
			o.Quantity, o.FilledQuantity, o.ReduceOnly, o.PriceTriggerOptions = tc.quantity, tc.filled, tc.reduceOnly, tc.trigger
			got, err := e.futuresOrderStatusDetail(&FuturesOrderStatusDetails{Order: o, Status: tc.status})
			require.NoErrorf(t, err, "futuresOrderStatusDetail must not error for %s with %v of %v filled", tc.status, tc.filled, tc.quantity)
			exp := &order.Detail{
				Exchange:        e.Name,
				AssetType:       asset.Futures,
				OrderID:         "e7f8a9b0-c1d2-4e3f-8a4b-5c6d7e8f9a0b",
				ClientOrderID:   "gct-batch-1",
				Pair:            futuresTestPair,
				Side:            order.Buy,
				Status:          tc.exp,
				ReduceOnly:      tc.reduceOnly,
				Price:           81450,
				TriggerPrice:    tc.triggerPrice,
				Amount:          tc.quantity,
				ExecutedAmount:  tc.filled,
				RemainingAmount: tc.remaining,
				Date:            placed,
				LastUpdated:     updated,
			}
			assert.Equalf(t, exp, got, "futuresOrderStatusDetail should convert %s with %v of %v filled", tc.status, tc.filled, tc.quantity)
		})
	}
	// The cases share e's pair matcher in order, so each also checks that a conversion keeps nothing from the last
	for _, tc := range []struct {
		name   string
		modify func(*FuturesOrderStatusDetails)
		err    error
	}{
		{"an order without a side", func(s *FuturesOrderStatusDetails) { s.Order.Side = "" }, order.ErrSideIsInvalid},
		{"an unknown status", func(s *FuturesOrderStatusDetails) { s.Status = "PENDING" }, errUnknownOrderStatus},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := FuturesOrderStatusDetails{Order: cached, Status: "ENTERED_BOOK"}
			tc.modify(&s)
			_, err := e.futuresOrderStatusDetail(&s)
			assert.ErrorIsf(t, err, tc.err, "futuresOrderStatusDetail should reject %s", tc.name)
		})
	}
	for _, tc := range []struct {
		name, symbol string
		exp          currency.Pair
	}{
		{"an order on a contract no longer listed", "PF_ZORAUSD", futuresUnlistedPair},
		{"an order on an available contract in lower case", "pf_xbtusd", futuresTestPair},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := cached
			o.Symbol = tc.symbol
			got, err := e.futuresOrderStatusDetail(&FuturesOrderStatusDetails{Order: o, Status: "ENTERED_BOOK"})
			require.NoError(t, err, "futuresOrderStatusDetail must not error")
			assert.Equal(t, tc.exp, got.Pair, "futuresOrderStatusDetail should name an available contract by its stored pair and any other by its symbol")
		})
	}
	for _, tc := range remainingAmountCases {
		t.Run(tc.name, func(t *testing.T) {
			o := cached
			o.Quantity, o.FilledQuantity = tc.quantity, tc.filled
			got, err := e.futuresOrderStatusDetail(&FuturesOrderStatusDetails{Order: o, Status: "ENTERED_BOOK"})
			require.NoErrorf(t, err, "futuresOrderStatusDetail must not error for %s", tc.name)
			assert.Equalf(t, tc.expected, got.RemainingAmount, "futuresOrderStatusDetail should report exactly what remains with %s", tc.name)
		})
	}
}

func TestFuturesOrderPair(t *testing.T) {
	t.Parallel()
	ex := newHTTPTestExchange(t, func(http.ResponseWriter, *http.Request) {
		assert.Fail(t, "naming a contract should request nothing")
	})
	datedPair := currency.NewPairWithDelimiter("FF", "ETHUSD_260925", currency.UnderscoreDelimiter)
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, currency.Pairs{futuresTestPair, datedPair}, false), "StorePairs must not error")
	for _, tc := range []struct {
		name, symbol string
		exp          currency.Pair
		err          error
	}{
		{name: "an available contract", symbol: "PF_XBTUSD", exp: futuresTestPair},
		{name: "an available contract in lower case", symbol: "pf_xbtusd", exp: futuresTestPair},
		{name: "an available dated contract in lower case", symbol: "ff_ethusd_260925", exp: datedPair},
		{name: "a perpetual missing from the available pairs", symbol: "PF_ZORAUSD", exp: futuresUnlistedPair},
		{name: "a missing perpetual in lower case", symbol: "pf_zorausd", exp: currency.NewPairWithDelimiter("pf", "zorausd", currency.UnderscoreDelimiter)},
		{name: "a missing inverse perpetual", symbol: "PI_XBTUSD", exp: piXBTUSDPair},
		{name: "an expired dated contract", symbol: "FF_XBTUSD_260925", exp: currency.NewPairWithDelimiter("FF", "XBTUSD_260925", currency.UnderscoreDelimiter)},
		{name: "a symbol too short to name a pair", symbol: "PF", err: currency.ErrCreatingPair},
		{name: "no symbol", err: currency.ErrSymbolStringEmpty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ex.futuresOrderPair(tc.symbol)
			require.ErrorIs(t, err, tc.err, "futuresOrderPair must return the expected error")
			assert.Equal(t, tc.exp, got, "futuresOrderPair should name the contract")
		})
	}
}

func TestFuturesOrderTypeFromString(t *testing.T) {
	t.Parallel()
	for s, exp := range map[string]struct {
		orderType order.Type
		tif       order.TimeInForce
	}{
		"lmt":                    {order.Limit, order.UnknownTIF},
		"Limit":                  {order.Limit, order.UnknownTIF},
		"post":                   {order.Limit, order.PostOnly},
		"Post":                   {order.Limit, order.PostOnly},
		"ioc":                    {order.Limit, order.ImmediateOrCancel},
		"IoC":                    {order.Limit, order.ImmediateOrCancel},
		"HedgeImmediateOrCancel": {order.Limit, order.ImmediateOrCancel},
		"fok":                    {order.Limit, order.FillOrKill},
		"FillOrKill":             {order.Limit, order.FillOrKill},
		"mkt":                    {order.Market, order.UnknownTIF},
		"Market":                 {order.Market, order.UnknownTIF},
		"stp":                    {order.Stop, order.UnknownTIF},
		"stop":                   {order.Stop, order.UnknownTIF},
		"Stop":                   {order.Stop, order.UnknownTIF},
		"take_profit":            {order.TakeProfit, order.UnknownTIF},
		"trailing_stop":          {order.TrailingStop, order.UnknownTIF},
		"liquidation":            {order.Liquidation, order.UnknownTIF},
		"PartialLiquidation":     {order.Liquidation, order.UnknownTIF},
		"CoveredLiquidation":     {order.Liquidation, order.UnknownTIF},
		"Assignment":             {order.UnknownType, order.UnknownTIF},
		"HedgeAssignment":        {order.UnknownType, order.UnknownTIF},
		"Unwind":                 {order.UnknownType, order.UnknownTIF},
		"Block":                  {order.UnknownType, order.UnknownTIF},
		"Rfq":                    {order.UnknownType, order.UnknownTIF},
		"Unknown":                {order.UnknownType, order.UnknownTIF},
	} {
		t.Run(s, func(t *testing.T) {
			t.Parallel()
			orderType, tif, err := futuresOrderTypeFromString(s)
			require.NoErrorf(t, err, "futuresOrderTypeFromString must not error for %s", s)
			assert.Equalf(t, exp.orderType, orderType, "futuresOrderTypeFromString should convert %s's order type", s)
			assert.Equalf(t, exp.tif, tif, "futuresOrderTypeFromString should convert %s's time in force", s)
		})
	}
	_, _, err := futuresOrderTypeFromString("moon")
	assert.ErrorIs(t, err, errUnknownOrderType, "futuresOrderTypeFromString should reject an unknown order type")
}

func TestSpotOrderPairs(t *testing.T) {
	t.Parallel()
	// TGBP/USD's codes, quote first, join to USDT/GBP's altname
	tgbpPair := currency.NewPairWithDelimiter("TGBP", "USD", "_")
	usdtPair := currency.NewPairWithDelimiter("USDT", "GBP", "_")
	storedPairs := currency.Pairs{wsTestPair, ordersETHUSDPair, tgbpPair}
	for _, tc := range []struct {
		name     string
		wanted   currency.Pairs
		altnames []string
		exp      []currency.Pair // the empty pair for a pair left unnamed
		requests int32
	}{
		{name: "available pairs", altnames: []string{"XBTUSD", "ETHUSD"}, exp: []currency.Pair{wsTestPair, ordersETHUSDPair}},
		{name: "a cancel only, a post only and a newly online pair", altnames: []string{"WAVESUSD", "RLUSDEUR", "LTCUSD", "XBTUSD", "WAVESUSD"}, exp: []currency.Pair{ordersCancelOnlyPair, ordersPostOnlyPair, currency.NewPairWithDelimiter("LTC", "USD", "_"), wsTestPair, ordersCancelOnlyPair}, requests: 1},
		{name: "a pair no longer listed", altnames: []string{"MATICUSD", "RLUSDEUR"}, exp: []currency.Pair{ordersUnlistedPair, ordersPostOnlyPair}, requests: 1},
		{name: "a pair no longer listed with the empty pair wanted", wanted: currency.Pairs{currency.EMPTYPAIR}, altnames: []string{"MATICUSD"}, exp: []currency.Pair{ordersUnlistedPair}, requests: 1},
		{name: "a pair no longer listed with the empty pair wanted after another", wanted: currency.Pairs{spotTestPair, currency.EMPTYPAIR}, altnames: []string{"MATICUSD"}, exp: []currency.Pair{currency.EMPTYPAIR}},
		{name: "a pair no longer listed, quoted in a code no listed pair is, wanted after the empty pair", wanted: currency.Pairs{currency.EMPTYPAIR, currency.NewPairWithDelimiter("MATIC", "POL", "_")}, altnames: []string{"MATICPOL"}, exp: []currency.Pair{currency.NewPairWithDelimiter("MATIC", "POL", "_")}, requests: 1},
		{name: "a missing pair with half a pair of its name wanted after another", wanted: currency.Pairs{spotTestPair, {Base: currency.NewCode("WAVESUSD")}}, altnames: []string{"WAVESUSD"}, exp: []currency.Pair{currency.EMPTYPAIR}},
		{name: "a pair no longer listed the wanted ones leave out", wanted: currency.Pairs{spotTestPair, ordersPostOnlyPair}, altnames: []string{"MATICUSD"}, exp: []currency.Pair{currency.EMPTYPAIR}},
		{name: "pairs no longer listed wanted after an available one, reversed and in lower case or quoted in a code no listed pair is", wanted: currency.Pairs{spotTestPair, currency.NewPairWithDelimiter("usd", "matic", "-"), currency.NewPairWithDelimiter("matic", "pol", "-")}, altnames: []string{"MATICUSD", "MATICPOL"}, exp: []currency.Pair{ordersUnlistedPair, currency.NewPairWithDelimiter("MATIC", "POL", "_")}, requests: 1},
		{name: "a missing pair the wanted ones leave out", wanted: currency.Pairs{spotTestPair, ordersPostOnlyPair}, altnames: []string{"WAVESUSD", "XBTUSD"}, exp: []currency.Pair{currency.EMPTYPAIR, wsTestPair}},
		{name: "a missing pair wanted in lower case between available ones", wanted: currency.Pairs{spotTestPair, currency.NewPairWithDelimiter("waves", "usd", "-"), ordersETHUSDPair}, altnames: []string{"RLUSDEUR", "WAVESUSD"}, exp: []currency.Pair{currency.EMPTYPAIR, ordersCancelOnlyPair}, requests: 1},
		{name: "a missing pair wanted reversed, in lower case", wanted: currency.Pairs{currency.NewPairWithDelimiter("usd", "waves", "-")}, altnames: []string{"WAVESUSD"}, exp: []currency.Pair{ordersCancelOnlyPair}, requests: 1},
		{name: "a missing pair of a long code wanted", wanted: currency.Pairs{currency.NewPairWithDelimiter("AUCTION", "USD", "_")}, altnames: []string{"AUCTIONUSD"}, exp: []currency.Pair{currency.NewPairWithDelimiter("AUCTION", "USD", "_")}, requests: 1},
		{name: "a missing pair whose name holds a wanted one's, either way round", wanted: currency.Pairs{currency.NewPairWithDelimiter("ION", "USD", "_"), currency.NewPairWithDelimiter("USD", "ION", "_")}, altnames: []string{"AUCTIONUSD"}, exp: []currency.Pair{currency.EMPTYPAIR}},
		{name: "a missing pair whose name starts with a wanted one's, either way round", wanted: currency.Pairs{currency.NewPairWithDelimiter("OBOL", "USD", "_"), currency.NewPairWithDelimiter("USD", "OBOL", "_")}, altnames: []string{"OBOLUSDT"}, exp: []currency.Pair{currency.EMPTYPAIR}},
		{name: "available pairs wanted, one of them in lower case with codes joining to a missing one's name quote first", wanted: currency.Pairs{spotTestPair, currency.NewPairWithDelimiter("tgbp", "usd", "-")}, altnames: []string{"USDTGBP", "TGBPUSD"}, exp: []currency.Pair{currency.EMPTYPAIR, tgbpPair}},
		{name: "an available pair wanted, whose codes join to a missing one's name quote first", wanted: currency.Pairs{tgbpPair}, altnames: []string{"USDTGBP", "TGBPUSD"}, exp: []currency.Pair{currency.EMPTYPAIR, tgbpPair}},
		{name: "an available pair wanted quote first, whose codes then join to a missing one's name", wanted: currency.Pairs{tgbpPair.Swap()}, altnames: []string{"USDTGBP", "TGBPUSD"}, exp: []currency.Pair{currency.EMPTYPAIR, tgbpPair}},
		{name: "a missing pair wanted after an available one whose codes join to its name", wanted: currency.Pairs{tgbpPair, usdtPair}, altnames: []string{"USDTGBP", "TGBPUSD"}, exp: []currency.Pair{usdtPair, tgbpPair}, requests: 1},
		{name: "a missing pair with an empty list wanted", wanted: currency.Pairs{}, altnames: []string{"WAVESUSD"}, exp: []currency.Pair{ordersCancelOnlyPair}, requests: 1},
		{name: "a missing pair with the empty pair wanted", wanted: currency.Pairs{currency.EMPTYPAIR}, altnames: []string{"WAVESUSD"}, exp: []currency.Pair{ordersCancelOnlyPair}, requests: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int32
			ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				assert.Equal(t, "/0/public/AssetPairs", r.URL.RequestURI(), "only the asset pairs should be requested, all of them")
				requests.Add(1)
				_, _ = w.Write([]byte(ordersUnavailableAssetPairs))
			})
			require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, storedPairs, false), "StorePairs must not error")
			pairOf := ex.spotOrderPairs(t.Context(), tc.wanted)
			for i, altname := range tc.altnames {
				got, err := pairOf(altname)
				if tc.exp[i].IsEmpty() {
					assert.ErrorIsf(t, err, currency.ErrPairNotFound, "spotOrderPairs should leave %s unnamed", altname)
				} else {
					assert.NoErrorf(t, err, "spotOrderPairs should not error for %s", altname)
				}
				assert.Equalf(t, tc.exp[i], got, "spotOrderPairs should name %s", altname)
			}
			assert.Equal(t, tc.requests, requests.Load(), "spotOrderPairs should request the asset pairs at most once, and only for a missing pair that is wanted")
			available, err := ex.GetAvailablePairs(asset.Spot)
			require.NoError(t, err, "GetAvailablePairs must not error")
			assert.Equal(t, storedPairs, available, "spotOrderPairs should leave the available pairs as they are")
		})
	}
	t.Run("pairs stored in another format", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			_, _ = w.Write([]byte(ordersUnavailableAssetPairs))
		})
		require.NoError(t, ex.CurrencyPairs.StoreFormat(asset.Spot, &currency.PairFormat{Delimiter: "-"}, true), "StoreFormat must not error")
		got, err := ex.spotOrderPairs(t.Context(), nil)("WAVESUSD")
		require.NoError(t, err, "spotOrderPairs must not error for a missing pair")
		assert.Equal(t, "waves-usd", got.String(), "spotOrderPairs should name a missing pair in the format pairs are stored in")
		got, err = ex.spotOrderPairs(t.Context(), nil)("MATICUSD")
		require.NoError(t, err, "spotOrderPairs must not error for a pair no longer listed")
		assert.Equal(t, "matic-usd", got.String(), "spotOrderPairs should name a pair no longer listed in the format pairs are stored in")
	})
	for name, wanted := range map[string]currency.Pairs{
		"pairs stored without a format and any pair wanted":         nil,
		"pairs stored without a format and the order's pair wanted": {ordersCancelOnlyPair},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := newHTTPTestExchange(t, func(http.ResponseWriter, *http.Request) {
				assert.Fail(t, "nothing should be requested")
			})
			ex.CurrencyPairs.Pairs[asset.Spot].ConfigFormat = nil
			_, err := ex.spotOrderPairs(t.Context(), wanted)("WAVESUSD")
			assert.ErrorIs(t, err, errReadingAssetPairs, "spotOrderPairs should return a missing format as a failed lookup")
			assert.ErrorIs(t, err, currency.ErrPairFormatIsNil, "spotOrderPairs should return the pair format's error")
		})
	}
	t.Run("a pair listed without a websocket name", func(t *testing.T) {
		t.Parallel()
		ex := newRouteTestExchange(t, map[string][]byte{"/0/public/AssetPairs": []byte(`{"error":[],"result":{"WAVESUSD":{"altname":"WAVESUSD","base":"WAVES","quote":"ZUSD","status":"cancel_only"},"XXBTZUSD":{"altname":"XBTUSD","wsname":"XBT/USD","base":"XXBT","quote":"ZUSD","status":"online"}}}`)})
		got, err := ex.spotOrderPairs(t.Context(), nil)("WAVESUSD")
		require.NoError(t, err, "spotOrderPairs must not error for a pair without a websocket name")
		assert.Equal(t, ordersCancelOnlyPair, got, "spotOrderPairs should name a pair without a websocket name by its altname")
	})
	t.Run("a name too short to be a pair's", func(t *testing.T) {
		t.Parallel()
		ex := newRouteTestExchange(t, map[string][]byte{"/0/public/AssetPairs": []byte(ordersUnavailableAssetPairs)})
		got, err := ex.spotOrderPairs(t.Context(), nil)("XU")
		assert.ErrorIs(t, err, currency.ErrCreatingPair, "spotOrderPairs should return the error of a name it cannot split")
		assert.Empty(t, got, "spotOrderPairs should return no pair with an error")
	})
	t.Run("order without a pair", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(http.ResponseWriter, *http.Request) {
			assert.Fail(t, "nothing should be requested")
		})
		_, err := ex.spotOrderPairs(t.Context(), nil)("")
		assert.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "spotOrderPairs should return an error other than a missing pair's without a lookup")
	})
	t.Run("request cancelled before a missing pair is met", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(http.ResponseWriter, *http.Request) {
			assert.Fail(t, "nothing should be requested")
		})
		ctx, cancel := context.WithCancel(t.Context())
		pairOf := ex.spotOrderPairs(ctx, nil)
		cancel()
		_, err := pairOf("WAVESUSD")
		assert.ErrorIs(t, err, errReadingAssetPairs, "spotOrderPairs should return a cancelled lookup as a failed one")
		assert.ErrorIs(t, err, context.Canceled, "spotOrderPairs should return the request's cancellation")
	})
	t.Run("asset pairs request refused", func(t *testing.T) {
		t.Parallel()
		var requests atomic.Int32
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
			requests.Add(1)
			_, _ = w.Write([]byte(`{"error":["EGeneral:Temporary lockout"]}`))
		})
		pairOf := ex.spotOrderPairs(t.Context(), nil)
		for _, altname := range []string{"WAVESUSD", "RLUSDEUR"} {
			_, err := pairOf(altname)
			assert.ErrorIsf(t, err, errReadingAssetPairs, "spotOrderPairs should tell a failed read of %s's pair apart from a pair no longer listed", altname)
			assert.ErrorIsf(t, err, errAPIResponse, "spotOrderPairs should return the asset pairs request's error for %s", altname)
		}
		assert.Equal(t, int32(1), requests.Load(), "spotOrderPairs should request the asset pairs once")
	})
}

func TestUnlistedSpotPair(t *testing.T) {
	t.Parallel()
	listed := map[string]currency.Pair{
		"ETHXBT":   currency.NewPair(currency.ETH, currency.XBT),
		"SOLETH":   currency.NewPair(currency.SOL, currency.ETH),
		"XBTAUSD":  currency.NewPair(currency.XBT, currency.NewCode("AUSD")),
		"XBTEUR":   currency.NewPair(currency.XBT, currency.EUR),
		"XBTPYUSD": currency.NewPair(currency.XBT, currency.PYUSD),
		"XBTUSD":   currency.NewPair(currency.XBT, currency.USD),
		"XBTUSDT":  currency.NewPair(currency.XBT, currency.USDT),
	}
	// Kraken listed all but the last two of these, each under the pair it is expected to be read as
	for _, tc := range []struct {
		altname string
		named   currency.Pair
		exp     string
	}{
		{altname: "EOSETH", exp: "EOS/ETH"},
		{altname: "MATICUSDT", exp: "MATIC/USDT"},
		{altname: "PDAUSD", exp: "PDA/USD"},
		{altname: "AI16ZEUR", exp: "AI16Z/EUR"},
		{altname: "LUNA2USD", exp: "LUNA2/USD"},
		{altname: "ETH2.SETH", exp: "ETH2.S/ETH"},
		{altname: "AAPLxUSD", exp: "AAPLX/USD"},
		{altname: "SUSD", exp: "S/USD"},
		{altname: "CCUSDT", exp: "CC/USDT"},
		{altname: "MONAUSD", named: currency.NewPair(currency.NewCode("MON"), currency.NewCode("AUSD")), exp: "MON/AUSD"},
		{altname: "MONAUSD", named: currency.NewPair(currency.NewCode("ausd"), currency.NewCode("mon")), exp: "MON/AUSD"},
		{altname: "MATICPOL", named: currency.NewPair(currency.NewCode("MATIC"), currency.NewCode("POL")), exp: "MATIC/POL"},
		{altname: "ABCXYZ", exp: "ABC/XYZ"},
		{altname: "USD", exp: "USD/"},
	} {
		t.Run(tc.altname+" named "+tc.named.String(), func(t *testing.T) {
			t.Parallel()
			// The listed pairs come in no set order, so a name that depended on it would differ between calls
			for range 20 {
				got, err := unlistedSpotPair(tc.altname, tc.named, listed)
				require.NoErrorf(t, err, "unlistedSpotPair must not error for %s", tc.altname)
				require.Equalf(t, tc.exp, got.Format(currency.PairFormat{Delimiter: "/", Uppercase: true}).String(), "unlistedSpotPair must name %s", tc.altname)
			}
		})
	}
	_, err := unlistedSpotPair("XU", currency.EMPTYPAIR, listed)
	assert.ErrorIs(t, err, currency.ErrCreatingPair, "unlistedSpotPair should return the error of a name too short to be a pair's")
}

func TestFuturesOpenOrderType(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		order     FuturesOpenOrder
		orderType order.Type
		tif       order.TimeInForce
	}{
		{name: "limit order", order: FuturesOpenOrder{OrderType: "lmt", LimitPrice: 80000}, orderType: order.Limit},
		{name: "post only order", order: FuturesOpenOrder{OrderType: "post", LimitPrice: 80000}, orderType: order.Limit, tif: order.PostOnly},
		{name: "stop order", order: FuturesOpenOrder{OrderType: "stop", StopPrice: 70000}, orderType: order.Stop},
		{name: "stop order with a limit price", order: FuturesOpenOrder{OrderType: "stop", LimitPrice: 69000, StopPrice: 70000}, orderType: order.StopLimit},
		{name: "take profit order", order: FuturesOpenOrder{OrderType: "take_profit", StopPrice: 90000}, orderType: order.TakeProfit},
		{name: "take profit order with a limit price", order: FuturesOpenOrder{OrderType: "take_profit", LimitPrice: 90100, StopPrice: 90000}, orderType: order.TakeProfit | order.Limit},
		{name: "trailing stop order", order: FuturesOpenOrder{OrderType: "trailing_stop", LimitPrice: 1}, orderType: order.TrailingStop},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			orderType, tif, err := futuresOpenOrderType(&tc.order)
			require.NoErrorf(t, err, "futuresOpenOrderType must not error for a listed %s", tc.name)
			assert.Equalf(t, tc.orderType, orderType, "futuresOpenOrderType should return a listed %s's order type", tc.name)
			assert.Equalf(t, tc.tif, tif, "futuresOpenOrderType should return a listed %s's time in force", tc.name)
		})
	}
	_, _, err := futuresOpenOrderType(&FuturesOpenOrder{OrderType: "moon", LimitPrice: 1})
	assert.ErrorIs(t, err, errUnknownOrderType, "futuresOpenOrderType should return the error of an order type it cannot read")
}

// ordersFuturesStopAndTakeProfitListing is a futures open order listing holding a stop order and a take profit order
// without limit prices, which Kraken places for stop and take profit market orders too
const ordersFuturesStopAndTakeProfitListing = `{"openOrders":[` +
	`{"cliOrdId":"gct-stop-3","filledSize":0,"lastUpdateTime":"2026-10-09T08:26:15.004Z","orderType":"stp","order_id":"f8a9b0c1-d2e3-4f4a-9b5c-6d7e8f9a0b1c",` +
	`"receivedTime":"2026-10-09T08:24:59.122Z","reduceOnly":false,"side":"sell","status":"untouched","stopPrice":79100,"symbol":"PF_XBTUSD","triggerSignal":"mark","unfilledSize":0.0005},` +
	`{"cliOrdId":"gct-take-profit-1","filledSize":0,"lastUpdateTime":"2026-10-09T08:26:15.004Z","orderType":"take_profit","order_id":"9ac37735-a838-4323-9dd2-5c672bd97b54",` +
	`"receivedTime":"2026-10-09T08:24:59.122Z","reduceOnly":false,"side":"buy","status":"untouched","stopPrice":78000,"symbol":"PF_XBTUSD","triggerSignal":"mark","unfilledSize":0.0005}` +
	`],"result":"success","serverTime":"2026-10-09T08:27:00.512Z"}`

// ordersStopAndTakeProfitListing returns a spot order listing under listing, such as open or closed, holding a stop
// loss order and a take profit order, which Kraken places for stop and take profit market orders too
func ordersStopAndTakeProfitListing(listing, status string) string {
	info := func(orderType, side string) string {
		return `{"cl_ord_id":null,"cost":"0.00000","descr":{"aclass":"forex","close":"","leverage":"none","order":"` + side + ` 1.25000000 XBTUSD @ ` + orderType + ` 30010.0",` +
			`"ordertype":"` + orderType + `","pair":"XBTUSD","price":"30010.0","price2":"0","type":"` + side + `"},"expiretm":0,"fee":"0.00000","limitprice":"0.00000",` +
			`"misc":"","oflags":"fciq","opentm":1780582233.729133,"price":"0.00000","refid":null,"starttm":0,"status":"` + status + `",` +
			`"stopprice":"30010.0","time_in_force":"gtc","userref":null,"vol":"1.25000000","vol_exec":"0.00000000"}`
	}
	return `{"error":[],"result":{"` + listing + `":{"OSTOPL-BW3P3-BUCMWZ":` + info("stop-loss", "sell") + `,"OTAKEP-BW3P3-BUCMWZ":` + info("take-profit", "buy") + `}}}`
}

// listedOrderTypeCase is a listing case for orders of a type Kraken places under another
type listedOrderTypeCase struct {
	name      string
	asset     asset.Item
	orderType order.Type
	pairs     currency.Pairs
	side      order.Side // the side the request asks for, or any side when unset
	fail      bool       // whether Kraken refuses the listing
	window    bool       // whether the request asks for orders placed a day after those listed
	around    bool       // whether the request asks for orders placed within a minute of those listed
	exp       []string   // each order listed, by ID and type
}

// spotListedOrderTypeCases are the spot listing cases for orders of a type Kraken places under another, or of a side
// named as neither buy nor sell, which the open and closed order listings share
var spotListedOrderTypeCases = []listedOrderTypeCase{
	{name: "spot stop market", asset: asset.Spot, orderType: order.StopMarket, exp: []string{"OSTOPL-BW3P3-BUCMWZ STOP"}},
	{name: "spot stop", asset: asset.Spot, orderType: order.Stop, exp: []string{"OSTOPL-BW3P3-BUCMWZ STOP"}},
	{name: "spot take profit market", asset: asset.Spot, orderType: order.TakeProfitMarket, exp: []string{"OTAKEP-BW3P3-BUCMWZ TAKE PROFIT"}},
	{name: "spot take profit", asset: asset.Spot, orderType: order.TakeProfit, exp: []string{"OTAKEP-BW3P3-BUCMWZ TAKE PROFIT"}},
	{name: "spot limit", asset: asset.Spot, orderType: order.Limit},
	{name: "spot stop market on another pair", asset: asset.Spot, orderType: order.StopMarket, pairs: currency.Pairs{ordersETHUSDPair}},
	{name: "spot stop market with the listing refused", asset: asset.Spot, orderType: order.StopMarket, fail: true},
	{name: "spot stop market outside the window", asset: asset.Spot, orderType: order.StopMarket, window: true},
	{name: "spot stop market buys", asset: asset.Spot, orderType: order.StopMarket, side: order.Buy},
	{name: "spot stop market sells", asset: asset.Spot, orderType: order.StopMarket, side: order.Sell, exp: []string{"OSTOPL-BW3P3-BUCMWZ STOP"}},
	{name: "spot take profit market buys", asset: asset.Spot, orderType: order.TakeProfitMarket, side: order.Buy, exp: []string{"OTAKEP-BW3P3-BUCMWZ TAKE PROFIT"}},
	{name: "spot take profit market sells", asset: asset.Spot, orderType: order.TakeProfitMarket, side: order.Sell},
	{name: "spot stop market on two pairs", asset: asset.Spot, orderType: order.StopMarket, pairs: currency.Pairs{ordersETHUSDPair, spotTestPair}, exp: []string{"OSTOPL-BW3P3-BUCMWZ STOP"}},
	{name: "spot stop market on its pair", asset: asset.Spot, orderType: order.StopMarket, pairs: currency.Pairs{spotTestPair}, exp: []string{"OSTOPL-BW3P3-BUCMWZ STOP"}},
	{name: "spot stop market inside the window", asset: asset.Spot, orderType: order.StopMarket, around: true, exp: []string{"OSTOPL-BW3P3-BUCMWZ STOP"}},
	{name: "spot one-cancels-the-other", asset: asset.Spot, orderType: order.OCO},
	{name: "spot bids", asset: asset.Spot, orderType: order.AnyType, side: order.Bid, exp: []string{"OTAKEP-BW3P3-BUCMWZ TAKE PROFIT"}},
	{name: "spot longs", asset: asset.Spot, orderType: order.AnyType, side: order.Long, exp: []string{"OTAKEP-BW3P3-BUCMWZ TAKE PROFIT"}},
	{name: "spot asks", asset: asset.Spot, orderType: order.AnyType, side: order.Ask, exp: []string{"OSTOPL-BW3P3-BUCMWZ STOP"}},
	{name: "spot stop market shorts", asset: asset.Spot, orderType: order.StopMarket, side: order.Short, exp: []string{"OSTOPL-BW3P3-BUCMWZ STOP"}},
}

// testListedOrderTypes runs listing cases through list, the method named, against a fake Kraken that answers a first
// request to a path in listings with its listing
func testListedOrderTypes(t *testing.T, method string, list func(*Exchange, context.Context, *order.MultiOrderRequest) (order.FilteredOrders, error), listings map[string]string, cases []listedOrderTypeCase) {
	t.Helper()
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int32
			req := &order.MultiOrderRequest{AssetType: tc.asset, Pairs: tc.pairs, Side: order.AnySide, Type: tc.orderType}
			ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				assert.Equalf(t, tc.orderType, req.Type, "%s should leave the request's order type as it was while listing for %s", method, tc.name)
				// A request past the first is refused, so a listing that never stops paging fails rather than hangs
				if tc.fail || requests.Add(1) > 1 {
					_, _ = w.Write([]byte(`{"error":["EGeneral:Invalid arguments"]}`))
					return
				}
				listing, ok := listings[r.URL.Path]
				if !ok {
					assert.Failf(t, "only the listings expected should be requested", "%s requested %s", method, r.URL.Path)
					return
				}
				_, _ = w.Write([]byte(listing))
			})
			if tc.side != order.UnknownSide {
				req.Side = tc.side
			}
			placed := time.UnixMicro(1780582233729133)
			if tc.window {
				req.StartTime = placed.Add(24 * time.Hour)
				req.EndTime = req.StartTime.Add(time.Hour)
			}
			if tc.around {
				req.StartTime, req.EndTime = placed.Add(-time.Minute), placed.Add(time.Minute)
			}
			got, err := list(ex, t.Context(), req)
			assert.Equalf(t, tc.orderType, req.Type, "%s should leave the request's order type as it was for %s", method, tc.name)
			assert.Equalf(t, cmp.Or(tc.side, order.AnySide), req.Side, "%s should leave the request's side as it was for %s", method, tc.name)
			if tc.fail {
				assert.ErrorIsf(t, err, errAPIResponse, "%s should return the listing's error for %s", method, tc.name)
				return
			}
			require.NoErrorf(t, err, "%s must not error for %s", method, tc.name)
			var listed []string
			for i := range got {
				listed = append(listed, got[i].OrderID+" "+got[i].Type.String())
			}
			assert.Equalf(t, tc.exp, listed, "%s should list the orders matching %s", method, tc.name)
		})
	}
	t.Run("a spot order of an unknown type", func(t *testing.T) {
		t.Parallel()
		routes := make(map[string][]byte, len(listings))
		for path, listing := range listings {
			routes[path] = []byte(strings.Replace(listing, `"ordertype":"stop-loss"`, `"ordertype":"moon"`, 1))
		}
		_, err := list(newRouteTestExchange(t, routes), t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
		assert.ErrorIsf(t, err, errUnknownOrderType, "%s should return the error of an order it cannot convert rather than leave it out", method)
	})
}

func TestGetActiveOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetActiveOrders(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrGetOrdersRequestIsNil, "GetActiveOrders must reject a nil request")
	_, err = e.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Margin, Side: order.AnySide, Type: order.AnyType})
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetActiveOrders must reject an unsupported asset")
	failing := newOrdersFailingExchange(t)
	// The cases share failing, its server and err in order, so each also checks that a call keeps nothing from the last
	for _, a := range []asset.Item{asset.Spot, asset.Futures} {
		t.Run(a.String()+" request error", func(t *testing.T) {
			_, err = failing.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: a, Side: order.AnySide, Type: order.AnyType})
			assert.ErrorIsf(t, err, errAPIResponse, "GetActiveOrders should return the %s request's error", a)
		})
	}

	t.Run("spot orders on pairs missing from the available pairs", func(t *testing.T) {
		t.Parallel()
		var lookups atomic.Int32
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path == "/0/public/AssetPairs" {
				if lookups.Add(1) == 1 {
					_, _ = w.Write([]byte(`{"error":["EQuery:Unknown asset pair"]}`))
					return
				}
				_, _ = w.Write([]byte(ordersUnavailableAssetPairs))
				return
			}
			assert.Equal(t, "/0/private/OpenOrders", r.URL.Path, "only the open orders and asset pairs should be requested")
			_, _ = w.Write([]byte(strings.Replace(ordersUnlistedOpenOrders, `"open":{`, `"open":{"O1IJNX-TWAD7-W21QA7":{"status":"open","opentm":1791480200.3381,"descr":{"pair":"RLUSDEUR","type":"sell","ordertype":"limit","price":"0.8560"},"vol":"500","vol_exec":"0"},`, 1)))
		})
		got, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{spotTestPair}, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetActiveOrders must not error for an available pair")
		assert.Equal(t, order.FilteredOrders{ordersStopLossLimitDetail(ex.Name)}, got, "GetActiveOrders should return the available pair's orders")
		assert.Zero(t, lookups.Load(), "GetActiveOrders should not look up the pairs of orders the request leaves out")
		_, err = ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
		assert.ErrorIs(t, err, errReadingAssetPairs, "GetActiveOrders should return a failed lookup's error rather than leave the orders out")
		got, err = ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetActiveOrders must not error for every pair")
		pairs := make(map[string]currency.Pair, len(got))
		for i := range got {
			pairs[got[i].OrderID] = got[i].Pair
		}
		assert.Equal(t, map[string]currency.Pair{
			"O0IJNX-TWAD7-W21QA7": ordersCancelOnlyPair,
			"O1IJNX-TWAD7-W21QA7": ordersPostOnlyPair,
			"OQCLML-BW3P3-BUCMWZ": wsTestPair,
		}, pairs, "GetActiveOrders should return and name every order")
		assert.Equal(t, int32(2), lookups.Load(), "GetActiveOrders should look the pairs up once for all of its orders")
	})

	t.Run("orders on unlisted pairs", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/0/public/AssetPairs":
				_, _ = w.Write([]byte(ordersUnavailableAssetPairs))
			case "/0/private/OpenOrders":
				_, _ = w.Write([]byte(strings.ReplaceAll(ordersUnlistedOpenOrders, "WAVESUSD", "MATICUSD")))
			case "/derivatives/api/v3/openorders":
				_, _ = w.Write([]byte(`{"openOrders":[{"algoId":"gct-algo-1","cliOrdId":"gct-batch-1","filledSize":0.0003,"lastUpdateTime":"2026-10-09T08:26:14.982Z","limitPrice":81450,` +
					`"orderType":"lmt","order_id":"e7f8a9b0-c1d2-4e3f-8a4b-5c6d7e8f9a0b","receivedTime":"2026-10-09T08:24:59.120Z","reduceOnly":true,"side":"buy",` +
					`"status":"partiallyFilled","symbol":"PF_XBTUSD","unfilledSize":0.0004},{"filledSize":0,"lastUpdateTime":"2026-10-09T08:43:20.611Z","limitPrice":0.0821,` +
					`"orderType":"lmt","order_id":"2398d7e0-ee86-4911-be2c-ef3a4a874153","receivedTime":"2026-10-09T08:43:20.611Z","reduceOnly":false,"side":"buy",` +
					`"status":"untouched","symbol":"PF_ZORAUSD","unfilledSize":2500}],"result":"success","serverTime":"2026-10-09T08:44:00.512Z"}`))
			}
		})
		for _, tc := range []struct {
			name  string
			pairs currency.Pairs
			exp   map[string]currency.Pair
		}{
			{"no pairs", nil, map[string]currency.Pair{"O0IJNX-TWAD7-W21QA7": ordersUnlistedPair, "OQCLML-BW3P3-BUCMWZ": wsTestPair}},
			{"a pair no longer listed", currency.Pairs{currency.NewPair(currency.NewCode("MATIC"), currency.USD)}, map[string]currency.Pair{"O0IJNX-TWAD7-W21QA7": ordersUnlistedPair}},
		} {
			t.Run("spot with "+tc.name+" asked for", func(t *testing.T) {
				t.Parallel()
				got, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType, Pairs: tc.pairs})
				require.NoErrorf(t, err, "GetActiveOrders must not error for spot with %s asked for", tc.name)
				listed := make(map[string]currency.Pair, len(got))
				for i := range got {
					listed[got[i].OrderID] = got[i].Pair
				}
				assert.Equalf(t, tc.exp, listed, "GetActiveOrders should return and name the spot orders with %s asked for", tc.name)
			})
		}
		unlisted := ordersFuturesUnlistedDetail(ex.Name)
		unlisted.OrderID, unlisted.Date = "2398d7e0-ee86-4911-be2c-ef3a4a874153", time.Date(2026, 10, 9, 8, 43, 20, 611000000, time.UTC)
		unlisted.LastUpdated = unlisted.Date
		for _, tc := range []struct {
			name  string
			pairs currency.Pairs
			exp   order.FilteredOrders
		}{
			{"no pairs", nil, order.FilteredOrders{ordersFuturesLimitDetail(ex.Name), unlisted}},
			{"the empty pair", currency.Pairs{currency.EMPTYPAIR}, order.FilteredOrders{ordersFuturesLimitDetail(ex.Name), unlisted}},
			{"a contract missing from the available pairs", currency.Pairs{futuresUnlistedPair}, order.FilteredOrders{unlisted}},
		} {
			t.Run("futures with "+tc.name+" asked for", func(t *testing.T) {
				t.Parallel()
				got, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType, Pairs: tc.pairs})
				require.NoError(t, err, "GetActiveOrders must not error for futures")
				assert.Equal(t, tc.exp, got, "GetActiveOrders should return the orders asked for, available contracts or not")
			})
		}
	})

	for _, tc := range []struct {
		name, fields string
		err          error
	}{
		{"side", `"symbol":"PF_ZORAUSD"`, order.ErrSideIsInvalid},
		{"symbol", `"side":"buy"`, currency.ErrSymbolStringEmpty},
	} {
		t.Run("a futures order with no "+tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newHTTPTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
				_, _ = w.Write([]byte(`{"openOrders":[{"order_id":"2398d7e0-ee86-4911-be2c-ef3a4a874153","orderType":"lmt",` + tc.fields + `,"status":"untouched","limitPrice":0.0821,"unfilledSize":2500}],"result":"success"}`))
			})
			_, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType})
			assert.ErrorIs(t, err, tc.err, "GetActiveOrders should return the error of an order it cannot convert rather than leave it out")
		})
	}

	t.Run("orders of a type Kraken places under another", func(t *testing.T) {
		t.Parallel()
		listings := map[string]string{
			"/0/private/OpenOrders":          ordersStopAndTakeProfitListing("open", "open"),
			"/derivatives/api/v3/openorders": ordersFuturesStopAndTakeProfitListing,
		}
		testListedOrderTypes(t, "GetActiveOrders", (*Exchange).GetActiveOrders, listings, append(slices.Clone(spotListedOrderTypeCases),
			listedOrderTypeCase{name: "futures stop market", asset: asset.Futures, orderType: order.StopMarket, exp: []string{"f8a9b0c1-d2e3-4f4a-9b5c-6d7e8f9a0b1c STOP"}},
			listedOrderTypeCase{name: "futures take profit market", asset: asset.Futures, orderType: order.TakeProfitMarket, exp: []string{"9ac37735-a838-4323-9dd2-5c672bd97b54 TAKE PROFIT"}},
			listedOrderTypeCase{name: "futures bids", asset: asset.Futures, orderType: order.AnyType, side: order.Bid, exp: []string{"9ac37735-a838-4323-9dd2-5c672bd97b54 TAKE PROFIT"}},
			listedOrderTypeCase{name: "futures longs", asset: asset.Futures, orderType: order.AnyType, side: order.Long, exp: []string{"9ac37735-a838-4323-9dd2-5c672bd97b54 TAKE PROFIT"}},
			listedOrderTypeCase{name: "futures asks", asset: asset.Futures, orderType: order.AnyType, side: order.Ask, exp: []string{"f8a9b0c1-d2e3-4f4a-9b5c-6d7e8f9a0b1c STOP"}},
			listedOrderTypeCase{name: "futures shorts", asset: asset.Futures, orderType: order.AnyType, side: order.Short, exp: []string{"f8a9b0c1-d2e3-4f4a-9b5c-6d7e8f9a0b1c STOP"}},
		))
	})

	if !mockTests {
		// The cases share e in order, so each also checks that a call keeps nothing from the last
		for _, a := range e.GetAssetTypes(false) {
			t.Run("live "+a.String(), func(t *testing.T) {
				sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
				_, err := e.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: a, Side: order.AnySide, Type: order.AnyType})
				assert.NoErrorf(t, err, "GetActiveOrders should not error for %s", a)
			})
		}
		return
	}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	spotStopLossLimit, futuresLimit := ordersStopLossLimitDetail(e.Name), ordersFuturesLimitDetail(e.Name)
	openTime := time.UnixMicro(1780582311512449)
	spotIceberg := order.Detail{
		Exchange:             e.Name,
		AssetType:            asset.Spot,
		OrderID:              "OHYO67-6LP66-HMQ437",
		ClientOrderID:        "6d1b345e-2821-40e2-ad83-4ecb18a06876",
		Pair:                 ordersETHUSDPair,
		Side:                 order.Sell,
		Type:                 order.Limit,
		Status:               order.PartiallyFilled,
		TimeInForce:          order.GoodTillCancel | order.PostOnly,
		Price:                2650.5,
		AverageExecutedPrice: 2650.7,
		Amount:               10,
		ExecutedAmount:       2,
		RemainingAmount:      8,
		Cost:                 5301.4,
		CostAsset:            currency.USD,
		Fee:                  8.48224,
		FeeAsset:             currency.USD,
		Date:                 openTime,
	}
	futuresStop := order.Detail{
		Exchange:        e.Name,
		AssetType:       asset.Futures,
		OrderID:         "f8a9b0c1-d2e3-4f4a-9b5c-6d7e8f9a0b1c",
		ClientOrderID:   "gct-stop-3",
		Pair:            futuresTestPair,
		Side:            order.Sell,
		Type:            order.StopLimit,
		Status:          order.PartiallyFilled,
		Price:           79000,
		TriggerPrice:    79100,
		Amount:          0.0005,
		ExecutedAmount:  0.0002,
		RemainingAmount: 0.0003,
		Date:            time.Date(2026, 10, 9, 8, 24, 59, 122000000, time.UTC),
		LastUpdated:     time.Date(2026, 10, 9, 8, 26, 15, 4000000, time.UTC),
	}
	for _, tc := range []struct {
		name string
		req  *order.MultiOrderRequest
		exp  order.FilteredOrders
	}{
		{"spot orders", &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType}, order.FilteredOrders{spotIceberg, spotStopLossLimit}},
		{"a spot pair's orders", &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{spotTestPair}, Side: order.AnySide, Type: order.AnyType}, order.FilteredOrders{spotStopLossLimit}},
		{"futures orders", &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType}, order.FilteredOrders{futuresLimit, futuresStop}},
		{"futures sell orders", &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.Sell, Type: order.AnyType}, order.FilteredOrders{futuresStop}},
		{
			name: "a futures pair without open orders",
			req:  &order.MultiOrderRequest{AssetType: asset.Futures, Pairs: currency.Pairs{currency.NewPairWithDelimiter("PF", "ETHUSD", "_")}, Side: order.AnySide, Type: order.AnyType},
			exp:  order.FilteredOrders{},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := e.GetActiveOrders(t.Context(), tc.req)
			require.NoError(t, err, "GetActiveOrders must not error")
			if e.HTTPRecording {
				return
			}
			// Get Open Orders keys spot orders by ID, so they come in no particular order
			slices.SortFunc(got, func(a, b order.Detail) int { return strings.Compare(a.OrderID, b.OrderID) })
			assert.Equal(t, tc.exp, got, "GetActiveOrders should return the open orders requested")
		})
	}
}

func TestGetOrderHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrderHistory(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrGetOrdersRequestIsNil, "GetOrderHistory must reject a nil request")
	_, err = e.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Margin, Side: order.AnySide, Type: order.AnyType})
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetOrderHistory must reject an unsupported asset")
	t.Run("orders of a type Kraken places under another", func(t *testing.T) {
		t.Parallel()
		testListedOrderTypes(t, "GetOrderHistory", (*Exchange).GetOrderHistory, map[string]string{"/0/private/ClosedOrders": ordersStopAndTakeProfitListing("closed", "canceled")}, spotListedOrderTypeCases)
		const buy, sell = "e8a9b0c1-d2e3-4f4a-9b5c-6d7e8f9a0b1c", "f8a9b0c1-d2e3-4f4a-9b5c-6d7e8f9a0b1c"
		for side, exp := range map[order.Side][]string{
			order.AnySide: {buy + " STOP", sell + " STOP"},
			order.Bid:     {buy + " STOP"},
			order.Long:    {buy + " STOP"},
			order.Ask:     {sell + " STOP"},
			order.Short:   {sell + " STOP"},
		} {
			t.Run("futures stop market, side "+side.String(), func(t *testing.T) {
				t.Parallel()
				at := time.UnixMilli(1791518460000)
				bought := futuresHistoryOrderJSON(buy, "gct-stop-2", "Buy", "Stop", "0.25", "0", at, at)
				sold := futuresHistoryOrderJSON(sell, "gct-stop-3", "Sell", "Stop", "0.25", "0", at, at)
				ex := newFuturesHistoryExchange(t, newHistoryListing([]string{
					futuresHistoryElement("5d0c6b2e-8f1a-4c3d-9e7b-2a4f6c8d0e1a", at, "OrderPlaced", `{"order":`+bought+`,"reason":"new_user_order","reducedQuantity":""}`),
					futuresHistoryElement("5d0c6b2e-8f1a-4c3d-9e7b-2a4f6c8d0e1b", at, "OrderPlaced", `{"order":`+sold+`,"reason":"new_user_order","reducedQuantity":""}`),
				}), newHistoryListing([]string{}))
				req := &order.MultiOrderRequest{AssetType: asset.Futures, Side: side, Type: order.StopMarket, StartTime: at.Add(-time.Minute), EndTime: at.Add(time.Minute)}
				got, err := ex.GetOrderHistory(t.Context(), req)
				assert.Equal(t, order.StopMarket, req.Type, "GetOrderHistory should leave the request's order type as it was")
				assert.Equal(t, side, req.Side, "GetOrderHistory should leave the request's side as it was")
				require.NoError(t, err, "GetOrderHistory must not error")
				listed := make([]string, 0, len(got))
				for i := range got {
					listed = append(listed, got[i].OrderID+" "+got[i].Type.String())
				}
				assert.ElementsMatch(t, exp, listed, "GetOrderHistory should return the side's futures stop orders for a stop market filter")
			})
		}
	})
	// The cases share e and err in order, so each also checks that a call keeps nothing from the last
	for _, a := range []asset.Item{asset.Spot, asset.Futures} {
		t.Run(a.String()+" window ending before it starts", func(t *testing.T) {
			_, err = e.GetOrderHistory(t.Context(), &order.MultiOrderRequest{
				AssetType: a,
				Side:      order.AnySide,
				Type:      order.AnyType,
				StartTime: time.Date(2026, 10, 9, 1, 0, 0, 0, time.UTC),
				EndTime:   time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC),
			})
			require.ErrorIsf(t, err, common.ErrStartAfterEnd, "GetOrderHistory must reject a %s window ending before it starts", a)
		})
	}
	failing := newOrdersFailingExchange(t)
	_, err = failing.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
	assert.ErrorIs(t, err, errAPIResponse, "GetOrderHistory should return Get Closed Orders' error")

	t.Run("spot orders on pairs missing from the available pairs", func(t *testing.T) {
		t.Parallel()
		page := func(id, pair, cursor string) []byte {
			return []byte(`{"error":[],"result":{"closed":{"` + id + `":{"status":"canceled","opentm":1791480200.3381,"descr":{"pair":"` + pair + `","type":"sell","ordertype":"limit","price":"1.2250"},"vol":"500","vol_exec":"0"}},"count":2` + cursor + `}}`)
		}
		var lookups atomic.Int32
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			switch r.URL.Path {
			case "/0/public/AssetPairs":
				if lookups.Add(1) == 1 {
					_, _ = w.Write([]byte(`{"error":["EQuery:Unknown asset pair"]}`))
					return
				}
				_, _ = w.Write([]byte(ordersUnavailableAssetPairs))
			case "/0/private/ClosedOrders":
				switch body := tradingRequestBody(t, r); {
				case strings.Contains(body, `"cursor":"page2"`):
					_, _ = w.Write(page("O1IJNX-TWAD7-W21QA7", "RLUSDEUR", `,"cursor":{"next":"page3"}`))
				case strings.Contains(body, `"cursor":"page3"`):
					_, _ = w.Write(page("O2IJNX-TWAD7-W21QA7", "MATICUSD", ""))
				default:
					_, _ = w.Write(page("O0IJNX-TWAD7-W21QA7", "WAVESUSD", `,"cursor":{"next":"page2"}`))
				}
			default:
				assert.Failf(t, "only Get Closed Orders and Asset Pairs should be called", "%s", r.URL.Path)
			}
		})
		ctx := boundedContext(t)
		got, err := ex.GetOrderHistory(ctx, &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{spotTestPair}, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetOrderHistory must not error for an available pair")
		assert.Empty(t, got, "GetOrderHistory should return no order on a pair the request leaves out")
		assert.Zero(t, lookups.Load(), "GetOrderHistory should not look up the pairs of orders the request leaves out")
		_, err = ex.GetOrderHistory(ctx, &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
		assert.ErrorIs(t, err, errReadingAssetPairs, "GetOrderHistory should return a failed lookup's error rather than leave the orders out")
		got, err = ex.GetOrderHistory(ctx, &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetOrderHistory must not error for every pair")
		detail := func(id string, pair currency.Pair) order.Detail {
			placed := time.UnixMicro(1791480200338100)
			return order.Detail{
				Exchange:        ex.Name,
				AssetType:       asset.Spot,
				OrderID:         id,
				Pair:            pair,
				Side:            order.Sell,
				Type:            order.Limit,
				Status:          order.Cancelled,
				Price:           1.225,
				Amount:          500,
				RemainingAmount: 500,
				CostAsset:       pair.Quote,
				FeeAsset:        pair.Quote,
				Date:            placed,
				LastUpdated:     placed,
			}
		}
		assert.Equal(t, order.FilteredOrders{detail("O0IJNX-TWAD7-W21QA7", ordersCancelOnlyPair), detail("O1IJNX-TWAD7-W21QA7", ordersPostOnlyPair), detail("O2IJNX-TWAD7-W21QA7", ordersUnlistedPair)}, got, "GetOrderHistory should return the orders of every page with their pairs")
		assert.Equal(t, int32(2), lookups.Load(), "GetOrderHistory should look the pairs up once for all of its pages")
	})

	t.Run("a spot order that closes after the window", func(t *testing.T) {
		t.Parallel()
		start, end := time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			if !assert.Equal(t, "/0/private/ClosedOrders", r.URL.Path, "only Get Closed Orders should be called") {
				return
			}
			var window struct {
				TimeFilter string `json:"closetime"`
				Start      int64  `json:"start"`
				End        int64  `json:"end"`
			}
			assert.NoError(t, json.Unmarshal([]byte(tradingRequestBody(t, r)), &window), "Unmarshal should not error")
			within := func(at time.Time) bool { return window.Start < at.Unix() && at.Unix() <= window.End }
			var listed []string
			for _, o := range []struct {
				id             string
				opened, closed time.Time
			}{
				{"OBEFOR-BW3P3-BUCMWZ", start.Add(-time.Hour), start.Add(time.Hour)},
				{"OINSID-BW3P3-BUCMWZ", start.Add(9 * time.Hour), start.Add(10 * time.Hour)},
				{"OAFTER-BW3P3-BUCMWZ", end.Add(-time.Hour), end.Add(time.Hour)},
			} {
				// The window bounds when an order opened, when it closed or, by default, both
				if !within(o.opened) && window.TimeFilter != "close" || !within(o.closed) && window.TimeFilter != "open" {
					continue
				}
				listed = append(listed, `"`+o.id+`":{"status":"closed","opentm":`+strconv.FormatInt(o.opened.Unix(), 10)+`,"closetm":`+strconv.FormatInt(o.closed.Unix(), 10)+
					`,"descr":{"pair":"XBTUSD","type":"buy","ordertype":"limit","price":"60000"},"vol":"0.1","vol_exec":"0.1","cost":"6000","fee":"6","price":"60000"}`)
			}
			_, _ = w.Write([]byte(`{"error":[],"result":{"closed":{` + strings.Join(listed, ",") + `},"count":0}}`))
		})
		got, err := ex.GetOrderHistory(boundedContext(t), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType, StartTime: start, EndTime: end})
		require.NoError(t, err, "GetOrderHistory must not error")
		ids := make([]string, len(got))
		for i := range got {
			ids[i] = got[i].OrderID
		}
		assert.ElementsMatch(t, []string{"OINSID-BW3P3-BUCMWZ", "OAFTER-BW3P3-BUCMWZ"}, ids, "GetOrderHistory should return the orders that opened in the window, whenever they closed")
	})

	t.Run("futures trigger orders", func(t *testing.T) {
		t.Parallel()
		start := time.UnixMilli(1791518400000)
		at := start.Add
		const (
			limitID              = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
			cancelledStopID      = "1b2c3d4e-5f6a-4b7c-9d8e-0f1a2b3c4d5e"
			triggeredStopID      = "2c3d4e5f-6a7b-4c8d-ae9f-1a2b3c4d5e6f"
			lateActivationID     = "3d4e5f6a-7b8c-4d9e-bfa0-2b3c4d5e6f70"
			bothListedID         = "4e5f6a7b-8c9d-4eaf-80b1-3c4d5e6f7081"
			tiedID               = "5f6a7b8c-9dae-4fb0-91c2-4d5e6f708192"
			delistedID           = "6a7b8c9d-aebf-40c1-a2d3-5e6f708192a3"
			triggeredElsewhereID = "7b8c9dae-bfc0-41d2-b3e4-6f708192a3b4"
			placedByTriggerID    = "8c9daebf-c0d1-42e3-c4f5-708192a3b4c5"
			editedStopID         = "9daebfc0-d1e2-43f4-8506-8192a3b4c5d6"
		)
		event := func(kind string, when time.Time, body string) string {
			return futuresHistoryElement("ev-"+strconv.FormatInt(when.UnixMilli(), 10)+"-"+kind, when, kind, body)
		}
		placedEvent := func(o string, when time.Time) string {
			return event("OrderPlaced", when, `{"order":`+o+`,"reason":"new_user_order","reducedQuantity":""}`)
		}
		updatedEvent := func(old, o string, when time.Time) string {
			return event("OrderUpdated", when, `{"oldOrder":`+old+`,"newOrder":`+o+`,"reason":"full_fill","reducedQuantity":"0"}`)
		}
		triggerEvent := func(kind, trigger string, when time.Time) string {
			reason := "new_user_order"
			if kind == "OrderTriggerCancelled" {
				reason = "cancelled_by_user"
			}
			return event(kind, when, `{"order":`+trigger+`,"reason":"`+reason+`"}`)
		}
		// Order events give an order's quantity as what remains of it to fill
		limitPlaced := futuresHistoryOrderJSON(limitID, "gct-limit-1", "Buy", "Limit", "0.5", "0", at(time.Minute), at(time.Minute))
		limitFilled := futuresHistoryOrderJSON(limitID, "gct-limit-1", "Buy", "Limit", "0.25", "0.25", at(time.Minute), at(2*time.Minute))
		triggeredPlaced := futuresHistoryOrderJSON(triggeredStopID, "gct-stop-2", "Sell", "Stop", "0.25", "0", at(6*time.Minute), at(6*time.Minute))
		triggeredFilled := futuresHistoryOrderJSON(triggeredStopID, "gct-stop-2", "Sell", "Stop", "0", "0.25", at(6*time.Minute), at(6*time.Minute))
		latePlaced := futuresHistoryOrderJSON(lateActivationID, "gct-stop-3", "Sell", "Stop", "0.125", "0", at(8*time.Minute), at(8*time.Minute))
		lateFilled := futuresHistoryOrderJSON(lateActivationID, "gct-stop-3", "Sell", "Stop", "0", "0.125", at(8*time.Minute), at(8*time.Minute+100*time.Millisecond))
		tiedPlaced := futuresHistoryOrderJSON(tiedID, "gct-stop-5", "Sell", "Stop", "0.5", "0", at(11*time.Minute), at(11*time.Minute))
		placedByTrigger := futuresHistoryOrderJSON(placedByTriggerID, "gct-stop-7", "Sell", "Stop", "0.25", "0", at(15*time.Minute), at(15*time.Minute))
		placedByTriggerFilled := futuresHistoryOrderJSON(placedByTriggerID, "gct-stop-7", "Sell", "Stop", "0", "0.25", at(15*time.Minute), at(15*time.Minute))
		orderPages := [][]string{
			{
				placedEvent(limitPlaced, at(time.Minute)),
				event("OrderUpdated", at(2*time.Minute), `{"oldOrder":`+limitPlaced+`,"newOrder":`+limitFilled+`,"reason":"partial_fill","reducedQuantity":"0"}`),
				placedEvent(triggeredPlaced, at(6*time.Minute)),
				updatedEvent(triggeredPlaced, triggeredFilled, at(6*time.Minute)),
			},
			{
				placedEvent(latePlaced, at(8*time.Minute)),
				updatedEvent(latePlaced, lateFilled, at(8*time.Minute+100*time.Millisecond)),
				placedEvent(futuresHistoryOrderJSON(bothListedID, "gct-stop-4", "Sell", "Stop", "0.5", "0", at(9*time.Minute), at(9*time.Minute)), at(9*time.Minute)),
				placedEvent(tiedPlaced, at(11*time.Minute)),
				event("OrderCancelled", at(12*time.Minute), `{"order":`+tiedPlaced+`,"reason":"cancelled_by_user"}`),
				placedEvent(placedByTrigger, at(15*time.Minute)),
				updatedEvent(placedByTrigger, placedByTriggerFilled, at(15*time.Minute)),
			},
		}
		cancelledStop := futuresHistoryTriggerJSON(cancelledStopID, "PF_XBTUSD", "gct-stop-1", "0.5", at(3*time.Minute), at(3*time.Minute))
		triggered := futuresHistoryTriggerJSON(triggeredStopID, "PF_XBTUSD", "gct-stop-2", "0.25", at(5*time.Minute), at(5*time.Minute))
		late := futuresHistoryTriggerJSON(lateActivationID, "PF_XBTUSD", "gct-stop-3", "0.125", at(7*time.Minute), at(7*time.Minute))
		bothListed := futuresHistoryTriggerJSON(bothListedID, "PF_XBTUSD", "gct-stop-4", "0.5", at(9*time.Minute), at(9*time.Minute))
		tied := futuresHistoryTriggerJSON(tiedID, "PF_XBTUSD", "gct-stop-5", "0.5", at(11*time.Minute), at(11*time.Minute))
		tiedEdited := futuresHistoryTriggerJSON(tiedID, "PF_XBTUSD", "gct-stop-5", "0.5", at(11*time.Minute), at(12*time.Minute))
		triggeredElsewhere := futuresHistoryTriggerJSON(triggeredElsewhereID, "PF_XBTUSD", "gct-stop-6", "0.25", at(14*time.Minute), at(14*time.Minute))
		edited := futuresHistoryTriggerJSON(editedStopID, "PF_XBTUSD", "gct-stop-9", "0.5", at(16*time.Minute), at(16*time.Minute))
		resized := futuresHistoryTriggerJSON(editedStopID, "PF_XBTUSD", "gct-stop-9", "0.75", at(16*time.Minute), at(17*time.Minute))
		triggerPages := [][]string{
			{
				triggerEvent("OrderTriggerPlaced", cancelledStop, at(3*time.Minute)),
				triggerEvent("OrderTriggerCancelled", cancelledStop, at(4*time.Minute)),
				triggerEvent("OrderTriggerPlaced", triggered, at(5*time.Minute)),
			},
			{
				// The stop placed on the page before triggers, as do others, each placing an order
				event("OrderTriggerActivated", at(6*time.Minute), `{"order":`+triggered+`}`),
				triggerEvent("OrderTriggerPlaced", late, at(7*time.Minute)),
				// Timed after the order this stop placed filled, which an activation must not override
				event("OrderTriggerActivated", at(8*time.Minute+500*time.Millisecond), `{"order":`+late+`}`),
				// Listed among order events as well, if Kraken lists a stop there before it triggers, where it was placed
				// before it was cancelled
				triggerEvent("OrderTriggerPlaced", bothListed, at(9*time.Minute)),
				triggerEvent("OrderTriggerCancelled", bothListed, at(10*time.Minute)),
				// Edited at the time the same order's order events cancel it
				triggerEvent("OrderTriggerPlaced", tied, at(11*time.Minute)),
				event("OrderTriggerUpdated", at(12*time.Minute), `{"oldOrderTrigger":`+tied+`,"newOrderTrigger":`+tiedEdited+`,"reason":"edited_by_user"}`),
				triggerEvent("OrderTriggerPlaced", futuresHistoryTriggerJSON(delistedID, "PF_ZORAUSD", "gct-stop-8", "0.5", at(13*time.Minute), at(13*time.Minute)), at(13*time.Minute)),
				// Triggered, placing an order under its own ID
				triggerEvent("OrderTriggerPlaced", triggeredElsewhere, at(14*time.Minute)),
				event("OrderTriggerActivated", at(15*time.Minute), `{"order":`+triggeredElsewhere+`}`),
				// Resized, and still waiting to trigger when the window ends
				triggerEvent("OrderTriggerPlaced", edited, at(16*time.Minute)),
				event("OrderTriggerUpdated", at(17*time.Minute), `{"oldOrderTrigger":`+edited+`,"newOrderTrigger":`+resized+`,"reason":"edited_by_user"}`),
			},
		}
		futuresOrder := func(exchangeName, id, clientID string, side order.Side, orderType order.Type, status order.Status, amount, executed float64, placed, updated time.Time) order.Detail {
			return order.Detail{
				Exchange:        exchangeName,
				AssetType:       asset.Futures,
				OrderID:         id,
				ClientOrderID:   clientID,
				Pair:            futuresTestPair,
				Side:            side,
				Type:            orderType,
				Status:          status,
				Price:           81450,
				Amount:          amount,
				ExecutedAmount:  executed,
				RemainingAmount: amount - executed,
				Date:            placed,
				LastUpdated:     updated,
			}
		}
		triggerOrder := func(exchangeName, id, clientID string, status order.Status, amount float64, placed, updated time.Time) order.Detail {
			return order.Detail{
				Exchange:        exchangeName,
				AssetType:       asset.Futures,
				OrderID:         id,
				ClientOrderID:   clientID,
				Pair:            futuresTestPair,
				Side:            order.Sell,
				Status:          status,
				ReduceOnly:      true,
				Price:           80000,
				TriggerPrice:    80500,
				Amount:          amount,
				RemainingAmount: amount,
				Date:            placed,
				LastUpdated:     updated,
			}
		}
		// The orders only order events list, as order events alone report them
		orderEventsOnly := func(exchangeName string) []order.Detail {
			return []order.Detail{
				futuresOrder(exchangeName, limitID, "gct-limit-1", order.Buy, order.Limit, order.PartiallyFilled, 0.5, 0.25, at(time.Minute), at(2*time.Minute)),
				futuresOrder(exchangeName, triggeredStopID, "gct-stop-2", order.Sell, order.Stop, order.Filled, 0.25, 0.25, at(6*time.Minute), at(6*time.Minute)),
				futuresOrder(exchangeName, lateActivationID, "gct-stop-3", order.Sell, order.Stop, order.Filled, 0.125, 0.125, at(8*time.Minute), at(8*time.Minute+100*time.Millisecond)),
				futuresOrder(exchangeName, tiedID, "gct-stop-5", order.Sell, order.Stop, order.Cancelled, 0.5, 0, at(11*time.Minute), at(12*time.Minute)),
				futuresOrder(exchangeName, placedByTriggerID, "gct-stop-7", order.Sell, order.Stop, order.Filled, 0.25, 0.25, at(15*time.Minute), at(15*time.Minute)),
			}
		}
		query, nextQuery := "before=1791522000000&since=1791518400000&sort=asc", "before=1791522000000&continuation_token=page2&since=1791518400000&sort=asc"
		for _, tc := range []struct {
			name     string
			triggers [][]string
			exp      func(exchangeName string) order.FilteredOrders
		}{
			{
				name:     "trigger events",
				triggers: triggerPages,
				exp: func(exchangeName string) order.FilteredOrders {
					o := orderEventsOnly(exchangeName)
					delisted := triggerOrder(exchangeName, delistedID, "gct-stop-8", order.Open, 0.5, at(13*time.Minute), at(13*time.Minute))
					delisted.Pair = futuresUnlistedPair
					return order.FilteredOrders{
						o[0], o[1], o[2],
						triggerOrder(exchangeName, bothListedID, "gct-stop-4", order.Cancelled, 0.5, at(9*time.Minute), at(10*time.Minute)),
						o[3], o[4],
						triggerOrder(exchangeName, cancelledStopID, "gct-stop-1", order.Cancelled, 0.5, at(3*time.Minute), at(4*time.Minute)),
						delisted,
						triggerOrder(exchangeName, editedStopID, "gct-stop-9", order.Open, 0.75, at(16*time.Minute), at(17*time.Minute)),
					}
				},
			},
			{
				name:     "no trigger events",
				triggers: [][]string{{}},
				exp: func(exchangeName string) order.FilteredOrders {
					o := orderEventsOnly(exchangeName)
					return order.FilteredOrders{
						o[0], o[1], o[2],
						futuresOrder(exchangeName, bothListedID, "gct-stop-4", order.Sell, order.Stop, order.Open, 0.5, 0, at(9*time.Minute), at(9*time.Minute)),
						o[3], o[4],
					}
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				orders, triggers := newHistoryListing(orderPages...), newHistoryListing(tc.triggers...)
				ex := newFuturesHistoryExchange(t, orders, triggers)
				got, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType, StartTime: start, EndTime: at(time.Hour)})
				require.NoError(t, err, "GetOrderHistory must not error")
				assert.Equal(t, tc.exp(ex.Name), got, "GetOrderHistory should merge each order's order and trigger events by order ID, the later event winning, leaving a stop that triggered to its order events")
				assert.Equal(t, []string{query, nextQuery}, orders.queries(), "GetOrderHistory should list every page of the window's order events")
				expTriggerQueries := []string{query}
				if len(tc.triggers) > 1 {
					expTriggerQueries = append(expTriggerQueries, nextQuery)
				}
				assert.Equal(t, expTriggerQueries, triggers.queries(), "GetOrderHistory should list every page of the window's trigger events")
			})
		}
	})

	t.Run("futures filled orders", func(t *testing.T) {
		t.Parallel()
		start := time.UnixMilli(1791522000000)
		at := start.Add
		const (
			cancelledID = "1d2e3f4a-5b6c-4d7e-8f9a-0b1c2d3e4f5a"
			iocID       = "2e3f4a5b-6c7d-4e8f-9a0b-1c2d3e4f5a6b"
			filledID    = "3f4a5b6c-7d8e-4f9a-0b1c-2d3e4f5a6b7c"
		)
		event := func(kind string, when time.Time, body string) string {
			return futuresHistoryElement("ev-"+strconv.FormatInt(when.UnixMilli(), 10)+"-"+kind, when, kind, body)
		}
		updatedEvent := func(old, o, reason string, when time.Time) string {
			return event("OrderUpdated", when, `{"oldOrder":`+old+`,"newOrder":`+o+`,"reason":"`+reason+`","reducedQuantity":"0"}`)
		}
		// Order events give an order's quantity as what remains of it to fill. An order of 2 fills 0.5, then 0.75, and is
		// cancelled with 0.75 open
		cancelledPlaced := futuresHistoryOrderJSON(cancelledID, "gct-partial-1", "Buy", "Limit", "2", "0", at(time.Minute), at(time.Minute))
		cancelledFirstFill := futuresHistoryOrderJSON(cancelledID, "gct-partial-1", "Buy", "Limit", "1.5", "0.5", at(time.Minute), at(2*time.Minute))
		cancelledLastFill := futuresHistoryOrderJSON(cancelledID, "gct-partial-1", "Buy", "Limit", "0.75", "1.25", at(time.Minute), at(3*time.Minute))
		// An immediate or cancel order of 2 fills 1.25 as it is placed, and its unfilled 0.75 is rejected
		ioc := futuresHistoryOrderJSON(iocID, "gct-ioc-1", "Sell", "IoC", "0.75", "1.25", at(5*time.Minute), at(5*time.Minute))
		// An order of 2 fills 0.5, then 1.5
		filledPlaced := futuresHistoryOrderJSON(filledID, "gct-filled-1", "Buy", "Limit", "2", "0", at(6*time.Minute), at(6*time.Minute))
		filledFirstFill := futuresHistoryOrderJSON(filledID, "gct-filled-1", "Buy", "Limit", "1.5", "0.5", at(6*time.Minute), at(7*time.Minute))
		filledInFull := futuresHistoryOrderJSON(filledID, "gct-filled-1", "Buy", "Limit", "0", "2", at(6*time.Minute), at(8*time.Minute))
		orders := newHistoryListing(
			[]string{
				event("OrderPlaced", at(time.Minute), `{"order":`+cancelledPlaced+`,"reason":"new_user_order","reducedQuantity":""}`),
				updatedEvent(cancelledPlaced, cancelledFirstFill, "partial_fill", at(2*time.Minute)),
				updatedEvent(cancelledFirstFill, cancelledLastFill, "partial_fill", at(3*time.Minute)),
			},
			[]string{
				event("OrderCancelled", at(4*time.Minute), `{"order":`+cancelledLastFill+`,"reason":"cancelled_by_user"}`),
				event("OrderRejected", at(5*time.Minute), `{"order":`+ioc+`,"orderError":"ioc_would_enter_book","reason":"new_user_order"}`),
				event("OrderPlaced", at(6*time.Minute), `{"order":`+filledPlaced+`,"reason":"new_user_order","reducedQuantity":""}`),
				updatedEvent(filledPlaced, filledFirstFill, "partial_fill", at(7*time.Minute)),
				updatedEvent(filledFirstFill, filledInFull, "full_fill", at(8*time.Minute)),
			},
		)
		ex := newFuturesHistoryExchange(t, orders, newHistoryListing([]string{}))
		got, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType, StartTime: start, EndTime: at(time.Hour)})
		require.NoError(t, err, "GetOrderHistory must not error")
		exp := order.FilteredOrders{
			{
				Exchange:        ex.Name,
				AssetType:       asset.Futures,
				OrderID:         cancelledID,
				ClientOrderID:   "gct-partial-1",
				Pair:            futuresTestPair,
				Side:            order.Buy,
				Type:            order.Limit,
				Status:          order.PartiallyFilledCancelled,
				Price:           81450,
				Amount:          2,
				ExecutedAmount:  1.25,
				RemainingAmount: 0.75,
				Date:            at(time.Minute),
				LastUpdated:     at(4 * time.Minute),
			},
			{
				Exchange:        ex.Name,
				AssetType:       asset.Futures,
				OrderID:         iocID,
				ClientOrderID:   "gct-ioc-1",
				Pair:            futuresTestPair,
				Side:            order.Sell,
				Type:            order.Limit,
				TimeInForce:     order.ImmediateOrCancel,
				Status:          order.PartiallyFilledCancelled,
				Price:           81450,
				Amount:          2,
				ExecutedAmount:  1.25,
				RemainingAmount: 0.75,
				Date:            at(5 * time.Minute),
				LastUpdated:     at(5 * time.Minute),
			},
			{
				Exchange:       ex.Name,
				AssetType:      asset.Futures,
				OrderID:        filledID,
				ClientOrderID:  "gct-filled-1",
				Pair:           futuresTestPair,
				Side:           order.Buy,
				Type:           order.Limit,
				Status:         order.Filled,
				Price:          81450,
				Amount:         2,
				ExecutedAmount: 2,
				Date:           at(6 * time.Minute),
				LastUpdated:    at(8 * time.Minute),
			},
		}
		assert.Equal(t, exp, got, "GetOrderHistory should size each order by what remained of it and what filled, as its last event left it")
	})

	t.Run("futures cancelled orders", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the cancelled orders are recorded responses")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		got, err := e.GetOrderHistory(boundedContext(t), &order.MultiOrderRequest{
			AssetType: asset.Futures,
			Side:      order.AnySide,
			Type:      order.AnyType,
			StartTime: time.Date(2026, 10, 9, 1, 0, 0, 0, time.UTC),
			EndTime:   time.Date(2026, 10, 9, 2, 0, 0, 0, time.UTC),
		})
		require.NoError(t, err, "GetOrderHistory must not error")
		if e.HTTPRecording {
			return
		}
		exp := order.FilteredOrders{
			{
				Exchange:        e.Name,
				AssetType:       asset.Futures,
				OrderID:         "1171b7d3-8ba0-449d-af73-f2ee5d34f5e6",
				ClientOrderID:   "gct-close-1",
				Pair:            futuresTestPair,
				Side:            order.Sell,
				Type:            order.Limit,
				TimeInForce:     order.PostOnly,
				Status:          order.Cancelled,
				Price:           82018,
				Amount:          0.0575,
				RemainingAmount: 0.0575,
				Date:            time.UnixMilli(1791507801988),
				LastUpdated:     time.UnixMilli(1791507802196),
			},
			{
				Exchange:        e.Name,
				AssetType:       asset.Futures,
				OrderID:         "72e04257-ca24-4034-b4f8-de017c57e33b",
				ClientOrderID:   "gct-close-2",
				Pair:            futuresTestPair,
				Side:            order.Buy,
				Type:            order.Limit,
				Status:          order.PartiallyFilledCancelled,
				Price:           81400,
				Amount:          0.5,
				ExecutedAmount:  0.25,
				RemainingAmount: 0.25,
				Date:            time.UnixMilli(1791508000000),
				LastUpdated:     time.UnixMilli(1791508100250),
			},
		}
		assert.Equal(t, exp, got, "GetOrderHistory should report a cancelled order as last updated when it was cancelled")
	})

	t.Run("futures orders with undecoded values", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the undecoded orders are recorded responses")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		got, err := e.GetOrderHistory(boundedContext(t), &order.MultiOrderRequest{
			AssetType: asset.Futures,
			Side:      order.AnySide,
			Type:      order.AnyType,
			StartTime: time.Date(2026, 10, 9, 2, 0, 0, 0, time.UTC),
			EndTime:   time.Date(2026, 10, 9, 3, 0, 0, 0, time.UTC),
		})
		require.NoError(t, err, "GetOrderHistory must not error")
		if e.HTTPRecording {
			return
		}
		exp := order.FilteredOrders{
			{
				Exchange:        e.Name,
				AssetType:       asset.Futures,
				OrderID:         "eadab10e-d9f0-4af9-ae2d-f85ea491ab7a",
				ClientOrderID:   "gct-undecoded-1",
				Pair:            futuresTestPair,
				Side:            order.Buy,
				Status:          order.Open,
				Price:           81620,
				Amount:          0.2,
				RemainingAmount: 0.2,
				Date:            time.UnixMilli(1791511300000),
				LastUpdated:     time.UnixMilli(1791511300000),
			},
			{
				Exchange:        e.Name,
				AssetType:       asset.Futures,
				OrderID:         "a62ee6b7-ad14-47d6-ab3a-f9151713f756",
				ClientOrderID:   "gct-undecoded-2",
				Pair:            futuresTestPair,
				Type:            order.Limit,
				Status:          order.Open,
				Price:           81700,
				Amount:          0.3,
				RemainingAmount: 0.3,
				Date:            time.UnixMilli(1791511400000),
				LastUpdated:     time.UnixMilli(1791511400000),
			},
			{
				Exchange:        e.Name,
				AssetType:       asset.Futures,
				OrderID:         "4a7d2506-5dde-45a6-acb9-3c8080bd9ca9",
				ClientOrderID:   "gct-plain-1",
				Pair:            futuresTestPair,
				Side:            order.Sell,
				Type:            order.Limit,
				Status:          order.Open,
				Price:           82200,
				Amount:          0.1,
				RemainingAmount: 0.1,
				Date:            time.UnixMilli(1791511500000),
				LastUpdated:     time.UnixMilli(1791511500000),
			},
		}
		assert.Equal(t, exp, got, "GetOrderHistory should keep orders whose order type or direction Kraken could not decode, as unknown")
	})

	if !mockTests {
		// The cases share e in order, so each also checks that a call keeps nothing from the last
		for _, a := range e.GetAssetTypes(false) {
			t.Run("live "+a.String(), func(t *testing.T) {
				sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
				_, err := e.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: a, Side: order.AnySide, Type: order.AnyType, StartTime: time.Now().Add(-24 * time.Hour), EndTime: time.Now()})
				assert.NoErrorf(t, err, "GetOrderHistory should not error for %s", a)
			})
		}
		return
	}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	for _, tc := range []struct {
		name string
		req  *order.MultiOrderRequest
		exp  order.FilteredOrders
	}{
		{
			name: "spot orders across two pages, one on a pair no longer listed among them",
			req: &order.MultiOrderRequest{
				AssetType: asset.Spot,
				Side:      order.AnySide,
				Type:      order.AnyType,
				StartTime: time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC),
				EndTime:   time.Date(2026, 10, 9, 1, 0, 0, 0, time.UTC),
			},
			exp: order.FilteredOrders{
				{
					Exchange:             e.Name,
					AssetType:            asset.Spot,
					OrderID:              "O6KIO9-Y73RV-6LFAIX",
					ClientOrderID:        "gct-history-1",
					Pair:                 wsTestPair,
					Side:                 order.Buy,
					Type:                 order.Limit,
					Status:               order.Filled,
					TimeInForce:          order.GoodTillCancel,
					Price:                81250,
					AverageExecutedPrice: 81250,
					Amount:               0.04,
					ExecutedAmount:       0.04,
					Cost:                 3250,
					CostAsset:            currency.USD,
					Fee:                  8.45,
					FeeAsset:             currency.USD,
					Date:                 time.UnixMicro(1791421234551200),
					CloseTime:            time.UnixMicro(1791421301012700),
					LastUpdated:          time.UnixMicro(1791421301012700),
				},
				{
					Exchange:             e.Name,
					AssetType:            asset.Spot,
					OrderID:              "OAOAF2-9FPNH-WJR3S9",
					Pair:                 currency.NewPairWithDelimiter("WAVES", "USD", "_"),
					Side:                 order.Sell,
					Type:                 order.Limit,
					Status:               order.Filled,
					TimeInForce:          order.GoodTillCancel,
					Price:                1.225,
					AverageExecutedPrice: 1.225,
					Amount:               500,
					ExecutedAmount:       500,
					Cost:                 612.5,
					CostAsset:            currency.USD,
					Fee:                  1.5925,
					FeeAsset:             currency.USD,
					Date:                 time.UnixMicro(1791480200338100),
					CloseTime:            time.UnixMicro(1791480299120400),
					LastUpdated:          time.UnixMicro(1791480299120400),
				},
				{
					Exchange:             e.Name,
					AssetType:            asset.Spot,
					OrderID:              "OONG6B-IWSS3-9K3G5D",
					Pair:                 wsTestPair,
					Side:                 order.Sell,
					Type:                 order.Market,
					Status:               order.Filled,
					TimeInForce:          order.ImmediateOrCancel,
					AverageExecutedPrice: 81330,
					Amount:               0.015,
					ExecutedAmount:       0.015,
					Cost:                 1219.95,
					CostAsset:            currency.USD,
					Fee:                  3.17187,
					FeeAsset:             currency.USD,
					Date:                 time.UnixMicro(1791505810660300),
					CloseTime:            time.UnixMicro(1791505810663100),
					LastUpdated:          time.UnixMicro(1791505810663100),
				},
				{
					Exchange:             e.Name,
					AssetType:            asset.Spot,
					OrderID:              "OXVZKC-2J609-ZTQOBP",
					Pair:                 ordersXBTGBPPair,
					Side:                 order.Sell,
					Type:                 order.TakeProfit | order.Limit,
					Status:               order.PartiallyFilledCancelled,
					TimeInForce:          order.GoodTillCancel,
					Price:                61900,
					TriggerPrice:         62000,
					AverageExecutedPrice: 61900,
					Amount:               0.5,
					ExecutedAmount:       0.25,
					RemainingAmount:      0.25,
					Cost:                 15475,
					CostAsset:            currency.GBP,
					Fee:                  40.235,
					FeeAsset:             currency.GBP,
					Date:                 time.UnixMicro(1791450011002100),
					CloseTime:            time.UnixMicro(1791463950771800),
					LastUpdated:          time.UnixMicro(1791463950771800),
				},
				{
					Exchange:        e.Name,
					AssetType:       asset.Spot,
					OrderID:         "OYGVH6-M8JNT-0PI3GN",
					Pair:            ordersETHUSDPair,
					Side:            order.Sell,
					Type:            order.Limit,
					Status:          order.Expired,
					TimeInForce:     order.GoodTillTime,
					Price:           2900,
					Amount:          1.5,
					RemainingAmount: 1.5,
					CostAsset:       currency.USD,
					FeeAsset:        currency.USD,
					Date:            time.UnixMilli(1791490000250),
					CloseTime:       time.UnixMicro(1791504000000400),
					LastUpdated:     time.UnixMicro(1791504000000400),
				},
			},
		},
		{
			name: "futures orders as their last events across two pages left them, one on a contract no longer listed among them",
			req: &order.MultiOrderRequest{
				AssetType: asset.Futures,
				Side:      order.AnySide,
				Type:      order.AnyType,
				StartTime: time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC),
				EndTime:   time.Date(2026, 10, 9, 1, 0, 0, 0, time.UTC),
			},
			exp: order.FilteredOrders{
				{
					Exchange:        e.Name,
					AssetType:       asset.Futures,
					OrderID:         "7a1b2c3d-4e5f-4a6b-9c7d-8e9f0a1b2c3d",
					ClientOrderID:   "gct-order-1",
					Pair:            futuresTestPair,
					Side:            order.Buy,
					Type:            order.Limit,
					TimeInForce:     order.PostOnly,
					Status:          order.Open,
					Price:           81050,
					Amount:          0.4,
					RemainingAmount: 0.4,
					Date:            time.UnixMilli(1791504010000),
					LastUpdated:     time.UnixMilli(1791504020000),
				},
				{
					Exchange:        e.Name,
					AssetType:       asset.Futures,
					OrderID:         "a2f0c1d2-3e4f-4a5b-8c6d-7e8f9a0b1c3e",
					ClientOrderID:   "gct-history-3",
					Pair:            futuresTestPair,
					Side:            order.Sell,
					Type:            order.Limit,
					TimeInForce:     order.PostOnly,
					Status:          order.Rejected,
					ReduceOnly:      true,
					Price:           81700,
					Amount:          0.75,
					RemainingAmount: 0.75,
					Date:            time.UnixMilli(1791504090000),
					LastUpdated:     time.UnixMilli(1791504090001),
				},
				ordersFuturesUnlistedDetail(e.Name),
				{
					Exchange:        e.Name,
					AssetType:       asset.Futures,
					OrderID:         "44e6100d-b5b9-4b44-9b1b-adf08794d53f",
					ClientOrderID:   "gct-history-2",
					Pair:            futuresTestPair,
					Side:            order.Sell,
					Type:            order.Limit,
					Status:          order.PartiallyFilled,
					ReduceOnly:      true,
					Price:           81950,
					Amount:          1.5,
					ExecutedAmount:  0.25,
					RemainingAmount: 1.25,
					Date:            time.UnixMilli(1791504100000),
					LastUpdated:     time.UnixMilli(1791504160000),
				},
			},
		},
		{
			name: "futures orders on a contract no longer listed, asked for by name",
			req: &order.MultiOrderRequest{
				AssetType: asset.Futures,
				Side:      order.AnySide,
				Type:      order.AnyType,
				Pairs:     currency.Pairs{futuresUnlistedPair},
				StartTime: time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC),
				EndTime:   time.Date(2026, 10, 9, 1, 0, 0, 0, time.UTC),
			},
			exp: order.FilteredOrders{ordersFuturesUnlistedDetail(e.Name)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := e.GetOrderHistory(boundedContext(t), tc.req)
			require.NoError(t, err, "GetOrderHistory must not error")
			if e.HTTPRecording {
				return
			}
			if tc.req.AssetType == asset.Spot {
				// Get Closed Orders keys orders by ID, so they come in no particular order
				slices.SortFunc(got, func(a, b order.Detail) int { return strings.Compare(a.OrderID, b.OrderID) })
			}
			assert.Equal(t, tc.exp, got, "GetOrderHistory should return the orders in the window")
		})
	}
}

// TestPagersSingleRecordFinalPage pages each history down to a final page holding a single record, which must give
// the same result as listing every record on one page. A single-record page continued to another comes before it, so
// a pager must neither stop on such a page nor stop after it while the listing goes on
func TestPagersSingleRecordFinalPage(t *testing.T) {
	t.Parallel()

	t.Run("spot trades", func(t *testing.T) {
		t.Parallel()
		// Since is inclusive, so each page after the first repeats the trade the one before ended on, and every page holds
		// one new trade. The third and fourth share the window's end as their time, which the third page's cursor equals,
		// and the fifth, 100 ns past the window's end, is left out
		trades := []string{
			`["81967.10000","0.00646718",1791512024.0483692,"b","m","",110772754]`,
			`["81967.10000","0.00117618",1791512024.0983157,"b","m","",110772755]`,
			`["81967.10000","0.00058718",1791512024.1453961,"b","m","",110772756]`,
			`["81967.10000","0.00020000",1791512024.1453961,"b","m","",110772757]`,
			`["81967.20000","0.00031250",1791512024.1453962,"s","l","",110772758]`,
		}
		page := func(last string, trades ...string) string {
			return `{"error":[],"result":{"BTC/USD":[` + strings.Join(trades, ",") + `],"last":"` + last + `"}}`
		}
		cursors := []string{"1791512024048369213", "1791512024098315672", "1791512024145396100", "1791512024145396112", "1791512024145396195"}
		const start = "1791512024000000000"
		historicTrades := func(pages map[string]string) []trade.Data {
			var requests atomic.Int32
			ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				since := r.URL.Query().Get("since")
				body, ok := pages[since]
				if !assert.Truef(t, ok && int(requests.Add(1)) <= len(pages), "GetHistoricTrades should ask for each page once, not for trades since %s", since) {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				_, _ = w.Write([]byte(body))
			})
			got, err := ex.GetHistoricTrades(boundedContext(t), spotTestPair, asset.Spot, time.Unix(1791512024, 0), time.Unix(0, 1791512024145396100))
			require.NoError(t, err, "GetHistoricTrades must not error")
			return got
		}
		onePage := historicTrades(map[string]string{start: page(cursors[4], trades...)})
		require.Len(t, onePage, 4, "GetHistoricTrades must return the trades listed on one page within the window")
		paged := map[string]string{start: page(cursors[0], trades[0])}
		for i := 1; i < len(trades); i++ {
			paged[cursors[i-1]] = page(cursors[i], trades[i-1:i+1]...)
		}
		assert.Equal(t, onePage, historicTrades(paged), "GetHistoricTrades should return the same trades paged as on one page")
	})

	t.Run("futures trades", func(t *testing.T) {
		t.Parallel()
		path := "/api/history/v3/market/PF_XBTUSD/executions"
		var executions []string
		for _, query := range []string{
			"before=1791504001000&since=1791504000000&sort=asc",
			"before=1791504001000&continuation_token=MTc5MTUwNDAwMDQ1NS82MTcyNzE4Nzc0Njk=&since=1791504000000&sort=asc",
		} {
			_, err := jsonparser.ArrayEach(recordedResponse(t, path, query), func(v []byte, _ jsonparser.ValueType, _ int, _ error) {
				executions = append(executions, string(v))
			}, "elements")
			require.NoError(t, err, "ArrayEach must not error")
		}
		require.Len(t, executions, 8, "the recorded pages must hold eight executions")
		historicTrades := func(listing *historyListing) []trade.Data {
			ex := newHTTPTestExchange(t, listing.serve)
			got, err := ex.GetHistoricTrades(boundedContext(t), futuresTestPair, asset.Futures, time.UnixMilli(1791504000000), time.UnixMilli(1791504001000))
			require.NoError(t, err, "GetHistoricTrades must not error")
			return got
		}
		onePage := historicTrades(newHistoryListing(executions))
		require.Len(t, onePage, 8, "GetHistoricTrades must return the executions listed on one page")
		assert.Equal(t, onePage, historicTrades(newHistoryListing(executions[0:6], executions[6:7], executions[7:])), "GetHistoricTrades should return the executions of single-execution pages")
	})

	t.Run("spot orders", func(t *testing.T) {
		t.Parallel()
		closed := func(id, side string, opened float64) string {
			at := strconv.FormatFloat(opened, 'f', 4, 64)
			return `"` + id + `":{"cl_ord_id":null,"closetm":` + at + `,"cost":"3250.00000","descr":{"aclass":"forex","close":"","leverage":"none","order":"` + side +
				` 0.04000000 XBTUSD @ limit 81250.0","ordertype":"limit","pair":"XBTUSD","price":"81250.0","price2":"0","type":"` + side + `"},"expiretm":0,"fee":"8.45000",` +
				`"limitprice":"0.00000","misc":"","oflags":"fciq","opentm":` + at + `,"price":"81250.0","reason":null,"refid":null,"sender_sub_id":null,"starttm":0,` +
				`"status":"closed","stopprice":"0.00000","time_in_force":"gtc","userref":null,"vol":"0.04000000","vol_exec":"0.04000000"}`
		}
		orders := []string{
			closed("O6KIO9-Y73RV-6LFAIX", "buy", 1791421234.5512), closed("OAOAF2-9FPNH-WJR3S9", "sell", 1791480299.1204),
			closed("OONG6B-IWSS3-9K3G5D", "sell", 1791505810.6603), closed("OQ4H7B-NM2KD-8XW5PZ", "buy", 1791509921.3377),
		}
		page := func(next string, orders ...string) string {
			cursor := ""
			if next != "" {
				cursor = `,"cursor":{"next":"` + next + `"}`
			}
			return `{"error":[],"result":{"closed":{` + strings.Join(orders, ",") + `},"count":0` + cursor + `}}`
		}
		history := func(pages map[string]string) order.FilteredOrders {
			var requests atomic.Int32
			ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				var req struct {
					Cursor string `json:"cursor"`
				}
				assert.NoError(t, json.Unmarshal([]byte(tradingRequestBody(t, r)), &req), "Unmarshal should not error")
				body, ok := pages[req.Cursor]
				if !assert.Truef(t, ok && int(requests.Add(1)) <= len(pages), "GetOrderHistory should ask for each page once, not for the orders after cursor %q", req.Cursor) {
					w.WriteHeader(http.StatusBadRequest)
					return
				}
				_, _ = w.Write([]byte(body))
			})
			got, err := ex.GetOrderHistory(boundedContext(t), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
			require.NoError(t, err, "GetOrderHistory must not error")
			slices.SortFunc(got, func(a, b order.Detail) int { return strings.Compare(a.OrderID, b.OrderID) })
			return got
		}
		onePage := history(map[string]string{"": page("", orders...)})
		require.Len(t, onePage, 4, "GetOrderHistory must return the orders listed on one page")
		paged := map[string]string{
			"":                   page("gqNrZXm-Q2xvc2VkNQ", orders[0:2]...),
			"gqNrZXm-Q2xvc2VkNQ": page("gqNrZXm-Q2xvc2VkNg", orders[2]),
			"gqNrZXm-Q2xvc2VkNg": page("", orders[3]),
		}
		assert.Equal(t, onePage, history(paged), "GetOrderHistory should return the orders of single-order pages")
		paged["gqNrZXm-Q2xvc2VkNg"] = page("gqNrZXm-Q2xvc2VkNg", orders[3])
		assert.Equal(t, onePage, history(paged), "GetOrderHistory should return the orders of a last page repeating its cursor")
	})

	at := time.UnixMilli(1791518400000).Add
	event := func(n int, kind, body string) string {
		return futuresHistoryElement("ev-"+strconv.Itoa(n)+"-"+kind, at(time.Duration(n)*time.Minute), kind, body)
	}
	id := func(n int) string { return "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4" + strconv.Itoa(n) }
	history := func(t *testing.T, orders, triggers *historyListing) order.FilteredOrders {
		t.Helper()
		ex := newFuturesHistoryExchange(t, orders, triggers)
		got, err := ex.GetOrderHistory(boundedContext(t), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType, StartTime: at(0), EndTime: at(time.Hour)})
		require.NoError(t, err, "GetOrderHistory must not error")
		return got
	}

	t.Run("futures order events", func(t *testing.T) {
		t.Parallel()
		events := make([]string, 0, 4)
		for n := range 4 {
			o := futuresHistoryOrderJSON(id(n), "gct-limit-"+strconv.Itoa(n), "Buy", "Limit", "0.5", "0", at(time.Duration(n)*time.Minute), at(time.Duration(n)*time.Minute))
			events = append(events, event(n, "OrderPlaced", `{"order":`+o+`,"reason":"new_user_order","reducedQuantity":""}`))
		}
		onePage := history(t, newHistoryListing(events), newHistoryListing([]string{}))
		require.Len(t, onePage, 4, "GetOrderHistory must return the orders listed on one page")
		assert.Equal(t, onePage, history(t, newHistoryListing(events[0:2], events[2:3], events[3:]), newHistoryListing([]string{})), "GetOrderHistory should return the orders of single-order pages")
	})

	t.Run("futures trigger events", func(t *testing.T) {
		t.Parallel()
		events := make([]string, 0, 4)
		for n := range 4 {
			trigger := futuresHistoryTriggerJSON(id(n), "PF_XBTUSD", "gct-stop-"+strconv.Itoa(n), "0.5", at(time.Duration(n)*time.Minute), at(time.Duration(n)*time.Minute))
			events = append(events, event(n, "OrderTriggerPlaced", `{"order":`+trigger+`,"reason":"new_user_order"}`))
		}
		onePage := history(t, newHistoryListing([]string{}), newHistoryListing(events))
		require.Len(t, onePage, 4, "GetOrderHistory must return the trigger orders listed on one page")
		assert.Equal(t, onePage, history(t, newHistoryListing([]string{}), newHistoryListing(events[0:2], events[2:3], events[3:])), "GetOrderHistory should return the trigger orders of single-order pages")
	})
}

func TestFuturesOrderHistory(t *testing.T) {
	t.Parallel()
	_, err := e.futuresOrderHistory(t.Context(), time.Date(2026, 10, 9, 1, 0, 0, 0, time.UTC), time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC))
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "futuresOrderHistory must reject a window ending before it starts")
	ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "/api/history/v3/orders", r.URL.Path, "futuresOrderHistory should list order events")
		assert.Equal(t, "before=1791507600000&since=1791504000000&sort=asc", r.URL.RawQuery, "futuresOrderHistory should list the window's events oldest first")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"status":"unauthorized","reason":"You are not authorized to access this endpoint."}`))
	})
	_, err = ex.futuresOrderHistory(t.Context(), time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 9, 1, 0, 0, 0, time.UTC))
	assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "futuresOrderHistory should return Get order events' error")

	var mu sync.Mutex
	var paths []string
	ex = newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		paths = append(paths, r.URL.Path)
		mu.Unlock()
		assert.Equal(t, "before=1791507600000&since=1791504000000&sort=asc", r.URL.RawQuery, "futuresOrderHistory should list the window's events oldest first")
		if r.URL.Path == "/api/history/v3/orders" {
			_, _ = w.Write([]byte(futuresHistoryPage("")))
			return
		}
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"status":"unauthorized","reason":"You are not authorized to access this endpoint."}`))
	})
	_, err = ex.futuresOrderHistory(boundedContext(t), time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 9, 1, 0, 0, 0, time.UTC))
	assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "futuresOrderHistory should return Get trigger events' error")
	mu.Lock()
	assert.Equal(t, []string{"/api/history/v3/orders", "/api/history/v3/triggers"}, paths, "futuresOrderHistory should list the window's trigger events after its order events")
	mu.Unlock()
}

// newFuturesHistoryExchange returns an exchange named after the test whose order and trigger events are the listings
// orders and triggers
func newFuturesHistoryExchange(t *testing.T, orders, triggers *historyListing) *Exchange {
	t.Helper()
	return newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/history/v3/orders":
			orders.serve(w, r)
		case "/api/history/v3/triggers":
			triggers.serve(w, r)
		default:
			assert.Failf(t, "only the order and trigger events endpoints should be called", "%s", r.URL.Path)
		}
	})
}

// futuresHistoryTriggerJSON returns a reduce-only sell stop, triggered below 80500 by the mark price for a limit order
// at 80000, as trigger events report it
func futuresHistoryTriggerJSON(id, tradeable, clientID, quantity string, placed, updated time.Time) string {
	return `{"uid":"` + id + `","accountId":4815162342,"accountUid":"` + futuresHistoryTestAccount + `","tradeable":"` + tradeable + `","direction":"Sell","quantity":"` + quantity +
		`","timestamp":` + strconv.FormatInt(placed.UnixMilli(), 10) + `,"limitPrice":"80000","orderType":"Limit","clientId":"` + clientID +
		`","reduceOnly":true,"lastUpdateTimestamp":` + strconv.FormatInt(updated.UnixMilli(), 10) +
		`,"triggerOptions":{"triggerPrice":"80500","triggerSignal":"MarkPrice","triggerSide":"Below","trailingStopOptions":{"maxDeviation":"0","unit":"Percent"},` +
		`"limitPriceOffset":{"priceOffset":"0","unit":"QuoteCurrency"}}}`
}

// futuresHistoryEntries returns a history's entries in the order its IDs list them, as its callers read them. It leaves
// out entries held under IDs the history does not list, which each test checks apart
func futuresHistoryEntries(orders *futuresHistoryOrders) []futuresHistoryEntry {
	entries := make([]futuresHistoryEntry, len(orders.ids))
	for i, id := range orders.ids {
		entries[i] = orders.byID[id]
	}
	return entries
}

type futuresHistoryWindow struct {
	start, end time.Time
}

func futuresHistoryWindowQuery(start, end time.Time, token string) string {
	v := url.Values{"sort": {"asc"}}
	if !start.IsZero() {
		v.Set("since", strconv.FormatInt(start.UnixMilli(), 10))
	}
	if !end.IsZero() {
		v.Set("before", strconv.FormatInt(end.UnixMilli(), 10))
	}
	if token != "" {
		v.Set("continuation_token", token)
	}
	return v.Encode()
}

func TestFuturesOrderEventsHistory(t *testing.T) {
	t.Parallel()

	t.Run("recorded window", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		recordedStart, recordedEnd := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 9, 1, 0, 0, 0, time.UTC)
		// A request the recordings do not hold ends the test binary, so the requests, a later page's included, are checked
		// against a local server first
		local := newHistoryListing([]string{}, []string{})
		_, err := newFuturesHistoryExchange(t, local, newHistoryListing([]string{})).futuresOrderEventsHistory(boundedContext(t), recordedStart, recordedEnd)
		require.NoError(t, err, "futuresOrderEventsHistory must not error listing a local window")
		require.Equal(t, []string{futuresHistoryWindowQuery(recordedStart, recordedEnd, ""), futuresHistoryWindowQuery(recordedStart, recordedEnd, "page2")}, local.queries(), "futuresOrderEventsHistory must list each page of the window's order events oldest first, as the recorded window was requested")
		got, err := e.futuresOrderEventsHistory(boundedContext(t), recordedStart, recordedEnd)
		require.NoError(t, err, "futuresOrderEventsHistory must not error")
		require.NotNil(t, got, "futuresOrderEventsHistory must return the window's orders")
		if !mockTests || e.HTTPRecording {
			assert.Len(t, got.byID, len(got.ids), "futuresOrderEventsHistory should list each order it holds once")
			for _, entry := range futuresHistoryEntries(got) {
				assert.NotNil(t, entry.detail, "futuresOrderEventsHistory should hold each order it lists")
			}
			return
		}
		// The recorded events also hold an order Kraken could not find and a rejected edit, neither of which is listed
		exp := []futuresHistoryEntry{
			{
				detail: &order.Detail{
					Exchange:        e.Name,
					AssetType:       asset.Futures,
					OrderID:         "7a1b2c3d-4e5f-4a6b-9c7d-8e9f0a1b2c3d",
					ClientOrderID:   "gct-order-1",
					Pair:            futuresTestPair,
					Side:            order.Buy,
					Type:            order.Limit,
					TimeInForce:     order.PostOnly,
					Status:          order.Open,
					Price:           81050,
					Amount:          0.4,
					RemainingAmount: 0.4,
					Date:            time.UnixMilli(1791504010000),
					LastUpdated:     time.UnixMilli(1791504020000),
				},
				eventTime: time.UnixMilli(1791504020000),
			},
			{
				detail: &order.Detail{
					Exchange:        e.Name,
					AssetType:       asset.Futures,
					OrderID:         "a2f0c1d2-3e4f-4a5b-8c6d-7e8f9a0b1c3e",
					ClientOrderID:   "gct-history-3",
					Pair:            futuresTestPair,
					Side:            order.Sell,
					Type:            order.Limit,
					TimeInForce:     order.PostOnly,
					Status:          order.Rejected,
					ReduceOnly:      true,
					Price:           81700,
					Amount:          0.75,
					RemainingAmount: 0.75,
					Date:            time.UnixMilli(1791504090000),
					LastUpdated:     time.UnixMilli(1791504090001),
				},
				eventTime: time.UnixMilli(1791504090001),
			},
			{detail: new(ordersFuturesUnlistedDetail(e.Name)), eventTime: time.UnixMilli(1791504095000)},
			{
				detail: &order.Detail{
					Exchange:        e.Name,
					AssetType:       asset.Futures,
					OrderID:         "44e6100d-b5b9-4b44-9b1b-adf08794d53f",
					ClientOrderID:   "gct-history-2",
					Pair:            futuresTestPair,
					Side:            order.Sell,
					Type:            order.Limit,
					Status:          order.PartiallyFilled,
					ReduceOnly:      true,
					Price:           81950,
					Amount:          1.5,
					ExecutedAmount:  0.25,
					RemainingAmount: 1.25,
					Date:            time.UnixMilli(1791504100000),
					LastUpdated:     time.UnixMilli(1791504160000),
				},
				eventTime: time.UnixMilli(1791504160000),
			},
		}
		assert.Equal(t, []string{"7a1b2c3d-4e5f-4a6b-9c7d-8e9f0a1b2c3d", "a2f0c1d2-3e4f-4a5b-8c6d-7e8f9a0b1c3e", "a0a9cb93-9edd-4493-a0ab-ffc731aedff5", "44e6100d-b5b9-4b44-9b1b-adf08794d53f"}, got.ids, "futuresOrderEventsHistory should list the window's orders across both pages in the order they first appear")
		assert.Equal(t, exp, futuresHistoryEntries(got), "futuresOrderEventsHistory should hold each order as its last event left it")
		assert.Len(t, got.byID, len(got.ids), "futuresOrderEventsHistory should hold only the orders it lists")
	})

	start := time.UnixMilli(1791518400123)
	at := start.Add
	end := at(40 * time.Minute)
	const (
		firstID    = "0a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"
		secondID   = "1b2c3d4e-5f6a-4b7c-9d8e-0f1a2b3c4d5e"
		delistedID = "2c3d4e5f-6a7b-4c8d-ae9f-1a2b3c4d5e6f"
	)
	placedEvent := func(o string, when time.Time) string {
		return futuresHistoryElement("ev-"+strconv.FormatInt(when.UnixMilli(), 10), when, "OrderPlaced", `{"order":`+o+`,"reason":"new_user_order","reducedQuantity":""}`)
	}
	firstPlaced := futuresHistoryOrderJSON(firstID, "gct-events-1", "Buy", "Limit", "0.5", "0", at(time.Minute), at(time.Minute))
	firstFilled := futuresHistoryOrderJSON(firstID, "gct-events-1", "Buy", "Limit", "0.25", "0.25", at(time.Minute), at(3*time.Minute))
	secondPlaced := futuresHistoryOrderJSON(secondID, "gct-events-2", "Buy", "Limit", "1.5", "0", at(2*time.Minute), at(2*time.Minute))
	firstFillEvent := futuresHistoryElement("ev-fill", at(3*time.Minute), "OrderUpdated", `{"oldOrder":`+firstPlaced+`,"newOrder":`+firstFilled+`,"reason":"partial_fill","reducedQuantity":"0"}`)
	secondCancelEvent := futuresHistoryElement("ev-cancel", at(4*time.Minute), "OrderCancelled", `{"order":`+secondPlaced+`,"reason":"cancelled_by_user"}`)
	notFoundEvent := futuresHistoryElement("ev-not-found", at(150*time.Second), "OrderNotFound", `{"accountUid":"`+futuresHistoryTestAccount+`","orderId":"Uuid(uuid=`+secondID+`)"}`)
	delistedEvent := placedEvent(strings.Replace(futuresHistoryOrderJSON(delistedID, "gct-events-3", "Buy", "Limit", "2500", "0", at(165*time.Second), at(165*time.Second)), `"PF_XBTUSD"`, `"PF_ZORAUSD"`, 1), at(165*time.Second))
	undatedFillEvent := futuresHistoryElement("ev-undated", at(3*time.Minute), "OrderUpdated",
		`{"oldOrder":`+firstPlaced+`,"newOrder":`+futuresHistoryOrderJSON(firstID, "gct-events-1", "Buy", "Limit", "0.25", "0.25", time.UnixMilli(0), at(3*time.Minute))+`,"reason":"partial_fill","reducedQuantity":"0"}`)
	updatedEvent := func(id string, when time.Time, oldOrder, newOrder, reason string) string {
		return futuresHistoryElement("ev-"+strconv.FormatInt(when.UnixMilli(), 10)+"-"+id[:2], when, "OrderUpdated", `{"oldOrder":`+oldOrder+`,"newOrder":`+newOrder+`,"reason":"`+reason+`","reducedQuantity":"0"}`)
	}
	cancelledEvent := func(id string, when time.Time, o string) string {
		return futuresHistoryElement("ev-"+strconv.FormatInt(when.UnixMilli(), 10)+"-"+id[:2], when, "OrderCancelled", `{"order":`+o+`,"reason":"cancelled_by_user"}`)
	}
	// These orders' IDs sort apart from the order they first appear in, from when they were placed and from when their
	// last events happened
	const (
		placedFillsLaterID = "f0a1b2c3-d4e5-4f60-8172-a3b4c5d6e7f8"
		placedOnlyID       = "e1b2c3d4-e5f6-4a71-9283-b4c5d6e7f809"
		filledAtPlacingID  = "d2c3d4e5-f6a7-4b82-a394-c5d6e7f8091a"
		filledFromBeforeID = "c3d4e5f6-a7b8-4c93-b4a5-d6e7f8091a2b"
		cancelledOnlyID    = "b4e5f6a7-b8c9-4da4-85b6-e7f8091a2b3c"
		undatedFirstID     = "a5f6a7b8-c9da-4eb5-96c7-f8091a2b3c4d"
		listedTwiceID      = "96a7b8c9-daeb-4fc6-a7d8-091a2b3c4d5e"
	)
	placedFillsLater := futuresHistoryOrderJSON(placedFillsLaterID, "gct-events-a", "Buy", "Limit", "0.5", "0", at(time.Minute), at(time.Minute+time.Millisecond))
	placedOnly := futuresHistoryOrderJSON(placedOnlyID, "gct-events-b", "Buy", "Limit", "1", "0", at(90*time.Second), at(90*time.Second+time.Millisecond))
	filledAtPlacing := futuresHistoryOrderJSON(filledAtPlacingID, "gct-events-c", "Buy", "Limit", "2", "0", at(2*time.Minute), at(2*time.Minute))
	filledFromBefore := futuresHistoryOrderJSON(filledFromBeforeID, "gct-events-d", "Buy", "Limit", "0.75", "0", at(-30*time.Minute), at(-30*time.Minute))
	undatedFirst := futuresHistoryOrderJSON(undatedFirstID, "gct-events-f", "Buy", "Limit", "1", "0", at(-15*time.Minute), at(-15*time.Minute))
	listedTwice := placedEvent(futuresHistoryOrderJSON(listedTwiceID, "gct-events-g", "Buy", "Limit", "0.3", "0", at(450*time.Second), at(450*time.Second)), at(450*time.Second))
	sixPages := [][]string{
		{
			futuresHistoryElement("ev-not-found-early", at(30*time.Second), "OrderNotFound", `{"accountUid":"`+futuresHistoryTestAccount+`","orderId":"Uuid(uuid=`+secondID+`)"}`),
		},
		{
			placedEvent(strings.Replace(futuresHistoryOrderJSON(delistedID, "gct-events-3", "Buy", "Limit", "2500", "0", at(45*time.Second), at(45*time.Second)), `"PF_XBTUSD"`, `"PF_ZORAUSD"`, 1), at(45*time.Second)),
			placedEvent(placedFillsLater, at(time.Minute+time.Millisecond)), placedEvent(placedOnly, at(90*time.Second+time.Millisecond)), placedEvent(filledAtPlacing, at(2*time.Minute)),
		},
		{},
		{
			updatedEvent(filledAtPlacingID, at(2*time.Minute), filledAtPlacing, futuresHistoryOrderJSON(filledAtPlacingID, "gct-events-c", "Buy", "Limit", "1.5", "0.5", at(2*time.Minute), at(2*time.Minute)), "partial_fill"),
			updatedEvent(filledFromBeforeID, at(5*time.Minute), filledFromBefore, futuresHistoryOrderJSON(filledFromBeforeID, "gct-events-d", "Buy", "Limit", "0", "0.75", at(-30*time.Minute), at(5*time.Minute)), "full_fill"),
			cancelledEvent(cancelledOnlyID, at(6*time.Minute), futuresHistoryOrderJSON(cancelledOnlyID, "gct-events-e", "Buy", "Limit", "1", "0.5", at(-20*time.Minute), at(-10*time.Minute))),
			updatedEvent(undatedFirstID, at(7*time.Minute), undatedFirst, futuresHistoryOrderJSON(undatedFirstID, "gct-events-f", "Buy", "Limit", "1", "0", time.UnixMilli(0), at(7*time.Minute)), "edited_by_user"),
			listedTwice,
		},
		{listedTwice, cancelledEvent(undatedFirstID, at(8*time.Minute), futuresHistoryOrderJSON(undatedFirstID, "gct-events-f", "Buy", "Limit", "1", "0", at(-15*time.Minute), at(7*time.Minute)))},
		{updatedEvent(placedFillsLaterID, at(9*time.Minute), placedFillsLater, futuresHistoryOrderJSON(placedFillsLaterID, "gct-events-a", "Buy", "Limit", "0.25", "0.25", at(time.Minute), at(9*time.Minute)), "partial_fill")},
	}
	detail := func(exchangeName, id, clientID string, status order.Status, amount, executed float64, placed, updated time.Time) *order.Detail {
		return &order.Detail{
			Exchange:        exchangeName,
			AssetType:       asset.Futures,
			OrderID:         id,
			ClientOrderID:   clientID,
			Pair:            futuresTestPair,
			Side:            order.Buy,
			Type:            order.Limit,
			Status:          status,
			Price:           81450,
			Amount:          amount,
			ExecutedAmount:  executed,
			RemainingAmount: amount - executed,
			Date:            placed,
			LastUpdated:     updated,
		}
	}
	delistedDetail := func(exchangeName string, placed time.Time) *order.Detail {
		d := detail(exchangeName, delistedID, "gct-events-3", order.Open, 2500, 0, placed, placed)
		d.Pair = futuresUnlistedPair
		return d
	}
	const (
		iocID          = "87b8c9da-ebfc-4ad7-b8e9-1a2b3c4d5e6f"
		sellID         = "78c9daeb-fc0d-4be8-89fa-2b3c4d5e6f70"
		marketID       = "69daebfc-0d1e-4cf9-9a0b-3c4d5e6f7081"
		mostlyFilledID = "5aebfc0d-1e2f-4d0a-ab1c-4d5e6f708192"
	)
	iocPlaced := futuresHistoryOrderJSON(iocID, "gct-events-h", "Buy", "IoC", "2", "0", at(5*time.Minute), at(5*time.Minute))
	iocFilled := futuresHistoryOrderJSON(iocID, "gct-events-h", "Buy", "IoC", "1.5", "0.5", at(5*time.Minute), at(5*time.Minute))
	iocEvents := []string{
		futuresHistoryElement("ev-ioc-placed", at(5*time.Minute), "OrderPlaced", `{"order":`+iocPlaced+`,"reason":"new_user_order","reducedQuantity":""}`),
		futuresHistoryElement("ev-ioc-fill", at(5*time.Minute), "OrderUpdated", `{"oldOrder":`+iocPlaced+`,"newOrder":`+iocFilled+`,"reason":"partial_fill","reducedQuantity":"0"}`),
		futuresHistoryElement("ev-ioc-rejected", at(5*time.Minute), "OrderRejected", `{"order":`+iocFilled+`,"orderError":"ioc_would_enter_book","reason":"new_user_order"}`),
	}
	undatedLateFillEvent := futuresHistoryElement("ev-undated-late", at(3*time.Minute+time.Second), "OrderUpdated",
		`{"oldOrder":`+firstPlaced+`,"newOrder":`+futuresHistoryOrderJSON(firstID, "gct-events-1", "Buy", "Limit", "0.25", "0.25", time.UnixMilli(0), at(3*time.Minute))+`,"reason":"partial_fill","reducedQuantity":"0"}`)
	undatedCancelEvent := futuresHistoryElement("ev-undated-cancel", at(4*time.Minute), "OrderCancelled",
		`{"order":`+futuresHistoryOrderJSON(secondID, "gct-events-2", "Buy", "Limit", "1.5", "0", time.UnixMilli(0), at(2*time.Minute))+`,"reason":"cancelled_by_user"}`)
	sellPlacedEvent := placedEvent(futuresHistoryOrderJSON(sellID, "gct-events-i", "Sell", "Limit", "0.5", "0", at(time.Minute), at(time.Minute)), at(time.Minute))
	marketRejectedEvent := futuresHistoryElement("ev-market-rejected", at(2*time.Minute), "OrderRejected",
		`{"order":{"uid":"`+marketID+`","accountUid":"`+futuresHistoryTestAccount+`","tradeable":"PF_ETHUSD","direction":"Buy","quantity":"3","filled":"0","timestamp":`+
			strconv.FormatInt(at(2*time.Minute).UnixMilli(), 10)+`,"orderType":"Market","reduceOnly":false,"lastUpdateTimestamp":`+strconv.FormatInt(at(2*time.Minute).UnixMilli(), 10)+
			`},"orderError":"insufficient_available_funds","reason":"new_user_order"}`)
	mostlyFilledPlaced := futuresHistoryOrderJSON(mostlyFilledID, "gct-events-j", "Buy", "Limit", "2", "0", at(time.Minute), at(time.Minute))
	mostlyFilledEvents := []string{
		placedEvent(mostlyFilledPlaced, at(time.Minute)),
		updatedEvent(mostlyFilledID, at(3*time.Minute), mostlyFilledPlaced, futuresHistoryOrderJSON(mostlyFilledID, "gct-events-j", "Buy", "Limit", "0.5", "1.5", at(time.Minute), at(3*time.Minute)), "partial_fill"),
	}
	firstPlacedOnly := func(exchangeName string) []futuresHistoryEntry {
		return []futuresHistoryEntry{
			{detail: detail(exchangeName, firstID, "gct-events-1", order.Open, 0.5, 0, at(time.Minute), at(time.Minute)), eventTime: at(time.Minute)},
		}
	}
	firstFilledSecondPlaced := func(exchangeName string) []futuresHistoryEntry {
		return []futuresHistoryEntry{
			{detail: detail(exchangeName, firstID, "gct-events-1", order.PartiallyFilled, 0.5, 0.25, at(time.Minute), at(3*time.Minute)), eventTime: at(3 * time.Minute)},
			{detail: detail(exchangeName, secondID, "gct-events-2", order.Open, 1.5, 0, at(2*time.Minute), at(2*time.Minute)), eventTime: at(2 * time.Minute)},
		}
	}
	// Continuation tokens are base64, whose order is not that of what they encode, so a later page's can sort first
	const earlierToken, laterToken = "MTc5MTUwNDEzOTAwMC82MTcyNzE4NzcxNDg=", "MTc5MTUwNDE0MDAwMC82MTcyNzE4NzcxNDk="
	for _, tc := range []struct {
		name    string
		listing *historyListing
		window  futuresHistoryWindow
		ids     []string
		exp     func(exchangeName string) []futuresHistoryEntry
		errs    []error
		tokens  []string
	}{
		{
			name:    "orders across pages, each as its last event left it",
			listing: newHistoryListing([]string{placedEvent(firstPlaced, at(time.Minute)), placedEvent(secondPlaced, at(2*time.Minute)), notFoundEvent, delistedEvent}, []string{firstFillEvent, secondCancelEvent}),
			ids:     []string{firstID, secondID, delistedID},
			exp: func(exchangeName string) []futuresHistoryEntry {
				return []futuresHistoryEntry{
					{detail: detail(exchangeName, firstID, "gct-events-1", order.PartiallyFilled, 0.5, 0.25, at(time.Minute), at(3*time.Minute)), eventTime: at(3 * time.Minute)},
					{detail: detail(exchangeName, secondID, "gct-events-2", order.Cancelled, 1.5, 0, at(2*time.Minute), at(4*time.Minute)), eventTime: at(4 * time.Minute)},
					{detail: delistedDetail(exchangeName, at(165*time.Second)), eventTime: at(165 * time.Second)},
				}
			},
			tokens: []string{"", "page2"},
		},
		{
			name:    "an order whose event was logged after its last update",
			listing: newHistoryListing([]string{placedEvent(firstPlaced, at(time.Minute+time.Second))}),
			ids:     []string{firstID},
			exp: func(exchangeName string) []futuresHistoryEntry {
				return []futuresHistoryEntry{
					{detail: detail(exchangeName, firstID, "gct-events-1", order.Open, 0.5, 0, at(time.Minute), at(time.Minute)), eventTime: at(time.Minute + time.Second)},
				}
			},
			tokens: []string{""},
		},
		{
			name:    "an order whose last event carries no placement time",
			listing: newHistoryListing([]string{placedEvent(firstPlaced, at(time.Minute)), undatedFillEvent}),
			ids:     []string{firstID},
			exp: func(exchangeName string) []futuresHistoryEntry {
				return []futuresHistoryEntry{
					{detail: detail(exchangeName, firstID, "gct-events-1", order.PartiallyFilled, 0.5, 0.25, at(time.Minute), at(3*time.Minute)), eventTime: at(3 * time.Minute)},
				}
			},
			tokens: []string{""},
		},
		{
			name:    "an order updated since it was placed, whose last event carries no placement time",
			listing: newHistoryListing([]string{firstFillEvent, undatedLateFillEvent}),
			ids:     []string{firstID},
			exp: func(exchangeName string) []futuresHistoryEntry {
				return []futuresHistoryEntry{
					{detail: detail(exchangeName, firstID, "gct-events-1", order.PartiallyFilled, 0.5, 0.25, at(time.Minute), at(3*time.Minute)), eventTime: at(3*time.Minute + time.Second)},
				}
			},
			tokens: []string{""},
		},
		{
			name:    "a page repeating its continuation token",
			listing: &historyListing{pages: map[string]string{"": futuresHistoryPage("page2", placedEvent(firstPlaced, at(time.Minute))), "page2": futuresHistoryPage("page2", placedEvent(secondPlaced, at(2*time.Minute)))}},
			ids:     []string{firstID, secondID},
			exp: func(exchangeName string) []futuresHistoryEntry {
				return []futuresHistoryEntry{
					{detail: detail(exchangeName, firstID, "gct-events-1", order.Open, 0.5, 0, at(time.Minute), at(time.Minute)), eventTime: at(time.Minute)},
					{detail: detail(exchangeName, secondID, "gct-events-2", order.Open, 1.5, 0, at(2*time.Minute), at(2*time.Minute)), eventTime: at(2 * time.Minute)},
				}
			},
			tokens: []string{"", "page2"},
		},
		{
			name:    "an event that cannot be converted",
			listing: newHistoryListing([]string{placedEvent(strings.Replace(firstPlaced, `"orderType":"Limit"`, `"orderType":"Moon"`, 1), at(time.Minute))}),
			errs:    []error{errUnknownOrderType},
			tokens:  []string{""},
		},
		{
			name:    "orders across six pages, from a page holding none past an empty page, with an event on two pages",
			listing: newHistoryListing(sixPages...),
			ids:     []string{delistedID, placedFillsLaterID, placedOnlyID, filledAtPlacingID, filledFromBeforeID, cancelledOnlyID, undatedFirstID, listedTwiceID},
			exp: func(exchangeName string) []futuresHistoryEntry {
				return []futuresHistoryEntry{
					{detail: delistedDetail(exchangeName, at(45*time.Second)), eventTime: at(45 * time.Second)},
					{detail: detail(exchangeName, placedFillsLaterID, "gct-events-a", order.PartiallyFilled, 0.5, 0.25, at(time.Minute), at(9*time.Minute)), eventTime: at(9 * time.Minute)},
					{detail: detail(exchangeName, placedOnlyID, "gct-events-b", order.Open, 1, 0, at(90*time.Second), at(90*time.Second+time.Millisecond)), eventTime: at(90*time.Second + time.Millisecond)},
					{detail: detail(exchangeName, filledAtPlacingID, "gct-events-c", order.PartiallyFilled, 2, 0.5, at(2*time.Minute), at(2*time.Minute)), eventTime: at(2 * time.Minute)},
					{detail: detail(exchangeName, filledFromBeforeID, "gct-events-d", order.Filled, 0.75, 0.75, at(-30*time.Minute), at(5*time.Minute)), eventTime: at(5 * time.Minute)},
					{detail: detail(exchangeName, cancelledOnlyID, "gct-events-e", order.PartiallyFilledCancelled, 1.5, 0.5, at(-20*time.Minute), at(6*time.Minute)), eventTime: at(6 * time.Minute)},
					{detail: detail(exchangeName, undatedFirstID, "gct-events-f", order.Cancelled, 1, 0, at(-15*time.Minute), at(8*time.Minute)), eventTime: at(8 * time.Minute)},
					{detail: detail(exchangeName, listedTwiceID, "gct-events-g", order.Open, 0.3, 0, at(450*time.Second), at(450*time.Second)), eventTime: at(450 * time.Second)},
				}
			},
			tokens: []string{"", "page2", "page3", "page4", "page5", "page6"},
		},
		{
			name:    "a later page that cannot be read",
			listing: &historyListing{pages: map[string]string{"": futuresHistoryPage("page2", placedEvent(firstPlaced, at(time.Minute)))}},
			errs:    []error{request.ErrAuthRequestFailed, errAPIResponse},
			tokens:  []string{"", "page2"},
		},
		{
			name:    "an event that cannot be converted after one that can",
			listing: newHistoryListing([]string{placedEvent(firstPlaced, at(time.Minute)), placedEvent(strings.Replace(secondPlaced, `"direction":"Buy"`, `"direction":"Sideways"`, 1), at(2*time.Minute))}),
			errs:    []error{order.ErrSideIsInvalid},
			tokens:  []string{""},
		},
		{
			name:    "no order events",
			listing: newHistoryListing([]string{}),
			exp:     func(string) []futuresHistoryEntry { return []futuresHistoryEntry{} },
			tokens:  []string{""},
		},
		{
			name:    "a window with no end",
			listing: newHistoryListing([]string{placedEvent(firstPlaced, at(time.Minute))}),
			window:  futuresHistoryWindow{start: start},
			ids:     []string{firstID},
			exp:     firstPlacedOnly,
			tokens:  []string{""},
		},
		{
			name:    "a window with no end, across pages",
			listing: newHistoryListing([]string{placedEvent(firstPlaced, at(time.Minute))}, []string{placedEvent(secondPlaced, at(2*time.Minute)), firstFillEvent}),
			window:  futuresHistoryWindow{start: start},
			ids:     []string{firstID, secondID},
			exp:     firstFilledSecondPlaced,
			tokens:  []string{"", "page2"},
		},
		{
			name:    "a window with no start, across pages",
			listing: newHistoryListing([]string{placedEvent(firstPlaced, at(time.Minute))}, []string{placedEvent(secondPlaced, at(2*time.Minute)), firstFillEvent}),
			window:  futuresHistoryWindow{end: end},
			ids:     []string{firstID, secondID},
			exp:     firstFilledSecondPlaced,
			tokens:  []string{"", "page2"},
		},
		{
			name:    "a window starting after it ends",
			listing: newHistoryListing([]string{placedEvent(firstPlaced, at(time.Minute))}),
			window:  futuresHistoryWindow{start: end, end: start},
			errs:    []error{common.ErrStartAfterEnd},
		},
		{
			name:    "an immediate or cancel order filled in part as it was placed, its rest rejected in the same millisecond",
			listing: newHistoryListing(iocEvents),
			ids:     []string{iocID},
			exp: func(exchangeName string) []futuresHistoryEntry {
				d := detail(exchangeName, iocID, "gct-events-h", order.PartiallyFilledCancelled, 2, 0.5, at(5*time.Minute), at(5*time.Minute))
				d.TimeInForce = order.ImmediateOrCancel
				return []futuresHistoryEntry{{detail: d, eventTime: at(5 * time.Minute)}}
			},
			tokens: []string{""},
		},
		{
			name:    "orders across pages of one event each",
			listing: newHistoryListing([]string{placedEvent(firstPlaced, at(time.Minute))}, []string{placedEvent(secondPlaced, at(2*time.Minute))}, []string{firstFillEvent}),
			ids:     []string{firstID, secondID},
			exp:     firstFilledSecondPlaced,
			tokens:  []string{"", "page2", "page3"},
		},
		{
			name:    "an event that cannot be converted on a later page",
			listing: newHistoryListing([]string{placedEvent(firstPlaced, at(time.Minute))}, []string{placedEvent(strings.Replace(secondPlaced, `"direction":"Buy"`, `"direction":"Sideways"`, 1), at(2*time.Minute))}),
			errs:    []error{order.ErrSideIsInvalid},
			tokens:  []string{"", "page2"},
		},
		{
			name:    "events carrying no placement time on a later page, one logged after its order's last update",
			listing: newHistoryListing([]string{placedEvent(firstPlaced, at(time.Minute)), placedEvent(secondPlaced, at(2*time.Minute))}, []string{undatedLateFillEvent, undatedCancelEvent}),
			ids:     []string{firstID, secondID},
			exp: func(exchangeName string) []futuresHistoryEntry {
				return []futuresHistoryEntry{
					{detail: detail(exchangeName, firstID, "gct-events-1", order.PartiallyFilled, 0.5, 0.25, at(time.Minute), at(3*time.Minute)), eventTime: at(3*time.Minute + time.Second)},
					{detail: detail(exchangeName, secondID, "gct-events-2", order.Cancelled, 1.5, 0, at(2*time.Minute), at(4*time.Minute)), eventTime: at(4 * time.Minute)},
				}
			},
			tokens: []string{"", "page2"},
		},
		{
			name:    "orders on two markets and both sides, one a rejected market order with no client order ID or limit price",
			listing: newHistoryListing([]string{sellPlacedEvent, marketRejectedEvent}),
			ids:     []string{sellID, marketID},
			exp: func(exchangeName string) []futuresHistoryEntry {
				sell := detail(exchangeName, sellID, "gct-events-i", order.Open, 0.5, 0, at(time.Minute), at(time.Minute))
				sell.Side = order.Sell
				market := detail(exchangeName, marketID, "", order.Rejected, 3, 0, at(2*time.Minute), at(2*time.Minute))
				market.Pair, market.Type, market.Price = currency.NewPairWithDelimiter("PF", "ETHUSD", currency.UnderscoreDelimiter), order.Market, 0
				return []futuresHistoryEntry{{detail: sell, eventTime: at(time.Minute)}, {detail: market, eventTime: at(2 * time.Minute)}}
			},
			tokens: []string{""},
		},
		{
			name:    "an empty page repeating its continuation token",
			listing: &historyListing{pages: map[string]string{"": futuresHistoryPage("page2", placedEvent(firstPlaced, at(time.Minute))), "page2": futuresHistoryPage("page2")}},
			ids:     []string{firstID},
			exp:     firstPlacedOnly,
			tokens:  []string{"", "page2"},
		},
		{
			name:    "a page of several events repeating its continuation token",
			listing: &historyListing{pages: map[string]string{"": futuresHistoryPage("page2", placedEvent(firstPlaced, at(time.Minute))), "page2": futuresHistoryPage("page2", placedEvent(secondPlaced, at(2*time.Minute)), firstFillEvent)}},
			ids:     []string{firstID, secondID},
			exp:     firstFilledSecondPlaced,
			tokens:  []string{"", "page2"},
		},
		{
			name:    "pages continued by a token a query escapes",
			listing: &historyListing{pages: map[string]string{"": futuresHistoryPage("cGFn+ZTI/w==", placedEvent(firstPlaced, at(time.Minute))), "cGFn+ZTI/w==": futuresHistoryPage("", placedEvent(secondPlaced, at(2*time.Minute)), firstFillEvent)}},
			ids:     []string{firstID, secondID},
			exp:     firstFilledSecondPlaced,
			tokens:  []string{"", "cGFn+ZTI/w=="},
		},
		{
			name:    "an order filled for the most part",
			listing: newHistoryListing(mostlyFilledEvents),
			ids:     []string{mostlyFilledID},
			exp: func(exchangeName string) []futuresHistoryEntry {
				return []futuresHistoryEntry{
					{detail: detail(exchangeName, mostlyFilledID, "gct-events-j", order.PartiallyFilled, 2, 1.5, at(time.Minute), at(3*time.Minute)), eventTime: at(3 * time.Minute)},
				}
			},
			tokens: []string{""},
		},
		{
			name: "orders across pages reached by a continuation token sorting before the previous one",
			listing: &historyListing{pages: map[string]string{
				"":           futuresHistoryPage(earlierToken, placedEvent(firstPlaced, at(time.Minute))),
				earlierToken: futuresHistoryPage(laterToken, placedEvent(secondPlaced, at(2*time.Minute))),
				laterToken:   futuresHistoryPage("", firstFillEvent),
			}},
			ids:    []string{firstID, secondID},
			exp:    firstFilledSecondPlaced,
			tokens: []string{"", earlierToken, laterToken},
		},
		{
			name: "orders with no client order ID",
			listing: newHistoryListing([]string{
				placedEvent(futuresHistoryOrderJSON(firstID, "", "Buy", "Limit", "0.5", "0", at(time.Minute), at(time.Minute)), at(time.Minute)),
				placedEvent(futuresHistoryOrderJSON(secondID, "", "Buy", "Limit", "1.5", "0", at(2*time.Minute), at(2*time.Minute)), at(2*time.Minute)),
			}),
			ids: []string{firstID, secondID},
			exp: func(exchangeName string) []futuresHistoryEntry {
				return []futuresHistoryEntry{
					{detail: detail(exchangeName, firstID, "", order.Open, 0.5, 0, at(time.Minute), at(time.Minute)), eventTime: at(time.Minute)},
					{detail: detail(exchangeName, secondID, "", order.Open, 1.5, 0, at(2*time.Minute), at(2*time.Minute)), eventTime: at(2 * time.Minute)},
				}
			},
			tokens: []string{""},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			window := cmp.Or(tc.window, futuresHistoryWindow{start, end})
			ex := newFuturesHistoryExchange(t, tc.listing, newHistoryListing([]string{}))
			got, err := ex.futuresOrderEventsHistory(boundedContext(t), window.start, window.end)
			queries := make([]string, len(tc.tokens))
			for i, token := range tc.tokens {
				queries[i] = futuresHistoryWindowQuery(window.start, window.end, token)
			}
			assert.Equal(t, queries, tc.listing.queries(), "futuresOrderEventsHistory should list the window's order events oldest first, page by page")
			if len(tc.errs) != 0 {
				for _, want := range tc.errs {
					assert.ErrorIs(t, err, want, "futuresOrderEventsHistory should return the expected error")
				}
				assert.Nil(t, got, "futuresOrderEventsHistory should return no orders with an error")
				return
			}
			require.NoError(t, err, "futuresOrderEventsHistory must not error")
			require.NotNil(t, got, "futuresOrderEventsHistory must return the window's orders")
			assert.Equal(t, tc.ids, got.ids, "futuresOrderEventsHistory should list each order once, in the order it first appears")
			assert.Equal(t, tc.exp(ex.Name), futuresHistoryEntries(got), "futuresOrderEventsHistory should hold each order as its last event left it")
			assert.Len(t, got.byID, len(got.ids), "futuresOrderEventsHistory should hold only the orders it lists")
		})
	}

	t.Run("order events that cannot be read", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/api/history/v3/orders", r.URL.Path, "futuresOrderEventsHistory should list order events")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"status":"unauthorized","reason":"You are not authorized to access this endpoint."}`))
		})
		got, err := ex.futuresOrderEventsHistory(boundedContext(t), start, end)
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "futuresOrderEventsHistory should return Get order events' error")
		assert.ErrorIs(t, err, errAPIResponse, "futuresOrderEventsHistory should return the error Kraken replied with")
		assert.Nil(t, got, "futuresOrderEventsHistory should return no orders when the order events cannot be read")
	})

	t.Run("a cancelled context", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesHistoryExchange(t, newHistoryListing([]string{placedEvent(firstPlaced, at(time.Minute))}), newHistoryListing([]string{}))
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		got, err := ex.futuresOrderEventsHistory(ctx, start, end)
		assert.ErrorIs(t, err, context.Canceled, "futuresOrderEventsHistory should return the context's error")
		assert.Nil(t, got, "futuresOrderEventsHistory should return no orders when its context is cancelled")
	})
}

func TestFuturesTriggerEventsHistory(t *testing.T) {
	t.Parallel()

	t.Run("recorded window", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		recordedStart, recordedEnd := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 9, 1, 0, 0, 0, time.UTC)
		// A request the recordings do not hold ends the test binary, so the requests, a later page's included, are checked
		// against a local server first
		local := newHistoryListing([]string{}, []string{})
		_, err := newFuturesHistoryExchange(t, newHistoryListing([]string{}), local).futuresTriggerEventsHistory(boundedContext(t), recordedStart, recordedEnd)
		require.NoError(t, err, "futuresTriggerEventsHistory must not error listing a local window")
		require.Equal(t, []string{futuresHistoryWindowQuery(recordedStart, recordedEnd, ""), futuresHistoryWindowQuery(recordedStart, recordedEnd, "page2")}, local.queries(), "futuresTriggerEventsHistory must list each page of the window's trigger events oldest first, as the recorded window was requested")
		got, err := e.futuresTriggerEventsHistory(boundedContext(t), recordedStart, recordedEnd)
		require.NoError(t, err, "futuresTriggerEventsHistory must not error")
		require.NotNil(t, got, "futuresTriggerEventsHistory must return the window's trigger orders")
		for _, entry := range futuresHistoryEntries(got) {
			assert.NotNil(t, entry.detail, "futuresTriggerEventsHistory should hold each trigger order it lists")
		}
		if mockTests && !e.HTTPRecording {
			assert.Empty(t, got.ids, "futuresTriggerEventsHistory should list no trigger orders for a window with no trigger events")
			assert.Empty(t, got.byID, "futuresTriggerEventsHistory should hold no trigger orders for a window with no trigger events")
		}
	})

	start := time.UnixMilli(1791518400123)
	at := start.Add
	end := at(40 * time.Minute)
	const (
		firstID     = "3d4e5f6a-7b8c-4d9e-bfa0-2b3c4d5e6f70"
		triggeredID = "4e5f6a7b-8c9d-4eaf-80b1-3c4d5e6f7081"
		cancelledID = "5f6a7b8c-9dae-4fb0-91c2-4d5e6f708192"
		delistedID  = "6a7b8c9d-aebf-40c1-a2d3-5e6f708192a3"
	)
	event := func(kind string, when time.Time, body string) string {
		return futuresHistoryElement("ev-"+strconv.FormatInt(when.UnixMilli(), 10)+"-"+kind, when, kind, body)
	}
	placedEvent := func(trigger string, when time.Time) string {
		return event("OrderTriggerPlaced", when, `{"order":`+trigger+`,"reason":"new_user_order"}`)
	}
	firstPlaced := futuresHistoryTriggerJSON(firstID, "PF_XBTUSD", "gct-trigger-1", "0.5", at(time.Minute), at(time.Minute))
	firstEdited := futuresHistoryTriggerJSON(firstID, "PF_XBTUSD", "gct-trigger-1", "0.25", at(time.Minute), at(4*time.Minute))
	triggeredPlaced := futuresHistoryTriggerJSON(triggeredID, "PF_XBTUSD", "gct-trigger-2", "0.5", at(2*time.Minute), at(2*time.Minute))
	cancelledPlaced := futuresHistoryTriggerJSON(cancelledID, "PF_XBTUSD", "gct-trigger-3", "0.75", at(5*time.Minute), at(5*time.Minute))
	pages := [][]string{
		{
			placedEvent(firstPlaced, at(time.Minute)),
			placedEvent(triggeredPlaced, at(2*time.Minute)),
			placedEvent(futuresHistoryTriggerJSON(delistedID, "PF_ZORAUSD", "gct-trigger-4", "2500", at(150*time.Second), at(150*time.Second)), at(150*time.Second)),
			event("OrderTriggerActivated", at(3*time.Minute), `{"order":`+triggeredPlaced+`}`),
		},
		{
			event("OrderTriggerUpdated", at(4*time.Minute), `{"oldOrderTrigger":`+firstPlaced+`,"newOrderTrigger":`+firstEdited+`,"reason":"edited_by_user"}`),
			event("OrderTriggerEditRejected", at(270*time.Second), `{"oldOrderTrigger":`+firstEdited+`,"attemptedOrderTrigger":`+firstPlaced+`,"reason":"edited_by_user","orderError":"invalid_price"}`),
			placedEvent(cancelledPlaced, at(5*time.Minute)),
			event("OrderTriggerCancelled", at(6*time.Minute), `{"order":`+cancelledPlaced+`,"reason":"cancelled_by_user"}`),
		},
	}
	// These trigger orders' IDs sort apart from the order they first appear in, from when they were placed and from when
	// their last events happened
	const (
		triggersLaterID    = "f1a2b3c4-d5e6-4f70-8192-a3b4c5d6e7f9"
		cancelledLaterID   = "e2b3c4d5-e6f7-4a81-92a3-b4c5d6e7f80a"
		editedLaterID      = "d3c4d5e6-f7a8-4b92-a3b4-c5d6e7f8091b"
		editedFromBeforeID = "c4d5e6f7-a8b9-4ca3-b4c5-d6e7f8091a2c"
		cancelledOnlyID    = "b5e6f7a8-b9ca-4db4-85c6-e7f8091a2b3d"
		listedTwiceID      = "a6f7a8b9-cadb-4ec5-96d7-f8091a2b3c4e"
		lastPageID         = "97a8b9ca-dbec-4fd6-a7e8-091a2b3c4d5f"
	)
	triggersLater := futuresHistoryTriggerJSON(triggersLaterID, "PF_XBTUSD", "gct-trigger-a", "0.5", at(time.Minute), at(time.Minute))
	cancelledLater := futuresHistoryTriggerJSON(cancelledLaterID, "PF_XBTUSD", "gct-trigger-b", "1", at(90*time.Second), at(90*time.Second))
	editedLater := futuresHistoryTriggerJSON(editedLaterID, "PF_XBTUSD", "gct-trigger-c", "0.5", at(2*time.Minute), at(2*time.Minute))
	edited := strings.NewReplacer(`"clientId":"gct-trigger-c"`, `"clientId":"gct-trigger-c-edited"`, `"limitPrice":"80000"`, `"limitPrice":"79800"`, `"triggerPrice":"80500"`, `"triggerPrice":"79900"`).
		Replace(futuresHistoryTriggerJSON(editedLaterID, "PF_XBTUSD", "gct-trigger-c", "0.4", at(2*time.Minute), at(3*time.Minute)))
	editedFromBefore := futuresHistoryTriggerJSON(editedFromBeforeID, "PF_XBTUSD", "gct-trigger-d", "1", at(-30*time.Minute), at(-30*time.Minute))
	listedTwice := placedEvent(futuresHistoryTriggerJSON(listedTwiceID, "PF_XBTUSD", "gct-trigger-f", "0.3", at(7*time.Minute), at(7*time.Minute)), at(7*time.Minute))
	sixPages := [][]string{
		{
			event("OrderTriggerEditRejected", at(30*time.Second), `{"oldOrderTrigger":`+editedFromBefore+`,"attemptedOrderTrigger":`+editedFromBefore+`,"reason":"edited_by_user","orderError":"invalid_price"}`),
		},
		{
			placedEvent(futuresHistoryTriggerJSON(delistedID, "PF_ZORAUSD", "gct-trigger-4", "2500", at(45*time.Second), at(45*time.Second)), at(45*time.Second)),
			placedEvent(triggersLater, at(time.Minute)), placedEvent(cancelledLater, at(90*time.Second)), placedEvent(editedLater, at(2*time.Minute)),
		},
		{},
		{
			event("OrderTriggerUpdated", at(3*time.Minute), `{"oldOrderTrigger":`+editedLater+`,"newOrderTrigger":`+edited+`,"reason":"edited_by_user"}`),
			event("OrderTriggerActivated", at(4*time.Minute), `{"order":`+triggersLater+`}`),
			event("OrderTriggerUpdated", at(5*time.Minute), `{"oldOrderTrigger":`+editedFromBefore+`,"newOrderTrigger":`+
				futuresHistoryTriggerJSON(editedFromBeforeID, "PF_XBTUSD", "gct-trigger-d", "0.75", at(-30*time.Minute), at(5*time.Minute))+`,"reason":"edited_by_user"}`),
			event("OrderTriggerCancelled", at(6*time.Minute), `{"order":`+futuresHistoryTriggerJSON(cancelledOnlyID, "PF_XBTUSD", "gct-trigger-e", "0.6", at(-20*time.Minute), at(-20*time.Minute))+`,"reason":"cancelled_by_user"}`),
			listedTwice,
		},
		{listedTwice, event("OrderTriggerCancelled", at(8*time.Minute), `{"order":`+cancelledLater+`,"reason":"cancelled_by_user"}`)},
		{placedEvent(futuresHistoryTriggerJSON(lastPageID, "PF_XBTUSD", "gct-trigger-g", "0.2", at(8*time.Minute), at(8*time.Minute)), at(8*time.Minute))},
	}
	detail := func(exchangeName, id, clientID string, status order.Status, amount float64, placed, updated time.Time) *order.Detail {
		return &order.Detail{
			Exchange:        exchangeName,
			AssetType:       asset.Futures,
			OrderID:         id,
			ClientOrderID:   clientID,
			Pair:            futuresTestPair,
			Side:            order.Sell,
			Status:          status,
			ReduceOnly:      true,
			Price:           80000,
			TriggerPrice:    80500,
			Amount:          amount,
			RemainingAmount: amount,
			Date:            placed,
			LastUpdated:     updated,
		}
	}
	delistedDetail := func(exchangeName string, placed time.Time) *order.Detail {
		d := detail(exchangeName, delistedID, "gct-trigger-4", order.Open, 2500, placed, placed)
		d.Pair = futuresUnlistedPair
		return d
	}
	const (
		buyStopID = "b8c9daeb-fc0d-4e1f-a2b3-c4d5e6f70819"
		ethStopID = "c9daebfc-0d1e-4f2a-b3c4-d5e6f708192a"
	)
	buyStop := strings.NewReplacer(`"direction":"Sell"`, `"direction":"Buy"`, `"triggerSide":"Below"`, `"triggerSide":"Above"`).
		Replace(futuresHistoryTriggerJSON(buyStopID, "PF_XBTUSD", "gct-trigger-h", "0.4", at(2*time.Minute), at(2*time.Minute)))
	ethStop := `{"uid":"` + ethStopID + `","accountId":4815162342,"accountUid":"` + futuresHistoryTestAccount + `","tradeable":"PF_ETHUSD","direction":"Buy","quantity":"0.5",` +
		`"orderType":"Market","reduceOnly":false,"lastUpdateTimestamp":` + strconv.FormatInt(at(2*time.Minute).UnixMilli(), 10) +
		`,"triggerOptions":{"triggerPrice":"2600","triggerSignal":"MarkPrice","triggerSide":"Above","trailingStopOptions":{"maxDeviation":"0","unit":"Percent"},` +
		`"limitPriceOffset":{"priceOffset":"0","unit":"QuoteCurrency"}}}`
	ethStopEdited := strings.NewReplacer(`"quantity":"0.5"`, `"quantity":"1"`, `"lastUpdateTimestamp":`+strconv.FormatInt(at(2*time.Minute).UnixMilli(), 10),
		`"lastUpdateTimestamp":`+strconv.FormatInt(at(3*time.Minute).UnixMilli(), 10)).Replace(ethStop)
	ethStopDetail := func(exchangeName string, status order.Status, amount float64, updated time.Time) *order.Detail {
		return &order.Detail{
			Exchange:        exchangeName,
			AssetType:       asset.Futures,
			OrderID:         ethStopID,
			Pair:            currency.NewPairWithDelimiter("PF", "ETHUSD", currency.UnderscoreDelimiter),
			Side:            order.Buy,
			Status:          status,
			TriggerPrice:    2600,
			Amount:          amount,
			RemainingAmount: amount,
			LastUpdated:     updated,
		}
	}
	// No edit changes the side or the reduce-only flag, but each is taken from the trigger order as the update left it
	firstEditedEverywhere := strings.NewReplacer(`"direction":"Sell"`, `"direction":"Buy"`, `"reduceOnly":true`, `"reduceOnly":false`).Replace(firstEdited)
	firstPlacedOnly := func(exchangeName string) []futuresHistoryEntry {
		return []futuresHistoryEntry{
			{detail: detail(exchangeName, firstID, "gct-trigger-1", order.Open, 0.5, at(time.Minute), at(time.Minute)), eventTime: at(time.Minute)},
		}
	}
	firstAndCancelledPlaced := func(exchangeName string) []futuresHistoryEntry {
		return []futuresHistoryEntry{
			{detail: detail(exchangeName, firstID, "gct-trigger-1", order.Open, 0.5, at(time.Minute), at(time.Minute)), eventTime: at(time.Minute)},
			{detail: detail(exchangeName, cancelledID, "gct-trigger-3", order.Open, 0.75, at(5*time.Minute), at(5*time.Minute)), eventTime: at(5 * time.Minute)},
		}
	}
	threePlaced := func(exchangeName string) []futuresHistoryEntry {
		return []futuresHistoryEntry{
			{detail: detail(exchangeName, firstID, "gct-trigger-1", order.Open, 0.5, at(time.Minute), at(time.Minute)), eventTime: at(time.Minute)},
			{detail: detail(exchangeName, triggeredID, "gct-trigger-2", order.Open, 0.5, at(2*time.Minute), at(2*time.Minute)), eventTime: at(2 * time.Minute)},
			{detail: detail(exchangeName, cancelledID, "gct-trigger-3", order.Open, 0.75, at(5*time.Minute), at(5*time.Minute)), eventTime: at(5 * time.Minute)},
		}
	}
	// Continuation tokens are base64, whose order is not that of what they encode, so a later page's can sort first
	const earlierToken, laterToken = "MTc5MTUwNDEzOTAwMC82MTcyNzE4NzcxNDg=", "MTc5MTUwNDE0MDAwMC82MTcyNzE4NzcxNDk="
	for _, tc := range []struct {
		name    string
		listing *historyListing
		window  futuresHistoryWindow
		ids     []string
		// activated holds the trigger orders seen to trigger, which may be held but must not be listed
		activated []string
		exp       func(exchangeName string) []futuresHistoryEntry
		errs      []error
		tokens    []string
	}{
		{
			name:      "trigger orders across pages, each as its last event left it, leaving out one that triggered",
			listing:   newHistoryListing(pages...),
			ids:       []string{firstID, delistedID, cancelledID},
			activated: []string{triggeredID},
			exp: func(exchangeName string) []futuresHistoryEntry {
				return []futuresHistoryEntry{
					{detail: detail(exchangeName, firstID, "gct-trigger-1", order.Open, 0.25, at(time.Minute), at(4*time.Minute)), eventTime: at(4 * time.Minute)},
					{detail: delistedDetail(exchangeName, at(150*time.Second)), eventTime: at(150 * time.Second)},
					{detail: detail(exchangeName, cancelledID, "gct-trigger-3", order.Cancelled, 0.75, at(5*time.Minute), at(6*time.Minute)), eventTime: at(6 * time.Minute)},
				}
			},
			tokens: []string{"", "page2"},
		},
		{
			name:    "a trigger order whose event was logged after its last update",
			listing: newHistoryListing([]string{placedEvent(firstPlaced, at(time.Minute+time.Second))}),
			ids:     []string{firstID},
			exp: func(exchangeName string) []futuresHistoryEntry {
				return []futuresHistoryEntry{
					{detail: detail(exchangeName, firstID, "gct-trigger-1", order.Open, 0.5, at(time.Minute), at(time.Minute)), eventTime: at(time.Minute + time.Second)},
				}
			},
			tokens: []string{""},
		},
		{
			name:    "a page repeating its continuation token",
			listing: &historyListing{pages: map[string]string{"": futuresHistoryPage("page2", pages[0][0]), "page2": futuresHistoryPage("page2", pages[1][2])}},
			ids:     []string{firstID, cancelledID},
			exp: func(exchangeName string) []futuresHistoryEntry {
				return []futuresHistoryEntry{
					{detail: detail(exchangeName, firstID, "gct-trigger-1", order.Open, 0.5, at(time.Minute), at(time.Minute)), eventTime: at(time.Minute)},
					{detail: detail(exchangeName, cancelledID, "gct-trigger-3", order.Open, 0.75, at(5*time.Minute), at(5*time.Minute)), eventTime: at(5 * time.Minute)},
				}
			},
			tokens: []string{"", "page2"},
		},
		{
			name:    "an event that cannot be converted",
			listing: newHistoryListing([]string{placedEvent(strings.Replace(firstPlaced, `"direction":"Sell"`, `"direction":"Sideways"`, 1), at(time.Minute))}),
			errs:    []error{order.ErrSideIsInvalid},
			tokens:  []string{""},
		},
		{
			name:      "trigger orders across six pages, from a page holding none past an empty page, with an event on two pages",
			listing:   newHistoryListing(sixPages...),
			ids:       []string{delistedID, cancelledLaterID, editedLaterID, editedFromBeforeID, cancelledOnlyID, listedTwiceID, lastPageID},
			activated: []string{triggersLaterID},
			exp: func(exchangeName string) []futuresHistoryEntry {
				editedDetail := detail(exchangeName, editedLaterID, "gct-trigger-c-edited", order.Open, 0.4, at(2*time.Minute), at(3*time.Minute))
				editedDetail.Price, editedDetail.TriggerPrice = 79800, 79900
				return []futuresHistoryEntry{
					{detail: delistedDetail(exchangeName, at(45*time.Second)), eventTime: at(45 * time.Second)},
					{detail: detail(exchangeName, cancelledLaterID, "gct-trigger-b", order.Cancelled, 1, at(90*time.Second), at(8*time.Minute)), eventTime: at(8 * time.Minute)},
					{detail: editedDetail, eventTime: at(3 * time.Minute)},
					{detail: detail(exchangeName, editedFromBeforeID, "gct-trigger-d", order.Open, 0.75, at(-30*time.Minute), at(5*time.Minute)), eventTime: at(5 * time.Minute)},
					{detail: detail(exchangeName, cancelledOnlyID, "gct-trigger-e", order.Cancelled, 0.6, at(-20*time.Minute), at(6*time.Minute)), eventTime: at(6 * time.Minute)},
					{detail: detail(exchangeName, listedTwiceID, "gct-trigger-f", order.Open, 0.3, at(7*time.Minute), at(7*time.Minute)), eventTime: at(7 * time.Minute)},
					{detail: detail(exchangeName, lastPageID, "gct-trigger-g", order.Open, 0.2, at(8*time.Minute), at(8*time.Minute)), eventTime: at(8 * time.Minute)},
				}
			},
			tokens: []string{"", "page2", "page3", "page4", "page5", "page6"},
		},
		{
			name:    "a later page that cannot be read",
			listing: &historyListing{pages: map[string]string{"": futuresHistoryPage("page2", pages[0][0])}},
			errs:    []error{request.ErrAuthRequestFailed, errAPIResponse},
			tokens:  []string{"", "page2"},
		},
		{
			name:    "an event naming no contract after one that can be converted",
			listing: newHistoryListing([]string{pages[0][0], placedEvent(strings.Replace(cancelledPlaced, `"tradeable":"PF_XBTUSD"`, `"tradeable":""`, 1), at(5*time.Minute))}),
			errs:    []error{currency.ErrSymbolStringEmpty},
			tokens:  []string{""},
		},
		{
			name:    "a window with no end",
			listing: newHistoryListing([]string{pages[0][0]}),
			window:  futuresHistoryWindow{start: start},
			ids:     []string{firstID},
			exp:     firstPlacedOnly,
			tokens:  []string{""},
		},
		{
			name:    "a window with no end, across pages",
			listing: newHistoryListing([]string{placedEvent(firstPlaced, at(time.Minute))}, []string{placedEvent(cancelledPlaced, at(5*time.Minute))}),
			window:  futuresHistoryWindow{start: start},
			ids:     []string{firstID, cancelledID},
			exp:     firstAndCancelledPlaced,
			tokens:  []string{"", "page2"},
		},
		{
			name:    "a window with no start, across pages",
			listing: newHistoryListing([]string{placedEvent(firstPlaced, at(time.Minute))}, []string{placedEvent(cancelledPlaced, at(5*time.Minute))}),
			window:  futuresHistoryWindow{end: end},
			ids:     []string{firstID, cancelledID},
			exp:     firstAndCancelledPlaced,
			tokens:  []string{"", "page2"},
		},
		{
			name:    "a window starting after it ends",
			listing: newHistoryListing([]string{placedEvent(firstPlaced, at(time.Minute))}),
			window:  futuresHistoryWindow{start: end, end: start},
			errs:    []error{common.ErrStartAfterEnd},
		},
		{
			name: "trigger orders activated after an edit or as buy stops, leaving one listed",
			listing: newHistoryListing([]string{
				placedEvent(firstPlaced, at(time.Minute)),
				placedEvent(buyStop, at(2*time.Minute)),
				event("OrderTriggerUpdated", at(4*time.Minute), `{"oldOrderTrigger":`+firstPlaced+`,"newOrderTrigger":`+firstEdited+`,"reason":"edited_by_user"}`),
				event("OrderTriggerActivated", at(270*time.Second), `{"order":`+firstEdited+`}`),
				placedEvent(cancelledPlaced, at(5*time.Minute)),
				event("OrderTriggerActivated", at(6*time.Minute), `{"order":`+buyStop+`}`),
			}),
			ids:       []string{cancelledID},
			activated: []string{firstID, buyStopID},
			exp: func(exchangeName string) []futuresHistoryEntry {
				return []futuresHistoryEntry{
					{detail: detail(exchangeName, cancelledID, "gct-trigger-3", order.Open, 0.75, at(5*time.Minute), at(5*time.Minute)), eventTime: at(5 * time.Minute)},
				}
			},
			tokens: []string{""},
		},
		{
			name:      "a trigger order activated on a page before an empty last page",
			listing:   newHistoryListing([]string{placedEvent(firstPlaced, at(time.Minute)), event("OrderTriggerActivated", at(3*time.Minute), `{"order":`+firstPlaced+`}`)}, []string{}),
			ids:       []string{},
			activated: []string{firstID},
			exp:       func(string) []futuresHistoryEntry { return []futuresHistoryEntry{} },
			tokens:    []string{"", "page2"},
		},
		{
			name:    "trigger orders across pages of one event each",
			listing: newHistoryListing([]string{placedEvent(firstPlaced, at(time.Minute))}, []string{placedEvent(triggeredPlaced, at(2*time.Minute))}, []string{placedEvent(cancelledPlaced, at(5*time.Minute))}),
			ids:     []string{firstID, triggeredID, cancelledID},
			exp:     threePlaced,
			tokens:  []string{"", "page2", "page3"},
		},
		{
			name: "an edit that cannot be converted on a later page",
			listing: newHistoryListing([]string{placedEvent(firstPlaced, at(time.Minute))}, []string{
				event("OrderTriggerUpdated", at(4*time.Minute), `{"oldOrderTrigger":`+firstPlaced+`,"newOrderTrigger":`+strings.Replace(firstEdited, `"direction":"Sell"`, `"direction":"Sideways"`, 1)+`,"reason":"edited_by_user"}`),
			}),
			errs:   []error{order.ErrSideIsInvalid},
			tokens: []string{"", "page2"},
		},
		{
			name:    "a trigger order placed and cancelled in the same millisecond",
			listing: newHistoryListing([]string{placedEvent(cancelledPlaced, at(5*time.Minute)), event("OrderTriggerCancelled", at(5*time.Minute), `{"order":`+cancelledPlaced+`,"reason":"cancelled_by_user"}`)}),
			ids:     []string{cancelledID},
			exp: func(exchangeName string) []futuresHistoryEntry {
				return []futuresHistoryEntry{
					{detail: detail(exchangeName, cancelledID, "gct-trigger-3", order.Cancelled, 0.75, at(5*time.Minute), at(5*time.Minute)), eventTime: at(5 * time.Minute)},
				}
			},
			tokens: []string{""},
		},
		{
			name:    "trigger orders on two markets and both sides, one a buy stop that is not reduce-only, with no client order ID, limit price or placement time",
			listing: newHistoryListing([]string{placedEvent(firstPlaced, at(time.Minute)), placedEvent(ethStop, at(2*time.Minute))}),
			ids:     []string{firstID, ethStopID},
			exp: func(exchangeName string) []futuresHistoryEntry {
				return []futuresHistoryEntry{
					{detail: detail(exchangeName, firstID, "gct-trigger-1", order.Open, 0.5, at(time.Minute), at(time.Minute)), eventTime: at(time.Minute)},
					{
						detail: &order.Detail{
							Exchange:        exchangeName,
							AssetType:       asset.Futures,
							OrderID:         ethStopID,
							Pair:            currency.NewPairWithDelimiter("PF", "ETHUSD", currency.UnderscoreDelimiter),
							Side:            order.Buy,
							Status:          order.Open,
							TriggerPrice:    2600,
							Amount:          0.5,
							RemainingAmount: 0.5,
							LastUpdated:     at(2 * time.Minute),
						},
						eventTime: at(2 * time.Minute),
					},
				}
			},
			tokens: []string{""},
		},
		{
			name:    "an empty page repeating its continuation token",
			listing: &historyListing{pages: map[string]string{"": futuresHistoryPage("page2", placedEvent(firstPlaced, at(time.Minute))), "page2": futuresHistoryPage("page2")}},
			ids:     []string{firstID},
			exp:     firstPlacedOnly,
			tokens:  []string{"", "page2"},
		},
		{
			name: "a page of several events repeating its continuation token",
			listing: &historyListing{pages: map[string]string{
				"":      futuresHistoryPage("page2", placedEvent(firstPlaced, at(time.Minute))),
				"page2": futuresHistoryPage("page2", placedEvent(triggeredPlaced, at(2*time.Minute)), placedEvent(cancelledPlaced, at(5*time.Minute))),
			}},
			ids:    []string{firstID, triggeredID, cancelledID},
			exp:    threePlaced,
			tokens: []string{"", "page2"},
		},
		{
			name:    "pages continued by a token a query escapes",
			listing: &historyListing{pages: map[string]string{"": futuresHistoryPage("cGFn+ZTI/w==", placedEvent(firstPlaced, at(time.Minute))), "cGFn+ZTI/w==": futuresHistoryPage("", placedEvent(cancelledPlaced, at(5*time.Minute)))}},
			ids:     []string{firstID, cancelledID},
			exp:     firstAndCancelledPlaced,
			tokens:  []string{"", "cGFn+ZTI/w=="},
		},
		{
			name: "a trigger order edited in its side, quantity and reduce-only flag, its edit logged after the update",
			listing: newHistoryListing([]string{
				placedEvent(firstPlaced, at(time.Minute)),
				event("OrderTriggerUpdated", at(4*time.Minute+time.Second), `{"oldOrderTrigger":`+firstPlaced+`,"newOrderTrigger":`+firstEditedEverywhere+`,"reason":"edited_by_user"}`),
			}),
			ids: []string{firstID},
			exp: func(exchangeName string) []futuresHistoryEntry {
				d := detail(exchangeName, firstID, "gct-trigger-1", order.Open, 0.25, at(time.Minute), at(4*time.Minute))
				d.Side, d.ReduceOnly = order.Buy, false
				return []futuresHistoryEntry{{detail: d, eventTime: at(4*time.Minute + time.Second)}}
			},
			tokens: []string{""},
		},
		{
			name: "trigger orders across pages reached by a continuation token sorting before the previous one",
			listing: &historyListing{pages: map[string]string{
				"":           futuresHistoryPage(earlierToken, placedEvent(firstPlaced, at(time.Minute))),
				earlierToken: futuresHistoryPage(laterToken, placedEvent(triggeredPlaced, at(2*time.Minute))),
				laterToken:   futuresHistoryPage("", placedEvent(cancelledPlaced, at(5*time.Minute))),
			}},
			ids:    []string{firstID, triggeredID, cancelledID},
			exp:    threePlaced,
			tokens: []string{"", earlierToken, laterToken},
		},
		{
			name:      "a buy stop that is not reduce-only, with no client order ID or limit price, triggered",
			listing:   newHistoryListing([]string{placedEvent(ethStop, at(2*time.Minute)), event("OrderTriggerActivated", at(3*time.Minute), `{"order":`+ethStop+`}`)}),
			ids:       []string{},
			activated: []string{ethStopID},
			exp:       func(string) []futuresHistoryEntry { return []futuresHistoryEntry{} },
			tokens:    []string{""},
		},
		{
			name: "a buy stop that is not reduce-only, with no client order ID or limit price, edited",
			listing: newHistoryListing([]string{
				placedEvent(ethStop, at(2*time.Minute)),
				event("OrderTriggerUpdated", at(3*time.Minute), `{"oldOrderTrigger":`+ethStop+`,"newOrderTrigger":`+ethStopEdited+`,"reason":"edited_by_user"}`),
			}),
			ids: []string{ethStopID},
			exp: func(exchangeName string) []futuresHistoryEntry {
				return []futuresHistoryEntry{{detail: ethStopDetail(exchangeName, order.Open, 1, at(3*time.Minute)), eventTime: at(3 * time.Minute)}}
			},
			tokens: []string{""},
		},
		{
			name:    "a buy stop that is not reduce-only, with no client order ID or limit price, cancelled",
			listing: newHistoryListing([]string{placedEvent(ethStop, at(2*time.Minute)), event("OrderTriggerCancelled", at(3*time.Minute), `{"order":`+ethStop+`,"reason":"cancelled_by_user"}`)}),
			ids:     []string{ethStopID},
			exp: func(exchangeName string) []futuresHistoryEntry {
				return []futuresHistoryEntry{{detail: ethStopDetail(exchangeName, order.Cancelled, 0.5, at(3*time.Minute)), eventTime: at(3 * time.Minute)}}
			},
			tokens: []string{""},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			window := cmp.Or(tc.window, futuresHistoryWindow{start, end})
			ex := newFuturesHistoryExchange(t, newHistoryListing([]string{}), tc.listing)
			got, err := ex.futuresTriggerEventsHistory(boundedContext(t), window.start, window.end)
			queries := make([]string, len(tc.tokens))
			for i, token := range tc.tokens {
				queries[i] = futuresHistoryWindowQuery(window.start, window.end, token)
			}
			assert.Equal(t, queries, tc.listing.queries(), "futuresTriggerEventsHistory should list the window's trigger events oldest first, page by page")
			if len(tc.errs) != 0 {
				for _, want := range tc.errs {
					assert.ErrorIs(t, err, want, "futuresTriggerEventsHistory should return the expected error")
				}
				assert.Nil(t, got, "futuresTriggerEventsHistory should return no trigger orders with an error")
				return
			}
			require.NoError(t, err, "futuresTriggerEventsHistory must not error")
			require.NotNil(t, got, "futuresTriggerEventsHistory must return the window's trigger orders")
			assert.Equal(t, tc.ids, got.ids, "futuresTriggerEventsHistory should list each trigger order that did not trigger once, in the order it first appears")
			assert.Equal(t, tc.exp(ex.Name), futuresHistoryEntries(got), "futuresTriggerEventsHistory should hold each trigger order as its last event left it")
			for id := range got.byID {
				assert.Truef(t, slices.Contains(tc.ids, id) || slices.Contains(tc.activated, id), "futuresTriggerEventsHistory should hold no trigger order %s that it neither lists nor saw trigger", id)
			}
		})
	}

	t.Run("trigger events that cannot be read", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			assert.Equal(t, "/api/history/v3/triggers", r.URL.Path, "futuresTriggerEventsHistory should list trigger events")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"status":"unauthorized","reason":"You are not authorized to access this endpoint."}`))
		})
		got, err := ex.futuresTriggerEventsHistory(boundedContext(t), start, end)
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "futuresTriggerEventsHistory should return Get trigger events' error")
		assert.ErrorIs(t, err, errAPIResponse, "futuresTriggerEventsHistory should return the error Kraken replied with")
		assert.Nil(t, got, "futuresTriggerEventsHistory should return no trigger orders when the trigger events cannot be read")
	})

	t.Run("a cancelled context", func(t *testing.T) {
		t.Parallel()
		ex := newFuturesHistoryExchange(t, newHistoryListing([]string{}), newHistoryListing([]string{placedEvent(firstPlaced, at(time.Minute))}))
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		got, err := ex.futuresTriggerEventsHistory(ctx, start, end)
		assert.ErrorIs(t, err, context.Canceled, "futuresTriggerEventsHistory should return the context's error")
		assert.Nil(t, got, "futuresTriggerEventsHistory should return no trigger orders when its context is cancelled")
	})
}

func TestFuturesHistoryEventOrder(t *testing.T) {
	t.Parallel()
	placed, updated := time.UnixMilli(1791504100000), time.UnixMilli(1791504160000)
	unfilled := FuturesHistoryOrder{
		UID:            "44e6100d-b5b9-4b44-9b1b-adf08794d53f",
		AccountUID:     futuresHistoryTestAccount,
		Tradeable:      "PF_XBTUSD",
		Direction:      "Sell",
		Quantity:       1.5,
		Timestamp:      types.Time(placed),
		LimitPrice:     81950,
		OrderType:      "Limit",
		ClientOrderID:  "gct-history-2",
		ReduceOnly:     true,
		LastUpdateTime: types.Time(placed),
	}
	partlyFilled := unfilled
	partlyFilled.Quantity, partlyFilled.FilledQuantity, partlyFilled.LastUpdateTime = 1.25, 0.25, types.Time(updated)
	filled := unfilled
	filled.Quantity, filled.FilledQuantity, filled.LastUpdateTime = 0, 1.5, types.Time(updated)
	placedPartlyFilled := partlyFilled
	placedPartlyFilled.ClientOrderID = ""
	// No edit changes all of these, but each is taken from the order as the update left it
	changed := FuturesHistoryOrder{
		UID:            "44e6100d-b5b9-4b44-9b1b-adf08794d53f",
		AccountUID:     futuresHistoryTestAccount,
		Tradeable:      "PF_XBTUSD",
		Direction:      "Buy",
		Quantity:       0.75,
		FilledQuantity: 0.5,
		Timestamp:      types.Time(placed.Add(time.Second)),
		LimitPrice:     81900,
		OrderType:      "Post",
		ClientOrderID:  "gct-history-2-edited",
		LastUpdateTime: types.Time(updated),
	}
	market := unfilled
	market.OrderType, market.LimitPrice, market.ClientOrderID = "Market", 0, ""
	marketFilled := market
	marketFilled.Quantity, marketFilled.FilledQuantity, marketFilled.LastUpdateTime = 0, 1.5, types.Time(updated)
	for _, tc := range []struct {
		name   string
		event  FuturesHistoryOrderEvent
		exp    *FuturesHistoryOrder
		status order.Status
	}{
		{"placed", FuturesHistoryOrderEvent{OrderPlaced: &FuturesHistoryOrderPlaced{Order: unfilled}}, &unfilled, order.Open},
		{"updated by a fill, open as the update left it", FuturesHistoryOrderEvent{OrderUpdated: &FuturesHistoryOrderUpdated{OldOrder: unfilled, NewOrder: partlyFilled}}, &partlyFilled, order.Open},
		{"updated by a fill filling it in full, open as the update left it", FuturesHistoryOrderEvent{OrderUpdated: &FuturesHistoryOrderUpdated{OldOrder: partlyFilled, NewOrder: filled}}, &filled, order.Open},
		{"updated in every field but its order and account IDs and contract, as the update left it", FuturesHistoryOrderEvent{OrderUpdated: &FuturesHistoryOrderUpdated{OldOrder: unfilled, NewOrder: changed}}, &changed, order.Open},
		{"updated the other way in every field but its order and account IDs and contract, as the update left it", FuturesHistoryOrderEvent{OrderUpdated: &FuturesHistoryOrderUpdated{OldOrder: changed, NewOrder: unfilled}}, &unfilled, order.Open},
		{"placed without a client order ID, part filled as it was placed", FuturesHistoryOrderEvent{OrderPlaced: &FuturesHistoryOrderPlaced{Order: placedPartlyFilled}}, &placedPartlyFilled, order.Open},
		{"cancelled", FuturesHistoryOrderEvent{OrderCancelled: &FuturesHistoryOrderCancelled{Order: partlyFilled}}, &partlyFilled, order.Cancelled},
		{"rejected", FuturesHistoryOrderEvent{OrderRejected: &FuturesHistoryOrderRejected{Order: unfilled}}, &unfilled, order.Rejected},
		{"rejected after part filled", FuturesHistoryOrderEvent{OrderRejected: &FuturesHistoryOrderRejected{Order: partlyFilled}}, &partlyFilled, order.Rejected},
		{"not found", FuturesHistoryOrderEvent{OrderNotFound: &FuturesHistoryOrderNotFound{OrderID: "Uuid(uuid=44e6100d-b5b9-4b44-9b1b-adf08794d53f)"}}, nil, order.UnknownStatus},
		{"edit rejected", FuturesHistoryOrderEvent{OrderEditRejected: &FuturesHistoryOrderEditRejected{OldOrder: unfilled, AttemptedOrder: changed}}, nil, order.UnknownStatus},
		{"of a kind added since", FuturesHistoryOrderEvent{}, nil, order.UnknownStatus},
		{"a market order placed, with no client order ID or limit price", FuturesHistoryOrderEvent{OrderPlaced: &FuturesHistoryOrderPlaced{Order: market}}, &market, order.Open},
		{"a market order with no client order ID or limit price, updated by a fill filling it in full", FuturesHistoryOrderEvent{OrderUpdated: &FuturesHistoryOrderUpdated{OldOrder: market, NewOrder: marketFilled}}, &marketFilled, order.Open},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, status := futuresHistoryEventOrder(&tc.event)
			assert.Equal(t, tc.exp, got, "futuresHistoryEventOrder should return the order the event carries")
			assert.Equal(t, tc.status, status, "futuresHistoryEventOrder should return the status the event gives the order")
		})
	}
}

func TestFuturesHistoryEventDetail(t *testing.T) {
	t.Parallel()
	placed, updated, eventTime := time.UnixMilli(1791504100000), time.UnixMilli(1791504160000), time.UnixMilli(1791504220000)
	partlyFilled := FuturesHistoryOrder{
		UID:            "44e6100d-b5b9-4b44-9b1b-adf08794d53f",
		AccountUID:     futuresHistoryTestAccount,
		Tradeable:      "PF_XBTUSD",
		Direction:      "Sell",
		Quantity:       1.25,
		FilledQuantity: 0.25,
		Timestamp:      types.Time(placed),
		LimitPrice:     81950,
		OrderType:      "Limit",
		ClientOrderID:  "gct-history-2",
		ReduceOnly:     true,
		LastUpdateTime: types.Time(updated),
	}
	unfilled := partlyFilled
	unfilled.Quantity, unfilled.FilledQuantity, unfilled.LastUpdateTime = 1.5, 0, types.Time(placed)
	delisted := unfilled
	delisted.Tradeable = "PF_ZORAUSD"
	undecodedSide := partlyFilled
	undecodedSide.Direction = "Sideways"
	noContract := unfilled
	noContract.Tradeable = ""
	filled := partlyFilled
	filled.Quantity, filled.FilledQuantity = 0, 1.5
	mostlyFilled := partlyFilled
	mostlyFilled.Quantity, mostlyFilled.FilledQuantity = 0.25, 1.25
	undecodedType := unfilled
	undecodedType.OrderType = "Moon"
	repriced := unfilled
	repriced.LimitPrice, repriced.LastUpdateTime = 82000, types.Time(updated)
	undecoded := unfilled
	undecoded.Direction, undecoded.OrderType = "Unknown", "Unknown"
	detail := func(status order.Status, executed float64, lastUpdated time.Time) *order.Detail {
		return &order.Detail{
			Exchange:        e.Name,
			AssetType:       asset.Futures,
			OrderID:         "44e6100d-b5b9-4b44-9b1b-adf08794d53f",
			ClientOrderID:   "gct-history-2",
			Pair:            futuresTestPair,
			Side:            order.Sell,
			Type:            order.Limit,
			Status:          status,
			ReduceOnly:      true,
			Price:           81950,
			Amount:          1.5,
			ExecutedAmount:  executed,
			RemainingAmount: 1.5 - executed,
			Date:            placed,
			LastUpdated:     lastUpdated,
		}
	}
	delistedDetail := detail(order.Cancelled, 0, eventTime)
	delistedDetail.Pair = futuresUnlistedPair
	repricedDetail := detail(order.Open, 0, updated)
	repricedDetail.Price = 82000
	undecodedDetail := detail(order.Open, 0, placed)
	undecodedDetail.Side, undecodedDetail.Type = order.UnknownSide, order.UnknownType
	immediate, immediateFilled := unfilled, filled
	immediate.OrderType, immediateFilled.OrderType = "IoC", "IoC"
	immediateFilledDetail := detail(order.Filled, 1.5, updated)
	immediateFilledDetail.TimeInForce = order.ImmediateOrCancel
	for _, tc := range []struct {
		name  string
		event FuturesHistoryOrderEvent
		exp   *order.Detail
		err   error
	}{
		{"placed", FuturesHistoryOrderEvent{OrderPlaced: &FuturesHistoryOrderPlaced{Order: unfilled}}, detail(order.Open, 0, placed), nil},
		{"updated, as the update left it", FuturesHistoryOrderEvent{OrderUpdated: &FuturesHistoryOrderUpdated{OldOrder: unfilled, NewOrder: partlyFilled}}, detail(order.PartiallyFilled, 0.25, updated), nil},
		{"cancelled, last updated when it was cancelled", FuturesHistoryOrderEvent{OrderCancelled: &FuturesHistoryOrderCancelled{Order: partlyFilled}}, detail(order.PartiallyFilledCancelled, 0.25, eventTime), nil},
		{"rejected, last updated as the order says", FuturesHistoryOrderEvent{OrderRejected: &FuturesHistoryOrderRejected{Order: unfilled}}, detail(order.Rejected, 0, placed), nil},
		{"rejected after part filled, last updated as the order says", FuturesHistoryOrderEvent{OrderRejected: &FuturesHistoryOrderRejected{Order: partlyFilled}}, detail(order.PartiallyFilledCancelled, 0.25, updated), nil},
		{"updated with a direction that cannot be decoded", FuturesHistoryOrderEvent{OrderUpdated: &FuturesHistoryOrderUpdated{OldOrder: unfilled, NewOrder: undecodedSide}}, nil, order.ErrSideIsInvalid},
		{"carrying no order", FuturesHistoryOrderEvent{OrderNotFound: &FuturesHistoryOrderNotFound{OrderID: "Uuid(uuid=44e6100d-b5b9-4b44-9b1b-adf08794d53f)"}}, nil, nil},
		{"carrying an order on a contract no longer listed", FuturesHistoryOrderEvent{OrderCancelled: &FuturesHistoryOrderCancelled{Order: delisted}}, delistedDetail, nil},
		{"cancelled with a direction that cannot be decoded", FuturesHistoryOrderEvent{OrderCancelled: &FuturesHistoryOrderCancelled{Order: undecodedSide}}, nil, order.ErrSideIsInvalid},
		{"carrying an order naming no contract", FuturesHistoryOrderEvent{OrderPlaced: &FuturesHistoryOrderPlaced{Order: noContract}}, nil, currency.ErrSymbolStringEmpty},
		{"updated by a fill filling it in full, last updated as the order says", FuturesHistoryOrderEvent{OrderUpdated: &FuturesHistoryOrderUpdated{OldOrder: partlyFilled, NewOrder: filled, Reason: "full_fill"}}, detail(order.Filled, 1.5, updated), nil},
		{"updated by a fill filling most of it", FuturesHistoryOrderEvent{OrderUpdated: &FuturesHistoryOrderUpdated{OldOrder: partlyFilled, NewOrder: mostlyFilled, Reason: "partial_fill"}}, detail(order.PartiallyFilled, 1.25, updated), nil},
		{"cancelled after most of it filled", FuturesHistoryOrderEvent{OrderCancelled: &FuturesHistoryOrderCancelled{Order: mostlyFilled}}, detail(order.PartiallyFilledCancelled, 1.25, eventTime), nil},
		{"rejected with an order type that cannot be decoded", FuturesHistoryOrderEvent{OrderRejected: &FuturesHistoryOrderRejected{Order: undecodedType}}, nil, errUnknownOrderType},
		{"updated by an edit, last updated as the order says", FuturesHistoryOrderEvent{OrderUpdated: &FuturesHistoryOrderUpdated{OldOrder: unfilled, NewOrder: repriced, Reason: "edited_by_user"}}, repricedDetail, nil},
		{"placed with a direction and an order type Kraken could not decode", FuturesHistoryOrderEvent{OrderPlaced: &FuturesHistoryOrderPlaced{Order: undecoded}}, undecodedDetail, nil},
		{"an immediate or cancel order updated by a fill filling it in full", FuturesHistoryOrderEvent{OrderUpdated: &FuturesHistoryOrderUpdated{OldOrder: immediate, NewOrder: immediateFilled, Reason: "full_fill"}}, immediateFilledDetail, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := e.futuresHistoryEventDetail(&FuturesHistoryOrderElement{UID: "e2b3c4d5-0002-4000-8000-000000000001", Timestamp: types.Time(eventTime), Event: tc.event})
			require.ErrorIs(t, err, tc.err, "futuresHistoryEventDetail must return the expected error")
			assert.Equal(t, tc.exp, got, "futuresHistoryEventDetail should convert the order the event carries as the event left it")
		})
	}
}

func TestFuturesHistoryTriggerDetail(t *testing.T) { //nolint:tparallel // the cases share e's pair matcher in order
	t.Parallel()
	placed, updated := time.UnixMilli(1791518580000), time.UnixMilli(1791518600000)
	trigger := FuturesHistoryTrigger{
		UID:            "1b2c3d4e-5f6a-4b7c-9d8e-0f1a2b3c4d5e",
		AccountID:      4815162342,
		AccountUID:     "4b2e9c1a-7f3d-4e8b-9a6c-2d1f5e8b7c30",
		Tradeable:      "PF_XBTUSD",
		Direction:      "Buy",
		Quantity:       0.75,
		Timestamp:      types.Time(placed),
		LimitPrice:     83000,
		OrderType:      "Limit",
		ClientOrderID:  "gct-stop-1",
		LastUpdateTime: types.Time(updated),
		TriggerOptions: FuturesHistoryTriggerOptions{TriggerPrice: 82900, TriggerSignal: "LastPrice", TriggerSide: "Above"},
	}
	exp := &order.Detail{
		Exchange:        e.Name,
		AssetType:       asset.Futures,
		OrderID:         "1b2c3d4e-5f6a-4b7c-9d8e-0f1a2b3c4d5e",
		ClientOrderID:   "gct-stop-1",
		Pair:            futuresTestPair,
		Side:            order.Buy,
		Status:          order.Cancelled,
		Price:           83000,
		TriggerPrice:    82900,
		Amount:          0.75,
		RemainingAmount: 0.75,
		Date:            placed,
		LastUpdated:     updated,
	}
	got, err := e.futuresHistoryTriggerDetail(&trigger, order.Cancelled)
	require.NoError(t, err, "futuresHistoryTriggerDetail must not error")
	assert.Equal(t, exp, got, "futuresHistoryTriggerDetail should convert a trigger order")

	undecoded := trigger
	undecoded.Direction = "Unknown"
	got, err = e.futuresHistoryTriggerDetail(&undecoded, order.Cancelled)
	require.NoError(t, err, "futuresHistoryTriggerDetail must not error for a direction Kraken could not decode")
	exp.Side = order.UnknownSide
	assert.Equal(t, exp, got, "futuresHistoryTriggerDetail should leave a direction Kraken could not decode unknown")

	// The cases share e's pair matcher in order, so each also checks that a conversion keeps nothing from the last
	for _, tc := range []struct {
		name   string
		modify func(*FuturesHistoryTrigger)
		err    error
	}{
		{"a trigger order without a direction", func(o *FuturesHistoryTrigger) { o.Direction = "" }, order.ErrSideIsInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := trigger
			tc.modify(&o)
			_, err := e.futuresHistoryTriggerDetail(&o, order.Open)
			assert.ErrorIsf(t, err, tc.err, "futuresHistoryTriggerDetail should reject %s", tc.name)
		})
	}
	t.Run("a trigger order on a contract no longer listed", func(t *testing.T) {
		o := trigger
		o.Tradeable = "PF_ZORAUSD"
		got, err := e.futuresHistoryTriggerDetail(&o, order.Open)
		require.NoError(t, err, "futuresHistoryTriggerDetail must not error for a trigger order on a contract no longer listed")
		assert.Equal(t, futuresUnlistedPair, got.Pair, "futuresHistoryTriggerDetail should name a contract no longer listed by its symbol")
	})
}

func TestFuturesHistoryOrderDetail(t *testing.T) { //nolint:tparallel // the cases share e's pair matcher in order
	t.Parallel()
	placed, updated := time.UnixMilli(1791504100000), time.UnixMilli(1791504160000)
	history := FuturesHistoryOrder{
		UID:            "44e6100d-b5b9-4b44-9b1b-adf08794d53f",
		AccountUID:     "4b2e9c1a-7f3d-4e8b-9a6c-2d1f5e8b7c30",
		Tradeable:      "PF_XBTUSD",
		Direction:      "Sell",
		Quantity:       1.5,
		Timestamp:      types.Time(placed),
		LimitPrice:     81950,
		OrderType:      "Post",
		ClientOrderID:  "gct-history-2",
		ReduceOnly:     true,
		LastUpdateTime: types.Time(updated),
	}
	// Order events give an order's quantity as what remains of it to fill, so its size is that and what filled. The
	// cases share e's pair matcher in order, so each also checks that a conversion keeps nothing from the last
	for _, tc := range []struct {
		status                    order.Status
		filled, remaining, amount float64
		exp                       order.Status
	}{
		{order.Open, 0, 1.5, 1.5, order.Open},
		{order.Open, 0.25, 1.25, 1.5, order.PartiallyFilled},
		{order.Open, 1.25, 0.25, 1.5, order.PartiallyFilled},
		{order.Open, 1.5, 0, 1.5, order.Filled},
		{order.Cancelled, 0, 1.5, 1.5, order.Cancelled},
		{order.Cancelled, 0.25, 1.25, 1.5, order.PartiallyFilledCancelled},
		{order.Cancelled, 1.25, 0.25, 1.5, order.PartiallyFilledCancelled},
		{order.Rejected, 0, 1.5, 1.5, order.Rejected},
		// An immediate or cancel order's unfilled remainder is rejected after its fills
		{order.Rejected, 0.25, 1.25, 1.5, order.PartiallyFilledCancelled},
		// 0.7 and 0.1 add up to 0.7999999999999999 in floating point
		{order.Open, 0.7, 0.1, 0.8, order.PartiallyFilled},
	} {
		t.Run(tc.status.String()+" event with "+strconv.FormatFloat(tc.filled, 'g', -1, 64)+" filled and "+strconv.FormatFloat(tc.remaining, 'g', -1, 64)+" remaining", func(t *testing.T) {
			o := history
			o.Quantity, o.FilledQuantity = types.Number(tc.remaining), types.Number(tc.filled)
			got, err := e.futuresHistoryOrderDetail(&o, tc.status)
			require.NoErrorf(t, err, "futuresHistoryOrderDetail must not error for a %s event with %v filled and %v remaining", tc.status, tc.filled, tc.remaining)
			exp := &order.Detail{
				Exchange:        e.Name,
				AssetType:       asset.Futures,
				OrderID:         "44e6100d-b5b9-4b44-9b1b-adf08794d53f",
				ClientOrderID:   "gct-history-2",
				Pair:            futuresTestPair,
				Side:            order.Sell,
				Type:            order.Limit,
				TimeInForce:     order.PostOnly,
				Status:          tc.exp,
				ReduceOnly:      true,
				Price:           81950,
				Amount:          tc.amount,
				ExecutedAmount:  tc.filled,
				RemainingAmount: tc.remaining,
				Date:            placed,
				LastUpdated:     updated,
			}
			assert.Equalf(t, exp, got, "futuresHistoryOrderDetail should convert a %s event with %v filled and %v remaining", tc.status, tc.filled, tc.remaining)
		})
	}
	// The cases share e's pair matcher in order, so each also checks that a conversion keeps nothing from the last
	for _, tc := range []struct {
		name   string
		modify func(*FuturesHistoryOrder)
		err    error
	}{
		{"an order without a direction", func(o *FuturesHistoryOrder) { o.Direction = "" }, order.ErrSideIsInvalid},
		{"an unknown order type", func(o *FuturesHistoryOrder) { o.OrderType = "Moon" }, errUnknownOrderType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := history
			tc.modify(&o)
			_, err := e.futuresHistoryOrderDetail(&o, order.Open)
			assert.ErrorIsf(t, err, tc.err, "futuresHistoryOrderDetail should reject %s", tc.name)
		})
	}
	t.Run("an order on a contract no longer listed", func(t *testing.T) {
		o := history
		o.Tradeable = "PF_ZORAUSD"
		got, err := e.futuresHistoryOrderDetail(&o, order.Open)
		require.NoError(t, err, "futuresHistoryOrderDetail must not error for an order on a contract no longer listed")
		assert.Equal(t, futuresUnlistedPair, got.Pair, "futuresHistoryOrderDetail should name a contract no longer listed by its symbol")
	})
}

// newOrdersRequestCheckExchange returns an exchange named after the test whose REST endpoints expect one request at
// path, carrying params: a spot private request's JSON body without its nonce, or a futures request's query string, and
// reply with reply
func newOrdersRequestCheckExchange(t *testing.T, path, params, reply string) *Exchange {
	t.Helper()
	return newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, path, r.URL.Path, "the request should go to the expected endpoint")
		if strings.HasPrefix(path, "/derivatives/") {
			assert.Equal(t, http.MethodPost, r.Method, "Method should be POST")
			assert.Equal(t, params, r.URL.Query().Encode(), "the request should carry the expected parameters")
		} else {
			assert.JSONEq(t, params, tradingRequestBody(t, r), "the request should carry the expected parameters")
		}
		_, _ = w.Write([]byte(reply))
	})
}

func TestAddFuturesExecutions(t *testing.T) {
	t.Parallel()
	received := time.Date(2026, 10, 30, 1, 2, 3, 0, time.UTC)
	// execution is an execution of an order of quantity of which filled had executed before it
	execution := func(orderID, executionID string, quantity, filled, amount, price float64) FuturesOrderEvent {
		return FuturesOrderEvent{
			Type:                "EXECUTION",
			ExecutionID:         executionID,
			ExecutionPrice:      price,
			ExecutedAmount:      amount,
			OrderPriorExecution: &FuturesOrder{OrderID: orderID, Quantity: quantity, FilledQuantity: filled},
		}
	}
	placed := func(quantity, filled float64) FuturesOrderEvent {
		return FuturesOrderEvent{Type: "PLACE", Order: &FuturesOrder{OrderID: "o-1", Quantity: quantity, FilledQuantity: filled}}
	}
	executedTrade := func(executionID string, amount, price float64) order.TradeHistory {
		return order.TradeHistory{TID: executionID, Price: price, Amount: amount, Exchange: "Kraken", Type: order.Limit, Side: order.Buy, Timestamp: received}
	}
	for _, tc := range []struct {
		name      string
		orderType string
		events    []FuturesOrderEvent
		exp       order.SubmitResponse
	}{
		{name: "placed without executing", orderType: "lmt", events: []FuturesOrderEvent{placed(0.3, 0)}, exp: order.SubmitResponse{Amount: 0.3, Status: order.New}},
		{
			name:      "filled by two executions, which add up as decimals",
			orderType: "lmt",
			events:    []FuturesOrderEvent{execution("o-1", "e-1", 0.3, 0, 0.1, 100), execution("o-1", "e-2", 0.3, 0.1, 0.2, 103)},
			exp: order.SubmitResponse{
				Amount:               0.3,
				ExecutedAmount:       0.3,
				AverageExecutedPrice: 102,
				Status:               order.Filled,
				Trades:               []order.TradeHistory{executedTrade("e-1", 0.1, 100), executedTrade("e-2", 0.2, 103)},
			},
		},
		{
			name:      "filled by three executions",
			orderType: "lmt",
			events:    []FuturesOrderEvent{execution("o-1", "e-1", 0.3, 0, 0.1, 100), execution("o-1", "e-2", 0.3, 0.1, 0.1, 101), execution("o-1", "e-3", 0.3, 0.2, 0.1, 102)},
			exp: order.SubmitResponse{
				Amount:               0.3,
				ExecutedAmount:       0.3,
				AverageExecutedPrice: 101,
				Status:               order.Filled,
				Trades:               []order.TradeHistory{executedTrade("e-1", 0.1, 100), executedTrade("e-2", 0.1, 101), executedTrade("e-3", 0.1, 102)},
			},
		},
		{
			name:      "filled at an average that is not a whole number",
			orderType: "lmt",
			events:    []FuturesOrderEvent{execution("o-1", "e-1", 0.2, 0, 0.1, 100), execution("o-1", "e-2", 0.2, 0.1, 0.1, 101)},
			exp: order.SubmitResponse{
				Amount:               0.2,
				ExecutedAmount:       0.2,
				AverageExecutedPrice: 100.5,
				Status:               order.Filled,
				Trades:               []order.TradeHistory{executedTrade("e-1", 0.1, 100), executedTrade("e-2", 0.1, 101)},
			},
		},
		{
			name:      "partly executed by two executions, the rest resting in the book",
			orderType: "lmt",
			events:    []FuturesOrderEvent{execution("o-1", "e-1", 0.3, 0, 0.1, 100), execution("o-1", "e-2", 0.3, 0.1, 0.1, 102), placed(0.3, 0.2)},
			exp:       order.SubmitResponse{Amount: 0.3, ExecutedAmount: 0.2, RemainingAmount: 0.1, Status: order.PartiallyFilled, Trades: []order.TradeHistory{executedTrade("e-1", 0.1, 100), executedTrade("e-2", 0.1, 102)}},
		},
		{
			name:      "partly executed, the rest resting in the book",
			orderType: "lmt",
			events:    []FuturesOrderEvent{execution("o-1", "e-1", 0.3, 0, 0.1, 100), placed(0.3, 0.1)},
			exp:       order.SubmitResponse{Amount: 0.3, ExecutedAmount: 0.1, RemainingAmount: 0.2, Status: order.PartiallyFilled, Trades: []order.TradeHistory{executedTrade("e-1", 0.1, 100)}},
		},
		{
			name:      "immediate or cancel order partly executed",
			orderType: "ioc",
			events:    []FuturesOrderEvent{execution("o-1", "e-1", 0.3, 0, 0.1, 100)},
			exp:       order.SubmitResponse{Amount: 0.3, ExecutedAmount: 0.1, RemainingAmount: 0.2, AverageExecutedPrice: 100, Status: order.PartiallyFilledCancelled, Trades: []order.TradeHistory{executedTrade("e-1", 0.1, 100)}},
		},
		{
			name:      "market order partly executed",
			orderType: "mkt",
			events:    []FuturesOrderEvent{execution("o-1", "e-1", 0.3, 0, 0.1, 100)},
			exp:       order.SubmitResponse{Amount: 0.3, ExecutedAmount: 0.1, RemainingAmount: 0.2, AverageExecutedPrice: 100, Status: order.PartiallyFilledCancelled, Trades: []order.TradeHistory{executedTrade("e-1", 0.1, 100)}},
		},
		{
			name:      "market order partly executed by two executions",
			orderType: "mkt",
			events:    []FuturesOrderEvent{execution("o-1", "e-1", 0.3, 0, 0.1, 100), execution("o-1", "e-2", 0.3, 0.1, 0.1, 100.5)},
			exp:       order.SubmitResponse{Amount: 0.3, ExecutedAmount: 0.2, RemainingAmount: 0.1, AverageExecutedPrice: 100.25, Status: order.PartiallyFilledCancelled, Trades: []order.TradeHistory{executedTrade("e-1", 0.1, 100), executedTrade("e-2", 0.1, 100.5)}},
		},
		{
			name:      "executions of other orders",
			orderType: "lmt",
			events:    []FuturesOrderEvent{execution("o-2", "e-1", 0.3, 0, 0.1, 100), {Type: "EXECUTION", ExecutionID: "e-2", ExecutedAmount: 0.1, ExecutionPrice: 100}, placed(0.3, 0)},
			exp:       order.SubmitResponse{Amount: 0.3, Status: order.New},
		},
		// Kraken reports a reduce-only order less what it took off to fit the position, in both events of the
		// recorded reply that also give the reduction
		{
			name:      "reduce-only order reduced, then executed in part, its rest resting",
			orderType: "lmt",
			events: []FuturesOrderEvent{
				{Type: "EXECUTION", ExecutionID: "e-1", ExecutionPrice: 100, ExecutedAmount: 0.1, TakerReducedQuantity: 0.1, OrderPriorExecution: &FuturesOrder{OrderID: "o-1", Quantity: 0.2}},
				{Type: "PLACE", Order: &FuturesOrder{OrderID: "o-1", Quantity: 0.2, FilledQuantity: 0.1}, ReducedQuantity: 0.1},
			},
			exp: order.SubmitResponse{Amount: 0.2, ExecutedAmount: 0.1, RemainingAmount: 0.1, Status: order.PartiallyFilled, Trades: []order.TradeHistory{executedTrade("e-1", 0.1, 100)}},
		},
		{
			name:      "reduce-only order reduced, then executed in full",
			orderType: "lmt",
			events:    []FuturesOrderEvent{{Type: "EXECUTION", ExecutionID: "e-1", ExecutionPrice: 100, ExecutedAmount: 0.2, TakerReducedQuantity: 0.1, OrderPriorExecution: &FuturesOrder{OrderID: "o-1", Quantity: 0.2}}},
			exp:       order.SubmitResponse{Amount: 0.2, ExecutedAmount: 0.2, AverageExecutedPrice: 100, Status: order.Filled, Trades: []order.TradeHistory{executedTrade("e-1", 0.2, 100)}},
		},
		{
			name:      "market order reduced to fit the position, then partly executed",
			orderType: "mkt",
			events:    []FuturesOrderEvent{{Type: "EXECUTION", ExecutionID: "e-1", ExecutionPrice: 100, ExecutedAmount: 0.1, TakerReducedQuantity: 0.1, OrderPriorExecution: &FuturesOrder{OrderID: "o-1", Quantity: 0.2, ReduceOnly: true}}},
			exp:       order.SubmitResponse{Amount: 0.2, ExecutedAmount: 0.1, RemainingAmount: 0.1, AverageExecutedPrice: 100, Status: order.PartiallyFilledCancelled, Trades: []order.TradeHistory{executedTrade("e-1", 0.1, 100)}},
		},
		{
			name:      "reduce-only order reduced as placed, without executing",
			orderType: "lmt",
			events:    []FuturesOrderEvent{{Type: "PLACE", Order: &FuturesOrder{OrderID: "o-1", Quantity: 0.2}, ReducedQuantity: 0.1}},
			exp:       order.SubmitResponse{Amount: 0.2, Status: order.New},
		},
		{name: "no events about the order", orderType: "stp", exp: order.SubmitResponse{Amount: 0.3, Status: order.New}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resp := &order.SubmitResponse{Exchange: "Kraken", Type: order.Limit, Side: order.Buy, Amount: 0.3, Status: order.New, OrderID: "o-1"}
			addFuturesExecutions(resp, tc.orderType, &FuturesSendOrderStatus{OrderID: "o-1", Status: "placed", ReceivedTime: received, OrderEvents: tc.events})
			tc.exp.Exchange, tc.exp.Type, tc.exp.Side, tc.exp.OrderID = "Kraken", order.Limit, order.Buy, "o-1"
			assert.Equalf(t, &tc.exp, resp, "addFuturesExecutions should add what an order %s executed as placed", tc.name)
		})
	}
}

func TestFuturesOrderPartlyExecutedAsPlacedStored(t *testing.T) {
	t.Parallel()
	resp := &order.SubmitResponse{Exchange: "Kraken", Type: order.Limit, Side: order.Buy, Amount: 0.3, Status: order.New, OrderID: "o-1"}
	addFuturesExecutions(resp, "lmt", &FuturesSendOrderStatus{OrderID: "o-1", Status: "placed", OrderEvents: []FuturesOrderEvent{
		{Type: "EXECUTION", ExecutionID: "e-1", ExecutionPrice: 100, ExecutedAmount: 0.1, OrderPriorExecution: &FuturesOrder{OrderID: "o-1", Quantity: 0.3}},
		{Type: "PLACE", Order: &FuturesOrder{OrderID: "o-1", Quantity: 0.3, FilledQuantity: 0.1}},
	}})
	stored, err := resp.DeriveDetail(uuid.Nil())
	require.NoError(t, err, "DeriveDetail must not error")
	assert.Equal(t, order.PartiallyFilled, stored.Status, "Status should be partly filled while the rest rests")
	assert.Equal(t, 0.1, stored.ExecutedAmount, "ExecutedAmount should be what the placement executed")
	assert.Equal(t, 0.2, stored.RemainingAmount, "RemainingAmount should be what rests")

	// The feeds relay no average price, so one stored here would stand for all the fills to come
	require.NoError(t, stored.UpdateOrderFromDetail(&order.Detail{OrderID: "o-1", Status: order.Filled, Amount: 0.3, ExecutedAmount: 0.3}), "UpdateOrderFromDetail must not error")
	assert.Equal(t, order.Filled, stored.Status, "Status should be filled after the feeds report it")
	assert.Zero(t, stored.AverageExecutedPrice, "AverageExecutedPrice should stay unset once fills the placement did not report have filled the order")
}

func TestAddFuturesEditedOrder(t *testing.T) {
	t.Parallel()
	edited := func(orderID, clientOrderID string, quantity, filled float64) FuturesOrderEvent {
		return FuturesOrderEvent{Type: "EDIT", NewOrder: &FuturesOrder{OrderID: orderID, ClientOrderID: clientOrderID, Quantity: quantity, FilledQuantity: filled}}
	}
	executed := func(orderID string, quantity, filled, amount float64) FuturesOrderEvent {
		return FuturesOrderEvent{Type: "EXECUTION", ExecutedAmount: amount, OrderPriorExecution: &FuturesOrder{OrderID: orderID, Quantity: quantity, FilledQuantity: filled}}
	}
	reduced := edited("o-1", "", 0.6, 0)
	reduced.ReducedQuantity, reduced.NewOrder.ReduceOnly = 0.1, true
	for _, tc := range []struct {
		name          string
		orderID       string
		clientOrderID string
		// requested is the order's total size the modification asked for, 0 for one leaving the size as it was
		requested float64
		status    string
		events    []FuturesOrderEvent
		exp       order.ModifyResponse
	}{
		{name: "edited before any of it filled", orderID: "o-1", requested: 0.7, status: "edited", events: []FuturesOrderEvent{edited("o-1", "", 0.7, 0)}, exp: order.ModifyResponse{Amount: 0.7, RemainingAmount: 0.7}},
		{name: "edited, partly filled", orderID: "o-1", requested: 0.7, status: "edited", events: []FuturesOrderEvent{edited("o-1", "", 0.7, 0.4)}, exp: order.ModifyResponse{Amount: 0.7, ExecutedAmount: 0.4, RemainingAmount: 0.3}},
		{name: "edited by its client order ID", clientOrderID: "c-1", requested: 0.7, status: "edited", events: []FuturesOrderEvent{edited("o-1", "c-1", 0.7, 0.4)}, exp: order.ModifyResponse{Amount: 0.7, ExecutedAmount: 0.4, RemainingAmount: 0.3}},
		// Kraken takes what does not fit the position off a reduce-only order
		{name: "edited and reduced to fit the position", orderID: "o-1", requested: 0.7, status: "edited", events: []FuturesOrderEvent{edited("o-1", "", 0.6, 0.4)}, exp: order.ModifyResponse{Amount: 0.6, ExecutedAmount: 0.4, RemainingAmount: 0.2}},
		{name: "edited and reduced to fit the position before any of it filled", orderID: "o-1", requested: 0.7, status: "edited", events: []FuturesOrderEvent{reduced}, exp: order.ModifyResponse{Amount: 0.6, RemainingAmount: 0.6}},
		{name: "reduced to fit the position and filled by the edit", orderID: "o-1", requested: 0.7, status: "filled", events: []FuturesOrderEvent{reduced, {Type: "EXECUTION", ExecutedAmount: 0.6, OrderPriorExecution: reduced.NewOrder}}, exp: order.ModifyResponse{Amount: 0.6, ExecutedAmount: 0.6, Status: order.Filled}},
		{name: "edited in price alone before any of it filled", orderID: "o-1", status: "edited", events: []FuturesOrderEvent{edited("o-1", "", 0.7, 0)}, exp: order.ModifyResponse{Amount: 0.7, RemainingAmount: 0.7}},
		{name: "edited in price alone", orderID: "o-1", status: "edited", events: []FuturesOrderEvent{edited("o-1", "", 0.7, 0.4)}, exp: order.ModifyResponse{Amount: 0.7, ExecutedAmount: 0.4, RemainingAmount: 0.3}},
		{name: "edited, then executing in part", orderID: "o-1", requested: 0.7, status: "edited", events: []FuturesOrderEvent{edited("o-1", "", 0.7, 0.4), executed("o-1", 0.7, 0.4, 0.1)}, exp: order.ModifyResponse{Amount: 0.7, ExecutedAmount: 0.5, RemainingAmount: 0.2}},
		{name: "edited, then executing in part, which adds up as decimals", orderID: "o-1", requested: 0.7, status: "edited", events: []FuturesOrderEvent{edited("o-1", "", 0.7, 0.1), executed("o-1", 0.7, 0.1, 0.2)}, exp: order.ModifyResponse{Amount: 0.7, ExecutedAmount: 0.3, RemainingAmount: 0.4}},
		{name: "edited, then executing twice", orderID: "o-1", requested: 0.8, status: "edited", events: []FuturesOrderEvent{edited("o-1", "", 0.8, 0.4), executed("o-1", 0.8, 0.4, 0.1), executed("o-1", 0.8, 0.5, 0.1)}, exp: order.ModifyResponse{Amount: 0.8, ExecutedAmount: 0.6, RemainingAmount: 0.2}},
		{name: "edited down to what it filled", orderID: "o-1", requested: 0.4, status: "edited", events: []FuturesOrderEvent{edited("o-1", "", 0.4, 0.4)}, exp: order.ModifyResponse{Amount: 0.4, ExecutedAmount: 0.4, Status: order.Filled}},
		{name: "filled by the edit", orderID: "o-1", requested: 0.7, status: "filled", events: []FuturesOrderEvent{edited("o-1", "", 0.7, 0.4), executed("o-1", 0.7, 0.4, 0.3)}, exp: order.ModifyResponse{Amount: 0.7, ExecutedAmount: 0.7, Status: order.Filled}},
		{name: "filled by the edit, without events", orderID: "o-1", requested: 0.7, status: "filled", exp: order.ModifyResponse{Amount: 0.7, ExecutedAmount: 0.7, Status: order.Filled}},
		{name: "edited, the events about another order", orderID: "o-1", requested: 0.7, status: "edited", events: []FuturesOrderEvent{edited("o-2", "", 0.6, 0.4), {Type: "PLACE", Order: &FuturesOrder{OrderID: "o-1", Quantity: 1}}}, exp: order.ModifyResponse{Amount: 0.7}},
		{name: "edited without events", orderID: "o-1", requested: 0.7, status: "edited", exp: order.ModifyResponse{Amount: 0.7}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mod := &order.ModifyResponse{OrderID: tc.orderID, ClientOrderID: tc.clientOrderID, Amount: tc.requested}
			addFuturesEditedOrder(mod, &FuturesEditOrderStatus{Status: tc.status, OrderEvents: tc.events})
			tc.exp.OrderID, tc.exp.ClientOrderID = tc.orderID, tc.clientOrderID
			assert.Equalf(t, &tc.exp, mod, "addFuturesEditedOrder should add the order an edit %s leaves", tc.name)
		})
	}
}

func TestFuturesEditMergedIntoStoredOrder(t *testing.T) {
	t.Parallel()
	edited := func(quantity, filled float64) FuturesOrderEvent {
		return FuturesOrderEvent{Type: "EDIT", NewOrder: &FuturesOrder{OrderID: "o-1", Quantity: quantity, FilledQuantity: filled}}
	}
	executed := func(quantity, filled, amount float64) FuturesOrderEvent {
		return FuturesOrderEvent{Type: "EXECUTION", ExecutedAmount: amount, OrderPriorExecution: &FuturesOrder{OrderID: "o-1", Quantity: quantity, FilledQuantity: filled}}
	}
	stored := func(status order.Status, amount, executedAmount, remaining float64) order.Detail {
		return order.Detail{OrderID: "o-1", Status: status, Amount: amount, ExecutedAmount: executedAmount, RemainingAmount: remaining}
	}
	for _, tc := range []struct {
		name   string
		stored order.Detail
		status string
		events []FuturesOrderEvent
		exp    order.Detail
	}{
		{
			name:   "filled by the edit",
			stored: stored(order.PartiallyFilled, 10, 4, 6),
			status: "filled",
			events: []FuturesOrderEvent{edited(7, 4), executed(7, 4, 3)},
			exp:    stored(order.Filled, 7, 7, 0),
		},
		{
			name:   "filled by the edit, without events",
			stored: stored(order.PartiallyFilled, 10, 4, 6),
			status: "filled",
			exp:    stored(order.Filled, 7, 7, 0),
		},
		{
			name:   "executing in part",
			stored: stored(order.PartiallyFilled, 10, 4, 6),
			status: "edited",
			events: []FuturesOrderEvent{edited(7, 4), executed(7, 4, 1)},
			exp:    stored(order.PartiallyFilled, 7, 5, 2),
		},
		{
			name:   "before any of it filled",
			stored: stored(order.Open, 10, 0, 10),
			status: "edited",
			events: []FuturesOrderEvent{edited(7, 0)},
			exp:    stored(order.Open, 7, 0, 7),
		},
		{
			name:   "executing in part, its reply after the feeds reported it filled",
			stored: stored(order.Filled, 7, 7, 0),
			status: "edited",
			events: []FuturesOrderEvent{edited(7, 4), executed(7, 4, 1)},
			exp:    stored(order.Filled, 7, 7, 0),
		},
		{
			name:   "before any of it filled, its reply after the feeds reported it filled",
			stored: stored(order.Filled, 7, 7, 0),
			status: "edited",
			events: []FuturesOrderEvent{edited(7, 0)},
			exp:    stored(order.Filled, 7, 7, 0),
		},
		{
			name:   "before any of it filled, its reply after the feeds reported it cancelled",
			stored: stored(order.Cancelled, 7, 2, 5),
			status: "edited",
			events: []FuturesOrderEvent{edited(7, 0)},
			exp:    stored(order.Cancelled, 7, 2, 5),
		},
		{
			name:   "older than another edit, the two replies out of turn and the order filled by then",
			stored: stored(order.Filled, 9, 9, 0),
			status: "edited",
			events: []FuturesOrderEvent{edited(7, 4)},
			exp:    stored(order.Filled, 9, 9, 0),
		},
		{
			name:   "older than another edit before any of it filled, the two replies out of turn and the order filled by then",
			stored: stored(order.Filled, 9, 9, 0),
			status: "edited",
			events: []FuturesOrderEvent{edited(7, 0)},
			exp:    stored(order.Filled, 9, 9, 0),
		},
		{
			name:   "as much filled as stored, its reply after the feeds reported another edit and a cancel",
			stored: stored(order.Cancelled, 9, 4, 5),
			status: "edited",
			events: []FuturesOrderEvent{edited(7, 4)},
			exp:    stored(order.Cancelled, 9, 4, 5),
		},
		{
			name:   "before any of it filled, its reply after a fill of 2 was stored",
			stored: stored(order.PartiallyFilled, 7, 2, 5),
			status: "edited",
			events: []FuturesOrderEvent{edited(7, 0)},
			exp:    stored(order.PartiallyFilled, 7, 2, 5),
		},
		{
			name:   "executing in part, its reply after that fill and another were stored",
			stored: stored(order.PartiallyFilled, 7, 6, 1),
			status: "edited",
			events: []FuturesOrderEvent{edited(7, 4), executed(7, 4, 1)},
			exp:    stored(order.PartiallyFilled, 7, 6, 1),
		},
		{
			name:   "executing in part, its reply after those fills but before the feeds reported the edit",
			stored: stored(order.PartiallyFilled, 10, 6, 4),
			status: "edited",
			events: []FuturesOrderEvent{edited(7, 4), executed(7, 4, 1)},
			exp:    stored(order.PartiallyFilled, 7, 6, 1),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			mod := &order.ModifyResponse{OrderID: "o-1", Amount: 7}
			addFuturesEditedOrder(mod, &FuturesEditOrderStatus{Status: tc.status, OrderEvents: tc.events})
			got := tc.stored
			got.UpdateOrderFromModifyResponse(mod)
			got.LastUpdated = time.Time{}
			assert.Equalf(t, tc.exp, got, "the stored order should be right after an edit %s", tc.name)
		})
	}
}

// ordersCancelOnlyPair and ordersPostOnlyPair are pairs the available pairs lack, as they are stored
var (
	ordersCancelOnlyPair = currency.NewPairWithDelimiter("WAVES", "USD", "_")
	ordersPostOnlyPair   = currency.NewPairWithDelimiter("RLUSD", "EUR", "_")
	ordersUnlistedPair   = currency.NewPairWithDelimiter("MATIC", "USD", "_")
)

// ordersUnavailableAssetPairs is Asset Pairs' reply listing a cancel only, two post only and three online pairs
const ordersUnavailableAssetPairs = `{"error":[],"result":{` +
	`"WAVESUSD":{"altname":"WAVESUSD","wsname":"WAVES/USD","base":"WAVES","quote":"ZUSD","status":"cancel_only"},` +
	`"RLUSDEUR":{"altname":"RLUSDEUR","wsname":"RLUSD/EUR","base":"RLUSD","quote":"ZEUR","status":"post_only"},` +
	`"USDTGBP":{"altname":"USDTGBP","wsname":"USDT/GBP","base":"USDT","quote":"ZGBP","status":"post_only"},` +
	`"AUCTIONUSD":{"altname":"AUCTIONUSD","wsname":"AUCTION/USD","base":"AUCTION","quote":"ZUSD","status":"online"},` +
	`"XLTCZUSD":{"altname":"LTCUSD","wsname":"LTC/USD","base":"XLTC","quote":"ZUSD","status":"online"},` +
	`"XXBTZUSD":{"altname":"XBTUSD","wsname":"XBT/USD","base":"XXBT","quote":"ZUSD","status":"online"}}}`

// ordersUnlistedOpenOrders is Get Open Orders' reply holding an order on WAVESUSD, which the available pairs lack, and
// the recorded open stop loss limit order
const ordersUnlistedOpenOrders = `{"error":[],"result":{"open":{` +
	`"O0IJNX-TWAD7-W21QA7":{"cl_ord_id":null,"cost":"0.00000","descr":{"aclass":"forex","close":"","leverage":"none","order":"sell 500.00000000 WAVESUSD @ limit 1.2250",` +
	`"ordertype":"limit","pair":"WAVESUSD","price":"1.2250","price2":"0","type":"sell"},"expiretm":0,"fee":"0.00000","limitprice":"0.00000","misc":"","oflags":"fcib",` +
	`"opentm":1791480200.3381,"price":"0.00000","refid":null,"starttm":0,"status":"open","stopprice":"0.00000","time_in_force":"gtc","userref":null,` +
	`"vol":"500.00000000","vol_exec":"0.00000000"},` +
	`"OQCLML-BW3P3-BUCMWZ":{"cl_ord_id":null,"cost":"11254.68750","descr":{"aclass":"forex","close":"close position @ stop loss 28000.0 -> limit 27900.0","leverage":"5:1",` +
	`"order":"buy 1.25000000 XBTUSD @ stop loss 30010.0 -> limit 30020.0 with 5:1 leverage","ordertype":"stop-loss-limit","pair":"XBTUSD","price":"30010.0",` +
	`"price2":"30020.0","type":"buy"},"expiretm":1780668660,"ext_ord_id":"EXT-8812-AB","fee":"29.26219","limitprice":"30020.0","link_id":"OK3SN7-GFU3V-6E3ZBM",` +
	`"margin":true,"misc":"stopped,partial,amended","oflags":"fciq","opentm":1780582233.729133,"price":"30012.5","reduce_only":true,"refid":"OB5VMB-B4U2U-DK2WRW",` +
	`"sender_sub_id":"desk-7","starttm":1780582260,"status":"open","stopprice":"30010.0","time_in_force":"gtd","trigger":"index","userref":45326,` +
	`"vol":"1.25000000","vol_exec":"0.37500000"}}}}`

func TestSetDefaults(t *testing.T) { //nolint:tparallel // the cases share ex in order
	t.Parallel()
	ex := new(Exchange)
	ex.SetDefaults()
	assert.Equal(t, "Kraken", ex.Name, "SetDefaults should name the exchange")
	assert.True(t, ex.Enabled, "SetDefaults should enable the exchange")
	assert.True(t, ex.API.CredentialsValidator.RequiresBase64DecodeSecret, "SetDefaults should require a base64 secret")
	// The cases share ex in order, so each also checks that a call keeps nothing from the last
	for a, delimiter := range map[asset.Item]string{asset.Spot: "", asset.Futures: currency.UnderscoreDelimiter} {
		t.Run(a.String(), func(t *testing.T) {
			format, err := ex.GetPairFormat(a, true)
			require.NoErrorf(t, err, "GetPairFormat must not error for %s", a)
			assert.Equalf(t, currency.PairFormat{Uppercase: true, Delimiter: delimiter}, format, "SetDefaults should set the %s request format", a)
		})
	}
	// The cases share ex in order, so each also checks that a call keeps nothing from the last
	for u, exp := range map[exchange.URL]string{
		exchange.RestSpot:                   spotAPIURL,
		exchange.RestFutures:                futuresAPIURL,
		exchange.RestFuturesSupplementary:   futuresSupplementaryAPIURL,
		exchange.WebsocketSpot:              wsPublicURL,
		exchange.WebsocketSpotSupplementary: wsPrivateURL,
		exchange.WebsocketPrivate:           wsLevel3URL,
		exchange.WebsocketFutures:           wsFuturesURL,
	} {
		t.Run(u.String(), func(t *testing.T) {
			got, err := ex.API.Endpoints.GetURL(u)
			require.NoErrorf(t, err, "GetURL must not error for %s", u)
			assert.Equalf(t, exp, got, "SetDefaults should set the %s endpoint", u)
		})
	}
	assert.Equal(t, defaultSubscriptions.Clone(), ex.Features.Subscriptions, "SetDefaults should set the default subscriptions")
	assert.NotNil(t, ex.Websocket, "SetDefaults should create the websocket manager")
	assert.NotNil(t, ex.Requester, "SetDefaults should create the requester")
	for i := range finishedSpotOrdersCapacity + 1 {
		ex.finishedSpotOrders.Add(i, nil)
	}
	assert.EqualValues(t, finishedSpotOrdersCapacity, ex.finishedSpotOrders.Len(), "SetDefaults should have as many finished spot orders remembered as the capacity")
	assert.Equal(t, exchange.DefaultWebsocketResponseMaxLimit, ex.WebsocketResponseMaxLimit, "SetDefaults should set the websocket response limit")
}

func TestSetup(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	ex.SetDefaults()
	assert.Error(t, ex.Setup(nil), "Setup should reject a nil config")
	cfg, err := ex.GetStandardConfig()
	require.NoError(t, err, "GetStandardConfig must not error")
	cfg.Enabled = false
	require.NoError(t, ex.Setup(cfg), "Setup must not error for a disabled exchange")
	assert.False(t, ex.IsEnabled(), "Setup should disable an exchange its config disables")

	ex = new(Exchange)
	ex.SetDefaults()
	cfg, err = ex.GetStandardConfig()
	require.NoError(t, err, "GetStandardConfig must not error")
	before := time.Now()
	require.NoError(t, ex.Setup(cfg), "Setup must not error")
	assert.WithinRange(t, ex.futuresOrders.setUp, before, time.Now(), "Setup should record when it set the exchange up")
	assert.True(t, ex.IsEnabled(), "Setup should keep an enabled exchange enabled")
	assert.True(t, ex.Websocket.IsInitialised(), "Setup should set up the websocket")
	assert.Error(t, ex.Setup(cfg), "Setup should reject setting up the websocket twice")

	for _, tc := range []struct {
		name    string
		subs    subscription.List
		futures bool
	}{
		{name: "wallets of all assets, not marked authenticated, between futures candles and a spot ticker", subs: subscription.List{{Enabled: true, Asset: asset.Futures, Channel: subscription.CandlesChannel, Interval: kline.OneMin}, {Enabled: true, Asset: asset.All, Channel: subscription.MyWalletChannel}, {Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel}}, futures: true},
		{name: "futures orders naming a pair, after a spot ticker", subs: subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel}, {Enabled: true, Asset: asset.Futures, Channel: subscription.MyOrdersChannel, Pairs: currency.Pairs{futuresTestPair}, Authenticated: true}}, futures: true},
		{name: "orders of all assets alone", subs: subscription.List{{Enabled: true, Asset: asset.All, Channel: subscription.MyOrdersChannel, Authenticated: true}}, futures: true},
		{name: "the default subscriptions", subs: defaultSubscriptions, futures: true},
		{name: "subscriptions saved before futures had any", subs: defaultSubscriptions[:6]},
		{name: "subscriptions for futures switched off", subs: subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel}, {Asset: asset.Futures, Channel: subscription.OrderbookChannel}}},
		{name: "futures candles, which GCT does not stream, beside a spot ticker", subs: subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel}, {Enabled: true, Asset: asset.Futures, Channel: subscription.CandlesChannel, Interval: kline.OneMin}}},
		{name: "a futures ticker beside a spot ticker", subs: subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.TickerChannel}, {Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel}}, futures: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			ex.SetDefaults()
			cfg, err := ex.GetStandardConfig()
			require.NoError(t, err, "GetStandardConfig must not error")
			cfg.Features = &config.FeaturesConfig{Subscriptions: tc.subs.Clone()}
			require.NoError(t, ex.Setup(cfg), "Setup must not error")
			assert.Equal(t, tc.futures, ex.IsAssetWebsocketSupported(asset.Futures), "Setup should leave futures to the websocket only with a subscription for it")
			assert.True(t, ex.IsAssetWebsocketSupported(asset.Spot), "Setup should leave spot to the websocket")
		})
	}
	t.Run("subscriptions for spot alone, with futures removed", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		ex.CurrencyPairs.Delete(asset.Futures)
		cfg, err := ex.GetStandardConfig()
		require.NoError(t, err, "GetStandardConfig must not error")
		cfg.Features = &config.FeaturesConfig{Subscriptions: defaultSubscriptions[:1].Clone()}
		assert.ErrorIs(t, ex.Setup(cfg), asset.ErrNotSupported, "Setup should return the error of switching off futures' websocket support")
	})
}

func TestSubscribesFutures(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		sub  *subscription.Subscription
		exp  bool
	}{
		{name: "futures tickers", sub: &subscription.Subscription{Asset: asset.Futures, Channel: subscription.TickerChannel}, exp: true},
		{name: "futures trades", sub: &subscription.Subscription{Asset: asset.Futures, Channel: subscription.AllTradesChannel}, exp: true},
		{name: "orders with spot as their asset", sub: &subscription.Subscription{Asset: asset.Spot, Channel: subscription.MyOrdersChannel}},
		{name: "a futures order book", sub: &subscription.Subscription{Asset: asset.Futures, Channel: subscription.OrderbookChannel}, exp: true},
		{name: "a futures order book by Kraken's name", sub: &subscription.Subscription{Asset: asset.Futures, Channel: wsFuturesFeedBook}, exp: true},
		{name: "one product's futures order book", sub: &subscription.Subscription{Asset: asset.Futures, Channel: subscription.OrderbookChannel, Pairs: currency.Pairs{futuresTestPair}}, exp: true},
		{name: "a futures order book at a depth", sub: &subscription.Subscription{Asset: asset.Futures, Channel: subscription.OrderbookChannel, Levels: 1000}},
		{name: "futures candles", sub: &subscription.Subscription{Asset: asset.Futures, Channel: subscription.CandlesChannel}},
		{name: "futures orders", sub: &subscription.Subscription{Asset: asset.Futures, Channel: subscription.MyOrdersChannel}, exp: true},
		{name: "futures fills", sub: &subscription.Subscription{Asset: asset.Futures, Channel: subscription.MyTradesChannel, Authenticated: true}, exp: true},
		{name: "futures wallets", sub: &subscription.Subscription{Asset: asset.Futures, Channel: subscription.MyWalletChannel, Authenticated: true}, exp: true},
		{name: "futures positions", sub: &subscription.Subscription{Asset: asset.Futures, Channel: wsFuturesFeedOpenPositions, Authenticated: true}, exp: true},
		{name: "futures notifications", sub: &subscription.Subscription{Asset: asset.Futures, Channel: wsFuturesFeedNotifications, Authenticated: true}, exp: true},
		{name: "futures orders by Kraken's name", sub: &subscription.Subscription{Asset: asset.Futures, Channel: wsFuturesFeedOpenOrders, Authenticated: true}, exp: true},
		{name: "futures fills by Kraken's name", sub: &subscription.Subscription{Asset: asset.Futures, Channel: wsFuturesFeedFills, Authenticated: true}, exp: true},
		{name: "futures wallets by Kraken's name", sub: &subscription.Subscription{Asset: asset.Futures, Channel: wsFuturesFeedBalances, Authenticated: true}, exp: true},
		{name: "orders of all assets", sub: &subscription.Subscription{Asset: asset.All, Channel: subscription.MyOrdersChannel}, exp: true},
		{name: "fills of all assets by Kraken's name", sub: &subscription.Subscription{Asset: asset.All, Channel: wsFuturesFeedFills}, exp: true},
		{name: "fills of all assets", sub: &subscription.Subscription{Asset: asset.All, Channel: subscription.MyTradesChannel, Authenticated: true}, exp: true},
		{name: "wallets of all assets", sub: &subscription.Subscription{Asset: asset.All, Channel: subscription.MyWalletChannel, Authenticated: true}, exp: true},
		{name: "positions of all assets", sub: &subscription.Subscription{Asset: asset.All, Channel: wsFuturesFeedOpenPositions, Authenticated: true}, exp: true},
		{name: "notifications of all assets", sub: &subscription.Subscription{Asset: asset.All, Channel: wsFuturesFeedNotifications, Authenticated: true}, exp: true},
		{name: "orders of all assets by Kraken's name", sub: &subscription.Subscription{Asset: asset.All, Channel: wsFuturesFeedOpenOrders, Authenticated: true}, exp: true},
		{name: "wallets of all assets by Kraken's name", sub: &subscription.Subscription{Asset: asset.All, Channel: wsFuturesFeedBalances, Authenticated: true}, exp: true},
		{name: "orders of all assets that name a pair", sub: &subscription.Subscription{Asset: asset.All, Channel: subscription.MyOrdersChannel, Pairs: currency.Pairs{wsTestPair}, Authenticated: true}, exp: true},
		{name: "tickers of all assets", sub: &subscription.Subscription{Asset: asset.All, Channel: subscription.TickerChannel}},
		{name: "spot orders", sub: &subscription.Subscription{Channel: subscription.MyOrdersChannel}},
		{name: "spot tickers", sub: &subscription.Subscription{Asset: asset.Spot, Channel: subscription.TickerChannel}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, subscribesFutures(tc.sub), "subscribesFutures should report whether the subscription is for futures")
		})
	}
}

func TestCancelSpotOrder(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, orderID, reply string
		exp                  order.Status
		err                  error
	}{
		{name: "cancelled", orderID: "OQCLML-BW3P3-BUCMWZ", reply: `{"error":[],"result":{"count":1}}`, exp: order.Cancelled},
		{name: "pending cancellation", orderID: "OYVGEW-VYV5B-UUEXSK", reply: `{"error":[],"result":{"count":1,"pending":true}}`, exp: order.PendingCancel},
		{name: "pending cancellation, not counted yet", orderID: "OYVGEW-VYV5B-UUEXSK", reply: `{"error":[],"result":{"count":0,"pending":true}}`, exp: order.PendingCancel},
		{name: "not cancelled", orderID: "OQCLML-BW3P3-BUCMWZ", reply: `{"error":[],"result":{"count":0}}`, err: order.ErrCancelFailed},
		{name: "refused", orderID: "OUNKNO-WN000-000000", reply: `{"error":["EOrder:Unknown order"]}`, err: order.ErrOrderNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTradingRequestServer(t, "/0/private/CancelOrder", `{"txid":"`+tc.orderID+`"}`, tc.reply)
			got, err := ex.cancelSpotOrder(t.Context(), &CancelExistingOrderRequest{TransactionID: tc.orderID})
			require.ErrorIs(t, err, tc.err, "cancelSpotOrder must return the expected error")
			assert.Equal(t, tc.exp, got, "cancelSpotOrder should report the order as Kraken replied")
		})
	}
}

func TestReadCancelledSpotOrders(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		connected     bool
		connecting    bool
		authenticated bool
		read          bool
		openFirst     bool
	}{
		{name: "connected authenticated websocket", connected: true, authenticated: true, read: true},
		{name: "authenticated websocket still connecting", connecting: true, authenticated: true, read: true},
		{name: "connected authenticated websocket, the order open at the first read", connected: true, authenticated: true, read: true, openFirst: true},
		{name: "authenticated websocket still connecting, the order open at the first read", connecting: true, authenticated: true, read: true, openFirst: true},
		{name: "connected websocket without authenticated use", connected: true},
		{name: "websocket still connecting without authenticated use", connecting: true},
		{name: "authenticated websocket not connected", authenticated: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			replies, reads := []string{queryOrdersReply(t, "canceled", 4, 0.2766)}, [][]string{{finishedSpotOrderID}}
			if tc.openFirst {
				// A read finding the order still open is retried while the websocket is connected or connecting
				replies, reads = append([]string{queryOrdersReply(t, "open", 4, 0)}, replies...), append(reads, []string{finishedSpotOrderID})
			}
			server := &finishedSpotOrdersServer{replies: replies}
			var ex *Exchange
			switch {
			case tc.connected:
				ex = newRESTCancelTestExchange(t, server.handle(t))
			case tc.connecting:
				ex = newConnectingRESTCancelTestExchange(t, server.handle(t))
			default:
				ex = newHTTPTestExchange(t, server.handle(t))
				seedTestAssetNames(ex)
				ex.spotOrders.interval = time.Millisecond
			}
			ex.Websocket.SetCanUseAuthenticatedEndpoints(tc.authenticated)
			ex.readCancelledSpotOrders(t.Context(), finishedSpotOrderID)
			assert.True(t, ex.finishedSpotOrders.Contains(finishedSpotOrderID), "readCancelledSpotOrders should remember the order whether it is read or not")
			if !tc.read {
				ex.spotOrders.mu.Lock()
				defer ex.spotOrders.mu.Unlock()
				assert.Empty(t, ex.spotOrders.accounts, "readCancelledSpotOrders should ask for no read")
				return
			}
			var fee float64
			assert.Eventually(t, func() bool {
				for _, payload := range relayed(ex) {
					if d, ok := payload.(*order.Detail); ok && d.OrderID == finishedSpotOrderID {
						fee = d.Fee
					}
				}
				return fee != 0
			}, testOperationTimeout, time.Millisecond, "the read should relay the cancelled order")
			assert.Equal(t, 0.2766, fee, "the read should relay the order's fee")
			assert.Equal(t, reads, server.allReads(t, ex), "the cancelled order should be read until a read finds it finished")
		})
	}

	t.Run("more orders than a snapshot lists fills", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		orderIDs := make([]string, 101)
		for i := range orderIDs {
			orderIDs[i] = strconv.Itoa(i)
		}
		ex.readCancelledSpotOrders(t.Context(), orderIDs...)
		for _, id := range orderIDs {
			assert.Truef(t, ex.finishedSpotOrders.Contains(id), "readCancelledSpotOrders should remember order %s", id)
		}
	})
}

func TestFuturesCandles(t *testing.T) {
	t.Parallel()
	start, end := time.Unix(1791504000, 0), time.Unix(1791511200, 0)
	ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		assert.True(t, strings.HasSuffix(r.URL.Path, "/charts/v1/trade/PF_XBTUSD/1h"), "futuresCandles should request the market's trade candles")
		assert.Equal(t, url.Values{"from": {"1791504000"}, "to": {"1791511199"}}, r.URL.Query(), "futuresCandles should end the range a second before end")
		_, err := w.Write([]byte(`{"candles":[{"time":1791504000000,"open":"82000.5","high":"82100","low":"81900","close":"82050","volume":"12.5"}],"more_candles":false}`))
		assert.NoError(t, err, "Write should not error")
	})
	candles, err := ex.futuresCandles(t.Context(), futuresTestPair, kline.OneHour, start, end)
	require.NoError(t, err, "futuresCandles must not error")
	assert.Equal(t, []kline.Candle{{Time: start, Open: 82000.5, High: 82100, Low: 81900, Close: 82050, Volume: 12.5}}, candles, "futuresCandles should convert each candle")
	_, err = ex.futuresCandles(t.Context(), currency.EMPTYPAIR, kline.OneHour, start, end)
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "futuresCandles should return the request's error")
}

func TestIsPerpetual(t *testing.T) {
	t.Parallel()
	assert.True(t, e.isPerpetual(futuresTestPair), "isPerpetual should report a linear perpetual")
	assert.True(t, e.isPerpetual(piXBTUSDPair), "isPerpetual should report an inverse perpetual")
	assert.False(t, e.isPerpetual(currency.NewPairWithDelimiter("FI", "XBTUSD_261225", currency.UnderscoreDelimiter)), "isPerpetual should not report a fixed maturity future")
}

func TestSpotTrades(t *testing.T) {
	t.Parallel()
	trades := &RecentTradesResponse{Trades: map[string][]RecentTrade{"XXBTZUSD": {
		{Price: 81720.1, Volume: 0.00029992, Time: types.Time(time.Unix(1791504601, 92063400)), Side: "b", OrderType: "l", TradeID: 110760685},
		{Price: 81723.4, Volume: 0.00005006, Time: types.Time(time.Unix(1791504605, 893529400)), Side: "s", OrderType: "m", TradeID: 110760687},
	}}}
	exp := []trade.Data{
		{TID: "110760685", Exchange: e.Name, CurrencyPair: spotTestPair, AssetType: asset.Spot, Side: order.Buy, Price: 81720.1, Amount: 0.00029992, Timestamp: time.Unix(1791504601, 92063400)},
		{TID: "110760687", Exchange: e.Name, CurrencyPair: spotTestPair, AssetType: asset.Spot, Side: order.Sell, Price: 81723.4, Amount: 0.00005006, Timestamp: time.Unix(1791504605, 893529400)},
	}
	assert.Equal(t, exp, e.spotTrades(trades, spotTestPair), "spotTrades should convert each trade with its side")
	assert.Empty(t, e.spotTrades(&RecentTradesResponse{}, spotTestPair), "spotTrades should return nothing without trades")
}

func TestOrderSideString(t *testing.T) {
	t.Parallel()
	for side, exp := range map[order.Side]string{order.Buy: "buy", order.Bid: "buy", order.Long: "buy", order.Sell: "sell", order.Ask: "sell", order.Short: "sell"} {
		t.Run(side.String(), func(t *testing.T) {
			t.Parallel()
			got, err := orderSideString(side)
			require.NoErrorf(t, err, "orderSideString must not error for %s", side)
			assert.Equalf(t, exp, got, "orderSideString should return the side Kraken takes for %s", side)
		})
	}
	for _, side := range []order.Side{order.UnknownSide, order.AnySide} {
		t.Run(side.String(), func(t *testing.T) {
			t.Parallel()
			_, err := orderSideString(side)
			assert.ErrorIsf(t, err, order.ErrSideIsInvalid, "orderSideString should reject %s", side)
		})
	}
}
