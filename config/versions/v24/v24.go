// Package v24 migrates Coinbase configurations to its rebuilt websocket, whose default subscriptions stream every
// asset, the US derivatives and the Global Derivatives gateway's perpetuals among them, and subscribe heartbeats
// implicitly.
package v24

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json" //nolint:depguard // Used instead of gct encoding/json so that we can ensure consistent library functionality between versions
	"errors"
	"fmt"
	"math"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/buger/jsonparser"
)

// allAssets and spotAsset are the assets the defaults subscribe
const (
	allAssets = "all"
	spotAsset = "spot"
)

// subscriptionKeys are the saved subscription fields the defaults use; an entry with any other field is customised
var subscriptionKeys = []string{"enabled", "channel", "asset", "params", "interval", "levels", "authenticated"}

// defaultSubscription is a default subscription, enabled unless disabled is set
type defaultSubscription struct {
	channel       string
	asset         string
	interval      time.Duration
	authenticated bool
	disabled      bool
}

// previousDefaults are the v23 default subscriptions
var previousDefaults = []defaultSubscription{
	{channel: "heartbeat"},
	{channel: "status", asset: allAssets},
	{channel: "ticker", asset: spotAsset},
	{channel: "candles", asset: spotAsset},
	{channel: "allTrades", asset: spotAsset},
	{channel: "orderbook", asset: spotAsset},
	{channel: "myAccount", asset: allAssets, authenticated: true},
	{channel: "ticker_batch", asset: spotAsset},
}

// previousExample is the subscription list the v23 config_example.json shipped, which differs from previousDefaults.
// Configurations copied from it hold GCT's choices rather than the user's, and its account channel is one neither
// version can generate, which fails every subscription once authenticated websocket support is enabled
var previousExample = []defaultSubscription{
	{channel: "heartbeat"},
	{channel: "status", authenticated: true, disabled: true},
	{channel: "ticker", asset: spotAsset},
	{channel: "candles", asset: spotAsset},
	{channel: "allTrades", asset: spotAsset},
	{channel: "orderbook", asset: spotAsset},
	{channel: "account", authenticated: true},
	{channel: "ticker_batch", asset: spotAsset, disabled: true},
}

// currentDefaults are the v24 default subscriptions, which stream every asset; each connection subscribes heartbeats
// itself, and the ticker channel covers what ticker_batch did
var currentDefaults = []defaultSubscription{
	{channel: "ticker", asset: allAssets},
	{channel: "candles", asset: allAssets, interval: 5 * time.Minute},
	{channel: "allTrades", asset: allAssets},
	{channel: "orderbook", asset: allAssets},
	{channel: "status", asset: allAssets},
	{channel: "myAccount", asset: allAssets, authenticated: true},
}

// legacyChannels are the Coinbase Pro channels the previous version replaced every subscription for with its defaults
// whenever it loaded a configuration holding one
var legacyChannels = []string{"level2_batch", "matches"}

// previousChannels are the channels the previous version subscribes; it errors generating any other
var previousChannels = []string{"heartbeat", "ticker", "candles", "allTrades", "orderbook", "myAccount", "status", "ticker_batch"}

// previousAssets are the assets the previous version trades; it expands a subscription for any other asset to nothing
var previousAssets = []string{"", allAssets, spotAsset, "futures"}

// pairListAssets are the assets the previous version keeps pair lists for, and so streams an all-asset subscription on,
// in the order that settles a pair both list
var pairListAssets = []string{spotAsset, "futures"}

// savedSubscription holds the saved subscription fields the config loader decodes
type savedSubscription struct {
	Enabled       *bool           `json:"enabled"`
	Channel       string          `json:"channel"`
	Asset         string          `json:"asset"`
	Pairs         string          `json:"pairs"`
	Params        map[string]any  `json:"params"`
	Interval      json.RawMessage `json:"interval"`
	Levels        json.RawMessage `json:"levels"`
	Authenticated *bool           `json:"authenticated"`
}

// savedDefault is a default subscription in the form the config saves it
type savedDefault struct {
	Enabled       bool   `json:"enabled"`
	Channel       string `json:"channel"`
	Asset         string `json:"asset,omitempty"`
	Interval      string `json:"interval,omitempty"`
	Authenticated bool   `json:"authenticated,omitempty"`
}

// Version implements ExchangeVersion for Coinbase's rebuilt websocket
type Version struct{}

// Exchanges returns just Coinbase
func (*Version) Exchanges() []string { return []string{"Coinbase"} }

