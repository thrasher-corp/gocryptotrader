package v24

import (
	"encoding/json" //nolint:depguard // v24 decodes with the standard library, so its tests need the same JSON types
	"math"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// testPreviousDefaults are the v23 default subscriptions as the config saves them
var testPreviousDefaults = []string{
	`{"enabled":true,"channel":"ticker","asset":"all"}`,
	`{"enabled":true,"channel":"allTrades","asset":"all"}`,
	`{"enabled":true,"channel":"candles","asset":"spot","interval":"1m"}`,
	`{"enabled":true,"channel":"candles","asset":"margin","interval":"1m"}`,
	`{"enabled":true,"channel":"candles","asset":"marginfunding","params":{"_period":"p30"},"interval":"1m"}`,
	`{"enabled":true,"channel":"orderbook","asset":"all","params":{"prec":"R0"},"levels":100}`,
}

func TestIsBitfinex(t *testing.T) {
	t.Parallel()
	for input, exp := range map[string]bool{
		`{"name":"Bitfinex"}`:                 true,
		`{"name":"bitfinex"}`:                 true,
		`{"name":"BITFINEX"}`:                 true,
		`{"Name":"Bitfinex"}`:                 true,
		`{"name":"Kraken","name":"Bitfinex"}`: true,
		`{"name":"bitfinex","name":"Kraken"}`: false,
		`{"name":"bitfinex","Name":"Kraken"}`: false,
		`{"name":"Bitfinexx"}`:                false,
		`{"name":"xBitfinex"}`:                false,
		`{"name":"Bitfinzz"}`:                 false,
		`{"name":" Bitfinex "}`:               false,
		`{"name":"Kraken"}`:                   false,
		`{}`:                                  false,
	} {
		t.Run(input, func(t *testing.T) {
			t.Parallel()
			got, err := isBitfinex([]byte(input))
			require.NoErrorf(t, err, "isBitfinex must not error for %s", input)
			assert.Equalf(t, exp, got, "isBitfinex should read the name of %s as the config loader does", input)
		})
	}
	t.Run("undecodable configuration", func(t *testing.T) {
		t.Parallel()
		_, err := isBitfinex([]byte(`{"name":`))
		assert.ErrorContains(t, err, "error decoding exchange name", "isBitfinex should report a configuration it cannot decode")
	})
}

func TestDisableStatusSubscriptions(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ input, exp string }{
		"enabled status": {
			input: `{"features":{"subscriptions":[{"enabled":true,"channel":"ticker","asset":"all"},{"enabled":true,"channel":"status","asset":"all"},{"enabled":true,"channel":"candles","asset":"spot"},{"enabled":true,"channel":"status","asset":"spot"}]}}`,
			exp:   `{"features":{"subscriptions":[{"enabled":true,"channel":"ticker","asset":"all"},{"enabled":false,"channel":"status","asset":"all"},{"enabled":true,"channel":"candles","asset":"spot"},{"enabled":false,"channel":"status","asset":"spot"}]}}`,
		},
		"enabled status in other cases": {
			input: `{"features":{"subscriptions":[{"enabled":true,"channel":"status","asset":"ALL"},{"enabled":true,"channel":"status","asset":"Spot"}]}}`,
			exp:   `{"features":{"subscriptions":[{"enabled":false,"channel":"status","asset":"ALL"},{"enabled":false,"channel":"status","asset":"Spot"}]}}`,
		},
		"enabled margin and margin funding status": {
			input: `{"features":{"subscriptions":[{"enabled":true,"channel":"status","asset":"margin"},{"enabled":true,"channel":"status","asset":"marginfunding"}]}}`,
			exp:   `{"features":{"subscriptions":[{"enabled":false,"channel":"status","asset":"margin"},{"enabled":false,"channel":"status","asset":"marginfunding"}]}}`,
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := disableStatusSubscriptions([]byte(tc.input))
			require.NoError(t, err, "disableStatusSubscriptions must not error")
			assert.JSONEq(t, tc.exp, string(got), "disableStatusSubscriptions should disable each enabled status subscription of an asset the previous version trades")
		})
	}
	for name, input := range map[string]string{
		"perpetual status":                `{"features":{"subscriptions":[{"enabled":true,"channel":"status","asset":"usdtmarginedfutures"},{"enabled":true,"channel":"status","asset":"CoinMarginedFutures"}]}}`,
		"perpetual status in other cases": `{"features":{"subscriptions":[{"enabled":true,"channel":"status","asset":"USDTMarginedFutures"},{"enabled":true,"channel":"status","asset":"coinmarginedfutures"}]}}`,
		"disabled status":                 `{"features":{"subscriptions":[{"enabled":false,"channel":"status","asset":"all"}]}}`,
		"status without enabled":          `{"features":{"subscriptions":[{"channel":"status","asset":"all"}]}}`,
		"other channels":                  `{"features":{"subscriptions":[{"enabled":true,"channel":"ticker","asset":"all"},{"enabled":true,"channel":"Status","asset":"all"}]}}`,
		"no subscriptions":                `{"name":"Bitfinex"}`,
		"null subscriptions":              `{"features":{"subscriptions":null}}`,
		"subscriptions object":            `{"features":{"subscriptions":{}}}`,
		// The loader lower-cases a dotted capital I to i, though folding case does not match them
		"perpetual status with a dotted capital I":          `{"features":{"subscriptions":[{"enabled":true,"channel":"status","asset":"USDTMARG` + "\u0130" + `NEDFUTURES"},{"enabled":true,"channel":"status","asset":"CO` + "\u0130" + `NMARGINEDFUTURES"}]}}`,
		"perpetual status with an escaped dotted capital I": `{"features":{"subscriptions":[{"enabled":true,"channel":"status","asset":"USDTMARG\u0130NEDFUTURES"}]}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := disableStatusSubscriptions([]byte(input))
			require.NoErrorf(t, err, "disableStatusSubscriptions must not error for %s", input)
			assert.Equalf(t, input, string(got), "disableStatusSubscriptions should leave %s unchanged", input)
		})
	}
}

func TestReplaceSubscriptions(t *testing.T) {
	t.Parallel()
	// UpgradeExchange and DowngradeExchange refuse a configuration the loader cannot decode before reaching this
	input := []byte(`{"name":"Bitfinex","features":{"subscriptions":}}`)
	got, err := replaceSubscriptions(input, previousDefaults, currentDefaults)
	assert.ErrorContains(t, err, "error getting Bitfinex subscriptions", "replaceSubscriptions should report subscriptions it cannot get")
	assert.Equal(t, input, got, "replaceSubscriptions should leave a configuration it cannot read unchanged")
}

func TestShortInterval(t *testing.T) {
	t.Parallel()
	for d, exp := range map[time.Duration]string{
		time.Minute:                  "1m",
		10 * time.Second:             "10s",
		30 * time.Minute:             "30m",
		90 * time.Second:             "1m30s",
		time.Hour:                    "1h",
		90 * time.Minute:             "1h30m",
		24 * time.Hour:               "24h",
		2*time.Hour + 10*time.Second: "2h0m10s",
	} {
		t.Run(exp, func(t *testing.T) {
			t.Parallel()
			got := shortInterval(d)
			assert.Equalf(t, exp, got, "shortInterval should save %s as the config does", d)
			parsed, ok := parseInterval(json.RawMessage(`"` + got + `"`))
			require.Truef(t, ok, "the config loader must parse %q", got)
			assert.Equalf(t, d, parsed, "the config loader should parse %q as %s", got, d)
		})
	}
}

func TestMatchDefaults(t *testing.T) {
	t.Parallel()
	previous := testPreviousDefaults
	for name, tc := range map[string]struct {
		entries  []string
		defaults []defaultSubscription
		exp      bool
		typeErr  bool
	}{
		"previous defaults":              {entries: previous, defaults: previousDefaults, exp: true},
		"reordered":                      {entries: []string{previous[5], previous[4], previous[0], previous[3], previous[1], previous[2]}, defaults: previousDefaults, exp: true},
		"assets in other cases":          {entries: []string{`{"enabled":true,"channel":"ticker","asset":"ALL"}`, previous[1], `{"enabled":true,"channel":"candles","asset":"Spot","interval":"1m"}`, previous[3], previous[4], previous[5]}, defaults: previousDefaults, exp: true},
		"a channel in another case":      {entries: []string{`{"enabled":true,"channel":"Ticker","asset":"all"}`, previous[1], previous[2], previous[3], previous[4], previous[5]}, defaults: previousDefaults},
		"current defaults":               {entries: previous, defaults: currentDefaults},
		"missing entry":                  {entries: previous[:5], defaults: previousDefaults},
		"repeated entry":                 {entries: []string{previous[0], previous[0], previous[2], previous[3], previous[4], previous[5]}, defaults: previousDefaults},
		"unknown field":                  {entries: []string{`{"enabled":true,"channel":"ticker","asset":"all","custom":1}`, previous[1], previous[2], previous[3], previous[4], previous[5]}, defaults: previousDefaults},
		"no entries":                     {defaults: previousDefaults},
		"an entry that is not an object": {entries: []string{`"ticker"`}, defaults: previousDefaults, typeErr: true},
		// The loader lower-cases a dotted capital I to i, and refuses a long s, though folding case matches it to s
		"an asset with a dotted capital I": {entries: []string{previous[0], previous[1], previous[2], `{"enabled":true,"channel":"candles","asset":"MARG` + "\u0130" + `N","interval":"1m"}`, previous[4], previous[5]}, defaults: previousDefaults, exp: true},
		"an asset with a long s":           {entries: []string{previous[0], previous[1], `{"enabled":true,"channel":"candles","asset":"` + "\u017f" + `pot","interval":"1m"}`, previous[3], previous[4], previous[5]}, defaults: previousDefaults},
		"an asset with a trailing space":   {entries: []string{previous[0], previous[1], `{"enabled":true,"channel":"candles","asset":"spot ","interval":"1m"}`, previous[3], previous[4], previous[5]}, defaults: previousDefaults},
		"an interval just over a minute":   {entries: []string{previous[0], previous[1], `{"enabled":true,"channel":"candles","asset":"spot","interval":"1m0.0005s"}`, previous[3], previous[4], previous[5]}, defaults: previousDefaults},
		// The first entry already rules the defaults out, but the malformed second is still reported
		"a malformed entry after a customised one": {entries: []string{`{"custom":1}`, `{"params":"R0"}`}, defaults: previousDefaults, typeErr: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			entries := make([]json.RawMessage, len(tc.entries))
			for i := range tc.entries {
				entries[i] = json.RawMessage(tc.entries[i])
			}
			got, err := matchDefaults(entries, tc.defaults)
			if tc.typeErr {
				var typeErr *json.UnmarshalTypeError
				require.ErrorAs(t, err, &typeErr, "matchDefaults must report a malformed entry whichever defaults are matched")
			} else {
				require.NoError(t, err, "matchDefaults must not error")
			}
			assert.Equal(t, tc.exp, got, "matchDefaults should report whether each entry resolves to a different default")
		})
	}
}

func TestDefaultSubscriptionMatches(t *testing.T) {
	t.Parallel()
	enabled, disabled := true, false
	ticker := defaultSubscription{channel: "ticker", asset: allAssets}
	candles := defaultSubscription{channel: candlesChannel, asset: "spot", interval: time.Minute}
	orderbook := defaultSubscription{channel: "orderbook", asset: allAssets, levels: 100, params: map[string]any{"prec": "R0"}}
	for name, tc := range map[string]struct {
		d   defaultSubscription
		s   savedSubscription
		exp bool
	}{
		"ticker":                           {d: ticker, s: savedSubscription{Enabled: &enabled}, exp: true},
		"ticker with empty parameters":     {d: ticker, s: savedSubscription{Enabled: &enabled, Params: map[string]any{}}, exp: true},
		"ticker unauthenticated":           {d: ticker, s: savedSubscription{Enabled: &enabled, Authenticated: &disabled}, exp: true},
		"ticker authenticated":             {d: ticker, s: savedSubscription{Enabled: &enabled, Authenticated: &enabled}},
		"ticker disabled":                  {d: ticker, s: savedSubscription{Enabled: &disabled}},
		"ticker without enabled":           {d: ticker},
		"ticker with a parameter":          {d: ticker, s: savedSubscription{Enabled: &enabled, Params: map[string]any{"freq": "F1"}}},
		"ticker with an interval":          {d: ticker, s: savedSubscription{Enabled: &enabled, Interval: json.RawMessage(`"1m"`)}},
		"ticker with a raw interval":       {d: ticker, s: savedSubscription{Enabled: &enabled, Interval: json.RawMessage(`"raw"`)}},
		"ticker with a null interval":      {d: ticker, s: savedSubscription{Enabled: &enabled, Interval: json.RawMessage(`null`)}},
		"ticker with quoted levels":        {d: ticker, s: savedSubscription{Enabled: &enabled, Levels: json.RawMessage(`"0"`)}},
		"ticker with fractional levels":    {d: ticker, s: savedSubscription{Enabled: &enabled, Levels: json.RawMessage(`0.5`)}},
		"candles":                          {d: candles, s: savedSubscription{Enabled: &enabled, Interval: json.RawMessage(`"1m"`)}, exp: true},
		"candles in nanoseconds":           {d: candles, s: savedSubscription{Enabled: &enabled, Interval: json.RawMessage(`60000000000`)}, exp: true},
		"candles every 5m":                 {d: candles, s: savedSubscription{Enabled: &enabled, Interval: json.RawMessage(`"5m"`)}},
		"candles without an interval":      {d: candles, s: savedSubscription{Enabled: &enabled}},
		"candles with a null interval":     {d: candles, s: savedSubscription{Enabled: &enabled, Interval: json.RawMessage(`null`)}},
		"orderbook":                        {d: orderbook, s: savedSubscription{Enabled: &enabled, Params: map[string]any{"prec": "R0"}, Levels: json.RawMessage(`100`)}, exp: true},
		"orderbook with other levels":      {d: orderbook, s: savedSubscription{Enabled: &enabled, Params: map[string]any{"prec": "R0"}, Levels: json.RawMessage(`25`)}},
		"orderbook with null levels":       {d: orderbook, s: savedSubscription{Enabled: &enabled, Params: map[string]any{"prec": "R0"}, Levels: json.RawMessage(`null`)}},
		"orderbook with fractional levels": {d: orderbook, s: savedSubscription{Enabled: &enabled, Params: map[string]any{"prec": "R0"}, Levels: json.RawMessage(`100.5`)}},
		"orderbook with another precision": {d: orderbook, s: savedSubscription{Enabled: &enabled, Params: map[string]any{"prec": "P0"}, Levels: json.RawMessage(`100`)}},
		"orderbook without parameters":     {d: orderbook, s: savedSubscription{Enabled: &enabled, Levels: json.RawMessage(`100`)}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, tc.d.matches(&tc.s), "matches should report whether the saved subscription resolves to the default")
		})
	}
}

func TestParseLevels(t *testing.T) {
	t.Parallel()
	// The loader decodes levels into an int, which holds 2^31 only where it is 64 bits wide
	over32Bits := 0
	if strconv.IntSize == 64 {
		over32Bits = math.MaxInt32
		over32Bits++
	}
	for name, tc := range map[string]struct {
		raw json.RawMessage
		exp int
		ok  bool
	}{
		"absent":     {ok: true},
		"null":       {raw: json.RawMessage(`null`), ok: true},
		"zero":       {raw: json.RawMessage(`0`), ok: true},
		"levels":     {raw: json.RawMessage(`100`), exp: 100, ok: true},
		"negative":   {raw: json.RawMessage(`-1`), exp: -1, ok: true},
		"raw book":   {raw: json.RawMessage(`250`), exp: 250, ok: true},
		"over int32": {raw: json.RawMessage(`2147483648`), exp: over32Bits, ok: strconv.IntSize == 64},
		"fractional": {raw: json.RawMessage(`100.5`)},
		"decimal":    {raw: json.RawMessage(`100.0`)},
		"quoted":     {raw: json.RawMessage(`"100"`)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, ok := parseLevels(tc.raw)
			assert.Equalf(t, tc.ok, ok, "parseLevels should report whether the config loader decodes %s", tc.raw)
			assert.Equalf(t, tc.exp, got, "parseLevels should decode %s as the config loader does", tc.raw)
		})
	}
}

func TestParseInterval(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		raw json.RawMessage
		exp time.Duration
		ok  bool
	}{
		"absent":             {ok: true},
		"null":               {raw: json.RawMessage(`null`)},
		"nanoseconds":        {raw: json.RawMessage(`60000000000`), exp: time.Minute, ok: true},
		"duration":           {raw: json.RawMessage(`"1m0s"`), exp: time.Minute, ok: true},
		"short duration":     {raw: json.RawMessage(`"1m"`), exp: time.Minute, ok: true},
		"seconds":            {raw: json.RawMessage(`"60s"`), exp: time.Minute, ok: true},
		"milliseconds":       {raw: json.RawMessage(`"500ms"`), exp: 500 * time.Millisecond, ok: true},
		"fractional seconds": {raw: json.RawMessage(`"1m0.5s"`), exp: time.Minute + 500*time.Millisecond, ok: true},
		"microseconds":       {raw: json.RawMessage(`"500us"`), exp: 500 * time.Microsecond, ok: true},
		"a nanosecond":       {raw: json.RawMessage(`"1ns"`), exp: time.Nanosecond, ok: true},
		"negative duration":  {raw: json.RawMessage(`"-1m"`), exp: -time.Minute, ok: true},
		"minute unit":        {raw: json.RawMessage(`"1min"`), exp: time.Minute, ok: true},
		"capitalised unit":   {raw: json.RawMessage(`"2Mins"`), exp: 2 * time.Minute, ok: true},
		"dotted capital I":   {raw: json.RawMessage(`"1M` + "\u0130" + `N"`), exp: time.Minute, ok: true},
		"day":                {raw: json.RawMessage(`"1d"`), exp: 24 * time.Hour, ok: true},
		"week":               {raw: json.RawMessage(`"1w"`), exp: 7 * 24 * time.Hour, ok: true},
		"month":              {raw: json.RawMessage(`"1M"`), exp: 30 * 24 * time.Hour, ok: true},
		"months":             {raw: json.RawMessage(`"2months"`), exp: 60 * 24 * time.Hour, ok: true},
		"unknown unit":       {raw: json.RawMessage(`"1x"`)},
		"no count":           {raw: json.RawMessage(`"min"`)},
		"empty":              {raw: json.RawMessage(`""`)},
		"quoted nanoseconds": {raw: json.RawMessage(`"60000000000"`)},
		"count over 32 bits": {raw: json.RawMessage(`"2147483648sec"`), exp: 2147483648 * time.Second, ok: true},
		"most days":          {raw: json.RawMessage(`"106751d"`), exp: 106751 * 24 * time.Hour, ok: true},
		"a day too many":     {raw: json.RawMessage(`"106752d"`), ok: false},
		"count that wraps":   {raw: json.RawMessage(`"36028797018964028sec"`), ok: false},
		"count overflow":     {raw: json.RawMessage(`"99999999999999999999m"`)},
		"scaled overflow":    {raw: json.RawMessage(`"9223372036854775807w"`)},
		"fraction":           {raw: json.RawMessage(`1.5`)},
		"boolean":            {raw: json.RawMessage(`true`)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, ok := parseInterval(tc.raw)
			assert.Equalf(t, tc.ok, ok, "parseInterval should report whether the config loader parses %s", tc.raw)
			assert.Equalf(t, tc.exp, got, "parseInterval should parse %s as the config loader does", tc.raw)
		})
	}
	// Each unit the loader takes after a count once time.ParseDuration refuses it, in one case each: S and H stand for s
	// and h, which time.ParseDuration takes, and M is a month
	for scale, units := range map[time.Duration][]string{
		time.Second:         {"S", "sec", "secs", "second", "seconds"},
		time.Minute:         {"min", "mins", "minute", "minutes"},
		time.Hour:           {"H", "hr", "hrs", "hour", "hours"},
		24 * time.Hour:      {"d", "day", "days"},
		7 * 24 * time.Hour:  {"w", "wk", "wks", "week", "weeks"},
		30 * 24 * time.Hour: {"M", "mo", "month", "months"},
	} {
		for _, unit := range units {
			t.Run("2"+unit, func(t *testing.T) {
				t.Parallel()
				got, ok := parseInterval(json.RawMessage(`"2` + unit + `"`))
				require.Truef(t, ok, "parseInterval must parse 2%s as the config loader does", unit)
				assert.Equalf(t, 2*scale, got, "parseInterval should parse 2%s as two of the unit", unit)
			})
		}
	}
}
