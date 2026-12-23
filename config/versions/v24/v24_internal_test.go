package v24

import (
	"encoding/json" //nolint:depguard // Matches the encoding/json the migration uses
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestParseInterval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		raw  json.RawMessage
		exp  time.Duration
		ok   bool
	}{
		{name: "absent", raw: nil, ok: true},
		{name: "null", raw: json.RawMessage(`null`)},
		{name: "nanoseconds", raw: json.RawMessage(`100000000`), exp: 100 * time.Millisecond, ok: true},
		{name: "zero nanoseconds", raw: json.RawMessage(`0`), ok: true},
		{name: "negative zero nanoseconds", raw: json.RawMessage(`-0`), ok: true},
		{name: "fractional nanoseconds", raw: json.RawMessage(`0.0`)},
		{name: "milliseconds duration", raw: json.RawMessage(`"100ms"`), exp: 100 * time.Millisecond, ok: true},
		{name: "fractional seconds duration", raw: json.RawMessage(`"0.1s"`), exp: 100 * time.Millisecond, ok: true},
		{name: "zero duration", raw: json.RawMessage(`"0s"`), ok: true},
		{name: "quoted zero", raw: json.RawMessage(`"0"`), ok: true},
		{name: "quoted count without a unit", raw: json.RawMessage(`"100000000"`)},
		{name: "raw", raw: json.RawMessage(`"raw"`), exp: -1, ok: true},
		{name: "days", raw: json.RawMessage(`"1d"`), exp: 24 * time.Hour, ok: true},
		{name: "zero days", raw: json.RawMessage(`"0d"`), ok: true},
		{name: "upper case hours", raw: json.RawMessage(`"2H"`), exp: 2 * time.Hour, ok: true},
		{name: "spelt out weeks", raw: json.RawMessage(`"2weeks"`), exp: 14 * 24 * time.Hour, ok: true},
		{name: "upper case month", raw: json.RawMessage(`"3M"`), exp: 90 * 24 * time.Hour, ok: true},
		{name: "lower case minutes", raw: json.RawMessage(`"3m"`), exp: 3 * time.Minute, ok: true},
		{name: "abbreviated month", raw: json.RawMessage(`"1mo"`), exp: 30 * 24 * time.Hour, ok: true},
		{name: "unknown unit", raw: json.RawMessage(`"1y"`)},
		{name: "unit without a count", raw: json.RawMessage(`"d"`)},
		{name: "count too large for its unit", raw: json.RawMessage(`"9223372036854775807d"`)},
		{name: "count too large to parse", raw: json.RawMessage(`"92233720368547758070d"`)},
		{name: "escaped text the loader does not unescape", raw: json.RawMessage(`"\u0030s"`)},
		{name: "unparsable duration", raw: json.RawMessage(`"wibble"`)},
		{name: "boolean", raw: json.RawMessage(`true`)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok := parseInterval(tc.raw)
			assert.Equalf(t, tc.ok, ok, "parseInterval should report whether %s parses", tc.raw)
			assert.Equalf(t, tc.exp, got, "parseInterval should return the duration of %s", tc.raw)
		})
	}
}

func TestNormaliseAsset(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, input, exp string }{
		{name: "none", input: "", exp: ""},
		{name: "all", input: "all", exp: "all"},
		{name: "all in upper case", input: "ALL", exp: "all"},
		{name: "perpetual swap", input: "perpetualswap", exp: "perpetualswap"},
		{name: "perpetual swap in mixed case", input: "PerpetualSwap", exp: "perpetualswap"},
		{name: "swap", input: "swap", exp: "perpetualswap"},
		{name: "swap in upper case", input: "SWAP", exp: "perpetualswap"},
		{name: "spread", input: "spread", exp: "spread"},
		{name: "spread in title case", input: "Spread", exp: "spread"},
		{name: "option", input: "option", exp: "options"},
		{name: "options in title case", input: "Options", exp: "options"},
		{name: "unknown asset", input: "wibble", exp: "wibble"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, normaliseAsset(tc.input), "normaliseAsset should read %q as the config loader does", tc.input)
		})
	}
}

