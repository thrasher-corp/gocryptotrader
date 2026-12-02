package v24_test

import (
	"bytes"
	"context"
	"strconv"
	"strings"
	"testing"

	"github.com/buger/jsonparser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/config/versions"
	migration "github.com/thrasher-corp/gocryptotrader/config/versions/v24"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/configversion"
)

// The previous and current default subscriptions as the config saves them
const (
	heartbeatEntry  = `{"enabled":true,"channel":"heartbeat"}`
	statusEntry     = `{"enabled":true,"channel":"status","asset":"all"}`
	spotTicker      = `{"enabled":true,"channel":"ticker","asset":"spot"}`
	spotCandles     = `{"enabled":true,"channel":"candles","asset":"spot"}`
	spotTrades      = `{"enabled":true,"channel":"allTrades","asset":"spot"}`
	spotOrderbook   = `{"enabled":true,"channel":"orderbook","asset":"spot"}`
	accountEntry    = `{"enabled":true,"channel":"myAccount","asset":"all","authenticated":true}`
	tickerBatch     = `{"enabled":true,"channel":"ticker_batch","asset":"spot"}`
	tickerEntry     = `{"enabled":true,"channel":"ticker","asset":"all"}`
	candlesEntry    = `{"enabled":true,"channel":"candles","asset":"all","interval":"5m"}`
	tradesEntry     = `{"enabled":true,"channel":"allTrades","asset":"all"}`
	orderbookEntry  = `{"enabled":true,"channel":"orderbook","asset":"all"}`
	balanceSummary  = `{"enabled":true,"channel":"futures_balance_summary","authenticated":true}`
	derivativesBook = `{"enabled":true,"channel":"book","asset":"usdcmarginedfutures"}`
)

var (
	previousDefaults = []string{heartbeatEntry, statusEntry, spotTicker, spotCandles, spotTrades, spotOrderbook, accountEntry, tickerBatch}
	currentDefaults  = []string{tickerEntry, candlesEntry, tradesEntry, orderbookEntry, statusEntry, accountEntry}
	// previousExample is the subscription list the previous version's config_example.json shipped
	previousExample = []string{heartbeatEntry, `{"enabled":false,"channel":"status","authenticated":true}`, spotTicker, spotCandles, spotTrades, spotOrderbook, `{"enabled":true,"channel":"account","authenticated":true}`, `{"enabled":false,"channel":"ticker_batch","asset":"spot"}`}
)

// subscriptions returns a Coinbase config holding the subscription entries
func subscriptions(entries ...string) string {
	return `{"name":"Coinbase","features":{"subscriptions":[` + strings.Join(entries, ",") + `]}}`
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
	assert.Equal(t, []string{"Coinbase"}, new(migration.Version).Exchanges(), "Exchanges should only list Coinbase")
}