// UpgradeExchange replaces the previous default subscriptions, or the list the previous config_example.json shipped,
// with the current defaults, which stream every asset, as it does a subscription list holding a legacy Coinbase Pro
// channel, which the previous version replaced with its defaults on load; subscriptions which differ from both are the
// user's choice and are left unchanged. Before the defaults are matched, it changes the enabled product subscriptions
// the current version would refuse, failing every subscription, or would once a gateway pair is enabled: candles
// intervals, product channels saved without an asset, and those saved on all assets with a setting the gateway refuses,
// so the previous defaults or example with a product channel without an asset or pairs added are still replaced
func (*Version) UpgradeExchange(_ context.Context, exchange []byte) ([]byte, error) {
	entries, err := subscriptions(exchange)
	if err != nil || entries == nil {
		return exchange, err
	}
	saved, err := decodeEntries(entries)
	if err != nil {
		return exchange, fmt.Errorf("error decoding Coinbase subscriptions: %w", err)
	}
	generatable, entries, saved, err := keepGeneratable(exchange, entries, saved)
	if err != nil {
		return exchange, err
	}
	if slices.ContainsFunc(saved, func(s savedSubscription) bool { return slices.Contains(legacyChannels, s.Channel) }) {
		return setDefaults(generatable, currentDefaults, nil)
	}
	for _, previous := range [][]defaultSubscription{previousDefaults, previousExample} {
		if inert, ok := matchDefaults(entries, saved, previous); ok {
			return setDefaults(generatable, currentDefaults, inert)
		}
	}
	return generatable, nil
}

// The previous version's channels whose settings the current version restricts: the candles interval, and on the
// gateway the ticker, trades and order book intervals and the order book levels
const (
	tickerChannel    = "ticker"
	candlesChannel   = "candles"
	tradesChannel    = "allTrades"
	orderbookChannel = "orderbook"
)

// productChannels are the previous version's channels that take products
var productChannels = []string{tickerChannel, candlesChannel, tradesChannel, orderbookChannel, "status", "ticker_batch"}

// gatewayIntervalChannels are the previous version's channels the gateway streams at an interval it restricts
var gatewayIntervalChannels = []string{tickerChannel, tradesChannel, orderbookChannel}

// gatewayIntervals are the intervals the gateway takes for gatewayIntervalChannels, as the config loader parses them:
// none, 100 milliseconds, a second and raw
var gatewayIntervals = []time.Duration{0, 100 * time.Millisecond, time.Second, -1}

// gatewayLevels are the order book levels the gateway takes: none, or a grouped book's 1, 10 or 20
var gatewayLevels = []int{0, 1, 10, 20}

// gatewayBookGroups are the price groupings the gateway takes for a grouped book
var gatewayBookGroups = []string{"none", "1", "2", "5", "10", "25", "100", "250"}

// keepGeneratable takes the saved subscriptions, with the entries they were decoded from, and before the defaults are
// matched changes candles intervals and moves or disables enabled product channels saved without an asset, or saved on
// all assets with a setting the gateway refuses. A product channel without an asset but with pairs, which the previous
// version requested whatever their asset, is moved to the asset whose saved available pairs hold its pairs, in an entry
// for each asset; its pairs neither list holds are left in an entry of their own, disabled, as is a product channel
// without an asset or pairs, for which the previous version requested no products. A ticker, trades or order book
// channel on all assets with a setting the gateway refuses, which the previous version streamed on spot and futures,
// ignoring the setting, as Advanced Trade does, is moved to an entry for each of them, or with pairs is split as a
// product channel without an asset is, its pairs neither list holds left disabled on all assets. A valid candles
// interval other than none or five minutes, on spot, futures or all assets, becomes five minutes, the interval the
// previous version gave its candles, as does none on all assets, which the gateway refuses. It returns the
// configuration holding the changed entries, with the entries and the subscriptions they hold
func keepGeneratable(exchange []byte, entries []json.RawMessage, saved []savedSubscription) (updated []byte, kept []json.RawMessage, keptSaved []savedSubscription, err error) {
	var pairAssets map[pairKey]string
	var changed bool
	kept = make([]json.RawMessage, 0, len(entries))
	keptSaved = make([]savedSubscription, 0, len(saved))
	for i := range saved {
		if saved[i].Enabled == nil || !*saved[i].Enabled || !slices.Contains(productChannels, saved[i].Channel) {
			kept, keptSaved = append(kept, entries[i]), append(keptSaved, saved[i])
			continue
		}
		moves, split := []assetPairs{{asset: saved[i].Asset}}, false
		refused := strings.EqualFold(saved[i].Asset, allAssets) && gatewayRefuses(&saved[i])
		switch {
		case (saved[i].Asset == "" || refused) && saved[i].Pairs != "":
			// Read only when needed, so that a configuration without such an entry does not depend on its pair lists
			if pairAssets == nil {
				if pairAssets, err = savedPairAssets(exchange); err != nil {
					return nil, nil, nil, err
				}
			}
			moves = splitPairs(saved[i].Pairs, pairAssets)
			split = len(moves) > 1
		case refused:
			moves = make([]assetPairs, len(pairListAssets))
			for j, a := range pairListAssets {
				moves[j].asset = a
			}
		}
		for _, to := range moves {
			entry, s, err := generatableEntry(entries[i], &saved[i], to, split)
			if err != nil {
				return nil, nil, nil, fmt.Errorf("error updating Coinbase subscription %d: %w", i, err)
			}
			changed = changed || len(moves) > 1 || !bytes.Equal(entry, entries[i])
			kept, keptSaved = append(kept, entry), append(keptSaved, s)
		}
	}
	if !changed {
		return exchange, entries, saved, nil
	}
	list, err := json.Marshal(kept)
	if err == nil {
		updated, err = jsonparser.Set(exchange, list, "features", "subscriptions")
	}
	if err != nil {
		return nil, nil, nil, fmt.Errorf("error updating Coinbase subscriptions: %w", err)
	}
	return updated, kept, keptSaved, nil
}

