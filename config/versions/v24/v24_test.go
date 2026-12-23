package v24_test

import (
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	migration "github.com/thrasher-corp/gocryptotrader/config/versions/v24"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/configversion"
)

// The v23 and v24 default subscriptions as the config saves them
const (
	trades          = `{"enabled":true,"channel":"allTrades","asset":"all"}`
	orderbook       = `{"enabled":true,"channel":"orderbook","asset":"all"}`
	ticker          = `{"enabled":true,"channel":"ticker","asset":"all"}`
	orders          = `{"enabled":true,"channel":"myOrders","asset":"all","authenticated":true}`
	account         = `{"enabled":true,"channel":"myAccount","authenticated":true}`
	blockTickers    = `{"enabled":true,"channel":"block-tickers","asset":"perpetualswap"}`
	blockTrades     = `{"enabled":true,"channel":"public-block-trades","asset":"perpetualswap"}`
	structureTrades = `{"enabled":true,"channel":"public-struc-block-trades"}`
	spreadTrades    = `{"enabled":true,"channel":"sprd-trades","asset":"spread","authenticated":true}`
)

// The entries customised subscriptions gain for the spread channels they have none for
const (
	spreadPublicTrades = `{"enabled":true,"channel":"allTrades","asset":"spread"}`
	spreadOrderbook    = `{"enabled":true,"channel":"orderbook","asset":"spread"}`
	spreadTicker       = `{"enabled":true,"channel":"ticker","asset":"spread"}`
	spreadOrders       = `{"enabled":true,"channel":"myOrders","asset":"spread","authenticated":true}`
)

var (
	previousDefaults = []string{trades, orderbook, ticker, orders, account}
	currentDefaults  = []string{trades, orderbook, ticker, orders, account, blockTickers, blockTrades, structureTrades, spreadTrades}
)

// subscriptions returns an OKX config holding the subscription entries
func subscriptions(entries ...string) string {
	return `{"name":"Okx","features":{"subscriptions":[` + strings.Join(entries, ",") + `]}}`
}

// with returns entries with the entry at index i replaced
func with(entries []string, i int, entry string) []string {
	out := append([]string(nil), entries...)
	out[i] = entry
	return out
}

// field returns an entry with a field added before its closing brace
func field(entry, f string) string {
	return strings.TrimSuffix(entry, "}") + "," + f + "}"
}

// replaced returns entries with each pair of old and new strings replaced
func replaced(entries []string, oldnew ...string) []string {
	r := strings.NewReplacer(oldnew...)
	out := make([]string, len(entries))
	for i := range entries {
		out[i] = r.Replace(entries[i])
	}
	return out
}

func TestExchanges(t *testing.T) {
	t.Parallel()
	assert.Equal(t, []string{"Okx"}, new(migration.Version).Exchanges(), "Exchanges should only list OKX")
}

