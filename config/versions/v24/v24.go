// Package v24 adds OKX's block tickers, public block trades, public structure block trades and spread trades channels
// to its default websocket subscriptions; the previous version subscribed to them whatever its subscriptions held,
// while OKX now subscribes only to its configured subscriptions. The previous version likewise subscribed to enabled
// spreads' public trades, order books, tickers and orders, which the defaults' entries for all assets cover, so
// customised subscriptions gain an entry for each of these channels they have none for.
package v24

import (
	"bytes"
	"context"
	"encoding/json" //nolint:depguard // Used instead of gct encoding/json so that we can ensure consistent library functionality between versions
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/buger/jsonparser"
)

// subscriptionKeys are the saved subscription fields the defaults use, in lower case; an entry with any other field is
// customised
var subscriptionKeys = []string{"enabled", "channel", "asset", "interval", "authenticated"}

// defaultSubscription is an enabled default subscription, none of which has an interval
type defaultSubscription struct {
	channel       string
	asset         string
	authenticated bool
}

// previousDefaults are the v23 default subscriptions
var previousDefaults = []defaultSubscription{
	{channel: "allTrades", asset: "all"},
	{channel: "orderbook", asset: "all"},
	{channel: "ticker", asset: "all"},
	{channel: "myOrders", asset: "all", authenticated: true},
	{channel: "myAccount", authenticated: true},
}

// currentDefaults are the v24 default subscriptions, which add perpetual swap block tickers and trades, public
// structure block trades and the account's spread trades
var currentDefaults = slices.Concat(previousDefaults, []defaultSubscription{
	{channel: "block-tickers", asset: "perpetualswap"},
	{channel: "public-block-trades", asset: "perpetualswap"},
	{channel: "public-struc-block-trades"},
	{channel: "sprd-trades", asset: "spread", authenticated: true},
})

// spreadSubscriptions are the subscriptions customised subscriptions can gain, each with OKX's own names for its
// channel, as a saved entry may use one of those, such as that of a chosen order book depth
var spreadSubscriptions = []struct {
	defaultSubscription
	exchangeChannels []string
}{
	{defaultSubscription{channel: "allTrades", asset: "spread"}, []string{"sprd-public-trades"}},
	{defaultSubscription{channel: "orderbook", asset: "spread"}, []string{"sprd-books5", "sprd-books-l2-tbt", "sprd-bbo-tbt"}},
	{defaultSubscription{channel: "ticker", asset: "spread"}, []string{"sprd-tickers"}},
	{defaultSubscription{channel: "myOrders", asset: "spread", authenticated: true}, []string{"sprd-orders"}},
}

// intervalUnits are the units, in lower case, by which the config loader scales the count of a saved interval which is
// not a Go duration
var intervalUnits = map[string]time.Duration{
	"s": time.Second, "sec": time.Second, "secs": time.Second, "second": time.Second, "seconds": time.Second,
	"m": time.Minute, "min": time.Minute, "mins": time.Minute, "minute": time.Minute, "minutes": time.Minute,
	"h": time.Hour, "hr": time.Hour, "hrs": time.Hour, "hour": time.Hour, "hours": time.Hour,
	"d": 24 * time.Hour, "day": 24 * time.Hour, "days": 24 * time.Hour,
	"w": 7 * 24 * time.Hour, "wk": 7 * 24 * time.Hour, "wks": 7 * 24 * time.Hour, "week": 7 * 24 * time.Hour, "weeks": 7 * 24 * time.Hour,
	"mo": 30 * 24 * time.Hour, "month": 30 * 24 * time.Hour, "months": 30 * 24 * time.Hour,
}

// savedSubscription holds the saved subscription fields the config loader decodes, in types which decode a null field
// as the loader's do: a null boolean is false, and a null asset is none
type savedSubscription struct {
	Enabled       bool            `json:"enabled"`
	Channel       string          `json:"channel"`
	Asset         *string         `json:"asset"`
	Interval      json.RawMessage `json:"interval"`
	Authenticated bool            `json:"authenticated"`
}

// Version implements ExchangeVersion for OKX's default subscriptions
type Version struct{}

// Exchanges returns just OKX
func (*Version) Exchanges() []string { return []string{"Okx"} }