// assetPairs holds saved pairs, as saved, for one asset; the empty asset holds those neither saved available list holds
type assetPairs struct {
	asset string
	pairs []string
}

// generatableEntry returns a saved product subscription changed for the asset it is given, with the subscription it
// holds: moved there from no asset or all assets, it takes the asset, and the asset's pairs where its pairs were split;
// given no asset, it is disabled, keeping its own; and on spot, futures or all assets, a valid candles interval other
// than none or five minutes becomes five minutes, as does none on all assets
func generatableEntry(entry json.RawMessage, saved *savedSubscription, to assetPairs, split bool) (json.RawMessage, savedSubscription, error) {
	s := *saved
	var err error
	if split {
		s.Pairs = strings.Join(to.pairs, ",")
		var pairs []byte
		if pairs, err = json.Marshal(s.Pairs); err == nil {
			entry, err = jsonparser.Set(entry, pairs, "pairs")
		}
	}
	if err == nil && to.asset != "" && to.asset != s.Asset {
		s.Asset = to.asset
		entry, err = jsonparser.Set(entry, []byte(strconv.Quote(to.asset)), "asset")
	}
	if err != nil {
		return nil, savedSubscription{}, err
	}
	switch interval, ok := parseInterval(s.Interval); {
	case to.asset == "":
		s.Enabled = new(bool)
		entry, err = jsonparser.Set(entry, []byte("false"), "enabled")
	case s.Channel == candlesChannel && ok && interval != 5*time.Minute && (interval != 0 || strings.EqualFold(to.asset, allAssets)) &&
		slices.ContainsFunc(previousAssets, func(a string) bool { return strings.EqualFold(a, to.asset) }):
		s.Interval = []byte(`"5m"`)
		entry, err = jsonparser.Set(entry, s.Interval, "interval")
	}
	if err != nil {
		return nil, savedSubscription{}, err
	}
	return entry, s, nil
}

// gatewayRefuses reports whether the gateway refuses a saved subscription's settings, which a subscription on all
// assets carries to the gateway's assets: a ticker, trades or order book interval other than gatewayIntervals, or order
// book levels other than gatewayLevels, or a grouping other than gatewayBookGroups for levels. A setting the config
// loader refuses is left to it
func gatewayRefuses(s *savedSubscription) bool {
	if !slices.Contains(gatewayIntervalChannels, s.Channel) {
		return false
	}
	if interval, ok := parseInterval(s.Interval); ok && !slices.Contains(gatewayIntervals, interval) {
		return true
	}
	if s.Channel != orderbookChannel {
		return false
	}
	levels, ok := parseLevels(s.Levels)
	if !ok || levels == 0 {
		return false
	}
	return !slices.Contains(gatewayLevels, levels) || !gatewayBookGroup(s.Params["group"])
}