func TestUpgradeExchange(t *testing.T) {
	t.Parallel()
	t.Run("replaces the previous defaults", func(t *testing.T) {
		t.Parallel()
		for name, entries := range map[string][]string{
			"previous defaults":         previousDefaults,
			"reordered":                 {tickerBatch, accountEntry, spotOrderbook, spotTrades, spotCandles, spotTicker, statusEntry, heartbeatEntry},
			"upper case assets":         replaced(previousDefaults, `"all"`, `"ALL"`, `"spot"`, `"SPOT"`),
			"title case assets":         replaced(previousDefaults, `"all"`, `"All"`, `"spot"`, `"Spot"`),
			"empty heartbeat asset":     with(previousDefaults, 0, field(heartbeatEntry, `"asset":""`)),
			"zero candles interval":     with(previousDefaults, 3, field(spotCandles, `"interval":"0s"`)),
			"nanosecond zero interval":  with(previousDefaults, 3, field(spotCandles, `"interval":0`)),
			"zero levels":               with(previousDefaults, 5, field(spotOrderbook, `"levels":0`)),
			"null levels":               with(previousDefaults, 5, field(spotOrderbook, `"levels":null`)),
			"empty params":              with(previousDefaults, 2, field(spotTicker, `"params":{}`)),
			"null params":               with(previousDefaults, 4, field(spotTrades, `"params":null`)),
			"explicit unauthenticated":  with(previousDefaults, 7, field(tickerBatch, `"authenticated":false`)),
			"null authenticated":        with(previousDefaults, 1, field(statusEntry, `"authenticated":null`)),
			"repeated key last applies": with(previousDefaults, 2, strings.Replace(spotTicker, `"asset":"spot"`, `"asset":"futures","asset":"spot"`, 1)),
			"legacy level2_batch":       {`{"enabled":true,"channel":"level2_batch","asset":"spot"}`, spotTicker},
			"legacy matches":            {`{"enabled":false,"channel":"matches"}`, `{"enabled":true,"channel":"custom","asset":"spot","pairs":"BTC-USD"}`},
			"master's example config":   previousExample,
			"reordered example config":  {previousExample[7], previousExample[6], previousExample[5], previousExample[4], previousExample[3], previousExample[2], previousExample[1], previousExample[0]},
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

	t.Run("keeps customised subscriptions generatable", func(t *testing.T) {
		t.Parallel()
		// Disabling a default customises the list, which is kept
		custom := with(previousDefaults, 7, strings.Replace(tickerBatch, `"enabled":true`, `"enabled":false`, 1))
		fiveMinutes := field(spotCandles, `"interval":"5m"`)
		assetless := `{"enabled":true,"channel":"ticker"}`
		disabledAssetless := `{"enabled":false,"channel":"ticker"}`
		otherIntervals := []string{
			heartbeatEntry, field(statusEntry, `"interval":"1m"`), field(spotTicker, `"interval":"1m"`), spotCandles,
			field(spotTrades, `"interval":"1m"`), field(spotOrderbook, `"interval":"1m"`), accountEntry, field(tickerBatch, `"interval":"1m"`),
		}
		for name, tc := range map[string]struct{ entries, exp []string }{
			// The previous version sent no interval, and Coinbase's candles are five minutes
			"defaults with an interval": {with(previousDefaults, 3, field(spotCandles, `"interval":"1m"`)), with(previousDefaults, 3, fiveMinutes)},
			"one minute":                {with(custom, 3, field(spotCandles, `"interval":"1m"`)), with(custom, 3, fiveMinutes)},
			"duration":                  {with(custom, 3, field(spotCandles, `"interval":"1m0s"`)), with(custom, 3, fiveMinutes)},
			"nanoseconds":               {with(custom, 3, field(spotCandles, `"interval":60000000000`)), with(custom, 3, fiveMinutes)},
			"units":                     {with(custom, 3, field(spotCandles, `"interval":"15min"`)), with(custom, 3, fiveMinutes)},
			"hourly":                    {with(custom, 3, field(spotCandles, `"interval":"1h"`)), with(custom, 3, fiveMinutes)},
			"raw":                       {with(custom, 3, field(spotCandles, `"interval":"raw"`)), with(custom, 3, fiveMinutes)},
			"raw nanoseconds":           {with(custom, 3, field(spotCandles, `"interval":-1`)), with(custom, 3, fiveMinutes)},
			"negative interval":         {with(custom, 3, field(spotCandles, `"interval":"-1m"`)), with(custom, 3, fiveMinutes)},
			"seconds":                   {with(custom, 3, field(spotCandles, `"interval":"30s"`)), with(custom, 3, fiveMinutes)},
			"sub-second interval":       {with(custom, 3, field(spotCandles, `"interval":"500ms"`)), with(custom, 3, fiveMinutes)},
			"title case asset":          {with(custom, 3, `{"enabled":true,"channel":"candles","asset":"Spot","interval":"1m"}`), with(custom, 3, `{"enabled":true,"channel":"candles","asset":"Spot","interval":"5m"}`)},
			"upper case asset":          {with(custom, 3, `{"enabled":true,"channel":"candles","asset":"SPOT","interval":"1m"}`), with(custom, 3, `{"enabled":true,"channel":"candles","asset":"SPOT","interval":"5m"}`)},
			"wildcard asset":            {with(custom, 3, `{"enabled":true,"channel":"candles","asset":"all","interval":"1m"}`), with(custom, 3, `{"enabled":true,"channel":"candles","asset":"all","interval":"5m"}`)},
			"upper case wildcard":       {with(custom, 3, `{"enabled":true,"channel":"candles","asset":"ALL","interval":"1m"}`), with(custom, 3, `{"enabled":true,"channel":"candles","asset":"ALL","interval":"5m"}`)},
			"wildcard without interval": {with(custom, 3, `{"enabled":true,"channel":"candles","asset":"all"}`), with(custom, 3, `{"enabled":true,"channel":"candles","asset":"all","interval":"5m"}`)},
			"wildcard zero interval":    {with(custom, 3, `{"enabled":true,"channel":"candles","asset":"all","interval":"0s"}`), with(custom, 3, `{"enabled":true,"channel":"candles","asset":"all","interval":"5m"}`)},
			"wildcard nanosecond zero":  {with(custom, 3, `{"enabled":true,"channel":"candles","asset":"all","interval":0}`), with(custom, 3, `{"enabled":true,"channel":"candles","asset":"all","interval":"5m"}`)},
			"All without an interval":   {with(custom, 3, `{"enabled":true,"channel":"candles","asset":"All"}`), with(custom, 3, `{"enabled":true,"channel":"candles","asset":"All","interval":"5m"}`)},
			"wildcard five minutes":     {with(custom, 3, `{"enabled":true,"channel":"candles","asset":"all","interval":"5m0s"}`), with(custom, 3, `{"enabled":true,"channel":"candles","asset":"all","interval":"5m0s"}`)},
			"wildcard null interval":    {with(custom, 3, `{"enabled":true,"channel":"candles","asset":"all","interval":null}`), with(custom, 3, `{"enabled":true,"channel":"candles","asset":"all","interval":null}`)},
			"wildcard with parameters":  {with(custom, 3, `{"enabled":true,"channel":"candles","asset":"all","params":{"custom":"keep"}}`), with(custom, 3, `{"enabled":true,"channel":"candles","asset":"all","params":{"custom":"keep"},"interval":"5m"}`)},
			"disabled wildcard":         {with(custom, 3, `{"enabled":false,"channel":"candles","asset":"all"}`), with(custom, 3, `{"enabled":false,"channel":"candles","asset":"all"}`)},
			"futures without interval":  {append(append([]string(nil), custom...), `{"enabled":true,"channel":"candles","asset":"futures"}`), append(append([]string(nil), custom...), `{"enabled":true,"channel":"candles","asset":"futures"}`)},
			"futures":                   {append(append([]string(nil), custom...), `{"enabled":true,"channel":"candles","asset":"futures","interval":"1m"}`), append(append([]string(nil), custom...), `{"enabled":true,"channel":"candles","asset":"futures","interval":"5m"}`)},
			"title case futures":        {append(append([]string(nil), custom...), `{"enabled":true,"channel":"candles","asset":"Futures","interval":"1m"}`), append(append([]string(nil), custom...), `{"enabled":true,"channel":"candles","asset":"Futures","interval":"5m"}`)},
			"five minutes":              {with(custom, 3, fiveMinutes), with(custom, 3, fiveMinutes)},
			"five minute duration":      {with(custom, 3, field(spotCandles, `"interval":"5m0s"`)), with(custom, 3, field(spotCandles, `"interval":"5m0s"`))},
			"five minute nanoseconds":   {with(custom, 3, field(spotCandles, `"interval":300000000000`)), with(custom, 3, field(spotCandles, `"interval":300000000000`))},
			"five minute units":         {with(custom, 3, field(spotCandles, `"interval":"5min"`)), with(custom, 3, field(spotCandles, `"interval":"5min"`))},
			"five minute seconds":       {with(custom, 3, field(spotCandles, `"interval":"300s"`)), with(custom, 3, field(spotCandles, `"interval":"300s"`))},
			"zero interval":             {with(custom, 3, field(spotCandles, `"interval":"0s"`)), with(custom, 3, field(spotCandles, `"interval":"0s"`))},
			"null interval":             {with(custom, 3, field(spotCandles, `"interval":null`)), with(custom, 3, field(spotCandles, `"interval":null`))},
			"disabled":                  {with(custom, 3, `{"enabled":false,"channel":"candles","asset":"spot","interval":"1m"}`), with(custom, 3, `{"enabled":false,"channel":"candles","asset":"spot","interval":"1m"}`)},
			"enabled null":              {with(custom, 3, `{"enabled":null,"channel":"candles","asset":"spot","interval":"1m"}`), with(custom, 3, `{"enabled":null,"channel":"candles","asset":"spot","interval":"1m"}`)},
			"enabled omitted":           {with(custom, 3, `{"channel":"candles","asset":"spot","interval":"1m"}`), with(custom, 3, `{"channel":"candles","asset":"spot","interval":"1m"}`)},
			"gateway asset":             {append(append([]string(nil), custom...), `{"enabled":true,"channel":"candles","asset":"usdcmarginedfutures","interval":"1m"}`), append(append([]string(nil), custom...), `{"enabled":true,"channel":"candles","asset":"usdcmarginedfutures","interval":"1m"}`)},
			"coin-margined asset":       {append(append([]string(nil), custom...), `{"enabled":true,"channel":"candles","asset":"coinmarginedfutures","interval":"1m"}`), append(append([]string(nil), custom...), `{"enabled":true,"channel":"candles","asset":"coinmarginedfutures","interval":"1m"}`)},
			"ticker interval":           {with(custom, 2, field(spotTicker, `"interval":"1m"`)), with(custom, 2, field(spotTicker, `"interval":"1m"`))},
			"other channel intervals":   {otherIntervals, otherIntervals},
			"authenticated candles":     {with(custom, 3, `{"enabled":true,"channel":"candles","asset":"spot","interval":"1m","authenticated":true}`), with(custom, 3, `{"enabled":true,"channel":"candles","asset":"spot","interval":"5m","authenticated":true}`)},
			"unauthenticated candles":   {with(custom, 3, `{"enabled":true,"channel":"candles","asset":"spot","interval":"1m","authenticated":false}`), with(custom, 3, `{"enabled":true,"channel":"candles","asset":"spot","interval":"5m","authenticated":false}`)},
			"candles with parameters":   {with(custom, 3, `{"enabled":true,"channel":"candles","asset":"spot","interval":"1m","params":{"custom":"keep"}}`), with(custom, 3, `{"enabled":true,"channel":"candles","asset":"spot","interval":"5m","params":{"custom":"keep"}}`)},
			"candles with levels":       {with(custom, 3, `{"enabled":true,"channel":"candles","asset":"spot","interval":"1m","levels":10}`), with(custom, 3, `{"enabled":true,"channel":"candles","asset":"spot","interval":"5m","levels":10}`)},
			"first entry":               {with(custom, 0, `{"enabled":true,"channel":"candles","asset":"spot","interval":"1m"}`), with(custom, 0, `{"enabled":true,"channel":"candles","asset":"spot","interval":"5m"}`)},
			// The previous version requested no products for a product channel without an asset or pairs, so the upgrade
			// disables such an entry
			"ticker without an asset":        {with(custom, 2, assetless), with(custom, 2, disabledAssetless)},
			"empty asset":                    {with(custom, 2, `{"enabled":true,"channel":"ticker","asset":""}`), with(custom, 2, `{"enabled":false,"channel":"ticker","asset":""}`)},
			"candles without an asset":       {with(custom, 3, `{"enabled":true,"channel":"candles","interval":"1m"}`), with(custom, 3, `{"enabled":false,"channel":"candles","interval":"1m"}`)},
			"trades without an asset":        {with(custom, 4, `{"enabled":true,"channel":"allTrades"}`), with(custom, 4, `{"enabled":false,"channel":"allTrades"}`)},
			"orderbook without an asset":     {with(custom, 5, `{"enabled":true,"channel":"orderbook"}`), with(custom, 5, `{"enabled":false,"channel":"orderbook"}`)},
			"status without an asset":        {with(custom, 1, `{"enabled":true,"channel":"status"}`), with(custom, 1, `{"enabled":false,"channel":"status"}`)},
			"ticker batch without an asset":  {with(custom, 7, `{"enabled":true,"channel":"ticker_batch"}`), with(custom, 7, `{"enabled":false,"channel":"ticker_batch"}`)},
			"parameters without an asset":    {with(custom, 2, `{"enabled":true,"channel":"ticker","params":{"custom":"keep"}}`), with(custom, 2, `{"enabled":false,"channel":"ticker","params":{"custom":"keep"}}`)},
			"levels without an asset":        {with(custom, 5, `{"enabled":true,"channel":"orderbook","levels":10}`), with(custom, 5, `{"enabled":false,"channel":"orderbook","levels":10}`)},
			"authenticated without an asset": {with(custom, 2, `{"enabled":true,"channel":"ticker","authenticated":true}`), with(custom, 2, `{"enabled":false,"channel":"ticker","authenticated":true}`)},
			"account without an asset":       {with(custom, 6, `{"enabled":true,"channel":"myAccount","authenticated":true}`), with(custom, 6, `{"enabled":true,"channel":"myAccount","authenticated":true}`)},
			// The config loader refuses a blank asset rather than reading it as none
			"blank asset": {with(custom, 2, `{"enabled":true,"channel":"ticker","asset":" "}`), with(custom, 2, `{"enabled":true,"channel":"ticker","asset":" "}`)},
			// Both versions match channel names exactly, so neither takes this for its ticker channel
			"capitalised channel": {with(custom, 2, `{"enabled":true,"channel":"Ticker"}`), with(custom, 2, `{"enabled":true,"channel":"Ticker"}`)},
			// The loader matches a field's key in any case, and the last key read applies, so the field is set after it
			"capitalised enabled":  {with(custom, 2, `{"Enabled":true,"channel":"ticker"}`), with(custom, 2, `{"Enabled":true,"channel":"ticker","enabled":false}`)},
			"capitalised interval": {with(custom, 3, `{"enabled":true,"channel":"candles","asset":"spot","Interval":"1m"}`), with(custom, 3, `{"enabled":true,"channel":"candles","asset":"spot","Interval":"1m","interval":"5m"}`)},
			"each entry changed": {
				with(with(with(custom, 2, assetless), 3, field(spotCandles, `"interval":"1m"`)), 4, `{"enabled":true,"channel":"allTrades"}`),
				with(with(with(custom, 2, disabledAssetless), 3, fiveMinutes), 4, `{"enabled":false,"channel":"allTrades"}`),
			},
			"every position changed": {
				[]string{
					assetless, field(spotCandles, `"interval":"1m"`), `{"enabled":true,"channel":"allTrades"}`, `{"enabled":true,"channel":"orderbook"}`, `{"enabled":true,"channel":"status"}`,
					`{"enabled":true,"channel":"ticker_batch"}`, `{"enabled":true,"channel":"candles","asset":"futures","interval":"1m"}`, `{"enabled":true,"channel":"candles","asset":"all","interval":"raw"}`,
					`{"enabled":true,"channel":"candles"}`, field(spotCandles, `"interval":"15min"`),
				},
				[]string{
					disabledAssetless, fiveMinutes, `{"enabled":false,"channel":"allTrades"}`, `{"enabled":false,"channel":"orderbook"}`, `{"enabled":false,"channel":"status"}`,
					`{"enabled":false,"channel":"ticker_batch"}`, `{"enabled":true,"channel":"candles","asset":"futures","interval":"5m"}`, `{"enabled":true,"channel":"candles","asset":"all","interval":"5m"}`,
					`{"enabled":false,"channel":"candles"}`, fiveMinutes,
				},
			},
			"defaults and one without": {append(append([]string(nil), previousDefaults...), assetless), append(append([]string(nil), currentDefaults...), disabledAssetless)},
			"example and one without":  {append(append([]string(nil), previousExample...), assetless), append(append([]string(nil), currentDefaults...), disabledAssetless)},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				version := new(migration.Version)
				got, err := version.UpgradeExchange(t.Context(), []byte(subscriptions(tc.entries...)))
				require.NoError(t, err, "UpgradeExchange must not error")
				assert.JSONEq(t, subscriptions(tc.exp...), string(got), "UpgradeExchange should change only the subscriptions the current version cannot generate, before matching the defaults")
				again, err := version.UpgradeExchange(t.Context(), got)
				require.NoError(t, err, "repeated UpgradeExchange must not error")
				assert.Equal(t, got, again, "UpgradeExchange should be idempotent")
			})
		}
	})

	t.Run("keeps a disabled exchange's subscriptions generatable", func(t *testing.T) {
		t.Parallel()
		// An exchange disabled in the config can be enabled later, so its subscriptions are upgraded as an enabled one's are
		disabled := func(entries []string) string {
			return strings.Replace(subscriptions(entries...), `{"name":"Coinbase",`, `{"name":"Coinbase","enabled":false,`, 1)
		}
		entries := append(with(previousDefaults, 3, field(spotCandles, `"interval":"1m"`)), `{"enabled":true,"channel":"ticker"}`,
			`{"enabled":true,"channel":"orderbook","asset":"all","levels":50}`, `{"enabled":true,"channel":"candles","asset":"all"}`)
		exp := append(with(previousDefaults, 3, field(spotCandles, `"interval":"5m"`)), `{"enabled":false,"channel":"ticker"}`,
			`{"enabled":true,"channel":"orderbook","asset":"spot","levels":50}`, `{"enabled":true,"channel":"orderbook","asset":"futures","levels":50}`,
			`{"enabled":true,"channel":"candles","asset":"all","interval":"5m"}`)
		got, err := new(migration.Version).UpgradeExchange(t.Context(), []byte(disabled(entries)))
		require.NoError(t, err, "UpgradeExchange must not error for a disabled exchange")
		assert.JSONEq(t, disabled(exp), string(got), "UpgradeExchange should upgrade a disabled exchange's subscriptions as it does an enabled one's")
	})

	t.Run("moves product channels with pairs to their pairs' assets", func(t *testing.T) {
		t.Parallel()
		// The previous version requested a product channel without an asset for its pairs, whatever their asset
		withPairs := func(pairs string, entries []string) string {
			return strings.Replace(subscriptions(entries...), `{"name":"Coinbase",`, `{"name":"Coinbase","currencyPairs":{"pairs":`+pairs+`},`, 1)
		}
		listed := `{"spot":{"assetEnabled":true,"enabled":"BTC-USD","available":"BTC-USD,ETH-USD"},"futures":{"assetEnabled":true,"enabled":"BIP-20DEC30-CDE","available":"BIP-20DEC30-CDE,BIT-30OCT26-CDE"}}`
		custom := with(previousDefaults, 7, strings.Replace(tickerBatch, `"enabled":true`, `"enabled":false`, 1))
		extra := func(entries ...string) []string { return append(append([]string(nil), custom...), entries...) }
		for name, tc := range map[string]struct {
			pairs        string
			entries, exp []string
		}{
			"enabled spot pair":      {listed, extra(`{"enabled":true,"channel":"ticker","pairs":"BTC-USD"}`), extra(`{"enabled":true,"channel":"ticker","pairs":"BTC-USD","asset":"spot"}`)},
			"available spot pair":    {listed, extra(`{"enabled":true,"channel":"ticker","pairs":"ETH-USD"}`), extra(`{"enabled":true,"channel":"ticker","pairs":"ETH-USD","asset":"spot"}`)},
			"enabled futures pair":   {listed, extra(`{"enabled":true,"channel":"ticker","pairs":"BIP-20DEC30-CDE"}`), extra(`{"enabled":true,"channel":"ticker","pairs":"BIP-20DEC30-CDE","asset":"futures"}`)},
			"available futures pair": {listed, extra(`{"enabled":true,"channel":"ticker","pairs":"BIT-30OCT26-CDE"}`), extra(`{"enabled":true,"channel":"ticker","pairs":"BIT-30OCT26-CDE","asset":"futures"}`)},
			"split by asset": {
				listed,
				extra(`{"enabled":true,"channel":"ticker","pairs":"DOGE-EUR,BIT-30OCT26-CDE,ETH-USD,BIP-20DEC30-CDE,BTC-USD"}`, spotTrades),
				extra(`{"enabled":true,"channel":"ticker","pairs":"ETH-USD,BTC-USD","asset":"spot"}`, `{"enabled":true,"channel":"ticker","pairs":"BIT-30OCT26-CDE,BIP-20DEC30-CDE","asset":"futures"}`,
					`{"enabled":false,"channel":"ticker","pairs":"DOGE-EUR"}`, spotTrades),
			},
			"first entry split": {
				listed,
				with(custom, 0, `{"enabled":true,"channel":"orderbook","pairs":"ETH-USD,BIT-30OCT26-CDE"}`),
				append([]string{`{"enabled":true,"channel":"orderbook","pairs":"ETH-USD","asset":"spot"}`, `{"enabled":true,"channel":"orderbook","pairs":"BIT-30OCT26-CDE","asset":"futures"}`}, custom[1:]...),
			},
			"pairs neither list holds":   {listed, extra(`{"enabled":true,"channel":"ticker","pairs":"DOGE-EUR,BTCUSDC,BIT-30OCT26CDE"}`), extra(`{"enabled":false,"channel":"ticker","pairs":"DOGE-EUR,BTCUSDC,BIT-30OCT26CDE"}`)},
			"pair enabled but unlisted":  {`{"spot":{"enabled":"BTC-USD,SOL-USD","available":"BTC-USD"}}`, extra(`{"enabled":true,"channel":"ticker","pairs":"SOL-USD"}`), extra(`{"enabled":false,"channel":"ticker","pairs":"SOL-USD"}`)},
			"enabled pairs alone":        {`{"spot":{"enabled":"ETH-USD"},"futures":{"enabled":"BIT-30OCT26-CDE","available":null}}`, extra(`{"enabled":true,"channel":"ticker","pairs":"ETH-USD,BIT-30OCT26-CDE"}`), extra(`{"enabled":false,"channel":"ticker","pairs":"ETH-USD,BIT-30OCT26-CDE"}`)},
			"configured delimiter":       {`{"spot":{"configFormat":{"delimiter":"::"},"available":"ETH::USD"}}`, extra(`{"enabled":true,"channel":"ticker","pairs":"ETH-USD"}`), extra(`{"enabled":true,"channel":"ticker","pairs":"ETH-USD","asset":"spot"}`)},
			"disabled asset":             {`{"spot":{"assetEnabled":false,"available":"BTC-USD,ETH-USD"}}`, extra(`{"enabled":true,"channel":"ticker","pairs":"ETH-USD"}`), extra(`{"enabled":true,"channel":"ticker","pairs":"ETH-USD","asset":"spot"}`)},
			"no pair lists":              {`null`, extra(`{"enabled":true,"channel":"ticker","pairs":"BTC-USD"}`), extra(`{"enabled":false,"channel":"ticker","pairs":"BTC-USD"}`)},
			"spellings read alike":       {listed, extra(`{"enabled":true,"channel":"ticker","pairs":"btc_usd,ETHUSD,eth.usd,bit/30oct26-cde"}`), extra(`{"enabled":true,"channel":"ticker","pairs":"btc_usd,ETHUSD,eth.usd","asset":"spot"}`, `{"enabled":true,"channel":"ticker","pairs":"bit/30oct26-cde","asset":"futures"}`)},
			"asset keys in any case":     {`{"Spot":{"available":"BTC-USD"},"FUTURES":{"available":"BIT-30OCT26-CDE"}}`, extra(`{"enabled":true,"channel":"ticker","pairs":"BIT-30OCT26-CDE,BTC-USD"}`), extra(`{"enabled":true,"channel":"ticker","pairs":"BTC-USD","asset":"spot"}`, `{"enabled":true,"channel":"ticker","pairs":"BIT-30OCT26-CDE","asset":"futures"}`)},
			"asset keys in upper case":   {`{"SPOT":{"available":"BTC-USD"},"Futures":{"available":"BIT-30OCT26-CDE"}}`, extra(`{"enabled":true,"channel":"ticker","pairs":"BIT-30OCT26-CDE,BTC-USD"}`), extra(`{"enabled":true,"channel":"ticker","pairs":"BTC-USD","asset":"spot"}`, `{"enabled":true,"channel":"ticker","pairs":"BIT-30OCT26-CDE","asset":"futures"}`)},
			"spot first where both list": {`{"spot":{"available":"BTC-USD"},"futures":{"available":"BTC-USD"}}`, extra(`{"enabled":true,"channel":"ticker","pairs":"BTC-USD"}`), extra(`{"enabled":true,"channel":"ticker","pairs":"BTC-USD","asset":"spot"}`)},
			"candles": {
				listed,
				extra(`{"enabled":true,"channel":"candles","interval":"1m","pairs":"ETH-USD,BIT-30OCT26-CDE,DOGE-EUR"}`),
				extra(`{"enabled":true,"channel":"candles","interval":"5m","pairs":"ETH-USD","asset":"spot"}`, `{"enabled":true,"channel":"candles","interval":"5m","pairs":"BIT-30OCT26-CDE","asset":"futures"}`,
					`{"enabled":false,"channel":"candles","interval":"1m","pairs":"DOGE-EUR"}`),
			},
			"every product channel": {
				listed,
				extra(`{"enabled":true,"channel":"allTrades","pairs":"ETH-USD"}`, `{"enabled":true,"channel":"orderbook","pairs":"ETH-USD"}`, `{"enabled":true,"channel":"status","pairs":"BIT-30OCT26-CDE"}`, `{"enabled":true,"channel":"ticker_batch","pairs":"ETH-USD"}`),
				extra(`{"enabled":true,"channel":"allTrades","pairs":"ETH-USD","asset":"spot"}`, `{"enabled":true,"channel":"orderbook","pairs":"ETH-USD","asset":"spot"}`, `{"enabled":true,"channel":"status","pairs":"BIT-30OCT26-CDE","asset":"futures"}`, `{"enabled":true,"channel":"ticker_batch","pairs":"ETH-USD","asset":"spot"}`),
			},
			"other fields kept": {
				listed,
				extra(`{"enabled":true,"channel":"orderbook","levels":10,"params":{"custom":"keep"},"authenticated":true,"note":"kept","pairs":"ETH-USD,DOGE-EUR,BIT-30OCT26-CDE"}`),
				extra(`{"enabled":true,"channel":"orderbook","levels":10,"params":{"custom":"keep"},"authenticated":true,"note":"kept","pairs":"ETH-USD","asset":"spot"}`,
					`{"enabled":true,"channel":"orderbook","levels":10,"params":{"custom":"keep"},"authenticated":true,"note":"kept","pairs":"BIT-30OCT26-CDE","asset":"futures"}`,
					`{"enabled":false,"channel":"orderbook","levels":10,"params":{"custom":"keep"},"authenticated":true,"note":"kept","pairs":"DOGE-EUR"}`),
			},
			"empty asset":               {listed, extra(`{"enabled":true,"channel":"ticker","asset":"","pairs":"ETH-USD"}`), extra(`{"enabled":true,"channel":"ticker","asset":"spot","pairs":"ETH-USD"}`)},
			"null asset":                {listed, extra(`{"enabled":true,"channel":"ticker","asset":null,"pairs":"ETH-USD"}`), extra(`{"enabled":true,"channel":"ticker","asset":"spot","pairs":"ETH-USD"}`)},
			"all assets":                {listed, extra(`{"enabled":true,"channel":"ticker","asset":"all","pairs":"ETH-USD,BIT-30OCT26-CDE"}`), extra(`{"enabled":true,"channel":"ticker","asset":"all","pairs":"ETH-USD,BIT-30OCT26-CDE"}`)},
			"capitalised pairs field":   {listed, extra(`{"enabled":true,"channel":"ticker","Pairs":"ETH-USD,BIT-30OCT26-CDE"}`), extra(`{"enabled":true,"channel":"ticker","Pairs":"ETH-USD,BIT-30OCT26-CDE","pairs":"ETH-USD","asset":"spot"}`, `{"enabled":true,"channel":"ticker","Pairs":"ETH-USD,BIT-30OCT26-CDE","pairs":"BIT-30OCT26-CDE","asset":"futures"}`)},
			"empty pairs":               {listed, extra(`{"enabled":true,"channel":"ticker","pairs":""}`), extra(`{"enabled":false,"channel":"ticker","pairs":""}`)},
			"null pairs":                {listed, extra(`{"enabled":true,"channel":"ticker","pairs":null}`), extra(`{"enabled":false,"channel":"ticker","pairs":null}`)},
			"disabled":                  {listed, extra(`{"enabled":false,"channel":"ticker","pairs":"ETH-USD"}`), extra(`{"enabled":false,"channel":"ticker","pairs":"ETH-USD"}`)},
			"enabled omitted":           {listed, extra(`{"channel":"ticker","pairs":"ETH-USD"}`), extra(`{"channel":"ticker","pairs":"ETH-USD"}`)},
			"enabled null":              {listed, extra(`{"enabled":null,"channel":"candles","pairs":"ETH-USD"}`), extra(`{"enabled":null,"channel":"candles","pairs":"ETH-USD"}`)},
			"account channel":           {listed, extra(`{"enabled":true,"channel":"myAccount","authenticated":true,"pairs":"ETH-USD"}`), extra(`{"enabled":true,"channel":"myAccount","authenticated":true,"pairs":"ETH-USD"}`)},
			"spot pairs with an asset":  {listed, extra(`{"enabled":true,"channel":"ticker","asset":"futures","pairs":"ETH-USD"}`), extra(`{"enabled":true,"channel":"ticker","asset":"futures","pairs":"ETH-USD"}`)},
			"defaults and one moved":    {listed, append(append([]string(nil), previousDefaults...), `{"enabled":true,"channel":"ticker","pairs":"ETH-USD"}`), append(append([]string(nil), previousDefaults...), `{"enabled":true,"channel":"ticker","pairs":"ETH-USD","asset":"spot"}`)},
			"defaults and one unlisted": {listed, append(append([]string(nil), previousDefaults...), `{"enabled":true,"channel":"ticker","pairs":"DOGE-EUR"}`), append(append([]string(nil), currentDefaults...), `{"enabled":false,"channel":"ticker","pairs":"DOGE-EUR"}`)},
			// Only a product channel without an asset but with pairs reads the pair lists
			"pair lists unread": {`[]`, previousDefaults, currentDefaults},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				version := new(migration.Version)
				got, err := version.UpgradeExchange(t.Context(), []byte(withPairs(tc.pairs, tc.entries)))
				require.NoError(t, err, "UpgradeExchange must not error")
				assert.JSONEq(t, withPairs(tc.pairs, tc.exp), string(got), "UpgradeExchange should move a product channel without an asset to the assets holding its pairs")
				again, err := version.UpgradeExchange(t.Context(), got)
				require.NoError(t, err, "repeated UpgradeExchange must not error")
				assert.Equal(t, got, again, "UpgradeExchange should be idempotent")
			})
		}
	})

	t.Run("moves all-asset entries the gateway refuses to spot and futures", func(t *testing.T) {
		t.Parallel()
		// The previous version streamed an entry on all assets on spot and futures, ignoring its interval and levels, as
		// Advanced Trade does, where the gateway refuses settings it does not take; its pairs go to the assets listing them
		listed := `{"spot":{"assetEnabled":true,"enabled":"BTC-USD","available":"BTC-USD,ETH-USD,ETH-USDC"},"futures":{"assetEnabled":true,"enabled":"BIP-20DEC30-CDE","available":"BIP-20DEC30-CDE,BIT-30OCT26-CDE"}}`
		withPairs := func(entries []string) string {
			return strings.Replace(subscriptions(entries...), `{"name":"Coinbase",`, `{"name":"Coinbase","currencyPairs":{"pairs":`+listed+`},`, 1)
		}
		custom := with(previousDefaults, 7, strings.Replace(tickerBatch, `"enabled":true`, `"enabled":false`, 1))
		extra := func(entries ...string) []string { return append(append([]string(nil), custom...), entries...) }
		scoped := func(entry string) []string {
			return []string{strings.Replace(entry, `"asset":"all"`, `"asset":"spot"`, 1), strings.Replace(entry, `"asset":"all"`, `"asset":"futures"`, 1)}
		}
		for name, tc := range map[string]struct{ entries, exp []string }{
			"ticker interval":               {extra(`{"enabled":true,"channel":"ticker","asset":"all","interval":"1m"}`), extra(scoped(`{"enabled":true,"channel":"ticker","asset":"all","interval":"1m"}`)...)},
			"trades interval":               {extra(`{"enabled":true,"channel":"allTrades","asset":"all","interval":"1m"}`), extra(scoped(`{"enabled":true,"channel":"allTrades","asset":"all","interval":"1m"}`)...)},
			"order book interval":           {extra(`{"enabled":true,"channel":"orderbook","asset":"all","interval":"1m"}`), extra(scoped(`{"enabled":true,"channel":"orderbook","asset":"all","interval":"1m"}`)...)},
			"sub-second interval":           {extra(`{"enabled":true,"channel":"ticker","asset":"all","interval":"500ms"}`), extra(scoped(`{"enabled":true,"channel":"ticker","asset":"all","interval":"500ms"}`)...)},
			"nanosecond interval":           {extra(`{"enabled":true,"channel":"ticker","asset":"all","interval":2000000000}`), extra(scoped(`{"enabled":true,"channel":"ticker","asset":"all","interval":2000000000}`)...)},
			"order book levels":             {extra(`{"enabled":true,"channel":"orderbook","asset":"all","levels":50}`), extra(scoped(`{"enabled":true,"channel":"orderbook","asset":"all","levels":50}`)...)},
			"negative levels":               {extra(`{"enabled":true,"channel":"orderbook","asset":"all","levels":-10}`), extra(scoped(`{"enabled":true,"channel":"orderbook","asset":"all","levels":-10}`)...)},
			"grouping the gateway refuses":  {extra(`{"enabled":true,"channel":"orderbook","asset":"all","levels":10,"params":{"group":"3"}}`), extra(scoped(`{"enabled":true,"channel":"orderbook","asset":"all","levels":10,"params":{"group":"3"}}`)...)},
			"grouping as a refused number":  {extra(`{"enabled":true,"channel":"orderbook","asset":"all","levels":20,"params":{"group":2.5}}`), extra(scoped(`{"enabled":true,"channel":"orderbook","asset":"all","levels":20,"params":{"group":2.5}}`)...)},
			"levels with an interval taken": {extra(`{"enabled":true,"channel":"orderbook","asset":"all","levels":50,"interval":"1s"}`), extra(scoped(`{"enabled":true,"channel":"orderbook","asset":"all","levels":50,"interval":"1s"}`)...)},
			"upper case wildcard": {
				extra(`{"enabled":true,"channel":"ticker","asset":"ALL","interval":"1m"}`),
				extra(`{"enabled":true,"channel":"ticker","asset":"spot","interval":"1m"}`, `{"enabled":true,"channel":"ticker","asset":"futures","interval":"1m"}`),
			},
			"pairs split by asset": {
				extra(`{"enabled":true,"channel":"ticker","asset":"all","interval":"1m","params":{"custom":"keep"},"pairs":"BIT-30OCT26-CDE,DOGE-EUR,ETH-USD,XRP-EUR,BTC-USD"}`),
				extra(`{"enabled":true,"channel":"ticker","asset":"spot","interval":"1m","params":{"custom":"keep"},"pairs":"ETH-USD,BTC-USD"}`,
					`{"enabled":true,"channel":"ticker","asset":"futures","interval":"1m","params":{"custom":"keep"},"pairs":"BIT-30OCT26-CDE"}`,
					`{"enabled":false,"channel":"ticker","asset":"all","interval":"1m","params":{"custom":"keep"},"pairs":"DOGE-EUR,XRP-EUR"}`),
			},
			"grouping refused with pairs": {
				extra(`{"enabled":true,"channel":"orderbook","asset":"all","levels":10,"params":{"group":"3"},"pairs":"BTC-USD,BIT-30OCT26-CDE"}`),
				extra(`{"enabled":true,"channel":"orderbook","asset":"spot","levels":10,"params":{"group":"3"},"pairs":"BTC-USD"}`,
					`{"enabled":true,"channel":"orderbook","asset":"futures","levels":10,"params":{"group":"3"},"pairs":"BIT-30OCT26-CDE"}`),
			},
			"two entries split apart": {
				extra(`{"enabled":true,"channel":"ticker","asset":"all","interval":"1m","pairs":"BTC-USD"}`, `{"enabled":true,"channel":"allTrades","asset":"all","interval":"1m","pairs":"BIT-30OCT26-CDE"}`),
				extra(`{"enabled":true,"channel":"ticker","asset":"spot","interval":"1m","pairs":"BTC-USD"}`, `{"enabled":true,"channel":"allTrades","asset":"futures","interval":"1m","pairs":"BIT-30OCT26-CDE"}`),
			},
			"candles with pairs": {
				extra(`{"enabled":true,"channel":"candles","asset":"all","pairs":"BTC-USD,BIT-30OCT26-CDE"}`),
				extra(`{"enabled":true,"channel":"candles","asset":"all","pairs":"BTC-USD,BIT-30OCT26-CDE","interval":"5m"}`),
			},
			"one asset's pairs":   {extra(`{"enabled":true,"channel":"orderbook","asset":"ALL","levels":50,"pairs":"BIP-20DEC30-CDE,bit_30oct26-cde"}`), extra(`{"enabled":true,"channel":"orderbook","asset":"futures","levels":50,"pairs":"BIP-20DEC30-CDE,bit_30oct26-cde"}`)},
			"a USDC alias's pair": {extra(`{"enabled":true,"channel":"ticker","asset":"all","interval":"1m","pairs":"ETH-USDC"}`), extra(`{"enabled":true,"channel":"ticker","asset":"spot","interval":"1m","pairs":"ETH-USDC"}`)},
			"unlisted pairs":      {extra(`{"enabled":true,"channel":"allTrades","asset":"all","interval":"1m","pairs":"DOGE-EUR"}`), extra(`{"enabled":false,"channel":"allTrades","asset":"all","interval":"1m","pairs":"DOGE-EUR"}`)},
			"empty pairs":         {extra(`{"enabled":true,"channel":"ticker","asset":"all","interval":"1m","pairs":""}`), extra(scoped(`{"enabled":true,"channel":"ticker","asset":"all","interval":"1m","pairs":""}`)...)},
			"pairs the gateway's settings take": {
				extra(`{"enabled":true,"channel":"ticker","asset":"all","pairs":"BIT-30OCT26-CDE,BTC-USD"}`),
				extra(`{"enabled":true,"channel":"ticker","asset":"all","pairs":"BIT-30OCT26-CDE,BTC-USD"}`),
			},
			"other fields kept": {extra(`{"enabled":true,"channel":"orderbook","asset":"all","levels":50,"params":{"custom":"keep"},"authenticated":true,"note":"kept"}`), extra(scoped(`{"enabled":true,"channel":"orderbook","asset":"all","levels":50,"params":{"custom":"keep"},"authenticated":true,"note":"kept"}`)...)},
			"trades fields kept": {
				extra(`{"enabled":true,"channel":"allTrades","asset":"all","interval":"2s","levels":25,"params":{"custom":"my-feed"},"authenticated":true,"note":"kept"}`),
				extra(scoped(`{"enabled":true,"channel":"allTrades","asset":"all","interval":"2s","levels":25,"params":{"custom":"my-feed"},"authenticated":true,"note":"kept"}`)...),
			},
			"ticker fields kept": {
				extra(`{"enabled":true,"channel":"ticker","asset":"all","interval":"1m","levels":25,"params":{"group":"3"},"authenticated":true,"note":"kept","pairs":"BIP-20DEC30-CDE,ETH-USD"}`),
				extra(`{"enabled":true,"channel":"ticker","asset":"spot","interval":"1m","levels":25,"params":{"group":"3"},"authenticated":true,"note":"kept","pairs":"ETH-USD"}`,
					`{"enabled":true,"channel":"ticker","asset":"futures","interval":"1m","levels":25,"params":{"group":"3"},"authenticated":true,"note":"kept","pairs":"BIP-20DEC30-CDE"}`),
			},
			"five minute interval":       {extra(`{"enabled":true,"channel":"ticker","asset":"all","interval":"5m"}`), extra(scoped(`{"enabled":true,"channel":"ticker","asset":"all","interval":"5m"}`)...)},
			"interval with levels taken": {extra(`{"enabled":true,"channel":"orderbook","asset":"all","interval":"2s","levels":10,"params":{"group":"5"}}`), extra(scoped(`{"enabled":true,"channel":"orderbook","asset":"all","interval":"2s","levels":10,"params":{"group":"5"}}`)...)},
			"grouping as decimal text":   {extra(`{"enabled":true,"channel":"orderbook","asset":"all","levels":10,"params":{"group":"5.0"}}`), extra(scoped(`{"enabled":true,"channel":"orderbook","asset":"all","levels":10,"params":{"group":"5.0"}}`)...)},
			"grouping false":             {extra(`{"enabled":true,"channel":"orderbook","asset":"all","levels":10,"params":{"group":false}}`), extra(scoped(`{"enabled":true,"channel":"orderbook","asset":"all","levels":10,"params":{"group":false}}`)...)},
			"first entry": {
				with(custom, 0, `{"enabled":true,"channel":"allTrades","asset":"all","interval":"1h"}`),
				append(scoped(`{"enabled":true,"channel":"allTrades","asset":"all","interval":"1h"}`), custom[1:]...),
			},
			"with candles": {
				extra(`{"enabled":true,"channel":"candles","asset":"all"}`, `{"enabled":true,"channel":"orderbook","asset":"all","levels":50}`),
				extra(append([]string{`{"enabled":true,"channel":"candles","asset":"all","interval":"5m"}`}, scoped(`{"enabled":true,"channel":"orderbook","asset":"all","levels":50}`)...)...),
			},
			"defaults and one refused": {
				append(append([]string(nil), previousDefaults...), `{"enabled":true,"channel":"ticker","asset":"all","interval":"1m"}`),
				append(append([]string(nil), previousDefaults...), scoped(`{"enabled":true,"channel":"ticker","asset":"all","interval":"1m"}`)...),
			},
			// The disabled entry is set aside, as any disabled entry is, so the rest is the previous defaults
			"defaults and one unlisted": {
				append(append([]string(nil), previousDefaults...), `{"enabled":true,"channel":"orderbook","asset":"all","levels":50,"pairs":"DOGE-EUR"}`),
				append(append([]string(nil), currentDefaults...), `{"enabled":false,"channel":"orderbook","asset":"all","levels":50,"pairs":"DOGE-EUR"}`),
			},
			// Each of these generates on the gateway's assets too
			"intervals the gateway takes": {
				extra(`{"enabled":true,"channel":"ticker","asset":"all","interval":"100ms"}`, `{"enabled":true,"channel":"allTrades","asset":"all","interval":"1s"}`, `{"enabled":true,"channel":"orderbook","asset":"all","interval":"raw"}`,
					`{"enabled":true,"channel":"ticker","asset":"all","interval":-1}`, `{"enabled":true,"channel":"allTrades","asset":"all","interval":100000000}`, `{"enabled":true,"channel":"orderbook","asset":"all","interval":"0s"}`),
				extra(`{"enabled":true,"channel":"ticker","asset":"all","interval":"100ms"}`, `{"enabled":true,"channel":"allTrades","asset":"all","interval":"1s"}`, `{"enabled":true,"channel":"orderbook","asset":"all","interval":"raw"}`,
					`{"enabled":true,"channel":"ticker","asset":"all","interval":-1}`, `{"enabled":true,"channel":"allTrades","asset":"all","interval":100000000}`, `{"enabled":true,"channel":"orderbook","asset":"all","interval":"0s"}`),
			},
			"levels the gateway takes": {
				extra(`{"enabled":true,"channel":"orderbook","asset":"all","levels":1}`, `{"enabled":true,"channel":"orderbook","asset":"all","levels":10}`, `{"enabled":true,"channel":"orderbook","asset":"all","levels":20}`,
					`{"enabled":true,"channel":"orderbook","asset":"all","levels":0}`, `{"enabled":true,"channel":"orderbook","asset":"all","levels":null}`),
				extra(`{"enabled":true,"channel":"orderbook","asset":"all","levels":1}`, `{"enabled":true,"channel":"orderbook","asset":"all","levels":10}`, `{"enabled":true,"channel":"orderbook","asset":"all","levels":20}`,
					`{"enabled":true,"channel":"orderbook","asset":"all","levels":0}`, `{"enabled":true,"channel":"orderbook","asset":"all","levels":null}`),
			},
			"groupings the gateway takes": {
				extra(`{"enabled":true,"channel":"orderbook","asset":"all","levels":10,"params":{"group":"25"}}`, `{"enabled":true,"channel":"orderbook","asset":"all","levels":1,"params":{"group":100}}`,
					`{"enabled":true,"channel":"orderbook","asset":"all","levels":20,"params":{"group":"none"}}`, `{"enabled":true,"channel":"orderbook","asset":"all","params":{"group":"3"}}`,
					`{"enabled":true,"channel":"orderbook","asset":"all","levels":10,"params":{"group":1e1}}`, `{"enabled":true,"channel":"orderbook","asset":"all","levels":10,"params":{"group":null}}`),
				extra(`{"enabled":true,"channel":"orderbook","asset":"all","levels":10,"params":{"group":"25"}}`, `{"enabled":true,"channel":"orderbook","asset":"all","levels":1,"params":{"group":100}}`,
					`{"enabled":true,"channel":"orderbook","asset":"all","levels":20,"params":{"group":"none"}}`, `{"enabled":true,"channel":"orderbook","asset":"all","params":{"group":"3"}}`,
					`{"enabled":true,"channel":"orderbook","asset":"all","levels":10,"params":{"group":1e1}}`, `{"enabled":true,"channel":"orderbook","asset":"all","levels":10,"params":{"group":null}}`),
			},
			// The gateway reads levels only for its order book, and does not stream the status and ticker batch channels
			"settings the gateway ignores": {
				extra(`{"enabled":true,"channel":"ticker","asset":"all","levels":50}`, `{"enabled":true,"channel":"allTrades","asset":"all","levels":50}`,
					`{"enabled":true,"channel":"status","asset":"all","interval":"1m","levels":50}`, `{"enabled":true,"channel":"ticker_batch","asset":"all","interval":"1m"}`),
				extra(`{"enabled":true,"channel":"ticker","asset":"all","levels":50}`, `{"enabled":true,"channel":"allTrades","asset":"all","levels":50}`,
					`{"enabled":true,"channel":"status","asset":"all","interval":"1m","levels":50}`, `{"enabled":true,"channel":"ticker_batch","asset":"all","interval":"1m"}`),
			},
			"on spot and futures": {
				extra(`{"enabled":true,"channel":"ticker","asset":"spot","interval":"1m"}`, `{"enabled":true,"channel":"orderbook","asset":"futures","levels":50}`),
				extra(`{"enabled":true,"channel":"ticker","asset":"spot","interval":"1m"}`, `{"enabled":true,"channel":"orderbook","asset":"futures","levels":50}`),
			},
			"disabled":        {extra(`{"enabled":false,"channel":"ticker","asset":"all","interval":"1m"}`), extra(`{"enabled":false,"channel":"ticker","asset":"all","interval":"1m"}`)},
			"enabled omitted": {extra(`{"channel":"orderbook","asset":"all","levels":50}`), extra(`{"channel":"orderbook","asset":"all","levels":50}`)},
			"enabled null":    {extra(`{"enabled":null,"channel":"orderbook","asset":"all","levels":50}`), extra(`{"enabled":null,"channel":"orderbook","asset":"all","levels":50}`)},
			// The config loader refuses these, as the previous version's did
			"interval the loader refuses": {extra(`{"enabled":true,"channel":"ticker","asset":"all","interval":"1y"}`), extra(`{"enabled":true,"channel":"ticker","asset":"all","interval":"1y"}`)},
			"levels the loader refuses":   {extra(`{"enabled":true,"channel":"orderbook","asset":"all","levels":"50"}`), extra(`{"enabled":true,"channel":"orderbook","asset":"all","levels":"50"}`)},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				version := new(migration.Version)
				got, err := version.UpgradeExchange(t.Context(), []byte(withPairs(tc.entries)))
				require.NoError(t, err, "UpgradeExchange must not error")
				assert.JSONEq(t, withPairs(tc.exp), string(got), "UpgradeExchange should move an all-asset entry the gateway refuses to spot and futures")
				again, err := version.UpgradeExchange(t.Context(), got)
				require.NoError(t, err, "repeated UpgradeExchange must not error")
				assert.Equal(t, got, again, "UpgradeExchange should be idempotent")
			})
		}
	})

	t.Run("reports pair lists it cannot decode", func(t *testing.T) {
		t.Parallel()
		input := []byte(`{"name":"Coinbase","currencyPairs":{"pairs":{"spot":{"available":["BTC-USD"]}}},"features":{"subscriptions":[{"enabled":true,"channel":"ticker","pairs":"BTC-USD"}]}}`)
		got, err := new(migration.Version).UpgradeExchange(t.Context(), input)
		var typeErr *json.UnmarshalTypeError
		require.ErrorAs(t, err, &typeErr, "UpgradeExchange must wrap the decoding error")
		assert.ErrorContains(t, err, "error decoding Coinbase pairs", "UpgradeExchange should report pair lists it cannot decode")
		assert.Equal(t, input, got, "failed UpgradeExchange should preserve the input")
	})
}

