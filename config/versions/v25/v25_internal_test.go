package v25

import (
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/buger/jsonparser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
)

func TestKeepGeneratable(t *testing.T) {
	t.Parallel()
	exchange := []byte(`{"features":{"subscriptions":[{"enabled":true,"channel":"ticker"},{"enabled":true,"channel":"candles","asset":"spot","interval":"1m"},{"enabled":true,"channel":"allTrades","asset":"spot"}]}}`)
	t.Run("updates the changed entries", func(t *testing.T) {
		t.Parallel()
		entries, err := subscriptions(exchange)
		require.NoError(t, err, "subscriptions must not error")
		input, err := decodeEntries(entries)
		require.NoError(t, err, "decodeEntries must not error")
		got, kept, saved, err := keepGeneratable(exchange, entries, input)
		require.NoError(t, err, "keepGeneratable must not error")
		exp := `{"features":{"subscriptions":[{"enabled":false,"channel":"ticker"},{"enabled":true,"channel":"candles","asset":"spot","interval":"5m"},{"enabled":true,"channel":"allTrades","asset":"spot"}]}}`
		assert.JSONEq(t, exp, string(got), "keepGeneratable should disable the ticker without an asset and give the candles five minutes")
		updated, err := subscriptions(got)
		require.NoError(t, err, "subscriptions must not error for the updated configuration")
		assert.Equal(t, updated, kept, "keepGeneratable should return the updated entries")
		decoded, err := decodeEntries(updated)
		require.NoError(t, err, "decodeEntries must not error for the updated entries")
		assert.Equal(t, decoded, saved, "keepGeneratable should return the subscriptions as updated")
	})

	t.Run("splits a product channel with pairs by asset", func(t *testing.T) {
		t.Parallel()
		split := []byte(`{"currencyPairs":{"pairs":{"spot":{"enabled":"BTC-USD","available":"BTC-USD,ETH-USD"},"futures":{"enabled":"BIP-20DEC30-CDE","available":"BIP-20DEC30-CDE,BIT-30OCT26-CDE"}}},` +
			`"features":{"subscriptions":[{"enabled":true,"channel":"allTrades","asset":"spot"},{"enabled":true,"channel":"candles","interval":"1m","pairs":"DOGE-EUR,BIT-30OCT26-CDE,ETH-USD"},{"enabled":true,"channel":"ticker","asset":"spot"}]}}`)
		entries, err := subscriptions(split)
		require.NoError(t, err, "subscriptions must not error")
		input, err := decodeEntries(entries)
		require.NoError(t, err, "decodeEntries must not error")
		got, kept, saved, err := keepGeneratable(split, entries, input)
		require.NoError(t, err, "keepGeneratable must not error")
		exp := `{"currencyPairs":{"pairs":{"spot":{"enabled":"BTC-USD","available":"BTC-USD,ETH-USD"},"futures":{"enabled":"BIP-20DEC30-CDE","available":"BIP-20DEC30-CDE,BIT-30OCT26-CDE"}}},` +
			`"features":{"subscriptions":[{"enabled":true,"channel":"allTrades","asset":"spot"},{"enabled":true,"channel":"candles","interval":"5m","pairs":"ETH-USD","asset":"spot"},` +
			`{"enabled":true,"channel":"candles","interval":"5m","pairs":"BIT-30OCT26-CDE","asset":"futures"},{"enabled":false,"channel":"candles","interval":"1m","pairs":"DOGE-EUR"},{"enabled":true,"channel":"ticker","asset":"spot"}]}}`
		assert.JSONEq(t, exp, string(got), "keepGeneratable should split the candles by the asset holding their pairs, in place of the entry")
		updated, err := subscriptions(got)
		require.NoError(t, err, "subscriptions must not error for the updated configuration")
		assert.Equal(t, updated, kept, "keepGeneratable should return the updated entries")
		decoded, err := decodeEntries(updated)
		require.NoError(t, err, "decodeEntries must not error for the updated entries")
		assert.Equal(t, decoded, saved, "keepGeneratable should return the subscriptions as updated")
	})

	t.Run("moves an all-asset entry the gateway refuses to spot and futures", func(t *testing.T) {
		t.Parallel()
		wildcard := []byte(`{"currencyPairs":{"pairs":{"spot":{"enabled":"BTC-USD","available":"BTC-USD,ETH-USD"},"futures":{"enabled":"BIP-20DEC30-CDE","available":"BIP-20DEC30-CDE,BIT-30OCT26-CDE"}}},` +
			`"features":{"subscriptions":[{"enabled":true,"channel":"allTrades","asset":"spot"},{"enabled":true,"channel":"ticker","asset":"all","interval":"1m","pairs":"BIT-30OCT26-CDE,BTC-USD"},` +
			`{"enabled":true,"channel":"candles","asset":"all"},{"enabled":true,"channel":"orderbook","asset":"all","levels":10},{"enabled":true,"channel":"orderbook","asset":"all","levels":50}]}}`)
		entries, err := subscriptions(wildcard)
		require.NoError(t, err, "subscriptions must not error")
		input, err := decodeEntries(entries)
		require.NoError(t, err, "decodeEntries must not error")
		got, kept, saved, err := keepGeneratable(wildcard, entries, input)
		require.NoError(t, err, "keepGeneratable must not error")
		exp := `{"currencyPairs":{"pairs":{"spot":{"enabled":"BTC-USD","available":"BTC-USD,ETH-USD"},"futures":{"enabled":"BIP-20DEC30-CDE","available":"BIP-20DEC30-CDE,BIT-30OCT26-CDE"}}},` +
			`"features":{"subscriptions":[{"enabled":true,"channel":"allTrades","asset":"spot"},{"enabled":true,"channel":"ticker","asset":"spot","interval":"1m","pairs":"BTC-USD"},` +
			`{"enabled":true,"channel":"ticker","asset":"futures","interval":"1m","pairs":"BIT-30OCT26-CDE"},{"enabled":true,"channel":"candles","asset":"all","interval":"5m"},{"enabled":true,"channel":"orderbook","asset":"all","levels":10},` +
			`{"enabled":true,"channel":"orderbook","asset":"spot","levels":50},{"enabled":true,"channel":"orderbook","asset":"futures","levels":50}]}}`
		assert.JSONEq(t, exp, string(got), "keepGeneratable should split the ticker's pairs and move the book to spot and futures, in place of each entry, and give the candles five minutes")
		updated, err := subscriptions(got)
		require.NoError(t, err, "subscriptions must not error for the updated configuration")
		assert.Equal(t, updated, kept, "keepGeneratable should return the updated entries")
		decoded, err := decodeEntries(updated)
		require.NoError(t, err, "decodeEntries must not error for the updated entries")
		assert.Equal(t, decoded, saved, "keepGeneratable should return the subscriptions as updated")
	})

	t.Run("leaves generatable entries", func(t *testing.T) {
		t.Parallel()
		unchanged := []byte(`{"features":{"subscriptions":[ {"enabled":true,"channel":"ticker","asset":"spot"}, {"enabled":false,"channel":"candles","interval":"1m"} ]}}`)
		entries, err := subscriptions(unchanged)
		require.NoError(t, err, "subscriptions must not error")
		input, err := decodeEntries(entries)
		require.NoError(t, err, "decodeEntries must not error")
		got, kept, saved, err := keepGeneratable(unchanged, entries, input)
		require.NoError(t, err, "keepGeneratable must not error")
		assert.Equal(t, unchanged, got, "keepGeneratable should return the configuration as saved")
		assert.Equal(t, entries, kept, "keepGeneratable should return the entries as saved")
		assert.Equal(t, input, saved, "keepGeneratable should return the saved subscriptions")
	})

	t.Run("an entry it cannot update", func(t *testing.T) {
		t.Parallel()
		for name, s := range map[string]savedSubscription{
			"disabled": {Enabled: new(true), Channel: "ticker"},
			"moved":    {Enabled: new(true), Channel: "orderbook", Asset: allAssets, Levels: []byte(`50`)},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				got, kept, saved, err := keepGeneratable(exchange, []json.RawMessage{[]byte(`"ticker"`)}, []savedSubscription{s})
				assert.ErrorIs(t, err, jsonparser.KeyPathNotFoundError, "keepGeneratable should report an entry it cannot update")
				assert.ErrorContains(t, err, "error updating Coinbase subscription 0:", "keepGeneratable should name the entry it cannot update")
				assert.Nil(t, got, "keepGeneratable should return no configuration when it cannot update an entry")
				assert.Nil(t, kept, "keepGeneratable should return no entries when it cannot update an entry")
				assert.Nil(t, saved, "keepGeneratable should return no subscriptions when it cannot update an entry")
			})
		}
	})

	t.Run("pair lists it cannot decode", func(t *testing.T) {
		t.Parallel()
		malformed := []byte(`{"currencyPairs":{"pairs":{"spot":{"available":["BTC-USD"]}}},"features":{"subscriptions":[{"enabled":true,"channel":"ticker","pairs":"BTC-USD"}]}}`)
		entries, err := subscriptions(malformed)
		require.NoError(t, err, "subscriptions must not error")
		input, err := decodeEntries(entries)
		require.NoError(t, err, "decodeEntries must not error")
		got, kept, saved, err := keepGeneratable(malformed, entries, input)
		var typeErr *json.UnmarshalTypeError
		assert.ErrorAs(t, err, &typeErr, "keepGeneratable should wrap the decoding error")
		assert.ErrorContains(t, err, "error decoding Coinbase pairs", "keepGeneratable should report pair lists it cannot decode")
		assert.Nil(t, got, "keepGeneratable should return no configuration when it cannot decode the pair lists")
		assert.Nil(t, kept, "keepGeneratable should return no entries when it cannot decode the pair lists")
		assert.Nil(t, saved, "keepGeneratable should return no subscriptions when it cannot decode the pair lists")
	})

	t.Run("a configuration it cannot update", func(t *testing.T) {
		t.Parallel()
		unwritable, err := subscriptions([]byte(`{"features":{"subscriptions":[{"enabled":true,"channel":"allTrades","asset":"spot"},{"enabled":true,"channel":"ticker"},{"enabled":true,"channel":"orderbook","asset":"spot"}]}}`))
		require.NoError(t, err, "subscriptions must not error")
		input, err := decodeEntries(unwritable)
		require.NoError(t, err, "decodeEntries must not error")
		got, kept, saved, err := keepGeneratable([]byte(`"Coinbase"`), unwritable, input)
		assert.ErrorIs(t, err, jsonparser.KeyPathNotFoundError, "keepGeneratable should report a configuration it cannot update")
		assert.ErrorContains(t, err, "error updating Coinbase subscriptions:", "keepGeneratable should name what it cannot update")
		assert.Nil(t, got, "keepGeneratable should return no configuration when it cannot update the subscriptions")
		assert.Nil(t, kept, "keepGeneratable should return no entries when it cannot update the subscriptions")
		assert.Nil(t, saved, "keepGeneratable should return no subscriptions when it cannot update them")
	})
}

