package kraken

import (
	"cmp"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"net/url"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/standin"
	"github.com/thrasher-corp/gocryptotrader/types"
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

	spotTestPair    = currency.NewPair(currency.XBT, currency.USD)
	futuresTestPair = currency.NewPairWithDelimiter("PF", "XBTUSD", currency.UnderscoreDelimiter)
	// futuresUnlistedPair is on a contract the available pairs lack
	futuresUnlistedPair = currency.NewPairWithDelimiter("PF", "ZORAUSD", currency.UnderscoreDelimiter)
	// partialTestPairs hold a base or a quote alone, which requests reject rather than send as malformed symbols
	partialTestPairs = []currency.Pair{{Base: currency.XBT}, {Quote: currency.USD}}
)

// testWaitTimeout bounds how long a test waits for the exchange to finish work, whether done in the background or
// paging through recorded responses. It is generous, as the package's tests start together and, under -race, sonic
// compiles each type's decoder on first use behind one lock, which can hold that work up for several seconds
const testWaitTimeout = 30 * time.Second

// testOperationTimeout gives an operation of several requests, or a read held while others are made, more time to finish
// than testWaitTimeout gives a single one
const testOperationTimeout = 2 * time.Minute

// configureTestExchange serves an exchange from the recorded responses in testdata/http.json in mock tests, signing
// with placeholder credentials so authenticated endpoints run against their recorded responses too. Live tests use
// authenticated endpoints when credentials are supplied, and every exchange holding them signs through e's requester,
// as Kraken expects each key's nonces to increase
func configureTestExchange(ex *Exchange) error {
	if !mockTests {
		if apiCredentials.Key != "" && apiCredentials.Secret != "" {
			sharedtestvalues.SetTestCredentials(ex, apiCredentials)
			if ex != e {
				return ex.SetRequester(e.Requester)
			}
		}
		return nil
	}
	// Kraken secrets are base64 encoded
	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "mock-api-key", Secret: "bW9jay1hcGktc2VjcmV0"})
	// Recordings keep the fixture's longest lists whole, such as the 16 daily candles recorded for the spot weeks case
	ex.HTTPMockDataSliceLimit = 16
	if err := testexch.MockHTTPInstance(ex); err != nil {
		return err
	}
	server, err := ex.API.Endpoints.GetURL(exchange.RestSpot)
	if err != nil {
		return err
	}
	// The recorder keys routes by the live request path, which keeps the futures endpoints' base paths
	for u, suffix := range map[exchange.URL]string{exchange.RestFutures: "/derivatives", exchange.RestFuturesSupplementary: "/api/"} {
		if err := ex.API.Endpoints.SetRunningURL(u.String(), server+suffix); err != nil {
			return err
		}
	}
	return nil
}

// newTestExchange returns an exchange set up from the test configuration under the test's name, so the stores it
// writes do not collide with other tests'. In mock tests its REST requests are served from the recorded responses
func newTestExchange(tb testing.TB) *Exchange {
	tb.Helper()
	ex := new(Exchange)
	require.NoError(tb, testexch.Setup(ex), "testexch.Setup must not error")
	ex.Name = tb.Name()
	require.NoError(tb, configureTestExchange(ex), "configureTestExchange must not error")
	return ex
}

func TestConfigureTestExchange(t *testing.T) {
	t.Parallel()
	shared := e.Requester
	first, second := newTestExchange(t), newTestExchange(t)
	assert.Same(t, shared, e.Requester, "configureTestExchange should leave the shared exchange's requester in place")
	if !mockTests && apiCredentials.Key != "" && apiCredentials.Secret != "" {
		assert.Same(t, shared, first.Requester, "configureTestExchange should have an exchange holding the test credentials sign through the shared exchange's requester")
		assert.Same(t, shared, second.Requester, "configureTestExchange should have every exchange holding the test credentials sign through the shared exchange's requester")
		return
	}
	assert.NotSame(t, shared, first.Requester, "configureTestExchange should leave an exchange without the test credentials its own requester")
	assert.NotSame(t, shared, second.Requester, "configureTestExchange should leave every exchange without the test credentials its own requester")
	assert.NotSame(t, first.Requester, second.Requester, "configureTestExchange should give each exchange without the test credentials a requester of its own")

	t.Run("recording paths and list limit", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("configureTestExchange serves the recorded responses in mock tests only")
		}
		m, err := recordings()
		require.NoError(t, err, "testdata/http.json must load")
		var longest int
		var walk func(any)
		walk = func(v any) {
			switch v := v.(type) {
			case []any:
				if slices.ContainsFunc(v, func(x any) bool {
					switch x.(type) {
					case []any, map[string]any:
						return true
					}
					return false
				}) {
					longest = max(longest, len(v))
				}
				for _, x := range v {
					walk(x)
				}
			case map[string]any:
				for _, x := range v {
					walk(x)
				}
			}
		}
		for _, methods := range m.Routes {
			for _, responses := range methods {
				for _, r := range responses {
					var data any
					require.NoError(t, json.Unmarshal(r.Data, &data), "Unmarshal must not error")
					walk(data)
				}
			}
		}
		require.Greater(t, longest, 5, "the fixture must hold a list of objects or arrays longer than the recorder's default of five entries")
		for _, tc := range []struct {
			name string
			ex   *Exchange
		}{
			{"shared exchange", e},
			{"new exchange", first},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := tc.ex
				server, err := ex.API.Endpoints.GetURL(exchange.RestSpot)
				require.NoErrorf(t, err, "GetURL must not error for %s", ex.Name)
				for u, live := range map[exchange.URL]string{exchange.RestFutures: futuresAPIURL, exchange.RestFuturesSupplementary: futuresSupplementaryAPIURL} {
					t.Run(u.String(), func(t *testing.T) {
						t.Parallel()
						liveURL, err := url.Parse(live)
						require.NoErrorf(t, err, "Parse must not error for %s", u)
						got, err := ex.API.Endpoints.GetURL(u)
						require.NoErrorf(t, err, "GetURL must not error for %s's %s", ex.Name, u)
						assert.Equalf(t, server+liveURL.Path, got, "configureTestExchange should serve %s's %s under its live base path", ex.Name, u)
					})
				}
				assert.GreaterOrEqualf(t, ex.HTTPMockDataSliceLimit, longest, "configureTestExchange should let %s's recordings keep the fixture's longest lists whole", ex.Name)
			})
		}
	})
}

// testSecret is the private key of Kraken's documented signature example
const testSecret = "kQH5HW/8p1uGOVjbgWA7FunAmGO8lsSUXNsu3eow76sz84Q18fWxnyRzBHCd3pd5nE9qa99HAZtuZuj6F1huXg=="

// newHTTPTestExchange returns an exchange named after the test whose every REST endpoint handler serves, signing with
// testSecret, and whose requests time out after testWaitTimeout. The futures URL keeps Kraken's /derivatives prefix and
// the supplementary one its trailing slash, as the defaults do
func newHTTPTestExchange(t *testing.T, handler http.HandlerFunc) *Exchange {
	t.Helper()
	server := httptest.NewTestServer(t, handler)
	client := server.Client()
	client.Timeout = testWaitTimeout
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "testexch.Setup must not error")
	ex.Name = t.Name()
	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: "test-key", Secret: testSecret})
	require.NoError(t, ex.SetHTTPClient(client), "SetHTTPClient must not error")
	for u, suffix := range map[exchange.URL]string{
		exchange.RestSpot:                 "",
		exchange.RestFutures:              "/derivatives",
		exchange.RestFuturesSupplementary: "/api/",
	} {
		require.NoErrorf(t, ex.API.Endpoints.SetRunningURL(u.String(), server.URL+suffix), "SetRunningURL must not error for %s", u)
	}
	require.NoError(t, ex.DisableRateLimiter(), "DisableRateLimiter must not error")
	return ex
}

// newKeylessTestExchange returns an exchange without credentials, which fails the test on any request
func newKeylessTestExchange(t *testing.T) *Exchange {
	t.Helper()
	ex := newHTTPTestExchange(t, func(_ http.ResponseWriter, r *http.Request) {
		assert.Failf(t, "a request without credentials should not be sent", "%s", r.URL.Path)
	})
	ex.SkipAuthCheck = false
	ex.SetCredentials(&accounts.Credentials{})
	return ex
}

// testSlashedEndpoint checks that a request call sends to a spot endpoint saved with a slash at its end asks for path
func testSlashedEndpoint(t *testing.T, path string, call func(*Exchange) error) {
	t.Helper()
	ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, path, r.URL.RequestURI(), "the endpoint and the path should be joined by one slash")
		_, _ = w.Write([]byte("{}"))
	})
	slashed, err := ex.restURL(exchange.RestSpot, "/")
	require.NoError(t, err, "restURL must not error")
	require.NoError(t, ex.API.Endpoints.SetRunningURL(exchange.RestSpot.String(), slashed), "SetRunningURL must not error")
	require.NoError(t, call(ex), "a request to an endpoint saved with a slash at its end must not error")
}

// testRefusedRequest checks that call returns the error of a signed request refused by its status, or in its reply
func testRefusedRequest(t *testing.T, call func(*Exchange) error) {
	t.Helper()
	ex := newHTTPTestExchange(t, func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusUnauthorized) })
	assert.ErrorIs(t, call(ex), request.ErrAuthRequestFailed, "the error of a request refused by its status should be returned")
	assert.ErrorIs(t, call(newErrorReplyTestExchange(t)), errAPIResponse, "the error of a request refused in its reply should be returned")
}

func decodedTestSecret(t *testing.T) string {
	t.Helper()
	secret, err := base64.StdEncoding.DecodeString(testSecret)
	assert.NoError(t, err, "DecodeString should not error")
	return string(secret)
}

// errorAsTypeOf reports whether err wraps an error of the same type as want, for errors whose type depends on the JSON
// build
func errorAsTypeOf(err, want error) bool {
	return errors.As(err, reflect.New(reflect.TypeOf(want)).Interface())
}

func TestCheckPairFilter(t *testing.T) {
	t.Parallel()
	for _, pair := range []currency.Pair{currency.EMPTYPAIR, spotTestPair, futuresTestPair} {
		t.Run(cmp.Or(pair.String(), "empty"), func(t *testing.T) {
			t.Parallel()
			assert.NoErrorf(t, checkPairFilter(pair), "checkPairFilter should accept %q", pair)
		})
	}
	for _, pair := range partialTestPairs {
		t.Run(pair.String(), func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, checkPairFilter(pair), currency.ErrCurrencyCodeEmpty, "checkPairFilter should reject %q, which lacks a base or a quote", pair)
		})
	}
}

func TestIsFinite(t *testing.T) {
	t.Parallel()
	for _, v := range []float64{0, math.Copysign(0, -1), math.SmallestNonzeroFloat64, 1, math.MaxFloat64, -1, -math.MaxFloat64} {
		t.Run(strconv.FormatFloat(v, 'g', -1, 64), func(t *testing.T) {
			t.Parallel()
			assert.Truef(t, isFinite(v), "isFinite should accept %v", v)
		})
	}
	for _, v := range []float64{math.NaN(), math.Inf(1), math.Inf(-1)} {
		t.Run(strconv.FormatFloat(v, 'g', -1, 64), func(t *testing.T) {
			t.Parallel()
			assert.Falsef(t, isFinite(v), "isFinite should reject %v", v)
		})
	}
}

func TestIsFiniteNonNegative(t *testing.T) {
	t.Parallel()
	for _, v := range []float64{0, math.Copysign(0, -1), math.SmallestNonzeroFloat64, 1, math.MaxFloat64} {
		t.Run(strconv.FormatFloat(v, 'g', -1, 64), func(t *testing.T) {
			t.Parallel()
			assert.Truef(t, isFiniteNonNegative(v), "isFiniteNonNegative should accept %v", v)
		})
	}
	for _, v := range []float64{-math.SmallestNonzeroFloat64, -1, -math.MaxFloat64, math.NaN(), math.Inf(1), math.Inf(-1)} {
		t.Run(strconv.FormatFloat(v, 'g', -1, 64), func(t *testing.T) {
			t.Parallel()
			assert.Falsef(t, isFiniteNonNegative(v), "isFiniteNonNegative should reject %v", v)
		})
	}
}

func TestIsFinitePositive(t *testing.T) {
	t.Parallel()
	for _, v := range []float64{math.SmallestNonzeroFloat64, 1, math.MaxFloat64} {
		t.Run(strconv.FormatFloat(v, 'g', -1, 64), func(t *testing.T) {
			t.Parallel()
			assert.Truef(t, isFinitePositive(v), "isFinitePositive should accept %v", v)
		})
	}
	for _, v := range []float64{0, math.Copysign(0, -1), -math.SmallestNonzeroFloat64, -1, -math.MaxFloat64, math.NaN(), math.Inf(1), math.Inf(-1)} {
		t.Run(strconv.FormatFloat(v, 'g', -1, 64), func(t *testing.T) {
			t.Parallel()
			assert.Falsef(t, isFinitePositive(v), "isFinitePositive should reject %v", v)
		})
	}
}