// gatewayBookGroup reports whether the gateway takes a grouped book's group parameter as the config loader decodes it:
// none when unset, or one of gatewayBookGroups as text or a number
func gatewayBookGroup(group any) bool {
	switch g := group.(type) {
	case nil:
		return true
	case string:
		return slices.Contains(gatewayBookGroups, g)
	case float64:
		return slices.Contains(gatewayBookGroups, strconv.FormatFloat(g, 'f', -1, 64))
	default:
		return false
	}
}

// splitPairs splits a saved list of pairs by the asset whose saved available pairs hold each, in the order of
// pairListAssets, and last those neither holds, under no asset, keeping their order within each
func splitPairs(pairs string, pairAssets map[pairKey]string) []assetPairs {
	byAsset := make(map[string][]string)
	for p := range strings.SplitSeq(pairs, ",") {
		var a string
		if k, _, ok := newPairKey(p); ok {
			a = pairAssets[k]
		}
		byAsset[a] = append(byAsset[a], p)
	}
	split := make([]assetPairs, 0, len(byAsset))
	for _, a := range append(slices.Clone(pairListAssets), "") {
		if len(byAsset[a]) != 0 {
			split = append(split, assetPairs{asset: a, pairs: byAsset[a]})
		}
	}
	return split
}

// pairKey is a pair as the config loader compares it: its base and quote currencies, in upper case
type pairKey struct {
	base, quote string
}

// newPairKey returns a saved pair as the config loader reads it, split at the first character whose first byte is
// punctuation, or else after its first three bytes, with the delimiter it splits at, reporting whether the loader reads
// it as a pair
func newPairKey(pair string) (key pairKey, delimiter string, ok bool) {
	if len(pair) < 3 {
		return pairKey{}, "", false
	}
	for i := range pair {
		if unicode.IsPunct(rune(pair[i])) {
			return pairKey{base: strings.ToUpper(pair[:i]), quote: strings.ToUpper(pair[i+1:])}, pair[i : i+1], true
		}
	}
	if strings.Contains(pair, " ") {
		return pairKey{}, "", false
	}
	return pairKey{base: strings.ToUpper(pair[:3]), quote: strings.ToUpper(pair[3:])}, "", true
}

// storePairKey parses a saved store pair as newPairKey does and, for a different configured delimiter, splits the
// saved text at its first occurrence, returning no key when that split fails
func storePairKey(pair, delimiter string) (pairKey, bool) {
	k, read, ok := newPairKey(pair)
	if !ok || delimiter == "" || read == delimiter {
		return k, ok
	}
	base, quote, found := strings.Cut(pair, delimiter)
	if !found {
		return pairKey{}, false
	}
	return pairKey{base: strings.ToUpper(base), quote: strings.ToUpper(quote)}, true
}

// savedPairFormat holds the delimiter of a saved pair format
type savedPairFormat struct {
	Delimiter string `json:"delimiter"`
}

// savedPairStore holds an asset's saved available pairs and the format the config loader reads them in
type savedPairStore struct {
	Available    string           `json:"available"`
	ConfigFormat *savedPairFormat `json:"configFormat"`
}

// savedCurrencyPairs holds the saved pairs of each asset and the format the config loader reads them in by default
type savedCurrencyPairs struct {
	ConfigFormat *savedPairFormat           `json:"configFormat"`
	Pairs        map[string]*savedPairStore `json:"pairs"`
}

// savedPairs holds an exchange's saved currency pairs
type savedPairs struct {
	CurrencyPairs savedCurrencyPairs `json:"currencyPairs"`
}

// savedPairAssets returns the asset whose saved available pairs hold each pair, the first of pairListAssets where both
// do, reading an asset's key in lower case, as asset.New does, and its pairs with storePairKey. An enabled pair missing
// from its asset's available pairs is left out, as the loader removes it from an enabled exchange's enabled pairs
func savedPairAssets(exchange []byte) (map[pairKey]string, error) {
	var saved savedPairs
	if err := json.Unmarshal(exchange, &saved); err != nil {
		return nil, fmt.Errorf("error decoding Coinbase pairs: %w", err)
	}
	pairAssets := make(map[pairKey]string)
	for _, a := range pairListAssets {
		for name, store := range saved.CurrencyPairs.Pairs {
			if store == nil || strings.ToLower(name) != a { //nolint:gocritic // asset.New lower-cases a key, where strings.EqualFold also folds other code points
				continue
			}
			format := cmp.Or(store.ConfigFormat, saved.CurrencyPairs.ConfigFormat, &savedPairFormat{})
			for p := range strings.SplitSeq(store.Available, ",") {
				if k, ok := storePairKey(p, format.Delimiter); ok && pairAssets[k] == "" {
					pairAssets[k] = a
				}
			}
		}
	}
	return pairAssets, nil
}