func TestDowngradeExchange(t *testing.T) {
	t.Parallel()
	t.Run("replaces the current defaults", func(t *testing.T) {
		t.Parallel()
		for name, entries := range map[string][]string{
			"current defaults":     currentDefaults,
			"reordered":            {accountEntry, statusEntry, orderbookEntry, tradesEntry, candlesEntry, tickerEntry},
			"upper case assets":    replaced(currentDefaults, `"all"`, `"ALL"`),
			"duration interval":    with(currentDefaults, 1, strings.Replace(candlesEntry, `"5m"`, `"5m0s"`, 1)),
			"nanosecond interval":  with(currentDefaults, 1, strings.Replace(candlesEntry, `"5m"`, `300000000000`, 1)),
			"unit interval":        with(currentDefaults, 1, strings.Replace(candlesEntry, `"5m"`, `"5min"`, 1)),
			"seconds interval":     with(currentDefaults, 1, strings.Replace(candlesEntry, `"5m"`, `"300s"`, 1)),
			"explicit unauthentic": with(currentDefaults, 0, field(tickerEntry, `"authenticated":false`)),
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

	t.Run("disables subscriptions the previous version cannot generate", func(t *testing.T) {
		t.Parallel()
		for name, tc := range map[string]struct{ entries, exp []string }{
			"balance summary": {
				entries: append(append([]string(nil), previousDefaults...), balanceSummary),
				exp:     append(append([]string(nil), previousDefaults...), strings.Replace(balanceSummary, `"enabled":true`, `"enabled":false`, 1)),
			},
			"wildcard orders": {
				entries: append(append([]string(nil), previousDefaults...), `{"enabled":true,"channel":"myOrders","asset":"all","authenticated":true}`),
				exp:     append(append([]string(nil), previousDefaults...), `{"enabled":false,"channel":"myOrders","asset":"all","authenticated":true}`),
			},
			"futures gateway channel": {
				entries: append(append([]string(nil), previousDefaults...), `{"enabled":true,"channel":"book","asset":"Futures"}`),
				exp:     append(append([]string(nil), previousDefaults...), `{"enabled":false,"channel":"book","asset":"Futures"}`),
			},
			"perpetual channel kept": {
				entries: append(append([]string(nil), previousDefaults...), derivativesBook),
				exp:     append(append([]string(nil), previousDefaults...), derivativesBook),
			},
			"coin margined channel kept": {
				entries: append(append([]string(nil), previousDefaults...), `{"enabled":true,"channel":"myTrades","asset":"COINMARGINEDFUTURES","authenticated":true}`),
				exp:     append(append([]string(nil), previousDefaults...), `{"enabled":true,"channel":"myTrades","asset":"COINMARGINEDFUTURES","authenticated":true}`),
			},
			"disabled kept": {
				entries: append(append([]string(nil), previousDefaults...), strings.Replace(balanceSummary, `"enabled":true`, `"enabled":false`, 1)),
				exp:     append(append([]string(nil), previousDefaults...), strings.Replace(balanceSummary, `"enabled":true`, `"enabled":false`, 1)),
			},
			// The previous version requests a moved entry's pairs on its asset, when the asset is enabled with enabled pairs
			"moved pairs kept": {
				entries: append(append([]string(nil), previousDefaults...), `{"enabled":true,"channel":"ticker","pairs":"ETH-USD","asset":"spot"}`,
					`{"enabled":true,"channel":"candles","interval":"5m","pairs":"BIT-30OCT26-CDE","asset":"futures"}`, `{"enabled":false,"channel":"ticker","pairs":"DOGE-EUR"}`),
				exp: append(append([]string(nil), previousDefaults...), `{"enabled":true,"channel":"ticker","pairs":"ETH-USD","asset":"spot"}`,
					`{"enabled":true,"channel":"candles","interval":"5m","pairs":"BIT-30OCT26-CDE","asset":"futures"}`, `{"enabled":false,"channel":"ticker","pairs":"DOGE-EUR"}`),
			},
			// The previous version streams entries moved from all assets on spot and futures, as it streamed the entry
			"entries moved from all assets kept": {
				entries: append(append([]string(nil), previousDefaults...), `{"enabled":true,"channel":"orderbook","asset":"spot","levels":50}`,
					`{"enabled":true,"channel":"orderbook","asset":"futures","levels":50}`, `{"enabled":true,"channel":"candles","asset":"all","interval":"5m"}`),
				exp: append(append([]string(nil), previousDefaults...), `{"enabled":true,"channel":"orderbook","asset":"spot","levels":50}`,
					`{"enabled":true,"channel":"orderbook","asset":"futures","levels":50}`, `{"enabled":true,"channel":"candles","asset":"all","interval":"5m"}`),
			},
			"customised current defaults": {
				entries: append(append([]string(nil), currentDefaults...), balanceSummary),
				exp:     append(append([]string(nil), currentDefaults...), strings.Replace(balanceSummary, `"enabled":true`, `"enabled":false`, 1)),
			},
			// The previous version replaces every subscription with its defaults for a legacy channel, enabled or not
			"legacy channels removed": {
				entries: []string{
					`{"enabled":false,"channel":"matches","asset":"spot"}`,
					`{"enabled":true,"channel":"ticker","asset":"spot"}`,
					`{"enabled":true,"channel":"level2_batch","asset":"spot"}`,
					`{"enabled":false,"channel":"matches"}`,
					`{"enabled":true,"channel":"candles","asset":"spot"}`,
				},
				exp: []string{
					`{"enabled":true,"channel":"ticker","asset":"spot"}`,
					`{"enabled":true,"channel":"candles","asset":"spot"}`,
				},
			},
			"legacy channel names matched exactly": {
				entries: []string{`{"enabled":false,"channel":"Matches","asset":"spot"}`, `{"enabled":true,"channel":"ticker","asset":"spot"}`},
				exp:     []string{`{"enabled":false,"channel":"Matches","asset":"spot"}`, `{"enabled":true,"channel":"ticker","asset":"spot"}`},
			},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				got, err := new(migration.Version).DowngradeExchange(t.Context(), []byte(subscriptions(tc.entries...)))
				require.NoError(t, err, "DowngradeExchange must not error")
				assert.JSONEq(t, subscriptions(tc.exp...), string(got), "DowngradeExchange should disable the subscriptions the previous version cannot generate")
			})
		}
	})
}

func TestMigrationPreservesCustomSubscriptions(t *testing.T) {
	t.Parallel()
	for name, entries := range map[string][]string{
		"empty":                    {},
		"missing entry":            previousDefaults[:7],
		"extra entry":              append(append([]string(nil), previousDefaults...), `{"enabled":true,"channel":"candles","asset":"futures"}`),
		"repeated entry":           with(previousDefaults, 3, spotTicker),
		"exchange specific name":   with(previousDefaults, 5, strings.Replace(spotOrderbook, `"orderbook"`, `"level2"`, 1)),
		"capitalised channel":      with(previousDefaults, 2, strings.Replace(spotTicker, `"ticker"`, `"Ticker"`, 1)),
		"disabled":                 with(previousDefaults, 2, strings.Replace(spotTicker, `"enabled":true`, `"enabled":false`, 1)),
		"enabled omitted":          with(previousDefaults, 4, strings.Replace(spotTrades, `"enabled":true,`, ``, 1)),
		"enabled null":             with(previousDefaults, 3, strings.Replace(spotCandles, `"enabled":true`, `"enabled":null`, 1)),
		"custom interval":          with(previousDefaults, 3, field(spotCandles, `"interval":"5m"`)),
		"null interval":            with(previousDefaults, 3, field(spotCandles, `"interval":null`)),
		"heartbeat asset":          with(previousDefaults, 0, field(heartbeatEntry, `"asset":"spot"`)),
		"wildcard ticker":          with(previousDefaults, 2, strings.Replace(spotTicker, `"spot"`, `"all"`, 1)),
		"spot status":              with(previousDefaults, 1, strings.Replace(statusEntry, `"all"`, `"spot"`, 1)),
		"unauthenticated account":  with(previousDefaults, 6, strings.Replace(accountEntry, `,"authenticated":true`, ``, 1)),
		"authenticated ticker":     with(previousDefaults, 2, field(spotTicker, `"authenticated":true`)),
		"pairs":                    with(previousDefaults, 2, field(spotTicker, `"pairs":"BTC-USD"`)),
		"levels":                   with(previousDefaults, 5, field(spotOrderbook, `"levels":25`)),
		"fractional levels":        with(previousDefaults, 5, field(spotOrderbook, `"levels":1.5`)),
		"parameter":                with(previousDefaults, 2, field(spotTicker, `"params":{"product_ids":"BTC-USD"}`)),
		"unknown field":            with(previousDefaults, 4, field(spotTrades, `"custom":"retained"`)),
		"capitalised field":        with(previousDefaults, 4, strings.Replace(spotTrades, `"enabled"`, `"Enabled"`, 1)),
		"current defaults":         currentDefaults,
		"previous and one more":    append(append([]string(nil), previousDefaults...), balanceSummary),
		"example account renamed":  with(previousExample, 6, `{"enabled":true,"channel":"myAccount","asset":"all","authenticated":true}`),
		"example ticker batch on":  with(previousExample, 7, `{"enabled":true,"channel":"ticker_batch","asset":"spot"}`),
		"example status omitted":   with(previousExample, 1, `{"channel":"status","authenticated":true}`),
		"legacy name as parameter": with(previousDefaults, 2, field(spotTicker, `"params":{"channel":"matches"}`)),
	} {
		t.Run("upgrade/"+name, func(t *testing.T) {
			t.Parallel()
			input := subscriptions(entries...)
			got, err := new(migration.Version).UpgradeExchange(t.Context(), []byte(input))
			require.NoError(t, err, "UpgradeExchange must accept customised subscriptions")
			assert.Equal(t, input, string(got), "UpgradeExchange should preserve customised subscriptions byte-for-byte")
		})
	}
	for name, entries := range map[string][]string{
		"missing account":      currentDefaults[:5],
		"disabled candles":     with(currentDefaults, 1, strings.Replace(candlesEntry, `"enabled":true`, `"enabled":false`, 1)),
		"one minute candles":   with(currentDefaults, 1, strings.Replace(candlesEntry, `"5m"`, `"1m"`, 1)),
		"candles without time": with(currentDefaults, 1, strings.Replace(candlesEntry, `,"interval":"5m"`, ``, 1)),
		"spot ticker":          with(currentDefaults, 0, strings.Replace(tickerEntry, `"all"`, `"spot"`, 1)),
		"ticker pairs":         with(currentDefaults, 0, field(tickerEntry, `"pairs":"BTC-USD"`)),
		"previous defaults":    previousDefaults,
	} {
		t.Run("downgrade/"+name, func(t *testing.T) {
			t.Parallel()
			input := subscriptions(entries...)
			got, err := new(migration.Version).DowngradeExchange(t.Context(), []byte(input))
			require.NoError(t, err, "DowngradeExchange must accept customised subscriptions")
			assert.Equal(t, input, string(got), "DowngradeExchange should preserve customised subscriptions byte-for-byte")
		})
	}
}

func TestMigrationKeepsDisabledEntries(t *testing.T) {
	t.Parallel()
	disabledSummary := strings.Replace(balanceSummary, `"enabled":true`, `"enabled":false`, 1)
	omittedLevel2 := `{"channel":"level2","asset":"spot"}`
	nullBook := `{"enabled":null,"channel":"book","asset":"usdcmarginedfutures"}`
	for name, tc := range map[string]struct {
		migrate func(*migration.Version, context.Context, []byte) ([]byte, error)
		entries []string
		exp     []string
	}{
		"upgrade explicitly disabled":   {(*migration.Version).UpgradeExchange, append(append([]string(nil), previousDefaults...), disabledSummary), append(append([]string(nil), currentDefaults...), disabledSummary)},
		"upgrade enabled omitted":       {(*migration.Version).UpgradeExchange, append([]string{omittedLevel2}, previousDefaults...), append(append([]string(nil), currentDefaults...), omittedLevel2)},
		"upgrade enabled null":          {(*migration.Version).UpgradeExchange, append(append([]string(nil), previousDefaults...), nullBook), append(append([]string(nil), currentDefaults...), nullBook)},
		"upgrade with custom field":     {(*migration.Version).UpgradeExchange, append(append([]string(nil), previousDefaults...), field(disabledSummary, `"pairs":"BTC-USD"`)), append(append([]string(nil), currentDefaults...), field(disabledSummary, `"pairs":"BTC-USD"`))},
		"downgrade explicitly disabled": {(*migration.Version).DowngradeExchange, append(append([]string(nil), currentDefaults...), disabledSummary), append(append([]string(nil), previousDefaults...), disabledSummary)},
		// A disabled default is the user's choice, which keeps the list
		"upgrade disabled default": {(*migration.Version).UpgradeExchange, with(previousDefaults, 7, strings.Replace(tickerBatch, `"enabled":true`, `"enabled":false`, 1)), with(previousDefaults, 7, strings.Replace(tickerBatch, `"enabled":true`, `"enabled":false`, 1))},
		"upgrade enabled extra":    {(*migration.Version).UpgradeExchange, append(append([]string(nil), previousDefaults...), balanceSummary), append(append([]string(nil), previousDefaults...), balanceSummary)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			version := new(migration.Version)
			got, err := tc.migrate(version, t.Context(), []byte(subscriptions(tc.entries...)))
			require.NoError(t, err, "migration must not error")
			assert.JSONEq(t, subscriptions(tc.exp...), string(got), "migration should keep disabled entries the defaults do not name")
			again, err := tc.migrate(version, t.Context(), got)
			require.NoError(t, err, "repeated migration must not error")
			assert.JSONEq(t, string(got), string(again), "migration should be idempotent")
		})
	}
}

