// Package v25 migrates Bybit's candle subscriptions from the seven hour interval, which used to stand for Bybit's
// twelve hour candles.
package v25

import (
	"context"
	"encoding/json" //nolint:depguard // Used instead of gct encoding/json so that we can ensure consistent library functionality between versions
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/buger/jsonparser"
)

// Version implements ExchangeVersion for the interval of Bybit's twelve hour candles
type Version struct{}

// Exchanges returns just Bybit
func (*Version) Exchanges() []string { return []string{"Bybit"} }

// UpgradeExchange changes the interval of seven hour candle subscriptions to twelve hours, the candles that they used
// to get. Bybit has no seven hour candles
func (*Version) UpgradeExchange(_ context.Context, exchange []byte) ([]byte, error) {
	return replaceCandleInterval(exchange, 7*time.Hour, "12h")
}

// DowngradeExchange changes the interval of twelve hour candle subscriptions to seven hours, for versions that take
// that for Bybit's twelve hour candles. There, an enabled spot one at twelve hours can keep all of Bybit's streams down
func (*Version) DowngradeExchange(_ context.Context, exchange []byte) ([]byte, error) {
	return replaceCandleInterval(exchange, 12*time.Hour, "7h")
}

// replaceCandleInterval replaces one interval with another in the candle subscriptions for every asset, disabled ones
// too, as the interval means the same in them all
func replaceCandleInterval(exchange []byte, from time.Duration, to string) ([]byte, error) {
	raw, valueType, _, err := jsonparser.Get(exchange, "features", "subscriptions")
	switch {
	case errors.Is(err, jsonparser.KeyPathNotFoundError), err == nil && valueType == jsonparser.Null:
		return exchange, nil
	case err != nil:
		return exchange, fmt.Errorf("error getting subscriptions: %w", err)
	}
	var subscriptions []struct {
		Channel  string          `json:"channel"`
		Interval json.RawMessage `json:"interval"`
	}
	if err := json.Unmarshal(raw, &subscriptions); err != nil {
		return exchange, fmt.Errorf("error decoding subscriptions: %w", err)
	}
	for i := 0; i < len(subscriptions) && err == nil; i++ {
		if s := subscriptions[i]; (s.Channel == "candles" || s.Channel == "kline") && parseInterval(s.Interval) == from {
			exchange, err = jsonparser.Set(exchange, []byte(strconv.Quote(to)), "features", "subscriptions", "["+strconv.Itoa(i)+"]", "interval")
		}
	}
	return exchange, err
}

// parseInterval returns a saved interval as the config loader reads it: a number of nanoseconds, a Go duration such as
// "7h0m0s" or a count of a unit in any case, such as "7Hours". It returns zero for any other, such as the loader's days,
// weeks and months, a bare M included, since seven and twelve hours are no whole number of them
func parseInterval(raw json.RawMessage) time.Duration {
	if nanoseconds, err := strconv.ParseInt(string(raw), 10, 64); err == nil {
		return time.Duration(nanoseconds)
	}
	text := strings.Trim(string(raw), `"`)
	unit := strings.TrimLeft(text, "0123456789")
	switch strings.ToLower(unit) {
	case "h", "hr", "hrs", "hour", "hours", "min", "mins", "minute", "minutes", "s", "sec", "secs", "second", "seconds":
		text = strings.TrimSuffix(text, unit) + strings.ToLower(unit[:1])
	}
	interval, _ := time.ParseDuration(text)
	return interval
}
