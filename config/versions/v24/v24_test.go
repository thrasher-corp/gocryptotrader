package v24_test

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	migration "github.com/thrasher-corp/gocryptotrader/config/versions/v24"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/configversion"
)

func TestExchanges(t *testing.T) {
	t.Parallel()
	assert.Equal(t, []string{"*"}, new(migration.Version).Exchanges(), "Exchanges should apply the migration to every exchange")
}

func TestUpgradeExchange(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, input string }{
		{name: "default endpoint", input: `{"name":"Binance","api":{"urlEndpoints":{"RestOptionsURL":"https://eapi.binance.com","RestSpotSupplementaryURL":"https://api.binance.com"}}}`},
		{name: "every default endpoint", input: `{"name":"Binance","api":{"urlEndpoints":{"EdgeCase1URL":"https://www.binance.com","RestCoinMarginedFuturesURL":"https://dapi.binance.com","RestFuturesSupplementaryURL":"https://papi.binance.com","RestOptionsURL":"https://eapi.binance.com","RestSpotSupplementaryURL":"https://api.binance.com","RestSpotURL":"https://sapi.binance.com","RestUSDTMarginedFuturesURL":"https://fapi.binance.com","WebsocketCoinMarginedURL":"wss://dstream.binance.com","WebsocketOptionsURL":"wss://fstream.binance.com","WebsocketSpotURL":"wss://stream.binance.com:9443/stream","WebsocketTradeURL":"wss://ws-api.binance.com:443/ws-api/v3","WebsocketUSDTMarginedURL":"wss://fstream.binance.com"}}}`},
		{name: "no options endpoint", input: `{"name":"Binance","api":{"urlEndpoints":{"RestSpotSupplementaryURL":"https://api.binance.com"}}}`},
		{name: "other exchange", input: `{"name":"Kraken"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out, err := new(migration.Version).UpgradeExchange(t.Context(), []byte(tc.input))
			require.NoError(t, err, "UpgradeExchange must not error")
			assert.Equal(t, tc.input, string(out), "UpgradeExchange should leave the configuration unchanged")
		})
	}
}

func TestDowngradeExchange(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		input    string
		expected string
	}{
		{
			name:     "default endpoint",
			input:    `{"name":"Binance","api":{"urlEndpoints":{"RestCoinMarginedFuturesURL":"https://dapi.binance.com","RestOptionsURL":"https://eapi.binance.com","RestSpotSupplementaryURL":"https://api.binance.com"}}}`,
			expected: `{"name":"Binance","api":{"urlEndpoints":{"RestCoinMarginedFuturesURL":"https://dapi.binance.com","RestSpotSupplementaryURL":"https://api.binance.com"}}}`,
		},
		{
			name:     "customised endpoint",
			input:    `{"name":"Binance","api":{"urlEndpoints":{"RestOptionsURL":"https://options.example.com"},"authenticatedSupport":true}}`,
			expected: `{"name":"Binance","api":{"urlEndpoints":{},"authenticatedSupport":true}}`,
		},
		{
			name:     "empty endpoint",
			input:    `{"name":"Binance","api":{"urlEndpoints":{"RestOptionsURL":"","RestSpotURL":"https://sapi.binance.com"}}}`,
			expected: `{"name":"Binance","api":{"urlEndpoints":{"RestSpotURL":"https://sapi.binance.com"}}}`,
		},
		{
			name:     "null endpoint",
			input:    `{"name":"Binance","api":{"urlEndpoints":{"RestSpotURL":"https://sapi.binance.com","RestOptionsURL":null}}}`,
			expected: `{"name":"Binance","api":{"urlEndpoints":{"RestSpotURL":"https://sapi.binance.com"}}}`,
		},
		{
			name:     "repeated endpoint",
			input:    `{"name":"Binance","api":{"urlEndpoints":{"RestOptionsURL":"https://eapi.binance.com","RestSpotURL":"https://sapi.binance.com","RestOptionsURL":"https://options.example.com"}}}`,
			expected: `{"name":"Binance","api":{"urlEndpoints":{"RestSpotURL":"https://sapi.binance.com"}}}`,
		},
		{
			name:     "other exchange",
			input:    `{"name":"Kraken","api":{"urlEndpoints":{"RestOptionsURL":"https://options.example.com","RestSpotURL":"https://api.kraken.com"}}}`,
			expected: `{"name":"Kraken","api":{"urlEndpoints":{"RestSpotURL":"https://api.kraken.com"}}}`,
		},
		{
			name:     "key outside the endpoints",
			input:    `{"name":"Binance","RestOptionsURL":"https://eapi.binance.com","api":{"RestOptionsURL":"https://eapi.binance.com","urlEndpoints":{"RestSpotURL":"https://sapi.binance.com"}}}`,
			expected: `{"name":"Binance","RestOptionsURL":"https://eapi.binance.com","api":{"RestOptionsURL":"https://eapi.binance.com","urlEndpoints":{"RestSpotURL":"https://sapi.binance.com"}}}`,
		},
		{
			name:     "no options endpoint",
			input:    `{"name":"Binance","api":{"urlEndpoints":{"RestSpotURL":"https://sapi.binance.com"}}}`,
			expected: `{"name":"Binance","api":{"urlEndpoints":{"RestSpotURL":"https://sapi.binance.com"}}}`,
		},
		{
			name:     "no endpoints",
			input:    `{"name":"Binance","api":{}}`,
			expected: `{"name":"Binance","api":{}}`,
		},
		{
			name:     "no api",
			input:    `{"name":"Binance"}`,
			expected: `{"name":"Binance"}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			out, err := new(migration.Version).DowngradeExchange(t.Context(), []byte(tc.input))
			require.NoError(t, err, "DowngradeExchange must not error")
			assert.JSONEq(t, tc.expected, string(out), "DowngradeExchange should remove only saved options REST endpoints")
		})
	}
}

func TestRegisteredMigration(t *testing.T) {
	t.Parallel()
	// A release before this version sets Binance up with these six default endpoints and fails setup when it reads an
	// options REST endpoint; TestDowngradeExchange covers removing it
	saved := `{"exchanges":[{"name":"Binance","api":{"urlEndpoints":{"EdgeCase1URL":"https://www.binance.com","RestCoinMarginedFuturesURL":"https://dapi.binance.com","RestSpotSupplementaryURL":"https://api.binance.com","RestSpotURL":"https://sapi.binance.com","RestUSDTMarginedFuturesURL":"https://fapi.binance.com","WebsocketSpotURL":"wss://stream.binance.com:9443/stream"}}},{"name":"Kraken","api":{"urlEndpoints":{"RestSpotURL":"https://api.kraken.com"}}}]}`
	configversion.Migrate(t, new(migration.Version), saved, saved, saved)
}