func TestMigrationWithoutSubscriptions(t *testing.T) {
	t.Parallel()
	for inputName, input := range map[string]string{
		"no features":        `{"name":"Coinbase"}`,
		"no subscriptions":   `{"name":"Coinbase","features":{}}`,
		"null subscriptions": `{"name":"Coinbase","features":{"subscriptions":null}}`,
	} {
		t.Run(inputName, func(t *testing.T) {
			t.Parallel()
			for name, migrate := range map[string]func(context.Context, []byte) ([]byte, error){
				"UpgradeExchange":   new(migration.Version).UpgradeExchange,
				"DowngradeExchange": new(migration.Version).DowngradeExchange,
			} {
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					got, err := migrate(t.Context(), []byte(input))
					require.NoErrorf(t, err, "%s must not error for %s", name, input)
					assert.Equalf(t, input, string(got), "%s should leave %s unchanged", name, input)
				})
			}
		})
	}
}

func TestMigrationRejectsMalformedConfigs(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ input, errContains string }{
		"subscriptions object":  {input: `{"features":{"subscriptions":{}}}`, errContains: "error decoding Coinbase subscriptions"},
		"subscription string":   {input: `{"features":{"subscriptions":["ticker","allTrades"]}}`, errContains: "error decoding Coinbase subscriptions"},
		"params string":         {input: subscriptions(with(previousDefaults, 2, field(spotTicker, `"params":"BTC-USD"`))...), errContains: "error decoding Coinbase subscriptions"},
		"pairs array":           {input: subscriptions(with(previousDefaults, 2, field(spotTicker, `"pairs":["BTC-USD"]`))...), errContains: "error decoding Coinbase subscriptions"},
		"enabled string":        {input: `{"features":{"subscriptions":[{"enabled":"true","channel":"ticker"}]}}`, errContains: "error decoding Coinbase subscriptions"},
		"subscriptions missing": {input: `{"features":{"subscriptions":}}`, errContains: "error getting Coinbase subscriptions"},
	} {
		for direction, migrate := range map[string]func(context.Context, []byte) ([]byte, error){
			"upgrade":   new(migration.Version).UpgradeExchange,
			"downgrade": new(migration.Version).DowngradeExchange,
		} {
			t.Run(direction+"/"+name, func(t *testing.T) {
				t.Parallel()
				got, err := migrate(t.Context(), []byte(tc.input))
				require.ErrorContains(t, err, tc.errContains, "migration must report the failing operation")
				if tc.errContains == "error decoding Coinbase subscriptions" {
					var typeErr *json.UnmarshalTypeError
					assert.ErrorAs(t, err, &typeErr, "migration should wrap the decoding error")
				}
				assert.Equal(t, tc.input, string(got), "failed migration should preserve the input")
			})
		}
	}
}

