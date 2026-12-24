package coinbase

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
)

func TestDerivativesChannelName(t *testing.T) {
	t.Parallel()
	for channel, exp := range map[string]string{
		subscription.TickerChannel:    ChannelDerivativesTicker,
		subscription.OrderbookChannel: ChannelDerivativesBook,
		subscription.AllTradesChannel: ChannelDerivativesTrades,
		subscription.CandlesChannel:   ChannelDerivativesChartTrades,
		subscription.MyOrdersChannel:  ChannelDerivativesUserOrders,
		subscription.MyTradesChannel:  ChannelDerivativesUserTrades,
		ChannelDerivativesQuote:       ChannelDerivativesQuote,
	} {
		t.Run(subtestName(channel), func(t *testing.T) {
			t.Parallel()
			name, err := derivativesChannelName(&subscription.Subscription{Channel: channel})
			require.NoErrorf(t, err, "derivativesChannelName must not error for %s", channel)
			assert.Equalf(t, exp, name, "derivativesChannelName should name %s's gateway channel", channel)
		})
	}
	for _, channel := range []string{subscription.MyAccountChannel, ChannelStatus, "nonsense"} {
		t.Run(subtestName(channel), func(t *testing.T) {
			t.Parallel()
			_, err := derivativesChannelName(&subscription.Subscription{Channel: channel})
			assert.ErrorIsf(t, err, subscription.ErrNotSupported, "derivativesChannelName should error for %s, which the gateway does not serve", channel)
		})
	}
}

func TestQualifyDerivativesInstrumentChannel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		s    *subscription.Subscription
		exp  string
		err  error
	}{
		{name: "ticker", s: &subscription.Subscription{Channel: subscription.TickerChannel}, exp: "ticker.BTC_USDC-PERPETUAL.100ms"},
		{name: "aggregated ticker", s: &subscription.Subscription{Channel: subscription.TickerChannel, Interval: kline.ThousandMilliseconds}, exp: "ticker.BTC_USDC-PERPETUAL.agg2"},
		{name: "raw book", s: &subscription.Subscription{Channel: subscription.OrderbookChannel, Interval: kline.Raw}, exp: "book.BTC_USDC-PERPETUAL.raw"},
		{name: "grouped book", s: &subscription.Subscription{Channel: subscription.OrderbookChannel, Levels: 10, Params: map[string]any{"group": 5.0}}, exp: "book.BTC_USDC-PERPETUAL.5.10.100ms"},
		{name: "ungrouped book of 20 levels", s: &subscription.Subscription{Channel: subscription.OrderbookChannel, Levels: 20}, exp: "book.BTC_USDC-PERPETUAL.none.20.100ms"},
		{name: "book of 5 levels", s: &subscription.Subscription{Channel: subscription.OrderbookChannel, Levels: 5}, err: subscription.ErrInvalidLevel},
		{name: "book of an unsupported group", s: &subscription.Subscription{Channel: subscription.OrderbookChannel, Levels: 10, Params: map[string]any{"group": "3"}}, err: errDerivativesChannelParameter},
		{name: "five minute candles", s: &subscription.Subscription{Channel: subscription.CandlesChannel, Interval: kline.FiveMin}, exp: "chart.trades.BTC_USDC-PERPETUAL.5"},
		{name: "candles without an interval", s: &subscription.Subscription{Channel: subscription.CandlesChannel}, err: kline.ErrUnsupportedInterval},
		{name: "two hour candles", s: &subscription.Subscription{Channel: subscription.CandlesChannel, Interval: kline.TwoHour}, exp: "chart.trades.BTC_USDC-PERPETUAL.120"},
		// The gateway aligns these candles to its 08:00 UTC daily settlement
		{name: "three hour candles", s: &subscription.Subscription{Channel: subscription.CandlesChannel, Interval: kline.ThreeHour}, err: kline.ErrUnsupportedInterval},
		{name: "six hour candles", s: &subscription.Subscription{Channel: subscription.CandlesChannel, Interval: kline.SixHour}, err: kline.ErrUnsupportedInterval},
		{name: "twelve hour candles", s: &subscription.Subscription{Channel: subscription.CandlesChannel, Interval: kline.TwelveHour}, err: kline.ErrUnsupportedInterval},
		{name: "daily candles", s: &subscription.Subscription{Channel: subscription.CandlesChannel, Interval: kline.OneDay}, err: kline.ErrUnsupportedInterval},
		{name: "quote", s: &subscription.Subscription{Channel: ChannelDerivativesQuote, Interval: kline.OneDay}, exp: "quote.BTC_USDC-PERPETUAL"},
		{name: "one minute ticker", s: &subscription.Subscription{Channel: subscription.TickerChannel, Interval: kline.OneMin}, err: kline.ErrUnsupportedInterval},
		{name: "orders without authentication", s: &subscription.Subscription{Channel: subscription.MyOrdersChannel}, err: errDerivativesChannelNeedsAuth},
		{name: "authenticated raw orders", s: &subscription.Subscription{Channel: subscription.MyOrdersChannel, Authenticated: true, Interval: kline.Raw}, exp: "user.orders.BTC_USDC-PERPETUAL.raw"},
		{name: "unsupported channel", s: &subscription.Subscription{Channel: "nonsense"}, err: subscription.ErrNotSupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			qualified, err := qualifyDerivativesInstrumentChannel(tc.s, testUSDCPerpetual)
			if tc.err != nil {
				assert.ErrorIsf(t, err, tc.err, "qualifyDerivativesInstrumentChannel should error for %s", tc.s.Channel)
				return
			}
			require.NoErrorf(t, err, "qualifyDerivativesInstrumentChannel must not error for %s", tc.s.Channel)
			assert.Equalf(t, tc.exp, qualified, "qualifyDerivativesInstrumentChannel should qualify %s", tc.s.Channel)
		})
	}
}

func TestQualifyDerivativesChannel(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		s    *subscription.Subscription
		exp  string
		err  error
	}{
		{name: "platform state", s: &subscription.Subscription{Channel: ChannelDerivativesPlatformState}, exp: "platform_state"},
		{name: "all trades", s: &subscription.Subscription{Channel: subscription.AllTradesChannel}, exp: "trades.any.any.100ms"},
		{name: "trades of a kind and currency", s: &subscription.Subscription{Channel: subscription.AllTradesChannel, Params: map[string]any{"kind": "future", "currency": "usdc"}}, exp: "trades.future.USDC.100ms"},
		{name: "trades of a dotted kind", s: &subscription.Subscription{Channel: subscription.AllTradesChannel, Params: map[string]any{"kind": "future.option"}}, err: errDerivativesChannelParameter},
		{name: "trades of a numeric currency", s: &subscription.Subscription{Channel: subscription.AllTradesChannel, Params: map[string]any{"currency": 1}}, err: errDerivativesChannelParameter},
		{name: "ticker without an instrument", s: &subscription.Subscription{Channel: subscription.TickerChannel}, err: errDerivativesChannelNeedsInstrument},
		{name: "price index", s: &subscription.Subscription{Channel: ChannelDerivativesPriceIndex, Params: map[string]any{"index_name": "btc_usd"}}, exp: "deribit_price_index.btc_usd"},
		{name: "price index without its name", s: &subscription.Subscription{Channel: ChannelDerivativesPriceIndex}, err: errDerivativesChannelParameter},
		{name: "portfolio of a currency code", s: &subscription.Subscription{Channel: ChannelDerivativesUserPortfolio, Authenticated: true, Params: map[string]any{"currency": currency.USDC}}, exp: "user.portfolio.USDC"},
		{name: "portfolio of any currency", s: &subscription.Subscription{Channel: ChannelDerivativesUserPortfolio, Authenticated: true, Params: map[string]any{"currency": "ANY"}}, exp: "user.portfolio.any"},
		{name: "portfolio of a dotted currency", s: &subscription.Subscription{Channel: ChannelDerivativesUserPortfolio, Authenticated: true, Params: map[string]any{"currency": "U.SD"}}, err: errDerivativesChannelParameter},
		{name: "portfolio without authentication", s: &subscription.Subscription{Channel: ChannelDerivativesUserPortfolio}, err: errDerivativesChannelNeedsAuth},
		{name: "authenticated raw trades", s: &subscription.Subscription{Channel: subscription.MyTradesChannel, Authenticated: true, Interval: kline.Raw}, exp: "user.trades.any.any.raw"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			qualified, err := qualifyDerivativesChannel(tc.s)
			if tc.err != nil {
				assert.ErrorIsf(t, err, tc.err, "qualifyDerivativesChannel should error for %s", tc.s.Channel)
				return
			}
			require.NoErrorf(t, err, "qualifyDerivativesChannel must not error for %s", tc.s.Channel)
			assert.Equalf(t, tc.exp, qualified, "qualifyDerivativesChannel should qualify %s", tc.s.Channel)
		})
	}
}

func TestDerivativesBookGroup(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		value any
		exp   string
	}{
		{"unset", nil, "none"},
		{"string", "250", "250"},
		{"float", 10.0, "10"},
		{"integer", 25, "25"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			group, err := derivativesBookGroup(map[string]any{"group": tc.value})
			require.NoErrorf(t, err, "derivativesBookGroup must not error for %v", tc.value)
			assert.Equalf(t, tc.exp, group, "derivativesBookGroup should name group %v", tc.value)
		})
	}
	for name, value := range map[string]any{"unsupported group": "3", "boolean": true, "a nil pointer": (*string)(nil)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := derivativesBookGroup(map[string]any{"group": value})
			assert.ErrorIsf(t, err, errDerivativesChannelParameter, "derivativesBookGroup should error for %v", value)
		})
	}
}

func TestDerivativesChannelParameter(t *testing.T) {
	t.Parallel()
	value, err := derivativesChannelParameter(nil, "kind", derivativesChannelAny)
	require.NoError(t, err, "derivativesChannelParameter must not error for an unset parameter with a default")
	assert.Equal(t, derivativesChannelAny, value, "derivativesChannelParameter should return the default for an unset parameter")
	_, err = derivativesChannelParameter(nil, "index_name", "")
	assert.ErrorIs(t, err, errDerivativesChannelParameter, "derivativesChannelParameter should error for an unset required parameter")
	_, err = derivativesChannelParameter(map[string]any{"kind": ""}, "kind", derivativesChannelAny)
	assert.ErrorIs(t, err, errDerivativesChannelParameter, "derivativesChannelParameter should error for an empty parameter")
	_, err = derivativesChannelParameter(map[string]any{"kind": 1}, "kind", derivativesChannelAny)
	assert.ErrorIs(t, err, errDerivativesChannelParameter, "derivativesChannelParameter should error for a parameter that is not a string")
	t.Run("a nil pointer", func(t *testing.T) {
		t.Parallel()
		_, err := derivativesChannelParameter(map[string]any{"kind": (*string)(nil)}, "kind", derivativesChannelAny)
		assert.ErrorIs(t, err, errDerivativesChannelParameter, "derivativesChannelParameter should error for a nil pointer")
	})
}

func TestDerivativesChannelCurrency(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		value any
		exp   string
	}{
		{"unset", nil, derivativesChannelAny},
		{"mixed case any", "Any", derivativesChannelAny},
		{"lower case", "btc", "BTC"},
		{"currency code", currency.ETH, "ETH"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ccy, err := derivativesChannelCurrency(map[string]any{"currency": tc.value})
			require.NoErrorf(t, err, "derivativesChannelCurrency must not error for %v", tc.value)
			assert.Equalf(t, tc.exp, ccy, "derivativesChannelCurrency should name currency %v", tc.value)
		})
	}
	for name, value := range map[string]any{"empty": "", "dotted": "B.TC", "float": 1.5, "a nil pointer": (*string)(nil)} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := derivativesChannelCurrency(map[string]any{"currency": value})
			assert.ErrorIsf(t, err, errDerivativesChannelParameter, "derivativesChannelCurrency should error for %v", value)
		})
	}
}

