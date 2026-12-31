package currencyconverter

import (
	"errors"
	"fmt"
	"log"
	"net/http"
	"os"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency/forexprovider/base"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/standin"
)

// Set an API key here to run the live tests
const apiKey = ""

var c CurrencyConverter

func TestMain(m *testing.M) {
	if err := c.Setup(base.Settings{Name: "CurrencyConverter", APIKey: apiKey}); err != nil {
		log.Fatal(err)
	}
	if err := c.Requester.DisableRateLimiter(); err != nil {
		log.Fatal(err)
	}
	os.Exit(m.Run())
}

func IsAPIKeysSet() bool {
	return c.APIKey != "" && c.APIKey != "Key"
}

func newTestProvider(tb testing.TB, key string, transport standin.Transport) *CurrencyConverter {
	tb.Helper()
	provider := new(CurrencyConverter)
	require.NoError(tb, provider.Setup(base.Settings{Name: "CurrencyConverter", APIKey: key}), "Setup must not error")
	require.NoError(tb, provider.Requester.DisableRateLimiter(), "DisableRateLimiter must not error")
	require.NoError(tb, provider.Requester.SetHTTPClient(standin.Client(transport)), "SetHTTPClient must not error")
	return provider
}

func TestSendHTTPRequest(t *testing.T) {
	t.Parallel()
	const (
		freeConvert    = "https://free.currencyconverterapi.com/api/v5/convert?compact=ultra&q=USD_AUD"
		freeCurrencies = "https://free.currencyconverterapi.com/api/v5/currencies"
		freeErr        = `currency converter API: convert request error: Get "` + freeConvert + `": mock transport error`
		paidErr        = `currency converter API: convert request error: Get "https://currencyconverterapi.com/api/v5/convert?apiKey=[REDACTED]&compact=ultra&q=USD_AUD": mock transport error, authenticated request failed`
	)
	for _, tc := range []struct {
		name, key, convert, currencies, err string
		assertAuth                          func(assert.TestingT, error, error, ...any) bool
	}{
		{name: "free", convert: freeConvert, currencies: freeCurrencies, err: freeErr, assertAuth: assert.NotErrorIs},
		{name: "default key", key: defaultAPIKey, convert: freeConvert, currencies: freeCurrencies, err: freeErr, assertAuth: assert.NotErrorIs},
		{
			name: "paid", key: "mock-key-0123456789ab", err: paidErr, assertAuth: assert.ErrorIs,
			convert:    "https://currencyconverterapi.com/api/v5/convert?apiKey=mock-key-0123456789ab&compact=ultra&q=USD_AUD",
			currencies: "https://currencyconverterapi.com/api/v5/currencies?apiKey=mock-key-0123456789ab",
		},
		{
			name: "key that needs escaping", key: "mock+key 0123456789ab", err: paidErr, assertAuth: assert.ErrorIs,
			convert:    "https://currencyconverterapi.com/api/v5/convert?apiKey=mock%2Bkey+0123456789ab&compact=ultra&q=USD_AUD",
			currencies: "https://currencyconverterapi.com/api/v5/currencies?apiKey=mock%2Bkey+0123456789ab",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var addresses []string
			reply := standin.Reply{Status: http.StatusOK, Body: `{"USD_AUD":1.5}`}
			var replyErr error
			provider := newTestProvider(t, tc.key, func(r *http.Request) (standin.Reply, error) {
				assert.Equal(t, http.MethodGet, r.Method, "the request should be a GET")
				addresses = append(addresses, r.URL.String())
				return reply, replyErr
			})
			rates, err := provider.Convert("USD", "AUD")
			require.NoError(t, err, "Convert must not error")
			assert.Equal(t, map[string]float64{"USD_AUD": 1.5}, rates, "the rate should be decoded")

			reply.Status = http.StatusBadRequest
			_, err = provider.GetSupportedCurrencies()
			assert.ErrorIs(t, err, request.ErrBadStatus, "GetSupportedCurrencies should return a refused request's error")
			assert.ErrorContains(t, err, "currencies request error", "GetSupportedCurrencies should name its endpoint")
			tc.assertAuth(t, err, request.ErrAuthRequestFailed, "only a request with a key should be marked as authenticated")

			replyErr = errors.New("mock transport error")
			_, err = provider.Convert("USD", "AUD")
			assert.ErrorIs(t, err, replyErr, "Convert should wrap the cause")
			assert.EqualError(t, err, tc.err, "Convert should name its endpoint with the cause")
			tc.assertAuth(t, err, request.ErrAuthRequestFailed, "only a request with a key should be marked as authenticated")
			assert.Equal(t, []string{tc.convert, tc.currencies, tc.convert}, addresses, "each request should reach its endpoint")
		})
	}
}