func TestGeneratableEntry(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		entry string
		to    assetPairs
		split bool
		exp   string
	}{
		"moved to its pairs' asset":    {`{"enabled":true,"channel":"ticker","pairs":"BTC-USD,ETH-USD"}`, assetPairs{spotAsset, []string{"BTC-USD", "ETH-USD"}}, false, `{"enabled":true,"channel":"ticker","pairs":"BTC-USD,ETH-USD","asset":"spot"}`},
		"split to one asset's pairs":   {`{"enabled":true,"channel":"ticker","pairs":"BTC-USD,BIP-20DEC30-CDE"}`, assetPairs{"futures", []string{"BIP-20DEC30-CDE"}}, true, `{"enabled":true,"channel":"ticker","pairs":"BIP-20DEC30-CDE","asset":"futures"}`},
		"split to unlisted pairs":      {`{"enabled":true,"channel":"ticker","pairs":"BTC-USD,DOGE-EUR"}`, assetPairs{"", []string{"DOGE-EUR"}}, true, `{"enabled":false,"channel":"ticker","pairs":"DOGE-EUR"}`},
		"unlisted pairs":               {`{"enabled":true,"channel":"ticker","pairs":"DOGE-EUR"}`, assetPairs{"", []string{"DOGE-EUR"}}, false, `{"enabled":false,"channel":"ticker","pairs":"DOGE-EUR"}`},
		"no pairs":                     {`{"enabled":true,"channel":"ticker"}`, assetPairs{}, false, `{"enabled":false,"channel":"ticker"}`},
		"moved candles":                {`{"enabled":true,"channel":"candles","interval":"1m","pairs":"ETH-USD"}`, assetPairs{spotAsset, []string{"ETH-USD"}}, false, `{"enabled":true,"channel":"candles","interval":"5m","pairs":"ETH-USD","asset":"spot"}`},
		"unlisted candles":             {`{"enabled":true,"channel":"candles","interval":"1m","pairs":"DOGE-EUR"}`, assetPairs{"", []string{"DOGE-EUR"}}, false, `{"enabled":false,"channel":"candles","interval":"1m","pairs":"DOGE-EUR"}`},
		"candles on their asset":       {`{"enabled":true,"channel":"candles","asset":"Futures","interval":"1m"}`, assetPairs{"Futures", nil}, false, `{"enabled":true,"channel":"candles","asset":"Futures","interval":"5m"}`},
		"candles on a gateway asset":   {`{"enabled":true,"channel":"candles","asset":"usdcmarginedfutures","interval":"1m"}`, assetPairs{"usdcmarginedfutures", nil}, false, `{"enabled":true,"channel":"candles","asset":"usdcmarginedfutures","interval":"1m"}`},
		"pairs written as JSON":        {`{"enabled":true,"channel":"ticker","pairs":"BTC-USD,\"Q\"-USD"}`, assetPairs{"", []string{`"Q"-USD`}}, true, `{"enabled":false,"channel":"ticker","pairs":"\"Q\"-USD"}`},
		"other fields kept when split": {`{"enabled":true,"channel":"orderbook","levels":10,"params":{"custom":"keep"},"authenticated":true,"pairs":"BTC-USD,BIP-20DEC30-CDE"}`, assetPairs{spotAsset, []string{"BTC-USD"}}, true, `{"enabled":true,"channel":"orderbook","levels":10,"params":{"custom":"keep"},"authenticated":true,"pairs":"BTC-USD","asset":"spot"}`},
		"moved from all assets":        {`{"enabled":true,"channel":"orderbook","asset":"ALL","levels":50}`, assetPairs{"futures", nil}, false, `{"enabled":true,"channel":"orderbook","asset":"futures","levels":50}`},
		"split from all assets":        {`{"enabled":true,"channel":"orderbook","asset":"ALL","levels":50,"pairs":"BTC-USD,BIP-20DEC30-CDE"}`, assetPairs{"futures", []string{"BIP-20DEC30-CDE"}}, true, `{"enabled":true,"channel":"orderbook","asset":"futures","levels":50,"pairs":"BIP-20DEC30-CDE"}`},
		"unlisted on all assets":       {`{"enabled":true,"channel":"ticker","asset":"all","interval":"1m","pairs":"BTC-USD,DOGE-EUR"}`, assetPairs{"", []string{"DOGE-EUR"}}, true, `{"enabled":false,"channel":"ticker","asset":"all","interval":"1m","pairs":"DOGE-EUR"}`},
		"candles on all assets":        {`{"enabled":true,"channel":"candles","asset":"all"}`, assetPairs{allAssets, nil}, false, `{"enabled":true,"channel":"candles","asset":"all","interval":"5m"}`},
		"zero candles on all assets":   {`{"enabled":true,"channel":"candles","asset":"ALL","interval":"0s"}`, assetPairs{"ALL", nil}, false, `{"enabled":true,"channel":"candles","asset":"ALL","interval":"5m"}`},
		"candles without an interval":  {`{"enabled":true,"channel":"candles","asset":"spot"}`, assetPairs{spotAsset, nil}, false, `{"enabled":true,"channel":"candles","asset":"spot"}`},
		"moved candles without one":    {`{"enabled":true,"channel":"candles","pairs":"BIP-20DEC30-CDE"}`, assetPairs{"futures", []string{"BIP-20DEC30-CDE"}}, false, `{"enabled":true,"channel":"candles","pairs":"BIP-20DEC30-CDE","asset":"futures"}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var s savedSubscription
			require.NoError(t, json.Unmarshal([]byte(tc.entry), &s), "the entry must decode")
			got, kept, err := generatableEntry([]byte(tc.entry), &s, tc.to, tc.split)
			require.NoError(t, err, "generatableEntry must not error")
			assert.JSONEq(t, tc.exp, string(got), "generatableEntry should return the entry the current version can generate")
			var exp savedSubscription
			require.NoError(t, json.Unmarshal(got, &exp), "the returned entry must decode")
			assert.Equal(t, exp, kept, "generatableEntry should return the subscription the entry holds")
		})
	}

	t.Run("disabling the unlisted pairs leaves the other entries enabled", func(t *testing.T) {
		t.Parallel()
		entry := []byte(`{"enabled":true,"channel":"ticker","pairs":"BTC-USD,DOGE-EUR"}`)
		var s savedSubscription
		require.NoError(t, json.Unmarshal(entry, &s), "the entry must decode")
		_, spot, err := generatableEntry(entry, &s, assetPairs{spotAsset, []string{"BTC-USD"}}, true)
		require.NoError(t, err, "generatableEntry must not error for the spot pairs")
		_, unlisted, err := generatableEntry(entry, &s, assetPairs{"", []string{"DOGE-EUR"}}, true)
		require.NoError(t, err, "generatableEntry must not error for the unlisted pairs")
		assert.True(t, *spot.Enabled, "disabling the unlisted pairs should leave the spot pairs enabled")
		assert.False(t, *unlisted.Enabled, "the unlisted pairs should be disabled")
		assert.True(t, *s.Enabled, "the saved subscription should stay enabled")
		assert.JSONEq(t, `{"enabled":true,"channel":"ticker","pairs":"BTC-USD,DOGE-EUR"}`, string(entry), "the saved entry should be left as it was")
	})

	t.Run("an entry it cannot update", func(t *testing.T) {
		t.Parallel()
		for name, tc := range map[string]struct {
			s     savedSubscription
			to    assetPairs
			split bool
		}{
			"split":    {savedSubscription{Channel: "ticker"}, assetPairs{spotAsset, []string{"BTC-USD"}}, true},
			"moved":    {savedSubscription{Channel: "ticker"}, assetPairs{spotAsset, []string{"BTC-USD"}}, false},
			"disabled": {savedSubscription{Channel: "ticker"}, assetPairs{}, false},
			"interval": {savedSubscription{Channel: "candles", Asset: spotAsset, Interval: []byte(`"1m"`)}, assetPairs{spotAsset, nil}, false},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				got, kept, err := generatableEntry([]byte(`"ticker"`), &tc.s, tc.to, tc.split)
				assert.ErrorIs(t, err, jsonparser.KeyPathNotFoundError, "generatableEntry should report an entry it cannot update")
				assert.Nil(t, got, "generatableEntry should return no entry when it cannot update it")
				assert.Zero(t, kept, "generatableEntry should return no subscription when it cannot update the entry")
			})
		}
	})
}

func TestGatewayRefuses(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		entry   string
		refuses bool
	}{
		"ticker without settings":      {`{"channel":"ticker"}`, false},
		"ticker at 100ms":              {`{"channel":"ticker","interval":"100ms"}`, false},
		"trades at a second":           {`{"channel":"allTrades","interval":"1s"}`, false},
		"order book raw":               {`{"channel":"orderbook","interval":"raw"}`, false},
		"raw as -1":                    {`{"channel":"ticker","interval":-1}`, false},
		"100ms as nanoseconds":         {`{"channel":"ticker","interval":100000000}`, false},
		"zero interval":                {`{"channel":"orderbook","interval":"0s"}`, false},
		"ticker at a minute":           {`{"channel":"ticker","interval":"1m"}`, true},
		"trades at a minute":           {`{"channel":"allTrades","interval":"1m"}`, true},
		"order book at a minute":       {`{"channel":"orderbook","interval":"1m"}`, true},
		"sub-second interval":          {`{"channel":"ticker","interval":"500ms"}`, true},
		"five minutes":                 {`{"channel":"ticker","interval":"5m"}`, true},
		"interval with levels taken":   {`{"channel":"orderbook","interval":"2s","levels":10,"params":{"group":"5"}}`, true},
		"two seconds":                  {`{"channel":"allTrades","interval":"2s"}`, true},
		"negative interval":            {`{"channel":"ticker","interval":"-1m"}`, true},
		"interval the loader refuses":  {`{"channel":"ticker","interval":"1y"}`, false},
		"null interval":                {`{"channel":"orderbook","interval":null}`, false},
		"one level":                    {`{"channel":"orderbook","levels":1}`, false},
		"ten levels":                   {`{"channel":"orderbook","levels":10}`, false},
		"twenty levels":                {`{"channel":"orderbook","levels":20}`, false},
		"zero levels":                  {`{"channel":"orderbook","levels":0}`, false},
		"null levels":                  {`{"channel":"orderbook","levels":null}`, false},
		"fifty levels":                 {`{"channel":"orderbook","levels":50}`, true},
		"five levels":                  {`{"channel":"orderbook","levels":5}`, true},
		"negative levels":              {`{"channel":"orderbook","levels":-10}`, true},
		"levels the loader refuses":    {`{"channel":"orderbook","levels":"10"}`, false},
		"levels with an interval":      {`{"channel":"orderbook","levels":50,"interval":"100ms"}`, true},
		"a grouping it takes":          {`{"channel":"orderbook","levels":10,"params":{"group":"5"}}`, false},
		"a grouping as a number":       {`{"channel":"orderbook","levels":20,"params":{"group":25}}`, false},
		"a grouping it refuses":        {`{"channel":"orderbook","levels":10,"params":{"group":"3"}}`, true},
		"a refused grouping number":    {`{"channel":"orderbook","levels":1,"params":{"group":3}}`, true},
		"a grouping without levels":    {`{"channel":"orderbook","params":{"group":"3"}}`, false},
		"a grouping with fifty levels": {`{"channel":"orderbook","levels":50,"params":{"group":"5"}}`, true},
		"levels on the ticker":         {`{"channel":"ticker","levels":50}`, false},
		"levels on trades":             {`{"channel":"allTrades","levels":50,"params":{"group":"3"}}`, false},
		"candles at a minute":          {`{"channel":"candles","interval":"1m"}`, false},
		"status at a minute":           {`{"channel":"status","interval":"1m"}`, false},
		"ticker batch at a minute":     {`{"channel":"ticker_batch","interval":"1m"}`, false},
		"capitalised channel":          {`{"channel":"Ticker","interval":"1m"}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var s savedSubscription
			require.NoError(t, json.Unmarshal([]byte(tc.entry), &s), "the entry must decode")
			assert.Equal(t, tc.refuses, gatewayRefuses(&s), "gatewayRefuses should report whether the gateway refuses the settings")
		})
	}
}