func TestValidateDerivativesSubscription(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		s    *subscription.Subscription
		exp  string
		err  error
	}{
		{name: "a standard channel", s: &subscription.Subscription{Channel: subscription.TickerChannel}, exp: ChannelDerivativesTicker},
		{name: "a gateway channel", s: &subscription.Subscription{Channel: ChannelDerivativesPlatformState}, exp: ChannelDerivativesPlatformState},
		{name: "an authenticated private channel", s: &subscription.Subscription{Channel: subscription.MyOrdersChannel, Authenticated: true}, exp: ChannelDerivativesUserOrders},
		{name: "a private channel without authentication", s: &subscription.Subscription{Channel: subscription.MyOrdersChannel}, err: errDerivativesChannelNeedsAuth},
		{name: "a private channel without an instrument or authentication", s: &subscription.Subscription{Channel: ChannelDerivativesUserLock}, err: errDerivativesChannelNeedsAuth},
		{name: "a public channel of an instrument's kind and currency", s: &subscription.Subscription{Channel: subscription.AllTradesChannel}, exp: ChannelDerivativesTrades},
		{name: "an authenticated public channel", s: &subscription.Subscription{Channel: subscription.AllTradesChannel, Authenticated: true}, exp: ChannelDerivativesTrades},
		{name: "a channel the gateway does not serve", s: &subscription.Subscription{Channel: ChannelStatus}, err: subscription.ErrNotSupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			name, channel, err := validateDerivativesSubscription(tc.s)
			require.ErrorIsf(t, err, tc.err, "validateDerivativesSubscription must refuse only a channel that cannot be subscribed to, given %s", tc.name)
			assert.Equalf(t, tc.exp, name, "validateDerivativesSubscription should name the gateway channel of %s", tc.name)
			assert.Equalf(t, derivativesChannels[tc.exp], channel, "validateDerivativesSubscription should describe %s", tc.name)
		})
	}
}

func TestAppendDerivativesInterval(t *testing.T) {
	t.Parallel()
	intervalChannel, resolutionChannel := derivativesChannel{interval: true}, derivativesChannel{resolution: true}
	for _, tc := range []struct {
		name     string
		channel  derivativesChannel
		interval kline.Interval
		exp      string
		err      error
	}{
		{name: "an unset interval", channel: intervalChannel, exp: "channel.100ms"},
		{name: "100 milliseconds", channel: intervalChannel, interval: kline.HundredMilliseconds, exp: "channel.100ms"},
		{name: "a second", channel: intervalChannel, interval: kline.ThousandMilliseconds, exp: "channel.agg2"},
		{name: "each event", channel: intervalChannel, interval: kline.Raw, exp: "channel.raw"},
		{name: "a minute", channel: intervalChannel, interval: kline.OneMin, err: kline.ErrUnsupportedInterval},
		{name: "one minute candles", channel: resolutionChannel, interval: kline.OneMin, exp: "channel.1"},
		{name: "two hour candles", channel: resolutionChannel, interval: kline.TwoHour, exp: "channel.120"},
		{name: "candles without an interval", channel: resolutionChannel, err: kline.ErrUnsupportedInterval},
		// The gateway aligns these candles to its 08:00 UTC daily settlement
		{name: "three hour candles", channel: resolutionChannel, interval: kline.ThreeHour, err: kline.ErrUnsupportedInterval},
		{name: "six hour candles", channel: resolutionChannel, interval: kline.SixHour, err: kline.ErrUnsupportedInterval},
		{name: "twelve hour candles", channel: resolutionChannel, interval: kline.TwelveHour, err: kline.ErrUnsupportedInterval},
		{name: "daily candles", channel: resolutionChannel, interval: kline.OneDay, err: kline.ErrUnsupportedInterval},
		{name: "a channel taking no interval", interval: kline.OneMin, exp: "channel"},
		{name: "a channel of an instrument's kind and currency", channel: derivativesChannel{kindCurrency: true}, exp: "channel"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			qualified, err := appendDerivativesInterval("channel", &subscription.Subscription{Interval: tc.interval}, &tc.channel)
			require.ErrorIsf(t, err, tc.err, "appendDerivativesInterval must refuse only an interval the channel does not take, or candles that are not aligned to the UTC day, given %s", tc.name)
			assert.Equalf(t, tc.exp, qualified, "appendDerivativesInterval should qualify a channel for %s", tc.name)
		})
	}
}

func TestDerivativesResolutionInterval(t *testing.T) {
	t.Parallel()
	for resolution, exp := range map[string]kline.Interval{"1": kline.OneMin, "60": kline.OneHour, "720": kline.TwelveHour, "1D": kline.OneDay} {
		t.Run(subtestName(resolution), func(t *testing.T) {
			t.Parallel()
			interval, err := derivativesResolutionInterval(resolution)
			require.NoErrorf(t, err, "derivativesResolutionInterval must not error for %s", resolution)
			assert.Equalf(t, exp, interval, "derivativesResolutionInterval should return resolution %s's interval", resolution)
		})
	}
	_, err := derivativesResolutionInterval("1W")
	assert.ErrorIs(t, err, kline.ErrInvalidInterval, "derivativesResolutionInterval should error for a resolution that is not minutes")
	_, err = derivativesResolutionInterval("7")
	assert.ErrorIs(t, err, kline.ErrUnsupportedInterval, "derivativesResolutionInterval should error for a resolution chart.trades does not serve")
}

func TestDerivativesInstrumentPair(t *testing.T) {
	t.Parallel()
	for instrument, exp := range map[string]struct {
		a    asset.Item
		pair currency.Pair
	}{
		"BTC_USDC-PERPETUAL": {asset.USDCMarginedFutures, testUSDCPerpetual},
		"BTC-PERPETUAL":      {asset.CoinMarginedFutures, testCoinPerpetual},
	} {
		t.Run(subtestName(instrument), func(t *testing.T) {
			t.Parallel()
			a, pair, err := derivativesInstrumentPair(instrument)
			require.NoErrorf(t, err, "derivativesInstrumentPair must not error for %s", instrument)
			assert.Equalf(t, exp.a, a, "derivativesInstrumentPair should return %s's asset", instrument)
			assert.Equalf(t, exp.pair, pair, "derivativesInstrumentPair should return %s's pair", instrument)
			assert.Equalf(t, instrument, pair.String(), "%s's pair should format as its instrument name", instrument)
		})
	}
	for _, instrument := range []string{"BTC-26DEC26", "BTC_USDC", "BTC-27NOV26-60000-C", "_USDC-PERPETUAL", "-PERPETUAL", "BTC_ETH_USDC-PERPETUAL", ""} {
		t.Run(subtestName(instrument), func(t *testing.T) {
			t.Parallel()
			_, _, err := derivativesInstrumentPair(instrument)
			assert.ErrorIsf(t, err, errDerivativesUnknownInstrument, "derivativesInstrumentPair should error for %q, which no asset trades", instrument)
		})
	}
}

func TestDerivativesNotificationChannel(t *testing.T) {
	t.Parallel()
	for channel, exp := range map[string]string{
		"book.BTC-PERPETUAL.100ms":                    ChannelDerivativesBook,
		"user.isolated.orders.SOL_USDC-PERPETUAL.raw": ChannelDerivativesUserIsolatedOrders,
		"user.orders.BTC-PERPETUAL.raw":               ChannelDerivativesUserOrders,
		"platform_state.public_methods_state":         ChannelDerivativesPublicMethodsState,
		"platform_state":                              ChannelDerivativesPlatformState,
		"user.trailing_orders.trigger_price.ETH":      ChannelDerivativesUserTrailingOrdersTriggerPrice,
		"nonsense.BTC-PERPETUAL":                      "",
	} {
		t.Run(subtestName(channel), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, derivativesNotificationChannel(channel), "derivativesNotificationChannel should name %s's channel", channel)
		})
	}
}

func TestDerivativesChannelOf(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		s       *subscription.Subscription
		ok      bool
		private bool
	}{
		{"coin margined ticker", &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.CoinMarginedFutures}, true, false},
		{"USDC margined orders", &subscription.Subscription{Channel: subscription.MyOrdersChannel, Asset: asset.USDCMarginedFutures}, true, true},
		{"portfolio", &subscription.Subscription{Channel: ChannelDerivativesUserPortfolio}, true, true},
		{"spot ticker", &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot}, false, false},
		{"account", &subscription.Subscription{Channel: subscription.MyAccountChannel}, false, false},
		{"unsupported channel", &subscription.Subscription{Channel: "nonsense"}, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ch, ok := derivativesChannelOf(tc.s)
			assert.Equalf(t, tc.ok, ok, "derivativesChannelOf should report %s on %s correctly", tc.s.Channel, tc.s.Asset)
			assert.Equalf(t, tc.private, ch.private, "derivativesChannelOf should report whether %s on %s is private", tc.s.Channel, tc.s.Asset)
		})
	}
}

func TestGenerateDerivativesStreamsSubscriptions(t *testing.T) {
	t.Parallel()
	t.Run("returns the gateway's public channels alone", func(t *testing.T) {
		t.Parallel()
		subs, err := newSubscriptionsTestExchange(t).generateDerivativesStreamsSubscriptions(t.Context())
		require.NoError(t, err, "generateDerivativesStreamsSubscriptions must not error")
		assert.ElementsMatch(t, subscription.List{
			testGenerateSubscription(subscription.TickerChannel, "ticker.BTC_USDC-PERPETUAL.100ms", asset.USDCMarginedFutures, currency.Pairs{testUSDCPerpetual}, false),
			testGenerateSubscription(subscription.TickerChannel, "ticker.BTC-PERPETUAL.100ms", asset.CoinMarginedFutures, currency.Pairs{testCoinPerpetual}, false),
			testGenerateSubscription(subscription.AllTradesChannel, "trades.BTC-PERPETUAL.100ms", asset.CoinMarginedFutures, currency.Pairs{testCoinPerpetual}, true),
		}, subs, "generateDerivativesStreamsSubscriptions should return the subscriptions to the gateway's public channels alone")
	})
	for channel, qualified := range map[string]string{ChannelDerivativesPlatformState: "platform_state", ChannelDerivativesTrades: "trades.any.any.100ms"} {
		t.Run("returns "+channel+" without an asset", func(t *testing.T) {
			t.Parallel()
			ex := newSubscriptionsTestExchange(t)
			ex.Features.Subscriptions = subscription.List{{Enabled: true, Channel: channel}}
			subs, err := ex.generateDerivativesStreamsSubscriptions(t.Context())
			require.NoError(t, err, "generateDerivativesStreamsSubscriptions must not error without an asset")
			assert.Equal(t, subscription.List{testGenerateSubscription(channel, qualified, asset.Empty, nil, false)}, subs, "generateDerivativesStreamsSubscriptions should return a public subscription without an asset")
		})
	}
	t.Run("reports a subscription it cannot generate", func(t *testing.T) {
		t.Parallel()
		ex := newSubscriptionsTestExchange(t)
		ex.Features.Subscriptions = append(ex.Features.Subscriptions, testUnsupportedSubscription())
		subs, err := ex.generateDerivativesStreamsSubscriptions(t.Context())
		assert.ErrorIs(t, err, kline.ErrUnsupportedInterval, "generateDerivativesStreamsSubscriptions should report a subscription that cannot be generated")
		assert.Empty(t, subs, "generateDerivativesStreamsSubscriptions should return no subscriptions beside an error")
	})
}

func TestGenerateDerivativesPrivateSubscriptions(t *testing.T) {
	t.Parallel()
	t.Run("returns the gateway's private channels alone", func(t *testing.T) {
		t.Parallel()
		subs, err := newSubscriptionsTestExchange(t).generateDerivativesPrivateSubscriptions(t.Context())
		require.NoError(t, err, "generateDerivativesPrivateSubscriptions must not error")
		assert.ElementsMatch(t, subscription.List{
			testGenerateSubscription(subscription.MyOrdersChannel, "user.orders.BTC_USDC-PERPETUAL.100ms", asset.USDCMarginedFutures, currency.Pairs{testUSDCPerpetual}, true),
			testGenerateSubscription(subscription.MyOrdersChannel, "user.orders.BTC-PERPETUAL.100ms", asset.CoinMarginedFutures, currency.Pairs{testCoinPerpetual}, true),
		}, subs, "generateDerivativesPrivateSubscriptions should return the subscriptions to the gateway's private channels alone")
	})
	for channel, qualified := range map[string]string{ChannelDerivativesUserLock: "user.lock", ChannelDerivativesUserTrades: "user.trades.any.any.100ms"} {
		t.Run("returns "+channel+" without an asset", func(t *testing.T) {
			t.Parallel()
			ex := newSubscriptionsTestExchange(t)
			ex.Features.Subscriptions = subscription.List{{Enabled: true, Channel: channel, Authenticated: true}}
			subs, err := ex.generateDerivativesPrivateSubscriptions(t.Context())
			require.NoError(t, err, "generateDerivativesPrivateSubscriptions must not error without an asset")
			assert.Equal(t, subscription.List{testGenerateSubscription(channel, qualified, asset.Empty, nil, true)}, subs, "generateDerivativesPrivateSubscriptions should return a private subscription without an asset")
		})
	}
	t.Run("reports a subscription it cannot generate", func(t *testing.T) {
		t.Parallel()
		ex := newSubscriptionsTestExchange(t)
		ex.Features.Subscriptions = append(ex.Features.Subscriptions, testUnsupportedSubscription())
		subs, err := ex.generateDerivativesPrivateSubscriptions(t.Context())
		assert.ErrorIs(t, err, kline.ErrUnsupportedInterval, "generateDerivativesPrivateSubscriptions should report a subscription that cannot be generated")
		assert.Empty(t, subs, "generateDerivativesPrivateSubscriptions should return no subscriptions beside an error")
	})
}