func TestSpotSignature(t *testing.T) {
	t.Parallel()
	secret := decodedTestSecret(t)
	for _, tc := range []struct {
		name, requestURI, nonce, body, exp string
	}{
		{
			name:       "documented example",
			requestURI: "/0/private/AddOrder",
			nonce:      "1616492376594",
			body:       "nonce=1616492376594&ordertype=limit&pair=XBTUSD&price=37500&type=buy&volume=1.25",
			exp:        "4/dpxb3iT4tp/ZCVEwSnEsLxx0bqyhLpdfOpc6fn7OR8+UClSV5n9E6aSS8MPtnRfp32bAb0nmbRn6H8ndwLUQ==",
		},
		{
			name:       "JSON body and query string",
			requestURI: "/0/private/BalanceEx?account_id=WX6V-JUKW-KKPB-QE36",
			nonce:      "1616492376594",
			body:       `{"nonce":1616492376594}`,
			exp:        "mDKg80CLShRldrIGu7taGp/GfMXUwqa53OEktcFfiiAJpU89rGT78n4oS/sEceeBmue9I87upd8KZ0OhfvlPxg==",
		},
		{
			name:       "nested query string without a body",
			requestURI: "/funding/v1/methods/withdraw?asset%5Bclass%5D=currency&asset%5Bname%5D=USDC&limit=50",
			nonce:      "1791504602000000000",
			exp:        "ZDMDcR+vhL/pc5gQTi+RiuIVfTVW4HY/I8OHyuNzm+gVzPDwsnUDc6zH/BiYQaXblbP8LTrLbkGYA2oOzwaFvQ==",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := spotSignature(secret, tc.requestURI, tc.nonce, []byte(tc.body))
			require.NoError(t, err, "spotSignature must not error")
			assert.Equal(t, tc.exp, got, "spotSignature should match the independently computed signature")
		})
	}
}

func TestFuturesSignature(t *testing.T) {
	t.Parallel()
	got, err := futuresSignature(decodedTestSecret(t), "cliOrdId=my%20order&orderType=lmt&side=buy&size=1&symbol=PF_XBTUSD", "1791504602000000000", "/api/v3/sendorder")
	require.NoError(t, err, "futuresSignature must not error")
	assert.Equal(t, "JaLvzoQkt+4mGbjR2lbd0+v+qrg/EI45lbWYKYx0d4YF3mUu1aOyyN3tPuQCQzrrZf/zvGBld0CFsf6Xum++jQ==", got, "futuresSignature should match the independently computed signature")
}

// checkSpotSignedRequest asserts a Spot REST private, Funding (Beta) or Affiliate REST request carries the key and a
// signature over its URI, nonce and body, returning the body. Handlers run on the server's goroutine, so it only asserts
func checkSpotSignedRequest(t *testing.T, r *http.Request, nonce func(body []byte) string) []byte {
	t.Helper()
	body, err := io.ReadAll(r.Body)
	assert.NoError(t, err, "ReadAll should not error")
	assert.Equal(t, "test-key", r.Header.Get("API-Key"), "API-Key should be the key")
	expected, err := spotSignature(decodedTestSecret(t), r.URL.RequestURI(), nonce(body), body)
	assert.NoError(t, err, "spotSignature should not error")
	assert.Equal(t, expected, r.Header.Get("API-Sign"), "API-Sign should sign the request URI, nonce and body")
	return body
}

func TestSendAuthenticatedHTTPRequest(t *testing.T) {
	t.Parallel()
	ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method, "Method should be POST")
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"), "Content-Type should be JSON")
		body := checkSpotSignedRequest(t, r, func(body []byte) string {
			var payload struct {
				Nonce json.RawMessage `json:"nonce"`
			}
			assert.NoError(t, json.Unmarshal(body, &payload), "Unmarshal should not error")
			return string(payload.Nonce)
		})
		var payload map[string]any
		assert.NoError(t, json.Unmarshal(body, &payload), "Unmarshal should not error")
		assert.Contains(t, payload, "nonce", "body should carry the nonce")
		switch r.URL.Path {
		case "/0/private/Success":
			assert.Equal(t, "WX6V-JUKW-KKPB-QE36", r.URL.Query().Get("account_id"), "account_id should be sent in the query")
			assert.Equal(t, "XBTUSD", payload["pair"], "body should carry the parameters")
			_, _ = w.Write([]byte(`{"error":["WGeneral:Deprecated field"],"result":{"count":2}}`))
		case "/0/private/Errors":
			_, _ = w.Write([]byte(`{"error":["EOrder:Unknown order","EGeneral:Invalid arguments:volume"]}`))
		case "/0/private/ErrorString":
			_, _ = w.Write([]byte(`{"error":"EAPI:Invalid key"}`))
		case "/0/private/Null":
			_, _ = w.Write([]byte(`{"error":[],"result":null}`))
		case "/0/private/Status":
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":["EService:Unavailable"]}`))
		}
	})

	var result struct {
		Count uint64 `json:"count"`
	}
	err := ex.SendAuthenticatedHTTPRequest(t.Context(), "/0/private/Success", url.Values{"account_id": {"WX6V-JUKW-KKPB-QE36"}}, map[string]any{"pair": "XBTUSD"}, &result)
	require.NoError(t, err, "SendAuthenticatedHTTPRequest must not error when only warned")
	assert.Equal(t, uint64(2), result.Count, "SendAuthenticatedHTTPRequest should decode the result")

	err = ex.SendAuthenticatedHTTPRequest(t.Context(), "/0/private/Errors", nil, nil, &result)
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr, "SendAuthenticatedHTTPRequest must return an APIError")
	assert.Equal(t, []string{"EOrder:Unknown order", "EGeneral:Invalid arguments:volume"}, apiErr.Errors, "APIError should hold every error")
	assert.ErrorIs(t, err, order.ErrOrderNotFound, "SendAuthenticatedHTTPRequest should match a mapped error")
	assert.ErrorIs(t, err, errAPIResponse, "SendAuthenticatedHTTPRequest should match errAPIResponse")

	err = ex.SendAuthenticatedHTTPRequest(t.Context(), "/0/private/ErrorString", nil, nil, &result)
	assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "SendAuthenticatedHTTPRequest should decode an error sent as a string")

	err = ex.SendAuthenticatedHTTPRequest(t.Context(), "/0/private/Null", nil, nil, &result)
	assert.ErrorIs(t, err, common.ErrNoResponse, "SendAuthenticatedHTTPRequest should reject a null result")

	err = ex.SendAuthenticatedHTTPRequest(t.Context(), "/0/private/Status", nil, nil, &result)
	assert.ErrorIs(t, err, errAPIResponse, "SendAuthenticatedHTTPRequest should return the API error of an error status")
	assert.ErrorIs(t, err, request.ErrBadStatus, "SendAuthenticatedHTTPRequest should keep the status error")
}

func TestSendSpotPrivateRequest(t *testing.T) {
	t.Parallel()
	type echo struct {
		Query string          `json:"query"`
		Body  json.RawMessage `json:"body"`
	}
	ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodPost, r.Method, "Method should be POST")
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"), "Content-Type should be JSON")
		body := checkSpotSignedRequest(t, r, func(body []byte) string {
			var payload map[string]json.RawMessage
			assert.NoError(t, json.Unmarshal(body, &payload), "Unmarshal should not error")
			n, err := strconv.ParseInt(string(payload["nonce"]), 10, 64)
			assert.NoError(t, err, "the body should carry the nonce under nonce as a JSON integer")
			assert.WithinDuration(t, time.Now(), time.Unix(0, n), time.Hour, "the nonce should count nanoseconds")
			return string(payload["nonce"])
		})
		switch r.URL.Path {
		case "/0/private/Echo":
			reply, err := json.Marshal(echo{Query: r.URL.RawQuery, Body: body})
			assert.NoError(t, err, "Marshal should not error")
			_, _ = w.Write(reply)
		case "/0/private/Envelope":
			_, _ = w.Write([]byte(`{"error":["EOrder:Unknown order"]}`))
		case "/0/private/Status":
			w.WriteHeader(http.StatusBadGateway)
			_, _ = w.Write([]byte(`{"error":["EService:Unavailable"]}`))
		case "/0/private/Raw":
			_, _ = w.Write([]byte("PK\x03\x04zip"))
		case "/0/private/AddOrder":
			assert.Fail(t, "a body that cannot be encoded should not be sent")
		}
	})

	t.Run("signed body and query", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			body map[string]any
			exp  map[string]string
		}{
			{name: "one parameter", body: map[string]any{"pair": "XBTUSD"}, exp: map[string]string{"pair": `"XBTUSD"`}},
			{name: "several parameters", body: map[string]any{"pair": "XBTUSD", "type": "buy", "volume": "1.25"}, exp: map[string]string{"pair": `"XBTUSD"`, "type": `"buy"`, "volume": `"1.25"`}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				body := maps.Clone(tc.body)
				var raw json.RawMessage
				err := ex.sendSpotPrivateRequest(t.Context(), "/0/private/Echo", url.Values{"account_id": {"WX6V-JUKW-KKPB-QE36"}}, body, &raw)
				require.NoError(t, err, "sendSpotPrivateRequest must not error")
				var sent echo
				require.NoError(t, json.Unmarshal(raw, &sent), "the echoed request must decode")
				assert.Equal(t, "account_id=WX6V-JUKW-KKPB-QE36", sent.Query, "the query should be sent as given")
				var fields map[string]json.RawMessage
				require.NoError(t, json.Unmarshal(sent.Body, &fields), "the body sent must be a JSON object")
				assert.Len(t, fields, len(tc.exp)+1, "the body should carry the parameters and the nonce alone")
				for name, exp := range tc.exp {
					assert.JSONEqf(t, exp, string(fields[name]), "the body should carry the parameter %s", name)
				}
				assert.Equal(t, tc.body, body, "sendSpotPrivateRequest should leave the caller's body unchanged")
			})
		}
	})

	t.Run("query without a body", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, accountID, expQuery string
		}{
			{name: "account ID", accountID: "WX6V-JUKW-KKPB-QE36", expQuery: "account_id=WX6V-JUKW-KKPB-QE36"},
			{name: "account ID that needs escaping", accountID: "AA24 N84G HSBB 7ZDO", expQuery: "account_id=AA24+N84G+HSBB+7ZDO"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var raw json.RawMessage
				require.NoError(t, ex.sendSpotPrivateRequest(t.Context(), "/0/private/Echo", url.Values{"account_id": {tc.accountID}}, nil, &raw), "sendSpotPrivateRequest must not error")
				var sent echo
				require.NoError(t, json.Unmarshal(raw, &sent), "the echoed request must decode")
				assert.Equal(t, tc.expQuery, sent.Query, "the query should be sent encoded, as signed")
				var fields map[string]json.RawMessage
				require.NoError(t, json.Unmarshal(sent.Body, &fields), "the body sent must be a JSON object")
				assert.Len(t, fields, 1, "the body should carry the nonce alone")
			})
		}
	})

	t.Run("an endpoint saved with a slash at its end", func(t *testing.T) {
		t.Parallel()
		testSlashedEndpoint(t, "/0/private/Echo?account_id=WX6V-JUKW-KKPB-QE36", func(ex *Exchange) error {
			var raw json.RawMessage
			return ex.sendSpotPrivateRequest(t.Context(), "/0/private/Echo", url.Values{"account_id": {"WX6V-JUKW-KKPB-QE36"}}, nil, &raw)
		})
	})

	t.Run("nonces increase and replace the caller's", func(t *testing.T) {
		t.Parallel()
		withNonce := map[string]any{"nonce": 1}
		var nonces [2]uint64
		for i, body := range []map[string]any{nil, withNonce} {
			var raw json.RawMessage
			require.NoError(t, ex.sendSpotPrivateRequest(t.Context(), "/0/private/Echo", nil, body, &raw), "sendSpotPrivateRequest must not error")
			var sent echo
			require.NoError(t, json.Unmarshal(raw, &sent), "the echoed request must decode")
			var fields map[string]uint64
			require.NoError(t, json.Unmarshal(sent.Body, &fields), "the body sent must hold the nonce")
			nonces[i] = fields["nonce"]
		}
		assert.Greater(t, nonces[1], nonces[0], "each request should carry a greater nonce than the last, whatever nonce the caller sets")
		assert.Equal(t, map[string]any{"nonce": 1}, withNonce, "sendSpotPrivateRequest should leave the caller's body unchanged")
	})

	t.Run("reply stored undecoded", func(t *testing.T) {
		t.Parallel()
		var raw json.RawMessage
		require.NoError(t, ex.sendSpotPrivateRequest(t.Context(), "/0/private/Envelope", nil, nil, &raw), "sendSpotPrivateRequest must not error for an error envelope, which its callers decode")
		assert.JSONEq(t, `{"error":["EOrder:Unknown order"]}`, string(raw), "sendSpotPrivateRequest should store the reply as sent")
	})

	t.Run("error status", func(t *testing.T) {
		t.Parallel()
		var raw json.RawMessage
		err := ex.sendSpotPrivateRequest(t.Context(), "/0/private/Status", nil, nil, &raw)
		assert.ErrorIs(t, err, request.ErrBadStatus, "sendSpotPrivateRequest should return the status error")
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "sendSpotPrivateRequest should report the failure of a signed request")
		assert.JSONEq(t, `{"error":["EService:Unavailable"]}`, string(raw), "sendSpotPrivateRequest should store the error body for its callers to decode")
	})

	t.Run("error status for a file", func(t *testing.T) {
		t.Parallel()
		var raw []byte
		err := ex.sendSpotPrivateRequest(t.Context(), "/0/private/Status", nil, nil, &raw)
		assert.ErrorIs(t, err, request.ErrBadStatus, "sendSpotPrivateRequest should return the status error")
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "sendSpotPrivateRequest should report the failure of a signed request for a file")
	})

	t.Run("file", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			body map[string]any
		}{
			{name: "without parameters"},
			{name: "with an export ID", body: map[string]any{"id": "TCJA"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var raw []byte
				require.NoError(t, ex.sendSpotPrivateRequest(t.Context(), "/0/private/Raw", nil, tc.body, &raw), "sendSpotPrivateRequest must not error for a file")
				assert.Equal(t, "PK\x03\x04zip", string(raw), "sendSpotPrivateRequest should return the file as sent")
			})
		}
	})

	t.Run("body that cannot be encoded", func(t *testing.T) {
		t.Parallel()
		body := map[string]any{"price": math.NaN()}
		var raw json.RawMessage
		err := ex.sendSpotPrivateRequest(t.Context(), "/0/private/AddOrder", nil, body, &raw)
		assert.ErrorContains(t, err, "unsupported value: NaN", "sendSpotPrivateRequest should return the encoding error")
		_, encodeErr := json.Marshal(body)
		require.Error(t, encodeErr, "Marshal must refuse NaN")
		assert.Truef(t, errorAsTypeOf(err, encodeErr), "sendSpotPrivateRequest should wrap the encoding error, a %T", encodeErr)
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "sendSpotPrivateRequest should report the failure of a signed request")
	})

	t.Run("credentials unset", func(t *testing.T) {
		t.Parallel()
		var raw json.RawMessage
		assert.ErrorIs(t, newKeylessTestExchange(t).sendSpotPrivateRequest(t.Context(), "/0/private/Balance", nil, nil, &raw), exchange.ErrCredentialsAreEmpty, "sendSpotPrivateRequest should not send a request it cannot sign")
	})

	t.Run("spot endpoint unset", func(t *testing.T) {
		t.Parallel()
		noURL := newHTTPTestExchange(t, func(http.ResponseWriter, *http.Request) {
			assert.Fail(t, "a request without a spot endpoint should not be sent")
		})
		noURL.API.Endpoints = noURL.NewEndpoints()
		var raw json.RawMessage
		assert.ErrorIs(t, noURL.sendSpotPrivateRequest(t.Context(), "/0/private/Balance", nil, nil, &raw), exchange.ErrEndpointPathNotFound, "sendSpotPrivateRequest should not send a request without a spot endpoint")
	})

	t.Run("credentials from the caller's context", func(t *testing.T) {
		t.Parallel()
		keys := make(chan string, 1)
		ctxCreds := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			select {
			case keys <- r.Header.Get("API-Key"):
			default:
				assert.Fail(t, "sendSpotPrivateRequest should send one request")
			}
			_, _ = w.Write([]byte(`{"error":[],"result":{}}`))
		})
		ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "context-key", Secret: testSecret})
		var raw json.RawMessage
		require.NoError(t, ctxCreds.sendSpotPrivateRequest(ctx, "/0/private/Balance", nil, nil, &raw), "sendSpotPrivateRequest must not error")
		require.Len(t, keys, 1, "sendSpotPrivateRequest must send one request")
		assert.Equal(t, "context-key", <-keys, "sendSpotPrivateRequest should sign with the credentials in the caller's context")
	})

	t.Run("cancelled context", func(t *testing.T) {
		t.Parallel()
		unsent := newHTTPTestExchange(t, func(http.ResponseWriter, *http.Request) {
			assert.Fail(t, "a request whose context is cancelled should not be sent")
		})
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		var raw json.RawMessage
		assert.ErrorIs(t, unsent.sendSpotPrivateRequest(ctx, "/0/private/Balance", nil, nil, &raw), context.Canceled, "sendSpotPrivateRequest should return the cancellation of the caller's context")
	})

	t.Run("authentication support disabled", func(t *testing.T) {
		t.Parallel()
		disabled := newHTTPTestExchange(t, func(http.ResponseWriter, *http.Request) {
			assert.Fail(t, "a request without authentication support should not be sent")
		})
		disabled.SkipAuthCheck = false
		disabled.LoadedByConfig = true
		disabled.API.AuthenticatedSupport = false
		disabled.API.AuthenticatedWebsocketSupport = false
		var raw json.RawMessage
		assert.ErrorIs(t, disabled.sendSpotPrivateRequest(t.Context(), "/0/private/Balance", nil, nil, &raw), exchange.ErrAuthenticationSupportNotEnabled, "sendSpotPrivateRequest should not send a request while authentication support is disabled")
	})

	t.Run("the requester's next nonce, ahead of the clock", func(t *testing.T) {
		t.Parallel()
		nonces := make(chan string, 1)
		sequenced := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			body, err := io.ReadAll(r.Body)
			assert.NoError(t, err, "ReadAll should not error")
			var payload map[string]json.RawMessage
			assert.NoError(t, json.Unmarshal(body, &payload), "Unmarshal should not error")
			select {
			case nonces <- string(payload["nonce"]):
			default:
				assert.Fail(t, "sendSpotPrivateRequest should send one request")
			}
			_, _ = w.Write([]byte(`{"error":[],"result":{}}`))
		})
		ahead := sequenced.Requester.GetNonce(func() int64 { return time.Now().Add(10 * time.Second).UnixNano() })
		var raw json.RawMessage
		require.NoError(t, sequenced.sendSpotPrivateRequest(t.Context(), "/0/private/Balance", nil, nil, &raw), "sendSpotPrivateRequest must not error")
		require.Len(t, nonces, 1, "sendSpotPrivateRequest must send one request")
		assert.Equal(t, strconv.FormatInt(int64(ahead)+1, 10), <-nonces, "sendSpotPrivateRequest should send the requester's next nonce")
	})

	t.Run("account balance", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		var raw json.RawMessage
		require.NoError(t, e.sendSpotPrivateRequest(t.Context(), "/0/private/Balance", nil, map[string]any{"rebase_multiplier": "base"}, &raw), "sendSpotPrivateRequest must not error")
		if mockTests && !e.HTTPRecording {
			assert.JSONEq(t, `{"error":[],"result":{"ETH2.S":"198.3970800000","USD.M":"1213029.2780","XXBT":"1011.1908877900","ZUSD":"171288.6158"}}`, string(raw), "sendSpotPrivateRequest should store the reply as sent")
			return
		}
		var resp spotResponse
		require.NoError(t, json.Unmarshal(raw, &resp), "the reply must be a Spot REST envelope")
		assert.Empty(t, resp.Error, "the reply should hold no errors")
		var balances map[string]types.Number
		require.NoError(t, json.Unmarshal(resp.Result, &balances), "the reply's result must decode as balances")
		assert.NotNil(t, balances, "the reply should hold a balances object")
	})
}