func TestRegisteredMigration(t *testing.T) {
	t.Parallel()
	previous := strings.Join(previousDefaults, ",")
	current := strings.Join(currentDefaults, ",")
	// Other exchanges with the same subscriptions are not migrated
	input := `{"exchanges":[{"name":"Coinbase","features":{"subscriptions":[` + previous + `]}},{"name":"Kraken","features":{"subscriptions":[` + previous + `]}}]}`
	configversion.Migrate(t, new(migration.Version), input, `{"exchanges":[{"name":"Coinbase","features":{"subscriptions":[`+current+`]}},{"name":"Kraken","features":{"subscriptions":[`+previous+`]}}]}`, input)

	t.Run("moved pairs", func(t *testing.T) {
		t.Parallel()
		pairs := `"currencyPairs":{"pairs":{"spot":{"enabled":"BTC-USD","available":"BTC-USD,ETH-USD"},"futures":{"enabled":"BIP-20DEC30-CDE","available":"BIP-20DEC30-CDE,BIT-30OCT26-CDE"}}}`
		input := `{"exchanges":[{"name":"Coinbase",` + pairs + `,"features":{"subscriptions":[` + previous + `,{"enabled":true,"channel":"candles","pairs":"ETH-USD,BIT-30OCT26-CDE,DOGE-EUR"}]}}]}`
		moved := `{"enabled":true,"channel":"candles","pairs":"ETH-USD","asset":"spot"},{"enabled":true,"channel":"candles","pairs":"BIT-30OCT26-CDE","asset":"futures"},{"enabled":false,"channel":"candles","pairs":"DOGE-EUR"}`
		upgraded := `{"exchanges":[{"name":"Coinbase",` + pairs + `,"features":{"subscriptions":[` + previous + `,` + moved + `]}}]}`
		// The downgrade keeps the moved pairs for the previous version to request on their assets
		configversion.Migrate(t, new(migration.Version), input, upgraded, upgraded)
	})

	t.Run("all-asset entries the gateway refuses", func(t *testing.T) {
		t.Parallel()
		input := `{"exchanges":[{"name":"Coinbase","features":{"subscriptions":[` + previous +
			`,{"enabled":true,"channel":"orderbook","asset":"all","levels":50},{"enabled":true,"channel":"candles","asset":"all"}]}}]}`
		changed := `{"enabled":true,"channel":"orderbook","asset":"spot","levels":50},{"enabled":true,"channel":"orderbook","asset":"futures","levels":50},` +
			`{"enabled":true,"channel":"candles","asset":"all","interval":"5m"}`
		upgraded := `{"exchanges":[{"name":"Coinbase","features":{"subscriptions":[` + previous + `,` + changed + `]}}]}`
		// The previous version subscribes both channels, so the downgrade keeps the changed entries
		configversion.Migrate(t, new(migration.Version), input, upgraded, upgraded)
	})

	t.Run("an exchange name in another case", func(t *testing.T) {
		t.Parallel()
		// The manager matches exchanges by name whatever its case, as the config loader does
		input := `{"exchanges":[{"name":"coinbase","features":{"subscriptions":[` + previous + `]}}]}`
		configversion.Migrate(t, new(migration.Version), input, `{"exchanges":[{"name":"coinbase","features":{"subscriptions":[`+current+`]}}]}`, input)
	})

	t.Run("downgrading the test config replaces only Coinbase's default subscriptions", func(t *testing.T) {
		t.Parallel()
		// SavedConfig builds the previous version's configs through this downgrade, so anything else it changed could
		// hide an upgrade error from the tests loading them
		n := configversion.Number(t, new(migration.Version))
		saved := configversion.SavedConfig(t, n)
		var coinbase []string
		var i int
		_, err := jsonparser.ArrayEach(saved, func(exch []byte, _ jsonparser.ValueType, _ int, _ error) {
			// The manager migrates every entry it matches this way
			if name, _ := jsonparser.GetString(exch, "name"); strings.EqualFold(name, "Coinbase") {
				coinbase = append(coinbase, "["+strconv.Itoa(i)+"]")
			}
			i++
		}, "exchanges")
		require.NoError(t, err, "ArrayEach must read the saved exchanges")
		require.NotEmpty(t, coinbase, "the saved config must hold Coinbase")
		for _, index := range coinbase {
			saved, err = jsonparser.Set(saved, []byte("["+current+"]"), "exchanges", index, "features", "subscriptions")
			require.NoError(t, err, "jsonparser.Set must not error for Coinbase's subscriptions")
		}
		// Downgrading a copy of the snapshot, rather than reading the test config again, runs later versions' downgrades
		// once, so this downgrade alone separates the two documents, and keeps the snapshot intact should a downgrade edit
		// its input in place
		downgraded, err := versions.Manager.Deploy(t.Context(), bytes.Clone(saved), n-1)
		require.NoErrorf(t, err, "Deploy must downgrade the test config to version %d", n-1)
		for _, index := range coinbase {
			var got []byte
			got, _, _, err = jsonparser.Get(downgraded, "exchanges", index, "features", "subscriptions")
			require.NoError(t, err, "Get must find Coinbase's downgraded subscriptions")
			assert.JSONEq(t, "["+previous+"]", string(got), "the downgrade should restore the previous defaults")
			saved = jsonparser.Delete(saved, "exchanges", index, "features", "subscriptions")
			downgraded = jsonparser.Delete(downgraded, "exchanges", index, "features", "subscriptions")
		}
		assert.Equal(t, jsonValue(t, jsonparser.Delete(saved, "version"), jsonparser.Object),
			jsonValue(t, jsonparser.Delete(downgraded, "version"), jsonparser.Object),
			"the downgrade should change nothing but the version and Coinbase's subscriptions")
	})
}