func TestIsConnected(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		conn websocket.Connection
		exp  bool
	}{
		{"a connected connection", &stateConnection{connected: true}, true},
		{"a closed connection", new(stateConnection), false},
		{"a connection that does not report its state", new(requestConnection), false},
		{"no connection", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, isConnected(tc.conn), "isConnected should report %s correctly", tc.name)
		})
	}
}

// requestConnection is a connection answering each JSON-RPC request with a result, a gateway error object or an error,
// and recording the requests, past reauthConnectionRequestLimit refusing each it records
type requestConnection struct {
	websocket.Connection
	result       json.RawMessage
	gatewayError *DerivativesError
	// gatewayErrors, when set, answers only that many requests with gatewayError and the rest with result
	gatewayErrors int
	// frame, when set, answers every request in place of result and gatewayError
	frame    json.RawMessage
	err      error
	requests []JSONRPCRequest
	// sent, when set, is called with the endpoint limit each request is sent on
	sent func(request.EndpointLimit)
}

// SendMessageReturnResponse records a request and answers it with the connection's frame, result or gateway error, or
// refuses it past the limit
func (c *requestConnection) SendMessageReturnResponse(_ context.Context, epl request.EndpointLimit, _, payload any) ([]byte, error) {
	req, ok := payload.(*JSONRPCRequest)
	if !ok {
		return nil, errors.New("not a JSON-RPC request")
	}
	if c.sent != nil {
		c.sent(epl)
	}
	c.requests = append(c.requests, *req)
	if len(c.requests) > reauthConnectionRequestLimit {
		return nil, errRequestPastLimit
	}
	if c.err != nil {
		return nil, c.err
	}
	if c.frame != nil {
		return c.frame, nil
	}
	if c.gatewayError != nil && (c.gatewayErrors == 0 || len(c.requests) <= c.gatewayErrors) {
		return json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "error": c.gatewayError})
	}
	return json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": c.result})
}

// newTrackedRequestConnection returns a request connection answering with a result, which the manager holds the
// subscriptions of as it does those of its own connections with a filter
func newTrackedRequestConnection(t *testing.T, ex *Exchange, filter, result string) *requestConnection {
	t.Helper()
	inner, err := ex.Websocket.CreateTestConnection(filter)
	require.NoError(t, err, "CreateTestConnection must not error")
	conn := &requestConnection{Connection: inner, result: json.RawMessage(result)}
	require.NoError(t, ex.Websocket.TrackTestConnection(filter, conn), "TrackTestConnection must not error")
	return conn
}

func testDerivativesPublicSubscriptions() subscription.List {
	return subscription.List{
		{Channel: subscription.TickerChannel, QualifiedChannel: "ticker.BTC-PERPETUAL.100ms", Asset: asset.CoinMarginedFutures, Pairs: currency.Pairs{testCoinPerpetual}},
		{Channel: subscription.AllTradesChannel, QualifiedChannel: "trades.BTC-PERPETUAL.100ms", Asset: asset.CoinMarginedFutures, Pairs: currency.Pairs{testCoinPerpetual}},
	}
}

func testDerivativesPrivateSubscriptions() subscription.List {
	return subscription.List{
		{Channel: subscription.MyOrdersChannel, QualifiedChannel: "user.orders.BTC-PERPETUAL.100ms", Asset: asset.CoinMarginedFutures, Pairs: currency.Pairs{testCoinPerpetual}, Authenticated: true},
		{Channel: subscription.MyTradesChannel, QualifiedChannel: "user.trades.BTC-PERPETUAL.100ms", Asset: asset.CoinMarginedFutures, Pairs: currency.Pairs{testCoinPerpetual}, Authenticated: true},
	}
}

func TestWebsocketDerivativesSubscribe(t *testing.T) {
	t.Parallel()
	t.Run("subscribes the gateway's streams", func(t *testing.T) {
		t.Parallel()
		ex, venue := newDerivativesWebsocketTestExchange(t)
		conn, err := ex.Websocket.GetConnection(derivativesStreamsConnection)
		require.NoError(t, err, "GetConnection must return the gateway's streams")
		announcements := &subscription.Subscription{Channel: ChannelDerivativesAnnouncements, QualifiedChannel: ChannelDerivativesAnnouncements}
		require.NoError(t, ex.wsDerivativesSubscribe(t.Context(), conn, subscription.List{announcements}), "wsDerivativesSubscribe must not error")
		assert.Same(t, announcements, ex.Websocket.GetSubscription(announcements), "wsDerivativesSubscribe should record the channel the gateway acknowledged")
		if mockTests {
			assertDerivativesVenueRequest(t, venue, "public/subscribe", `{"channels":["announcements"]}`)
		}
		require.NoError(t, ex.wsDerivativesUnsubscribe(t.Context(), conn, subscription.List{announcements}), "wsDerivativesUnsubscribe must not error")
	})
	for _, tc := range []struct {
		name, filter, method string
		subs                 subscription.List
	}{
		{"public channels", derivativesStreamsConnection, "public/subscribe", testDerivativesPublicSubscriptions()},
		{"private channels", derivativesPrivateConnection, "private/subscribe", testDerivativesPrivateSubscriptions()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			channels := tc.subs.QualifiedChannels()
			conn := newTrackedRequestConnection(t, ex, tc.filter, `["`+strings.Join(channels, `","`)+`"]`)
			var limits []request.EndpointLimit
			conn.sent = func(epl request.EndpointLimit) { limits = append(limits, epl) }
			require.NoErrorf(t, ex.wsDerivativesSubscribe(t.Context(), conn, tc.subs), "wsDerivativesSubscribe must not error for %s", tc.name)
			require.Lenf(t, conn.requests, 1, "wsDerivativesSubscribe must send one request for %s", tc.name)
			assert.Equalf(t, tc.method, conn.requests[0].Method, "wsDerivativesSubscribe should subscribe to %s with their method", tc.name)
			assert.Equalf(t, &DerivativesSubscriptionWireRequest{Channels: channels}, conn.requests[0].Params, "wsDerivativesSubscribe should send the names of the %s", tc.name)
			assert.Equal(t, []request.EndpointLimit{derivativesSubscribeEPL}, limits, "wsDerivativesSubscribe should send its request on the subscription limit")
			for _, s := range tc.subs {
				assert.Samef(t, s, ex.Websocket.GetSubscription(s), "wsDerivativesSubscribe should record %s, which the gateway acknowledged", s.QualifiedChannel)
				assert.NoErrorf(t, ex.Websocket.RemoveSubscriptions(conn, s), "wsDerivativesSubscribe should record %s among its connection filter's subscriptions", s.QualifiedChannel)
			}
		})
	}
	t.Run("a channel left unacknowledged", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		subs := testDerivativesPublicSubscriptions()
		conn := newTrackedRequestConnection(t, ex, derivativesStreamsConnection, `["`+subs[0].QualifiedChannel+`"]`)
		assert.ErrorIs(t, ex.wsDerivativesSubscribe(t.Context(), conn, subs), errDerivativesSubscriptionUnconfirmed, "wsDerivativesSubscribe should report a channel the gateway left unacknowledged")
		assert.Same(t, subs[0], ex.Websocket.GetSubscription(subs[0]), "wsDerivativesSubscribe should record the channel the gateway acknowledged")
		assert.Nil(t, ex.Websocket.GetSubscription(subs[1]), "wsDerivativesSubscribe should not record a channel the gateway left unacknowledged")
	})
	t.Run("a failed request", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conn := newTrackedRequestConnection(t, ex, derivativesStreamsConnection, "")
		conn.err = errors.New("refused")
		s := &subscription.Subscription{Channel: ChannelDerivativesAnnouncements, QualifiedChannel: ChannelDerivativesAnnouncements}
		assert.ErrorIs(t, ex.wsDerivativesSubscribe(t.Context(), conn, subscription.List{s}), conn.err, "wsDerivativesSubscribe should return a failed request's error")
		assert.Nil(t, ex.Websocket.GetSubscription(s), "wsDerivativesSubscribe should record no channel a failed request named")
	})
	for name, subs := range map[string]subscription.List{"no list": nil, "an empty list": {}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			conn := newTrackedRequestConnection(t, ex, derivativesStreamsConnection, `[]`)
			assert.NoError(t, ex.wsDerivativesSubscribe(t.Context(), conn, subs), "wsDerivativesSubscribe should not error without subscriptions")
			assert.Empty(t, conn.requests, "wsDerivativesSubscribe should send nothing without subscriptions")
		})
	}
}

func TestWebsocketDerivativesUnsubscribe(t *testing.T) {
	t.Parallel()
	t.Run("unsubscribes the gateway's streams", func(t *testing.T) {
		t.Parallel()
		ex, venue := newDerivativesWebsocketTestExchange(t)
		conn, err := ex.Websocket.GetConnection(derivativesStreamsConnection)
		require.NoError(t, err, "GetConnection must return the gateway's streams")
		platform := &subscription.Subscription{Channel: ChannelDerivativesPlatformState, QualifiedChannel: ChannelDerivativesPlatformState}
		require.NoError(t, ex.wsDerivativesSubscribe(t.Context(), conn, subscription.List{platform}), "wsDerivativesSubscribe must not error")
		require.NoError(t, ex.wsDerivativesUnsubscribe(t.Context(), conn, subscription.List{platform}), "wsDerivativesUnsubscribe must not error")
		assert.Nil(t, ex.Websocket.GetSubscription(platform), "wsDerivativesUnsubscribe should remove the channel the gateway acknowledged")
		if mockTests {
			requests := venue.requestsFor("public/unsubscribe")
			require.Len(t, requests, 1, "wsDerivativesUnsubscribe must send one request")
			assert.JSONEq(t, `{"channels":["platform_state"]}`, string(requests[0].Params), "wsDerivativesUnsubscribe should send the channel's name")
		}
	})
	for _, tc := range []struct {
		name, filter, method string
		subs                 subscription.List
	}{
		{"public channels", derivativesStreamsConnection, "public/unsubscribe", testDerivativesPublicSubscriptions()},
		{"private channels", derivativesPrivateConnection, "private/unsubscribe", testDerivativesPrivateSubscriptions()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			channels := tc.subs.QualifiedChannels()
			conn := newTrackedRequestConnection(t, ex, tc.filter, `["`+strings.Join(channels, `","`)+`"]`)
			require.NoErrorf(t, ex.Websocket.AddSuccessfulSubscriptions(conn, tc.subs...), "AddSuccessfulSubscriptions must not error for %s", tc.name)
			var limits []request.EndpointLimit
			conn.sent = func(epl request.EndpointLimit) { limits = append(limits, epl) }
			require.NoErrorf(t, ex.wsDerivativesUnsubscribe(t.Context(), conn, tc.subs), "wsDerivativesUnsubscribe must not error for %s", tc.name)
			require.Lenf(t, conn.requests, 1, "wsDerivativesUnsubscribe must send one request for %s", tc.name)
			assert.Equalf(t, tc.method, conn.requests[0].Method, "wsDerivativesUnsubscribe should unsubscribe from %s with their method", tc.name)
			assert.Equalf(t, &DerivativesSubscriptionWireRequest{Channels: channels}, conn.requests[0].Params, "wsDerivativesUnsubscribe should send the names of the %s", tc.name)
			assert.Equal(t, []request.EndpointLimit{derivativesNonMatchingEPL}, limits, "wsDerivativesUnsubscribe should send its request on the non-matching limit")
			assert.Emptyf(t, ex.Websocket.GetSubscriptions(), "wsDerivativesUnsubscribe should remove the %s the gateway acknowledged", tc.name)
		})
	}
	t.Run("a channel left unacknowledged", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		subs := testDerivativesPublicSubscriptions()
		conn := newTrackedRequestConnection(t, ex, derivativesStreamsConnection, `["`+subs[0].QualifiedChannel+`"]`)
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, subs...), "AddSuccessfulSubscriptions must not error")
		assert.ErrorIs(t, ex.wsDerivativesUnsubscribe(t.Context(), conn, subs), errDerivativesSubscriptionUnconfirmed, "wsDerivativesUnsubscribe should report a channel the gateway left unacknowledged")
		assert.Nil(t, ex.Websocket.GetSubscription(subs[0]), "wsDerivativesUnsubscribe should remove the channel the gateway acknowledged")
		assert.Same(t, subs[1], ex.Websocket.GetSubscription(subs[1]), "wsDerivativesUnsubscribe should keep a channel the gateway left unacknowledged")
	})
	t.Run("a failed request", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conn := newTrackedRequestConnection(t, ex, derivativesStreamsConnection, "")
		conn.err = errors.New("refused")
		s := &subscription.Subscription{Channel: ChannelDerivativesAnnouncements, QualifiedChannel: ChannelDerivativesAnnouncements}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
		assert.ErrorIs(t, ex.wsDerivativesUnsubscribe(t.Context(), conn, subscription.List{s}), conn.err, "wsDerivativesUnsubscribe should return a failed request's error")
		assert.Same(t, s, ex.Websocket.GetSubscription(s), "wsDerivativesUnsubscribe should keep a channel a failed request named")
	})
	for name, subs := range map[string]subscription.List{"no list": nil, "an empty list": {}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			conn := newTrackedRequestConnection(t, ex, derivativesStreamsConnection, `[]`)
			assert.NoError(t, ex.wsDerivativesUnsubscribe(t.Context(), conn, subs), "wsDerivativesUnsubscribe should not error without subscriptions")
			assert.Empty(t, conn.requests, "wsDerivativesUnsubscribe should send nothing without subscriptions")
		})
	}
}