func TestSendHTTPRequest(t *testing.T) {
	t.Parallel()
	ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method, "Method should be GET")
		assert.Empty(t, r.Header.Get("API-Key"), "a public request should not carry the key")
		reply := `{"error":["EQuery:Unknown asset pair"]}`
		if r.URL.Path == "/0/public/Time" {
			reply = `{"error":[],"result":{"unixtime":1791504602,"rfc1123":"Fri, 09 Oct 26 00:10:02 +0000"}}`
		}
		_, _ = w.Write([]byte(reply))
	})
	var result ServerTimeResponse
	require.NoError(t, ex.SendHTTPRequest(t.Context(), "/0/public/Time", &result), "SendHTTPRequest must not error")
	assert.Equal(t, ServerTimeResponse{UnixTime: types.Time(time.Unix(1791504602, 0)), RFC1123: "Fri, 09 Oct 26 00:10:02 +0000"}, result, "SendHTTPRequest should decode the result")
	err := ex.SendHTTPRequest(t.Context(), "/0/public/Ticker?pair=MOONUSD", &result)
	assert.ErrorIs(t, err, errAPIResponse, "SendHTTPRequest should return the error Kraken replies with")
	assert.ErrorIs(t, err, currency.ErrPairNotFound, "SendHTTPRequest should map the error Kraken replies with")
	t.Run("an endpoint saved with a slash at its end", func(t *testing.T) {
		t.Parallel()
		testSlashedEndpoint(t, "/0/public/Time", func(ex *Exchange) error { return ex.SendHTTPRequest(t.Context(), "/0/public/Time", nil) })
	})
}

func TestRestURL(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "testexch.Setup must not error")
	for _, tc := range []struct {
		name, saved, exp string
		ep               exchange.URL
	}{
		{name: "an endpoint saved without a slash at its end", ep: exchange.RestSpot, saved: "https://example.com", exp: "https://example.com/0/public/Time?a=1"},
		{name: "an endpoint saved with a slash at its end", ep: exchange.RestFuturesSupplementary, saved: "https://example.com/api/", exp: "https://example.com/api/0/public/Time?a=1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			require.NoError(t, ex.API.Endpoints.SetRunningURL(tc.ep.String(), tc.saved), "SetRunningURL must not error")
			got, err := ex.restURL(tc.ep, "/0/public/Time?a=1")
			require.NoError(t, err, "restURL must not error")
			assert.Equal(t, tc.exp, got, "restURL should join the endpoint and the path by one slash")
		})
	}
	t.Run("an endpoint the exchange doesn't have", func(t *testing.T) {
		t.Parallel()
		_, err := ex.restURL(exchange.EdgeCase1, "/0/public/Time")
		assert.ErrorIs(t, err, exchange.ErrEndpointPathNotFound, "restURL should refuse an endpoint the exchange doesn't have")
	})
}

func TestSendUnauthenticatedRequest(t *testing.T) {
	t.Parallel()
	ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, http.MethodGet, r.Method, "Method should be GET")
		r.Header.Del("Accept-Encoding")
		r.Header.Del("User-Agent")
		assert.Empty(t, r.Header, "a public request should carry no headers of its own")
		if r.URL.Path == "/api/charts/v1/refused" {
			w.WriteHeader(http.StatusNotFound)
		}
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]string{"path": r.URL.RequestURI()}), "Encode should not error")
	})
	for ep, path := range map[exchange.URL]string{
		exchange.RestSpot:                 "/0/public/Time?a=1",
		exchange.RestFutures:              "/derivatives/0/public/Time?a=1",
		exchange.RestFuturesSupplementary: "/api/0/public/Time?a=1",
	} {
		t.Run(ep.String(), func(t *testing.T) {
			t.Parallel()
			raw, err := ex.sendUnauthenticatedRequest(t.Context(), ep, "/0/public/Time?a=1")
			require.NoError(t, err, "sendUnauthenticatedRequest must not error")
			assert.JSONEq(t, `{"path":"`+path+`"}`, string(raw), "sendUnauthenticatedRequest should return the endpoint's response, its URL joined to the path by one slash")
		})
	}
	t.Run("an error status", func(t *testing.T) {
		t.Parallel()
		raw, err := ex.sendUnauthenticatedRequest(t.Context(), exchange.RestFuturesSupplementary, "/charts/v1/refused")
		require.ErrorIs(t, err, request.ErrBadStatus, "sendUnauthenticatedRequest must return an error status")
		assert.JSONEq(t, `{"path":"/api/charts/v1/refused"}`, string(raw), "sendUnauthenticatedRequest should return the body of an error status too")
	})
	t.Run("an endpoint the exchange doesn't have", func(t *testing.T) {
		t.Parallel()
		_, err := ex.sendUnauthenticatedRequest(t.Context(), exchange.EdgeCase1, "/0/public/Time")
		assert.ErrorIs(t, err, exchange.ErrEndpointPathNotFound, "sendUnauthenticatedRequest should refuse an endpoint the exchange doesn't have")
	})
}