func TestUpgradeExchange(t *testing.T) {
	t.Parallel()
	t.Run("previous defaults", func(t *testing.T) {
		t.Parallel()
		for name, entries := range map[string][]string{
			"previous defaults":         previousDefaults,
			"reordered":                 {account, ticker, orders, trades, orderbook},
			"upper case assets":         replaced(previousDefaults, `"all"`, `"ALL"`),
			"title case assets":         replaced(previousDefaults, `"all"`, `"All"`),
			"nanosecond zero interval":  with(previousDefaults, 0, field(trades, `"interval":0`)),
			"duration zero interval":    with(previousDefaults, 1, field(orderbook, `"interval":"0s"`)),
			"day zero interval":         with(previousDefaults, 2, field(ticker, `"interval":"0d"`)),
			"quoted zero interval":      with(previousDefaults, 3, field(orders, `"interval":"0"`)),
			"explicit unauthenticated":  with(with(previousDefaults, 0, field(trades, `"authenticated":false`)), 2, field(ticker, `"authenticated":false`)),
			"null authenticated":        with(previousDefaults, 1, field(orderbook, `"authenticated":null`)),
			"empty account asset":       with(previousDefaults, 4, field(account, `"asset":""`)),
			"null account asset":        with(previousDefaults, 4, field(account, `"asset":null`)),
			"capitalised field":         with(previousDefaults, 1, strings.Replace(orderbook, `"enabled"`, `"Enabled"`, 1)),
			"title case fields":         replaced(previousDefaults, `"enabled"`, `"Enabled"`, `"channel"`, `"Channel"`, `"asset"`, `"Asset"`, `"authenticated"`, `"Authenticated"`),
			"upper case fields":         replaced(previousDefaults, `"enabled"`, `"ENABLED"`, `"channel"`, `"CHANNEL"`, `"asset"`, `"ASSET"`, `"authenticated"`, `"AUTHENTICATED"`),
			"upper case interval field": with(previousDefaults, 0, field(trades, `"INTERVAL":"0s"`)),
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				version := new(migration.Version)
				got, err := version.UpgradeExchange(t.Context(), []byte(subscriptions(entries...)))
				require.NoError(t, err, "UpgradeExchange must not error")
				assert.JSONEq(t, subscriptions(currentDefaults...), string(got), "UpgradeExchange should replace the previous defaults with the current defaults")
				again, err := version.UpgradeExchange(t.Context(), got)
				require.NoError(t, err, "repeated UpgradeExchange must not error")
				assert.Equal(t, got, again, "UpgradeExchange should be idempotent")
			})
		}
	})
	t.Run("customised subscriptions", func(t *testing.T) {
		t.Parallel()
		for name, entries := range map[string][]string{
			"empty":                                {},
			"missing entry":                        previousDefaults[:4],
			"extra entry":                          append(append([]string(nil), previousDefaults...), `{"enabled":true,"channel":"candles","asset":"spot","interval":"1m"}`),
			"added channel":                        append(append([]string(nil), previousDefaults...), blockTickers),
			"repeated entry":                       with(previousDefaults, 4, orders),
			"exchange specific account":            with(previousDefaults, 4, strings.Replace(account, `"myAccount"`, `"account"`, 1)),
			"disabled":                             with(previousDefaults, 0, strings.Replace(trades, `"enabled":true`, `"enabled":false`, 1)),
			"enabled omitted":                      with(previousDefaults, 1, strings.Replace(orderbook, `"enabled":true,`, ``, 1)),
			"enabled null":                         with(previousDefaults, 2, strings.Replace(ticker, `"enabled":true`, `"enabled":null`, 1)),
			"interval":                             with(previousDefaults, 1, field(orderbook, `"interval":"100ms"`)),
			"raw interval":                         with(previousDefaults, 0, field(trades, `"interval":"raw"`)),
			"null interval":                        with(previousDefaults, 0, field(trades, `"interval":null`)),
			"quoted count without a unit":          with(previousDefaults, 2, field(ticker, `"interval":"00"`)),
			"account asset":                        with(previousDefaults, 4, field(account, `"asset":"spot"`)),
			"account wildcard asset":               with(previousDefaults, 4, field(account, `"asset":"all"`)),
			"authenticated public":                 with(previousDefaults, 2, field(ticker, `"authenticated":true`)),
			"unauthenticated private":              with(previousDefaults, 3, strings.Replace(orders, `,"authenticated":true`, ``, 1)),
			"private explicitly public":            with(previousDefaults, 4, strings.Replace(account, `"authenticated":true`, `"authenticated":false`, 1)),
			"pairs":                                with(previousDefaults, 0, field(trades, `"pairs":"BTC-USDT"`)),
			"empty pairs":                          with(previousDefaults, 1, field(orderbook, `"pairs":""`)),
			"levels":                               with(previousDefaults, 1, field(orderbook, `"levels":5`)),
			"params":                               with(previousDefaults, 4, field(account, `"params":{"ccy":"USDT"}`)),
			"unknown field":                        with(previousDefaults, 3, field(orders, `"custom":"retained"`)),
			"field repeated in another case":       with(previousDefaults, 0, strings.Replace(trades, `"enabled":true`, `"Enabled":false,"enabled":true`, 1)),
			"asset spelt with a long s":            with(previousDefaults, 0, strings.Replace(trades, `"asset"`, `"a\u017f\u017fet"`, 1)),
			"interval spelt with a dotted I":       with(previousDefaults, 0, field(trades, `"\u0130nterval":"1m"`)),
			"authenticated spelt with a dotted I":  with(previousDefaults, 2, field(ticker, `"authent\u0130cated":true`)),
			"repeated key disables an entry":       with(previousDefaults, 0, strings.Replace(trades, `"enabled":true`, `"enabled":true,"enabled":false`, 1)),
			"public authenticated then null":       with(previousDefaults, 2, field(ticker, `"authenticated":true,"authenticated":null`)),
			"repeated asset":                       with(previousDefaults, 0, strings.Replace(trades, `"asset":"all"`, `"asset":"spot","asset":"all"`, 1)),
			"enabled then null":                    with(previousDefaults, 2, strings.Replace(ticker, `"enabled":true`, `"enabled":true,"enabled":null`, 1)),
			"private authenticated then null":      with(previousDefaults, 3, strings.Replace(orders, `"authenticated":true`, `"authenticated":true,"authenticated":null`, 1)),
			"unknown account asset then null":      with(previousDefaults, 4, field(account, `"asset":"unknown-asset","asset":null`)),
			"asset repeated under an escaped name": with(previousDefaults, 4, field(account, `"asset":"unknown-asset","\u0061sset":null`)),
			"current defaults":                     currentDefaults,
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				input := subscriptions(entries...)
				got, err := new(migration.Version).UpgradeExchange(t.Context(), []byte(input))
				require.NoError(t, err, "UpgradeExchange must accept customised subscriptions")
				assert.Equal(t, input, string(got), "UpgradeExchange should preserve customised subscriptions byte-for-byte")
			})
		}
	})
	t.Run("customised subscriptions missing spread channels", func(t *testing.T) {
		t.Parallel()
		for name, tc := range map[string]struct{ entries, added []string }{
			"one asset":                 {replaced(previousDefaults, `"all"`, `"spot"`), []string{spreadPublicTrades, spreadOrderbook, spreadTicker, spreadOrders}},
			"specific asset":            {with(previousDefaults, 0, strings.Replace(trades, `"all"`, `"spot"`, 1)), []string{spreadPublicTrades}},
			"order books of one asset":  {with(previousDefaults, 1, strings.Replace(orderbook, `"all"`, `"spot"`, 1)), []string{spreadOrderbook}},
			"orders of one asset":       {with(previousDefaults, 3, strings.Replace(orders, `"all"`, `"spot"`, 1)), []string{spreadOrders}},
			"asset omitted":             {with(previousDefaults, 1, strings.Replace(orderbook, `,"asset":"all"`, ``, 1)), []string{spreadOrderbook}},
			"wildcard asset then null":  {with(previousDefaults, 0, strings.Replace(trades, `"asset":"all"`, `"asset":"all","asset":null`, 1)), []string{spreadPublicTrades}},
			"exchange specific channel": {with(previousDefaults, 0, strings.Replace(trades, `"allTrades"`, `"trades"`, 1)), []string{spreadPublicTrades}},
			"channel in another case":   {with(previousDefaults, 2, strings.Replace(ticker, `"ticker"`, `"Ticker"`, 1)), []string{spreadTicker}},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				input, upgraded := subscriptions(tc.entries...), subscriptions(slices.Concat(tc.entries, tc.added)...)
				got, err := new(migration.Version).UpgradeExchange(t.Context(), []byte(input))
				require.NoError(t, err, "UpgradeExchange must accept customised subscriptions")
				assert.Equal(t, upgraded, string(got), "UpgradeExchange should add the spread subscriptions after the saved entries, which it should preserve byte-for-byte")
				// A downgrade keeps the added entries, so upgrading again adds none
				upgraded = `{"exchanges":[` + upgraded + `]}`
				configversion.Migrate(t, new(migration.Version), `{"exchanges":[`+input+`]}`, upgraded, upgraded)
			})
		}
	})
	t.Run("without subscriptions", func(t *testing.T) {
		t.Parallel()
		for _, input := range withoutSubscriptions {
			t.Run(input, func(t *testing.T) {
				t.Parallel()
				got, err := new(migration.Version).UpgradeExchange(t.Context(), []byte(input))
				require.NoErrorf(t, err, "UpgradeExchange must not error for %s", input)
				assert.Equalf(t, input, string(got), "UpgradeExchange should leave %s unchanged", input)
			})
		}
	})
	t.Run("malformed subscriptions", func(t *testing.T) {
		t.Parallel()
		for name, tc := range malformedSubscriptions(previousDefaults) {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				got, err := new(migration.Version).UpgradeExchange(t.Context(), []byte(tc.input))
				require.ErrorContains(t, err, tc.errContains, "UpgradeExchange must report the failing operation")
				assert.Equal(t, tc.input, string(got), "failed UpgradeExchange should preserve the input")
			})
		}
	})
}