// DowngradeExchange replaces the current default subscriptions with the previous defaults, and disables the enabled
// subscriptions the previous version cannot generate: a channel it does not subscribe, for an asset it trades. It
// removes any subscription to a legacy Coinbase Pro channel, enabled or not, for which the previous version would
// replace every subscription with its defaults
func (*Version) DowngradeExchange(_ context.Context, exchange []byte) ([]byte, error) {
	entries, err := subscriptions(exchange)
	if err != nil || entries == nil {
		return exchange, err
	}
	saved, err := decodeEntries(entries)
	if err != nil {
		return exchange, fmt.Errorf("error decoding Coinbase subscriptions: %w", err)
	}
	if inert, ok := matchDefaults(entries, saved, currentDefaults); ok {
		return setDefaults(exchange, previousDefaults, inert)
	}
	for i := range saved {
		if saved[i].Enabled == nil || !*saved[i].Enabled || slices.Contains(previousChannels, saved[i].Channel) ||
			!slices.ContainsFunc(previousAssets, func(a string) bool { return strings.EqualFold(a, saved[i].Asset) }) {
			continue
		}
		if exchange, err = jsonparser.Set(exchange, []byte("false"), "features", "subscriptions", "["+strconv.Itoa(i)+"]", "enabled"); err != nil {
			return exchange, fmt.Errorf("error disabling Coinbase subscription %d: %w", i, err)
		}
	}
	// Removing from the end keeps the earlier entries' indices
	for i, s := range slices.Backward(saved) {
		if slices.Contains(legacyChannels, s.Channel) {
			exchange = jsonparser.Delete(exchange, "features", "subscriptions", "["+strconv.Itoa(i)+"]")
		}
	}
	return exchange, nil
}

// subscriptions returns a configuration's saved subscriptions, or none when it holds none
func subscriptions(exchange []byte) ([]json.RawMessage, error) {
	raw, valueType, _, err := jsonparser.Get(exchange, "features", "subscriptions")
	switch {
	case errors.Is(err, jsonparser.KeyPathNotFoundError), err == nil && valueType == jsonparser.Null:
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("error getting Coinbase subscriptions: %w", err)
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return nil, fmt.Errorf("error decoding Coinbase subscriptions: %w", err)
	}
	if entries == nil {
		entries = []json.RawMessage{}
	}
	return entries, nil
}

// decodeEntries decodes each saved subscription, so that a malformed entry is reported whichever defaults are matched
func decodeEntries(entries []json.RawMessage) ([]savedSubscription, error) {
	saved := make([]savedSubscription, len(entries))
	for i, entry := range entries {
		if err := json.Unmarshal(entry, &saved[i]); err != nil {
			return nil, err
		}
	}
	return saved, nil
}

// setDefaults replaces a configuration's subscriptions with a set of defaults, as the config saves them, followed by
// the disabled entries kept
func setDefaults(exchange []byte, defaults []defaultSubscription, keep []json.RawMessage) ([]byte, error) {
	saved := make([]any, 0, len(defaults)+len(keep))
	for i := range defaults {
		d := savedDefault{Enabled: true, Channel: defaults[i].channel, Asset: defaults[i].asset, Authenticated: defaults[i].authenticated}
		if defaults[i].interval != 0 {
			d.Interval = shortInterval(defaults[i].interval)
		}
		saved = append(saved, d)
	}
	for _, entry := range keep {
		saved = append(saved, entry)
	}
	updated, err := json.Marshal(saved)
	if err != nil {
		return exchange, fmt.Errorf("error encoding Coinbase subscriptions: %w", err)
	}
	if exchange, err = jsonparser.Set(exchange, updated, "features", "subscriptions"); err != nil {
		return exchange, fmt.Errorf("error setting Coinbase subscriptions: %w", err)
	}
	return exchange, nil
}

// shortInterval returns a default's interval as the config saves it, such as 5m
func shortInterval(d time.Duration) string {
	s := d.String()
	if strings.HasSuffix(s, "m0s") {
		s = strings.TrimSuffix(s, "0s")
	}
	if strings.HasSuffix(s, "h0m") {
		s = strings.TrimSuffix(s, "0m")
	}
	return s
}