// UpgradeExchange replaces the previous default subscriptions with the current defaults; subscriptions which differ
// from the previous defaults are the user's choice and are kept as they are, beside any spread subscriptions they lack
func (*Version) UpgradeExchange(_ context.Context, exchange []byte) ([]byte, error) {
	upgraded, err := replaceSubscriptions(exchange, previousDefaults, currentDefaults)
	if err != nil {
		return exchange, err
	}
	return addSpreadSubscriptions(upgraded)
}

// DowngradeExchange replaces the current default subscriptions with the previous defaults. Customised subscriptions are
// left unchanged, added channels included: the previous version subscribes to those on its business connection whatever
// its subscriptions hold, so a configured copy costs at most a rejection reported from the public connection, while
// disabling it would lose it on upgrading again. The previous version skips the entries for spreads
func (*Version) DowngradeExchange(_ context.Context, exchange []byte) ([]byte, error) {
	return replaceSubscriptions(exchange, currentDefaults, previousDefaults)
}

// replaceSubscriptions replaces saved subscriptions which match one set of defaults, in any order, with another
func replaceSubscriptions(exchange []byte, from, to []defaultSubscription) ([]byte, error) {
	raw, valueType, _, err := jsonparser.Get(exchange, "features", "subscriptions")
	switch {
	case errors.Is(err, jsonparser.KeyPathNotFoundError), err == nil && valueType == jsonparser.Null:
		return exchange, nil
	case err != nil:
		return exchange, fmt.Errorf("error getting OKX subscriptions: %w", err)
	}
	var entries []json.RawMessage
	if err := json.Unmarshal(raw, &entries); err != nil {
		return exchange, fmt.Errorf("error decoding OKX subscriptions: %w", err)
	}
	matched, err := matchDefaults(entries, from)
	if err != nil {
		return exchange, fmt.Errorf("error decoding OKX subscriptions: %w", err)
	}
	if !matched {
		return exchange, nil
	}
	return jsonparser.Set(exchange, savedSubscriptions(to), "features", "subscriptions")
}

// addSpreadSubscriptions adds, after the saved subscriptions, each spread subscription they have no entry for. An entry
// for spreads or for all assets, enabled or not and whatever pairs it names, is the user's choice, and an empty list
// takes the defaults
func addSpreadSubscriptions(exchange []byte) ([]byte, error) {
	raw, _, _, err := jsonparser.Get(exchange, "features", "subscriptions")
	switch {
	case errors.Is(err, jsonparser.KeyPathNotFoundError):
		return exchange, nil
	case err != nil:
		return exchange, fmt.Errorf("error getting OKX subscriptions: %w", err)
	}
	var saved []savedSubscription
	if err := json.Unmarshal(raw, &saved); err != nil {
		return exchange, fmt.Errorf("error decoding OKX subscriptions: %w", err)
	}
	if len(saved) == 0 {
		return exchange, nil
	}
	var missing []defaultSubscription
	for _, spread := range spreadSubscriptions {
		if !slices.ContainsFunc(saved, func(s savedSubscription) bool {
			return s.Asset != nil && slices.Contains([]string{"all", spread.asset}, normaliseAsset(*s.Asset)) &&
				(s.Channel == spread.channel || slices.Contains(spread.exchangeChannels, s.Channel))
		}) {
			missing = append(missing, spread.defaultSubscription)
		}
	}
	if len(missing) == 0 {
		return exchange, nil
	}
	entries := bytes.TrimSpace(bytes.TrimSuffix(raw, []byte("]")))
	added := bytes.TrimPrefix(savedSubscriptions(missing), []byte("["))
	return jsonparser.Set(exchange, slices.Concat(entries, []byte(","), added), "features", "subscriptions")
}

// savedSubscriptions returns default subscriptions as the config saves them, each enabled; no default's channel or
// asset needs escaping
func savedSubscriptions(defaults []defaultSubscription) []byte {
	entries := make([]string, len(defaults))
	for i := range defaults {
		entry := `{"enabled":true,"channel":"` + defaults[i].channel + `"`
		if defaults[i].asset != "" {
			entry += `,"asset":"` + defaults[i].asset + `"`
		}
		if defaults[i].authenticated {
			entry += `,"authenticated":true`
		}
		entries[i] = entry + "}"
	}
	return []byte("[" + strings.Join(entries, ",") + "]")
}