func TestReplaceSubscriptions(t *testing.T) {
	t.Parallel()
	from := []defaultSubscription{{channel: "myAccount", authenticated: true}, {channel: "block-tickers", asset: "perpetualswap"}}
	to := []defaultSubscription{{channel: "public-struc-block-trades"}, {channel: "sprd-trades", asset: "spread", authenticated: true}}
	for _, tc := range []struct {
		name, input, exp, errContains string
	}{
		{name: "no subscriptions", input: `{"name":"Okx"}`, exp: `{"name":"Okx"}`},
		{name: "null subscriptions", input: `{"features":{"subscriptions":null}}`, exp: `{"features":{"subscriptions":null}}`},
		{
			name:  "matching subscriptions",
			input: `{"features":{"subscriptions":[{"enabled":true,"channel":"block-tickers","asset":"SWAP"},{"enabled":true,"channel":"myAccount","authenticated":true}]}}`,
			exp:   `{"features":{"subscriptions":[{"enabled":true,"channel":"public-struc-block-trades"},{"enabled":true,"channel":"sprd-trades","asset":"spread","authenticated":true}]}}`,
		},
		{
			name:  "customised subscriptions",
			input: `{"features":{"subscriptions":[{"enabled":true,"channel":"block-tickers","asset":"futures"},{"enabled":true,"channel":"myAccount","authenticated":true}]}}`,
			exp:   `{"features":{"subscriptions":[{"enabled":true,"channel":"block-tickers","asset":"futures"},{"enabled":true,"channel":"myAccount","authenticated":true}]}}`,
		},
		{name: "malformed subscriptions", input: `{"features":{"subscriptions":}}`, errContains: "error getting OKX subscriptions"},
		{name: "subscriptions object", input: `{"features":{"subscriptions":{}}}`, errContains: "error decoding OKX subscriptions"},
		{name: "malformed entry", input: `{"features":{"subscriptions":["myAccount"]}}`, errContains: "error decoding OKX subscriptions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := replaceSubscriptions([]byte(tc.input), from, to)
			if tc.errContains != "" {
				require.ErrorContains(t, err, tc.errContains, "replaceSubscriptions must report the failing operation")
				assert.Equal(t, tc.input, string(got), "replaceSubscriptions should leave a malformed config unchanged")
				return
			}
			require.NoError(t, err, "replaceSubscriptions must not error")
			assert.Equal(t, tc.exp, string(got), "replaceSubscriptions should replace only subscriptions matching the defaults, writing them as the config saves them")
		})
	}
}

func TestAddSpreadSubscriptions(t *testing.T) {
	t.Parallel()
	const (
		spreadTrades = `{"enabled":true,"channel":"allTrades","asset":"spread"}`
		spreadBooks  = `{"enabled":true,"channel":"orderbook","asset":"spread"}`
		spreadTicker = `{"enabled":true,"channel":"ticker","asset":"spread"}`
		spreadOrders = `{"enabled":true,"channel":"myOrders","asset":"spread","authenticated":true}`
	)
	for channel, spreadEntry := range map[string]string{
		"allTrades": spreadTrades, "sprd-public-trades": spreadTrades,
		"orderbook": spreadBooks, "sprd-books5": spreadBooks, "sprd-books-l2-tbt": spreadBooks, "sprd-bbo-tbt": spreadBooks,
		"ticker": spreadTicker, "sprd-tickers": spreadTicker,
		"myOrders": spreadOrders, "sprd-orders": spreadOrders,
	} {
		for entry, covered := range map[string]string{
			`{"channel":"` + channel + `","asset":"Spread","pairs":"BTC-USDT_BTC-USDT-SWAP"}`: spreadEntry,
			`{"enabled":false,"channel":"` + channel + `","asset":"ALL"}`:                     spreadEntry,
			`{"enabled":false,"channel":"` + channel + `","asset":"spot"}`:                    "",
			`{"enabled":false,"channel":"` + channel + `","asset":""}`:                        "",
			`{"enabled":false,"channel":"` + strings.ToUpper(channel) + `","asset":"all"}`:    "",
			`{"enabled":false,"channel":"` + channel + ` ","asset":"all"}`:                    "",
		} {
			t.Run(entry, func(t *testing.T) {
				t.Parallel()
				exp := slices.DeleteFunc([]string{entry, spreadTrades, spreadBooks, spreadTicker, spreadOrders}, func(e string) bool { return e == covered })
				got, err := addSpreadSubscriptions([]byte(`{"features":{"subscriptions":[` + entry + `]}}`))
				require.NoError(t, err, "addSpreadSubscriptions must not error")
				assert.Equal(t, `{"features":{"subscriptions":[`+strings.Join(exp, ",")+`]}}`, string(got), "the saved subscriptions should gain an entry for each spread channel they do not cover")
			})
		}
	}
	for _, tc := range []struct {
		name, input, exp, errContains string
	}{
		{name: "no subscriptions", input: `{"name":"Okx"}`, exp: `{"name":"Okx"}`},
		{name: "null subscriptions", input: `{"features":{"subscriptions":null}}`, exp: `{"features":{"subscriptions":null}}`},
		{name: "empty subscriptions", input: `{"features":{"subscriptions":[]}}`, exp: `{"features":{"subscriptions":[]}}`},
		{
			name:  "spread channels named for another asset or none",
			input: `{"features":{"subscriptions":[{"channel":"allTrades","asset":"spot"},{"channel":"sprd-tickers"},{"channel":"orderbook","asset":"all","pairs":"BTC-USDT"},{"channel":"myOrders","asset":"all"}` + "\n" + `]}}`,
			exp:   `{"features":{"subscriptions":[{"channel":"allTrades","asset":"spot"},{"channel":"sprd-tickers"},{"channel":"orderbook","asset":"all","pairs":"BTC-USDT"},{"channel":"myOrders","asset":"all"},` + spreadTrades + `,` + spreadTicker + `]}}`,
		},
		{
			name:  "an exchange's channel name after other entries",
			input: `{"features":{"subscriptions":[` + "\n\t" + `{ "channel": "myAccount" },` + "\n\t" + `{ "channel": "sprd-tickers", "asset": "spread" }` + "\n" + `]}}`,
			exp:   `{"features":{"subscriptions":[` + "\n\t" + `{ "channel": "myAccount" },` + "\n\t" + `{ "channel": "sprd-tickers", "asset": "spread" },` + spreadTrades + `,` + spreadBooks + `,` + spreadOrders + `]}}`,
		},
		{name: "malformed subscriptions", input: `{"features":{"subscriptions":}}`, errContains: "error getting OKX subscriptions"},
		{name: "malformed entry", input: `{"features":{"subscriptions":["myAccount"]}}`, errContains: "error decoding OKX subscriptions"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := addSpreadSubscriptions([]byte(tc.input))
			if tc.errContains != "" {
				require.ErrorContains(t, err, tc.errContains, "addSpreadSubscriptions must report the failing operation")
				assert.Equal(t, tc.input, string(got), "addSpreadSubscriptions should leave a malformed config unchanged")
				return
			}
			require.NoError(t, err, "addSpreadSubscriptions must not error")
			assert.Equal(t, tc.exp, string(got), "saved subscriptions should gain only the spread entries they lack, and an empty list none")
		})
	}
}