func TestWebsocketDerivativesManage(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	ticker := &subscription.Subscription{Channel: subscription.TickerChannel, QualifiedChannel: "ticker.BTC-PERPETUAL.100ms", Asset: asset.CoinMarginedFutures, Pairs: currency.Pairs{testCoinPerpetual}}
	book := &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: "book.NOPE-PERPETUAL.100ms", Asset: asset.CoinMarginedFutures, Pairs: currency.Pairs{currency.NewPairWithDelimiter("NOPE", "PERPETUAL", "-")}}
	answer := newTrackedRequestConnection(t, ex, derivativesStreamsConnection, `["ticker.BTC-PERPETUAL.100ms"]`)

	err := ex.wsDerivativesSubscribe(t.Context(), answer, subscription.List{ticker, book})
	assert.ErrorIs(t, err, errDerivativesSubscriptionUnconfirmed, "a channel the gateway leaves out should be reported")
	require.Len(t, answer.requests, 1, "the channels must be subscribed in one request")
	assert.Equal(t, "public/subscribe", answer.requests[0].Method, "public channels should be subscribed through public/subscribe")
	assert.NotNil(t, ex.Websocket.GetSubscription(ticker), "the acknowledged channel should be recorded")
	assert.Nil(t, ex.Websocket.GetSubscription(book), "a channel left out should not be recorded")

	require.NoError(t, ex.wsDerivativesUnsubscribe(t.Context(), answer, subscription.List{ticker}), "wsDerivativesUnsubscribe must not error")
	require.Len(t, answer.requests, 2, "the channel must be unsubscribed in one request")
	assert.Equal(t, "public/unsubscribe", answer.requests[1].Method, "public channels should be unsubscribed through public/unsubscribe")
	assert.Nil(t, ex.Websocket.GetSubscription(ticker), "the unsubscribed channel should be removed")

	orders := &subscription.Subscription{Channel: subscription.MyOrdersChannel, QualifiedChannel: "user.orders.BTC-PERPETUAL.100ms", Asset: asset.CoinMarginedFutures, Pairs: currency.Pairs{testCoinPerpetual}, Authenticated: true}
	answer.result = json.RawMessage(`["user.orders.BTC-PERPETUAL.100ms"]`)
	require.NoError(t, ex.wsDerivativesSubscribe(t.Context(), answer, subscription.List{orders}), "wsDerivativesSubscribe must not error for a private channel")
	require.Len(t, answer.requests, 3, "the private channel must be subscribed in one request")
	assert.Equal(t, "private/subscribe", answer.requests[2].Method, "private channels should be subscribed through private/subscribe")
	require.NoError(t, ex.wsDerivativesUnsubscribe(t.Context(), answer, subscription.List{orders}), "wsDerivativesUnsubscribe must not error for a private channel")
	require.Len(t, answer.requests, 4, "the private channel must be unsubscribed in one request")
	assert.Equal(t, "private/unsubscribe", answer.requests[3].Method, "private channels should be unsubscribed through private/unsubscribe")

	assert.NoError(t, ex.wsDerivativesSubscribe(t.Context(), answer, nil), "wsDerivativesSubscribe should do nothing without subscriptions")
	failure := errors.New("send failure")
	answer.err = failure
	assert.ErrorIs(t, ex.wsDerivativesSubscribe(t.Context(), answer, subscription.List{ticker}), failure, "wsDerivativesSubscribe should return a failed request's error")

	t.Run("sends nothing without subscriptions", func(t *testing.T) {
		t.Parallel()
		empty := &requestConnection{Connection: answer.Connection, result: json.RawMessage(`[]`)}
		assert.NoError(t, ex.wsDerivativesSubscribe(t.Context(), empty, nil), "wsDerivativesSubscribe should do nothing without subscriptions")
		assert.NoError(t, ex.wsDerivativesSubscribe(t.Context(), empty, subscription.List{}), "wsDerivativesSubscribe should do nothing for an empty list")
		assert.NoError(t, ex.wsDerivativesUnsubscribe(t.Context(), empty, nil), "wsDerivativesUnsubscribe should do nothing without subscriptions")
		assert.NoError(t, ex.wsDerivativesUnsubscribe(t.Context(), empty, subscription.List{}), "wsDerivativesUnsubscribe should do nothing for an empty list")
		assert.Empty(t, empty.requests, "subscribing to or unsubscribing from no channels should send nothing")
	})
}

// dialConnection is a reauthConnection a dial connects, unless dialErr refuses it, counting its dials
type dialConnection struct {
	reauthConnection
	dialErr error
	dials   int
}

// Dial counts the dial and connects the connection, or refuses it with dialErr
func (c *dialConnection) Dial(context.Context, *gws.Dialer, http.Header, url.Values) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.dials++
	c.connected = c.dialErr == nil
	return c.dialErr
}

func TestWebsocketDerivativesConnect(t *testing.T) {
	t.Parallel()
	t.Run("connects the gateway's streams and private connection", func(t *testing.T) {
		t.Parallel()
		ex, venue := newDerivativesWebsocketTestExchange(t)
		filters := []string{derivativesStreamsConnection, derivativesPrivateConnection}
		for _, filter := range filters {
			conn, err := ex.Websocket.GetConnection(filter)
			require.NoErrorf(t, err, "GetConnection must return the %s connection", filter)
			assert.Truef(t, isConnected(conn), "wsDerivativesConnect should connect the %s connection", filter)
		}
		if mockTests {
			require.Eventually(t, func() bool { return len(venue.requestsFor("public/set_heartbeat")) == len(filters) }, 30*time.Second, time.Millisecond, "wsDerivativesConnect must ask for each connection's heartbeats")
			connections := make([]string, 0, len(filters))
			for _, r := range venue.requestsFor("public/set_heartbeat") {
				connections = append(connections, r.Connection)
				assert.JSONEqf(t, `{"interval":15}`, string(r.Params), "wsDerivativesConnect should ask for heartbeats every 15 seconds on the %s connection", r.Connection)
			}
			assert.ElementsMatch(t, filters, connections, "wsDerivativesConnect should ask for heartbeats on the connection it dials")
		}
	})
	t.Run("dials the connection and forgets closed ones", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		open := &stateConnection{connected: true}
		ex.wsConnections.get(open)
		ex.wsConnections.get(new(stateConnection))
		synctest.Test(t, func(t *testing.T) {
			conn := &dialConnection{result: json.RawMessage(`"ok"`)}
			var limits []request.EndpointLimit
			conn.requestConnection.sent = func(epl request.EndpointLimit) { limits = append(limits, epl) }
			require.NoError(t, ex.wsDerivativesConnect(t.Context(), conn), "wsDerivativesConnect must not error")
			synctest.Wait()
			assert.Equal(t, 1, conn.dials, "wsDerivativesConnect should dial the connection once")
			assert.Equal(t, []string{"public/set_heartbeat"}, conn.methods(), "wsDerivativesConnect should send nothing but the heartbeats' request")
			assert.Equal(t, []request.EndpointLimit{derivativesNonMatchingEPL}, limits, "wsDerivativesConnect should send the heartbeats' request on the non-matching limit")
		})
		assert.Len(t, ex.wsConnections.states, 1, "wsDerivativesConnect should forget the state of closed connections")
		assert.Contains(t, ex.wsConnections.states, websocket.Connection(open), "wsDerivativesConnect should keep the state of an open connection")
	})
	t.Run("returns a failed dial's error", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		ex.wsConnections.get(new(stateConnection))
		synctest.Test(t, func(t *testing.T) {
			refused := &dialConnection{dialErr: errors.New("refused")}
			assert.ErrorIs(t, ex.wsDerivativesConnect(t.Context(), refused), refused.dialErr, "wsDerivativesConnect should return the dial's error")
			synctest.Wait()
			assert.Zero(t, refused.sent(), "wsDerivativesConnect should send nothing on a connection it could not dial")
		})
		assert.Empty(t, ex.wsConnections.states, "wsDerivativesConnect should forget the state of closed connections whether or not it connects")
	})
}

func TestWebsocketDerivativesAuthenticate(t *testing.T) {
	t.Parallel()
	t.Run("authenticates the gateway's private connection", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, venue := newDerivativesWebsocketTestExchange(t)
		conn, err := ex.Websocket.GetConnection(derivativesPrivateConnection)
		require.NoError(t, err, "GetConnection must return the gateway's private connection")
		assert.NotEmpty(t, ex.derivativesSessions.authenticatedKey(conn), "wsDerivativesAuthenticate should authenticate the private connection")
		if mockTests {
			requests := venue.requestsFor(derivativesAuthMethod)
			require.Len(t, requests, 1, "wsDerivativesAuthenticate must send one authentication request")
			assert.Equal(t, derivativesPrivateConnection, requests[0].Connection, "wsDerivativesAuthenticate should authenticate the private connection alone")
		}
	})
	t.Run("records the API key it authenticates with", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conn := &requestConnection{result: json.RawMessage(`{"access_token":"t","expires_in":0}`)}
		require.NoError(t, ex.wsDerivativesAuthenticate(t.Context(), conn), "wsDerivativesAuthenticate must not error")
		require.Len(t, conn.requests, 1, "wsDerivativesAuthenticate must send one request")
		assert.Equal(t, derivativesAuthMethod, conn.requests[0].Method, "wsDerivativesAuthenticate should authenticate the connection")
		assert.Equal(t, testAPIKey, ex.derivativesSessions.authenticatedKey(conn), "wsDerivativesAuthenticate should record the connection's API key")
	})
	t.Run("leaves a refused connection up without a session", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		conn := &requestConnection{err: errors.New("refused")}
		require.NoError(t, ex.wsDerivativesAuthenticate(t.Context(), conn), "a failed gateway authentication must not fail the connection")
		assert.True(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "a failed gateway authentication should leave Advanced Trade's authenticated channels on")
		assert.Len(t, conn.requests, 1, "a refused gateway authentication should be sent once")
		assert.Empty(t, ex.derivativesSessions.authenticatedKey(conn), "a refused gateway authentication should leave the connection without a session")
	})
	t.Run("authenticates a connection after another is refused", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		require.NoError(t, ex.wsDerivativesAuthenticate(t.Context(), &requestConnection{err: errors.New("refused")}), "a failed gateway authentication must not fail the connection")
		conn := &requestConnection{result: json.RawMessage(`{"access_token":"t","expires_in":0}`)}
		require.NoError(t, ex.wsDerivativesAuthenticate(t.Context(), conn), "wsDerivativesAuthenticate must not error")
		assert.Equal(t, testAPIKey, ex.derivativesSessions.authenticatedKey(conn), "a refused connection should not stop another's authentication")
	})
	t.Run("forgets the last session of a connection refused another", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conn := &requestConnection{err: errors.New("refused")}
		authentication := ex.derivativesSessions.authenticated(conn, testAPIKey)
		require.NoError(t, ex.wsDerivativesAuthenticate(t.Context(), conn), "a failed gateway authentication must not fail the connection")
		assert.Empty(t, ex.derivativesSessions.authenticatedKey(conn), "a refused gateway authentication should forget the connection's last session")
		assert.False(t, ex.derivativesSessions.superseded(conn, authentication), "a refused gateway authentication should leave the connection's last authentication to its renewal")
	})
}