// matchDefaults reports whether each saved subscription resolves to a different one of the defaults, matching channels
// exactly as the exchange reads them; an entry with a field the defaults lack, a field repeated in any case or a field
// name beyond ASCII is customised
// Every entry is decoded first, so that a malformed entry is reported whichever defaults are matched
func matchDefaults(entries []json.RawMessage, defaults []defaultSubscription) (bool, error) {
	saved := make([]savedSubscription, len(entries))
	var customised bool
	for i, entry := range entries {
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(entry, &fields); err != nil {
			return false, err
		}
		// The loader reads a field name in any case, but its JSON libraries fold letters beyond ASCII differently, one
		// reading ſ as s and the other İ as i, so only a name in ASCII is read alike by both
		names := make(map[string]bool, len(fields))
		for key := range fields {
			name := strings.ToLower(key)
			beyondASCII := strings.ContainsFunc(key, func(r rune) bool { return r >= utf8.RuneSelf })
			if beyondASCII || !slices.Contains(subscriptionKeys, name) {
				customised = true
			}
			names[name] = true
		}
		// The loader decodes each occurrence of a repeated field, so one the last hides can still fail the config
		var given int
		_ = jsonparser.ObjectEach(entry, func([]byte, []byte, jsonparser.ValueType, int) error {
			given++
			return nil
		})
		if given != len(names) {
			customised = true
		}
		if err := json.Unmarshal(entry, &saved[i]); err != nil {
			return false, err
		}
	}
	if customised || len(saved) != len(defaults) {
		return false, nil
	}
	matched := make([]bool, len(defaults))
	for i := range saved {
		j := slices.IndexFunc(defaults, func(d defaultSubscription) bool { return d.channel == saved[i].Channel })
		if j == -1 || matched[j] || !defaults[j].matches(&saved[i]) {
			return false, nil
		}
		matched[j] = true
	}
	return true, nil
}

// matches reports whether a saved subscription resolves to the default as the config loader reads it: assets in any
// case or alias, an absent, false or null authenticated field as false, and an absent or zero interval as none
func (d *defaultSubscription) matches(s *savedSubscription) bool {
	interval, ok := parseInterval(s.Interval)
	var a string
	if s.Asset != nil {
		a = *s.Asset
	}
	return ok && interval == 0 &&
		s.Enabled &&
		normaliseAsset(a) == d.asset &&
		s.Authenticated == d.authenticated
}

// normaliseAsset returns a saved asset as the config loader parses it: in any case, with swap naming a perpetual swap
// and option naming options; an absent or null asset is none
func normaliseAsset(a string) string {
	switch a = strings.ToLower(a); a {
	case "swap":
		return "perpetualswap"
	case "option":
		return "options"
	}
	return a
}

// parseInterval returns a saved interval as the config loader parses it: an integer as nanoseconds, or a string holding
// raw, a duration such as "100ms", or a count with a unit Go's durations lack, such as "1d" or "2M" for months; an
// absent interval is zero, and anything else, null included, is rejected as the loader rejects it
func parseInterval(raw json.RawMessage) (time.Duration, bool) {
	if raw == nil {
		return 0, true
	}
	if n, err := strconv.ParseInt(string(raw), 10, 64); err == nil {
		return time.Duration(n), true
	}
	// The loader trims the quotes from the saved text without unescaping it
	s := string(bytes.Trim(raw, `"`))
	if s == "raw" {
		return -1, true
	}
	if d, err := time.ParseDuration(s); err == nil {
		return d, true
	}
	split := strings.IndexFunc(s, func(r rune) bool { return r < '0' || r > '9' })
	if split <= 0 {
		return 0, false
	}
	n, err := strconv.ParseInt(s[:split], 10, 64)
	if err != nil {
		return 0, false
	}
	unit := s[split:]
	if unit == "M" {
		unit = "month"
	}
	scale, ok := intervalUnits[strings.ToLower(unit)]
	if !ok || n > math.MaxInt64/int64(scale) {
		return 0, false
	}
	return time.Duration(n) * scale, true
}