func TestGatewayBookGroup(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		group any
		takes bool
	}{
		"unset":                  {nil, true},
		"a nil pointer":          {(*string)(nil), false},
		"a grouping as a number": {float64(100), true},
		"two as a number":        {float64(2), true},
		"an exponent":            {1e1, true},
		"another number":         {float64(3), false},
		"a fraction":             {2.5, false},
		"negative zero":          {math.Copysign(0, -1), false},
		"other text":             {"3", false},
		"decimal text":           {"5.0", false},
		"zero-padded text":       {"05", false},
		"false":                  {false, false},
		"upper case none":        {"NONE", false},
		"empty":                  {"", false},
		"padded":                 {" 5", false},
		"a boolean":              {true, false},
		"an object":              {map[string]any{"group": "5"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.takes, gatewayBookGroup(tc.group), "gatewayBookGroup should report whether the gateway takes the grouping")
		})
	}
	for _, group := range []string{"none", "1", "2", "5", "10", "25", "100", "250"} {
		t.Run("grouping "+group, func(t *testing.T) {
			t.Parallel()
			assert.True(t, gatewayBookGroup(group), "gatewayBookGroup should take each grouping the gateway names")
		})
	}
}

func TestSplitPairs(t *testing.T) {
	t.Parallel()
	pairAssets := map[pairKey]string{{"BTC", "USD"}: spotAsset, {"ETH", "USD"}: spotAsset, {"BIP", "20DEC30-CDE"}: "futures"}
	for name, tc := range map[string]struct {
		pairs string
		exp   []assetPairs
	}{
		"one asset":                         {"BTC-USD", []assetPairs{{spotAsset, []string{"BTC-USD"}}}},
		"each asset in order":               {"DOGE-EUR,BIP-20DEC30-CDE,ETH-USD,BTC-USD", []assetPairs{{spotAsset, []string{"ETH-USD", "BTC-USD"}}, {"futures", []string{"BIP-20DEC30-CDE"}}, {"", []string{"DOGE-EUR"}}}},
		"spellings the loader reads alike":  {"btc_usd,ETHUSD,bip/20dec30-cde", []assetPairs{{spotAsset, []string{"btc_usd", "ETHUSD"}}, {"futures", []string{"bip/20dec30-cde"}}}},
		"pairs the loader refuses unlisted": {"BT,BTC USD,BTC-USD", []assetPairs{{spotAsset, []string{"BTC-USD"}}, {"", []string{"BT", "BTC USD"}}}},
		"repeats kept":                      {"BTC-USD,BIP-20DEC30-CDE,BTC-USD", []assetPairs{{spotAsset, []string{"BTC-USD", "BTC-USD"}}, {"futures", []string{"BIP-20DEC30-CDE"}}}},
		"empty pair unlisted":               {"BTC-USD,", []assetPairs{{spotAsset, []string{"BTC-USD"}}, {"", []string{""}}}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, splitPairs(tc.pairs, pairAssets), "splitPairs should split the pairs by the asset holding each")
		})
	}
}