func TestSendHeaderAuthenticatedHTTPRequest(t *testing.T) {
	t.Parallel()
	ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		nonce := r.Header.Get("API-Nonce")
		assert.NotEmpty(t, nonce, "API-Nonce should be sent")
		body := checkSpotSignedRequest(t, r, func([]byte) string { return nonce })
		switch r.URL.Path {
		case "/funding/v1/addresses":
			assert.Equal(t, http.MethodPost, r.Method, "Method should be POST")
			assert.Equal(t, "application/json", r.Header.Get("Content-Type"), "Content-Type should be JSON")
			assert.JSONEq(t, `{"name":"wallet"}`, string(body), "body should be the JSON request without a nonce")
			assert.Equal(t, "WX6V-JUKW-KKPB-QE36", r.URL.Query().Get("account_id"), "account_id should be sent in the query")
			_, _ = w.Write([]byte(`{"address_id":"AB7J4FF-BGM7G-V2JMIH","verified":true}`))
		case "/funding/v1/networks":
			assert.Equal(t, http.MethodGet, r.Method, "Method should be GET")
			assert.Empty(t, body, "a GET should not carry a body")
			assert.Empty(t, r.Header.Get("Content-Type"), "a GET should not carry a content type")
			w.Header().Set("Content-Type", "application/problem+json")
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"type":"tag:kraken.com,2025:InvalidKey","status":401,"title":"API: Invalid key","data":null,"source":"Gateway"}`))
		case "/funding/v1/withdrawals":
			_, _ = w.Write([]byte("null"))
		}
	})

	var result struct {
		AddressID string `json:"address_id"`
		Verified  bool   `json:"verified"`
	}
	err := ex.SendHeaderAuthenticatedHTTPRequest(t.Context(), http.MethodPost, "/funding/v1/addresses", url.Values{"account_id": {"WX6V-JUKW-KKPB-QE36"}}, map[string]string{"name": "wallet"}, &result)
	require.NoError(t, err, "SendHeaderAuthenticatedHTTPRequest must not error")
	assert.Equal(t, "AB7J4FF-BGM7G-V2JMIH", result.AddressID, "SendHeaderAuthenticatedHTTPRequest should decode the bare response")
	assert.True(t, result.Verified, "SendHeaderAuthenticatedHTTPRequest should decode the bare response")

	err = ex.SendHeaderAuthenticatedHTTPRequest(t.Context(), http.MethodGet, "/funding/v1/networks", nil, nil, &result)
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr, "SendHeaderAuthenticatedHTTPRequest must return an APIError for problem details")
	assert.Equal(t, &APIError{Errors: []string{"API: Invalid key"}, Type: "tag:kraken.com,2025:InvalidKey"}, apiErr, "APIError should hold the problem's title and type")
	assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "SendHeaderAuthenticatedHTTPRequest should match the problem type's mapped error")
	assert.ErrorIs(t, err, request.ErrBadStatus, "SendHeaderAuthenticatedHTTPRequest should keep the status error")
	t.Run("an endpoint saved with a slash at its end", func(t *testing.T) {
		t.Parallel()
		testSlashedEndpoint(t, "/funding/v1/addresses?account_id=WX6V-JUKW-KKPB-QE36", func(ex *Exchange) error {
			return ex.SendHeaderAuthenticatedHTTPRequest(t.Context(), http.MethodGet, "/funding/v1/addresses", url.Values{"account_id": {"WX6V-JUKW-KKPB-QE36"}}, nil, nil)
		})
	})
	t.Run("null reply", func(t *testing.T) {
		t.Parallel()
		var result map[string]any
		err := ex.SendHeaderAuthenticatedHTTPRequest(t.Context(), http.MethodGet, "/funding/v1/withdrawals", nil, nil, &result)
		assert.ErrorIs(t, err, common.ErrNoResponse, "SendHeaderAuthenticatedHTTPRequest should reject a null response")
	})
	t.Run("credentials unset", func(t *testing.T) {
		t.Parallel()
		err := newKeylessTestExchange(t).SendHeaderAuthenticatedHTTPRequest(t.Context(), http.MethodGet, "/funding/v1/addresses", nil, nil, nil)
		assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "SendHeaderAuthenticatedHTTPRequest should return the credentials error")
	})
}

// assertFuturesSigned checks that a Derivatives REST request carries the test key, a nonce and their signature
func assertFuturesSigned(t *testing.T, r *http.Request) {
	t.Helper()
	assert.Equal(t, "test-key", r.Header.Get("APIKey"), "APIKey should be the key")
	nonce := r.Header.Get("Nonce")
	n, err := strconv.ParseInt(nonce, 10, 64)
	assert.NoError(t, err, "Nonce should be a decimal integer")
	assert.WithinDuration(t, time.Now(), time.Unix(0, n), time.Hour, "Nonce should count nanoseconds")
	expected, err := futuresSignature(decodedTestSecret(t), r.URL.RawQuery, nonce, strings.TrimPrefix(r.URL.Path, "/derivatives"))
	assert.NoError(t, err, "futuresSignature should not error")
	assert.Equal(t, expected, r.Header.Get("Authent"), "Authent should sign the query string, nonce and endpoint path")
}

func TestSendFuturesAuthenticatedHTTPRequest(t *testing.T) {
	t.Parallel()
	const sendOrderReply = `{"result":"success","serverTime":"2026-10-09T00:07:39.15Z","sendStatus":{"status":"placed"}}`
	ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		assertFuturesSigned(t, r)
		switch r.URL.Path {
		case "/derivatives/api/v3/sendorder":
			assert.Equal(t, http.MethodPost, r.Method, "Method should be POST")
			const expQuery = "cliOrdId=my%20order&symbol=PF_XBTUSD"
			assert.Equal(t, expQuery, r.URL.RawQuery, "a space should be percent-encoded rather than sent as a plus sign")
			assert.Equal(t, "algo-1", r.Header.Get("algoId"), "the optional headers should be sent")
			_, _ = w.Write([]byte(sendOrderReply))
		case "/derivatives/api/v3/accounts":
			_, _ = w.Write([]byte(`{"result":"error","error":"authenticationError","serverTime":"2026-10-09T00:07:39.15Z"}`))
		case "/derivatives/api/v3/codes":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"result":"error","serverTime":"2026-10-09T00:07:39.15Z","errors":[{"code":95,"message":"Account is not permitted"},"invalidArgument"]}`))
		case "/api/history/v3/executions":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"status":"unauthorized","reason":"You are not authorized to access this endpoint."}`))
		}
	})

	var result struct {
		SendStatus struct {
			Status string `json:"status"`
		} `json:"sendStatus"`
	}
	err := ex.SendFuturesAuthenticatedHTTPRequest(t.Context(), exchange.RestFutures, http.MethodPost, "/api/v3/sendorder", url.Values{"symbol": {"PF_XBTUSD"}, "cliOrdId": {"my order"}}, map[string]string{"algoId": "algo-1"}, &result)
	require.NoError(t, err, "SendFuturesAuthenticatedHTTPRequest must not error")
	assert.Equal(t, "placed", result.SendStatus.Status, "SendFuturesAuthenticatedHTTPRequest should decode the response")

	err = ex.SendFuturesAuthenticatedHTTPRequest(t.Context(), exchange.RestFutures, http.MethodGet, "/api/v3/accounts", nil, nil, &result)
	assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "SendFuturesAuthenticatedHTTPRequest should report an error result sent with a success status")

	err = ex.SendFuturesAuthenticatedHTTPRequest(t.Context(), exchange.RestFutures, http.MethodPost, "/api/v3/codes", nil, nil, &result)
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr, "SendFuturesAuthenticatedHTTPRequest must return an APIError")
	assert.Equal(t, []string{"code 95: Account is not permitted", "invalidArgument"}, apiErr.Errors, "APIError should hold coded and plain errors")

	err = ex.SendFuturesAuthenticatedHTTPRequest(t.Context(), exchange.RestFuturesSupplementary, http.MethodGet, "/history/v3/executions", nil, nil, &result)
	require.ErrorAs(t, err, &apiErr, "SendFuturesAuthenticatedHTTPRequest must return an APIError for a history error")
	assert.Equal(t, []string{"You are not authorized to access this endpoint."}, apiErr.Errors, "APIError should hold the history API's reason")
	assert.Equal(t, "unauthorized", apiErr.Type, "APIError should hold the history API's status as its type")
	assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "an unauthorised history request should be an authentication failure")
}

func TestSendFuturesAuthenticatedRequest(t *testing.T) {
	t.Parallel()
	const sendOrderReply = `{"result":"success","serverTime":"2026-10-09T00:07:39.15Z","sendStatus":{"status":"placed"}}`
	type echo struct {
		Path        string `json:"path"`
		Method      string `json:"method"`
		Query       string `json:"query"`
		Body        string `json:"body"`
		AlgorithmID string `json:"algoId"`
		RequestID   string `json:"requestId"`
	}
	const jsonFile = `{"logs": [{"id": 1, "amount": "0.10000000"}]}`
	ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		assertFuturesSigned(t, r)
		switch r.URL.Path {
		case "/derivatives/api/v3/sendorder":
			assert.Equal(t, http.MethodPost, r.Method, "Method should be POST")
			const expQuery = "cliOrdId=my%20order&symbol=PF_XBTUSD"
			assert.Equal(t, expQuery, r.URL.RawQuery, "a space should be percent-encoded rather than sent as a plus sign")
			assert.Equal(t, "algo-1", r.Header.Get("algoId"), "the optional headers should be sent")
			_, _ = w.Write([]byte(sendOrderReply))
		case "/derivatives/api/v3/accounts":
			_, _ = w.Write([]byte(`{"result":"error","error":"authenticationError","serverTime":"2026-10-09T00:07:39.15Z"}`))
		case "/derivatives/api/v3/nocontent":
			w.WriteHeader(http.StatusNoContent)
		case "/api/history/v3/accountlogcsv":
			_, _ = w.Write([]byte("date,uid\n"))
		case "/api/history/v3/jsonfile":
			_, _ = w.Write([]byte(jsonFile))
		case "/api/history/v3/refused":
			w.WriteHeader(http.StatusUnauthorized)
			_, _ = w.Write([]byte(`{"status":"unauthorized","reason":"You are not authorized to access this endpoint."}`))
		case "/api/history/v3/forbidden":
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"result":"error","serverTime":"2026-10-09T00:07:39.15Z","errors":[{"code":95,"message":"Account is not permitted"}]}`))
		case "/api/history/v3/unavailable":
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte("<html>unavailable</html>"))
		case "/api/history/v3/empty":
			w.WriteHeader(http.StatusServiceUnavailable)
		default:
			body, err := io.ReadAll(r.Body)
			assert.NoError(t, err, "ReadAll should not error")
			reply, err := json.Marshal(echo{Path: r.URL.Path, Method: r.Method, Query: r.URL.RawQuery, Body: string(body), AlgorithmID: r.Header.Get("algoId"), RequestID: r.Header.Get("X-Request-ID")})
			assert.NoError(t, err, "Marshal should not error")
			_, _ = w.Write(reply)
		}
	})

	t.Run("decoded reply", func(t *testing.T) {
		t.Parallel()
		headers := map[string]string{"algoId": "algo-1"}
		var result json.RawMessage
		body, err := ex.sendFuturesAuthenticatedRequest(t.Context(), exchange.RestFutures, http.MethodPost, "/api/v3/sendorder", url.Values{"symbol": {"PF_XBTUSD"}, "cliOrdId": {"my order"}}, headers, &result, false)
		require.NoError(t, err, "sendFuturesAuthenticatedRequest must not error")
		assert.Nil(t, body, "sendFuturesAuthenticatedRequest should return no body when it decodes the reply")
		assert.JSONEq(t, sendOrderReply, string(result), "sendFuturesAuthenticatedRequest should decode the reply")
		assert.Equal(t, map[string]string{"algoId": "algo-1"}, headers, "sendFuturesAuthenticatedRequest should leave the caller's headers unchanged")
	})

	t.Run("signed requests", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			ep      exchange.URL
			method  string
			path    string
			params  url.Values
			headers map[string]string
			raw     bool
			exp     echo
		}{
			{
				name:   "history page after a continuation token",
				ep:     exchange.RestFuturesSupplementary,
				method: http.MethodGet,
				path:   "/history/v3/executions",
				params: url.Values{"since": {"1791504000000"}, "sort": {"asc"}, "continuation_token": {"MTc5MTUwNDAwMDQ1NS82MTcyNzE4NzY5MDE="}},
				exp:    echo{Path: "/api/history/v3/executions", Method: http.MethodGet, Query: "continuation_token=MTc5MTUwNDAwMDQ1NS82MTcyNzE4NzY5MDE%3D&since=1791504000000&sort=asc"},
			},
			{
				name:   "client order ID with spaces and a plus sign",
				ep:     exchange.RestFutures,
				method: http.MethodPost,
				path:   "/api/v3/cancelorder",
				params: url.Values{"cliOrdId": {"my grid order+1"}},
				exp:    echo{Path: "/derivatives/api/v3/cancelorder", Method: http.MethodPost, Query: "cliOrdId=my%20grid%20order%2B1"},
			},
			{
				name:   "PUT",
				ep:     exchange.RestFutures,
				method: http.MethodPut,
				path:   "/api/v3/pnlpreferences",
				params: url.Values{"symbol": {"PF_XBTUSD"}, "pnlPreference": {"USD"}},
				exp:    echo{Path: "/derivatives/api/v3/pnlpreferences", Method: http.MethodPut, Query: "pnlPreference=USD&symbol=PF_XBTUSD"},
			},
			{
				name:   "DELETE",
				ep:     exchange.RestFutures,
				method: http.MethodDelete,
				path:   "/api/v3/pnlpreferences",
				params: url.Values{"symbol": {"PF_XBTUSD"}},
				exp:    echo{Path: "/derivatives/api/v3/pnlpreferences", Method: http.MethodDelete, Query: "symbol=PF_XBTUSD"},
			},
			{
				name:    "optional headers without parameters",
				ep:      exchange.RestFutures,
				method:  http.MethodGet,
				path:    "/api/v3/openorders",
				headers: map[string]string{"algoId": "algo-1", "X-Request-ID": "request-1"},
				exp:     echo{Path: "/derivatives/api/v3/openorders", Method: http.MethodGet, AlgorithmID: "algo-1", RequestID: "request-1"},
			},
			{
				name:    "headers named as the signature's",
				ep:      exchange.RestFutures,
				method:  http.MethodPost,
				path:    "/api/v3/cancelallorders",
				params:  url.Values{"symbol": {"PF_XBTUSD"}},
				headers: map[string]string{"APIKey": "caller-key", "Authent": "caller-signature", "Nonce": "1"},
				exp:     echo{Path: "/derivatives/api/v3/cancelallorders", Method: http.MethodPost, Query: "symbol=PF_XBTUSD"},
			},
			{
				name:   "repeated parameter",
				ep:     exchange.RestFutures,
				method: http.MethodPost,
				path:   "/api/v3/orders/status",
				params: url.Values{"orderIds": {"c8a35168-8d52-4609-944f-4f9a5e3ffb5c", "d58d3c5f-5b4f-4f6b-9d77-47bf9f2bba21"}},
				exp:    echo{Path: "/derivatives/api/v3/orders/status", Method: http.MethodPost, Query: "orderIds=c8a35168-8d52-4609-944f-4f9a5e3ffb5c&orderIds=d58d3c5f-5b4f-4f6b-9d77-47bf9f2bba21"},
			},
			{
				name:   "batch order JSON",
				ep:     exchange.RestFutures,
				method: http.MethodPost,
				path:   "/api/v3/batchorder",
				params: url.Values{"json": {`{"batchOrder":[{"order":"cancel","order_id":"c8a35168-8d52-4609-944f-4f9a5e3ffb5c"}]}`}},
				exp:    echo{Path: "/derivatives/api/v3/batchorder", Method: http.MethodPost, Query: "json=%7B%22batchOrder%22%3A%5B%7B%22order%22%3A%22cancel%22%2C%22order_id%22%3A%22c8a35168-8d52-4609-944f-4f9a5e3ffb5c%22%7D%5D%7D"},
			},
			{
				name:   "continuation token with a slash and a plus sign",
				ep:     exchange.RestFuturesSupplementary,
				method: http.MethodGet,
				path:   "/history/v3/executions",
				params: url.Values{"continuation_token": {"MTc5MTUw/NDAwMDQ1+NS82MTcy"}},
				exp:    echo{Path: "/api/history/v3/executions", Method: http.MethodGet, Query: "continuation_token=MTc5MTUw%2FNDAwMDQ1%2BNS82MTcy"},
			},
			{
				name:    "file with parameters and optional headers",
				ep:      exchange.RestFuturesSupplementary,
				method:  http.MethodGet,
				path:    "/history/v3/export",
				params:  url.Values{"since": {"1791504000000"}},
				headers: map[string]string{"algoId": "algo-1", "X-Request-ID": "request-1"},
				raw:     true,
				exp:     echo{Path: "/api/history/v3/export", Method: http.MethodGet, Query: "since=1791504000000", AlgorithmID: "algo-1", RequestID: "request-1"},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var sent echo
				body, err := ex.sendFuturesAuthenticatedRequest(t.Context(), tc.ep, tc.method, tc.path, tc.params, tc.headers, &sent, tc.raw)
				require.NoError(t, err, "sendFuturesAuthenticatedRequest must not error")
				if tc.raw {
					require.NoError(t, json.Unmarshal(body, &sent), "the file returned must hold the echoed request")
				}
				assert.Equal(t, tc.exp, sent, "sendFuturesAuthenticatedRequest should send the request as signed, with the caller's headers and no body")
			})
		}
	})

	t.Run("reply of another shape", func(t *testing.T) {
		t.Parallel()
		var result []string
		_, err := ex.sendFuturesAuthenticatedRequest(t.Context(), exchange.RestFutures, http.MethodGet, "/api/v3/openorders", nil, nil, &result, false)
		decodeErr := json.Unmarshal([]byte(`{}`), new([]string))
		require.Error(t, decodeErr, "Unmarshal must refuse an object for a slice")
		assert.Truef(t, errorAsTypeOf(err, decodeErr), "sendFuturesAuthenticatedRequest should return the error decoding the reply, a %T", decodeErr)
	})

	t.Run("reply without content", func(t *testing.T) {
		t.Parallel()
		var result FuturesAccountsResponse
		body, err := ex.sendFuturesAuthenticatedRequest(t.Context(), exchange.RestFutures, http.MethodGet, "/api/v3/nocontent", nil, nil, &result, false)
		assert.ErrorIs(t, err, common.ErrNoResponse, "sendFuturesAuthenticatedRequest should report a reply without content for a destination")
		assert.Nil(t, body, "sendFuturesAuthenticatedRequest should return no body when it decodes the reply")
	})

	t.Run("error result", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			result any
		}{
			{name: "into a destination", result: new(FuturesAccountsResponse)},
			{name: "without a destination"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				body, err := ex.sendFuturesAuthenticatedRequest(t.Context(), exchange.RestFutures, http.MethodGet, "/api/v3/accounts", nil, nil, tc.result, false)
				assert.ErrorIs(t, err, errAPIResponse, "sendFuturesAuthenticatedRequest should report an error result sent with a success status")
				assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "sendFuturesAuthenticatedRequest should match the error result's mapped error")
				assert.Nil(t, body, "sendFuturesAuthenticatedRequest should return no body for an error result")
			})
		}
	})

	t.Run("file", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, path, exp string
			params          url.Values
		}{
			{name: "without parameters", path: "/history/v3/accountlogcsv", exp: "date,uid\n"},
			{name: "with conversion details", path: "/history/v3/accountlogcsv", params: url.Values{"conversion_details": {"true"}}, exp: "date,uid\n"},
			{name: "holding JSON", path: "/history/v3/jsonfile", exp: jsonFile},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				body, err := ex.sendFuturesAuthenticatedRequest(t.Context(), exchange.RestFuturesSupplementary, http.MethodGet, tc.path, tc.params, nil, nil, true)
				require.NoError(t, err, "sendFuturesAuthenticatedRequest must not error for a file")
				assert.Equal(t, tc.exp, string(body), "sendFuturesAuthenticatedRequest should return the file as sent")
			})
		}
	})

	t.Run("file with a result destination", func(t *testing.T) {
		t.Parallel()
		var result json.RawMessage
		body, err := ex.sendFuturesAuthenticatedRequest(t.Context(), exchange.RestFuturesSupplementary, http.MethodGet, "/history/v3/accountlogcsv", nil, nil, &result, true)
		require.NoError(t, err, "sendFuturesAuthenticatedRequest must not error for a file")
		assert.Equal(t, "date,uid\n", string(body), "sendFuturesAuthenticatedRequest should return the file as sent")
		assert.Nil(t, result, "sendFuturesAuthenticatedRequest should not decode a file into result")
	})

	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		historyRefusal := &APIError{Errors: []string{"You are not authorized to access this endpoint."}, Type: "unauthorized"}
		resultRefusal := &APIError{Errors: []string{"code 95: Account is not permitted"}}
		for _, tc := range []struct {
			name, path string
			raw        bool
			exp        *APIError
		}{
			{name: "request", path: "/history/v3/refused", exp: historyRefusal},
			{name: "file", path: "/history/v3/refused", raw: true, exp: historyRefusal},
			{name: "request with an error result", path: "/history/v3/forbidden", exp: resultRefusal},
			{name: "file with an error result", path: "/history/v3/forbidden", raw: true, exp: resultRefusal},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				body, err := ex.sendFuturesAuthenticatedRequest(t.Context(), exchange.RestFuturesSupplementary, http.MethodGet, tc.path, nil, nil, nil, tc.raw)
				var apiErr *APIError
				require.ErrorAs(t, err, &apiErr, "sendFuturesAuthenticatedRequest must return the error a refusal's body describes")
				assert.Equal(t, tc.exp, apiErr, "APIError should hold the errors and status the refusal's body describes")
				assert.ErrorIs(t, err, errAPIResponse, "sendFuturesAuthenticatedRequest should match errAPIResponse")
				assert.ErrorIs(t, err, request.ErrBadStatus, "sendFuturesAuthenticatedRequest should keep the status error")
				assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "sendFuturesAuthenticatedRequest should report the failure of a signed request")
				assert.Nil(t, body, "sendFuturesAuthenticatedRequest should return no body when refused")
			})
		}
	})

	t.Run("refused file without an error body", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, path string
		}{
			{name: "page", path: "/history/v3/unavailable"},
			{name: "empty body", path: "/history/v3/empty"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				body, err := ex.sendFuturesAuthenticatedRequest(t.Context(), exchange.RestFuturesSupplementary, http.MethodGet, tc.path, nil, nil, nil, true)
				assert.ErrorIs(t, err, request.ErrBadStatus, "sendFuturesAuthenticatedRequest should return the status error")
				assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "sendFuturesAuthenticatedRequest should report the failure of a signed request")
				assert.NotErrorIs(t, err, errAPIResponse, "sendFuturesAuthenticatedRequest should not report an API error for a body describing none")
				assert.Nil(t, body, "sendFuturesAuthenticatedRequest should return no file when refused")
			})
		}
	})

	t.Run("path that does not parse", func(t *testing.T) {
		t.Parallel()
		_, err := ex.sendFuturesAuthenticatedRequest(t.Context(), exchange.RestFutures, http.MethodGet, "/api/v3/%zz", nil, nil, nil, false)
		var urlErr *url.Error
		assert.ErrorAs(t, err, &urlErr, "sendFuturesAuthenticatedRequest should not send a request whose URL does not parse")
	})

	t.Run("credentials unset", func(t *testing.T) {
		t.Parallel()
		_, err := newKeylessTestExchange(t).sendFuturesAuthenticatedRequest(t.Context(), exchange.RestFutures, http.MethodGet, "/api/v3/accounts", nil, nil, nil, false)
		assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "sendFuturesAuthenticatedRequest should not send a request it cannot sign")
	})

	t.Run("endpoint unset", func(t *testing.T) {
		t.Parallel()
		noURL := newHTTPTestExchange(t, func(http.ResponseWriter, *http.Request) {
			assert.Fail(t, "a request without its endpoint should not be sent")
		})
		futuresURL, err := noURL.API.Endpoints.GetURL(exchange.RestFutures)
		require.NoError(t, err, "GetURL must not error")
		noURL.API.Endpoints = noURL.NewEndpoints()
		require.NoError(t, noURL.API.Endpoints.SetRunningURL(exchange.RestFutures.String(), futuresURL), "SetRunningURL must not error")
		_, err = noURL.sendFuturesAuthenticatedRequest(t.Context(), exchange.RestFuturesSupplementary, http.MethodGet, "/history/v3/executions", nil, nil, nil, false)
		assert.ErrorIs(t, err, exchange.ErrEndpointPathNotFound, "sendFuturesAuthenticatedRequest should not send a request without its endpoint")
	})

	t.Run("credentials from the caller's context", func(t *testing.T) {
		t.Parallel()
		keys := make(chan string, 1)
		ctxCreds := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			select {
			case keys <- r.Header.Get("APIKey"):
			default:
				assert.Fail(t, "sendFuturesAuthenticatedRequest should send one request")
			}
			_, _ = w.Write([]byte(`{"result":"success"}`))
		})
		ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "context-key", Secret: testSecret})
		_, err := ctxCreds.sendFuturesAuthenticatedRequest(ctx, exchange.RestFutures, http.MethodGet, "/api/v3/accounts", nil, nil, nil, false)
		require.NoError(t, err, "sendFuturesAuthenticatedRequest must not error")
		require.Len(t, keys, 1, "sendFuturesAuthenticatedRequest must send one request")
		assert.Equal(t, "context-key", <-keys, "sendFuturesAuthenticatedRequest should sign with the credentials in the caller's context")
	})

	t.Run("cancelled context", func(t *testing.T) {
		t.Parallel()
		unsent := newHTTPTestExchange(t, func(http.ResponseWriter, *http.Request) {
			assert.Fail(t, "a request whose context is cancelled should not be sent")
		})
		ctx, cancel := context.WithCancel(t.Context())
		cancel()
		_, err := unsent.sendFuturesAuthenticatedRequest(ctx, exchange.RestFutures, http.MethodGet, "/api/v3/accounts", nil, nil, nil, false)
		assert.ErrorIs(t, err, context.Canceled, "sendFuturesAuthenticatedRequest should return the cancellation of the caller's context")
	})

	t.Run("authentication support disabled", func(t *testing.T) {
		t.Parallel()
		disabled := newHTTPTestExchange(t, func(http.ResponseWriter, *http.Request) {
			assert.Fail(t, "a request without authentication support should not be sent")
		})
		disabled.SkipAuthCheck = false
		disabled.LoadedByConfig = true
		disabled.API.AuthenticatedSupport = false
		disabled.API.AuthenticatedWebsocketSupport = false
		_, err := disabled.sendFuturesAuthenticatedRequest(t.Context(), exchange.RestFutures, http.MethodGet, "/api/v3/accounts", nil, nil, nil, false)
		assert.ErrorIs(t, err, exchange.ErrAuthenticationSupportNotEnabled, "sendFuturesAuthenticatedRequest should not send a request while authentication support is disabled")
	})

	t.Run("nonce of the request's time", func(t *testing.T) {
		t.Parallel()
		var nonces []string
		clocked := newHTTPTestExchange(t, func(http.ResponseWriter, *http.Request) {
			assert.Fail(t, "the stand-in transport should answer the request")
		})
		require.NoError(t, clocked.SetHTTPClient(standin.Client(func(r *http.Request) (standin.Reply, error) {
			nonces = append(nonces, r.Header.Get("Nonce"))
			return standin.Reply{Status: http.StatusOK, Body: `{"result":"success"}`}, nil
		})), "SetHTTPClient must not error")
		synctest.Test(t, func(t *testing.T) {
			// The bubble's clock starts on a whole second, where a time cut to any unit reads the same
			time.Sleep(1234567891 * time.Nanosecond)
			sent := time.Now()
			_, err := clocked.sendFuturesAuthenticatedRequest(t.Context(), exchange.RestFutures, http.MethodGet, "/api/v3/accounts", nil, nil, nil, false)
			require.NoError(t, err, "sendFuturesAuthenticatedRequest must not error")
			assert.Equal(t, []string{strconv.FormatInt(sent.UnixNano(), 10)}, nonces, "sendFuturesAuthenticatedRequest should send the request's time in nanoseconds as its nonce")
		})
	})

	t.Run("futures accounts", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		var result *FuturesAccountsResponse
		body, err := e.sendFuturesAuthenticatedRequest(t.Context(), exchange.RestFutures, http.MethodGet, "/api/v3/accounts", nil, nil, &result, false)
		require.NoError(t, err, "sendFuturesAuthenticatedRequest must not error")
		assert.Nil(t, body, "sendFuturesAuthenticatedRequest should return no body when it decodes the reply")
		require.NotNil(t, result, "sendFuturesAuthenticatedRequest must decode the reply")
		raw, err := e.sendFuturesAuthenticatedRequest(t.Context(), exchange.RestFutures, http.MethodGet, "/api/v3/accounts", nil, nil, nil, true)
		require.NoError(t, err, "sendFuturesAuthenticatedRequest must not error for the reply as sent")
		if mockTests && !e.HTTPRecording {
			exp := FuturesCashAccount{Type: "cashAccount", Balances: map[string]types.Number{"xbt": 141.31756797, "xrp": 52465.1254}}
			assert.Equal(t, exp, result.Accounts.Cash, "sendFuturesAuthenticatedRequest should decode the recorded reply")
			assert.JSONEq(t, string(recordedResponse(t, "/derivatives/api/v3/accounts", "")), string(raw), "sendFuturesAuthenticatedRequest should return the recorded reply as sent")
			return
		}
		assert.Equal(t, "cashAccount", result.Accounts.Cash.Type, "sendFuturesAuthenticatedRequest should decode the cash account")
		var sent struct {
			Result string `json:"result"`
		}
		require.NoError(t, json.Unmarshal(raw, &sent), "the reply as sent must decode")
		assert.Equal(t, "success", sent.Result, "sendFuturesAuthenticatedRequest should return a successful reply as sent")
	})
}