// checkedConnection is a closed reauthConnection counting how often it is checked for being connected
type checkedConnection struct {
	reauthConnection
	checks atomic.Int32
}

// IsConnected counts the check and reports the connection closed
func (c *checkedConnection) IsConnected() bool {
	c.checks.Add(1)
	return false
}

func TestWebsocketDerivativesScheduleReauthentication(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	conn := &reauthConnection{result: json.RawMessage(`{"access_token":"t","expires_in":0}`), connected: true}
	ex.wsDerivativesScheduleReauthentication(t.Context(), conn, ex.derivativesSessions.authenticated(conn, testAPIKey), 2*time.Millisecond)
	assert.Eventually(t, func() bool { return conn.sent() == 1 }, 30*time.Second, time.Millisecond, "a session should be authenticated again before it expires")

	closed := &reauthConnection{result: json.RawMessage(`{}`)}
	ex.wsDerivativesScheduleReauthentication(t.Context(), closed, ex.derivativesSessions.authenticated(closed, testAPIKey), time.Millisecond)
	assert.Never(t, func() bool { return closed.sent() != 0 }, 50*time.Millisecond, time.Millisecond, "a closed connection should not be authenticated again")

	t.Run("does not retry a renewal that asks for no retry", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		closed := new(checkedConnection)
		authentication := ex.derivativesSessions.authenticated(closed, testAPIKey)
		// A later authentication supersedes the renewal, which ends one wrongly retried at once when the test ends
		t.Cleanup(func() { ex.derivativesSessions.authenticated(closed, testAPIKey) })
		ex.wsDerivativesScheduleReauthentication(t.Context(), closed, authentication, time.Millisecond)
		require.Eventually(t, func() bool { return closed.checks.Load() != 0 }, 30*time.Second, time.Millisecond, "the renewal must check whether the connection is connected")
		assert.Never(t, func() bool { return closed.checks.Load() > 1 }, 50*time.Millisecond, time.Millisecond, "a renewal of a closed connection, which asks for no retry, should not be tried again")
		assert.Zero(t, closed.sent(), "a closed connection should not be authenticated again")
	})

	t.Run("retries a failed renewal after the retry interval", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		synctest.Test(t, func(t *testing.T) {
			refused := &reauthConnection{err: errors.New("refused"), connected: true}
			// A session lasting an hour is renewed 5 minutes before it expires
			ex.wsDerivativesScheduleReauthentication(t.Context(), refused, ex.derivativesSessions.authenticated(refused, testAPIKey), time.Hour)
			time.Sleep(55*time.Minute + time.Second)
			synctest.Wait()
			assert.Equal(t, 1, refused.sent(), "a session should be renewed before it expires")
			time.Sleep(derivativesReauthenticateRetry)
			synctest.Wait()
			assert.Equal(t, 2, refused.sent(), "a failed renewal should be tried again after the retry interval")
		})
	})

	t.Run("retries a failed renewal only while more than the retry interval is left", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name     string
			left     time.Duration
			renewals int
		}{
			{"the interval left", derivativesReauthenticateRetry, 1},
			{"a nanosecond more left", derivativesReauthenticateRetry + time.Nanosecond, 2},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newWebsocketTestExchange(t)
				synctest.Test(t, func(t *testing.T) {
					// The bubble's clock starts on a whole second, where an expiry timed from a truncated one would go unnoticed
					time.Sleep(time.Nanosecond)
					refused := &reauthConnection{err: errors.New("refused"), connected: true}
					// A session of about a minute is renewed halfway through
					ex.wsDerivativesScheduleReauthentication(t.Context(), refused, ex.derivativesSessions.authenticated(refused, testAPIKey), 2*tc.left)
					time.Sleep(2 * tc.left)
					synctest.Wait()
					assert.Equal(t, tc.renewals, refused.sent(), "a failed renewal should be tried again only with more than the retry interval left")
					assert.Equal(t, 1, refused.closes(), "a connection should be closed once its session's last renewal fails")
				})
			})
		}
	})
}

func TestWebsocketDerivativesSendAuth(t *testing.T) {
	t.Parallel()
	t.Run("errors when issued no session", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conn := &requestConnection{result: json.RawMessage(`null`)}
		err := ex.wsDerivativesSendAuth(t.Context(), conn)
		assert.ErrorIs(t, err, errDerivativesWebsocketAuthentication, "wsDerivativesSendAuth should error when no session is issued")
		assert.ErrorIs(t, err, common.ErrNoResponse, "wsDerivativesSendAuth should report that no session is issued")
		assert.Len(t, conn.requests, 1, "an authentication issuing no session should be sent once")
		assert.Empty(t, ex.derivativesSessions.authenticatedKey(conn), "an authentication issuing no session should leave the connection unauthenticated")
	})
	t.Run("errors without credentials", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		ex.SetCredentials(nil)
		conn := &requestConnection{result: json.RawMessage(`null`)}
		assert.ErrorIs(t, ex.wsDerivativesSendAuth(t.Context(), conn), exchange.ErrCredentialsAreEmpty, "wsDerivativesSendAuth should error without credentials")
		assert.Empty(t, conn.requests, "wsDerivativesSendAuth should send nothing without credentials")
	})
	t.Run("leaves an authenticated connection's session to its caller when issued none", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conn := &requestConnection{result: json.RawMessage(`null`)}
		authentication := ex.derivativesSessions.authenticated(conn, testAPIKey)
		assert.ErrorIs(t, ex.wsDerivativesSendAuth(t.Context(), conn), errDerivativesWebsocketAuthentication, "wsDerivativesSendAuth should error when no session is issued")
		assert.Equal(t, testAPIKey, ex.derivativesSessions.authenticatedKey(conn), "an authentication issuing no session should leave the connection's recorded session")
		assert.False(t, ex.derivativesSessions.superseded(conn, authentication), "an authentication issuing no session should not supersede the connection's last")
	})
	t.Run("refuses a lifetime longer than a duration holds", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conn := &reauthConnection{result: json.RawMessage(`{"access_token":"t","expires_in":18446744073709551615}`), connected: true}
		// Disconnecting ends any renewal, so a renewal wrongly scheduled stops with the test
		t.Cleanup(conn.disconnect)
		require.ErrorIs(t, ex.wsDerivativesSendAuth(t.Context(), conn), errDerivativesWebsocketAuthentication, "the connection's authentication must refuse a lifetime longer than a duration holds")
		assert.Equal(t, []string{derivativesAuthMethod}, conn.methods(), "the refused authentication should be sent once")
		assert.Never(t, func() bool { return conn.sent() > 1 }, 100*time.Millisecond, time.Millisecond, "a refused session should not be renewed")
	})
	t.Run("renews after its caller's context ends", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		synctest.Test(t, func(t *testing.T) {
			conn := &reauthConnection{result: json.RawMessage(`{"access_token":"t","expires_in":600}`), connected: true}
			require.NoError(t, ex.wsDerivativesSendAuth(t.Context(), conn), "the connection's authentication must succeed")
			// AuthenticateWebsocket authenticates the connection again with its caller's context, which then ends
			ctx, cancel := context.WithCancel(t.Context())
			require.NoError(t, ex.wsDerivativesSendAuth(ctx, conn), "the caller's authentication must succeed")
			cancel()
			time.Sleep(5*time.Minute + time.Second)
			synctest.Wait()
			assert.Equal(t, 3, conn.sent(), "a connection's session should be renewed after the context of its last authentication's caller ends")
		})
	})
	t.Run("schedules one renewal per connection", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		synctest.Test(t, func(t *testing.T) {
			// Each session lasts 10 minutes, so it is renewed after 5
			conn := &reauthConnection{result: json.RawMessage(`{"access_token":"t","expires_in":600}`), connected: true}
			// AuthenticateWebsocket authenticates a connection already authenticated, which has its renewal pending
			for range 3 {
				require.NoError(t, ex.wsDerivativesSendAuth(t.Context(), conn), "wsDerivativesSendAuth must not error")
			}
			time.Sleep(5*time.Minute + time.Second)
			synctest.Wait()
			assert.Equal(t, 4, conn.sent(), "a connection should renew its session once, however often it was authenticated")
			time.Sleep(5 * time.Minute)
			synctest.Wait()
			assert.Equal(t, 5, conn.sent(), "each renewal should schedule the next, and only it")
		})
	})
	t.Run("renews a session when its lifetime calls for it", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, expiresIn string
			renewAfter      time.Duration
		}{
			{"an hour, five minutes before it ends", "3600", 55 * time.Minute},
			{"a few seconds, halfway through", "2.5", 1250 * time.Millisecond},
			{"under a second, halfway through", "0.5", 250 * time.Millisecond},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newWebsocketTestExchange(t)
				synctest.Test(t, func(t *testing.T) {
					// The bubble's clock starts on a whole second, where a renewal timed from a truncated one would go unnoticed
					time.Sleep(time.Nanosecond)
					conn := &reauthConnection{result: json.RawMessage(`{"access_token":"t","expires_in":` + tc.expiresIn + `}`), connected: true}
					require.NoError(t, ex.wsDerivativesSendAuth(t.Context(), conn), "the connection's authentication must succeed")
					// From here on the connection refuses requests, so a renewal due too soon is retried until the session
					// nearly expires and then given up, rather than renewing without end at the same instant
					conn.mu.Lock()
					conn.err = errors.New("renewal refused")
					conn.mu.Unlock()
					time.Sleep(tc.renewAfter - time.Nanosecond)
					synctest.Wait()
					assert.Equal(t, 1, conn.sent(), "a session should not be renewed before its renewal is due")
					time.Sleep(time.Nanosecond)
					synctest.Wait()
					require.Equal(t, 2, conn.sent(), "a session must be renewed once its renewal is due")
					conn.mu.Lock()
					renewal := conn.requests[len(conn.requests)-1].Method
					conn.mu.Unlock()
					assert.Equal(t, derivativesAuthMethod, renewal, "a session's renewal should authenticate it again")
				})
			})
		}
	})
	t.Run("does not renew a session without a lifetime", func(t *testing.T) {
		t.Parallel()
		for name, result := range map[string]string{
			"no lifetime":         `{"access_token":"t","expires_in":0}`,
			"lifetime left out":   `{"access_token":"t"}`,
			"a negative lifetime": `{"access_token":"t","expires_in":-1}`,
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ex := newWebsocketTestExchange(t)
				conn := &reauthConnection{result: json.RawMessage(result), connected: true}
				// Disconnecting stops a renewal wrongly scheduled once it finds the connection closed
				t.Cleanup(conn.disconnect)
				require.NoError(t, ex.wsDerivativesSendAuth(t.Context(), conn), "the connection's authentication must succeed")
				assert.Equal(t, []string{derivativesAuthMethod}, conn.methods(), "the connection's authentication should be sent once")
				assert.Equal(t, testAPIKey, ex.derivativesSessions.authenticatedKey(conn), "the connection should be authenticated")
				ex.derivativesSessions.m.Lock()
				_, scheduled := ex.derivativesSessions.renewals[conn]
				ex.derivativesSessions.m.Unlock()
				assert.False(t, scheduled, "a session without a lifetime should not be scheduled for renewal")
			})
		}
	})
	t.Run("accepts a lifetime of 9223372036 seconds, the most whole seconds a duration holds", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		synctest.Test(t, func(t *testing.T) {
			conn := &reauthConnection{result: json.RawMessage(`{"access_token":"t","expires_in":9223372036}`), connected: true}
			require.NoError(t, ex.wsDerivativesSendAuth(t.Context(), conn), "the connection's authentication must accept the most whole seconds a duration holds")
			assert.Equal(t, testAPIKey, ex.derivativesSessions.authenticatedKey(conn), "the connection should be authenticated")
			// From here on the connection refuses requests, so a renewal due too soon is retried until the session nearly
			// expires and then given up
			conn.mu.Lock()
			conn.err = errors.New("renewal refused")
			conn.mu.Unlock()
			// The bubble's clock starts in 2000 and a timer cannot run past 2262, so the session is watched for a century
			time.Sleep(time.Until(time.Now().AddDate(100, 0, 0)))
			synctest.Wait()
			assert.Equal(t, 1, conn.sent(), "a session lasting the most whole seconds a duration holds should not be renewed within a century")
		})
	})
	t.Run("refuses a lifetime of 9223372037 seconds, past what a duration holds", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conn := &reauthConnection{result: json.RawMessage(`{"access_token":"t","expires_in":9223372037}`), connected: true}
		// Disconnecting stops a renewal wrongly scheduled once it finds the connection closed
		t.Cleanup(conn.disconnect)
		require.ErrorIs(t, ex.wsDerivativesSendAuth(t.Context(), conn), errDerivativesWebsocketAuthentication, "the connection's authentication must refuse a lifetime longer than a duration holds")
		assert.Equal(t, []string{derivativesAuthMethod}, conn.methods(), "the refused authentication should be sent once")
		assert.Empty(t, ex.derivativesSessions.authenticatedKey(conn), "a refused session should leave the connection unauthenticated")
		ex.derivativesSessions.m.Lock()
		_, scheduled := ex.derivativesSessions.renewals[conn]
		ex.derivativesSessions.m.Unlock()
		assert.False(t, scheduled, "a refused session should not be scheduled for renewal")
	})
}