// matchDefaults reports whether each default is resolved to by a different saved subscription holding only the fields
// the defaults use, setting aside the disabled entries no default takes: the config loader drops a disabled
// subscription, so it changes nothing the defaults stream, and it is returned to be kept. An entry is matched to the
// defaults before the rest are set aside, so a disabled entry naming a channel another entry resolves is set aside
// wherever it comes in the list
func matchDefaults(entries []json.RawMessage, saved []savedSubscription, defaults []defaultSubscription) (inert []json.RawMessage, ok bool) {
	matched := make([]bool, len(defaults))
	resolved := make([]bool, len(saved))
	for i := range saved {
		j := slices.IndexFunc(defaults, func(d defaultSubscription) bool {
			return d.channel == saved[i].Channel && strings.EqualFold(d.asset, saved[i].Asset)
		})
		if j != -1 && !matched[j] && defaults[j].matches(&saved[i]) && onlyDefaultFields(entries[i]) {
			matched[j], resolved[i] = true, true
		}
	}
	if slices.Contains(matched, false) {
		return nil, false
	}
	for i := range saved {
		if resolved[i] {
			continue
		}
		if saved[i].Enabled != nil && *saved[i].Enabled {
			return nil, false
		}
		inert = append(inert, entries[i])
	}
	return inert, true
}

// onlyDefaultFields reports whether a saved subscription holds only the fields the defaults use
func onlyDefaultFields(entry json.RawMessage) bool {
	var fields map[string]json.RawMessage
	if json.Unmarshal(entry, &fields) != nil {
		return false
	}
	for key := range fields {
		if !slices.Contains(subscriptionKeys, key) {
			return false
		}
	}
	return true
}

// matches reports whether a saved subscription resolves to the default: explicitly enabled, or disabled where the
// default is, authenticated as the default is, an absent, false or null authenticated field all being unauthenticated,
// without parameters, an absent, null or empty parameters object all being none, with the default's interval as the
// config loader parses it and no levels
func (d *defaultSubscription) matches(s *savedSubscription) bool {
	interval, ok := parseInterval(s.Interval)
	if !ok {
		return false
	}
	levels, ok := parseLevels(s.Levels)
	return ok &&
		s.Enabled != nil && *s.Enabled != d.disabled &&
		(s.Authenticated != nil && *s.Authenticated) == d.authenticated &&
		interval == d.interval &&
		levels == 0 &&
		(len(s.Params) == 0 || reflect.DeepEqual(s.Params, map[string]any{}))
}

// parseLevels returns saved levels as the config loader decodes them, an absent or null field being zero
func parseLevels(raw json.RawMessage) (int, bool) {
	var levels int
	if raw != nil && json.Unmarshal(raw, &levels) != nil {
		return 0, false
	}
	return levels, true
}

// parseInterval returns a saved interval as the config loader parses it: nanoseconds, raw, a duration such as 5m0s, or a
// count of units such as 5min; an absent interval is zero, and null is rejected as the loader rejects it
func parseInterval(raw json.RawMessage) (time.Duration, bool) {
	if raw == nil {
		return 0, true
	}
	if bytes.Equal(raw, []byte("null")) {
		return 0, false
	}
	var nanoseconds int64
	if err := json.Unmarshal(raw, &nanoseconds); err == nil {
		return time.Duration(nanoseconds), true
	}
	var text string
	if err := json.Unmarshal(raw, &text); err != nil {
		return 0, false
	}
	if text == "raw" {
		// The loader's kline.Raw
		return -1, true
	}
	if d, err := time.ParseDuration(text); err == nil {
		return d, true
	}
	split := strings.IndexFunc(text, func(r rune) bool { return r < '0' || r > '9' })
	if split <= 0 {
		return 0, false
	}
	n, err := strconv.ParseInt(text[:split], 10, 64)
	if err != nil {
		return 0, false
	}
	unit := text[split:]
	if unit == "M" {
		// A month, before folding case would make it a minute
		unit = "month"
	}
	var scale time.Duration
	switch strings.ToLower(unit) {
	case "s", "sec", "secs", "second", "seconds":
		scale = time.Second
	case "m", "min", "mins", "minute", "minutes":
		scale = time.Minute
	case "h", "hr", "hrs", "hour", "hours":
		scale = time.Hour
	case "d", "day", "days":
		scale = 24 * time.Hour
	case "w", "wk", "wks", "week", "weeks":
		scale = 7 * 24 * time.Hour
	case "mo", "month", "months":
		scale = 30 * 24 * time.Hour
	default:
		return 0, false
	}
	if n > math.MaxInt64/int64(scale) {
		return 0, false
	}
	return time.Duration(n) * scale, true
}