func TestNewPairKey(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		pair      string
		exp       pairKey
		delimiter string
		ok        bool
	}{
		"dash":                   {"BTC-USD", pairKey{"BTC", "USD"}, "-", true},
		"lower case underscore":  {"btc_usd", pairKey{"BTC", "USD"}, "_", true},
		"slash":                  {"eth/usd", pairKey{"ETH", "USD"}, "/", true},
		"no delimiter":           {"BTCUSD", pairKey{"BTC", "USD"}, "", true},
		"futures contract":       {"BIP-20DEC30-CDE", pairKey{"BIP", "20DEC30-CDE"}, "-", true},
		"two letter base":        {"CU-28APR26-CDE", pairKey{"CU", "28APR26-CDE"}, "-", true},
		"leading delimiter":      {"-USD", pairKey{"", "USD"}, "-", true},
		"symbol not punctuation": {"BTC+USD", pairKey{"BTC", "+USD"}, "", true},
		"space in a part":        {" BTC-USD", pairKey{" BTC", "USD"}, "-", true},
		"space without one":      {"BTC USD", pairKey{}, "", false},
		"multibyte first":        {"€UR-USD", pairKey{"€UR", "USD"}, "-", true},
		"too short":              {"BT", pairKey{}, "", false},
		"empty":                  {"", pairKey{}, "", false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, delimiter, ok := newPairKey(tc.pair)
			assert.Equal(t, tc.ok, ok, "newPairKey should report whether the loader reads a pair")
			assert.Equal(t, tc.exp, got, "newPairKey should split the pair as the loader does")
			assert.Equal(t, tc.delimiter, delimiter, "newPairKey should return the delimiter the loader reads")
		})
	}
}