func TestSendFuturesHTTPRequest(t *testing.T) {
	t.Parallel()
	ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
		assert.Empty(t, r.Header.Get("APIKey"), "a public request should not carry the key")
		switch r.URL.Path {
		case "/api/charts/v1/trade":
			_, _ = w.Write([]byte(`["PF_XBTUSD"]`))
		case "/derivatives/api/v3/tickers/PF_NOPE":
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"result":"error","error":"contractNotFound","serverTime":"2026-10-09T00:07:39.485Z"}`))
		}
	})
	var markets []string
	require.NoError(t, ex.SendFuturesHTTPRequest(t.Context(), exchange.RestFuturesSupplementary, "/charts/v1/trade", &markets), "SendFuturesHTTPRequest must not error")
	assert.Equal(t, []string{"PF_XBTUSD"}, markets, "SendFuturesHTTPRequest should join the supplementary URL's trailing slash and decode the response")

	err := ex.SendFuturesHTTPRequest(t.Context(), exchange.RestFutures, "/api/v3/tickers/PF_NOPE", &markets)
	assert.ErrorIs(t, err, currency.ErrPairNotFound, "SendFuturesHTTPRequest should match a mapped error")
	assert.ErrorIs(t, err, request.ErrBadStatus, "SendFuturesHTTPRequest should keep the status error")
}

// refusedBesideOthers are the fields that one request or another refuses beside others of the same argument
var refusedBesideOthers = []string{
	"ActivityDate", "AllUsers", "ClassifiedAssets", "ClassifiedPairs", "Cursor", "EndLedgerID", "EndOrderID", "EndTradeID", "FullBook",
	"NetworkGroupID", "NetworkID", "PairName", "PairNames", "StartLedgerID", "StartOrderID", "StartTradeID", "StatusFrom", "StatusTo", "WithCursor",
}

// fillArgument gives a request method's argument, with its fields and a slice's one element, values that requests take. It
// leaves out the fields in refusedBesideOthers
func fillArgument(v reflect.Value, text string) {
	switch arg := v.Addr().Interface().(type) {
	case *currency.Pair:
		*arg = spotTestPair
	case *currency.Code:
		*arg = currency.XBT
	case *FundingAsset:
		*arg = FundingAsset{Class: "currency", Name: currency.XBT}
	case *kline.Interval:
		*arg = kline.OneMin
	case *time.Duration:
		*arg = time.Minute
	case *time.Time:
		*arg = time.Now()
	default:
		switch v.Kind() {
		case reflect.Pointer:
			v.Set(reflect.New(v.Type().Elem()))
			fillArgument(v.Elem(), text)
		case reflect.Slice:
			v.Set(reflect.MakeSlice(v.Type(), 1, 1))
			fillArgument(v.Index(0), text)
		case reflect.Struct:
			for field, value := range v.Fields() {
				if !slices.Contains(refusedBesideOthers, field.Name) {
					fillArgument(value, text)
				}
			}
		case reflect.String:
			v.SetString(text)
		case reflect.Bool:
			v.SetBool(true)
		case reflect.Int32:
			v.SetInt(10)
		case reflect.Uint64:
			v.SetUint(10)
		case reflect.Float64:
			v.SetFloat(1)
		}
	}
}

// sentParameters returns a request's endpoint and the parameters in its JSON body, query and algorithm header, without the
// nonce
func sentParameters(t *testing.T, r *http.Request) map[string]any {
	t.Helper()
	sent := map[string]any{"endpoint": r.Method + r.URL.Path}
	body, err := io.ReadAll(r.Body)
	assert.NoError(t, err, "ReadAll should not error")
	if len(body) != 0 {
		assert.NoError(t, json.Unmarshal(body, &sent), "Unmarshal should not error")
	}
	params := r.URL.Query()
	if id := r.Header.Get("algoId"); id != "" {
		params.Set("algoId", id)
	}
	for name := range params {
		sent[name] = params.Get(name)
	}
	delete(sent, "nonce")
	return sent
}

// requestArguments returns the arguments a request method takes after its context, each filled, and the values they hold,
// for a test to leave out in turn
func requestArguments(method reflect.Type, text string) (args, values []reflect.Value) {
	for i := 2; i < method.NumIn(); i++ {
		arg := reflect.New(method.In(i)).Elem()
		fillArgument(arg, text)
		args = append(args, arg)
		if arg.Kind() != reflect.Pointer {
			values = append(values, arg)
			continue
		}
		for _, value := range arg.Elem().Fields() {
			values = append(values, value)
		}
	}
	return args, values
}

// TestRequestMethods checks that the exported REST request methods, apart from the wrapper's, carry their caller's key,
// send nothing for an argument left out, bar those that send a zero, and return the error of a refused request
func TestRequestMethods(t *testing.T) {
	t.Parallel()
	tested := []string{"SendFuturesAuthenticatedHTTPRequest", "SendFuturesHTTPRequest"} // Other tests check these, as they refuse every argument this test makes
	o := OrderParameters{OrderType: "market", Side: "buy", Volume: 1}
	requests := map[string]any{ // These refuse them too, so each gets a request of its own, and other tests check what it sends
		"AcceptFuturesRFQOffer":          &FuturesAcceptRFQOfferRequest{RFQUID: "a", Bid: new(1.0)},
		"AddFuturesAssignmentPreference": &FuturesAddAssignmentPreferenceRequest{ContractType: "flex", TimeFrame: "ALL"},
		"AddOrder":                       &AddOrderRequest{Pair: spotTestPair, Order: o},
		"AddOrderBatch":                  &AddOrderBatchRequest{Pair: spotTestPair, Orders: []OrderParameters{o, o}},
		"AmendOrder":                     &AmendOrderRequest{TransactionID: "a"},
		"CancelExistingOrder":            &CancelExistingOrderRequest{TransactionID: "a"},
		"CreateFundingWithdrawal":        &FundingWithdrawalRequest{Scope: FundingScope{MethodID: "a"}, AddressID: "a", Asset: FundingAsset{Class: "currency", Name: currency.USDC}, Amount: 5},
		"EditOrder":                      &EditOrderRequest{TransactionID: "a", Pair: spotTestPair},
		"FuturesBatchOrder":              &FuturesBatchOrderRequest{Instructions: []FuturesBatchInstruction{{Send: &FuturesBatchSendInstruction{OrderTag: "1", Symbol: futuresTestPair, Side: "buy", OrderType: "mkt", Size: 1}}}},
		"PlaceFuturesRFQOffer":           &FuturesPlaceRFQOfferRequest{RFQUID: "a", Bid: new(1.0)},
	}
	sentAsZero := []string{"address_details", "json", "limitPriceOffsetValue", "maxLeverage", "orders", "timeout"} // These carry a zero, or hold other parameters
	wrapper, base := reflect.TypeFor[exchange.IBotExchange](), reflect.TypeFor[*exchange.Base]()
	for method := range reflect.TypeFor[*Exchange]().Methods() {
		_, wrapped := wrapper.MethodByName(method.Name)
		_, promoted := base.MethodByName(method.Name)
		if wrapped || promoted || slices.Contains(tested, method.Name) || strings.HasPrefix(method.Name, "Websocket") ||
			method.Type.NumIn() < 2 || method.Type.In(1) != reflect.TypeFor[context.Context]() {
			continue
		}
		t.Run(method.Name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) { // Its clock stands still, so each request of a method carries the same times
				var sent map[string]any
				ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
					assert.Contains(t, []string{"", "another-key"}, r.Header.Get("API-Key")+r.Header.Get("APIKey"), "a signed request should carry its caller's key")
					assert.Nil(t, sent, "a refused request should not be sent again")
					sent = sentParameters(t, r)
					w.WriteHeader(http.StatusUnauthorized)
				})
				ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "another-key", Secret: testSecret})
				// call returns the parameters the method sends, or nil when it refuses args
				call := func(args ...reflect.Value) map[string]any {
					sent = nil
					results := method.Func.Call(append([]reflect.Value{reflect.ValueOf(ex), reflect.ValueOf(ctx)}, args...))
					err, _ := reflect.TypeAssert[error](results[len(results)-1])
					if sent == nil {
						require.Error(t, err, "arguments that send no request must be refused")
					} else {
						require.ErrorIs(t, err, request.ErrBadStatus, "the error of a refused request must be returned")
					}
					return sent
				}
				if req, ok := requests[method.Name]; ok {
					assert.NotNil(t, call(reflect.ValueOf(req)), "the request should be sent")
					return
				}
				text := "deposit"
				args, values := requestArguments(method.Type, text)
				empty := make([]reflect.Value, len(args))
				for i := range args {
					empty[i] = reflect.Zero(args[i].Type())
				}
				call(empty...) // Many methods take a nil request
				every := call(args...)
				if every == nil { // Some requests take an IIBAN
					text = "AA45N84GQK2VUN7A"
					args, values = requestArguments(method.Type, text)
					every = call(args...)
				}
				require.NotNil(t, every, "the request must be sent")
				if strings.HasSuffix(method.Name, "HTTPRequest") {
					return // It sends the path and the parameters it is given
				}
				for i := range values {
					args, values := requestArguments(method.Type, text)
					if values[i].IsZero() {
						continue
					}
					values[i].SetZero()
					less := call(args...)
					if less == nil {
						continue // The request needs the argument
					}
					assert.NotEqualf(t, every, less, "the request should not be the same without argument %d", i)
					for name, value := range less {
						if !slices.Contains(sentAsZero, name) && value != false && value != "false" {
							assert.Equalf(t, every[name], value, "%s should not change without argument %d", name, i)
						}
					}
				}
			})
		})
	}
}

// TestTimedOutRequestRetries checks that a write Kraken may have acted on is sent once when its reply comes too late or
// is a 429, and returns that outcome, while a read, a cancellation or a change that repeating leaves as it is, is sent
// again
func TestTimedOutRequestRetries(t *testing.T) {
	t.Parallel()
	spotOrder := OrderParameters{OrderType: "limit", Side: "buy", Volume: 0.001, Price: OrderPrice{Value: 60000}}
	identifiedSpotOrder, secondIdentifiedSpotOrder, referencedSpotOrder := spotOrder, spotOrder, spotOrder
	identifiedSpotOrder.ClientOrderID, secondIdentifiedSpotOrder.ClientOrderID, referencedSpotOrder.UserReference = "gct-retry-1", "gct-retry-2", 731
	deadline := time.Now().Add(30 * time.Second)
	send := FuturesBatchInstruction{Send: &FuturesBatchSendInstruction{OrderTag: "1", Symbol: futuresTestPair, Side: "buy", OrderType: "mkt", Size: 1}}
	identifiedSend := FuturesBatchInstruction{Send: &FuturesBatchSendInstruction{OrderTag: "1", Symbol: futuresTestPair, Side: "buy", OrderType: "mkt", Size: 1, ClientOrderID: "gct-retry-1", ReduceOnly: true}}
	edit := FuturesBatchInstruction{Edit: &FuturesBatchEditInstruction{OrderID: "a", Size: 2, QuantityMode: "ABSOLUTE"}}
	cancel := FuturesBatchInstruction{Cancel: &FuturesBatchCancelInstruction{OrderID: "b"}}
	type testCase struct {
		name string
		path string
		// sent is part of the query the request should carry, unescaped
		sent    string
		retried bool
		call    func(context.Context, *Exchange) error
	}
	tests := []testCase{
		{name: "AddOrder", path: "/0/private/AddOrder", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.AddOrder(ctx, &AddOrderRequest{Pair: spotTestPair, Order: spotOrder})
			return err
		}},
		{name: "AddOrder with a client order ID and a deadline", path: "/0/private/AddOrder", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.AddOrder(ctx, &AddOrderRequest{Pair: spotTestPair, Order: identifiedSpotOrder, Deadline: deadline})
			return err
		}},
		{name: "AddOrder with a user reference", path: "/0/private/AddOrder", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.AddOrder(ctx, &AddOrderRequest{Pair: spotTestPair, Order: referencedSpotOrder})
			return err
		}},
		{name: "EditOrder", path: "/0/private/EditOrder", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.EditOrder(ctx, &EditOrderRequest{TransactionID: "a", Pair: spotTestPair, Volume: 0.002})
			return err
		}},
		{name: "EditOrder by user reference", path: "/0/private/EditOrder", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.EditOrder(ctx, &EditOrderRequest{OrderUserReference: 731, NewUserReference: 731, Pair: spotTestPair, Volume: 0.002})
			return err
		}},
		{name: "AddOrderBatch", path: "/0/private/AddOrderBatch", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.AddOrderBatch(ctx, &AddOrderBatchRequest{Pair: spotTestPair, Orders: []OrderParameters{spotOrder, spotOrder}})
			return err
		}},
		{name: "AddOrderBatch with client order IDs and a deadline", path: "/0/private/AddOrderBatch", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.AddOrderBatch(ctx, &AddOrderBatchRequest{Pair: spotTestPair, Orders: []OrderParameters{identifiedSpotOrder, secondIdentifiedSpotOrder}, Deadline: deadline})
			return err
		}},
		{name: "SendFuturesOrder", path: "/derivatives/api/v3/sendorder", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.SendFuturesOrder(ctx, &FuturesSendOrderRequest{Symbol: futuresTestPair, Side: "buy", OrderType: "mkt", Size: 1})
			return err
		}},
		{name: "SendFuturesOrder with a client order ID and a deadline", path: "/derivatives/api/v3/sendorder", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.SendFuturesOrder(ctx, &FuturesSendOrderRequest{Symbol: futuresTestPair, Side: "buy", OrderType: "mkt", Size: 1, ClientOrderID: "gct-retry-1", ReduceOnly: true, ProcessBefore: deadline})
			return err
		}},
		{name: "FuturesBatchOrder placing an order", path: "/derivatives/api/v3/batchorder", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.FuturesBatchOrder(ctx, &FuturesBatchOrderRequest{Instructions: []FuturesBatchInstruction{send}})
			return err
		}},
		{name: "FuturesBatchOrder placing an order before other instructions", path: "/derivatives/api/v3/batchorder", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.FuturesBatchOrder(ctx, &FuturesBatchOrderRequest{Instructions: []FuturesBatchInstruction{send, cancel, edit}})
			return err
		}},
		{name: "FuturesBatchOrder placing an order with a client order ID and a deadline after other instructions", path: "/derivatives/api/v3/batchorder", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.FuturesBatchOrder(ctx, &FuturesBatchOrderRequest{Instructions: []FuturesBatchInstruction{cancel, edit, identifiedSend}, ProcessBefore: deadline})
			return err
		}},
		{name: "CreateFuturesRFQ", path: "/derivatives/api/v3/rfqs/open-rfqs", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CreateFuturesRFQ(ctx, &FuturesCreateRFQRequest{Legs: []FuturesRFQRequestedLeg{{Contract: futuresTestPair, Size: 1}}})
			return err
		}},
		{name: "PlaceFuturesRFQOffer", path: "/derivatives/api/v3/rfqs/place-offer/a", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.PlaceFuturesRFQOffer(ctx, &FuturesPlaceRFQOfferRequest{RFQUID: "a", Bid: new(60000.0)})
			return err
		}},
		{name: "AcceptFuturesRFQOffer", path: "/derivatives/api/v3/rfqs/open-rfqs/accept-offer/a", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.AcceptFuturesRFQOffer(ctx, &FuturesAcceptRFQOfferRequest{RFQUID: "a", Bid: new(60000.0)})
			return err
		}},
		{name: "FuturesWalletTransfer", path: "/derivatives/api/v3/transfer", call: func(ctx context.Context, ex *Exchange) error {
			return ex.FuturesWalletTransfer(ctx, &FuturesWalletTransferRequest{FromWallet: "cash", ToWallet: "flex", Currency: currency.XBT, Amount: 1})
		}},
		{name: "FuturesSubaccountTransfer", path: "/derivatives/api/v3/transfer/subaccount", call: func(ctx context.Context, ex *Exchange) error {
			return ex.FuturesSubaccountTransfer(ctx, &FuturesSubaccountTransferRequest{FromUser: "a", ToUser: "b", FromWallet: "cash", ToWallet: "cash", Currency: currency.XBT, Amount: 1})
		}},
		{name: "FuturesWithdrawToSpotWallet", path: "/derivatives/api/v3/withdrawal", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.FuturesWithdrawToSpotWallet(ctx, &FuturesWithdrawToSpotWalletRequest{Currency: currency.XBT, Amount: 1})
			return err
		}},
		{name: "WithdrawFunds", path: "/0/private/Withdraw", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.WithdrawFunds(ctx, &WithdrawFundsRequest{Asset: currency.XBT, Key: "cold", Amount: 1})
			return err
		}},
		{name: "WalletTransfer", path: "/0/private/WalletTransfer", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.WalletTransfer(ctx, currency.XBT, 1)
			return err
		}},
		{name: "AccountTransfer", path: "/0/private/AccountTransfer", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.AccountTransfer(ctx, &SubaccountTransferRequest{Asset: currency.XBT, Amount: 1, FromAccountID: "a", ToAccountID: "b"})
			return err
		}},
		{name: "CreateSubaccount", path: "/0/private/CreateSubaccount", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CreateSubaccount(ctx, "trader", "trader@example.com")
			return err
		}},
		{name: "AllocateEarnFunds", path: "/0/private/Earn/Allocate", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.AllocateEarnFunds(ctx, "a", 1)
			return err
		}},
		{name: "DeallocateEarnFunds", path: "/0/private/Earn/Deallocate", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.DeallocateEarnFunds(ctx, "a", 1)
			return err
		}},
		{name: "GetDepositAddresses generating an address", path: "/0/private/DepositAddresses", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetDepositAddresses(ctx, &DepositAddressesRequest{Asset: currency.XBT, Method: "Bitcoin", New: true})
			return err
		}},
		{name: "ClaimFundingDepositAddress", path: "/funding/v1/deposit/address", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.ClaimFundingDepositAddress(ctx, &FundingDepositAddressRequest{MethodID: "a"})
			return err
		}},
		{name: "CreateFundingAddress", path: "/funding/v1/addresses", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CreateFundingAddress(ctx, &FundingAddressRequest{Scope: FundingScope{MethodID: "a"}, Address: "b", Name: "cold"})
			return err
		}},
		{name: "CreateFundingWithdrawal", path: "/funding/v1/withdrawals", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CreateFundingWithdrawal(ctx, &FundingWithdrawalRequest{Scope: FundingScope{MethodID: "a"}, AddressID: "b", Asset: FundingAsset{Class: "currency", Name: currency.XBT}, Amount: 1})
			return err
		}},
		{name: "CreateFundingWithdrawal with a fee token", path: "/funding/v1/withdrawals", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CreateFundingWithdrawal(ctx, &FundingWithdrawalRequest{Scope: FundingScope{MethodID: "a"}, AddressID: "b", Asset: FundingAsset{Class: "currency", Name: currency.XBT}, Amount: 1, FeeToken: "c"})
			return err
		}},
		{name: "RequestExportReport", path: "/0/private/AddExport", call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.RequestExportReport(ctx, &ExportReportRequest{Report: "trades", Description: "a"})
			return err
		}},
		{name: "GetOpenOrders", path: "/0/private/OpenOrders", retried: true, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetOpenOrders(ctx, &OpenOrdersRequest{})
			return err
		}},
		{name: "GetDepositAddresses", path: "/0/private/DepositAddresses", retried: true, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.GetDepositAddresses(ctx, &DepositAddressesRequest{Asset: currency.XBT, Method: "Bitcoin"})
			return err
		}},
		{name: "ListFundingNetworks", path: "/funding/v1/networks", retried: true, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.ListFundingNetworks(ctx, &FundingNetworksRequest{})
			return err
		}},
		{name: "ListFundingWithdrawals", path: "/funding/v1/withdrawals", retried: true, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.ListFundingWithdrawals(ctx, nil)
			return err
		}},
		{name: "UpdateFundingAddress", path: "/funding/v1/addresses/a", retried: true, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.UpdateFundingAddress(ctx, &FundingAddressUpdateRequest{AddressID: "a", Name: "cold"})
			return err
		}},
		{name: "CancelExistingOrder", path: "/0/private/CancelOrder", retried: true, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelExistingOrder(ctx, &CancelExistingOrderRequest{TransactionID: "a"})
			return err
		}},
		{name: "AmendOrder", path: "/0/private/AmendOrder", retried: true, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.AmendOrder(ctx, &AmendOrderRequest{TransactionID: "a", OrderQuantity: 0.002})
			return err
		}},
		{name: "EditFuturesOrder setting a price", path: "/derivatives/api/v3/editorder", retried: true, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.EditFuturesOrder(ctx, &FuturesEditOrderRequest{OrderID: "a", LimitPrice: 60000})
			return err
		}},
		{name: "AddFuturesAssignmentPreference", path: "/derivatives/api/v3/assignmentprogram/add", retried: true, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.AddFuturesAssignmentPreference(ctx, &FuturesAddAssignmentPreferenceRequest{ContractType: "flex", TimeFrame: "ALL", AcceptLong: true, Enabled: true})
			return err
		}},
		{name: "CancelFuturesRFQ", path: "/derivatives/api/v3/rfqs/open-rfqs/a", retried: true, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.CancelFuturesRFQ(ctx, "a")
			return err
		}},
		{name: "SetFuturesLeverageSetting", path: "/derivatives/api/v3/leveragepreferences", retried: true, call: func(ctx context.Context, ex *Exchange) error {
			_, err := ex.SetFuturesLeverageSetting(ctx, &FuturesLeverageSettingRequest{Symbol: futuresTestPair, MaximumLeverage: 5})
			return err
		}},
	}
	// An edit's size is what stays open, unless its mode is absolute, where it is the order's total size
	edits := make([]testCase, 0, 24)
	for name, mode := range map[string]string{"default": "", "relative": "RELATIVE", "absolute": "ABSOLUTE"} {
		for _, size := range []float64{0.5, 2} {
			sizeEdit := FuturesBatchInstruction{Edit: &FuturesBatchEditInstruction{OrderID: "c", Size: size, QuantityMode: mode}}
			suffix := fmt.Sprintf(" setting a size of %v in the %s mode", size, name)
			sent, sentInBatch := fmt.Sprintf("orderId=a&size=%v", size), fmt.Sprintf(`{"order":"edit","size":%v,"order_id":"c"}`, size)
			if mode != "" {
				sent, sentInBatch = fmt.Sprintf("orderId=a&qtyMode=%s&size=%v", mode, size), fmt.Sprintf(`{"order":"edit","size":%v,"order_id":"c","qtyMode":%q}`, size, mode)
			}
			edits = append(edits,
				testCase{name: "EditFuturesOrder" + suffix, path: "/derivatives/api/v3/editorder", sent: sent, retried: mode == "ABSOLUTE", call: func(ctx context.Context, ex *Exchange) error {
					_, err := ex.EditFuturesOrder(ctx, &FuturesEditOrderRequest{OrderID: "a", Size: size, QuantityMode: mode})
					return err
				}},
				testCase{name: "FuturesBatchOrder" + suffix, path: "/derivatives/api/v3/batchorder", sent: sentInBatch, retried: mode == "ABSOLUTE", call: func(ctx context.Context, ex *Exchange) error {
					_, err := ex.FuturesBatchOrder(ctx, &FuturesBatchOrderRequest{Instructions: []FuturesBatchInstruction{sizeEdit}})
					return err
				}},
				testCase{name: "FuturesBatchOrder" + suffix + " before other instructions", path: "/derivatives/api/v3/batchorder", sent: sentInBatch, retried: mode == "ABSOLUTE", call: func(ctx context.Context, ex *Exchange) error {
					_, err := ex.FuturesBatchOrder(ctx, &FuturesBatchOrderRequest{Instructions: []FuturesBatchInstruction{sizeEdit, edit, cancel}})
					return err
				}},
				testCase{name: "FuturesBatchOrder" + suffix + " after other instructions", path: "/derivatives/api/v3/batchorder", sent: sentInBatch, retried: mode == "ABSOLUTE", call: func(ctx context.Context, ex *Exchange) error {
					_, err := ex.FuturesBatchOrder(ctx, &FuturesBatchOrderRequest{Instructions: []FuturesBatchInstruction{cancel, edit, sizeEdit}})
					return err
				}},
			)
		}
	}
	for _, tc := range slices.Concat(tests, edits) {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, first := range []struct {
				name  string
				reply func(http.ResponseWriter, *http.Request)
				err   error
				text  string
			}{
				{name: "reply too late", reply: func(_ http.ResponseWriter, r *http.Request) { <-r.Context().Done() }, err: context.DeadlineExceeded},
				{name: "too many requests", reply: func(w http.ResponseWriter, _ *http.Request) {
					w.WriteHeader(http.StatusTooManyRequests)
				}, err: request.ErrBadStatus, text: "429"},
				{name: "too many requests, with a time to retry after", reply: func(w http.ResponseWriter, _ *http.Request) {
					w.Header().Set("Retry-After", "1")
					w.WriteHeader(http.StatusTooManyRequests)
				}, err: request.ErrBadStatus, text: "429"},
			} {
				t.Run(first.name, func(t *testing.T) {
					t.Parallel()
					// The client's timeout and the wait before a retry pass in the bubble's time
					synctest.Test(t, func(t *testing.T) {
						var requests atomic.Int32
						ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
							assert.Equal(t, tc.path, r.URL.Path, "the request should go to its endpoint")
							query, err := url.QueryUnescape(r.URL.RawQuery)
							assert.NoError(t, err, "QueryUnescape should not error")
							assert.Contains(t, query, tc.sent, "an edit should carry its size and mode as given")
							// The server learns that the client has given up only once the body is read
							_, err = io.Copy(io.Discard, r.Body)
							assert.NoError(t, err, "reading the request body should not error")
							if requests.Add(1) == 1 {
								first.reply(w, r)
								return
							}
							w.WriteHeader(http.StatusBadRequest)
						})
						err := tc.call(t.Context(), ex)
						if tc.retried {
							assert.ErrorIs(t, err, request.ErrBadStatus, "a request sent again should return its second reply")
							assert.ErrorContains(t, err, "400", "a request sent again should return its second reply's status")
							assert.Equal(t, int32(2), requests.Load(), "a request that changes nothing more should be sent again")
							return
						}
						assert.ErrorIs(t, err, first.err, "a request sent once should return the outcome of its one attempt")
						assert.ErrorContains(t, err, first.text, "a request sent once should return its reply's status")
						assert.Equal(t, int32(1), requests.Load(), "a request Kraken may have acted on should be sent once")
					})
				})
			}
		})
	}
}

func TestSpotMessagesUnmarshalJSON(t *testing.T) {
	t.Parallel()
	var msgs spotMessages
	require.NoError(t, msgs.UnmarshalJSON([]byte(`["EGeneral:Invalid arguments","WGeneral:Deprecated"]`)), "UnmarshalJSON must not error for an array")
	assert.Equal(t, spotMessages{"EGeneral:Invalid arguments", "WGeneral:Deprecated"}, msgs, "UnmarshalJSON should decode an array")
	require.NoError(t, msgs.UnmarshalJSON([]byte(`"EAPI:Invalid key"`)), "UnmarshalJSON must not error for a string")
	assert.Equal(t, spotMessages{"EAPI:Invalid key"}, msgs, "UnmarshalJSON should decode a string")
	assert.Error(t, msgs.UnmarshalJSON([]byte(`{}`)), "UnmarshalJSON should reject an object")
	assert.Error(t, msgs.UnmarshalJSON([]byte(`"EAPI:Invalid key`)), "UnmarshalJSON should reject an unterminated string")
}