func TestWebsocketDerivativesSupersededRenewalFailure(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	synctest.Test(t, func(t *testing.T) {
		conn := &firstAuthBlockedConnection{connected: true, blocked: make(chan struct{}), release: make(chan struct{})}
		authentication := ex.derivativesSessions.authenticated(conn, testAPIKey)
		ex.wsDerivativesScheduleReauthentication(t.Context(), conn, authentication, 2*time.Second)
		// The renewal is released when the case ends as well, so one still held then does not deadlock the bubble
		release := sync.OnceFunc(func() { close(conn.release) })
		defer release()
		select {
		case <-conn.blocked:
		case <-time.After(30 * time.Second):
			require.FailNow(t, "the renewal must reach the connection")
		}
		// The connection authenticates again while its renewal is under way, which then fails as its session expires
		err := ex.wsDerivativesSendAuth(t.Context(), conn)
		release()
		require.NoError(t, err, "the later authentication must succeed")
		synctest.Wait()
		assert.Zero(t, conn.closes(), "a renewal a later authentication superseded should not close the connection")
		assert.Equal(t, testAPIKey, ex.derivativesSessions.authenticatedKey(conn), "a renewal a later authentication superseded should keep its session")
		// The later authentication's own renewal carries on
		time.Sleep(5*time.Minute + time.Second)
		synctest.Wait()
		assert.EqualValues(t, 3, conn.sends.Load(), "the later authentication's session should be renewed")
	})
}

// firstAuthBlockedConnection is a connected request connection whose first request waits for release, then fails, as
// a renewal timing out does, and whose later requests issue a session lasting 10 minutes, up to the same limit on
// requests as reauthConnection
type firstAuthBlockedConnection struct {
	reauthConnection
	sends            atomic.Int32
	blocked, release chan struct{}
}

// SendMessageReturnResponse holds the first request until released, then refuses it, and answers the others up to
// the limit
func (c *firstAuthBlockedConnection) SendMessageReturnResponse(_ context.Context, _ request.EndpointLimit, _, payload any) ([]byte, error) {
	sends := c.sends.Add(1)
	if sends == 1 {
		close(c.blocked)
		<-c.release
		return nil, errors.New("renewal refused")
	}
	if sends > reauthConnectionRequestLimit {
		c.mu.Lock()
		c.connected = false
		c.mu.Unlock()
		return nil, errRequestPastLimit
	}
	req, ok := payload.(*JSONRPCRequest)
	if !ok {
		return nil, errors.New("not a JSON-RPC request")
	}
	return json.Marshal(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": json.RawMessage(`{"access_token":"t","expires_in":600}`)})
}

func TestDerivativesWebsocketSessionsScheduleRenewal(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		var sessions derivativesWebsocketSessions
		var first, second, other, stale atomic.Int32
		conn, otherConn := &reauthConnection{connected: true}, &reauthConnection{connected: true}
		superseded := sessions.authenticated(conn, testAPIKey)
		authentication := sessions.authenticated(conn, testAPIKey)
		assert.True(t, sessions.superseded(conn, superseded), "superseded should report an authentication a later one superseded")
		assert.False(t, sessions.superseded(conn, authentication), "superseded should not report the connection's latest authentication")
		sessions.scheduleRenewal(conn, authentication, time.Minute, func() { first.Add(1) })
		sessions.scheduleRenewal(conn, authentication, time.Hour, func() { second.Add(1) })
		// A renewal of a superseded authentication is not scheduled, and leaves the latest one's renewal
		sessions.scheduleRenewal(conn, superseded, time.Minute, func() { stale.Add(1) })
		sessions.scheduleRenewal(otherConn, sessions.authenticated(otherConn, testAPIKey), time.Minute, func() { other.Add(1) })
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		assert.Zero(t, first.Load(), "scheduleRenewal should stop the renewal it replaces")
		assert.Zero(t, stale.Load(), "scheduleRenewal should not schedule the renewal of a superseded authentication")
		assert.EqualValues(t, 1, other.Load(), "scheduleRenewal should leave another connection's renewal")
		time.Sleep(time.Hour)
		synctest.Wait()
		assert.EqualValues(t, 1, second.Load(), "scheduleRenewal should run the connection's latest renewal")
		assert.Zero(t, conn.sent(), "scheduleRenewal should send nothing on the connection")
		assert.Zero(t, otherConn.sent(), "scheduleRenewal should send nothing on another connection")
		assert.False(t, sessions.clearUnlessSuperseded(conn, superseded), "clearUnlessSuperseded should leave a session a later authentication began")
		assert.Equal(t, testAPIKey, sessions.authenticatedKey(conn), "clearUnlessSuperseded should keep the later authentication's key")
		assert.True(t, sessions.clearUnlessSuperseded(conn, authentication), "clearUnlessSuperseded should clear the latest authentication's session")
		assert.Empty(t, sessions.authenticatedKey(conn), "clearUnlessSuperseded should forget the key")
	})
}

func TestWebsocketDerivativesRenewSession(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	refused := &reauthConnection{err: errors.New("refused"), connected: true}
	authentication := ex.derivativesSessions.authenticated(refused, testAPIKey)
	assert.Equal(t, derivativesReauthenticateRetry, ex.wsDerivativesRenewSession(t.Context(), refused, authentication, time.Now().Add(time.Hour)), "a failed renewal should be tried again while the session has time left")
	assert.Equal(t, []string{derivativesAuthMethod}, refused.methods(), "a renewal should send one authentication request")
	assert.Empty(t, ex.derivativesSessions.authenticatedKey(refused), "a failed renewal should leave the connection unauthenticated, so the wrapper uses HTTP")
	assert.Zero(t, refused.closes(), "a failed renewal should not close a connection whose session has time left")
	assert.Zero(t, ex.wsDerivativesRenewSession(t.Context(), refused, authentication, time.Now().Add(time.Second)), "a renewal failing as the session expires should not be tried again")
	assert.Equal(t, []string{derivativesAuthMethod, derivativesAuthMethod}, refused.methods(), "a renewal failing as the session expires should send one authentication request")
	assert.Equal(t, 1, refused.closes(), "a connection whose session expires unrenewed should be closed, for the manager to reconnect it")

	renewed := &reauthConnection{result: json.RawMessage(`{"access_token":"t","expires_in":0}`), connected: true}
	assert.Zero(t, ex.wsDerivativesRenewSession(t.Context(), renewed, ex.derivativesSessions.authenticated(renewed, ""), time.Now().Add(time.Hour)), "a renewed session should not be tried again")
	assert.Equal(t, []string{derivativesAuthMethod}, renewed.methods(), "a renewal should send one authentication request")
	assert.Equal(t, testAPIKey, ex.derivativesSessions.authenticatedKey(renewed), "a renewed session should leave the connection authenticated with the exchange's API key")

	// A renewal a later authentication superseded is not sent
	superseded := &reauthConnection{err: errors.New("refused"), connected: true}
	stale := ex.derivativesSessions.authenticated(superseded, testAPIKey)
	ex.derivativesSessions.authenticated(superseded, testAPIKey)
	assert.Zero(t, ex.wsDerivativesRenewSession(t.Context(), superseded, stale, time.Now()), "a superseded renewal should not be tried")
	assert.Zero(t, superseded.sent(), "a superseded renewal should not be sent")
	assert.Equal(t, testAPIKey, ex.derivativesSessions.authenticatedKey(superseded), "a superseded renewal should keep the later authentication's session")

	closed := &reauthConnection{err: errors.New("refused")}
	assert.Zero(t, ex.wsDerivativesRenewSession(t.Context(), closed, ex.derivativesSessions.authenticated(closed, ""), time.Now()), "a closed connection's session should not be renewed")
	assert.Zero(t, closed.sent(), "a closed connection should not be sent a renewal")
	assert.Zero(t, closed.closes(), "a closed connection should not be closed again")

	t.Run("does not send a renewal superseded twice once the connection is unauthenticated", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conn := &reauthConnection{err: errors.New("refused"), connected: true}
		stale := ex.derivativesSessions.authenticated(conn, testAPIKey)
		ex.derivativesSessions.authenticated(conn, testAPIKey)
		ex.derivativesSessions.authenticated(conn, testAPIKey)
		ex.derivativesSessions.set(conn, "")
		assert.Zero(t, ex.wsDerivativesRenewSession(t.Context(), conn, stale, time.Now()), "a superseded renewal should not be tried once the connection is unauthenticated")
		assert.Zero(t, conn.sent(), "a superseded renewal should not be sent once the connection is unauthenticated")
	})
	t.Run("renews a connection after another connection authenticates", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conn := &reauthConnection{result: json.RawMessage(`{"access_token":"t","expires_in":0}`), connected: true}
		authentication := ex.derivativesSessions.authenticated(conn, testAPIKey)
		ex.derivativesSessions.authenticated(&reauthConnection{connected: true}, testAPIKey)
		assert.Zero(t, ex.wsDerivativesRenewSession(t.Context(), conn, authentication, time.Now().Add(time.Hour)), "a renewed session should not be tried again")
		assert.Equal(t, []string{derivativesAuthMethod}, conn.methods(), "another connection's authentication should not supersede a connection's renewal")
	})
	t.Run("tries a renewal issued no session again", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conn := &reauthConnection{result: json.RawMessage(`null`), connected: true}
		authentication := ex.derivativesSessions.authenticated(conn, testAPIKey)
		assert.Equal(t, derivativesReauthenticateRetry, ex.wsDerivativesRenewSession(t.Context(), conn, authentication, time.Now().Add(time.Hour)), "a renewal issued no session should be tried again while the session has time left")
		assert.Equal(t, []string{derivativesAuthMethod}, conn.methods(), "a renewal should send one authentication request")
		assert.Empty(t, ex.derivativesSessions.authenticatedKey(conn), "a renewal issued no session should leave the connection unauthenticated")
		assert.Zero(t, conn.closes(), "a renewal issued no session should not close a connection whose session has time left")
	})
}

func TestDerivativesWebsocketSessionsAuthenticated(t *testing.T) {
	t.Parallel()
	var sessions derivativesWebsocketSessions
	first, second := &reauthConnection{connected: true}, &reauthConnection{connected: true}
	assert.EqualValues(t, 1, sessions.authenticated(first, "first-key"), "authenticated should number the first authentication")
	assert.EqualValues(t, 2, sessions.authenticated(second, "second-key"), "authenticated should number another connection's authentication after it")
	assert.EqualValues(t, 3, sessions.authenticated(first, "later-key"), "authenticated should number a connection's later authentication anew")
	assert.Equal(t, "later-key", sessions.authenticatedKey(first), "authenticated should record the key a connection last authenticated with")
	assert.Equal(t, "second-key", sessions.authenticatedKey(second), "authenticated should record each connection's own key")
	assert.True(t, sessions.superseded(first, 1), "authenticated should supersede a connection's earlier authentication")
	assert.False(t, sessions.superseded(first, 3), "authenticated should record a connection's last authentication")
	assert.False(t, sessions.superseded(second, 2), "authenticated should keep another connection's authentication")
	first.disconnect()
	sessions.authenticated(second, "second-key")
	assert.Empty(t, sessions.authenticatedKey(first), "authenticated should forget a connection that has closed")
	assert.True(t, sessions.superseded(second, 2), "authenticated should supersede a connection's earlier authentication with the same key")

	t.Run("keeps a key recorded before any authentication", func(t *testing.T) {
		t.Parallel()
		var sessions derivativesWebsocketSessions
		recorded := &reauthConnection{connected: true}
		sessions.set(recorded, "recorded-key")
		sessions.authenticated(&reauthConnection{connected: true}, testAPIKey)
		assert.Equal(t, "recorded-key", sessions.authenticatedKey(recorded), "authenticated should keep another connection's key")
	})
}

