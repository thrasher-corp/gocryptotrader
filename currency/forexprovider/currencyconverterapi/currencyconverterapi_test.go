package currencyconverter

import (
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency/forexprovider/base"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/standin"
)

var c CurrencyConverter

func IsAPIKeysSet() bool {
	return c.APIKey != "" && c.APIKey != "Key"
}

func TestSendHTTPRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, key, address, err string }{
		{name: "free", address: "https://free.currencyconverterapi.com/api/v5/convert?compact=ultra&q=USD_AUD", err: `currency converter API: convert request error: Get "https://free.currencyconverterapi.com/api/v5/convert?compact=ultra&q=USD_AUD": mock transport error, authenticated request failed`},
		{name: "paid", key: "mock-key-0123456789ab", address: "https://currencyconverterapi.com/api/v5/convert?apiKey=mock-key-0123456789ab&compact=ultra&q=USD_AUD", err: `currency converter API: convert request error: Get "https://currencyconverterapi.com/api/v5/convert?apiKey=[REDACTED]&compact=ultra&q=USD_AUD": mock transport error`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var provider CurrencyConverter
			require.NoError(t, provider.Setup(base.Settings{Name: "CurrencyConverter", APIKey: tc.key}), "Setup must not error")
			require.NoError(t, provider.Requester.DisableRateLimiter(), "DisableRateLimiter must not error")
			reply := standin.Reply{Status: http.StatusOK, Body: `{"USD_AUD":1.5}`}
			var replyErr error
			require.NoError(t, provider.Requester.SetHTTPClient(standin.Client(func(r *http.Request) (standin.Reply, error) {
				assert.Equal(t, http.MethodGet, r.Method, "the request should be a GET")
				assert.Equal(t, tc.address, r.URL.String(), "the request should reach its endpoint")
				return reply, replyErr
			})), "SetHTTPClient must not error")
			rates, err := provider.Convert("USD", "AUD")
			require.NoError(t, err, "Convert must not error")
			assert.Equal(t, map[string]float64{"USD_AUD": 1.5}, rates, "the rate should be decoded")

			replyErr = errors.New("mock transport error")
			_, err = provider.Convert("USD", "AUD")
			assert.EqualError(t, err, tc.err, "Convert should name its endpoint with the cause")
		})
	}
}

func TestGetRates(t *testing.T) {
	if !IsAPIKeysSet() {
		t.Skip("API keys unset, skipping")
	}

	result, err := c.GetRates("USD", "AUD")
	if err != nil {
		t.Error("Test Error. CurrencyConverter GetRates() error", err)
	}

	if len(result) != 1 {
		t.Fatal("Test error. Expected 2 rates")
	}

	result, err = c.GetRates("USD", "AUD,EUR")
	if err != nil {
		t.Error("Test Error. CurrencyConverter GetRates() error", err)
	}

	if len(result) != 2 {
		t.Fatal("Test error. Expected 2 rates")
	}

	result, err = c.GetRates("USD", "AUD,EUR,GBP")
	if err != nil {
		t.Error("Test Error. CurrencyConverter GetRates() error", err)
	}

	if len(result) != 3 {
		t.Fatal("Test error. Expected 3 rates")
	}

	result, err = c.GetRates("USD", "AUD,EUR,GBP,CNY")
	if err != nil {
		t.Error("Test Error. CurrencyConverter GetRates() error", err)
	}

	if len(result) != 4 {
		t.Fatal("Test error. Expected 4 rates")
	}
}

func TestConvertMany(t *testing.T) {
	if !IsAPIKeysSet() {
		t.Skip("API keys unset, skipping")
	}

	currencies := []string{"USD_AUD", "USD_EUR"}
	_, err := c.ConvertMany(currencies)
	if err != nil {
		t.Fatal(err)
	}

	currencies = []string{"USD_AUD", "USD_EUR", "USD_GBP"}
	_, err = c.ConvertMany(currencies)
	if err == nil {
		t.Fatal("Expected error from on supplying 3 or more currencies using the free API")
	}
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