func TestDecodeSpotResponse(t *testing.T) {
	t.Parallel()
	err := e.decodeSpotResponse([]byte(`<html>`), nil, nil)
	assert.ErrorContains(t, err, "error decoding Spot REST response", "decodeSpotResponse should reject a body that is not JSON")
	err = e.decodeSpotResponse([]byte(`<html>`), request.ErrBadStatus, nil)
	assert.ErrorIs(t, err, request.ErrBadStatus, "decodeSpotResponse should return the send error for a body that is not JSON")
	err = e.decodeSpotResponse([]byte(`{"error":[],"result":{}}`), nil, nil)
	assert.NoError(t, err, "decodeSpotResponse should accept a nil result")
	err = e.decodeSpotResponse([]byte(`{"error":[]}`), nil, new(map[string]any))
	assert.ErrorIs(t, err, common.ErrNoResponse, "decodeSpotResponse should reject a missing result")
}

func TestDecodeResult(t *testing.T) {
	t.Parallel()
	for _, raw := range []string{"", "null", "<html>"} {
		t.Run("nothing to decode "+strconv.Quote(raw)+" into", func(t *testing.T) {
			t.Parallel()
			assert.NoError(t, decodeResult(json.RawMessage(raw), nil), "decodeResult should decode nothing into a nil result")
		})
	}
	for _, raw := range []string{"", "null"} {
		t.Run("a result of "+strconv.Quote(raw), func(t *testing.T) {
			t.Parallel()
			assert.ErrorIs(t, decodeResult(json.RawMessage(raw), new(map[string]string)), common.ErrNoResponse, "decodeResult should report a missing result")
		})
	}
	t.Run("a result", func(t *testing.T) {
		t.Parallel()
		var got map[string]string
		require.NoError(t, decodeResult(json.RawMessage(`{"refid":"AGBSO6T-UFMTTQ-I7KGS6"}`), &got), "decodeResult must not error")
		assert.Equal(t, map[string]string{"refid": "AGBSO6T-UFMTTQ-I7KGS6"}, got, "decodeResult should decode the result")
	})
	t.Run("a result of another type", func(t *testing.T) {
		t.Parallel()
		assert.Error(t, decodeResult(json.RawMessage(`[]`), new(map[string]string)), "decodeResult should return the error decoding the result")
	})
}