func TestDerivativesWebsocketSessionsSuperseded(t *testing.T) {
	t.Parallel()
	var sessions derivativesWebsocketSessions
	conn, otherConn := &reauthConnection{connected: true}, &reauthConnection{connected: true}
	first := sessions.authenticated(conn, testAPIKey)
	sessions.authenticated(otherConn, testAPIKey)
	assert.False(t, sessions.superseded(conn, first), "superseded should not report an authentication for another connection's")
	latest := sessions.authenticated(conn, testAPIKey)
	assert.True(t, sessions.superseded(conn, first), "superseded should report an authentication a later one superseded")
	assert.False(t, sessions.superseded(conn, latest), "superseded should not report the connection's latest authentication")
	sessions.set(conn, "")
	assert.False(t, sessions.superseded(conn, latest), "superseded should not report the latest authentication for its session being cleared, so its renewal can be tried again")
	conn.disconnect()
	sessions.authenticated(otherConn, testAPIKey)
	assert.True(t, sessions.superseded(conn, latest), "superseded should report the authentication of a closed connection once it is forgotten")
}

func TestDerivativesWebsocketSessionsClearUnlessSuperseded(t *testing.T) {
	t.Parallel()
	var sessions derivativesWebsocketSessions
	conn, otherConn := &reauthConnection{connected: true}, &reauthConnection{connected: true}
	first, latest := sessions.authenticated(conn, testAPIKey), sessions.authenticated(conn, testAPIKey)
	sessions.authenticated(otherConn, "other-key")
	assert.False(t, sessions.clearUnlessSuperseded(conn, first), "clearUnlessSuperseded should leave a session a later authentication began")
	assert.Equal(t, testAPIKey, sessions.authenticatedKey(conn), "clearUnlessSuperseded should keep the later authentication's key")
	assert.True(t, sessions.clearUnlessSuperseded(conn, latest), "clearUnlessSuperseded should clear the latest authentication's session")
	assert.Empty(t, sessions.authenticatedKey(conn), "clearUnlessSuperseded should forget the key")
	assert.False(t, sessions.superseded(conn, latest), "clearUnlessSuperseded should leave the authentication the latest, so its renewal can be tried again")
	assert.True(t, sessions.clearUnlessSuperseded(conn, latest), "clearUnlessSuperseded should clear a session already cleared, as each renewal that fails does")
	assert.Equal(t, "other-key", sessions.authenticatedKey(otherConn), "clearUnlessSuperseded should leave another connection's session")

	t.Run("a closed connection already forgotten", func(t *testing.T) {
		t.Parallel()
		var sessions derivativesWebsocketSessions
		closed := &reauthConnection{connected: true}
		authentication := sessions.authenticated(closed, testAPIKey)
		closed.disconnect()
		sessions.authenticated(&reauthConnection{connected: true}, "other-key")
		assert.False(t, sessions.clearUnlessSuperseded(closed, authentication), "clearUnlessSuperseded should clear nothing for a connection since forgotten")
		assert.NotContains(t, sessions.keys, websocket.Connection(closed), "clearUnlessSuperseded should not hold a forgotten connection again")
	})
}

func TestDerivativesWebsocketSessionsSet(t *testing.T) {
	t.Parallel()
	var sessions derivativesWebsocketSessions
	first, second := &reauthConnection{connected: true}, &reauthConnection{connected: true}
	sessions.set(first, "first-key")
	sessions.set(second, "")
	assert.Equal(t, "first-key", sessions.authenticatedKey(first), "set should leave another connection's session")
	first.disconnect()
	sessions.set(second, "second-key")
	assert.Empty(t, sessions.authenticatedKey(first), "set should forget a connection that has closed")
	assert.Equal(t, "second-key", sessions.authenticatedKey(second), "set should record the connection's session")
	authentication := sessions.authenticated(second, "second-key")
	second.disconnect()
	sessions.set(second, "")
	assert.Empty(t, sessions.authenticatedKey(second), "set should forget the connection's session when given no key")
	assert.False(t, sessions.superseded(second, authentication), "set should keep the authentication of the connection it is given, though closed")
}

func TestDerivativesWebsocketSessionsPruneClosed(t *testing.T) {
	t.Parallel()
	t.Run("forgets closed connections and stops their renewals", func(t *testing.T) {
		t.Parallel()
		synctest.Test(t, func(t *testing.T) {
			var sessions derivativesWebsocketSessions
			open, closed, given := &reauthConnection{connected: true}, &reauthConnection{connected: true}, &reauthConnection{connected: true}
			alsoClosed := &reauthConnection{connected: true}
			var m sync.Mutex
			var renewed []websocket.Connection
			for i, conn := range []*reauthConnection{open, closed, alsoClosed, given} {
				// A second apart, so the renewals run in turn
				sessions.scheduleRenewal(conn, sessions.authenticated(conn, testAPIKey), time.Minute+time.Duration(i)*time.Second, func() {
					m.Lock()
					defer m.Unlock()
					renewed = append(renewed, conn)
				})
			}
			closed.disconnect()
			alsoClosed.disconnect()
			given.disconnect()
			sessions.m.Lock()
			sessions.pruneClosed(given)
			sessions.m.Unlock()
			for _, tc := range []struct {
				name string
				conn websocket.Connection
				kept bool
			}{
				{"an open connection", open, true},
				{"a closed connection", closed, false},
				{"another closed connection", alsoClosed, false},
				{"the connection it is given, though closed", given, true},
			} {
				_, hasKey := sessions.keys[tc.conn]
				assert.Equalf(t, tc.kept, hasKey, "pruneClosed should treat the key of %s correctly", tc.name)
				_, hasRenewal := sessions.renewals[tc.conn]
				assert.Equalf(t, tc.kept, hasRenewal, "pruneClosed should treat the renewal of %s correctly", tc.name)
				_, hasAuthentication := sessions.authentications[tc.conn]
				assert.Equalf(t, tc.kept, hasAuthentication, "pruneClosed should treat the authentication of %s correctly", tc.name)
			}
			time.Sleep(2 * time.Minute)
			synctest.Wait()
			assert.Equal(t, []websocket.Connection{open, given}, renewed, "pruneClosed should stop a closed connection's renewal alone")
		})
	})
	t.Run("forgets a closed connection that never authenticated", func(t *testing.T) {
		t.Parallel()
		var sessions derivativesWebsocketSessions
		conn := &reauthConnection{connected: true}
		sessions.set(conn, "")
		require.Contains(t, sessions.keys, websocket.Connection(conn), "set must record the connection")
		conn.disconnect()
		sessions.m.Lock()
		sessions.pruneClosed(nil)
		sessions.m.Unlock()
		assert.NotContains(t, sessions.keys, websocket.Connection(conn), "pruneClosed should forget the key of a connection that never authenticated")
	})
}

func TestDerivativesWebsocketSessionsAuthenticatedKey(t *testing.T) {
	t.Parallel()
	var sessions derivativesWebsocketSessions
	first, second := &reauthConnection{connected: true}, &reauthConnection{connected: true}
	assert.Empty(t, sessions.authenticatedKey(first), "authenticatedKey should report no key for a connection never authenticated")
	sessions.set(first, "first-key")
	sessions.set(second, "")
	assert.Equal(t, "first-key", sessions.authenticatedKey(first), "authenticatedKey should report each connection's own session")
	assert.Empty(t, sessions.authenticatedKey(second), "authenticatedKey should report each connection's own session")
}

// reauthConnectionRequestLimit is well above the requests these tests expect a requestConnection or reauthConnection
// to take; past it each refuses a request, a reauthConnection also disconnecting, so a loop sending too many fails
// rather than running until go test's timeout
const reauthConnectionRequestLimit = 100

// reauthConnectionFrameLimit is well above the pings a connection kept alive every 15 seconds sends in the hour or so
// these tests wait for a renewal; past it a reauthConnection refuses a frame and disconnects
const reauthConnectionFrameLimit = 1000

var errRequestPastLimit = errors.New("request past the test connection's limit")

// reauthConnection is a request connection reporting whether it is connected, safe for a timer to send on, and
// counting the frames and close frames it sends
type reauthConnection struct {
	requestConnection
	connected   bool
	mu          sync.Mutex
	frames      int
	closeFrames int
}

// SendRawMessage counts a frame, refusing it and disconnecting past the limit, and disconnects after a close frame, as
// the gateway closes a connection that sends one
func (c *reauthConnection) SendRawMessage(_ context.Context, _ request.EndpointLimit, messageType int, _ []byte) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.frames++
	if c.frames > reauthConnectionFrameLimit {
		c.connected = false
		return errRequestPastLimit
	}
	if messageType == gws.CloseMessage {
		c.closeFrames++
		c.connected = false
	}
	return nil
}

// closes returns how many close frames the connection has sent
func (c *reauthConnection) closes() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.closeFrames
}

// IsConnected reports whether the connection is connected
func (c *reauthConnection) IsConnected() bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.connected
}

// disconnect marks the connection disconnected, which ends any renewal at its next connection check
func (c *reauthConnection) disconnect() {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.connected = false
}

// SendMessageReturnResponse records a request under the connection's lock, past the limit refusing it and
// disconnecting
func (c *reauthConnection) SendMessageReturnResponse(ctx context.Context, epl request.EndpointLimit, signature, payload any) ([]byte, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.requests) >= reauthConnectionRequestLimit {
		c.connected = false
		c.err = errRequestPastLimit
	}
	return c.requestConnection.SendMessageReturnResponse(ctx, epl, signature, payload)
}

// sent returns how many requests the connection has sent
func (c *reauthConnection) sent() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return len(c.requests)
}

// methods returns the method of each request the connection has sent, in order
func (c *reauthConnection) methods() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	methods := make([]string, len(c.requests))
	for i := range c.requests {
		methods[i] = c.requests[i].Method
	}
	return methods
}

func TestReauthConnectionRequestLimit(t *testing.T) {
	t.Parallel()
	req := &JSONRPCRequest{Method: derivativesAuthMethod}
	refusal := errors.New("refused")
	answering := &reauthConnection{result: json.RawMessage(`{"access_token":"t","expires_in":600}`), connected: true}
	refusing := &reauthConnection{err: refusal, connected: true}
	blocked := &firstAuthBlockedConnection{connected: true, blocked: make(chan struct{}), release: make(chan struct{})}
	close(blocked.release)
	for _, tc := range []struct {
		name string
		conn websocket.Connection
		// connected is left out for requestConnection, which reports no connection state
		connected func() bool
		// refusal is the error a connection refusing every request within the limit gives, and refusesFirst is set for
		// a connection refusing only its first, as a renewal timing out
		refusal      error
		refusesFirst bool
	}{
		{name: "reauthConnection", conn: answering, connected: answering.IsConnected},
		{name: "reauthConnection refusing requests", conn: refusing, connected: refusing.IsConnected, refusal: refusal},
		{name: "requestConnection", conn: &requestConnection{result: json.RawMessage(`["ticker.BTC-PERPETUAL.100ms"]`)}},
		{name: "requestConnection refusing requests", conn: &requestConnection{err: refusal}, refusal: refusal},
		{name: "requestConnection answering with a gateway error", conn: &requestConnection{gatewayError: &DerivativesError{Code: -32602, Message: "Invalid params"}}},
		{name: "firstAuthBlockedConnection", conn: blocked, connected: blocked.IsConnected, refusesFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			// The limit is spelt out, so a limit changed in the fakes fails here
			for n := 1; n <= 100; n++ {
				resp, err := tc.conn.SendMessageReturnResponse(t.Context(), derivativesNonMatchingEPL, nil, req)
				switch {
				case tc.refusal != nil:
					require.ErrorIsf(t, err, tc.refusal, "request %d, within the limit, must be refused with the connection's error", n)
				case n == 1 && tc.refusesFirst:
					require.Error(t, err, "the first request must be refused")
				default:
					require.NoErrorf(t, err, "request %d, within the limit, must not error", n)
					require.NotEmptyf(t, resp, "request %d, within the limit, must be answered", n)
				}
			}
			if tc.connected != nil {
				require.True(t, tc.connected(), "the connection must stay connected up to its limit")
			}
			for range 2 {
				_, err := tc.conn.SendMessageReturnResponse(t.Context(), derivativesNonMatchingEPL, nil, req)
				assert.ErrorIs(t, err, errRequestPastLimit, "a request past the limit should be refused")
				if tc.connected != nil {
					assert.False(t, tc.connected(), "a request past the limit should disconnect the connection")
				}
			}
		})
	}
}