func TestDowngradeExchange(t *testing.T) {
	t.Parallel()
	t.Run("current defaults", func(t *testing.T) {
		t.Parallel()
		for name, entries := range map[string][]string{
			"current defaults":                      currentDefaults,
			"reordered":                             {spreadTrades, account, blockTrades, trades, structureTrades, orders, blockTickers, ticker, orderbook},
			"upper case assets":                     replaced(currentDefaults, `"all"`, `"ALL"`, `"perpetualswap"`, `"PERPETUALSWAP"`, `"spread"`, `"SPREAD"`),
			"mixed case assets":                     replaced(currentDefaults, `"all"`, `"All"`, `"perpetualswap"`, `"PerpetualSwap"`, `"spread"`, `"Spread"`),
			"swap alias":                            replaced(currentDefaults, `"perpetualswap"`, `"swap"`),
			"upper case swap alias":                 replaced(currentDefaults, `"perpetualswap"`, `"SWAP"`),
			"null structure block trades asset":     with(currentDefaults, 7, field(structureTrades, `"asset":null`)),
			"zero block tickers interval":           with(currentDefaults, 5, field(blockTickers, `"interval":"0s"`)),
			"explicitly unauthenticated block feed": with(currentDefaults, 6, field(blockTrades, `"authenticated":false`)),
			"upper case fields":                     replaced(currentDefaults, `"enabled"`, `"ENABLED"`, `"channel"`, `"CHANNEL"`, `"asset"`, `"ASSET"`, `"authenticated"`, `"AUTHENTICATED"`),
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				version := new(migration.Version)
				got, err := version.DowngradeExchange(t.Context(), []byte(subscriptions(entries...)))
				require.NoError(t, err, "DowngradeExchange must not error")
				assert.JSONEq(t, subscriptions(previousDefaults...), string(got), "DowngradeExchange should replace the current defaults with the previous defaults")
				again, err := version.DowngradeExchange(t.Context(), got)
				require.NoError(t, err, "repeated DowngradeExchange must not error")
				assert.Equal(t, got, again, "DowngradeExchange should be idempotent")
			})
		}
	})
	// The previous version subscribes to the added channels whatever its subscriptions hold, so a customised list keeps
	// them as they are
	t.Run("customised subscriptions", func(t *testing.T) {
		t.Parallel()
		for name, entries := range map[string][]string{
			"missing spread trades":          currentDefaults[:8],
			"extra entry":                    append(append([]string(nil), currentDefaults...), `{"enabled":true,"channel":"candles","asset":"spot","interval":"1m"}`),
			"disabled block tickers":         with(currentDefaults, 5, strings.Replace(blockTickers, `"enabled":true`, `"enabled":false`, 1)),
			"wildcard block trades":          with(currentDefaults, 6, strings.Replace(blockTrades, `"perpetualswap"`, `"all"`, 1)),
			"futures block tickers":          with(currentDefaults, 5, strings.Replace(blockTickers, `"perpetualswap"`, `"futures"`, 1)),
			"structure block trades asset":   with(currentDefaults, 7, field(structureTrades, `"asset":"spot"`)),
			"unauthenticated spread trades":  with(currentDefaults, 8, strings.Replace(spreadTrades, `,"authenticated":true`, ``, 1)),
			"spread trades of every asset":   with(currentDefaults, 8, strings.Replace(spreadTrades, `"spread"`, `"all"`, 1)),
			"generic spread trades channel":  with(currentDefaults, 8, strings.Replace(spreadTrades, `"sprd-trades"`, `"myTrades"`, 1)),
			"block tickers pairs":            with(currentDefaults, 5, field(blockTickers, `"pairs":"BTC-USD-SWAP"`)),
			"block trades interval":          with(currentDefaults, 6, field(blockTrades, `"interval":"1m"`)),
			"field repeated in another case": with(currentDefaults, 5, strings.Replace(blockTickers, `"enabled":true`, `"Enabled":false,"enabled":true`, 1)),
			"asset spelt with a long s":      with(currentDefaults, 5, strings.Replace(blockTickers, `"asset"`, `"a\u017f\u017fet"`, 1)),
			"interval spelt with a dotted I": with(currentDefaults, 6, field(blockTrades, `"\u0130nterval":"1m"`)),
			"previous defaults":              previousDefaults,
			"without spreads":                replaced(previousDefaults, `"all"`, `"spot"`),
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				input := subscriptions(entries...)
				got, err := new(migration.Version).DowngradeExchange(t.Context(), []byte(input))
				require.NoError(t, err, "DowngradeExchange must accept customised subscriptions")
				assert.Equal(t, input, string(got), "DowngradeExchange should preserve customised subscriptions byte-for-byte")
			})
		}
	})
	t.Run("without subscriptions", func(t *testing.T) {
		t.Parallel()
		for _, input := range withoutSubscriptions {
			t.Run(input, func(t *testing.T) {
				t.Parallel()
				got, err := new(migration.Version).DowngradeExchange(t.Context(), []byte(input))
				require.NoErrorf(t, err, "DowngradeExchange must not error for %s", input)
				assert.Equalf(t, input, string(got), "DowngradeExchange should leave %s unchanged", input)
			})
		}
	})
	t.Run("malformed subscriptions", func(t *testing.T) {
		t.Parallel()
		for name, tc := range malformedSubscriptions(currentDefaults) {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				got, err := new(migration.Version).DowngradeExchange(t.Context(), []byte(tc.input))
				require.ErrorContains(t, err, tc.errContains, "DowngradeExchange must report the failing operation")
				assert.Equal(t, tc.input, string(got), "failed DowngradeExchange should preserve the input")
			})
		}
	})
}