func TestGetRates(t *testing.T) {
	t.Parallel()
	quotes := map[string]float64{"EUR_AUD": 1.7, "USD_AUD": 1.5, "USD_CNY": 7.1, "USD_EUR": 0.9, "USD_GBP": 0.8, "USD_SEK": 10.2}
	five := map[string]float64{"USDAUD": 1.5, "USDCNY": 7.1, "USDEUR": 0.9, "USDGBP": 0.8, "USDSEK": 10.2}
	errLast := errors.New("mock transport error")
	for _, tc := range []struct {
		name, key, base, symbols string
		requests                 []string
		err                      error // what the last request fails with
		exp                      map[string]float64
	}{
		{name: "one symbol", base: "EUR", symbols: "AUD", requests: []string{"EUR_AUD"}, exp: map[string]float64{"EURAUD": 1.7}},
		{name: "one symbol with a key", key: "mock-key", base: "USD", symbols: "AUD", requests: []string{"USD_AUD"}, exp: map[string]float64{"USDAUD": 1.5}},
		{name: "two symbols", base: "USD", symbols: "EUR,AUD", requests: []string{"USD_EUR,USD_AUD"}, exp: map[string]float64{"USDEUR": 0.9, "USDAUD": 1.5}},
		{name: "two batches", base: "USD", symbols: "EUR,AUD,GBP,CNY", requests: []string{"USD_EUR,USD_AUD", "USD_GBP,USD_CNY"}, exp: map[string]float64{"USDEUR": 0.9, "USDAUD": 1.5, "USDGBP": 0.8, "USDCNY": 7.1}},
		{name: "two batches and a remainder", key: defaultAPIKey, base: "USD", symbols: "EUR,AUD,GBP,CNY,SEK", requests: []string{"USD_EUR,USD_AUD", "USD_GBP,USD_CNY", "USD_SEK"}, exp: five},
		{name: "one request with a key", key: "mock-key", base: "USD", symbols: "EUR,AUD,GBP,CNY,SEK", requests: []string{"USD_EUR,USD_AUD,USD_GBP,USD_CNY,USD_SEK"}, exp: five},
		{name: "first batch fails", base: "USD", symbols: "EUR,AUD,GBP", requests: []string{"USD_EUR,USD_AUD"}, err: errLast},
		{name: "middle batch refused", base: "USD", symbols: "EUR,AUD,GBP,CNY,SEK", requests: []string{"USD_EUR,USD_AUD", "USD_GBP,USD_CNY"}, err: request.ErrBadStatus},
		{name: "last batch fails", base: "USD", symbols: "EUR,AUD,GBP", requests: []string{"USD_EUR,USD_AUD", "USD_GBP"}, err: errLast},
		{name: "request with a key fails", key: "mock-key", base: "USD", symbols: "EUR,AUD,GBP", requests: []string{"USD_EUR,USD_AUD,USD_GBP"}, err: errLast},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			endpoint := "https://free.currencyconverterapi.com/api/v5/convert?compact=ultra&q="
			if tc.key == "mock-key" {
				endpoint = "https://currencyconverterapi.com/api/v5/convert?apiKey=mock-key&compact=ultra&q="
			}
			var requests []string
			provider := newTestProvider(t, tc.key, func(r *http.Request) (standin.Reply, error) {
				pairs := r.URL.Query().Get("q")
				address := endpoint + strings.ReplaceAll(pairs, ",", "%2C")
				assert.Equal(t, address, r.URL.String(), "each request should reach its endpoint")
				requests = append(requests, pairs)
				if tc.err != nil && len(requests) == len(tc.requests) {
					if errors.Is(tc.err, request.ErrBadStatus) {
						return standin.Reply{Status: http.StatusBadRequest}, nil
					}
					return standin.Reply{}, tc.err
				}
				reply := make(map[string]float64)
				for pair := range strings.SplitSeq(pairs, ",") {
					reply[pair] = quotes[pair]
				}
				body, err := json.Marshal(reply)
				return standin.Reply{Status: http.StatusOK, Body: string(body)}, err
			})
			rates, err := provider.GetRates(tc.base, tc.symbols)
			require.ErrorIs(t, err, tc.err, "GetRates must return a failed batch's error")
			if tc.err != nil {
				assert.ErrorContains(t, err, "convert request error", "the error should still name its endpoint")
			}
			assert.Equal(t, tc.exp, rates, "GetRates should name each rate as the currency store reads it")
			assert.Equal(t, tc.requests, requests, "GetRates should ask for each pair once and stop at a failed batch")
		})
	}

	for _, symbols := range []string{"AUD", "AUD,EUR", "AUD,EUR,GBP", "AUD,EUR,GBP,CNY"} {
		t.Run("live "+symbols, func(t *testing.T) {
			t.Parallel()
			if !IsAPIKeysSet() {
				t.Skip("API keys unset, skipping")
			}
			rates, err := c.GetRates("USD", symbols)
			require.NoError(t, err, "GetRates must not error")
			expected := strings.Split(symbols, ",")
			assert.Len(t, rates, len(expected), "GetRates should return a rate for each symbol")
			for _, symbol := range expected {
				assert.Containsf(t, rates, "USD"+symbol, "GetRates should name the rate for %s", symbol)
			}
		})
	}
}