func TestProblemError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		raw  string
		exp  *APIError
	}{
		{name: "empty"},
		{name: "not JSON", raw: "<html>"},
		{name: "no title or detail", raw: `{"type":"tag:kraken.com,2025:InvalidKey"}`},
		{name: "title", raw: `{"type":"tag:kraken.com,2025:InvalidKey","title":"API: Invalid key"}`, exp: &APIError{Errors: []string{"API: Invalid key"}, Type: "tag:kraken.com,2025:InvalidKey"}},
		{name: "title and detail", raw: `{"title":"Bad request","detail":"limit is outside 1 to 200"}`, exp: &APIError{Errors: []string{"Bad request: limit is outside 1 to 200"}}},
		{name: "detail", raw: `{"detail":"limit is outside 1 to 200"}`, exp: &APIError{Errors: []string{"limit is outside 1 to 200"}}},
		{name: "unknown route", raw: `{"error":["EGeneral:Unknown method"]}`, exp: &APIError{Errors: []string{"EGeneral:Unknown method"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, problemError(json.RawMessage(tc.raw)), "problemError should describe the body")
		})
	}
}

func TestFuturesError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		raw         string
		errorStatus bool
		exp         *APIError
	}{
		{name: "empty"},
		{name: "not JSON", raw: "[]", errorStatus: true},
		{name: "success", raw: `{"result":"success","error":"ignored"}`},
		{name: "error result", raw: `{"result":"error","error":"apiLimitExceeded"}`, exp: &APIError{Errors: []string{"apiLimitExceeded"}}},
		{name: "error result without detail", raw: `{"result":"error"}`, exp: &APIError{Errors: []string{`{"result":"error"}`}}},
		{name: "error status without detail", raw: `{"elements":[]}`, errorStatus: true},
		{name: "authentication error", raw: `{"error":"api_key_not_found","message":"API key not found","suberror":null}`, errorStatus: true, exp: &APIError{Errors: []string{"api_key_not_found", "API key not found"}}},
		{name: "history error", raw: `{"status":"unauthorized"}`, errorStatus: true, exp: &APIError{Errors: []string{"unauthorized"}, Type: "unauthorized"}},
		{name: "history error with a reason", raw: `{"status":"unauthorized","reason":"You are not authorized to access this endpoint."}`, errorStatus: true, exp: &APIError{Errors: []string{"You are not authorized to access this endpoint."}, Type: "unauthorized"}},
		{name: "analytics problem", raw: `{"result":null,"errors":[{"severity":"E","error_class":"General","type":"Invalid arguments","msg":"must be one of","value":"7","field":"interval"}]}`, errorStatus: true, exp: &APIError{Errors: []string{"EGeneral:Invalid arguments:interval:must be one of:7"}}},
		{name: "coded error without a code", raw: `{"result":"error","errors":[{"code":null,"message":"Not permitted"}]}`, exp: &APIError{Errors: []string{"Not permitted"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, futuresError(json.RawMessage(tc.raw), tc.errorStatus), "futuresError should describe the body")
		})
	}
}