func TestStorePairKey(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		pair, delimiter string
		exp             pairKey
		ok              bool
	}{
		"no configured delimiter":        {"BTC-USD", "", pairKey{"BTC", "USD"}, true},
		"the configured delimiter":       {"BTC-USD", "-", pairKey{"BTC", "USD"}, true},
		"a longer configured delimiter":  {"eth::usd", "::", pairKey{"ETH", "USD"}, true},
		"the configured delimiter twice": {"ETH::USD::JUN", "::", pairKey{"ETH", "USD::JUN"}, true},
		"a space before the pair":        {" ETH::USD", "::", pairKey{" ETH", "USD"}, true},
		"other punctuation first":        {"BRK.B-USD", "-", pairKey{"BRK.B", "USD"}, true},
		"a symbol as the delimiter":      {"ETH+USD", "+", pairKey{"ETH", "USD"}, true},
		"no delimiter where one is set":  {"BTCUSD", "-", pairKey{}, false},
		"another delimiter where one is": {"BTC/USD", "-", pairKey{}, false},
		"a pair the loader refuses":      {"BT", "-", pairKey{}, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, ok := storePairKey(tc.pair, tc.delimiter)
			assert.Equal(t, tc.ok, ok, "storePairKey should report whether the loader holds the pair")
			assert.Equal(t, tc.exp, got, "storePairKey should split the pair at its configured delimiter as the loader does")
		})
	}
}