func TestConvertMany(t *testing.T) {
	t.Parallel()
	for _, key := range []string{"", "Key"} {
		t.Run(fmt.Sprintf("limit with key %q", key), func(t *testing.T) {
			t.Parallel()
			provider := newTestProvider(t, key, func(*http.Request) (standin.Reply, error) {
				assert.Fail(t, "ConvertMany should refuse a third currency before any request")
				return standin.Reply{}, standin.ErrNoReply
			})
			_, err := provider.ConvertMany([]string{"USD_AUD", "USD_EUR", "USD_GBP"})
			assert.ErrorContains(t, err, "limited to two currencies per request", "ConvertMany should refuse a third currency on the free plan")
		})
	}

	for _, currencies := range [][]string{{}, {"USD_AUD"}, {"USD_AUD", "USD_EUR"}} {
		t.Run(fmt.Sprintf("mocked for %q", currencies), func(t *testing.T) {
			t.Parallel()
			exp := []string{strings.Join(currencies, ",")}
			provider := newTestProvider(t, "", func(r *http.Request) (standin.Reply, error) {
				assert.Equal(t, exp, r.URL.Query()["q"], "ConvertMany should ask for the currencies it is given")
				return standin.Reply{Status: http.StatusOK, Body: `{"USD_AUD":1.5,"USD_EUR":0.9}`}, nil
			})
			rates, err := provider.ConvertMany(currencies)
			require.NoError(t, err, "ConvertMany must take up to two currencies without a key")
			assert.Equal(t, map[string]float64{"USD_AUD": 1.5, "USD_EUR": 0.9}, rates, "ConvertMany should name each rate as the service does")
		})
	}

	t.Run("live", func(t *testing.T) {
		t.Parallel()
		if !IsAPIKeysSet() {
			t.Skip("API keys unset, skipping")
		}
		_, err := c.ConvertMany([]string{"USD_AUD", "USD_EUR"})
		assert.NoError(t, err, "ConvertMany should not error")
	})
}

func TestConvert(t *testing.T) {
	if !IsAPIKeysSet() {
		t.Skip("API keys unset, skipping")
	}

	if _, err := c.Convert("AUD", "USD"); err != nil {
		t.Fatal(err)
	}
}

func TestGetSupportedCurrencies(t *testing.T) {
	if !IsAPIKeysSet() {
		t.Skip("API keys unset, skipping")
	}

	_, err := c.GetSupportedCurrencies()
	if err != nil {
		t.Fatal(err)
	}
}

func TestGetCountries(t *testing.T) {
	if !IsAPIKeysSet() {
		t.Skip("API keys unset, skipping")
	}

	if _, err := c.GetCountries(); err != nil {
		t.Fatal(err)
	}
}
