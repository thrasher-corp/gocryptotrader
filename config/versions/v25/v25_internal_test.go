package v25

import (
	"encoding/json" //nolint:depguard // Matches the encoding/json the migration uses
	"testing"
	"time"

	"github.com/buger/jsonparser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReplaceCandleInterval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, input, exp string // An empty exp leaves the input unchanged
	}{
		{name: "no features", input: `{"name":"Bybit"}`},
		{name: "no subscriptions", input: `{"features":{"enabled":{"websocketAPI":true}}}`},
		{name: "null subscriptions", input: `{"features":{"subscriptions":null}}`},
		{name: "empty subscriptions", input: `{"features":{"subscriptions":[]}}`},
		{
			name:  "candles by either name",
			input: `{"features":{"subscriptions":[{"channel":"candles","interval":"7h"},{"channel":"kline","interval":"7h"}]}}`,
			exp:   `{"features":{"subscriptions":[{"channel":"candles","interval":"12h"},{"channel":"kline","interval":"12h"}]}}`,
		},
		{name: "other intervals", input: `{"features":{"subscriptions":[{"channel":"candles"},{"channel":"candles","interval":null},{"channel":"candles","interval":"1h"},{"channel":"candles","interval":"12h"}]}}`},
		{name: "other channels", input: `{"features":{"subscriptions":[{"interval":"7h"},{"channel":"ticker","interval":"7h"},{"channel":"Candles","interval":"7h"},{"channel":"KLINE","interval":"7h"}]}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if tc.exp == "" {
				tc.exp = tc.input
			}
			got, err := replaceCandleInterval([]byte(tc.input), 7*time.Hour, "12h")
			require.NoError(t, err, "replaceCandleInterval must not error")
			assert.JSONEq(t, tc.exp, string(got), "replaceCandleInterval should change only the interval of the candle subscriptions that have it")
		})
	}

	t.Run("malformed JSON", func(t *testing.T) {
		t.Parallel()
		input := `{"features":{"subscriptions":[`
		got, err := replaceCandleInterval([]byte(input), 7*time.Hour, "12h")
		require.ErrorIs(t, err, jsonparser.MalformedArrayError, "replaceCandleInterval must report malformed JSON")
		assert.Equal(t, input, string(got), "replaceCandleInterval should return the config unchanged with an error")
	})

	t.Run("subscriptions that are no list", func(t *testing.T) {
		t.Parallel()
		const input = `{"features":{"subscriptions":{"channel":"candles","interval":"7h"}}}`
		got, err := replaceCandleInterval([]byte(input), 7*time.Hour, "12h")
		var typeErr *json.UnmarshalTypeError
		require.ErrorAs(t, err, &typeErr, "replaceCandleInterval must report subscriptions it cannot decode")
		assert.JSONEq(t, input, string(got), "replaceCandleInterval should return the config unchanged with an error")
	})
}

func TestParseInterval(t *testing.T) {
	t.Parallel()
	for raw, exp := range map[string]time.Duration{
		`25200000000000`: 7 * time.Hour,
		`"7h"`:           7 * time.Hour,
		`"7h0m0s"`:       7 * time.Hour,
		`"+7h"`:          7 * time.Hour,
		`"6h60m"`:        7 * time.Hour,
		`"420m"`:         7 * time.Hour,
		`"25200s"`:       7 * time.Hour,
		`"7H"`:           7 * time.Hour,
		`"7hr"`:          7 * time.Hour,
		`"7Hrs"`:         7 * time.Hour,
		`"7hour"`:        7 * time.Hour,
		`"7HOURS"`:       7 * time.Hour,
		`"420min"`:       7 * time.Hour,
		`"420mins"`:      7 * time.Hour,
		`"420minute"`:    7 * time.Hour,
		`"420Minutes"`:   7 * time.Hour,
		`"25200S"`:       7 * time.Hour,
		`"25200sec"`:     7 * time.Hour,
		`"25200secs"`:    7 * time.Hour,
		`"25200second"`:  7 * time.Hour,
		`"25200seconds"`: 7 * time.Hour,
		`"1.5h"`:         90 * time.Minute,
		`"420M"`:         0, // Months
		`"1d"`:           0,
		`"720"`:          0,
		`"raw"`:          0,
		`null`:           0,
		``:               0,
	} {
		t.Run(raw, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, exp, parseInterval(json.RawMessage(raw)), "parseInterval should return the interval that the config loader reads, or zero")
		})
	}
}