// withoutSubscriptions are configurations which hold no subscriptions to migrate
var withoutSubscriptions = []string{
	`{"name":"Okx"}`,
	`{"name":"Okx","features":{}}`,
	`{"name":"Okx","features":{"subscriptions":null}}`,
}

// malformedSubscriptions returns configurations whose subscriptions cannot be migrated, with the error each reports;
// an entry the loader cannot decode is reported among defaults the migration would otherwise replace
func malformedSubscriptions(defaults []string) map[string]struct{ input, errContains string } {
	return map[string]struct{ input, errContains string }{
		"subscriptions object":  {input: `{"features":{"subscriptions":{}}}`, errContains: "error decoding OKX subscriptions"},
		"subscription string":   {input: `{"features":{"subscriptions":["allTrades","orderbook","ticker","myOrders","myAccount"]}}`, errContains: "error decoding OKX subscriptions"},
		"enabled string":        {input: subscriptions(with(defaults, 0, strings.Replace(defaults[0], `"enabled":true`, `"enabled":"true"`, 1))...), errContains: "error decoding OKX subscriptions"},
		"authenticated string":  {input: subscriptions(with(defaults, 3, strings.Replace(defaults[3], `"authenticated":true`, `"authenticated":"true"`, 1))...), errContains: "error decoding OKX subscriptions"},
		"subscriptions missing": {input: `{"features":{"subscriptions":}}`, errContains: "error getting OKX subscriptions"},
	}
}

func TestRegisteredMigration(t *testing.T) {
	t.Parallel()
	previous := strings.Join(previousDefaults, ",")
	current := strings.Join(currentDefaults, ",")
	// The engine finds an exchange by its name in any case, so a saved name in another case must migrate too
	for _, name := range []string{"Okx", "OKX", "okx"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			// Other exchanges with the same subscriptions are not migrated
			kraken := `{"name":"Kraken","features":{"subscriptions":[` + previous + `]}}`
			input := `{"exchanges":[{"name":"` + name + `","features":{"subscriptions":[` + previous + `]}},` + kraken + `]}`
			configversion.Migrate(t, new(migration.Version), input, `{"exchanges":[{"name":"`+name+`","features":{"subscriptions":[`+current+`]}},`+kraken+`]}`, input)
		})
	}
}