func TestReauthConnectionSendRawMessage(t *testing.T) {
	t.Parallel()
	t.Run("a close frame disconnects the connection", func(t *testing.T) {
		t.Parallel()
		conn := &reauthConnection{connected: true}
		require.NoError(t, conn.SendRawMessage(t.Context(), derivativesNonMatchingEPL, gws.PingMessage, nil), "a ping must be sent")
		require.True(t, conn.IsConnected(), "a ping must leave the connection connected")
		require.NoError(t, conn.SendRawMessage(t.Context(), derivativesNonMatchingEPL, gws.CloseMessage, nil), "a close frame must be sent")
		assert.Equal(t, 1, conn.closes(), "the close frame should be counted")
		assert.False(t, conn.IsConnected(), "a close frame should disconnect the connection")
	})
	t.Run("refuses frames past the limit", func(t *testing.T) {
		t.Parallel()
		conn := &reauthConnection{connected: true}
		// The limit is spelt out, so a limit changed in the fake fails here
		for range 1000 {
			require.NoError(t, conn.SendRawMessage(t.Context(), derivativesNonMatchingEPL, gws.PingMessage, nil), "a frame within the limit must be sent")
		}
		require.True(t, conn.IsConnected(), "the connection must stay connected up to its limit")
		for _, messageType := range []int{gws.PingMessage, gws.CloseMessage} {
			assert.ErrorIsf(t, conn.SendRawMessage(t.Context(), derivativesNonMatchingEPL, messageType, nil), errRequestPastLimit, "a frame of type %d past the limit should be refused", messageType)
			assert.False(t, conn.IsConnected(), "a frame past the limit should disconnect the connection")
		}
		assert.Zero(t, conn.closes(), "a refused close frame should not be counted")
	})
}

func TestWebsocketHandleDerivatives(t *testing.T) {
	t.Parallel()
	t.Run("passes a response to the request awaiting it", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		conn, err := ex.Websocket.CreateTestConnection(derivativesPrivateConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		awaited, err := conn.MatchReturnResponses(t.Context(), uint64(7), 1)
		require.NoError(t, err, "MatchReturnResponses must not error")
		response := []byte(`{"jsonrpc":"2.0","id":7,"result":"ok"}`)
		require.NoError(t, ex.wsHandleDerivatives(t.Context(), conn, response), "wsHandleDerivatives must not error for a response a request awaits")
		select {
		case matched := <-awaited:
			require.NoError(t, matched.Err, "the request must receive its response")
			assert.Equal(t, [][]byte{response}, matched.Responses, "wsHandleDerivatives should pass the response on whole")
		case <-time.After(30 * time.Second):
			require.FailNow(t, "the request must receive its response")
		}
		assert.ErrorIs(t, ex.wsHandleDerivatives(t.Context(), conn, response), websocket.ErrSignatureNotMatched, "wsHandleDerivatives should error for a response no request awaits")
		assert.Empty(t, relayed[any](ex), "wsHandleDerivatives should relay no response")
	})
	t.Run("answers a heartbeat test request alone", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		synctest.Test(t, func(t *testing.T) {
			conn := &reauthConnection{result: json.RawMessage(`{"version":"1.2.26"}`), connected: true}
			require.NoError(t, ex.wsHandleDerivatives(t.Context(), conn, []byte(`{"jsonrpc":"2.0","method":"heartbeat","params":{"type":"heartbeat"}}`)), "wsHandleDerivatives must not error for a heartbeat")
			synctest.Wait()
			assert.Empty(t, conn.methods(), "wsHandleDerivatives should send nothing for a heartbeat")
			require.NoError(t, ex.wsHandleDerivatives(t.Context(), conn, []byte(`{"jsonrpc":"2.0","method":"heartbeat","params":{"type":"test_request"}}`)), "wsHandleDerivatives must not error for a heartbeat test request")
			synctest.Wait()
			assert.Equal(t, []string{"public/test"}, conn.methods(), "wsHandleDerivatives should answer a heartbeat test request")
		})
		assert.Empty(t, relayed[any](ex), "wsHandleDerivatives should relay no heartbeat")
	})
	t.Run("processes a notification", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		require.NoError(t, ex.wsHandleDerivatives(t.Context(), new(stateConnection), testDerivativesNotification("deribit_price_index.btc_usd", `{"index_name":"btc_usd","price":82344.6}`)), "wsHandleDerivatives must not error for a notification")
		assert.Equal(t, []any{&DerivativesWebsocketPriceIndex{IndexName: "btc_usd", Price: 82344.6}}, relayed[any](ex), "wsHandleDerivatives should have the notification's channel handled")
		assert.ErrorIs(t, ex.wsHandleDerivatives(t.Context(), new(stateConnection), testDerivativesNotification("deribit_price_index.btc_usd", `[]`)), errDerivativesMalformedNotification, "wsHandleDerivatives should return the channel's handler's error")
		assert.ErrorIs(t, ex.wsHandleDerivatives(t.Context(), new(stateConnection), testDerivativesNotification("incremental_ticker.BTC-PERPETUAL", `{"type":"change","instrument_name":"BTC-PERPETUAL","best_ask_amount":1}`)), errDerivativesNoTickerSnapshot, "wsHandleDerivatives should return the error of a change to a ticker it holds no snapshot of")
	})
	t.Run("gives a book's handler the connection its change came on", func(t *testing.T) {
		t.Parallel()
		const channel = "book.BTC-PERPETUAL.100ms"
		ex := newWebsocketTestExchange(t)
		conn, err := ex.Websocket.CreateTestConnection(derivativesStreamsConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		snapshot := testDerivativesNotification(channel, `{"type":"snapshot","change_id":10,"instrument_name":"BTC-PERPETUAL","timestamp":1792374088507,"bids":[["new",100,1]],"asks":[["new",101,1]]}`)
		require.NoError(t, ex.wsHandleDerivatives(t.Context(), conn, snapshot), "a snapshot must load")
		gap := testDerivativesNotification(channel, `{"type":"change","change_id":12,"prev_change_id":11,"instrument_name":"BTC-PERPETUAL","timestamp":1792374088600,"bids":[["change",100,2]],"asks":[]}`)
		require.NotPanics(t, func() { err = ex.wsHandleDerivatives(t.Context(), conn, gap) }, "a change out of sequence must have its connection resubscribe the book")
		assert.ErrorIs(t, err, errDerivativesOrderbookOutOfSequence, "wsHandleDerivatives should return the error of a change out of sequence")
	})
	for name, message := range map[string]string{"an unknown method": `{"method":"nonsense"}`, "no method": `{"jsonrpc":"2.0"}`} {
		t.Run("relays a message with "+name+" as unhandled", func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			require.NoErrorf(t, ex.wsHandleDerivatives(t.Context(), new(stateConnection), []byte(message)), "wsHandleDerivatives must not error for a message with %s", name)
			assert.Equalf(t, []any{websocket.UnhandledMessageWarning{Message: ex.Name + websocket.UnhandledMessage + message}}, relayed[any](ex), "wsHandleDerivatives should relay a message with %s as unhandled", name)
			fillDataHandler(t, ex)
			assert.ErrorContainsf(t, ex.wsHandleDerivatives(t.Context(), new(stateConnection), []byte(message)), "channel buffer is full", "wsHandleDerivatives should report a message with %s it cannot relay", name)
		})
	}
	t.Run("errors for a malformed message", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		err := ex.wsHandleDerivatives(t.Context(), new(stateConnection), []byte(`[`))
		assert.ErrorContains(t, err, "could not parse gateway websocket data", "wsHandleDerivatives should error for malformed envelope")
		assert.Error(t, errors.Unwrap(err), "wsHandleDerivatives should wrap the decoding error of a malformed envelope")
		assert.Empty(t, relayed[any](ex), "wsHandleDerivatives should relay nothing for a malformed message")
	})
}

func TestWebsocketDerivativesAnswerHeartbeat(t *testing.T) {
	t.Parallel()
	ex := newWebsocketTestExchange(t)
	conn := &reauthConnection{result: json.RawMessage(`{"version":"1.2.26"}`), connected: true}
	require.NoError(t, ex.wsHandleDerivatives(t.Context(), conn, []byte(`{"jsonrpc":"2.0","method":"heartbeat","params":{"type":"test_request"}}`)), "a heartbeat test request must be handled")
	require.Eventually(t, func() bool { return conn.sent() == 1 }, 30*time.Second, time.Millisecond, "a heartbeat test request must be answered with public/test")
	assert.Equal(t, "public/test", conn.requests[0].Method, "a heartbeat test request should be answered with public/test")
	assert.Nil(t, conn.requests[0].Params, "a heartbeat test request's answer should carry no params")
	require.NoError(t, ex.wsHandleDerivatives(t.Context(), conn, []byte(`{"jsonrpc":"2.0","method":"heartbeat","params":{"type":"heartbeat"}}`)), "a heartbeat must be handled")
	assert.Never(t, func() bool { return conn.sent() != 1 }, 20*time.Millisecond, time.Millisecond, "a heartbeat should need no answer")

	t.Run("answers without holding up the reader", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketTestExchange(t)
		synctest.Test(t, func(t *testing.T) {
			// The answer's request is held until the case ends, as its reply is one the reader has yet to read
			held := &firstAuthBlockedConnection{connected: true, blocked: make(chan struct{}), release: make(chan struct{})}
			// Released on every exit and given a minute on the bubble's clock, so an answer finishing in that time ends
			// inside the bubble
			defer func() {
				close(held.release)
				time.Sleep(time.Minute)
				synctest.Wait()
			}()
			handled := make(chan error, 1)
			start := time.Now()
			go func() {
				handled <- ex.wsHandleDerivatives(t.Context(), held, []byte(`{"jsonrpc":"2.0","method":"heartbeat","params":{"type":"test_request"}}`))
			}()
			select {
			case err := <-handled:
				require.NoError(t, err, "a heartbeat test request must be handled")
				assert.Zero(t, time.Since(start), "a heartbeat test request should be handled without waiting")
			case <-time.After(30 * time.Second):
				require.Fail(t, "a heartbeat test request must be handled without waiting for its answer's reply")
			}
			select {
			case <-held.blocked:
			case <-time.After(30 * time.Second):
				require.Fail(t, "a heartbeat test request must be answered")
			}
		})
	})

	for _, tc := range []struct {
		name         string
		err          error
		gatewayError *DerivativesError
		sends        int
	}{
		{name: "sends an answer the connection refuses once", err: errors.New("refused"), sends: 1},
		{name: "sends an answer the gateway refuses once", gatewayError: &DerivativesError{Code: -32602, Message: "Invalid params"}, sends: 1},
		{name: "sends an answer the gateway asks to retry as often as any request", gatewayError: &DerivativesError{Code: derivativesErrorCodeRetry, Message: "retry"}, sends: derivativesMaximumRequestAttempts},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newWebsocketTestExchange(t)
			synctest.Test(t, func(t *testing.T) {
				refused := &reauthConnection{err: tc.err, gatewayError: tc.gatewayError, connected: true}
				require.NoError(t, ex.wsHandleDerivatives(t.Context(), refused, []byte(`{"jsonrpc":"2.0","method":"heartbeat","params":{"type":"test_request"}}`)), "a heartbeat test request must be handled")
				time.Sleep(time.Minute)
				synctest.Wait()
				assert.Equal(t, slices.Repeat([]string{"public/test"}, tc.sends), refused.methods(), "a refused heartbeat answer should be sent as often as the refusal allows")
			})
		})
	}
}