func TestSavedSubscriptions(t *testing.T) {
	t.Parallel()
	// saved is a default subscription as the JSON encoder writes the config's
	type saved struct {
		Enabled       bool   `json:"enabled"`
		Channel       string `json:"channel"`
		Asset         string `json:"asset,omitempty"`
		Authenticated bool   `json:"authenticated,omitempty"`
	}
	for _, tc := range []struct {
		name     string
		defaults []defaultSubscription
	}{
		{name: "no defaults"},
		{name: "previous defaults", defaults: previousDefaults},
		{name: "current defaults", defaults: currentDefaults},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			encoded := make([]saved, len(tc.defaults))
			for i, d := range tc.defaults {
				encoded[i] = saved{Enabled: true, Channel: d.channel, Asset: d.asset, Authenticated: d.authenticated}
			}
			exp, err := json.Marshal(encoded)
			require.NoError(t, err, "Marshal must not error")
			assert.JSONEq(t, string(exp), string(savedSubscriptions(tc.defaults)), "savedSubscriptions should write the defaults as the JSON encoder does")
		})
	}
}

func TestMatchDefaults(t *testing.T) {
	t.Parallel()
	defaults := []defaultSubscription{{channel: "myAccount", authenticated: true}, {channel: "block-tickers", asset: "perpetualswap"}}
	const (
		account      = `{"enabled":true,"channel":"myAccount","authenticated":true}`
		blockTickers = `{"enabled":true,"channel":"block-tickers","asset":"perpetualswap"}`
	)
	for _, tc := range []struct {
		name    string
		entries []string
		exp     bool
		err     bool
	}{
		{name: "in order", entries: []string{account, blockTickers}, exp: true},
		{name: "any order", entries: []string{blockTickers, account}, exp: true},
		{name: "fewer entries", entries: []string{account}},
		{name: "no entries", entries: []string{}},
		{name: "more entries", entries: []string{account, blockTickers, blockTickers}},
		{name: "repeated channel", entries: []string{account, account}},
		{name: "other channel", entries: []string{account, `{"enabled":true,"channel":"public-block-trades","asset":"perpetualswap"}`}},
		{name: "different setting", entries: []string{account, `{"enabled":true,"channel":"block-tickers","asset":"futures"}`}},
		{name: "other field", entries: []string{account, `{"enabled":true,"channel":"block-tickers","asset":"perpetualswap","levels":5}`}},
		{name: "repeated field", entries: []string{account, `{"enabled":true,"channel":"block-tickers","asset":"perpetualswap","asset":"perpetualswap"}`}},
		{name: "field repeated under an escaped name", entries: []string{account, `{"enabled":true,"channel":"block-tickers","asset":"perpetualswap","\u0061sset":"perpetualswap"}`}},
		{name: "fields in another case", entries: []string{`{"ENABLED":true,"Channel":"myAccount","AUTHENTICATED":true}`, `{"Enabled":true,"CHANNEL":"block-tickers","aSSet":"perpetualswap"}`}, exp: true},
		{name: "field repeated in another case", entries: []string{account, `{"Enabled":false,"enabled":true,"channel":"block-tickers","asset":"perpetualswap"}`}},
		{name: "asset spelt with a long s", entries: []string{account, `{"enabled":true,"channel":"block-tickers","a\u017f\u017fet":"perpetualswap"}`}},
		{name: "interval spelt with a dotted I", entries: []string{account, `{"enabled":true,"channel":"block-tickers","asset":"perpetualswap","\u0130nterval":"1m"}`}},
		{name: "authenticated spelt with a dotted I", entries: []string{account, `{"enabled":true,"channel":"block-tickers","asset":"perpetualswap","authent\u0130cated":true}`}},
		{name: "entry not an object", entries: []string{account, `"block-tickers"`}, err: true},
		{name: "mistyped field", entries: []string{account, `{"enabled":"true","channel":"block-tickers","asset":"perpetualswap"}`}, err: true},
		{name: "mistyped field after another field", entries: []string{`{"enabled":true,"channel":"myAccount","levels":10}`, `{"enabled":"true","channel":"block-tickers"}`}, err: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			entries := make([]json.RawMessage, len(tc.entries))
			for i := range tc.entries {
				entries[i] = json.RawMessage(tc.entries[i])
			}
			matched, err := matchDefaults(entries, defaults)
			if tc.err {
				assert.Error(t, err, "matchDefaults should report a malformed entry")
				return
			}
			require.NoError(t, err, "matchDefaults must not error")
			assert.Equal(t, tc.exp, matched, "matchDefaults should report whether each entry resolves to a different default")
		})
	}
}