// jsonValue returns a JSON value with each object's members by name and each scalar by its type and text, so that
// documents compare by value whatever their layout, and numbers by every digit, which decoding to a float64 would round
func jsonValue(t *testing.T, value []byte, valueType jsonparser.ValueType) any {
	t.Helper()
	switch valueType {
	case jsonparser.Object:
		members := make(map[string]any)
		err := jsonparser.ObjectEach(value, func(name, member []byte, memberType jsonparser.ValueType, _ int) error {
			members[string(name)] = jsonValue(t, member, memberType)
			return nil
		})
		require.NoError(t, err, "ObjectEach must read the object")
		return members
	case jsonparser.Array:
		elements := []any{}
		_, err := jsonparser.ArrayEach(value, func(element []byte, elementType jsonparser.ValueType, _ int, _ error) {
			elements = append(elements, jsonValue(t, element, elementType))
		})
		require.NoError(t, err, "ArrayEach must read the array")
		return elements
	case jsonparser.String:
		s, err := jsonparser.ParseString(value)
		require.NoError(t, err, "ParseString must read the string")
		return valueType.String() + " " + s
	default:
		return valueType.String() + " " + string(value)
	}
}

func TestMigrationRoundTripsDisabledEntries(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		from        []string
		there, back func(*migration.Version, context.Context, []byte) ([]byte, error)
	}{
		// A disabled entry naming a channel the other version's defaults stream is set aside on the way back too
		"upgrade then downgrade": {append(append([]string(nil), previousDefaults...), `{"enabled":false,"channel":"ticker","asset":"all"}`), (*migration.Version).UpgradeExchange, (*migration.Version).DowngradeExchange},
		"downgrade then upgrade": {append(append([]string(nil), currentDefaults...), `{"enabled":false,"channel":"ticker","asset":"spot"}`), (*migration.Version).DowngradeExchange, (*migration.Version).UpgradeExchange},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			version := new(migration.Version)
			there, err := tc.there(version, t.Context(), []byte(subscriptions(tc.from...)))
			require.NoError(t, err, "migration must not error")
			back, err := tc.back(version, t.Context(), there)
			require.NoError(t, err, "the reverse migration must not error")
			assert.JSONEq(t, subscriptions(tc.from...), string(back), "a round trip should restore the defaults and keep the disabled entry")
		})
	}
}