func TestAPIErrorError(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  *APIError
		exp  string
	}{
		{name: "every error", err: &APIError{Errors: []string{"EAPI:Invalid nonce", "EGeneral:Internal error"}}, exp: "API error response: EAPI:Invalid nonce, EGeneral:Internal error"},
		{name: "problem type", err: &APIError{Errors: []string{"API: Invalid key"}, Type: "tag:kraken.com,2025:InvalidKey"}, exp: "API error response: API: Invalid key (tag:kraken.com,2025:InvalidKey)"},
		{name: "refused RFQ offer side", err: &APIError{Errors: []string{"priceTooFarFromMarket"}, Side: "bid"}, exp: "API error response: priceTooFarFromMarket (bid side)"},
		{name: "refused RFQ offer ask side", err: &APIError{Errors: []string{"priceTooFarFromMarket"}, Side: "ask"}, exp: "API error response: priceTooFarFromMarket (ask side)"},
		{name: "three errors", err: &APIError{Errors: []string{"EOrder:Insufficient funds", "EOrder:Rate limit exceeded", "EGeneral:Internal error"}}, exp: "API error response: EOrder:Insufficient funds, EOrder:Rate limit exceeded, EGeneral:Internal error"},
		{name: "history error with several errors", err: &APIError{Errors: []string{"api_key_not_found", "API key not found"}, Type: "unauthorized"}, exp: "API error response: api_key_not_found, API key not found (unauthorized)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, tc.err.Error(), "Error should list the errors, then name the type or the side")
		})
	}
}

func TestDecodeErrorBody(t *testing.T) { //nolint:tparallel // the cases decode into one resp in order
	t.Parallel()
	var resp futuresErrorResponse
	require.True(t, decodeErrorBody(json.RawMessage(`{"result":"error","error":"apiLimitExceeded"}`), &resp), "decodeErrorBody must decode an object")
	assert.Equal(t, futuresErrorResponse{Result: "error", Error: "apiLimitExceeded"}, resp, "decodeErrorBody should decode the error")
	// The cases decode into the resp decoded above, in order, so each also checks that a refusal ignores what resp holds
	for _, raw := range []string{``, `[]`, `"error"`, `{"result":1}`} {
		t.Run(cmp.Or(raw, "empty"), func(t *testing.T) {
			assert.Falsef(t, decodeErrorBody(json.RawMessage(raw), &resp), "decodeErrorBody should not decode %q", raw)
		})
	}
}

func TestDecodeFuturesResponse(t *testing.T) { //nolint:tparallel // the cases decode into one result in order
	t.Parallel()
	errorBody := json.RawMessage(`{"result":"error","error":"apiLimitExceeded"}`)
	var apiErr *APIError
	err := decodeFuturesResponse(errorBody, nil, nil)
	require.ErrorAs(t, err, &apiErr, "decodeFuturesResponse must return the error a body describes")
	assert.Equal(t, []string{"apiLimitExceeded"}, apiErr.Errors, "decodeFuturesResponse should report the body's error")
	err = decodeFuturesResponse(errorBody, context.DeadlineExceeded, nil)
	assert.ErrorAs(t, err, &apiErr, "decodeFuturesResponse should return the error a failed request's body describes")
	assert.ErrorIs(t, err, context.DeadlineExceeded, "decodeFuturesResponse should keep the request's error beside the body's")
	err = decodeFuturesResponse(json.RawMessage(`<html>`), context.DeadlineExceeded, nil)
	assert.ErrorIs(t, err, context.DeadlineExceeded, "decodeFuturesResponse should return the request's error for a body describing none")
	assert.NoError(t, decodeFuturesResponse(json.RawMessage(`{"result":"success"}`), nil, nil), "decodeFuturesResponse should not decode without a result")
	var result FuturesNotificationsResponse
	// The cases decode into result in order, before the decode below reuses it, so each also checks that a call keeps
	// nothing from the last
	for _, raw := range []string{``, `null`} {
		t.Run(cmp.Or(raw, "empty"), func(t *testing.T) {
			assert.ErrorIsf(t, decodeFuturesResponse(json.RawMessage(raw), nil, &result), common.ErrNoResponse, "decodeFuturesResponse should reject body %q", raw)
		})
	}
	require.NoError(t, decodeFuturesResponse(json.RawMessage(`{"result":"success","serverTime":"2026-10-09T00:00:00.123Z"}`), nil, &result), "decodeFuturesResponse must not error")
	assert.Equal(t, time.Date(2026, 10, 9, 0, 0, 0, 123e6, time.UTC), result.ServerTime, "decodeFuturesResponse should decode the result")
}

func TestAPIErrorUnwrap(t *testing.T) {
	t.Parallel()
	assert.Equal(t, []error{errAPIResponse}, (&APIError{Errors: []string{"EGeneral:Too many requests"}}).Unwrap(), "Unwrap should return only errAPIResponse for an error without a mapping")
	exp := []error{errAPIResponse, request.ErrAuthRequestFailed, order.ErrOrderNotFound, currency.ErrPairNotFound}
	got := (&APIError{Type: "tag:kraken.com,2025:InvalidKey", Errors: []string{"EOrder:Unknown order", "EGeneral:Too many requests", "contractNotFound"}}).Unwrap()
	assert.Equal(t, exp, got, "Unwrap should return the errors the type and each message map to")

	for _, tc := range []struct {
		name    string
		err     *APIError
		matches []error
		misses  []error
	}{
		{name: "mapped error", err: &APIError{Errors: []string{"EAPI:Invalid nonce", "EGeneral:Internal error"}}, matches: []error{request.ErrAuthRequestFailed, errAPIResponse}, misses: []error{order.ErrOrderNotFound}},
		{name: "problem type", err: &APIError{Errors: []string{"API: Invalid key"}, Type: "tag:kraken.com,2025:InvalidKey"}, matches: []error{request.ErrAuthRequestFailed, errAPIResponse}},
		{name: "refused RFQ offer side", err: &APIError{Errors: []string{"priceTooFarFromMarket"}, Side: "bid"}, matches: []error{errAPIResponse}},
	} {
		t.Run(tc.name+" matched by errors.Is", func(t *testing.T) {
			t.Parallel()
			for _, target := range tc.matches {
				assert.ErrorIsf(t, tc.err, target, "APIError should match %q", target)
			}
			for _, target := range tc.misses {
				assert.NotErrorIsf(t, tc.err, target, "APIError should not match %q", target)
			}
		})
	}
}