func TestSavedPairAssets(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		exchange string
		exp      map[pairKey]string
	}{
		"no pair lists":   {`{}`, map[pairKey]string{}},
		"null pair lists": {`{"currencyPairs":{"pairs":null}}`, map[pairKey]string{}},
		"available pairs": {
			`{"currencyPairs":{"pairs":{"spot":{"enabled":"BTC-USD","available":"BTC-USD,ETH-USD"},"futures":{"enabled":"BIP-20DEC30-CDE,BIT-30OCT26-CDE","available":"BIT-30OCT26-CDE"}}}}`,
			map[pairKey]string{{"BTC", "USD"}: spotAsset, {"ETH", "USD"}: spotAsset, {"BIT", "30OCT26-CDE"}: "futures"},
		},
		"spot first where both list a pair": {
			`{"currencyPairs":{"pairs":{"futures":{"available":"BTC-USD"},"spot":{"available":"btc_usd"}}}}`,
			map[pairKey]string{{"BTC", "USD"}: spotAsset},
		},
		"asset keys in any case": {
			`{"currencyPairs":{"pairs":{"Spot":{"available":"BTC-USD"},"FUTURES":{"available":"BIT-30OCT26-CDE"}}}}`,
			map[pairKey]string{{"BTC", "USD"}: spotAsset, {"BIT", "30OCT26-CDE"}: "futures"},
		},
		"asset keys the loader refuses": {
			`{"currencyPairs":{"pairs":{"ſpot":{"available":"BTC-USD"},"futureſ":{"available":"BIT-30OCT26-CDE"}," spot ":{"available":"ETH-USD"}}}}`,
			map[pairKey]string{},
		},
		"enabled pairs alone": {
			`{"currencyPairs":{"pairs":{"spot":{"enabled":"BTC-USD"},"futures":{"enabled":"BIP-20DEC30-CDE","available":null}}}}`,
			map[pairKey]string{},
		},
		"the configured delimiter": {
			`{"currencyPairs":{"configFormat":{"delimiter":"::"},"pairs":{"spot":{"available":"ETH::USD"},"futures":{"configFormat":{"delimiter":"-"},"available":"BIP-20DEC30-CDE"}}}}`,
			map[pairKey]string{{"ETH", "USD"}: spotAsset, {"BIP", "20DEC30-CDE"}: "futures"},
		},
		"a store's empty delimiter over the default": {
			`{"currencyPairs":{"configFormat":{"delimiter":"-"},"pairs":{"spot":{"configFormat":{"delimiter":""},"available":"BTCUSD"}}}}`,
			map[pairKey]string{{"BTC", "USD"}: spotAsset},
		},
		"a store's delimiter with the global format in use": {
			`{"currencyPairs":{"useGlobalFormat":true,"configFormat":{"delimiter":"-"},"pairs":{"spot":{"configFormat":{"delimiter":"::"},"available":"ETH::USD"}}}}`,
			map[pairKey]string{{"ETH", "USD"}: spotAsset},
		},
		"field keys in any case": {
			`{"CurrencyPairs":{"Pairs":{"spot":{"Enabled":"BTC-USD","AVAILABLE":"ETH-USD"}}}}`,
			map[pairKey]string{{"ETH", "USD"}: spotAsset},
		},
		"a disabled asset's pairs": {
			`{"currencyPairs":{"pairs":{"spot":{"assetEnabled":false,"available":"BTC-USD"}}}}`,
			map[pairKey]string{{"BTC", "USD"}: spotAsset},
		},
		"other assets left out": {
			`{"currencyPairs":{"pairs":{"margin":{"available":"BTC-USD"},"usdcmarginedfutures":{"available":"BTC-PERP"}}}}`,
			map[pairKey]string{},
		},
		"pairs the loader refuses left out": {
			`{"currencyPairs":{"pairs":{"spot":{"available":"BT,BTC USD,BTC-USD,"}}}}`,
			map[pairKey]string{{"BTC", "USD"}: spotAsset},
		},
		"null store": {`{"currencyPairs":{"pairs":{"spot":null,"futures":{"available":"BIP-20DEC30-CDE"}}}}`, map[pairKey]string{{"BIP", "20DEC30-CDE"}: "futures"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := savedPairAssets([]byte(tc.exchange))
			require.NoError(t, err, "savedPairAssets must not error")
			assert.Equal(t, tc.exp, got, "savedPairAssets should return the asset whose saved lists hold each pair")
		})
	}

	for name, exchange := range map[string]string{
		"pair lists not an object": `{"currencyPairs":{"pairs":[]}}`,
		"pair list not a string":   `{"currencyPairs":{"pairs":{"spot":{"available":["BTC-USD"]}}}}`,
		"pairs as a string":        `{"currencyPairs":{"pairs":"{}"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := savedPairAssets([]byte(exchange))
			var typeErr *json.UnmarshalTypeError
			assert.ErrorAs(t, err, &typeErr, "savedPairAssets should wrap the decoding error")
			assert.ErrorContains(t, err, "error decoding Coinbase pairs", "savedPairAssets should report pair lists it cannot decode")
			assert.Nil(t, got, "savedPairAssets should return no pairs when it cannot decode the pair lists")
		})
	}
}

func TestSubscriptions(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		exchange string
		exp      []json.RawMessage
	}{
		"no features":           {`{"name":"Coinbase"}`, nil},
		"no subscriptions":      {`{"features":{"enabled":{"autoPairUpdates":true}}}`, nil},
		"null subscriptions":    {`{"features":{"subscriptions":null}}`, nil},
		"an empty list":         {`{"features":{"subscriptions":[]}}`, []json.RawMessage{}},
		"null saved as text":    {`{"features":{"subscriptions":"null"}}`, []json.RawMessage{}},
		"entries kept as saved": {`{"features":{"subscriptions":[{"enabled":true,"channel":"ticker"}, {"channel": "candles"},null]}}`, []json.RawMessage{[]byte(`{"enabled":true,"channel":"ticker"}`), []byte(`{"channel": "candles"}`), []byte(`null`)}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := subscriptions([]byte(tc.exchange))
			require.NoError(t, err, "subscriptions must not error")
			assert.Equal(t, tc.exp, got, "subscriptions should return the saved entries, or none for a configuration holding no list")
		})
	}

	for name, tc := range map[string]struct {
		exchange string
		err      error
	}{
		"a list without its end": {`{"features":{"subscriptions":[{"channel":"ticker"}`, jsonparser.MalformedArrayError},
		"no value":               {`{"features":{"subscriptions":}}`, jsonparser.UnknownValueTypeError},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := subscriptions([]byte(tc.exchange))
			assert.ErrorIs(t, err, tc.err, "subscriptions should wrap the reading error")
			assert.ErrorContains(t, err, "error getting Coinbase subscriptions:", "subscriptions should report subscriptions it cannot read")
			assert.Nil(t, got, "subscriptions should return no entries when it cannot read them")
		})
	}

	for name, exchange := range map[string]string{
		"subscriptions not a list": `{"features":{"subscriptions":{}}}`,
		"a number":                 `{"features":{"subscriptions":7}}`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := subscriptions([]byte(exchange))
			var typeErr *json.UnmarshalTypeError
			assert.ErrorAs(t, err, &typeErr, "subscriptions should wrap the decoding error")
			assert.ErrorContains(t, err, "error decoding Coinbase subscriptions:", "subscriptions should report subscriptions it cannot decode")
			assert.Nil(t, got, "subscriptions should return no entries when it cannot decode them")
		})
	}
}

func TestDecodeEntries(t *testing.T) {
	t.Parallel()
	t.Run("decodes each entry in order", func(t *testing.T) {
		t.Parallel()
		got, err := decodeEntries([]json.RawMessage{
			[]byte(`{"enabled":true,"channel":"orderbook","asset":"spot","pairs":"BTC-USD","params":{"group":"1"},"interval":"100ms","levels":10,"authenticated":false}`),
			[]byte(`null`),
			[]byte(`{"enabled":false,"channel":"ticker"}`),
			[]byte(`{}`),
		})
		require.NoError(t, err, "decodeEntries must not error")
		assert.Equal(t, []savedSubscription{
			{Enabled: new(true), Channel: "orderbook", Asset: "spot", Pairs: "BTC-USD", Params: map[string]any{"group": "1"}, Interval: []byte(`"100ms"`), Levels: []byte(`10`), Authenticated: new(false)},
			{},
			{Enabled: new(false), Channel: "ticker"},
			{},
		}, got, "decodeEntries should return the subscription each entry holds, leaving absent fields unset")
	})

	t.Run("a field it does not know", func(t *testing.T) {
		t.Parallel()
		got, err := decodeEntries([]json.RawMessage{[]byte(`{"channel":"ticker","custom":"keep"}`)})
		require.NoError(t, err, "decodeEntries must not error for a field it does not know")
		assert.Equal(t, []savedSubscription{{Channel: "ticker"}}, got, "decodeEntries should return the fields it knows")
	})

	t.Run("a malformed entry", func(t *testing.T) {
		t.Parallel()
		got, err := decodeEntries([]json.RawMessage{[]byte(`{"channel":"ticker"}`), []byte(`{"channel":1}`), []byte(`{"channel":"candles"}`)})
		var typeErr *json.UnmarshalTypeError
		assert.ErrorAs(t, err, &typeErr, "decodeEntries should return the decoding error")
		assert.Nil(t, got, "decodeEntries should return no subscriptions when it cannot decode one")
	})
}

func TestSetDefaults(t *testing.T) {
	t.Parallel()
	defaults := []defaultSubscription{
		{channel: "ticker", asset: allAssets},
		{channel: "candles", asset: spotAsset, interval: 10 * time.Minute},
		{channel: "heartbeat"},
		{channel: "myAccount", asset: allAssets, authenticated: true},
	}
	const saved = `{"enabled":true,"channel":"ticker","asset":"all"},{"enabled":true,"channel":"candles","asset":"spot","interval":"10m"},{"enabled":true,"channel":"heartbeat"},{"enabled":true,"channel":"myAccount","asset":"all","authenticated":true}`
	for name, tc := range map[string]struct {
		exchange string
		keep     []json.RawMessage
		exp      string
	}{
		"replaces the saved subscriptions": {`{"name":"Coinbase","features":{"enabled":{"autoPairUpdates":true},"subscriptions":[{"enabled":true,"channel":"status"}]}}`, nil, `{"name":"Coinbase","features":{"enabled":{"autoPairUpdates":true},"subscriptions":[` + saved + `]}}`},
		"adds the entries kept last": {
			`{"features":{"subscriptions":[]}}`,
			[]json.RawMessage{[]byte(`{"enabled":false,"channel":"user","pairs":"BTC-USD"}`), []byte(`{"channel":"level2"}`)},
			`{"features":{"subscriptions":[` + saved + `,{"enabled":false,"channel":"user","pairs":"BTC-USD"},{"channel":"level2"}]}}`,
		},
		"adds more entries than there are defaults": {
			`{"features":{"subscriptions":[]}}`,
			slices.Repeat([]json.RawMessage{[]byte(`{"channel":"level2"}`)}, len(defaults)+1),
			`{"features":{"subscriptions":[` + saved + strings.Repeat(`,{"channel":"level2"}`, len(defaults)+1) + `]}}`,
		},
		"adds a list where none is saved": {`{"name":"Coinbase"}`, nil, `{"name":"Coinbase","features":{"subscriptions":[` + saved + `]}}`},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			got, err := setDefaults([]byte(tc.exchange), defaults, tc.keep)
			require.NoError(t, err, "setDefaults must not error")
			assert.JSONEq(t, tc.exp, string(got), "setDefaults should save the defaults enabled, then the entries kept, and nothing else")
		})
	}

	t.Run("an entry it cannot encode", func(t *testing.T) {
		t.Parallel()
		const exchange = `{"features":{"subscriptions":[]}}`
		got, err := setDefaults([]byte(exchange), defaults, []json.RawMessage{[]byte(`{`)})
		assert.ErrorContains(t, err, "error encoding Coinbase subscriptions:", "setDefaults should report entries it cannot encode")
		assert.JSONEq(t, exchange, string(got), "setDefaults should return the configuration as it was when it cannot encode an entry")
	})

	t.Run("a configuration it cannot update", func(t *testing.T) {
		t.Parallel()
		_, err := setDefaults([]byte(`"Coinbase"`), defaults, nil)
		assert.ErrorIs(t, err, jsonparser.KeyPathNotFoundError, "setDefaults should wrap the error setting the subscriptions")
		assert.ErrorContains(t, err, "error setting Coinbase subscriptions:", "setDefaults should report a configuration it cannot update")
	})
}

func TestShortInterval(t *testing.T) {
	t.Parallel()
	for exp, interval := range map[string]time.Duration{
		"-1s":    -time.Second,
		"0s":     0,
		"500µs":  500 * time.Microsecond,
		"100ms":  100 * time.Millisecond,
		"5s":     5 * time.Second,
		"30s":    30 * time.Second,
		"1m":     time.Minute,
		"1m30s":  90 * time.Second,
		"5m":     5 * time.Minute,
		"10m":    10 * time.Minute,
		"1h":     time.Hour,
		"1h30m":  90 * time.Minute,
		"1h0m5s": time.Hour + 5*time.Second,
		"10h":    10 * time.Hour,
		"24h":    24 * time.Hour,
	} {
		t.Run(exp, func(t *testing.T) {
			t.Parallel()
			got := shortInterval(interval)
			assert.Equal(t, exp, got, "shortInterval should return the interval as the config saves it")
			read, ok := parseInterval([]byte(strconv.Quote(got)))
			require.True(t, ok, "the saved interval must parse")
			assert.Equal(t, interval, read, "the saved interval should read back as the interval it was saved from")
		})
	}
}

func TestMatchDefaults(t *testing.T) {
	t.Parallel()
	defaults := []defaultSubscription{
		{channel: "ticker", asset: spotAsset},
		{channel: "candles", asset: allAssets, interval: 5 * time.Minute},
		{channel: "myAccount", asset: allAssets, authenticated: true, disabled: true},
	}
	const (
		ticker         = `{"enabled":true,"channel":"ticker","asset":"spot"}`
		disabledTicker = `{"enabled":false,"channel":"ticker","asset":"spot"}`
		candles        = `{"enabled":true,"channel":"candles","asset":"ALL","interval":"5m0s"}`
		account        = `{"enabled":false,"channel":"myAccount","asset":"all","authenticated":true}`
		status         = `{"channel":"status","asset":"all"}`
	)
	for name, tc := range map[string]struct {
		entries []string
		inert   []json.RawMessage
		ok      bool
	}{
		"every default, in any order":               {[]string{account, candles, ticker}, nil, true},
		"disabled entries no default takes":         {[]string{disabledTicker, ticker, status, candles, account}, []json.RawMessage{[]byte(disabledTicker), []byte(status)}, true},
		"a default missing":                         {[]string{ticker, candles}, nil, false},
		"no entries":                                {nil, nil, false},
		"a default disabled":                        {[]string{disabledTicker, candles, account}, nil, false},
		"a disabled default enabled":                {[]string{ticker, candles, `{"enabled":true,"channel":"myAccount","asset":"all","authenticated":true}`}, nil, false},
		"a default on another asset":                {[]string{`{"enabled":true,"channel":"ticker","asset":"futures"}`, candles, account}, nil, false},
		"a default's channel in another case":       {[]string{`{"enabled":true,"channel":"Ticker","asset":"spot"}`, candles, account}, nil, false},
		"a default with another interval":           {[]string{ticker, `{"enabled":true,"channel":"candles","asset":"all","interval":"1m"}`, account}, nil, false},
		"a default with pairs added":                {[]string{`{"enabled":true,"channel":"ticker","asset":"spot","pairs":"BTC-USD"}`, candles, account}, nil, false},
		"a default with pairs added, saved last":    {[]string{status, candles, account, `{"enabled":true,"channel":"ticker","asset":"spot","pairs":"BTC-USD"}`}, nil, false},
		"a default with null pairs":                 {[]string{`{"enabled":true,"channel":"ticker","asset":"spot","pairs":null}`, candles, account}, nil, false},
		"a default saved twice":                     {[]string{ticker, ticker, candles, account}, nil, false},
		"an enabled entry which is not a default's": {[]string{ticker, candles, account, `{"enabled":true,"channel":"status","asset":"all"}`}, nil, false},
		"a disabled entry before one enabled":       {[]string{ticker, candles, account, status, `{"enabled":true,"channel":"status","asset":"all"}`}, nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			entries := make([]json.RawMessage, len(tc.entries))
			for i := range tc.entries {
				entries[i] = []byte(tc.entries[i])
			}
			saved, err := decodeEntries(entries)
			require.NoError(t, err, "decodeEntries must not error")
			inert, ok := matchDefaults(entries, saved, defaults)
			assert.Equal(t, tc.ok, ok, "matchDefaults should report whether the entries hold the defaults and nothing else enabled")
			assert.Equal(t, tc.inert, inert, "matchDefaults should return the disabled entries no default takes, in order, only when the entries match")
		})
	}
}

func TestOnlyDefaultFields(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		entry string
		exp   bool
	}{
		"every field the defaults use": {`{"enabled":true,"channel":"ticker","asset":"spot","params":{},"interval":"5m","levels":0,"authenticated":false}`, true},
		"no fields":                    {`{}`, true},
		"pairs":                        {`{"enabled":true,"channel":"ticker","pairs":"BTC-USD"}`, false},
		"null pairs":                   {`{"enabled":true,"channel":"ticker","pairs":null}`, false},
		"a field in another case":      {`{"Enabled":true,"channel":"ticker"}`, false},
		"not an object":                {`"ticker"`, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, onlyDefaultFields([]byte(tc.entry)), "onlyDefaultFields should report whether the defaults use every field the entry holds")
		})
	}
}

func TestDefaultSubscriptionMatches(t *testing.T) {
	t.Parallel()
	ticker := defaultSubscription{channel: "ticker", asset: spotAsset}
	candles := defaultSubscription{channel: "candles", asset: allAssets, interval: 5 * time.Minute}
	account := defaultSubscription{channel: "myAccount", asset: allAssets, authenticated: true}
	disabled := defaultSubscription{channel: "ticker_batch", asset: spotAsset, disabled: true}
	disabledAccount := defaultSubscription{channel: "myAccount", asset: allAssets, authenticated: true, disabled: true}
	for name, tc := range map[string]struct {
		subscription defaultSubscription
		entry        string
		exp          bool
	}{
		"enabled":                                         {ticker, `{"enabled":true}`, true},
		"disabled":                                        {ticker, `{"enabled":false}`, false},
		"no enabled field":                                {ticker, `{}`, false},
		"null enabled field":                              {ticker, `{"enabled":null}`, false},
		"a disabled default disabled":                     {disabled, `{"enabled":false}`, true},
		"a disabled default enabled":                      {disabled, `{"enabled":true}`, false},
		"a disabled default without enabled":              {disabled, `{}`, false},
		"explicitly unauthenticated":                      {ticker, `{"enabled":true,"authenticated":false}`, true},
		"null authenticated":                              {ticker, `{"enabled":true,"authenticated":null}`, true},
		"authenticated":                                   {ticker, `{"enabled":true,"authenticated":true}`, false},
		"an authenticated default":                        {account, `{"enabled":true,"authenticated":true}`, true},
		"an authenticated default without authentication": {account, `{"enabled":true}`, false},
		"a disabled, authenticated default":               {disabledAccount, `{"enabled":false,"authenticated":true}`, true},
		"the interval":                                    {candles, `{"enabled":true,"interval":"5m"}`, true},
		"the interval in nanoseconds":                     {candles, `{"enabled":true,"interval":300000000000}`, true},
		"no interval where one is set":                    {candles, `{"enabled":true}`, false},
		"another interval":                                {candles, `{"enabled":true,"interval":"1m"}`, false},
		"an interval where none is":                       {ticker, `{"enabled":true,"interval":"1m"}`, false},
		"an interval shorter than a second":               {ticker, `{"enabled":true,"interval":"100ms"}`, false},
		"an interval it cannot read":                      {ticker, `{"enabled":true,"interval":null}`, false},
		"zero levels":                                     {ticker, `{"enabled":true,"levels":0}`, true},
		"levels":                                          {ticker, `{"enabled":true,"levels":10}`, false},
		"negative levels":                                 {ticker, `{"enabled":true,"levels":-1}`, false},
		"levels it cannot read":                           {ticker, `{"enabled":true,"levels":"0"}`, false},
		"empty parameters":                                {ticker, `{"enabled":true,"params":{}}`, true},
		"null parameters":                                 {ticker, `{"enabled":true,"params":null}`, true},
		"parameters":                                      {ticker, `{"enabled":true,"params":{"group":"1"}}`, false},
		"parameters the exchange does not use":            {ticker, `{"enabled":true,"params":{"custom":"keep"}}`, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var saved savedSubscription
			require.NoError(t, json.Unmarshal([]byte(tc.entry), &saved), "the entry must decode")
			assert.Equal(t, tc.exp, tc.subscription.matches(&saved), "matches should report whether the saved settings are the default's")
		})
	}
}

func TestParseLevels(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		saved  []byte
		levels int
		ok     bool
	}{
		"absent":            {nil, 0, true},
		"null":              {[]byte(`null`), 0, true},
		"a number":          {[]byte(`20`), 20, true},
		"a negative number": {[]byte(`-1`), -1, true},
		"the largest int":   {[]byte(strconv.Itoa(math.MaxInt)), math.MaxInt, true},
		"text":              {[]byte(`"20"`), 0, false},
		"a fraction":        {[]byte(`1.5`), 0, false},
		"overflow":          {[]byte(`99999999999999999999`), 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			levels, ok := parseLevels(tc.saved)
			assert.Equal(t, tc.ok, ok, "parseLevels should report whether the loader reads the levels")
			assert.Equal(t, tc.levels, levels, "parseLevels should read the levels as the loader does")
		})
	}
}

func TestParseInterval(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		saved    []byte
		interval time.Duration
		ok       bool
	}{
		"absent":         {nil, 0, true},
		"null":           {[]byte(`null`), 0, false},
		"nanoseconds":    {[]byte(`60000000000`), time.Minute, true},
		"raw":            {[]byte(`"raw"`), -1, true},
		"raw as -1":      {[]byte(`-1`), -1, true},
		"upper case raw": {[]byte(`"RAW"`), 0, false},
		"duration":       {[]byte(`"5m0s"`), 5 * time.Minute, true},
		"minutes":        {[]byte(`"15min"`), 15 * time.Minute, true},
		"month":          {[]byte(`"1M"`), 30 * 24 * time.Hour, true},
		"unknown unit":   {[]byte(`"1y"`), 0, false},
		"seconds":        {[]byte(`"30sec"`), 30 * time.Second, true},
		"days":           {[]byte(`"2d"`), 48 * time.Hour, true},
		"weeks":          {[]byte(`"1wk"`), 7 * 24 * time.Hour, true},
		"overflow":       {[]byte(`"9223372036854775807h"`), 0, false},
		"count overflow": {[]byte(`"99999999999999999999min"`), 0, false},
		"boolean":        {[]byte(`true`), 0, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			interval, ok := parseInterval(tc.saved)
			assert.Equalf(t, tc.ok, ok, "parseInterval should report whether the loader reads the %s interval", name)
			assert.Equalf(t, tc.interval, interval, "parseInterval should read the %s interval as the loader does", name)
		})
	}
}