func TestDefaultSubscriptionMatches(t *testing.T) {
	t.Parallel()
	public := &defaultSubscription{channel: "block-tickers", asset: "perpetualswap"}
	private := &defaultSubscription{channel: "sprd-trades", asset: "spread", authenticated: true}
	withoutAsset := &defaultSubscription{channel: "public-struc-block-trades"}
	for _, tc := range []struct {
		name  string
		d     *defaultSubscription
		saved savedSubscription
		exp   bool
	}{
		{name: "public", d: public, saved: savedSubscription{Enabled: true, Asset: new("perpetualswap")}, exp: true},
		{name: "asset in another case", d: public, saved: savedSubscription{Enabled: true, Asset: new("PERPETUALSWAP")}, exp: true},
		{name: "asset alias", d: public, saved: savedSubscription{Enabled: true, Asset: new("Swap")}, exp: true},
		{name: "zero interval", d: public, saved: savedSubscription{Enabled: true, Asset: new("perpetualswap"), Interval: json.RawMessage(`"0s"`)}, exp: true},
		{name: "explicitly unauthenticated", d: public, saved: savedSubscription{Enabled: true, Asset: new("perpetualswap"), Authenticated: false}, exp: true},
		{name: "enabled absent", d: public, saved: savedSubscription{Asset: new("perpetualswap")}},
		{name: "disabled", d: public, saved: savedSubscription{Enabled: false, Asset: new("perpetualswap")}},
		{name: "other asset", d: public, saved: savedSubscription{Enabled: true, Asset: new("futures")}},
		{name: "wildcard asset", d: public, saved: savedSubscription{Enabled: true, Asset: new("all")}},
		{name: "asset absent", d: public, saved: savedSubscription{Enabled: true}},
		{name: "interval", d: public, saved: savedSubscription{Enabled: true, Asset: new("perpetualswap"), Interval: json.RawMessage(`"1m"`)}},
		{name: "raw interval", d: public, saved: savedSubscription{Enabled: true, Asset: new("perpetualswap"), Interval: json.RawMessage(`"raw"`)}},
		{name: "null interval", d: public, saved: savedSubscription{Enabled: true, Asset: new("perpetualswap"), Interval: json.RawMessage(`null`)}},
		{name: "authenticated public", d: public, saved: savedSubscription{Enabled: true, Asset: new("perpetualswap"), Authenticated: true}},
		{name: "private", d: private, saved: savedSubscription{Enabled: true, Asset: new("spread"), Authenticated: true}, exp: true},
		{name: "private without authentication", d: private, saved: savedSubscription{Enabled: true, Asset: new("spread")}},
		{name: "private explicitly unauthenticated", d: private, saved: savedSubscription{Enabled: true, Asset: new("spread"), Authenticated: false}},
		{name: "without an asset", d: withoutAsset, saved: savedSubscription{Enabled: true}, exp: true},
		{name: "with an asset where the default has none", d: withoutAsset, saved: savedSubscription{Enabled: true, Asset: new("spot")}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, tc.d.matches(&tc.saved), "matches should report whether the saved subscription resolves to the default")
		})
	}
}
