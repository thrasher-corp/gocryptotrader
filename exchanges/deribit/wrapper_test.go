package deribit

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/deposit"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fill"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fundingrate"
	"github.com/thrasher-corp/gocryptotrader/exchanges/futures"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/margin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	"github.com/thrasher-corp/gocryptotrader/internal/testing/logtest"
	testutils "github.com/thrasher-corp/gocryptotrader/internal/testing/utils"
	"github.com/thrasher-corp/gocryptotrader/portfolio/withdraw"
	"github.com/thrasher-corp/gocryptotrader/types"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

func TestGetAssetPairByInstrument(t *testing.T) {
	t.Parallel()
	for _, a := range []asset.Item{asset.Spot, asset.Futures, asset.Options, asset.OptionCombo, asset.FutureCombo} {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			pairs, err := e.GetAvailablePairs(a)
			require.NoErrorf(t, err, "GetAvailablePairs must not error for %s", a)
			require.NotEmptyf(t, pairs, "the test config must hold %s pairs", a)
			for _, p := range pairs {
				t.Run(p.String(), func(t *testing.T) {
					t.Parallel()
					instrument := formatPairString(a, p)
					extractedAsset, extractedPair, err := getAssetPairByInstrument(instrument)
					require.NoErrorf(t, err, "getAssetPairByInstrument must not error for %s", instrument)
					formatted, err := e.FormatExchangeCurrency(extractedPair, a)
					require.NoErrorf(t, err, "FormatExchangeCurrency must not error for %s", instrument)
					assert.Equalf(t, p.String(), formatted.String(), "getAssetPairByInstrument should return %s's pair", instrument)
					assert.Equalf(t, a, extractedAsset, "getAssetPairByInstrument should return %s's asset", instrument)
				})
			}
		})
	}
	_, _, err := getAssetPairByInstrument("")
	assert.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "getAssetPairByInstrument should reject an empty instrument")
	_, _, err = getAssetPairByInstrument("thisIsAFakeCurrency")
	assert.ErrorIs(t, err, errUnsupportedInstrumentFormat, "getAssetPairByInstrument should reject an unknown format")
	t.Run("too short for a pair", func(t *testing.T) {
		t.Parallel()
		a, p, err := getAssetPairByInstrument("B-")
		assert.ErrorIs(t, err, currency.ErrCreatingPair, "getAssetPairByInstrument should reject an instrument too short for a pair")
		assert.Equal(t, asset.Empty, a, "getAssetPairByInstrument should return no asset with an error")
		assert.Equal(t, currency.EMPTYPAIR, p, "getAssetPairByInstrument should return no pair with an error")
	})
}

func TestGetAssetFromInstrument(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		instrument string
		exp        asset.Item
		err        error
	}{
		{instrument: "BNB_USDC", exp: asset.Spot},
		{instrument: "BTC-30DEC22", exp: asset.Futures},
		{instrument: "BTCDVOL_USDC-1OCT25", exp: asset.Futures},
		{instrument: "ADA_USDC-PERPETUAL", exp: asset.Futures},
		{instrument: "PAXG_USDC-12SEP25-3320-P", exp: asset.Options},
		{instrument: "ETH-3OCT25-4800-P", exp: asset.Options},
		{instrument: "ETH-FS-26JUN26_26DEC25", exp: asset.FutureCombo},
		{instrument: "BTC-FS-28NOV25_PERP", exp: asset.FutureCombo},
		{instrument: "BTC-USDC-FS-28NOV25_PERP", exp: asset.FutureCombo},
		{instrument: "BTC_USDC-PBUT-31OCT25-90000_100000_102000", exp: asset.OptionCombo},
		{instrument: "BTC_USDC-CS-31OCT25-107000_111000", exp: asset.OptionCombo},
		{instrument: "BTC-ICOND-14NOV25-100000_105000_125000_130000", exp: asset.OptionCombo},
		{instrument: "BTC-PCAL-14NOV25_7NOV25-112000", exp: asset.OptionCombo},
		{instrument: "XRP_USDC-CBUT-26SEP25-2d9_3d2_3d4", exp: asset.OptionCombo},
		{instrument: "ETH-CS-26SEP25-5000_5500", exp: asset.OptionCombo},
		{instrument: "HELLOMOTO", err: errUnsupportedInstrumentFormat},
		{instrument: "hi-my-name-is-moto", err: errUnsupportedInstrumentFormat},
		// A future combo names its two legs after FS, joined by an underscore
		{instrument: "BTC-FS-28NOV25", err: errUnsupportedInstrumentFormat},
		{instrument: "BTC_USDC-FS-28NOV25", err: errUnsupportedInstrumentFormat},
	} {
		t.Run(tc.instrument, func(t *testing.T) {
			t.Parallel()
			a, err := getAssetFromInstrument(tc.instrument)
			require.ErrorIsf(t, err, tc.err, "getAssetFromInstrument must return the expected error for %s", tc.instrument)
			assert.Equalf(t, tc.exp, a, "getAssetFromInstrument should return %s's asset", tc.instrument)
			if tc.err != nil {
				assert.ErrorContainsf(t, err, tc.instrument, "getAssetFromInstrument should name %s in its error", tc.instrument)
			}
		})
	}
}

func TestGetOfflineTradeFee(t *testing.T) {
	t.Parallel()
	assert.InDelta(t, 1.0, getOfflineTradeFee(1000, 2), 1e-12, "getOfflineTradeFee should charge the highest standard rate of 0.05 percent")
}

func TestFormatFuturesTradablePair(t *testing.T) {
	t.Parallel()
	for pair, exp := range map[currency.Pair]string{
		{Delimiter: currency.DashDelimiter, Base: currency.BTC, Quote: currency.NewCode(perpString)}:                    "BTC-PERPETUAL",
		{Delimiter: currency.DashDelimiter, Base: currency.AVAX, Quote: currency.NewCode("USDC-PERPETUAL")}:             "AVAX_USDC-PERPETUAL",
		{Delimiter: currency.DashDelimiter, Base: currency.ETH, Quote: currency.NewCode("30DEC22")}:                     "ETH-30DEC22",
		{Delimiter: currency.DashDelimiter, Base: currency.SOL, Quote: currency.NewCode("30DEC22")}:                     "SOL-30DEC22",
		{Delimiter: currency.DashDelimiter, Base: currency.NewCode("BTCDVOL"), Quote: currency.NewCode("USDC-28JUN23")}: "BTCDVOL_USDC-28JUN23",
	} {
		t.Run(pair.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, formatFuturesTradablePair(pair), "formatFuturesTradablePair should format %s", exp)
		})
	}
}

func TestOptionPairToString(t *testing.T) {
	t.Parallel()
	for pair, exp := range map[currency.Pair]string{
		{Delimiter: currency.DashDelimiter, Base: currency.BTC, Quote: currency.NewCode("30MAY24-61000-C")}:      "BTC-30MAY24-61000-C",
		{Delimiter: currency.DashDelimiter, Base: currency.ETH, Quote: currency.NewCode("1JUN24-3200-P")}:        "ETH-1JUN24-3200-P",
		{Delimiter: currency.DashDelimiter, Base: currency.SOL, Quote: currency.NewCode("USDC-31MAY24-162-P")}:   "SOL_USDC-31MAY24-162-P",
		{Delimiter: currency.DashDelimiter, Base: currency.MATIC, Quote: currency.NewCode("USDC-6APR24-0d98-P")}: "MATIC_USDC-6APR24-0d98-P",
		{Delimiter: currency.DashDelimiter, Base: currency.MATIC, Quote: currency.NewCode("USDC-8JUN24-0D99-P")}: "MATIC_USDC-8JUN24-0d99-P",
		{Delimiter: currency.DashDelimiter, Base: currency.MATIC, Quote: currency.NewCode("USDC-6DEC29-0D87-C")}: "MATIC_USDC-6DEC29-0d87-C",
		// Too short to name an expiry and a strike
		{Delimiter: currency.DashDelimiter, Base: currency.BTC, Quote: currency.USDC}: "BTC-USDC",
	} {
		t.Run(pair.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, optionPairToString(pair), "optionPairToString should format %s", exp)
		})
	}
}

func TestOptionComboPairToString(t *testing.T) {
	t.Parallel()
	for pair, exp := range map[currency.Pair]string{
		{Delimiter: currency.DashDelimiter, Base: currency.NewCode("XRP"), Quote: currency.NewCode("USDC-CS-26SEP25-3D3_3D5")}:    "XRP_USDC-CS-26SEP25-3d3_3d5",
		{Delimiter: currency.DashDelimiter, Base: currency.BTC, Quote: currency.NewCode("USDC-PBUT-31OCT25-90000_100000_102000")}: "BTC_USDC-PBUT-31OCT25-90000_100000_102000",
		{Delimiter: currency.DashDelimiter, Base: currency.ETH, Quote: currency.NewCode("CS-26SEP25-5000_5500")}:                  "ETH-CS-26SEP25-5000_5500",
		{Delimiter: currency.DashDelimiter, Base: currency.BTC, Quote: currency.NewCode("PCAL-14NOV25_7NOV25-112000")}:            "BTC-PCAL-14NOV25_7NOV25-112000",
		{Delimiter: currency.DashDelimiter, Base: currency.BTC, Quote: currency.NewCode("STRG-21OCT22")}:                          "BTC-STRG-21OCT22",
		{Delimiter: currency.DashDelimiter, Base: currency.BTC, Quote: currency.NewCode("USDC-STRG-21OCT22")}:                     "BTC_USDC-STRG-21OCT22",
		{Delimiter: currency.DashDelimiter, Base: currency.BTC, Quote: currency.NewCode("USDT-CS-26SEP25-107000_111000")}:         "BTC_USDT-CS-26SEP25-107000_111000",
	} {
		t.Run(pair.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, optionComboPairToString(pair), "optionComboPairToString should format %s", exp)
		})
	}
}

func TestFutureComboPairToString(t *testing.T) {
	t.Parallel()
	for pair, exp := range map[currency.Pair]string{
		{Delimiter: currency.DashDelimiter, Base: currency.BTC, Quote: currency.NewCode("FS-28NOV25_PERP")}:      "BTC-FS-28NOV25_PERP",
		{Delimiter: currency.DashDelimiter, Base: currency.ETH, Quote: currency.NewCode("FS-28NOV25_PERP")}:      "ETH-FS-28NOV25_PERP",
		{Delimiter: currency.DashDelimiter, Base: currency.BTC, Quote: currency.NewCode("FS-30JAN26_26DEC25")}:   "BTC-FS-30JAN26_26DEC25",
		{Delimiter: currency.DashDelimiter, Base: currency.BTC, Quote: currency.NewCode("USDC-FS-28NOV25_PERP")}: "BTC_USDC-FS-28NOV25_PERP",
		{Delimiter: currency.DashDelimiter, Base: currency.ETH, Quote: currency.NewCode("USDC-FS-28NOV25_PERP")}: "ETH_USDC-FS-28NOV25_PERP",
		// A pair without a dash, one quoted in another currency, and one with the USDC prefix but no dash after it, are left
		// as they are
		{Base: currency.BTC, Quote: currency.USDT}:                                                               "BTCUSDT",
		{Delimiter: currency.DashDelimiter, Base: currency.BTC, Quote: currency.NewCode("USDC-PERPETUAL")}:       "BTC-USDC-PERPETUAL",
		{Delimiter: currency.DashDelimiter, Base: currency.BTC, Quote: currency.NewCode("USDT-FS-28NOV25_PERP")}: "BTC-USDT-FS-28NOV25_PERP",
		// Too short after the first dash to hold the prefix
		{Delimiter: currency.DashDelimiter, Base: currency.BTC, Quote: currency.NewCode("FS")}: "BTC-FS",
		{Delimiter: currency.DashDelimiter, Base: currency.BTC, Quote: currency.USDC}:          "BTC-USDC",
	} {
		t.Run(pair.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, futureComboPairToString(pair), "futureComboPairToString should format %s", exp)
		})
	}
}

func TestFormatPairString(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		a    asset.Item
		pair currency.Pair
		exp  string
	}{
		{a: asset.Spot, pair: currency.NewPair(currency.BTC, currency.USDC), exp: "BTC_USDC"},
		{a: asset.Futures, pair: currency.NewPair(currency.BTC, currency.NewCode("USDC-PERPETUAL")), exp: "BTC_USDC-PERPETUAL"},
		{a: asset.Futures, pair: currency.NewPair(currency.BTC, currency.NewCode(perpString)), exp: "BTC-PERPETUAL"},
		{a: asset.Futures, pair: currency.NewPair(currency.BTC, currency.NewCode("USDC-27MAR26")), exp: "BTC_USDC-27MAR26"},
		{a: asset.Options, pair: currency.NewPair(currency.NewCode("PAXG"), currency.NewCode("USDC-30MAY25")), exp: "PAXG_USDC-30MAY25"},
		{a: asset.Options, pair: currency.NewPair(currency.BTC, currency.NewCode("14JUN24-62000-C")), exp: "BTC-14JUN24-62000-C"},
		{a: asset.OptionCombo, pair: currency.NewPair(currency.BTC, currency.NewCode("USDC-PCOND-7MAR26-65500_66000_70000_70500")), exp: "BTC_USDC-PCOND-7MAR26-65500_66000_70000_70500"},
		{a: asset.FutureCombo, pair: currency.NewPair(currency.BTC, currency.NewCode("USDC-FS-27MAR26_PERP")), exp: "BTC_USDC-FS-27MAR26_PERP"},
	} {
		t.Run(tc.exp, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, formatPairString(tc.a, tc.pair), "formatPairString should format %s %s", tc.a, tc.exp)
		})
	}
}

func TestTimeInForceFromString(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name        string
		timeInForce string
		postOnly    bool
		exp         order.TimeInForce
		err         error
	}{
		{name: "good till cancelled", timeInForce: "good_til_cancelled", exp: order.GoodTillCancel},
		{name: "good till cancelled post only", timeInForce: "good_til_cancelled", postOnly: true, exp: order.GoodTillCancel | order.PostOnly},
		{name: "good till day", timeInForce: "good_til_day", exp: order.GoodTillDay},
		{name: "good till day post only", timeInForce: "good_til_day", postOnly: true, exp: order.GoodTillDay | order.PostOnly},
		{name: "fill or kill", timeInForce: "fill_or_kill", exp: order.FillOrKill},
		{name: "immediate or cancel", timeInForce: "immediate_or_cancel", exp: order.ImmediateOrCancel},
		{name: "unknown", timeInForce: "abcd", exp: order.UnknownTIF, err: order.ErrInvalidTimeInForce},
		{name: "empty", exp: order.UnknownTIF},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tif, err := timeInForceFromString(tc.timeInForce, tc.postOnly)
			require.ErrorIsf(t, err, tc.err, "timeInForceFromString must return the expected error for %q", tc.timeInForce)
			assert.Equalf(t, tc.exp, tif, "timeInForceFromString should convert %q with post only %t", tc.timeInForce, tc.postOnly)
		})
	}
}

func TestGetResolutionFromInterval(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		interval kline.Interval
		exp      string
		err      error
	}{
		{interval: kline.HundredMilliseconds, exp: "100ms"},
		{interval: kline.OneMin, exp: "1"},
		{interval: kline.ThreeMin, exp: "3"},
		{interval: kline.FiveMin, exp: "5"},
		{interval: kline.TenMin, exp: "10"},
		{interval: kline.FifteenMin, exp: "15"},
		{interval: kline.ThirtyMin, exp: "30"},
		{interval: kline.OneHour, exp: "60"},
		{interval: kline.TwoHour, exp: "120"},
		{interval: kline.ThreeHour, exp: "180"},
		{interval: kline.SixHour, exp: "360"},
		{interval: kline.TwelveHour, exp: "720"},
		{interval: kline.OneDay, exp: "1D"},
		{interval: kline.Raw, exp: "raw"},
		{interval: kline.FourHour, err: kline.ErrUnsupportedInterval},
	} {
		t.Run(tc.interval.Short(), func(t *testing.T) {
			t.Parallel()
			resolution, err := e.GetResolutionFromInterval(tc.interval)
			require.ErrorIsf(t, err, tc.err, "GetResolutionFromInterval must return the expected error for %s", tc.interval)
			assert.Equalf(t, tc.exp, resolution, "GetResolutionFromInterval should convert %s", tc.interval)
		})
	}
}

// TestQuoteVolume pins which instruments have a quote volume to report. get_instruments gives
// quote_currency USD for a future, BTC for a BTC option and USDC for a USDC one, and Deribit serves
// volume_notional only where that currency is the one volume_usd is denominated in
func TestQuoteVolume(t *testing.T) {
	t.Parallel()
	const volumeUSD = 4.7
	for _, a := range []asset.Item{asset.Options, asset.OptionCombo} {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			// a BTC quoted option: Deribit serves no volume_notional, its premium turnover in BTC
			assert.Zerof(t, quoteVolume(volumeUSD, 0, a), "%s quoted in the base currency should report no turnover, having none in it", a)
			// a USDC quoted one, where volume_notional is that turnover
			assert.Equalf(t, 23.25, quoteVolume(23.25, 23.25, a), "%s quoted in USDC should report volume_notional", a)
		})
	}
	for _, a := range []asset.Item{asset.Futures, asset.FutureCombo, asset.Spot} {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, volumeUSD, quoteVolume(volumeUSD, 0, a), "%s should fall back to volume_usd where no volume_notional is served", a)
			// A USDC quoted instrument, where volume_usd differs by the USDC price
			assert.Equalf(t, 27088304.60512001, quoteVolume(27085692.54, 27088304.60512001, a),
				"%s quoted in USDC should report volume_notional rather than volume_usd", a)
			t.Run("volume_notional below one", func(t *testing.T) {
				t.Parallel()
				assert.Equalf(t, 0.25, quoteVolume(volumeUSD, 0.25, a), "%s should report a volume_notional below one", a)
			})
		})
	}
}

func TestIsPerpetualFutureCurrency(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		a    asset.Item
		pair currency.Pair
		exp  bool
		err  error
	}{
		{name: "empty pair", a: asset.Spot, err: currency.ErrCurrencyPairEmpty},
		{name: "spot", a: asset.Spot, pair: currency.NewPairWithDelimiter("ETH", "BTC", currency.UnderscoreDelimiter)},
		{name: "inverse perpetual", a: asset.Futures, pair: currency.NewPair(currency.BTC, currency.NewCode(perpString)), exp: true},
		{name: "linear perpetual", a: asset.Futures, pair: currency.NewPair(currency.BTC, currency.NewCode("USDC-PERPETUAL")), exp: true},
		{name: "dated future", a: asset.Futures, pair: currency.NewPair(currency.BTC, currency.NewCode("27MAR26"))},
		{name: "future combo with a perpetual leg", a: asset.FutureCombo, pair: currency.NewPair(currency.BTC, currency.NewCode("FS-27SEP24_PERP"))},
		{name: "perpetual named as a future combo", a: asset.FutureCombo, pair: currency.NewPair(currency.BTC, currency.NewCode(perpString))},
		{name: "option combo", a: asset.OptionCombo, pair: currency.NewPair(currency.BTC, currency.NewCode("STRG-21OCT22"))},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			isPerpetual, err := e.IsPerpetualFutureCurrency(tc.a, tc.pair)
			require.ErrorIsf(t, err, tc.err, "IsPerpetualFutureCurrency must return the expected error for %s %s", tc.a, tc.pair)
			assert.Equalf(t, tc.exp, isPerpetual, "IsPerpetualFutureCurrency should report %s %s", tc.a, tc.pair)
		})
	}
}

func TestGetCurrencyTradeURL(t *testing.T) {
	t.Parallel()
	_, err := e.GetCurrencyTradeURL(t.Context(), asset.Spot, currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetCurrencyTradeURL must reject an empty pair")
	for _, a := range e.GetAssetTypes(false) {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			pairs, err := e.CurrencyPairs.GetPairs(a, false)
			require.NoErrorf(t, err, "GetPairs must not error for %s", a)
			require.NotEmptyf(t, pairs, "the test config must hold %s pairs", a)
			resp, err := e.GetCurrencyTradeURL(t.Context(), a, pairs[0])
			require.NoErrorf(t, err, "GetCurrencyTradeURL must not error for %s", a)
			assert.NotEmptyf(t, resp, "GetCurrencyTradeURL should return a URL for %s", a)
		})
	}
	for _, tc := range []struct {
		name string
		a    asset.Item
		pair currency.Pair
		exp  string
	}{
		{name: "linear perpetual", a: asset.Futures, pair: currency.NewPair(currency.BTC, currency.NewCode("USDC-PERPETUAL")), exp: "https://www.deribit.com/futures/BTC_USDC-PERPETUAL"},
		{name: "inverse perpetual", a: asset.Futures, pair: currency.NewPair(currency.BTC, currency.NewCode(perpString)), exp: "https://www.deribit.com/futures/BTC-PERPETUAL"},
		{name: "dated future", a: asset.Futures, pair: currency.NewPairWithDelimiter("btc", "25dec26", currency.DashDelimiter), exp: "https://www.deribit.com/futures/BTC-25DEC26"},
		{name: "spot pair", a: asset.Spot, pair: currency.NewPair(currency.BTC, currency.USDC), exp: "https://www.deribit.com/spot/BTC_USDC"},
		{name: "call option", a: asset.Options, pair: currency.NewPair(currency.BTC, currency.NewCode("14JUN24-62000-C")), exp: "https://www.deribit.com/options/BTC/BTC-14JUN24"},
		{name: "lower case put option", a: asset.Options, pair: currency.NewPair(currency.BTC, currency.NewCode("14jun24-62000-p")), exp: "https://www.deribit.com/options/BTC/BTC-14JUN24"},
		{name: "put option with its delimiter", a: asset.Options, pair: currency.NewPairWithDelimiter("ETH", "14JUN24-3200-P", currency.DashDelimiter), exp: "https://www.deribit.com/options/ETH/ETH-14JUN24"},
		{name: "option of an unknown type", a: asset.Options, pair: currency.NewPair(currency.BTC, currency.NewCode("14JUN24-62000-X")), exp: "https://www.deribit.com/options/BTC"},
		{name: "option without an expiry", a: asset.Options, pair: currency.NewPair(currency.BTC, currency.NewCode("C")), exp: "https://www.deribit.com/options/BTC"},
		{name: "linear call option", a: asset.Options, pair: currency.NewPairWithDelimiter("XRP", "USDC-25DEC26-1d7-C", currency.UnderscoreDelimiter), exp: "https://www.deribit.com/options/XRP_USDC/XRP_USDC-25DEC26"},
		{name: "lower case linear put option", a: asset.Options, pair: currency.NewPair(currency.NewCode("sol"), currency.NewCode("usdc-25dec26-120-p")), exp: "https://www.deribit.com/options/SOL_USDC/SOL_USDC-25DEC26"},
		{name: "lower case future combo", a: asset.FutureCombo, pair: currency.NewPairWithDelimiter("btc", "FS-25DEC26_PERP", currency.DashDelimiter), exp: "https://www.deribit.com/futures-spreads/BTC-FS-25DEC26_PERP"},
		{name: "linear future combo", a: asset.FutureCombo, pair: currency.NewPairWithDelimiter("ETH", "USDC-FS-25DEC26_PERP", currency.UnderscoreDelimiter), exp: "https://www.deribit.com/futures-spreads/ETH_USDC-FS-25DEC26_PERP"},
		{name: "future combo without its delimiter", a: asset.FutureCombo, pair: currency.NewPair(currency.BTC, currency.NewCode("FS-23DEC26_PERP")), exp: "https://www.deribit.com/futures-spreads/BTC-FS-23DEC26_PERP"},
		{name: "linear future combo with another delimiter", a: asset.FutureCombo, pair: currency.NewPairWithDelimiter("eth", "usdc-fs-25dec26_perp", currency.DashDelimiter), exp: "https://www.deribit.com/futures-spreads/ETH_USDC-FS-25DEC26_PERP"},
		{name: "lower case option combo", a: asset.OptionCombo, pair: currency.NewPairWithDelimiter("btc", "CS-26MAR27-100000_130000", currency.DashDelimiter), exp: "https://www.deribit.com/combos/BTC"},
		{name: "linear option combo", a: asset.OptionCombo, pair: currency.NewPairWithDelimiter("XRP", "USDC-CSR12-25DEC26-1d15_1d25", currency.UnderscoreDelimiter), exp: "https://www.deribit.com/combos/XRP_USDC"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			resp, err := e.GetCurrencyTradeURL(t.Context(), tc.a, tc.pair)
			require.NoErrorf(t, err, "GetCurrencyTradeURL must not error for %s %s", tc.a, tc.pair)
			assert.Equalf(t, tc.exp, resp, "GetCurrencyTradeURL should link %s %s", tc.a, tc.pair)
		})
	}
	_, err = e.GetCurrencyTradeURL(t.Context(), asset.Margin, currency.NewBTCUSDT())
	assert.ErrorIs(t, err, asset.ErrNotSupported, "GetCurrencyTradeURL should reject an unsupported asset")

	t.Run("an asset holding pairs without a trade page", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		format := &currency.PairFormat{Uppercase: true}
		require.NoError(t, ex.CurrencyPairs.Store(asset.Margin, &currency.PairStore{RequestFormat: format, ConfigFormat: format}), "Store must not error")
		_, err := ex.GetCurrencyTradeURL(t.Context(), asset.Margin, currency.NewBTCUSDT())
		assert.ErrorIs(t, err, asset.ErrNotSupported, "GetCurrencyTradeURL should link no page for an asset Deribit has none for")
	})
}

func TestOrderDetail(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	var o *OrderResponse
	require.NoError(t, json.Unmarshal([]byte(`{"order_id":"ETH-584849853","order_state":"open","order_type":"stop_limit","time_in_force":"good_til_cancelled","instrument_name":"ETH-PERPETUAL","creation_timestamp":1550659803407,"last_update_timestamp":1550659803470,`+
		`"direction":"sell","price":140,"label":" Client 1 ","post_only":true,"reduce_only":true,"amount":40,"filled_amount":10,"average_price":141.5,"trigger_price":145,`+mockOtherOrderFields+`}`), &o), "Decoding the order must not error")
	detail, err := ex.orderDetail(o)
	require.NoError(t, err, "orderDetail must not error")
	exp := &order.Detail{
		Exchange:             ex.Name,
		OrderID:              "ETH-584849853",
		ClientOrderID:        " Client 1 ",
		Pair:                 currency.NewPairWithDelimiter("ETH", perpString, currency.DashDelimiter),
		AssetType:            asset.Futures,
		Side:                 order.Sell,
		Type:                 order.StopLimit,
		Status:               order.PartiallyFilled,
		TimeInForce:          order.GoodTillCancel | order.PostOnly,
		ReduceOnly:           true,
		Price:                140,
		TriggerPrice:         145,
		Amount:               40,
		ExecutedAmount:       10,
		RemainingAmount:      30,
		AverageExecutedPrice: 141.5,
		Date:                 time.UnixMilli(1550659803407),
		LastUpdated:          time.UnixMilli(1550659803470),
	}
	assert.Equal(t, exp, detail, "orderDetail should convert every field")

	for _, originalOrderType := range []string{OrderTypeMarket, OrderTypeMarketLimit} {
		t.Run(subtestName(originalOrderType), func(t *testing.T) {
			t.Parallel()
			held := *o
			held.OrderType = OrderTypeLimit
			held.OriginalOrderType = originalOrderType
			detail, err := ex.orderDetail(&held)
			require.NoErrorf(t, err, "orderDetail must not error for a %s order held as a limit order", originalOrderType)
			heldExp := *exp
			heldExp.Type = order.Market
			assert.Equalf(t, &heldExp, detail, "orderDetail should convert a %s order held as a limit order as a market order", originalOrderType)
		})
	}

	for _, tc := range []struct {
		state     string
		triggered bool
		exp       order.Status
	}{
		{state: "open", triggered: true, exp: order.Open},
		{state: "untriggered", exp: order.Pending},
	} {
		t.Run("an unfilled "+tc.state+" trigger order that is reduce only but not post only", func(t *testing.T) {
			t.Parallel()
			unfilled := *o
			unfilled.OrderState, unfilled.Triggered = tc.state, tc.triggered
			unfilled.FilledAmount, unfilled.AveragePrice, unfilled.PostOnly = 0, 0, false
			detail, err := ex.orderDetail(&unfilled)
			require.NoError(t, err, "orderDetail must not error")
			unfilledExp := *exp
			unfilledExp.Status, unfilledExp.TimeInForce = tc.exp, order.GoodTillCancel
			unfilledExp.ExecutedAmount, unfilledExp.RemainingAmount, unfilledExp.AverageExecutedPrice = 0, 40, 0
			assert.Equal(t, &unfilledExp, detail, "orderDetail should take neither the trigger price as a fill nor reduce only as post only")
		})
	}

	for _, tc := range []struct {
		name   string
		mutate func(*OrderResponse)
		err    error
	}{
		{name: "unknown instrument", mutate: func(o *OrderResponse) { o.InstrumentName = "ETH" }, err: errUnsupportedInstrumentFormat},
		{name: "unknown direction", mutate: func(o *OrderResponse) { o.Direction = "up" }, err: order.ErrSideIsInvalid},
		{name: "unknown order type", mutate: func(o *OrderResponse) { o.OrderType = "iceberg" }, err: errUnsupportedOrderType},
		{name: "unknown original order type", mutate: func(o *OrderResponse) { o.OriginalOrderType = "iceberg" }, err: errUnsupportedOrderType},
		{name: "unknown order state", mutate: func(o *OrderResponse) { o.OrderState = "lost" }, err: errUnsupportedOrderStatus},
		{name: "unknown time in force", mutate: func(o *OrderResponse) { o.TimeInForce = "forever" }, err: order.ErrInvalidTimeInForce},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			bad := *o
			tc.mutate(&bad)
			_, err := ex.orderDetail(&bad)
			assert.ErrorIs(t, err, tc.err, "orderDetail should return the conversion failure")
		})
	}
}

func TestOrderDetailForPair(t *testing.T) {
	t.Parallel()
	const dash, slash = currency.DashDelimiter, currency.ForwardSlashDelimiter
	for _, tc := range []struct {
		name       string
		instrument string
		pair       currency.Pair
		a          asset.Item
		// kept is whether the pair given names the instrument with its asset
		kept bool
	}{
		{name: "an inverse perpetual", instrument: "BTC-PERPETUAL", pair: currency.NewPairWithDelimiter("BTC", "PERPETUAL", slash).Lower(), a: asset.Futures, kept: true},
		{name: "a linear perpetual split at its underscore", instrument: "BTC_USDC-PERPETUAL", pair: currency.NewPairWithDelimiter("BTC", "USDC-PERPETUAL", dash), a: asset.Futures, kept: true},
		{name: "a linear perpetual split at its dash", instrument: "BTC_USDC-PERPETUAL", pair: currency.NewPairWithDelimiter("BTC_USDC", "PERPETUAL", dash), a: asset.Futures, kept: true},
		{name: "a linear future split at its dash", instrument: "ETH_USDC-25DEC26", pair: currency.NewPairWithDelimiter("ETH_USDC", "25DEC26", dash), a: asset.Futures, kept: true},
		{name: "a linear option split at its first dash", instrument: "BTC_USDC-25DEC26-60000-C", pair: currency.NewPairWithDelimiter("BTC_USDC", "25DEC26-60000-C", dash), a: asset.Options, kept: true},
		{name: "a linear future combo split at its first dash", instrument: "BTC_USDC-FS-25DEC26_PERP", pair: currency.NewPairWithDelimiter("BTC_USDC", "FS-25DEC26_PERP", dash), a: asset.FutureCombo, kept: true},
		{name: "a linear option combo split at its first dash", instrument: "BTC_USDC-PS-25DEC26-113000_111000", pair: currency.NewPairWithDelimiter("BTC_USDC", "PS-25DEC26-113000_111000", dash), a: asset.OptionCombo, kept: true},
		{name: "another contract", instrument: "BTC_USDC-PERPETUAL", pair: currency.NewPairWithDelimiter("ETH_USDC", "PERPETUAL", dash), a: asset.Futures},
		{name: "another asset", instrument: "BTC-FS-25DEC26_PERP", pair: currency.NewPairWithDelimiter("BTC-FS-25DEC26", "PERP", currency.UnderscoreDelimiter), a: asset.Spot},
		{name: "an asset Deribit does not trade", instrument: "BTC-PERPETUAL", pair: currency.NewPairWithDelimiter("BTC", "PERPETUAL", slash), a: asset.Margin},
		{name: "no pair", instrument: "BTC-PERPETUAL", a: asset.Futures},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			o := &OrderResponse{OrderID: "1", InstrumentName: tc.instrument, Direction: "buy", OrderType: "limit", OrderState: "open", TimeInForce: "good_til_cancelled", Amount: 10}
			exp, err := e.orderDetail(o)
			require.NoError(t, err, "orderDetail must not error")
			if tc.kept {
				exp.Pair = tc.pair
			}
			detail, err := e.orderDetailForPair(o, tc.pair, tc.a)
			require.NoError(t, err, "orderDetailForPair must not error")
			assert.Equal(t, exp, detail, "orderDetailForPair should convert the order as orderDetail does, under the pair given only when it names the order's instrument with its asset")
		})
	}
	_, err := e.orderDetailForPair(&OrderResponse{InstrumentName: "BTC"}, currency.EMPTYPAIR, asset.Futures)
	assert.ErrorIs(t, err, errUnsupportedInstrumentFormat, "orderDetailForPair should return the error of an order it cannot convert")
}

func TestUserTradeFill(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	var userTrade *UserTradeResponse
	require.NoError(t, json.Unmarshal([]byte(`{"trade_id":"48079254","instrument_name":"BTC-PERPETUAL","timestamp":1590484156350,"order_id":"4008965646","direction":"buy","price":8954,"amount":20,"label":"client-2",`+
		`"order_type":"limit","original_order_type":"market","fee":0.00000112,"fee_currency":"BTC","liquidity":"T",`+mockOtherTradeFields+`}`), &userTrade), "Decoding the trade must not error")
	data, err := ex.userTradeFill(userTrade)
	require.NoError(t, err, "userTradeFill must not error")
	exp := &fill.Data{
		ID:            "48079254",
		TradeID:       "48079254",
		Timestamp:     time.UnixMilli(1590484156350),
		Exchange:      ex.Name,
		AssetType:     asset.Futures,
		CurrencyPair:  currency.NewPairWithDelimiter("BTC", perpString, currency.DashDelimiter),
		Side:          order.Buy,
		OrderID:       "4008965646",
		ClientOrderID: "client-2",
		Price:         8954,
		Amount:        20,
	}
	assert.Equal(t, exp, data, "userTradeFill should convert every field")
	t.Run("a trade of an amount below one", func(t *testing.T) {
		t.Parallel()
		small := *userTrade
		small.InstrumentName, small.Price, small.Amount = "BTC-25DEC26-45000-C", 0.0405, 0.1
		data, err := ex.userTradeFill(&small)
		require.NoError(t, err, "userTradeFill must not error")
		assert.Equal(t, 0.0405, data.Price, "userTradeFill should keep the price's fraction")
		assert.Equal(t, 0.1, data.Amount, "userTradeFill should keep the amount's fraction")
	})

	bad := *userTrade
	bad.InstrumentName = "BTC"
	_, err = ex.userTradeFill(&bad)
	assert.ErrorIs(t, err, errUnsupportedInstrumentFormat, "userTradeFill should reject an instrument it cannot resolve")
	bad = *userTrade
	bad.Direction = "up"
	_, err = ex.userTradeFill(&bad)
	assert.ErrorIs(t, err, order.ErrSideIsInvalid, "userTradeFill should reject an unknown direction")
}

func TestParseOrderType(t *testing.T) {
	t.Parallel()
	for orderType, exp := range map[string]order.Type{
		"limit":         order.Limit,
		"market":        order.Market,
		"market_limit":  order.Market,
		"stop_limit":    order.StopLimit,
		"stop_market":   order.StopMarket,
		"take_limit":    order.TakeProfitLimit,
		"take_market":   order.TakeProfitMarket,
		"trailing_stop": order.TrailingStop,
		"liquidation":   order.Liquidation,
	} {
		t.Run(subtestName(orderType), func(t *testing.T) {
			t.Parallel()
			parsed, err := parseOrderType(orderType)
			require.NoErrorf(t, err, "parseOrderType must not error for %s", orderType)
			assert.Equalf(t, exp, parsed, "parseOrderType should convert %s", orderType)
		})
	}
	for _, orderType := range []string{"", "LIMIT"} {
		t.Run(subtestName(orderType), func(t *testing.T) {
			t.Parallel()
			_, err := parseOrderType(orderType)
			assert.ErrorIsf(t, err, errUnsupportedOrderType, "parseOrderType should reject %q, a type Deribit does not send", orderType)
		})
	}
}

func TestParseOrderStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		state  string
		filled float64
		exp    order.Status
	}{
		{name: "open", state: "open", exp: order.Open},
		{name: "open partly filled", state: "open", filled: 1, exp: order.PartiallyFilled},
		{name: "speed bumped", state: "speed_bumped", exp: order.Open},
		{name: "speed bumped partly filled", state: "speed_bumped", filled: 1, exp: order.PartiallyFilled},
		{name: "open filled by a fraction", state: "open", filled: 0.5, exp: order.PartiallyFilled},
		{name: "speed bumped filled by a fraction", state: "speed_bumped", filled: 0.5, exp: order.PartiallyFilled},
		{name: "triggered", state: "triggered", exp: order.Closed},
		{name: "triggered partly filled", state: "triggered", filled: 1, exp: order.Closed},
		{name: "untriggered", state: "untriggered", exp: order.Pending},
		{name: "filled", state: "filled", filled: 1, exp: order.Filled},
		{name: "cancelled", state: "cancelled", exp: order.Cancelled},
		{name: "cancelled partly filled", state: "cancelled", filled: 1, exp: order.PartiallyFilledCancelled},
		{name: "cancelled filled by a fraction", state: "cancelled", filled: 0.5, exp: order.PartiallyFilledCancelled},
		{name: "rejected", state: "rejected", exp: order.Rejected},
		{name: "archived", state: "archive", filled: 1, exp: order.Closed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			status, err := parseOrderStatus(tc.state, tc.filled)
			require.NoErrorf(t, err, "parseOrderStatus must not error for %s", tc.state)
			assert.Equalf(t, tc.exp, status, "parseOrderStatus should convert %s with %v filled", tc.state, tc.filled)
		})
	}
	for _, state := range []string{"", "pending", "Open"} {
		t.Run("undocumented state "+subtestName(state), func(t *testing.T) {
			t.Parallel()
			_, err := parseOrderStatus(state, 0)
			assert.ErrorIsf(t, err, errUnsupportedOrderStatus, "parseOrderStatus should reject %q, a state Deribit does not send", state)
		})
	}
}

const (
	// mockWrapperOptionCombo is the option combo the mock wrapper responses were recorded for
	mockWrapperOptionCombo = "BTC-CS-26MAR27-100000_130000"
	// wrapperTradesSpot is the spot pair the trade tape tests use, as Deribit serves no trade tape for the spot it routes
	// to Coinbase Exchange, such as BTC_USDC
	wrapperTradesSpot = "ETH_BTC"
	// mockHistoricTradesStart and mockHistoricTradesEnd bound the minute of BTC-PERPETUAL trades the mock historic
	// trades were recorded for; Deribit only serves the last 24 hours of trades, so live tests ask for recent ones
	mockHistoricTradesStart = 1792116000000
	mockHistoricTradesEnd   = 1792116060000
	// mockWrapperEditOrderID, mockWrapperStateOrderID and mockWrapperCancelOrderID are the orders of Deribit's
	// documented edit, order state and cancel examples, and mockWrapperLabel and mockWrapperLabelInstrument the label and
	// instrument of its open orders by label example
	mockWrapperEditOrderID     = "438994"
	mockWrapperStateOrderID    = "ETH-331562"
	mockWrapperCancelOrderID   = "ETH-SLIS-12"
	mockWrapperLabel           = "fooBar"
	mockWrapperLabelInstrument = "BTC-15FEB19-3250-P"
	// mockOtherOrderFields and mockOtherTradeFields are the fields of Deribit's orders and the account's trades that no
	// wrapper method reports, each with a value of its own, so a reply holding them shows one read in another's place;
	// no order or trade of Deribit's holds them all at once
	mockOtherOrderFields = `"starbase_order_id":103148386171,"starbase_client_order_id":"sbe-1","starbase_last_update_timestamp":1797811299000000000,"api":true,"web":true,"mobile":true,"is_rebalance":true,"is_liquidation":true,"reject_post_only":true,` +
		`"refresh_amount":61,"display_amount":62,"contracts":63,"advanced":"usd","implv":64,"usd":65,"triggered":true,"trigger":"mark_price","trigger_offset":66,"trigger_reference_price":67,"trigger_order_id":"SLTB-8","trigger_fill_condition":"incremental",` +
		`"block_trade":true,"risk_reducing":true,"replaced":true,"auto_replaced":true,"mmp":true,"mmp_group":"group-1","mmp_cancelled":true,"quote_set_id":"set-1","quote_id":"quote-1","combo_order_id":"combo-1","app_name":"app-1","cancel_reason":"user_request",` +
		`"oto_order_ids":["OTO-1"],"oco_ref":"oco-1","primary_order_id":"primary-1","is_secondary_oto":true,"is_primary_otoco":true`
	mockOtherTradeFields = `"trade_seq":71,"starbase_timestamp":1797811298000000000,"starbase_order_id":103148386172,"starbase_client_order_id":"sbe-2","starbase_match_id":258838631349760001,"advanced":"implv","tick_direction":2,"index_price":72,"contracts":73,"iv":74,` +
		`"underlying_price":75,"mark_price":76,"profit_loss":77,"liquidation":"M","state":"open","matching_id":"ETH-584849999","block_trade_id":"BLOCK-1","block_trade_leg_count":78,"block_rfq_id":79,"block_rfq_quote_id":80,"reduce_only":true,"post_only":true,"mmp":true,"risk_reducing":true,` +
		`"self_trade":true,"api":true,"combo_id":"combo-2","combo_trade_id":"combo-trade-2","quote_set_id":"set-2","quote_id":"quote-2"`
)

// mockWrapperBuySubmit returns the order of Deribit's documented buy example
func mockWrapperBuySubmit() *order.Submit {
	return &order.Submit{
		Exchange:      "Deribit",
		Pair:          currency.NewPairWithDelimiter("ETH", perpString, currency.DashDelimiter),
		AssetType:     asset.Futures,
		Side:          order.Buy,
		Type:          order.Market,
		Amount:        40,
		ClientOrderID: "market0000234",
	}
}

// mockWrapperSellSubmit returns the order of Deribit's documented sell example
func mockWrapperSellSubmit() *order.Submit {
	return &order.Submit{
		Exchange:         "Deribit",
		Pair:             currency.NewPairWithDelimiter("ETH", perpString, currency.DashDelimiter),
		AssetType:        asset.Futures,
		Side:             order.Sell,
		Type:             order.StopLimit,
		Amount:           123,
		Price:            145.61,
		TriggerPrice:     145,
		TriggerPriceType: order.LastPrice,
	}
}

// mockWrapperWithdrawRequest returns the withdrawal of Deribit's documented withdraw example, without the priority the
// wrapper does not send
func mockWrapperWithdrawRequest() *withdraw.Request {
	return &withdraw.Request{
		Exchange: "Deribit",
		Currency: currency.BTC,
		Amount:   0.4,
		Type:     withdraw.Crypto,
		Crypto:   withdraw.CryptoRequest{Address: "2NBqqD5GRJ8wHy1PYyCXTe9ke5226FhavBz"},
	}
}

var listedWrapperOptionCombo = sync.OnceValues(func() (string, error) { return listedMarketDataInstrument(e, KindOptionCombo) })

// wrapperTestPair returns the pair of an asset the wrapper tests use: BTC_USDC, BTC-PERPETUAL and the mock option and
// combos, or listed ones live
func wrapperTestPair(t *testing.T, a asset.Item) currency.Pair {
	t.Helper()
	var name string
	switch a {
	case asset.Spot:
		name = "BTC_USDC"
	case asset.Futures:
		name = "BTC-PERPETUAL"
	case asset.Options:
		name = marketDataOption(t)
	case asset.FutureCombo:
		name = marketDataFutureCombo(t)
	case asset.OptionCombo:
		name = mockWrapperOptionCombo
		if !mockTests {
			var err error
			name, err = listedWrapperOptionCombo()
			require.NoError(t, err, "listedWrapperOptionCombo must not error")
		}
	default:
		require.Failf(t, "no test pair", "the wrapper tests must have a %s pair", a)
	}
	pair, err := currency.NewPairFromString(name)
	require.NoErrorf(t, err, "NewPairFromString must not error for %s", name)
	return pair
}

// setWrapperTestPairs makes pairs the only available and enabled pairs of an asset
func setWrapperTestPairs(t *testing.T, ex *Exchange, a asset.Item, pairs ...currency.Pair) {
	t.Helper()
	require.NoError(t, ex.SetPairs(pairs, a, false), "SetPairs must not error for the available pairs")
	require.NoError(t, ex.SetPairs(pairs, a, true), "SetPairs must not error for the enabled pairs")
}

// inverseFutureTestCases are the pairs the inverse future tests classify, each available under its asset unless the
// asset is empty, and enabled unless disabled is set
var inverseFutureTestCases = []struct {
	name     string
	a        asset.Item
	pair     currency.Pair
	disabled bool
	inverse  bool
}{
	{name: "spot pair", a: asset.Spot, pair: currency.NewPairWithDelimiter("BTC", "USDC", currency.UnderscoreDelimiter)},
	{name: "spot pair written with a dash", pair: currency.NewPairWithDelimiter("BTC", "USDC", currency.DashDelimiter)},
	{name: "inverse perpetual", a: asset.Futures, pair: currency.NewPairWithDelimiter("BTC", "PERPETUAL", currency.DashDelimiter), inverse: true},
	{name: "inverse dated future", a: asset.Futures, pair: currency.NewPairWithDelimiter("ETH", "25DEC26", currency.DashDelimiter), inverse: true},
	{name: "inverse future that is available but not enabled", a: asset.Futures, pair: currency.NewPairWithDelimiter("ETH", "1JAN27", currency.DashDelimiter), disabled: true, inverse: true},
	{name: "inverse future combo", a: asset.FutureCombo, pair: currency.NewPairWithDelimiter("BTC", "FS-25DEC26_PERP", currency.DashDelimiter), inverse: true},
	{name: "inverse future combo that is available but not enabled", a: asset.FutureCombo, pair: currency.NewPairWithDelimiter("ETH", "FS-25DEC26_11DEC26", currency.DashDelimiter), disabled: true, inverse: true},
	{name: "linear perpetual", a: asset.Futures, pair: currency.NewPairWithDelimiter("BTC", "USDC-PERPETUAL", currency.DashDelimiter)},
	{name: "linear dated future", a: asset.Futures, pair: currency.NewPairWithDelimiter("BTC", "USDC-25DEC26", currency.DashDelimiter)},
	{name: "linear dated future of another currency", a: asset.Futures, pair: currency.NewPairWithDelimiter("TRX", "USDC-25DEC26", currency.DashDelimiter)},
	{name: "linear future combo", a: asset.FutureCombo, pair: currency.NewPairWithDelimiter("BTC", "USDC-FS-25DEC26_PERP", currency.DashDelimiter)},
	{name: "call option", a: asset.Options, pair: currency.NewPairWithDelimiter("BTC", "25DEC26-50000-C", currency.DashDelimiter)},
	{name: "put option", a: asset.Options, pair: currency.NewPairWithDelimiter("BTC", "25DEC26-50000-P", currency.DashDelimiter)},
	{name: "linear call option", a: asset.Options, pair: currency.NewPairWithDelimiter("BTC", "USDC-25DEC26-50000-C", currency.DashDelimiter)},
	{name: "option combo", a: asset.OptionCombo, pair: currency.NewPairWithDelimiter("BTC", "CS-26MAR27-100000_130000", currency.DashDelimiter)},
	{name: "unavailable spot pair written with a dash", pair: currency.NewPairWithDelimiter("AAVE", "USDC", currency.DashDelimiter)},
	{name: "unavailable inverse perpetual", pair: currency.NewPairWithDelimiter("ETH", "PERPETUAL", currency.DashDelimiter)},
	{name: "unavailable inverse dated future", pair: currency.NewPairWithDelimiter("BTC", "26MAR27", currency.DashDelimiter)},
	{name: "unavailable inverse future combo", pair: currency.NewPairWithDelimiter("ETH", "FS-25DEC26_PERP", currency.DashDelimiter)},
	{name: "inverse perpetual with its base and quote swapped", pair: currency.NewPairWithDelimiter("PERPETUAL", "BTC", currency.DashDelimiter)},
	{name: "empty pair", pair: currency.EMPTYPAIR},
}

var pairSpellings = []struct {
	name   string
	format func(currency.Pair) currency.Pair
}{
	{name: "as written", format: func(p currency.Pair) currency.Pair { return p }},
	{name: "in lower case", format: currency.Pair.Lower},
	{name: "without a delimiter", format: func(p currency.Pair) currency.Pair { return p.Format(currency.PairFormat{Uppercase: true}) }},
	{name: "in lower case without a delimiter", format: func(p currency.Pair) currency.Pair { return p.Format(currency.PairFormat{}) }},
	{name: "with a slash", format: func(p currency.Pair) currency.Pair {
		return p.Format(currency.PairFormat{Delimiter: currency.ForwardSlashDelimiter, Uppercase: true})
	}},
	{name: "in lower case with a slash", format: func(p currency.Pair) currency.Pair {
		return p.Format(currency.PairFormat{Delimiter: currency.ForwardSlashDelimiter})
	}},
	{name: "with an underscore", format: func(p currency.Pair) currency.Pair {
		return p.Format(currency.PairFormat{Delimiter: currency.UnderscoreDelimiter, Uppercase: true})
	}},
	{name: "in lower case with an underscore", format: func(p currency.Pair) currency.Pair {
		return p.Format(currency.PairFormat{Delimiter: currency.UnderscoreDelimiter})
	}},
	{name: "with a colon", format: func(p currency.Pair) currency.Pair {
		return p.Format(currency.PairFormat{Delimiter: currency.ColonDelimiter, Uppercase: true})
	}},
	{name: "with its base in lower case", format: func(p currency.Pair) currency.Pair {
		return currency.Pair{Base: p.Base.Lower(), Delimiter: p.Delimiter, Quote: p.Quote.Upper()}
	}},
}

// setInverseFutureTestPairs makes inverseFutureTestCases' pairs the only available pairs of their assets, and those not
// disabled the only enabled ones
func setInverseFutureTestPairs(t *testing.T, ex *Exchange) {
	t.Helper()
	available, enabled := make(map[asset.Item]currency.Pairs), make(map[asset.Item]currency.Pairs)
	for _, tc := range inverseFutureTestCases {
		if tc.a == asset.Empty {
			continue
		}
		available[tc.a] = append(available[tc.a], tc.pair)
		if !tc.disabled {
			enabled[tc.a] = append(enabled[tc.a], tc.pair)
		}
	}
	for a, pairs := range available {
		require.NoErrorf(t, ex.SetPairs(pairs, a, false), "SetPairs must not error for the available %s pairs", a)
		require.NoErrorf(t, ex.SetPairs(enabled[a], a, true), "SetPairs must not error for the enabled %s pairs", a)
	}
}

// wrapperHistoricTradesWindow returns the minute of BTC-PERPETUAL trades GetHistoricTrades tests ask for: the mock
// window, or the last minute live
func wrapperHistoricTradesWindow() (start, end time.Time) {
	if mockTests {
		return time.UnixMilli(mockHistoricTradesStart), time.UnixMilli(mockHistoricTradesEnd)
	}
	// Deribit includes trades timestamped at the start's millisecond, so the start must not fall part way through one
	end = time.Now().Truncate(time.Millisecond)
	return end.Add(-time.Minute), end
}

// newWrapperServerExchange returns an exchange whose REST requests the answer function serves by method and params,
// for responses the mock recording cannot express, such as pages and failures
func newWrapperServerExchange(t *testing.T, answer func(method string, params json.RawMessage) string) *Exchange {
	t.Helper()
	return newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if !assert.NoError(t, err, "Reading the request body should not error") {
			return
		}
		var req websocketVenueRequest
		if !assert.NoError(t, json.Unmarshal(raw, &req), "Decoding the request body should not error") {
			return
		}
		_, err = w.Write([]byte(answer(req.Method, req.Params)))
		assert.NoError(t, err, "Writing the response should not error")
	}))
}

func TestSetDefaults(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	ex.SetDefaults()
	assert.False(t, ex.SupportsRESTTickerBatchUpdates(), "SetDefaults should leave REST ticker batching off, as book summaries lack the best bid and ask sizes and the index price")
	assert.True(t, ex.Features.Supports.RESTCapabilities.ModifyOrder, "SetDefaults should support amending orders")
	assert.Equal(t, exchange.AutoWithdrawCrypto, ex.GetWithdrawPermissions(), "SetDefaults should support crypto withdrawals alone, as Deribit holds no fiat")
	assert.Equal(t, map[kline.Interval]bool{kline.OneHour: true}, ex.Features.Supports.FuturesCapabilities.SupportedFundingRateFrequencies, "SetDefaults should declare hourly funding rates alone, as Deribit records funding hourly")
	websocketAssets := slices.DeleteFunc(ex.GetAssetTypes(false), func(a asset.Item) bool { return !ex.IsAssetWebsocketSupported(a) })
	assert.ElementsMatch(t, []asset.Item{asset.Spot, asset.Futures}, websocketAssets, "SetDefaults should support the websocket for spot and futures alone")
	assert.Equal(t, map[string]string{
		exchange.RestFutures.String():           "https://www.deribit.com",
		exchange.RestSpot.String():              "https://www.deribit.com",
		exchange.RestSpotSupplementary.String(): "https://test.deribit.com",
		exchange.WebsocketSpot.String():         "wss://www.deribit.com/ws/api/v2",
	}, ex.API.Endpoints.GetURLMap(), "SetDefaults should use Deribit's production hosts, with its test host as the supplementary one")

	var exchCfg *config.Exchange
	ex = new(Exchange)
	require.NoError(t, testexch.SetupWithConfig(ex, func(c *config.Exchange) {
		require.NotNil(t, c.Features, "the test configuration must hold Deribit's features")
		c.Features.Supports.RESTCapabilities.TickerBatching = true
		exchCfg = c
	}), "SetupWithConfig must not error")
	assert.False(t, ex.SupportsRESTTickerBatchUpdates(), "Setup should keep REST ticker batching off for a configuration saved with it on")
	assert.False(t, exchCfg.Features.Supports.RESTCapabilities.TickerBatching, "Setup should turn ticker batching off in a configuration saved with it on")

	t.Run("rate limits shared between exchanges", func(t *testing.T) {
		t.Parallel()
		first, second := new(Exchange), new(Exchange)
		first.SetDefaults()
		second.SetDefaults()
		firstLimits, secondLimits := first.Requester.GetRateLimiterDefinitions(), second.Requester.GetRateLimiterDefinitions()
		require.Len(t, firstLimits, len(rateLimits), "SetDefaults must set every rate limit")
		for epl, limit := range rateLimits {
			t.Run(fmt.Sprintf("endpoint limit %d", epl), func(t *testing.T) {
				t.Parallel()
				require.Containsf(t, secondLimits, epl, "SetDefaults must set endpoint limit %d", epl)
				assert.Truef(t, limit.SharesBudgetWith(firstLimits[epl]), "the first exchange should use the shared limiter of endpoint limit %d", epl)
				assert.Truef(t, firstLimits[epl].SharesBudgetWith(secondLimits[epl]), "exchanges should share the limiter of endpoint limit %d", epl)
			})
		}
	})
}

func TestWebsocketForWrapper(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	assert.False(t, ex.websocketForWrapper(false), "websocketForWrapper should send public requests over HTTP without a connection")
	assert.False(t, ex.websocketForWrapper(true), "websocketForWrapper should send private requests over HTTP without a connection")
}

func TestWebsocketForAccount(t *testing.T) {
	t.Parallel()
	account := &accounts.Credentials{Key: testClientID, Secret: testClientSecret}
	assert.False(t, newTestExchange(t).websocketForAccount(account), "websocketForAccount should pick HTTP without a connection")
	for _, tc := range []struct {
		name string
		// request and subscription are the credentials the request and the subscription connection are logged in with
		request, subscription *accounts.Credentials
		// stopped stops the websocket's authenticated requests, as a failed login does
		stopped bool
		exp     bool
	}{
		{name: "the request connection logged in as the account", request: account, exp: true},
		{name: "the request connection logged in as the account's client, its secret not known", request: &accounts.Credentials{Key: testClientID}, exp: true},
		{name: "the request connection logged in as the account's client before its secret changed", request: &accounts.Credentials{Key: testClientID, Secret: "earlier-client-secret"}, exp: true},
		{name: "the request connection logged in as another client", request: &accounts.Credentials{Key: "other-client-id", Secret: testClientSecret}, subscription: account},
		{name: "the subscription connection alone logged in", subscription: account},
		{name: "authenticated requests stopped", request: account, stopped: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if !mockTests {
				t.Skip("the live tests share one websocket, whose logins they leave as they are")
			}
			ex, _ := newWebsocketTestExchange(t)
			ex.beginLogin(requestConnection(t, ex))(tc.request)
			ex.beginLogin(subscriptionConnection(t, ex))(tc.subscription)
			ex.Websocket.SetCanUseAuthenticatedEndpoints(!tc.stopped)
			assert.Equal(t, tc.exp, ex.websocketForAccount(account), "websocketForAccount should pick the websocket only when its request connection acts for the account")
		})
	}
}

func TestWithClient(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	account := &accounts.Credentials{Key: "other-client-id", Secret: "other-client-secret"}
	ctx := withClient(t.Context(), account)
	assert.Equal(t, account.Key, ctx.Value(wrapperClientKey{}), "withClient should name the credentials' client")
	account.Key = "later-client-id"
	creds, err := ex.GetCredentials(ctx)
	require.NoError(t, err, "GetCredentials must not error")
	assert.Equal(t, &accounts.Credentials{Key: "other-client-id", Secret: "other-client-secret"}, creds, "withClient should carry the credentials as they were given")
}

func TestPrivateCall(t *testing.T) {
	t.Parallel()
	configured := &accounts.Credentials{Key: testClientID, Secret: testClientSecret}
	other := &accounts.Credentials{Key: "other-client-id", Secret: "other-client-secret"}
	for _, tc := range []struct {
		name string
		// login is the account a second login uses once connected, and replaced holds credentials configured after connecting
		login, replaced *accounts.Credentials
		// carried and subAccount are the credentials and sub-account override the caller's context carries
		carried    *accounts.Credentials
		subAccount string
		// stopped stops the websocket's authenticated requests, as a failed login does
		stopped   bool
		exp       *accounts.Credentials
		websocket bool
	}{
		{name: "the configured account", exp: configured, websocket: true},
		{name: "the configured account, with authenticated websocket requests stopped", stopped: true, exp: configured},
		{name: "the configured account's credentials carried", carried: configured, exp: configured, websocket: true},
		{name: "a sub-account override", subAccount: "sub", exp: &accounts.Credentials{Key: testClientID, Secret: testClientSecret, SubAccount: "sub"}, websocket: true},
		{name: "another account's credentials carried", carried: other, exp: other},
		{name: "credentials replaced since the login", replaced: other, exp: other},
		{name: "a connection logged in as another account", login: other, exp: configured},
		{name: "a connection logged in as the account whose credentials are carried", login: other, carried: other, exp: other, websocket: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if !mockTests {
				t.Skip("the mock websocket logs in as either account")
			}
			ex, venue := newWebsocketTestExchange(t)
			if tc.login != nil {
				venue.answerNext("public/auth", `{"result":{"access_token":"token"}}`)
				_, err := ex.WebsocketAPI().Authenticate(t.Context(), &AuthenticateRequest{GrantType: GrantTypeClientCredentials, ClientID: tc.login.Key, ClientSecret: tc.login.Secret})
				require.NoError(t, err, "WebsocketAPI.Authenticate must not error")
			}
			if tc.replaced != nil {
				ex.SetCredentials(tc.replaced)
			}
			if tc.stopped {
				ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
			}
			ctx := t.Context()
			if tc.carried != nil {
				ctx = accounts.DeployCredentialsToContext(ctx, tc.carried)
			}
			if tc.subAccount != "" {
				ctx = accounts.DeploySubAccountOverrideToContext(ctx, tc.subAccount)
			}
			ctx, overWebsocket, err := ex.privateCall(ctx)
			require.NoError(t, err, "privateCall must not error")
			assert.Equal(t, tc.websocket, overWebsocket, "privateCall should pick the websocket only for the account it is logged in as")
			ex.SetCredentials(&accounts.Credentials{Key: "later-client-id", Secret: "later-client-secret"})
			creds, err := ex.GetCredentials(ctx)
			require.NoError(t, err, "GetCredentials must not error")
			assert.Equal(t, tc.exp, creds, "privateCall should keep the credentials the caller's context selected")
		})
	}

	ex := newTestExchange(t)
	_, overWebsocket, err := ex.privateCall(t.Context())
	require.NoError(t, err, "privateCall must not error without a connection")
	assert.False(t, overWebsocket, "privateCall should pick HTTP without a connection")
	ex.SkipAuthCheck = false
	_, _, err = ex.privateCall(accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: testClientID}))
	assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "privateCall should report credentials the exchange refuses as a failed authenticated request")
}

// wrapperCall is a call of a wrapper method that sends requests
type wrapperCall struct {
	name string
	// refused is the request the method stops at when Deribit refuses it
	refused string
	// private is how many private requests the method makes with the replies TestWrapperSigner gives
	private int
	call    func(context.Context, *Exchange) error
}

// wrapperCalls lists the calls TestWrapperSigner and TestWrapperOverWebsocket make
func wrapperCalls(t *testing.T) []wrapperCall {
	t.Helper()
	btc, eth := wrapperTestPair(t, asset.Futures), currency.NewPairWithDelimiter("ETH", perpString, currency.DashDelimiter)
	orders := func(pairs ...currency.Pair) *order.MultiOrderRequest {
		return &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType, Pairs: pairs}
	}
	tradesStart, tradesEnd := wrapperHistoricTradesWindow()
	candlesStart, candlesEnd := wrapperCandlesWindow()
	return []wrapperCall{
		{name: "FetchTradablePairs", refused: "public/get_instruments", call: func(ctx context.Context, ex *Exchange) error {
			return errorOf(ex.FetchTradablePairs(ctx, asset.Futures))
		}},
		{name: "UpdateTradablePairs", refused: "public/get_instruments", call: func(ctx context.Context, ex *Exchange) error { return ex.UpdateTradablePairs(ctx) }},
		{name: "UpdateTickers", refused: "public/get_book_summary_by_currency", call: func(ctx context.Context, ex *Exchange) error { return ex.UpdateTickers(ctx, asset.Futures) }},
		{name: "UpdateTicker", refused: "public/ticker", call: func(ctx context.Context, ex *Exchange) error {
			return errorOf(ex.UpdateTicker(ctx, btc, asset.Futures))
		}},
		{name: "UpdateOrderbook", refused: "public/get_order_book", call: func(ctx context.Context, ex *Exchange) error {
			return errorOf(ex.UpdateOrderbook(ctx, btc, asset.Futures))
		}},
		{name: "GetRecentTrades", refused: "public/get_last_trades_by_instrument", call: func(ctx context.Context, ex *Exchange) error {
			return errorOf(ex.GetRecentTrades(ctx, btc, asset.Futures))
		}},
		{name: "GetHistoricTrades", refused: "public/get_last_trades_by_instrument_and_time", call: func(ctx context.Context, ex *Exchange) error {
			return errorOf(ex.GetHistoricTrades(ctx, btc, asset.Futures, tradesStart, tradesEnd))
		}},
		{name: "GetHistoricCandles", refused: "public/get_tradingview_chart_data", call: func(ctx context.Context, ex *Exchange) error {
			return errorOf(ex.GetHistoricCandles(ctx, btc, asset.Futures, kline.OneHour, candlesStart, candlesEnd))
		}},
		{name: "GetServerTime", refused: "public/get_time", call: func(ctx context.Context, ex *Exchange) error { return errorOf(ex.GetServerTime(ctx, asset.Futures)) }},
		{name: "GetAvailableTransferChains", refused: "public/get_currencies", call: func(ctx context.Context, ex *Exchange) error {
			return errorOf(ex.GetAvailableTransferChains(ctx, currency.BTC))
		}},
		{name: "GetFeeByType of a trade", refused: "public/get_instrument", call: func(ctx context.Context, ex *Exchange) error {
			return errorOf(ex.GetFeeByType(ctx, &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: btc, Amount: 1, PurchasePrice: 1}))
		}},
		{name: "GetFuturesContractDetails", refused: "public/get_instruments", call: func(ctx context.Context, ex *Exchange) error {
			return errorOf(ex.GetFuturesContractDetails(ctx, asset.Futures))
		}},
		{name: "UpdateOrderExecutionLimits", refused: "public/get_instruments", call: func(ctx context.Context, ex *Exchange) error {
			return ex.UpdateOrderExecutionLimits(ctx, asset.Futures)
		}},
		{name: "GetOpenInterest", refused: "public/get_book_summary_by_instrument", call: func(ctx context.Context, ex *Exchange) error {
			return errorOf(ex.GetOpenInterest(ctx, key.PairAsset{Base: btc.Base.Item, Quote: btc.Quote.Item, Asset: asset.Futures}))
		}},
		{name: "GetLatestFundingRates", refused: "public/get_funding_rate_history", call: func(ctx context.Context, ex *Exchange) error {
			return errorOf(ex.GetLatestFundingRates(ctx, &fundingrate.LatestRateRequest{Asset: asset.Futures, Pair: btc}))
		}},
		{name: "GetHistoricalFundingRates", refused: "public/get_funding_rate_history", call: func(ctx context.Context, ex *Exchange) error {
			return errorOf(ex.GetHistoricalFundingRates(ctx, &fundingrate.HistoricalRatesRequest{Asset: asset.Futures, Pair: btc, StartDate: candlesStart, EndDate: candlesEnd}))
		}},
		// The recorded reply answers the public request GetFuturesPositionSummary sends first
		{name: "GetFuturesPositionSummary", refused: "private/get_position", private: 1, call: func(ctx context.Context, ex *Exchange) error {
			return errorOf(ex.GetFuturesPositionSummary(ctx, &futures.PositionSummaryRequest{Asset: asset.Futures, Pair: btc}))
		}},
		{name: "UpdateAccountBalances", refused: "private/get_account_summaries", private: 1, call: func(ctx context.Context, ex *Exchange) error {
			return errorOf(ex.UpdateAccountBalances(ctx, asset.Futures))
		}},
		{name: "GetAccountFundingHistory", refused: "private/get_currencies", private: 5, call: func(ctx context.Context, ex *Exchange) error { return errorOf(ex.GetAccountFundingHistory(ctx)) }},
		{name: "GetWithdrawalsHistory of every currency", refused: "private/get_currencies", private: 3, call: func(ctx context.Context, ex *Exchange) error {
			return errorOf(ex.GetWithdrawalsHistory(ctx, currency.EMPTYCODE, asset.Futures))
		}},
		{name: "GetWithdrawalsHistory of a currency", refused: "private/get_withdrawals", private: 1, call: func(ctx context.Context, ex *Exchange) error {
			return errorOf(ex.GetWithdrawalsHistory(ctx, currency.BTC, asset.Futures))
		}},
		{name: "SubmitOrder", refused: "private/buy", private: 1, call: func(ctx context.Context, ex *Exchange) error {
			return errorOf(ex.SubmitOrder(ctx, mockWrapperBuySubmit()))
		}},
		{name: "ModifyOrder by order ID", refused: "private/edit", private: 1, call: func(ctx context.Context, ex *Exchange) error {
			return errorOf(ex.ModifyOrder(ctx, &order.Modify{OrderID: "17", Pair: btc, AssetType: asset.Futures, Amount: 10, Price: 1000}))
		}},
		{name: "ModifyOrder by label", refused: "private/edit_by_label", private: 1, call: func(ctx context.Context, ex *Exchange) error {
			return errorOf(ex.ModifyOrder(ctx, &order.Modify{ClientOrderID: "gct", Pair: btc, AssetType: asset.Futures, Amount: 10, Price: 1000}))
		}},
		{name: "ModifyOrder by order ID without an amount", refused: "private/get_order_state", private: 2, call: func(ctx context.Context, ex *Exchange) error {
			return errorOf(ex.ModifyOrder(ctx, &order.Modify{OrderID: "17", Pair: btc, AssetType: asset.Futures, Price: 1000}))
		}},
		{name: "ModifyOrder by label without an amount", refused: "private/get_open_orders_by_label", private: 2, call: func(ctx context.Context, ex *Exchange) error {
			return errorOf(ex.ModifyOrder(ctx, &order.Modify{ClientOrderID: "gct", Pair: btc, AssetType: asset.Futures, Price: 1000}))
		}},
		{name: "CancelOrder", refused: "private/cancel", private: 1, call: func(ctx context.Context, ex *Exchange) error {
			return ex.CancelOrder(ctx, &order.Cancel{OrderID: "17", Pair: btc, AssetType: asset.Futures})
		}},
		{name: "CancelAllOrders of a pair", refused: "private/cancel_all_by_instrument", private: 1, call: func(ctx context.Context, ex *Exchange) error {
			return errorOf(ex.CancelAllOrders(ctx, &order.Cancel{Pair: btc, AssetType: asset.Futures}))
		}},
		{name: "CancelAllOrders of every pair", refused: "private/cancel_all_by_kind_or_type", private: 1, call: func(ctx context.Context, ex *Exchange) error {
			return errorOf(ex.CancelAllOrders(ctx, &order.Cancel{AssetType: asset.Futures}))
		}},
		{name: "GetOrderInfo", refused: "private/get_order_state", private: 2, call: func(ctx context.Context, ex *Exchange) error {
			return errorOf(ex.GetOrderInfo(ctx, "17", btc, asset.Futures))
		}},
		{name: "GetDepositAddress", refused: "private/get_current_deposit_address", private: 1, call: func(ctx context.Context, ex *Exchange) error {
			return errorOf(ex.GetDepositAddress(ctx, currency.BTC, "", ""))
		}},
		{name: "WithdrawCryptocurrencyFunds", refused: "private/withdraw", private: 2, call: func(ctx context.Context, ex *Exchange) error {
			req := mockWrapperWithdrawRequest()
			req.OneTimePassword = 602051
			return errorOf(ex.WithdrawCryptocurrencyFunds(ctx, req))
		}},
		{name: "GetActiveOrders of two pairs", refused: "private/get_open_orders_by_instrument", private: 2, call: func(ctx context.Context, ex *Exchange) error {
			return errorOf(ex.GetActiveOrders(ctx, orders(btc, eth)))
		}},
		{name: "GetActiveOrders of every pair", refused: "private/get_open_orders", private: 1, call: func(ctx context.Context, ex *Exchange) error { return errorOf(ex.GetActiveOrders(ctx, orders())) }},
		{name: "GetOrderHistory", refused: "private/get_order_history_by_instrument", private: 2, call: func(ctx context.Context, ex *Exchange) error { return errorOf(ex.GetOrderHistory(ctx, orders(btc))) }},
	}
}

// TestWrapperSigner checks that every private request a wrapper method makes names the client it was called for, though
// other credentials replace that client's, or another client logs the websocket in, as the first request is answered
func TestWrapperSigner(t *testing.T) {
	t.Parallel()
	const openOrder = `{"order_id":"17","instrument_name":"BTC-PERPETUAL","direction":"buy","order_type":"limit","order_state":"open","time_in_force":"good_til_cancelled","amount":10,"price":1000,"label":"gct"}`
	results := map[string]string{
		"private/get_currencies":                  `[{"currency":"BTC"},{"currency":"ETH"}]`,
		"private/get_deposits":                    `{"count":0,"data":[]}`,
		"private/get_withdrawals":                 `{"count":0,"data":[]}`,
		"private/get_order_history_by_instrument": `[` + openOrder + `]`,
		"private/get_open_orders":                 `[]`,
		"private/get_open_orders_by_instrument":   `[]`,
		"private/get_order_state":                 openOrder,
		"private/get_open_orders_by_label":        `[` + openOrder + `]`,
		"private/edit":                            `{"order":` + openOrder + `,"trades":[]}`,
		"private/edit_by_label":                   `{"order":` + openOrder + `,"trades":[]}`,
		"private/withdraw":                        `{"security_key_authorization_required":true,"challenge":"challenge"}`,
		"public/get_instrument":                   `{"instrument_name":"BTC-PERPETUAL","settlement_currency":"BTC"}`,
		"private/get_position":                    `{"instrument_name":"BTC-PERPETUAL","size":10}`,
		"private/buy":                             `{"order":` + openOrder + `,"trades":[]}`,
		"private/cancel":                          openOrder,
		"private/cancel_all_by_instrument":        `[]`,
		"private/cancel_all_by_kind_or_type":      `[]`,
		"private/get_current_deposit_address":     `{"address":"address"}`,
		"private/get_account_summaries":           `{"summaries":[{"currency":"BTC","balance":1,"available_withdrawal_funds":1}]}`,
	}
	other := &accounts.Credentials{Key: "other-client-id", Secret: "other-client-secret"}
	for _, tc := range wrapperCalls(t) {
		if !isPrivateMethod(tc.refused) {
			continue
		}
		var notFound string
		var expErr error
		switch tc.name {
		case "GetOrderInfo":
			// An order Deribit no longer finds by its ID is looked for in its pair's history
			notFound = "private/get_order_state"
		case "WithdrawCryptocurrencyFunds":
			// The one-time password is answered with a challenge too
			expErr = ErrSecurityKeyAuthorisationRequired
		}
		signed := slices.Repeat([]string{testClientID}, tc.private)
		// serve answers a request over HTTP and returns the client that signed it, if any
		serve := func(t *testing.T, w http.ResponseWriter, r *http.Request) string {
			t.Helper()
			method := strings.TrimPrefix(r.URL.Path, apiPath)
			reply := `{"jsonrpc":"2.0","result":` + results[method] + `}`
			if method == notFound {
				reply = orderNotFoundReply
			}
			_, err := io.WriteString(w, reply)
			assert.NoError(t, err, "Writing the response should not error")
			signer, _, _ := strings.Cut(strings.TrimPrefix(r.Header.Get("Authorization"), "deri-hmac-sha256 id="), ",")
			return signer
		}
		t.Run(tc.name+", another client logged in", func(t *testing.T) {
			t.Parallel()
			if !mockTests {
				t.Skip("the live tests share one websocket, whose logins they leave as they are")
			}
			ex, venue := newWebsocketTestExchange(t)
			var signers []string
			serveREST(t, ex, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				signers = append(signers, serve(t, w, r))
			}))
			// Deribit asks for a retry of the first private request, by when the other client has logged in
			for method, result := range results {
				if isPrivateMethod(method) {
					venue.answerNext(method, retryReply)
				} else {
					venue.answerNext(method, `{"result":`+result+`}`)
				}
			}
			conn := requestConnection(t, ex)
			var private atomic.Int32
			venue.onArrival(func(method string) {
				if isPrivateMethod(method) {
					private.Add(1)
					ex.beginLogin(conn)(other)
				}
			})
			assert.ErrorIsf(t, tc.call(t.Context(), ex), expErr, "%s should return the result of its last request", tc.name)
			assert.Equalf(t, int32(1), private.Load(), "%s should send no private request over the websocket once another client has logged in", tc.name)
			assert.Equalf(t, signed, signers, "%s should sign its private requests over HTTP for the account it was called for", tc.name)
		})
		for carried, name := range map[bool]string{false: "configured credentials replaced", true: "carried credentials replaced"} {
			t.Run(tc.name+", "+name, func(t *testing.T) {
				t.Parallel()
				var ex *Exchange
				var store accounts.ContextCredentialsStore
				var signers []string
				ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if carried {
						store.Load(other)
					} else {
						ex.SetCredentials(other)
					}
					if signer := serve(t, w, r); signer != "" {
						signers = append(signers, signer)
					}
				}))
				ctx := t.Context()
				if carried {
					store.Load(&accounts.Credentials{Key: testClientID, Secret: testClientSecret})
					ctx = context.WithValue(ctx, accounts.ContextCredentialsFlag, &store)
					ex.SetCredentials(other)
				}
				assert.ErrorIsf(t, tc.call(ctx, ex), expErr, "%s should return the result of its last request", tc.name)
				assert.Equalf(t, signed, signers, "%s should sign every private request for the account it was called for", tc.name)
			})
		}
	}
}

func TestWrapperOverWebsocket(t *testing.T) {
	t.Parallel()
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		ex, _ := newWebsocketTestExchange(t)
		require.True(t, ex.websocketForWrapper(false), "websocketForWrapper must send public requests over the connected websocket")
		pair := wrapperTestPair(t, asset.Futures)
		result, err := ex.UpdateTicker(t.Context(), pair, asset.Futures)
		require.NoError(t, err, "UpdateTicker must not error over the websocket")
		assert.True(t, result.Pair.Equal(pair), "UpdateTicker should return the pair's ticker")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		require.True(t, ex.websocketForWrapper(true), "websocketForWrapper must send private requests over an authenticated connection")
		_, err := ex.UpdateTicker(t.Context(), wrapperTestPair(t, asset.Futures), asset.Futures)
		require.NoError(t, err, "UpdateTicker must not error")
		assert.Len(t, venue.received("public/ticker"), 1, "UpdateTicker should request the ticker over the websocket")
		_, err = ex.GetOrderInfo(t.Context(), mockWrapperStateOrderID, currency.EMPTYPAIR, asset.Futures)
		require.NoError(t, err, "GetOrderInfo must not error")
		assert.Len(t, venue.received("private/get_order_state"), 1, "GetOrderInfo should request the order over the websocket")

		ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
		assert.True(t, ex.websocketForWrapper(false), "websocketForWrapper should send public requests over an unauthenticated connection")
		assert.False(t, ex.websocketForWrapper(true), "websocketForWrapper should send private requests over HTTP without an authenticated connection")
	})

	for name, route := range map[string]struct {
		connect func(*testing.T) (*Exchange, *websocketVenue)
		// carried holds the credentials the requests carry in place of the configured ones
		carried *accounts.Credentials
		// unusable is whether the exchange refuses the credentials carried, which only the private methods need
		unusable bool
	}{
		"each method over an authenticated connection":          {connect: newWebsocketTestExchange},
		"each method over an unauthenticated connection":        {connect: newUnauthenticatedWebsocketTestExchange},
		"each method for another account than the connection's": {connect: newWebsocketTestExchange, carried: &accounts.Credentials{Key: "other-client-id", Secret: "other-client-secret"}},
		"each private method with unusable credentials":         {connect: newWebsocketTestExchange, carried: &accounts.Credentials{Key: "other-client-id"}, unusable: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if !mockTests {
				t.Skip("the mock websocket refuses the requests in mock mode")
			}
			ex, venue := route.connect(t)
			ex.SkipAuthCheck = !route.unusable
			// Each refusal names the request refused, the route it took and, for a private one over HTTP, the client that signed
			// it
			refusal := func(method, route string) string {
				return `"error":{"code":11050,"message":"` + method + ` over ` + route + `"}}`
			}
			serveREST(t, ex, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				signer, _, _ := strings.Cut(strings.TrimPrefix(r.Header.Get("Authorization"), "deri-hmac-sha256 "), ",")
				_, err := io.WriteString(w, `{"jsonrpc":"2.0",`+refusal(strings.TrimPrefix(r.URL.Path, apiPath), "HTTP "+signer))
				assert.NoError(t, err, "Writing the refusal should not error")
			}))
			btc := wrapperTestPair(t, asset.Futures)
			setWrapperTestPairs(t, ex, asset.Futures, btc)
			ctx, signer := t.Context(), testClientID
			if route.carried != nil {
				ctx, signer = accounts.DeployCredentialsToContext(ctx, route.carried), route.carried.Key
			}
			// The methods run in turn, as they share the connection
			for _, tc := range wrapperCalls(t) {
				if route.unusable && strings.HasPrefix(tc.refused, "public/") {
					continue
				}
				t.Run(tc.name, func(t *testing.T) {
					if route.unusable {
						err := tc.call(ctx, ex)
						assert.ErrorIsf(t, err, request.ErrAuthRequestFailed, "%s should report the credentials as a failed authenticated request", tc.name)
						assert.NotErrorAsf(t, err, new(*APIError), "%s should send no private request without usable credentials", tc.name)
						return
					}
					taken := "HTTP id=" + signer
					if strings.HasPrefix(tc.refused, "public/") || route.carried == nil && ex.Websocket.CanUseAuthenticatedEndpoints() {
						taken = "the websocket"
						venue.answerNext(tc.refused, "{"+refusal(tc.refused, taken))
					}
					var apiErr *APIError
					require.ErrorAsf(t, tc.call(ctx, ex), &apiErr, "%s must return Deribit's refusal", tc.name)
					assert.Equalf(t, tc.refused+" over "+taken, apiErr.Message, "%s should send its request over %s", tc.name, taken)
				})
			}
		})
	}
}

// errorOf fits a method that also returns a result into a table of methods returning an error
func errorOf[T any](_ T, err error) error { return err }

func TestPairInstrument(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		a    asset.Item
		pair string
		exp  string
	}{
		{a: asset.Spot, pair: "BTC_USDC", exp: "BTC_USDC"},
		{a: asset.Futures, pair: "ETH_USDC-PERPETUAL", exp: "ETH_USDC-PERPETUAL"},
		{a: asset.Options, pair: "XRP_USDC-27NOV26-2d5-C", exp: "XRP_USDC-27NOV26-2d5-C"},
		{a: asset.FutureCombo, pair: "BTC-FS-27NOV26_PERP", exp: "BTC-FS-27NOV26_PERP"},
		{a: asset.OptionCombo, pair: "BTC-CS-26MAR27-100000_130000", exp: "BTC-CS-26MAR27-100000_130000"},
	} {
		t.Run(tc.pair, func(t *testing.T) {
			t.Parallel()
			pair, err := currency.NewPairFromString(tc.pair)
			require.NoErrorf(t, err, "NewPairFromString must not error for %s", tc.pair)
			name, err := e.pairInstrument(pair, tc.a)
			require.NoErrorf(t, err, "pairInstrument must not error for %s", tc.pair)
			assert.Equalf(t, tc.exp, name, "pairInstrument should return %s's instrument name", tc.pair)
		})
	}
	_, err := e.pairInstrument(currency.EMPTYPAIR, asset.Futures)
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "pairInstrument should reject an empty pair")
	_, err = e.pairInstrument(currency.NewBTCUSDT(), asset.Margin)
	assert.ErrorIs(t, err, asset.ErrNotSupported, "pairInstrument should reject an unsupported asset")
}

func TestAssetKind(t *testing.T) {
	t.Parallel()
	for a, exp := range map[asset.Item]string{
		asset.Spot:        KindSpot,
		asset.Futures:     KindFuture,
		asset.Options:     KindOption,
		asset.FutureCombo: KindFutureCombo,
		asset.OptionCombo: KindOptionCombo,
	} {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			kind, err := e.assetKind(a)
			require.NoErrorf(t, err, "assetKind must not error for %s", a)
			assert.Equalf(t, exp, kind, "assetKind should return %s's kind", a)
		})
	}
	_, err := e.assetKind(asset.Margin)
	assert.ErrorIs(t, err, asset.ErrNotSupported, "assetKind should reject an unsupported asset")
}

func TestGetAssetKind(t *testing.T) {
	t.Parallel()
	for a, exp := range map[asset.Item]string{
		asset.Spot:        "spot",
		asset.Futures:     "future",
		asset.Options:     "option",
		asset.FutureCombo: "future_combo",
		asset.OptionCombo: "option_combo",
		asset.Margin:      "any",
	} {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, e.GetAssetKind(a), "GetAssetKind should return %s's kind", a)
		})
	}
}

func TestStringToAssetKind(t *testing.T) {
	t.Parallel()
	for kind, exp := range map[string]asset.Item{
		KindSpot:        asset.Spot,
		KindFuture:      asset.Futures,
		"OPTION":        asset.Options,
		KindFutureCombo: asset.FutureCombo,
		KindOptionCombo: asset.OptionCombo,
	} {
		t.Run(subtestName(kind), func(t *testing.T) {
			t.Parallel()
			a, err := e.StringToAssetKind(kind)
			require.NoErrorf(t, err, "StringToAssetKind must not error for %s", kind)
			assert.Equalf(t, exp, a, "StringToAssetKind should return %s's asset", kind)
		})
	}
	for _, kind := range []string{"", KindCombo} {
		t.Run(subtestName(kind), func(t *testing.T) {
			t.Parallel()
			_, err := e.StringToAssetKind(kind)
			assert.ErrorIsf(t, err, asset.ErrNotSupported, "StringToAssetKind should reject %q, a kind that is no asset", kind)
		})
	}
}

func TestFetchTradablePairs(t *testing.T) {
	t.Parallel()
	t.Run("each asset in turn", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		// The assets are fetched serially on ex before the checks below, so a fetch that keeps state from the one before
		// fails them
		for _, a := range ex.GetAssetTypes(false) {
			t.Run(a.String(), func(t *testing.T) {
				pairs, err := ex.FetchTradablePairs(t.Context(), a)
				require.NoErrorf(t, err, "FetchTradablePairs must not error for %s", a)
				assert.Truef(t, pairs.Contains(wrapperTestPair(t, a), true), "FetchTradablePairs should return %s's test pair", a)
			})
		}
		assert.True(t, ex.isCoinbaseRoutedSpot("BTC_USDC"), "FetchTradablePairs should remember the spot Deribit routes to Coinbase Exchange")
		assert.False(t, ex.isCoinbaseRoutedSpot(wrapperTradesSpot), "FetchTradablePairs should not remember spot Deribit matches itself")
	})
	_, err := e.FetchTradablePairs(t.Context(), asset.Margin)
	assert.ErrorIs(t, err, asset.ErrNotSupported, "FetchTradablePairs should reject an unsupported asset")

	for a, kind := range map[asset.Item]string{
		asset.Spot:        "spot",
		asset.Futures:     "future",
		asset.Options:     "option",
		asset.FutureCombo: "future_combo",
		asset.OptionCombo: "option_combo",
	} {
		t.Run("only "+kind+" instruments requested", func(t *testing.T) {
			t.Parallel()
			ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
				return `{"jsonrpc":"2.0","result":[{"instrument_name":"BTC-ONE","is_active":true},{"instrument_name":"ETH-TWO","is_active":true}]}`
			})
			pairs, err := ex.FetchTradablePairs(t.Context(), a)
			require.NoErrorf(t, err, "FetchTradablePairs must not error for %s", a)
			assert.Equalf(t, []string{`public/get_instruments {"currency":"any","kind":"` + kind + `"}`}, sent(), "FetchTradablePairs should request %s's instruments once", a)
			assert.Equalf(t, []string{"BTC-ONE", "ETH-TWO"}, pairs.Strings(), "FetchTradablePairs should return every one of %s's instruments", a)
		})
	}

	t.Run("Coinbase routed spot after the other assets", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		_, err := ex.FetchTradablePairs(t.Context(), asset.Spot)
		require.NoError(t, err, "FetchTradablePairs must not error for spot")
		// Every other asset is fetched serially after spot, whatever order GetAssetTypes gives, as fetching one must not
		// forget the spot routes
		for _, a := range ex.GetAssetTypes(false) {
			if a != asset.Spot {
				t.Run(a.String(), func(t *testing.T) {
					_, err := ex.FetchTradablePairs(t.Context(), a)
					require.NoErrorf(t, err, "FetchTradablePairs must not error for %s", a)
				})
			}
		}
		assert.True(t, ex.isCoinbaseRoutedSpot("BTC_USDC"), "FetchTradablePairs should remember the spot Deribit routes to Coinbase Exchange")
		assert.False(t, ex.isCoinbaseRoutedSpot(wrapperTradesSpot), "FetchTradablePairs should not remember spot Deribit matches itself")
	})
}

func TestUpdateTradablePairs(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	require.NoError(t, ex.UpdateTradablePairs(t.Context()), "UpdateTradablePairs must not error")
	// The assets are read serially on ex before the routed spot check, so reading the pairs must not forget the routes
	for _, a := range ex.GetAssetTypes(false) {
		t.Run(a.String(), func(t *testing.T) {
			pairs, err := ex.GetAvailablePairs(a)
			require.NoErrorf(t, err, "GetAvailablePairs must not error for %s", a)
			assert.Truef(t, pairs.Contains(wrapperTestPair(t, a), true), "UpdateTradablePairs should store %s's test pair", a)
		})
	}
	assert.True(t, ex.isCoinbaseRoutedSpot("BTC_USDC"), "UpdateTradablePairs should remember the spot Deribit routes to Coinbase Exchange")

	t.Run("each asset's own pairs from one request", func(t *testing.T) {
		t.Parallel()
		ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
			return `{"jsonrpc":"2.0","result":[
				{"instrument_name":"BTC-PERPETUAL","kind":"future","is_active":true},{"instrument_name":"ETH-PERPETUAL","kind":"future","is_active":true},
				{"instrument_name":"BTC_USDC","kind":"spot","is_active":true},{"instrument_name":"ETH_USDC","kind":"spot","is_active":true},{"instrument_name":"SOL_USDC","kind":"spot"},
				{"instrument_name":"BTC-25DEC26-50000-C","kind":"option","is_active":true},{"instrument_name":"BTC-25DEC26-50000-P","kind":"option","is_active":true},
				{"instrument_name":"BTC-FS-25DEC26_PERP","kind":"future_combo","is_active":true},{"instrument_name":"ETH-FS-25DEC26_PERP","kind":"future_combo","is_active":true},
				{"instrument_name":"BTC-CS-25DEC26-50000_60000","kind":"option_combo","is_active":true},{"instrument_name":"BTC-PS-25DEC26-60000_50000","kind":"option_combo","is_active":true},
				{"instrument_name":"BTC-LATER","kind":"a kind Deribit adds later","is_active":true}]}`
		})
		require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Options, false), "SetAssetEnabled must not error")
		require.NoError(t, ex.UpdateTradablePairs(t.Context()), "UpdateTradablePairs must not error")
		assert.Equal(t, []string{`public/get_instruments {"currency":"any"}`}, sent(), "UpdateTradablePairs should make one request for every instrument")
		for a, exp := range map[asset.Item][]string{
			asset.Spot:        {"BTC_USDC", "ETH_USDC"},
			asset.Futures:     {"BTC-PERPETUAL", "ETH-PERPETUAL"},
			asset.Options:     {"BTC-25DEC26-50000-C", "BTC-25DEC26-50000-P"},
			asset.FutureCombo: {"BTC-FS-25DEC26_PERP", "ETH-FS-25DEC26_PERP"},
			asset.OptionCombo: {"BTC-CS-25DEC26-50000_60000", "BTC-PS-25DEC26-60000_50000"},
		} {
			t.Run(a.String(), func(t *testing.T) {
				t.Parallel()
				pairs, err := ex.GetAvailablePairs(a)
				require.NoErrorf(t, err, "GetAvailablePairs must not error for %s", a)
				assert.Equalf(t, exp, pairs.Strings(), "UpdateTradablePairs should store %s's active pairs", a)
			})
		}
	})

	t.Run("an instrument that cannot be read as a pair", func(t *testing.T) {
		t.Parallel()
		ex := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":[{"instrument_name":"","kind":"option","is_active":true},{"instrument_name":"BTC-ONE","kind":"future","is_active":true},{"instrument_name":"BTC_TWO","kind":"spot","is_active":true},{"instrument_name":"BTC-FS-THREE","kind":"future_combo","is_active":true},{"instrument_name":"BTC-CS-FOUR","kind":"option_combo","is_active":true}]}`)
		options, err := ex.GetAvailablePairs(asset.Options)
		require.NoError(t, err, "GetAvailablePairs must not error for options")
		err = ex.UpdateTradablePairs(t.Context())
		assert.ErrorIs(t, err, currency.ErrCreatingPair, "UpdateTradablePairs should report an instrument it cannot read as a pair")
		assert.NotErrorIs(t, err, currency.ErrCurrencyPairsEmpty, "UpdateTradablePairs should not report an asset it cannot read as having no pairs")
		for a, exp := range map[asset.Item][]string{
			asset.Spot:        {"BTC_TWO"},
			asset.Futures:     {"BTC-ONE"},
			asset.Options:     options.Strings(),
			asset.FutureCombo: {"BTC-FS-THREE"},
			asset.OptionCombo: {"BTC-CS-FOUR"},
		} {
			t.Run(a.String(), func(t *testing.T) {
				t.Parallel()
				pairs, err := ex.GetAvailablePairs(a)
				require.NoErrorf(t, err, "GetAvailablePairs must not error for %s", a)
				assert.Equalf(t, exp, pairs.Strings(), "UpdateTradablePairs should store %s's pairs whichever other asset it cannot read", a)
			})
		}
	})
}

func TestTradablePairs(t *testing.T) {
	t.Parallel()
	spot := func(base, quote string) currency.Pair {
		return currency.NewPairWithDelimiter(base, quote, currency.UnderscoreDelimiter)
	}
	routed := map[string]struct{}{"BTC_USDC": {}, "ETH_USDC": {}}
	for _, tc := range []struct {
		name        string
		a           asset.Item
		instruments []InstrumentResponse
		routed      map[string]struct{}
		exp         currency.Pairs
		expRouted   map[string]struct{}
		err         error
	}{
		{
			name: "each active spot instrument once, with those Deribit routes to Coinbase Exchange",
			a:    asset.Spot,
			instruments: []InstrumentResponse{
				{InstrumentName: "BTC_USDC", IsActive: true, IsCoinbaseExchangeRouted: true},
				{InstrumentName: "ETH_USDC", IsActive: true, IsCoinbaseSpotRouted: true},
				{InstrumentName: "ETH_BTC", IsActive: true},
				{InstrumentName: "ETH_BTC", IsActive: true},
				{InstrumentName: "SOL_USDC", IsCoinbaseExchangeRouted: true},
			},
			exp:       currency.Pairs{spot("BTC", "USDC"), spot("ETH", "USDC"), spot("ETH", "BTC")},
			expRouted: routed,
		},
		{
			name:        "futures, which leave the spot routed as it was",
			a:           asset.Futures,
			instruments: []InstrumentResponse{{InstrumentName: "BTC-PERPETUAL", IsActive: true, IsCoinbaseExchangeRouted: true}},
			routed:      routed,
			exp:         currency.Pairs{currency.NewPairWithDelimiter("BTC", "PERPETUAL", currency.DashDelimiter)},
			expRouted:   routed,
		},
		{
			name:        "spot Deribit no longer routes",
			a:           asset.Spot,
			instruments: []InstrumentResponse{{InstrumentName: "BTC_USDC", IsActive: true, IsCoinbaseExchangeRouted: true}, {InstrumentName: "ETH_USDC", IsActive: true}},
			routed:      routed,
			exp:         currency.Pairs{spot("BTC", "USDC"), spot("ETH", "USDC")},
			expRouted:   map[string]struct{}{"BTC_USDC": {}},
		},
		{
			name:        "spot Deribit routes none of any more",
			a:           asset.Spot,
			instruments: []InstrumentResponse{{InstrumentName: "BTC_USDC", IsActive: true}},
			routed:      routed,
			exp:         currency.Pairs{spot("BTC", "USDC")},
			expRouted:   map[string]struct{}{},
		},
		{
			name:        "an instrument it cannot parse, which leaves the spot routed as it was",
			a:           asset.Spot,
			instruments: []InstrumentResponse{{InstrumentName: "BTC_USDC", IsActive: true}, {InstrumentName: "", IsActive: true}},
			routed:      routed,
			expRouted:   routed,
			err:         currency.ErrCreatingPair,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			ex.coinbaseRoutedSpot = tc.routed
			pairs, err := ex.tradablePairs(tc.a, tc.instruments)
			assert.ErrorIsf(t, err, tc.err, "tradablePairs should return the expected error for %s", tc.name)
			assert.Equalf(t, tc.exp, pairs, "tradablePairs should return %s", tc.name)
			assert.Equalf(t, tc.expRouted, ex.coinbaseRoutedSpot, "tradablePairs should hold the spot Deribit routes after %s", tc.name)
		})
	}
}

func TestIsUnstreamedSubscription(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	ex.coinbaseRoutedSpot = map[string]struct{}{"BTC_USDC": {}}
	routed := currency.NewPairWithDelimiter("BTC", "USDC", currency.UnderscoreDelimiter)
	matched := currency.NewPairWithDelimiter("ETH", "BTC", currency.UnderscoreDelimiter)
	for _, tc := range []struct {
		name string
		sub  *subscription.Subscription
		exp  bool
	}{
		{name: "routed trades", sub: &subscription.Subscription{Asset: asset.Spot, Channel: subscription.AllTradesChannel, Pairs: currency.Pairs{routed}}, exp: true},
		{name: "routed candles", sub: &subscription.Subscription{Asset: asset.Spot, Channel: ChannelChartTrades, Pairs: currency.Pairs{routed}}, exp: true},
		{name: "routed trades of a pair without a delimiter", sub: &subscription.Subscription{Asset: asset.Spot, Channel: subscription.AllTradesChannel, Pairs: currency.Pairs{currency.NewPair(currency.BTC, currency.USDC)}}, exp: true},
		{name: "routed ticker", sub: &subscription.Subscription{Asset: asset.Spot, Channel: subscription.TickerChannel, Pairs: currency.Pairs{routed}}},
		{name: "matched trades", sub: &subscription.Subscription{Asset: asset.Spot, Channel: subscription.AllTradesChannel, Pairs: currency.Pairs{matched}}},
		{name: "futures trades", sub: &subscription.Subscription{Asset: asset.Futures, Channel: subscription.AllTradesChannel, Pairs: currency.Pairs{routed}}},
		{name: "trades of several pairs", sub: &subscription.Subscription{Asset: asset.Spot, Channel: subscription.AllTradesChannel, Pairs: currency.Pairs{routed, matched}}},
		{name: "an unknown channel", sub: &subscription.Subscription{Asset: asset.Spot, Channel: "bogus", Pairs: currency.Pairs{routed}}},
		{name: "spot trades of any currency", sub: &subscription.Subscription{Channel: ChannelTrades, Params: map[string]any{"kind": "spot"}}, exp: true},
		{name: "spot trades of a routed base", sub: &subscription.Subscription{Channel: ChannelTrades, Params: map[string]any{"kind": "spot", "currency": "btc"}}, exp: true},
		{name: "spot trades of a routed quote", sub: &subscription.Subscription{Channel: ChannelTrades, Params: map[string]any{"kind": "spot", "currency": currency.USDC}}, exp: true},
		{name: "spot trades of another currency", sub: &subscription.Subscription{Channel: ChannelTrades, Params: map[string]any{"kind": "spot", "currency": "ETH"}}},
		{name: "spot trades of a malformed currency", sub: &subscription.Subscription{Channel: ChannelTrades, Params: map[string]any{"kind": "spot", "currency": 1}}},
		{name: "future trades of any currency", sub: &subscription.Subscription{Channel: ChannelTrades, Params: map[string]any{"kind": "future"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, ex.isUnstreamedSubscription(tc.sub), "isUnstreamedSubscription should report %s correctly", tc.name)
		})
	}
}

func TestIsCoinbaseRoutedSpot(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	assert.False(t, ex.isCoinbaseRoutedSpot("BTC_USDC"), "isCoinbaseRoutedSpot should report nothing routed before spot is loaded")
	ex.coinbaseRoutedSpot = map[string]struct{}{"BTC_USDC": {}}
	for instrument, exp := range map[string]bool{"BTC_USDC": true, "btc_usdc": false, "BTC": false, "USDC": false, "ETH_USDC": false, "BTC-PERPETUAL": false, "": false} {
		t.Run(subtestName(instrument), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, ex.isCoinbaseRoutedSpot(instrument), "isCoinbaseRoutedSpot should report whether %q is a routed instrument", instrument)
		})
	}
}

func TestIsCoinbaseRoutedSpotCurrency(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	assert.False(t, ex.isCoinbaseRoutedSpotCurrency(channelAny), "isCoinbaseRoutedSpotCurrency should report nothing routed before spot is loaded")
	ex.coinbaseRoutedSpot = map[string]struct{}{"BTC_USDC": {}}
	for ccy, exp := range map[string]bool{channelAny: true, "BTC": true, "usdc": true, "ETH": false, "": false} {
		t.Run(subtestName(ccy), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, ex.isCoinbaseRoutedSpotCurrency(ccy), "isCoinbaseRoutedSpotCurrency should report whether %q is a routed pair's currency", ccy)
		})
	}
}

// wrapperTickerPair returns the pair UpdateTickers is tested with: the test pair, except for mock options, whose book
// summaries were recorded for another option
func wrapperTickerPair(t *testing.T, a asset.Item) currency.Pair {
	t.Helper()
	if mockTests && a == asset.Options {
		return currency.NewPairWithDelimiter("BTC", "25DEC26-104000-C", currency.DashDelimiter)
	}
	return wrapperTestPair(t, a)
}

func TestUpdateTickers(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	// The assets, the pair Deribit does not summarise and then an unsupported asset run serially and in order on ex, so a
	// refresh that relies on what an earlier one stored or returned fails
	for _, a := range ex.GetAssetTypes(false) {
		t.Run(a.String(), func(t *testing.T) {
			pair := wrapperTickerPair(t, a)
			setWrapperTestPairs(t, ex, a, pair)
			require.NoErrorf(t, ex.UpdateTickers(t.Context(), a), "UpdateTickers must not error for %s", a)
			tick, err := ticker.GetTicker(ex.Name, pair, a)
			require.NoErrorf(t, err, "GetTicker must not error for %s", a)
			assert.NotZerof(t, tick.MarkPrice, "UpdateTickers should store %s's mark price", a)
		})
	}

	t.Run("pair Deribit does not summarise", func(t *testing.T) {
		testUpdateTickersUnsummarised(t, ex)
	})
	assert.ErrorIs(t, ex.UpdateTickers(t.Context(), asset.Margin), asset.ErrNotSupported, "UpdateTickers should reject an unsupported asset")
	t.Run("an asset that is not enabled", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Futures, false), "SetAssetEnabled must not error")
		assert.ErrorIs(t, ex.UpdateTickers(t.Context(), asset.Futures), asset.ErrNotEnabled, "UpdateTickers should reject an asset that is not enabled")
	})
	t.Run("a pair without a name", func(t *testing.T) {
		t.Parallel()
		ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
			return `{"jsonrpc":"2.0","result":[{"instrument_name":"BTC-PERPETUAL","mark_price":82032.7}]}`
		})
		pair := wrapperTestPair(t, asset.Futures)
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, currency.Pairs{currency.EMPTYPAIR, pair}, false), "StorePairs must not error for the available pairs")
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, currency.Pairs{currency.EMPTYPAIR, pair}, true), "StorePairs must not error for the enabled pairs")
		err := ex.UpdateTickers(t.Context(), asset.Futures)
		require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "UpdateTickers must report the pair without a name")
		assert.NotErrorIs(t, err, errBookSummaryNotFound, "UpdateTickers should look for no summary of a pair without a name")
		assert.NotErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "UpdateTickers should ask for no summaries for a pair without a name")
		assert.Equal(t, []string{`public/get_book_summary_by_currency {"currency":"BTC","kind":"future"}`}, sent(), "UpdateTickers should request the other pair's summaries alone")
		tick, err := ticker.GetTicker(ex.Name, pair, asset.Futures)
		require.NoError(t, err, "GetTicker must not error for the other pair")
		assert.Equal(t, 82032.7, tick.MarkPrice, "UpdateTickers should store the other pair's ticker")
	})
	t.Run("a summary it cannot decode after one it can", func(t *testing.T) {
		t.Parallel()
		ex := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":[{"instrument_name":"BTC-PERPETUAL","mark_price":82032.7},{"instrument_name":"BTC-25DEC26","mark_price":"high"}]}`)
		pair := wrapperTestPair(t, asset.Futures)
		setWrapperTestPairs(t, ex, asset.Futures, pair)
		require.Error(t, ex.UpdateTickers(t.Context(), asset.Futures), "UpdateTickers must report a reply it cannot decode")
		_, err := ticker.GetTicker(ex.Name, pair, asset.Futures)
		assert.ErrorIs(t, err, ticker.ErrTickerNotFound, "UpdateTickers should store nothing from a reply it cannot decode")
	})
	t.Run("pair Deribit does not summarise on a new exchange", func(t *testing.T) {
		t.Parallel()
		testUpdateTickersUnsummarised(t, newTestExchange(t))
	})

	for _, tc := range []struct {
		name      string
		a         asset.Item
		pairs     []string
		requested []string
	}{
		{name: "spot summarised by quote currency", a: asset.Spot, pairs: []string{"BTC_USDC", "ETH_USDC", "SOL_USDC", "ETH_BTC"}, requested: []string{"USDC spot", "BTC spot"}},
		{name: "futures summarised by settlement currency", a: asset.Futures, pairs: []string{"BTC-PERPETUAL", "BTC-25DEC26", "ETH-PERPETUAL", "BTC_USDC-PERPETUAL", "SOL_USDC-PERPETUAL"}, requested: []string{"BTC future", "ETH future", "USDC future"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var mu sync.Mutex
			var requested []string
			ex := newWrapperServerExchange(t, func(_ string, params json.RawMessage) string {
				var req BookSummaryByCurrencyRequest
				assert.NoError(t, json.Unmarshal(params, &req), "Decoding the params should not error")
				mu.Lock()
				requested = append(requested, req.Currency.String()+" "+req.Kind)
				mu.Unlock()
				summaries := make([]string, len(tc.pairs))
				for i, name := range tc.pairs {
					summaries[i] = `{"instrument_name":"` + name + `","mark_price":` + strconv.Itoa(i+1) + `}`
				}
				return `{"jsonrpc":"2.0","result":[` + strings.Join(summaries, ",") + `]}`
			})
			pairs, err := currency.NewPairsFromStrings(tc.pairs)
			require.NoError(t, err, "NewPairsFromStrings must not error")
			setWrapperTestPairs(t, ex, tc.a, pairs...)
			require.NoError(t, ex.UpdateTickers(t.Context(), tc.a), "UpdateTickers must not error")
			assert.Equal(t, tc.requested, requested, "UpdateTickers should request one summary per currency")
			for i, pair := range pairs {
				tick, err := ticker.GetTicker(ex.Name, pair, tc.a)
				require.NoErrorf(t, err, "GetTicker must not error for %s", pair)
				assert.Equalf(t, float64(i+1), tick.MarkPrice, "UpdateTickers should store %s's own summary", pair)
			}
		})
	}
}

// testUpdateTickersUnsummarised checks that UpdateTickers reports a futures pair Deribit does not summarise and still
// stores the ticker of the pair beside it that Deribit does
func testUpdateTickersUnsummarised(t *testing.T, ex *Exchange) {
	t.Helper()
	pair := wrapperTestPair(t, asset.Futures)
	unsummarised := currency.NewPairWithDelimiter("BTC", "01JAN20", currency.DashDelimiter)
	setWrapperTestPairs(t, ex, asset.Futures, pair, unsummarised)
	err := ex.UpdateTickers(t.Context(), asset.Futures)
	assert.ErrorIs(t, err, errBookSummaryNotFound, "UpdateTickers should report a pair Deribit does not summarise")
	assert.ErrorContains(t, err, "BTC-01JAN20", "UpdateTickers should name the pair Deribit does not summarise")
	tick, err := ticker.GetTicker(ex.Name, pair, asset.Futures)
	require.NoError(t, err, "GetTicker must not error for the summarised pair")
	if mockTests {
		exp := &ticker.Price{
			ExchangeName: ex.Name,
			Pair:         pair,
			AssetType:    asset.Futures,
			LastUpdated:  time.UnixMilli(1792117610662),
			Bid:          82032,
			Ask:          82032.5,
			Last:         82036,
			Close:        82036,
			High:         83000,
			Low:          79709.5,
			BaseVolume:   25208.76381846,
			QuoteVolume:  2049538340,
			MarkPrice:    82032.7,
			OpenInterest: 869347230,
		}
		assert.Equal(t, exp, tick, "UpdateTickers should store the summarised pair's ticker")
	}
}

func TestSummaryCurrency(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		a          asset.Item
		instrument string
		exp        currency.Code
	}{
		{a: asset.Spot, instrument: "ETH_BTC", exp: currency.BTC},
		{a: asset.Spot, instrument: "BTC_USDC", exp: currency.USDC},
		{a: asset.Spot, instrument: "BTCUSDC", exp: currency.EMPTYCODE},
		{a: asset.Futures, instrument: "BTC-PERPETUAL", exp: currency.BTC},
		{a: asset.Futures, instrument: "ETH_USDC-PERPETUAL", exp: currency.USDC},
		{a: asset.Options, instrument: "XRP_USDC-30OCT26-1d46-P", exp: currency.USDC},
		{a: asset.Options, instrument: "BTC-27NOV26-90000-C", exp: currency.BTC},
		{a: asset.FutureCombo, instrument: "ETH_USDC-FS-27NOV26_PERP", exp: currency.USDC},
		{a: asset.OptionCombo, instrument: "BTC-CS-26MAR27-100000_130000", exp: currency.BTC},
	} {
		t.Run(tc.instrument, func(t *testing.T) {
			t.Parallel()
			assert.Truef(t, tc.exp.Equal(summaryCurrency(tc.a, tc.instrument)), "summaryCurrency should summarise %s under %s", tc.instrument, tc.exp)
		})
	}
}

func TestSettlementCurrency(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		instrument string
		exp        currency.Code
	}{
		{instrument: "BTC-PERPETUAL", exp: currency.BTC},
		{instrument: "BTC-27NOV26", exp: currency.BTC},
		{instrument: "SOL_USDC-PERPETUAL", exp: currency.USDC},
		{instrument: "BTC_USDC-PERPETUAL", exp: currency.USDC},
		{instrument: "BTCDVOL_USDC-1OCT25", exp: currency.USDC},
		{instrument: "XRP_USDC-31OCT26-0d625-C", exp: currency.USDC},
		{instrument: "BTC-27NOV26-90000-C", exp: currency.BTC},
		{instrument: "ETH_USDC-FS-27NOV26_PERP", exp: currency.USDC},
		{instrument: "BTC-FS-27NOV26_PERP", exp: currency.BTC},
		{instrument: "XRP_USDC-CBUT-26SEP25-2d9_3d2_3d4", exp: currency.USDC},
		{instrument: "BTC-ICOND-14NOV25-100000_105000_125000_130000", exp: currency.BTC},
		{instrument: "BTC", exp: currency.BTC},
		{instrument: "", exp: currency.EMPTYCODE},
	} {
		t.Run(subtestName(tc.instrument), func(t *testing.T) {
			t.Parallel()
			assert.Truef(t, tc.exp.Equal(settlementCurrency(tc.instrument)), "settlementCurrency should settle %q in %s", tc.instrument, tc.exp)
		})
	}
}

func TestUpdateTicker(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	// The assets run serially on ex before the mock check fetches the futures ticker again, so a second fetch that relies
	// on the first fails
	for _, a := range ex.GetAssetTypes(false) {
		t.Run(a.String(), func(t *testing.T) {
			pair := wrapperTestPair(t, a)
			tick, err := ex.UpdateTicker(t.Context(), pair, a)
			require.NoErrorf(t, err, "UpdateTicker must not error for %s", a)
			assert.Equalf(t, a, tick.AssetType, "UpdateTicker should return %s's ticker", a)
			assert.NotZerof(t, tick.LastUpdated, "UpdateTicker should return %s's ticker time", a)
		})
	}
	if mockTests {
		pair := wrapperTestPair(t, asset.Futures)
		tick, err := ex.UpdateTicker(t.Context(), pair, asset.Futures)
		require.NoError(t, err, "UpdateTicker must not error")
		exp := &ticker.Price{
			ExchangeName: ex.Name,
			Pair:         pair,
			AssetType:    asset.Futures,
			LastUpdated:  time.UnixMilli(1792109806455),
			Bid:          82312.5,
			BidSize:      96920,
			Ask:          82313,
			AskSize:      10,
			Last:         82306.5,
			Close:        82306.5,
			High:         83000,
			Low:          79709.5,
			BaseVolume:   26600.15102531,
			QuoteVolume:  2162019170,
			MarkPrice:    82302.33,
			IndexPrice:   82285.56,
			OpenInterest: 862179360,
		}
		assert.Equal(t, exp, tick, "UpdateTicker should convert the ticker")
	}
	_, err := e.UpdateTicker(t.Context(), currency.EMPTYPAIR, asset.Futures)
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "UpdateTicker should reject an empty pair")
	t.Run("a linear perpetual", func(t *testing.T) {
		t.Parallel()
		ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
			return `{"jsonrpc":"2.0","result":{"instrument_name":"BTC_USDC-PERPETUAL","best_bid_price":78186,"best_ask_price":78187}}`
		})
		_, err := ex.UpdateTicker(t.Context(), currency.NewPairWithDelimiter("BTC", "USDC-PERPETUAL", currency.DashDelimiter), asset.Futures)
		require.NoError(t, err, "UpdateTicker must not error for a linear perpetual")
		assert.Equal(t, []string{`public/ticker {"instrument_name":"BTC_USDC-PERPETUAL"}`}, sent(), "UpdateTicker should name a linear perpetual as Deribit does")
	})
	t.Run("a ticker the store refuses", func(t *testing.T) {
		t.Parallel()
		locked := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":{"instrument_name":"BTC-PERPETUAL","best_bid_price":78187,"best_ask_price":78187}}`)
		tick, err := locked.UpdateTicker(t.Context(), wrapperTestPair(t, asset.Futures), asset.Futures)
		assert.ErrorIs(t, err, ticker.ErrBidEqualsAsk, "UpdateTicker should report a ticker whose bid equals its ask")
		assert.Nil(t, tick, "UpdateTicker should return no ticker with an error")
	})
}

func TestTickerResponseTickerPrice(t *testing.T) {
	t.Parallel()
	pair := currency.NewPairWithDelimiter("BTC", "27NOV26-90000-C", currency.DashDelimiter)
	data := &TickerResponse{
		Timestamp:     types.Time(time.UnixMilli(1792109806455)),
		BestBidPrice:  0.018,
		BestBidAmount: 3.3,
		BestAskPrice:  0.0185,
		BestAskAmount: 16,
		LastPrice:     0.0182,
		MarkPrice:     0.0183,
		IndexPrice:    82285.56,
		OpenInterest:  450,
		Stats:         TickerStats{High: 0.02, Low: 0.017, Volume: 12, VolumeUSD: 18000, VolumeNotional: 0},
	}
	exp := &ticker.Price{
		ExchangeName: "Deribit",
		Pair:         pair,
		AssetType:    asset.Options,
		LastUpdated:  time.UnixMilli(1792109806455),
		Bid:          0.018,
		BidSize:      3.3,
		Ask:          0.0185,
		AskSize:      16,
		Last:         0.0182,
		Close:        0.0182,
		High:         0.02,
		Low:          0.017,
		BaseVolume:   12,
		MarkPrice:    0.0183,
		IndexPrice:   82285.56,
		OpenInterest: 450,
	}
	assert.Equal(t, exp, data.tickerPrice("Deribit", pair, asset.Options), "tickerPrice should convert the ticker, leaving out an option's USD volume")

	for _, tc := range []struct {
		name           string
		a              asset.Item
		volumeNotional float64
		quoteVolume    float64
	}{
		{name: "every value set", a: asset.Options, volumeNotional: 31, quoteVolume: 31},
		{name: "every value set but the notional volume", a: asset.Futures, quoteVolume: 30},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			data := &TickerResponse{
				InstrumentName: "BTC-27NOV26-90000-C", Timestamp: types.Time(time.UnixMilli(1792109806455)), State: "open",
				BestBidPrice: 1, BestBidAmount: 2, BestAskPrice: 3, BestAskAmount: 4, LastPrice: 5, MarkPrice: 6, IndexPrice: 7, MinPrice: 8, MaxPrice: 9, OpenInterest: 10,
				EstimatedDeliveryPrice: 11, SettlementPrice: 12, DeliveryPrice: 13, CurrentFunding: 14, Funding8Hour: 15, InterestValue: 16,
				BidImpliedVolatility: 17, AskImpliedVolatility: 18, MarkImpliedVolatility: 19, InterestRate: 20, UnderlyingPrice: 21, ImpliedBid: 22, ImpliedAsk: 23, AnchorMinPrice: 24, AnchorMaxPrice: 25,
				Stats: TickerStats{High: 26, Low: 27, PriceChange: 28, Volume: 29, VolumeUSD: 30, VolumeNotional: tc.volumeNotional},
			}
			exp := &ticker.Price{
				ExchangeName: "Deribit", Pair: pair, AssetType: tc.a, LastUpdated: time.UnixMilli(1792109806455),
				Bid: 1, BidSize: 2, Ask: 3, AskSize: 4, Last: 5, Close: 5, High: 26, Low: 27, BaseVolume: 29, QuoteVolume: tc.quoteVolume, MarkPrice: 6, IndexPrice: 7, OpenInterest: 10,
			}
			assert.Equal(t, exp, data.tickerPrice("Deribit", pair, tc.a), "tickerPrice should take each value from its own field")
		})
	}

	t.Run("an open interest with a fraction", func(t *testing.T) {
		t.Parallel()
		data := &TickerResponse{OpenInterest: 450.3}
		assert.Equal(t, 450.3, data.tickerPrice("Deribit", pair, asset.Options).OpenInterest, "tickerPrice should keep the open interest's fraction")
	})
}

func TestBookSummaryResponseTickerPrice(t *testing.T) {
	t.Parallel()
	pair := currency.NewPairWithDelimiter("BTC", "USDC", currency.UnderscoreDelimiter)
	summary := &BookSummaryResponse{
		CreationTimestamp: types.Time(time.UnixMilli(1792117610661)),
		BidPrice:          82001.12,
		AskPrice:          82001.13,
		LastPrice:         82001.5,
		High:              83000,
		Low:               80000,
		Volume:            12.5,
		VolumeUSD:         1025000,
		MarkPrice:         82007.58,
		OpenInterest:      0,
	}
	exp := &ticker.Price{
		ExchangeName: "Deribit",
		Pair:         pair,
		AssetType:    asset.Spot,
		LastUpdated:  time.UnixMilli(1792117610661),
		Bid:          82001.12,
		Ask:          82001.13,
		Last:         82001.5,
		Close:        82001.5,
		High:         83000,
		Low:          80000,
		BaseVolume:   12.5,
		QuoteVolume:  1025000,
		MarkPrice:    82007.58,
	}
	assert.Equal(t, exp, summary.tickerPrice("Deribit", pair, asset.Spot), "tickerPrice should convert the summary, taking the USD volume without a notional volume")
	t.Run("an instrument without a trade", func(t *testing.T) {
		t.Parallel()
		untraded := &BookSummaryResponse{CreationTimestamp: summary.CreationTimestamp, BidPrice: 82001.12, AskPrice: 82001.13, MarkPrice: 82007.58}
		exp := &ticker.Price{ExchangeName: "Deribit", Pair: pair, AssetType: asset.Spot, LastUpdated: time.UnixMilli(1792117610661), Bid: 82001.12, Ask: 82001.13, MarkPrice: 82007.58}
		assert.Equal(t, exp, untraded.tickerPrice("Deribit", pair, asset.Spot), "tickerPrice should leave out the last price of an instrument without a trade")
	})

	option := currency.NewPairWithDelimiter("BTC", "25DEC26-104000-C", currency.DashDelimiter)
	for _, tc := range []struct {
		name     string
		a        asset.Item
		pair     currency.Pair
		notional float64
		exp      float64
	}{
		{name: "spot with a notional volume", a: asset.Spot, pair: pair, notional: 12.5, exp: 12.5},
		{name: "option with a notional volume", a: asset.Options, pair: option, notional: 2.5, exp: 2.5},
		{name: "option without a notional volume", a: asset.Options, pair: option},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			withNotional := *summary
			withNotional.VolumeNotional = tc.notional
			assert.Equalf(t, tc.exp, withNotional.tickerPrice("Deribit", tc.pair, tc.a).QuoteVolume, "tickerPrice should take the notional volume, %v, as the quote volume of the %s summary", tc.notional, tc.a)
		})
	}

	for _, tc := range []struct {
		name           string
		a              asset.Item
		volumeNotional float64
		quoteVolume    float64
	}{
		{name: "every value set", a: asset.Options, volumeNotional: 18, quoteVolume: 18},
		{name: "every value set but the notional volume", a: asset.Futures, quoteVolume: 17},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			summary := &BookSummaryResponse{
				InstrumentName: "BTC-25DEC26-104000-C", BaseCurrency: currency.BTC, QuoteCurrency: currency.BTC, CreationTimestamp: types.Time(time.UnixMilli(1792117610661)),
				BidPrice: 1, AskPrice: 2, MidPrice: 3, MarkPrice: 4, LastPrice: 5, High: 6, Low: 7, PriceChange: 8, OpenInterest: 9, EstimatedDeliveryPrice: 10, CurrentFunding: 11, Funding8Hour: 12,
				MarkImpliedVolatility: 13, InterestRate: 14, UnderlyingPrice: 15, Volume: 16, VolumeUSD: 17, VolumeNotional: tc.volumeNotional,
			}
			exp := &ticker.Price{
				ExchangeName: "Deribit", Pair: option, AssetType: tc.a, LastUpdated: time.UnixMilli(1792117610661),
				Bid: 1, Ask: 2, Last: 5, Close: 5, High: 6, Low: 7, BaseVolume: 16, QuoteVolume: tc.quoteVolume, MarkPrice: 4, OpenInterest: 9,
			}
			assert.Equal(t, exp, summary.tickerPrice("Deribit", option, tc.a), "tickerPrice should take each value from its own field")
		})
	}

	t.Run("a high and an open interest with fractions", func(t *testing.T) {
		t.Parallel()
		fractions := (&BookSummaryResponse{High: 0.0425, OpenInterest: 450.3}).tickerPrice("Deribit", option, asset.Options)
		assert.Equal(t, 0.0425, fractions.High, "tickerPrice should keep the high's fraction")
		assert.Equal(t, 450.3, fractions.OpenInterest, "tickerPrice should keep the open interest's fraction")
	})
}

func TestUpdateOrderbook(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	// The assets run serially on ex before the mock check fetches the futures book again, so a second fetch that relies on
	// the first fails
	for _, a := range ex.GetAssetTypes(false) {
		t.Run(a.String(), func(t *testing.T) {
			pair := wrapperTestPair(t, a)
			book, err := ex.UpdateOrderbook(t.Context(), pair, a)
			require.NoErrorf(t, err, "UpdateOrderbook must not error for %s", a)
			assert.Equalf(t, a, book.Asset, "UpdateOrderbook should return %s's book", a)
		})
	}
	if mockTests {
		pair := wrapperTestPair(t, asset.Futures)
		book, err := ex.UpdateOrderbook(t.Context(), pair, asset.Futures)
		require.NoError(t, err, "UpdateOrderbook must not error")
		assert.NotZero(t, book.InsertedAt, "UpdateOrderbook should return the book stored, which holds the time it was stored")
		book.InsertedAt = time.Time{}
		exp := &orderbook.Book{
			Exchange:          ex.Name,
			Pair:              pair,
			Asset:             asset.Futures,
			Bids:              orderbook.Levels{{Price: 82032, Amount: 16120}, {Price: 82031.5, Amount: 10}, {Price: 82031, Amount: 30}, {Price: 82028.5, Amount: 70}, {Price: 82027.5, Amount: 62230}},
			Asks:              orderbook.Levels{{Price: 82032.5, Amount: 105130}, {Price: 82033, Amount: 102450}, {Price: 82033.5, Amount: 10}, {Price: 82034, Amount: 77770}, {Price: 82034.5, Amount: 3600}},
			LastUpdated:       time.UnixMilli(1792117611194),
			LastUpdateID:      178660908974,
			ValidateOrderbook: ex.ValidateOrderbook,
			RestSnapshot:      true,
		}
		assert.Equal(t, exp, book, "UpdateOrderbook should convert the book, each side best first")
	}
	_, err := e.UpdateOrderbook(t.Context(), currency.EMPTYPAIR, asset.Futures)
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "UpdateOrderbook should reject an empty pair")
	t.Run("a linear perpetual", func(t *testing.T) {
		t.Parallel()
		ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
			return `{"jsonrpc":"2.0","result":{"instrument_name":"BTC_USDC-PERPETUAL","bids":[[78186,1]],"asks":[[78187,1]],"timestamp":1792117611194,"change_id":1}}`
		})
		_, err := ex.UpdateOrderbook(t.Context(), currency.NewPairWithDelimiter("BTC", "USDC-PERPETUAL", currency.DashDelimiter), asset.Futures)
		require.NoError(t, err, "UpdateOrderbook must not error for a linear perpetual")
		assert.Equal(t, []string{`public/get_order_book {"instrument_name":"BTC_USDC-PERPETUAL","depth":1000}`}, sent(), "UpdateOrderbook should name a linear perpetual as Deribit does")
	})

	// Trimmed from live combo books
	for _, tc := range []struct {
		name, book string
		bids, asks orderbook.Levels
	}{
		{
			name: "ETH-FS-25DEC26_PERP",
			book: `"bids":[[0.0,75000.0],[-0.1,500.0],[-0.15,200000.0]],"asks":[[0.05,202166.0],[0.35,225000.0]]`,
			bids: orderbook.Levels{{Price: 0, Amount: 75000}, {Price: -0.1, Amount: 500}, {Price: -0.15, Amount: 200000}},
			asks: orderbook.Levels{{Price: 0.05, Amount: 202166}, {Price: 0.35, Amount: 225000}},
		},
		{
			name: "XRP_USDC-CSR12-25DEC26-1d15_1d25",
			book: `"bids":[[-0.0005,50000.0],[-0.002,50000.0]],"asks":[[0.0,25000.0],[0.0015,25000.0]]`,
			bids: orderbook.Levels{{Price: -0.0005, Amount: 50000}, {Price: -0.002, Amount: 50000}},
			asks: orderbook.Levels{{Price: 0, Amount: 25000}, {Price: 0.0015, Amount: 25000}},
		},
	} {
		t.Run(tc.name+" quoted at a zero price", func(t *testing.T) {
			t.Parallel()
			a, pair, err := getAssetPairByInstrument(tc.name)
			require.NoError(t, err, "getAssetPairByInstrument must not error")
			ex := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":{"instrument_name":"`+tc.name+`","timestamp":1797949295034,"change_id":7,`+tc.book+`}}`)
			ex.ValidateOrderbook = true
			book, err := ex.UpdateOrderbook(t.Context(), pair, a)
			require.NoError(t, err, "UpdateOrderbook must not error for a combo quoted at a zero price")
			assert.Equal(t, tc.bids, book.Bids, "UpdateOrderbook should return every bid")
			assert.Equal(t, tc.asks, book.Asks, "UpdateOrderbook should return every ask")
		})
	}

	for a, pair := range refusalTestPairs(t) {
		for _, validated := range []bool{true, false} {
			t.Run(a.String()+" with a zero bid, with validation "+strconv.FormatBool(validated), func(t *testing.T) {
				t.Parallel()
				ex := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":{"instrument_name":"`+pair.String()+`","timestamp":1792117611194,"change_id":7,"bids":[[1,10],[0,20]],"asks":[[2,30]]}}`)
				ex.ValidateOrderbook = validated
				book, err := ex.UpdateOrderbook(t.Context(), pair, a)
				if validated && !a.IsMultiLeg() {
					require.ErrorIs(t, err, orderbook.ErrPriceZero, "UpdateOrderbook must refuse a zero price outside a combo")
				} else {
					require.NoError(t, err, "UpdateOrderbook must not error for a zero price of a combo, or when validation is off")
				}
				require.NotNil(t, book, "UpdateOrderbook must return the book it was sent")
				assert.Equal(t, orderbook.Levels{{Price: 1, Amount: 10}, {Price: 0, Amount: 20}}, book.Bids, "UpdateOrderbook should return the bids as sent")
			})
		}
	}

	for _, validated := range []bool{true, false} {
		t.Run("bids out of order, with validation "+strconv.FormatBool(validated), func(t *testing.T) {
			t.Parallel()
			ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
				return `{"jsonrpc":"2.0","result":{"instrument_name":"BTC-PERPETUAL","timestamp":1792117611194,"change_id":7,"bids":[[82031,10],[82032,20]],"asks":[[82033,30]]}}`
			})
			ex.ValidateOrderbook = validated
			pair := wrapperTestPair(t, asset.Futures)
			book, err := ex.UpdateOrderbook(t.Context(), pair, asset.Futures)
			assert.Equal(t, []string{`public/get_order_book {"instrument_name":"BTC-PERPETUAL","depth":1000}`}, sent(), "UpdateOrderbook should request the instrument's book once, at the depth used")
			require.NotNil(t, book, "UpdateOrderbook must return the book it was sent")
			assert.Equal(t, orderbook.Levels{{Price: 82031, Amount: 10}, {Price: 82032, Amount: 20}}, book.Bids, "UpdateOrderbook should return the bids as sent")
			_, getErr := orderbook.Get(ex.Name, pair, asset.Futures)
			if validated {
				require.ErrorContains(t, err, "pricing out of order", "UpdateOrderbook must refuse a book out of order")
				assert.ErrorIs(t, getErr, orderbook.ErrOrderbookNotFound, "UpdateOrderbook should not store a book it refuses")
			} else {
				require.NoError(t, err, "UpdateOrderbook must not check a book when validation is off")
				assert.NoError(t, getErr, "UpdateOrderbook should store the book")
			}
		})
	}
}

func TestOrderBookLevels(t *testing.T) {
	t.Parallel()

	t.Run("zero and negative prices kept", func(t *testing.T) {
		t.Parallel()
		levels := orderBookLevels([]OrderBookLevel{{Price: 1.5, Amount: 10}, {Price: 0, Amount: 20}, {Price: -0.5, Amount: 30}})
		assert.Equal(t, orderbook.Levels{{Price: 1.5, Amount: 10}, {Price: 0, Amount: 20}, {Price: -0.5, Amount: 30}}, levels, "orderBookLevels should keep the levels a combo's spread is quoted at")
	})

	t.Run("levels without an amount left out", func(t *testing.T) {
		t.Parallel()
		// Trimmed from a live spot book, which holds levels without an amount among those with one
		levels := orderBookLevels([]OrderBookLevel{{Price: 2316.65, Amount: 1.575089}, {Price: 2316.48, Amount: 0.000306}, {Price: 2308.83, Amount: 0}, {Price: 2308.74, Amount: 0}, {Price: 2308.72, Amount: 0.081381}})
		assert.Equal(t, orderbook.Levels{{Price: 2316.65, Amount: 1.575089}, {Price: 2316.48, Amount: 0.000306}, {Price: 2308.72, Amount: 0.081381}}, levels, "orderBookLevels should leave out levels without an amount")
	})

	t.Run("prices below one kept", func(t *testing.T) {
		t.Parallel()
		// An option quoted in BTC is priced at a fraction of one
		levels := orderBookLevels([]OrderBookLevel{{Price: 0.0405, Amount: 12.5}, {Price: 0.0001, Amount: 3}})
		assert.Equal(t, orderbook.Levels{{Price: 0.0405, Amount: 12.5}, {Price: 0.0001, Amount: 3}}, levels, "orderBookLevels should keep levels priced below one")
	})

	t.Run("small amounts kept", func(t *testing.T) {
		t.Parallel()
		// Trimmed from a live spot book, whose levels hold amounts as small as 0.00000001
		levels := orderBookLevels([]OrderBookLevel{{Price: 81141.98, Amount: 0.0000156}, {Price: 81143.05, Amount: 0.00000001}, {Price: 81143.34, Amount: 0.00001528}})
		assert.Equal(t, orderbook.Levels{{Price: 81141.98, Amount: 0.0000156}, {Price: 81143.05, Amount: 0.00000001}, {Price: 81143.34, Amount: 0.00001528}}, levels, "orderBookLevels should keep levels with small amounts")
	})
}

func TestUpdateAccountBalances(t *testing.T) { //nolint:tparallel // Its limits can run out beside other tests, so only its cases run in parallel
	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex := newTestExchange(t)
		subAccounts, err := ex.UpdateAccountBalances(t.Context(), asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		require.Len(t, subAccounts, 1, "UpdateAccountBalances must return one subaccount")
		assert.Equal(t, asset.Futures, subAccounts[0].AssetType, "UpdateAccountBalances should label the balances with the asset requested")
		assertBalancesSavedUnderSpot(t, ex)
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex := newTestExchange(t)
		subAccounts, err := ex.UpdateAccountBalances(t.Context(), asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		require.Len(t, subAccounts, 1, "UpdateAccountBalances must return one subaccount")
		assert.Equal(t, asset.Futures, subAccounts[0].AssetType, "UpdateAccountBalances should label the balances with the asset requested")
		btc := subAccounts[0].Balances[currency.BTC]
		assert.Equal(t, 302.60065765, btc.Total, "UpdateAccountBalances should take the cash balance as the total")
		assert.Equal(t, 301.35396172, btc.Free, "UpdateAccountBalances should take the withdrawable funds as free")
		assert.InDelta(t, 302.60065765-301.35396172, btc.Hold, 1e-9, "UpdateAccountBalances should hold the rest of the balance")
		eth := subAccounts[0].Balances[currency.ETH]
		assert.Equal(t, 100.0, eth.Total, "UpdateAccountBalances should return every currency's balance")
		assert.Equal(t, 99.999597, eth.Free, "UpdateAccountBalances should take each currency's withdrawable funds as free")
		assert.InDelta(t, 100-99.999597, eth.Hold, 1e-9, "UpdateAccountBalances should hold the rest of each currency's balance")
		assertBalancesSavedUnderSpot(t, ex)
	})

	t.Run("each currency's whole balance", func(t *testing.T) {
		t.Parallel()
		ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
			return `{"jsonrpc":"2.0","result":{"summaries":[{"currency":"BTC","balance":5.5,"available_withdrawal_funds":4.25},{"currency":"ETH","balance":2.5,"available_withdrawal_funds":3.25},{"currency":"USDC","balance":0,"available_withdrawal_funds":0},{"currency":"SOL","balance":-0.5,"available_withdrawal_funds":0},{"currency":"XRP","balance":1.25,"available_funds":1.25,"available_withdrawal_funds":0}]}}`
		})
		subAccounts, err := ex.UpdateAccountBalances(t.Context(), asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		assert.Equal(t, []string{"private/get_account_summaries {}"}, sent(), "UpdateAccountBalances should ask once for the summaries alone")
		require.Len(t, subAccounts, 1, "UpdateAccountBalances must return one subaccount")
		for c, balance := range subAccounts[0].Balances {
			assert.NotZerof(t, balance.UpdatedAt, "UpdateAccountBalances should return when the %s balance was updated", c)
			balance.UpdatedAt = time.Time{}
			subAccounts[0].Balances[c] = balance
		}
		exp := &accounts.SubAccount{AssetType: asset.Futures, Balances: accounts.CurrencyBalances{
			currency.BTC:  {Currency: currency.BTC, Total: 5.5, Hold: 1.25, Free: 4.25},
			currency.ETH:  {Currency: currency.ETH, Total: 2.5, Free: 3.25},
			currency.USDC: {Currency: currency.USDC},
			currency.SOL:  {Currency: currency.SOL, Total: -0.5},
			currency.XRP:  {Currency: currency.XRP, Total: 1.25, Hold: 1.25},
		}}
		assert.Equal(t, exp, subAccounts[0], "UpdateAccountBalances should hold what cannot be withdrawn, and nothing when more than the balance can be")
	})

	t.Run("saved once under spot whichever asset asks", func(t *testing.T) {
		t.Parallel()
		var ethBalance atomic.Int64
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			summaries := fmt.Sprintf(`{"currency":"ETH","balance":%[1]d,"available_withdrawal_funds":%[1]d}`, ethBalance.Load())
			switch ethBalance.Load() {
			case -1:
				summaries = ""
			case 1:
				summaries += `,{"currency":"BTC","balance":5,"available_withdrawal_funds":5}`
			}
			_, err := fmt.Fprintf(w, `{"jsonrpc":"2.0","result":{"summaries":[%s]}}`, summaries)
			assert.NoError(t, err, "Writing the response should not error")
		}))
		require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.OptionCombo, false), "SetAssetEnabled must not error")
		// Each asset's update reads a different ETH balance, so a copy saved under an earlier asset would be totalled
		// with it, and only the first holds BTC
		for i, a := range ex.GetAssetTypes(false) {
			ethBalance.Store(int64(i + 1))
			subAccounts, err := ex.UpdateAccountBalances(t.Context(), a)
			require.NoErrorf(t, err, "UpdateAccountBalances must not error for %s", a)
			require.Lenf(t, subAccounts, 1, "UpdateAccountBalances must return one subaccount for %s", a)
			assert.Equalf(t, a, subAccounts[0].AssetType, "UpdateAccountBalances should label the balances with the asset requested, %s", a)
			assert.Equalf(t, float64(i+1), subAccounts[0].Balances[currency.ETH].Total, "UpdateAccountBalances should return the balance read for %s", a)
			assertBalancesSavedUnderSpot(t, ex)
			totals, err := ex.Accounts.CurrencyBalances(nil, asset.All)
			require.NoError(t, err, "CurrencyBalances must not error")
			assert.Equalf(t, float64(i+1), totals[currency.ETH].Total, "the account store should total the balance once after the update for %s", a)
			if i > 0 {
				assert.NotContainsf(t, totals, currency.BTC, "the update for %s should drop a currency the wallet no longer holds", a)
			}
		}

		ethBalance.Store(-1)
		subAccounts, err := ex.UpdateAccountBalances(t.Context(), asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error for an empty wallet")
		require.Len(t, subAccounts, 1, "UpdateAccountBalances must return one subaccount for an empty wallet")
		assert.Empty(t, subAccounts[0].Balances, "UpdateAccountBalances should return no balances for an empty wallet")
		_, err = ex.Accounts.CurrencyBalances(nil, asset.All)
		assert.ErrorIs(t, err, accounts.ErrNoBalances, "UpdateAccountBalances should clear the balances saved when the wallet is empty")
	})

	t.Run("save failure", func(t *testing.T) {
		t.Parallel()
		ex := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":{"summaries":[{"currency":"ETH","balance":2,"available_withdrawal_funds":2}]}}`)
		// A balance stamped later than the reply refuses it as out of sequence
		later := accounts.Balance{Total: 1, Free: 1, UpdatedAt: time.Now().Add(time.Hour)}
		require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{{AssetType: asset.Spot, Balances: accounts.CurrencyBalances{currency.ETH: later}}}, true), "Save must not error")
		_, err := ex.UpdateAccountBalances(t.Context(), asset.Futures)
		assert.ErrorContains(t, err, "out of sequence", "UpdateAccountBalances should return a failure to save the balances")
	})

	t.Run("reply requested before a notification", func(t *testing.T) {
		t.Parallel()
		var ex *Exchange
		ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			// Notifications handled while the request is answered are newer than its reply
			assert.NoError(t, ex.wsHandlePortfolio(t.Context(), notification("user.portfolio.any", `{"currency":"ETH","balance":3,"available_withdrawal_funds":3}`)), "wsHandlePortfolio should not error")
			assert.NoError(t, ex.wsHandlePortfolio(t.Context(), notification("user.portfolio.any", `{"currency":"BTC","balance":1,"available_withdrawal_funds":1}`)), "wsHandlePortfolio should not error")
			_, err := w.Write([]byte(`{"jsonrpc":"2.0","result":{"summaries":[{"currency":"ETH","balance":2,"available_withdrawal_funds":2}]}}`))
			assert.NoError(t, err, "Writing the response should not error")
		}))
		subAccounts, err := ex.UpdateAccountBalances(t.Context(), asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		require.Len(t, subAccounts, 1, "UpdateAccountBalances must return one subaccount")
		assert.Equal(t, asset.Futures, subAccounts[0].AssetType, "UpdateAccountBalances should label the balances with the asset requested")
		assert.Equal(t, 3.0, subAccounts[0].Balances[currency.ETH].Total, "UpdateAccountBalances should return the newer balance saved")
		assert.Equal(t, 1.0, subAccounts[0].Balances[currency.BTC].Total, "UpdateAccountBalances should return the currency saved while it was requested")
		assertBalancesSavedUnderSpot(t, ex)
		for c, exp := range map[currency.Code]float64{currency.ETH: 3, currency.BTC: 1} {
			balance, err := savedBalance(t, ex, asset.Spot, c)
			require.NoErrorf(t, err, "the %s balance must be saved", c)
			assert.Equalf(t, exp, balance.Total, "UpdateAccountBalances should not save its older reply over the %s notification", c)
		}
	})

	t.Run("reply for credentials no notification saved", func(t *testing.T) {
		t.Parallel()
		var ex *Exchange
		ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			// The websocket's notifications carry the exchange's own credentials' balances, not those the request is sent
			// with
			assert.NoError(t, ex.wsHandlePortfolio(t.Context(), notification("user.portfolio.any", `{"currency":"ETH","balance":3,"available_withdrawal_funds":3}`)), "wsHandlePortfolio should not error")
			_, err := w.Write([]byte(`{"jsonrpc":"2.0","result":{"summaries":[{"currency":"ETH","balance":2,"available_withdrawal_funds":2}]}}`))
			assert.NoError(t, err, "Writing the response should not error")
		}))
		other := &accounts.Credentials{Key: "other-key", Secret: "other-secret"}
		subAccounts, err := ex.UpdateAccountBalances(accounts.DeployCredentialsToContext(t.Context(), other), asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		require.Len(t, subAccounts, 1, "UpdateAccountBalances must return one subaccount")
		assert.Equal(t, 2.0, subAccounts[0].Balances[currency.ETH].Total, "UpdateAccountBalances should return its reply")
		balance, err := ex.Accounts.GetBalance("", other, asset.Spot, currency.ETH)
		require.NoError(t, err, "the balance must be saved for the credentials the request was sent with")
		assert.Equal(t, 2.0, balance.Total, "UpdateAccountBalances should save its reply for credentials no notification saved")
	})

	t.Run("credentials replaced meanwhile", func(t *testing.T) {
		t.Parallel()
		var ex *Exchange
		other := &accounts.Credentials{Key: "other-client-id", Secret: "other-client-secret"}
		ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			ex.SetCredentials(other)
			_, err := w.Write([]byte(`{"jsonrpc":"2.0","result":{"summaries":[{"currency":"ETH","balance":2,"available_withdrawal_funds":2}]}}`))
			assert.NoError(t, err, "Writing the response should not error")
		}))
		creds, err := ex.GetCredentials(t.Context())
		require.NoError(t, err, "GetCredentials must not error")
		_, err = ex.UpdateAccountBalances(t.Context(), asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		balance, err := ex.Accounts.GetBalance("", creds, asset.Spot, currency.ETH)
		require.NoError(t, err, "the balance must be saved for the credentials it was requested with")
		assert.Equal(t, 2.0, balance.Total, "UpdateAccountBalances should save its reply for the credentials it was requested with")
		_, err = ex.Accounts.GetBalance("", other, asset.Spot, currency.ETH)
		assert.Error(t, err, "UpdateAccountBalances should save nothing for the credentials replacing them")
	})

	t.Run("reply requested before another update", func(t *testing.T) {
		t.Parallel()
		var ex *Exchange
		var requests atomic.Int32
		ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			balance := 5
			if requests.Add(1) == 1 {
				// Another update, requested and saved while this request is answered, reads the newer balance, and one for
				// other credentials then leaves what was saved for these alone
				assert.NoError(t, updateWithinDeadline(t, ex), "UpdateAccountBalances should not error")
				_, err := ex.UpdateAccountBalances(accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "other-key", Secret: "other-secret"}), asset.Futures)
				assert.NoError(t, err, "UpdateAccountBalances should not error for other credentials")
				balance = 2
			}
			_, err := fmt.Fprintf(w, `{"jsonrpc":"2.0","result":{"summaries":[{"currency":"ETH","balance":%[1]d,"available_withdrawal_funds":%[1]d}]}}`, balance)
			assert.NoError(t, err, "Writing the response should not error")
		}))
		require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{{ID: "sub", AssetType: asset.Spot, Balances: accounts.CurrencyBalances{currency.ETH: {Total: 1}}}}, true), "Save must not error")
		subAccounts, err := ex.UpdateAccountBalances(t.Context(), asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		require.Len(t, subAccounts, 1, "UpdateAccountBalances must return the main account alone")
		assert.Empty(t, subAccounts[0].ID, "UpdateAccountBalances should return the main account")
		assert.Equal(t, asset.Futures, subAccounts[0].AssetType, "UpdateAccountBalances should label the balances with the asset requested")
		assert.Equal(t, 5.0, subAccounts[0].Balances[currency.ETH].Total, "UpdateAccountBalances should return the newer balance saved")
		balance, err := savedBalance(t, ex, asset.Spot, currency.ETH)
		require.NoError(t, err, "the balance must be saved")
		assert.Equal(t, 5.0, balance.Total, "UpdateAccountBalances should not save its older reply over another update's")
	})

	t.Run("reply requested before an update whose save failed", func(t *testing.T) {
		t.Parallel()
		var ex *Exchange
		var requests atomic.Int32
		ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			balances := `{"currency":"ETH","balance":5,"available_withdrawal_funds":5},{"currency":"BTC","balance":6,"available_withdrawal_funds":6}`
			if requests.Add(1) == 1 {
				// Another update, requested while this request is answered, saves BTC but fails to save ETH
				assert.ErrorContains(t, updateWithinDeadline(t, ex), "out of sequence", "UpdateAccountBalances should return the failure to save ETH")
				balances = `{"currency":"ETH","balance":2,"available_withdrawal_funds":2},{"currency":"BTC","balance":1,"available_withdrawal_funds":1}`
			}
			_, err := w.Write([]byte(`{"jsonrpc":"2.0","result":{"summaries":[` + balances + `]}}`))
			assert.NoError(t, err, "Writing the response should not error")
		}))
		// A balance stamped later than the replies refuses them as out of sequence
		later := accounts.Balance{Total: 9, Free: 9, UpdatedAt: time.Now().Add(time.Hour)}
		require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{{AssetType: asset.Spot, Balances: accounts.CurrencyBalances{currency.ETH: later}}}, true), "Save must not error")
		_, err := ex.UpdateAccountBalances(t.Context(), asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		balance, err := savedBalance(t, ex, asset.Spot, currency.BTC)
		require.NoError(t, err, "the BTC balance must be saved")
		assert.Equal(t, 6.0, balance.Total, "UpdateAccountBalances should not save its older reply over an update that saved some of its balances")
	})

	t.Run("replies saved in the order requested", func(t *testing.T) {
		t.Parallel()
		secondArrived, releaseSecond := make(chan struct{}), make(chan struct{})
		var requests atomic.Int32
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			balance, wait := 2, secondArrived
			if requests.Add(1) == 2 {
				close(secondArrived)
				balance, wait = 5, releaseSecond
			}
			// The first reply is sent once the second request has arrived, and the second once the first is saved
			select {
			case <-wait:
			case <-r.Context().Done():
				return
			case <-time.After(5 * time.Second):
				assert.Fail(t, "the test should release the reply")
				return
			}
			_, err := fmt.Fprintf(w, `{"jsonrpc":"2.0","result":{"summaries":[{"currency":"ETH","balance":%[1]d,"available_withdrawal_funds":%[1]d}]}}`, balance)
			assert.NoError(t, err, "Writing the response should not error")
		}))
		first := startBalancesUpdate(t, ex, asset.Futures)
		require.Eventually(t, func() bool { return requests.Load() == 1 }, 5*time.Second, time.Millisecond, "the first request must arrive")
		second := startBalancesUpdate(t, ex, asset.Options)
		firstReply := receivedBalances(t, first)
		close(releaseSecond)
		secondReply := receivedBalances(t, second)
		require.Len(t, firstReply, 1, "the first update must return one subaccount")
		assert.Equal(t, 2.0, firstReply[0].Balances[currency.ETH].Total, "the first update should return its reply")
		require.Len(t, secondReply, 1, "the second update must return one subaccount")
		assert.Equal(t, 5.0, secondReply[0].Balances[currency.ETH].Total, "the second update should return its reply")
		balance, err := savedBalance(t, ex, asset.Spot, currency.ETH)
		require.NoError(t, err, "the balance must be saved")
		assert.Equal(t, 5.0, balance.Total, "UpdateAccountBalances should save a reply over that of an update requested before it")
	})

	t.Run("replies requested before a notification, saved in turn", func(t *testing.T) {
		t.Parallel()
		type pendingReply struct{ body chan string }
		pending := make(chan pendingReply, 2)
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			reply := pendingReply{body: make(chan string, 1)}
			pending <- reply
			select {
			case body := <-reply.body:
				_, err := w.Write([]byte(`{"jsonrpc":"2.0","result":{"summaries":[` + body + `]}}`))
				assert.NoError(t, err, "Writing the response should not error")
			case <-r.Context().Done():
			case <-time.After(5 * time.Second):
				assert.Fail(t, "the test should release the reply")
			}
		}))
		requested := func() pendingReply {
			select {
			case reply := <-pending:
				return reply
			case <-time.After(5 * time.Second):
				require.Fail(t, "the update's request must arrive")
				return pendingReply{}
			}
		}
		// Both updates are requested before the notification; the first is answered first and the second, requested
		// after it, then saves its own reply
		first := startBalancesUpdate(t, ex, asset.Futures)
		firstRequest := requested()
		second := startBalancesUpdate(t, ex, asset.Options)
		secondRequest := requested()
		require.NoError(t, ex.wsHandlePortfolio(t.Context(), notification("user.portfolio.any", `{"currency":"ETH","balance":3,"available_withdrawal_funds":3}`)), "wsHandlePortfolio must not error")
		firstRequest.body <- `{"currency":"ETH","balance":1,"available_withdrawal_funds":1},{"currency":"BTC","balance":4,"available_withdrawal_funds":4}`
		firstReply := receivedBalances(t, first)
		secondRequest.body <- `{"currency":"ETH","balance":2,"available_withdrawal_funds":2},{"currency":"BTC","balance":9,"available_withdrawal_funds":9}`
		secondReply := receivedBalances(t, second)
		for name, tc := range map[string]struct {
			subAccounts accounts.SubAccounts
			btc         float64
		}{"first": {firstReply, 4}, "second": {secondReply, 9}} {
			require.Lenf(t, tc.subAccounts, 1, "the %s update must return one subaccount", name)
			assert.Equalf(t, 3.0, tc.subAccounts[0].Balances[currency.ETH].Total, "the %s update should return the notified ETH balance", name)
			assert.Equalf(t, tc.btc, tc.subAccounts[0].Balances[currency.BTC].Total, "the %s update should return its reply's BTC balance", name)
		}
		for c, exp := range map[currency.Code]float64{currency.ETH: 3, currency.BTC: 9} {
			balance, err := savedBalance(t, ex, asset.Spot, c)
			require.NoErrorf(t, err, "the %s balance must be saved", c)
			assert.Equalf(t, exp, balance.Total, "UpdateAccountBalances should save the later update's %s balance, keeping the notified one", c)
		}
	})

	t.Run("reply requested before a notification for one currency", func(t *testing.T) {
		t.Parallel()
		var ex *Exchange
		ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			assert.NoError(t, ex.wsHandlePortfolio(t.Context(), notification("user.portfolio.any", `{"currency":"ETH","balance":3,"available_withdrawal_funds":3}`)), "wsHandlePortfolio should not error")
			_, err := w.Write([]byte(`{"jsonrpc":"2.0","result":{"summaries":[{"currency":"ETH","balance":2,"available_withdrawal_funds":2},{"currency":"BTC","balance":4,"available_withdrawal_funds":4}]}}`))
			assert.NoError(t, err, "Writing the response should not error")
		}))
		subAccounts, err := ex.UpdateAccountBalances(t.Context(), asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		require.Len(t, subAccounts, 1, "UpdateAccountBalances must return one subaccount")
		for c, exp := range map[currency.Code]float64{currency.ETH: 3, currency.BTC: 4} {
			assert.Equalf(t, exp, subAccounts[0].Balances[c].Total, "UpdateAccountBalances should return the %s balance saved", c)
			balance, err := savedBalance(t, ex, asset.Spot, c)
			require.NoErrorf(t, err, "the %s balance must be saved", c)
			assert.Equalf(t, exp, balance.Total, "UpdateAccountBalances should keep the notified balance and save the reply's other balances, %s", c)
		}
	})

	t.Run("reply requested before a notification repeating the saved balance", func(t *testing.T) {
		t.Parallel()
		saved := accounts.Balance{Currency: currency.ETH, Total: 3, Hold: 1, Free: 2}
		var ex *Exchange
		ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			// A notification repeating the saved balance while the request is answered is as new as one changing it
			assert.NoError(t, ex.wsHandlePortfolio(t.Context(), notification("user.portfolio.any", `{"currency":"ETH","balance":3,"available_withdrawal_funds":2}`)), "wsHandlePortfolio should not error")
			_, err := w.Write([]byte(`{"jsonrpc":"2.0","result":{"summaries":[{"currency":"ETH","balance":2,"available_withdrawal_funds":1},{"currency":"BTC","balance":4,"available_withdrawal_funds":4}]}}`))
			assert.NoError(t, err, "Writing the response should not error")
		}))
		// Stamped an hour back, so the notification re-stamps it however coarse the clock
		older := saved
		older.UpdatedAt = time.Now().Add(-time.Hour)
		require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{{AssetType: asset.Spot, Balances: accounts.CurrencyBalances{currency.ETH: older}}}, true), "Save must not error")
		subAccounts, err := ex.UpdateAccountBalances(t.Context(), asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		require.Len(t, subAccounts, 1, "UpdateAccountBalances must return one subaccount")
		eth := subAccounts[0].Balances[currency.ETH]
		eth.UpdatedAt = time.Time{}
		assert.Equal(t, saved, eth, "UpdateAccountBalances should return the balance the notification repeated over its reply's")
		assert.Equal(t, 4.0, subAccounts[0].Balances[currency.BTC].Total, "UpdateAccountBalances should return the reply's other balances")
		balance, err := savedBalance(t, ex, asset.Spot, currency.ETH)
		require.NoError(t, err, "the ETH balance must be saved")
		assert.Equal(t, saved, balance, "UpdateAccountBalances should keep the balance the notification repeated over its reply's")
		balance, err = savedBalance(t, ex, asset.Spot, currency.BTC)
		require.NoError(t, err, "the BTC balance must be saved")
		assert.Equal(t, 4.0, balance.Total, "UpdateAccountBalances should save the reply's other balances")
	})

	t.Run("notified balance missing", func(t *testing.T) {
		t.Parallel()
		var ex *Exchange
		ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			// A notification recorded while the request is answered whose balance the store no longer holds
			creds, err := ex.GetCredentials(t.Context())
			assert.NoError(t, err, "GetCredentials should not error")
			ex.walletMu.Lock()
			ex.recordWalletNotification(creds, currency.XRP)
			ex.walletMu.Unlock()
			_, err = w.Write([]byte(`{"jsonrpc":"2.0","result":{"summaries":[{"currency":"ETH","balance":2,"available_withdrawal_funds":2}]}}`))
			assert.NoError(t, err, "Writing the response should not error")
		}))
		_, err := ex.UpdateAccountBalances(t.Context(), asset.Futures)
		assert.ErrorIs(t, err, accounts.ErrNoBalances, "UpdateAccountBalances should return a notified balance it cannot read")
	})

	t.Run("reply requested before a notification that saved nothing", func(t *testing.T) {
		t.Parallel()
		var ex *Exchange
		ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			assert.ErrorIs(t, ex.wsHandlePortfolio(t.Context(), notification("user.portfolio.any", `{"balance":3}`)), currency.ErrCurrencyCodeEmpty, "wsHandlePortfolio should refuse a notification without a currency")
			_, err := w.Write([]byte(`{"jsonrpc":"2.0","result":{"summaries":[{"currency":"ETH","balance":2,"available_withdrawal_funds":2}]}}`))
			assert.NoError(t, err, "Writing the response should not error")
		}))
		subAccounts, err := ex.UpdateAccountBalances(t.Context(), asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		require.Len(t, subAccounts, 1, "UpdateAccountBalances must return one subaccount")
		assert.Equal(t, 2.0, subAccounts[0].Balances[currency.ETH].Total, "UpdateAccountBalances should return its reply")
		balance, err := savedBalance(t, ex, asset.Spot, currency.ETH)
		require.NoError(t, err, "the balance must be saved")
		assert.Equal(t, 2.0, balance.Total, "UpdateAccountBalances should save its reply when no notification saved a balance")
	})

	_, err := newTestExchange(t).UpdateAccountBalances(t.Context(), asset.Margin)
	assert.ErrorIs(t, err, asset.ErrNotSupported, "UpdateAccountBalances should reject an unsupported asset")

	ex := newAccountTestExchange(t)
	ex.SkipAuthCheck = false
	ex.SetCredentials(&accounts.Credentials{})
	_, err = ex.UpdateAccountBalances(t.Context(), asset.Futures)
	assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "UpdateAccountBalances should fail as an authenticated request without credentials")
	assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "UpdateAccountBalances should need credentials")
}

var errUpdateTimedOut = errors.New("update did not return in time")

// updateWithinDeadline updates an exchange's spot balances from a request handler, returning errUpdateTimedOut unless the
// update returns within five seconds, so an update waiting on the one the handler answers fails the test rather than
// holding it until the package times out
func updateWithinDeadline(t *testing.T, ex *Exchange) error {
	t.Helper()
	select {
	case update := <-startBalancesUpdate(t, ex, asset.Spot):
		return update.err
	case <-time.After(5 * time.Second):
		return errUpdateTimedOut
	}
}

// balancesUpdate is what an update of an exchange's balances returned
type balancesUpdate struct {
	subAccounts accounts.SubAccounts
	err         error
}

// startBalancesUpdate updates an exchange's balances while the test goes on, returning the channel the update returns on
func startBalancesUpdate(t *testing.T, ex *Exchange, a asset.Item) <-chan balancesUpdate {
	t.Helper()
	updated := make(chan balancesUpdate, 1)
	go func() {
		subAccounts, err := ex.UpdateAccountBalances(t.Context(), a)
		updated <- balancesUpdate{subAccounts, err}
	}()
	return updated
}

// receivedBalances returns the balances of an update startBalancesUpdate started, failing the test unless the update
// returns them within five seconds
func receivedBalances(t *testing.T, updated <-chan balancesUpdate) accounts.SubAccounts {
	t.Helper()
	select {
	case update := <-updated:
		require.NoError(t, update.err, "UpdateAccountBalances must not error")
		return update.subAccounts
	case <-time.After(5 * time.Second):
		require.Fail(t, "UpdateAccountBalances must return")
		return nil
	}
}

// assertBalancesSavedUnderSpot checks the account store holds the main account's balances once, under spot
func assertBalancesSavedUnderSpot(t *testing.T, ex *Exchange) {
	t.Helper()
	saved, err := ex.Accounts.SubAccounts(nil, asset.All)
	require.NoError(t, err, "SubAccounts must not error")
	require.Len(t, saved, 1, "the account store must hold the balances once")
	assert.Equal(t, asset.Spot, saved[0].AssetType, "UpdateAccountBalances should save the balances under spot")
	assert.Empty(t, saved[0].ID, "UpdateAccountBalances should save the main account's balances")
}

func TestKeepNotifiedBalances(t *testing.T) {
	t.Parallel()
	notified := accounts.Balance{Currency: currency.ETH, Total: 3, Free: 3, UpdatedAt: time.UnixMilli(1797811200000)}
	ex := newAccountTestExchange(t, &accounts.SubAccount{AssetType: asset.Spot, Balances: accounts.CurrencyBalances{currency.ETH: notified, currency.BTC: {Total: 8}}})
	creds, err := ex.GetCredentials(t.Context())
	require.NoError(t, err, "GetCredentials must not error")
	other := accounts.Credentials{Key: "other-key", Secret: "other-secret"}
	ex.walletNotified = map[accounts.Credentials]map[*currency.Item]uint64{
		*creds: {currency.ETH.Item: 5, currency.BTC.Item: 3},
		other:  {currency.SOL.Item: 9},
	}
	wallet := accounts.NewSubAccount(asset.Spot, "")
	wallet.Balances.Set(currency.BTC, accounts.Balance{Total: 4, Free: 4})
	ex.walletMu.Lock()
	err = ex.keepNotifiedBalances(creds, 4, wallet)
	ex.walletMu.Unlock()
	require.NoError(t, err, "keepNotifiedBalances must not error")
	assert.Equal(t, notified, wallet.Balances[currency.ETH], "keepNotifiedBalances should set the balance notified after the request over the reply")
	assert.Equal(t, 4.0, wallet.Balances[currency.BTC].Total, "keepNotifiedBalances should keep the reply's balance notified before the request")
	assert.NotContains(t, wallet.Balances, currency.SOL, "keepNotifiedBalances should keep to the credentials given")

	ex.walletNotified[*creds][currency.XRP.Item] = 6
	ex.walletMu.Lock()
	err = ex.keepNotifiedBalances(creds, 4, accounts.NewSubAccount(asset.Spot, ""))
	ex.walletMu.Unlock()
	assert.ErrorIs(t, err, accounts.ErrNoBalances, "keepNotifiedBalances should return a notified balance it cannot read")
}

func TestRecordWalletNotification(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	first, second := &accounts.Credentials{Key: "first"}, &accounts.Credentials{Key: "second"}
	ex.walletMu.Lock()
	ex.recordWalletNotification(first, currency.BTC)
	ex.recordWalletNotification(second, currency.BTC)
	ex.recordWalletNotification(first, currency.ETH)
	ex.recordWalletNotification(first, currency.BTC)
	ex.walletMu.Unlock()
	exp := map[accounts.Credentials]map[*currency.Item]uint64{
		*first:  {currency.BTC.Item: 4, currency.ETH.Item: 3},
		*second: {currency.BTC.Item: 2},
	}
	assert.Equal(t, exp, ex.walletNotified, "recordWalletNotification should number each notification and hold the last of each credentials' currency")
	assert.Equal(t, uint64(4), ex.walletSequence, "recordWalletNotification should number the notifications in turn")
}

func TestSavedWallet(t *testing.T) {
	t.Parallel()
	main := accounts.Balance{Currency: currency.BTC, Total: 2, Hold: 0.5, Free: 1.5, UpdatedAt: time.UnixMilli(1797811200000)}
	ex := newAccountTestExchange(
		t,
		&accounts.SubAccount{AssetType: asset.Spot, Balances: accounts.CurrencyBalances{currency.BTC: main}},
		&accounts.SubAccount{ID: "sub", AssetType: asset.Spot, Balances: accounts.CurrencyBalances{currency.BTC: {Total: 1}}},
		&accounts.SubAccount{AssetType: asset.Futures, Balances: accounts.CurrencyBalances{currency.BTC: {Total: 7}}},
	)
	creds, err := ex.GetCredentials(t.Context())
	require.NoError(t, err, "GetCredentials must not error")
	subAccounts, err := ex.savedWallet(creds, asset.Options)
	require.NoError(t, err, "savedWallet must not error")
	require.Len(t, subAccounts, 1, "savedWallet must return the main account alone")
	assert.Empty(t, subAccounts[0].ID, "savedWallet should return the main account")
	assert.Equal(t, asset.Options, subAccounts[0].AssetType, "savedWallet should label the balances with the asset given")
	assert.Equal(t, accounts.CurrencyBalances{currency.BTC: main}, subAccounts[0].Balances, "savedWallet should return the balances saved under spot")

	_, err = ex.savedWallet(&accounts.Credentials{Key: "other-key", Secret: "other-secret"}, asset.Options)
	assert.ErrorIs(t, err, accounts.ErrNoSubAccounts, "savedWallet should read the credentials given")
	subAccountOnly := newAccountTestExchange(t, &accounts.SubAccount{ID: "sub", AssetType: asset.Spot, Balances: accounts.CurrencyBalances{currency.BTC: {Total: 1}}})
	_, err = subAccountOnly.savedWallet(creds, asset.Options)
	assert.ErrorIs(t, err, accounts.ErrNoSubAccounts, "savedWallet should need the main account saved")
}

func TestGetCachedSubAccounts(t *testing.T) {
	t.Parallel()
	wallet := accounts.Balance{Currency: currency.BTC, Total: 2, Hold: 0.5, Free: 1.5, UpdatedAt: time.UnixMilli(1797811200000)}
	ex := newAccountTestExchange(t, &accounts.SubAccount{AssetType: asset.Spot, Balances: accounts.CurrencyBalances{currency.BTC: wallet}})
	require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.OptionCombo, false), "SetAssetEnabled must not error")
	for _, a := range append(ex.GetAssetTypes(false), asset.All) {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			subAccounts, err := ex.GetCachedSubAccounts(t.Context(), a)
			require.NoErrorf(t, err, "GetCachedSubAccounts must not error for %s", a)
			require.Lenf(t, subAccounts, 1, "GetCachedSubAccounts must return the main account for %s", a)
			exp := a
			if a == asset.All {
				exp = asset.Spot
			}
			assert.Equalf(t, &accounts.SubAccount{AssetType: exp, Balances: accounts.CurrencyBalances{currency.BTC: wallet}}, subAccounts[0], "GetCachedSubAccounts should return the main account's balances saved under spot, labelled with %s", exp)
			assertBalancesSavedUnderSpot(t, ex)
		})
	}

	t.Run("unsupported asset", func(t *testing.T) {
		t.Parallel()
		_, err := ex.GetCachedSubAccounts(t.Context(), asset.Margin)
		assert.ErrorIs(t, err, asset.ErrNotSupported, "GetCachedSubAccounts should reject an unsupported asset")
	})

	t.Run("nothing saved", func(t *testing.T) {
		t.Parallel()
		empty := newAccountTestExchange(t)
		for _, a := range []asset.Item{asset.Futures, asset.All} {
			_, err := empty.GetCachedSubAccounts(t.Context(), a)
			assert.ErrorIsf(t, err, accounts.ErrNoSubAccounts, "GetCachedSubAccounts should return no subaccounts for %s", a)
		}
	})

	t.Run("several saved", func(t *testing.T) {
		t.Parallel()
		several := newAccountTestExchange(
			t,
			&accounts.SubAccount{AssetType: asset.Spot, Balances: accounts.CurrencyBalances{currency.BTC: wallet}},
			&accounts.SubAccount{ID: "sub", AssetType: asset.Spot, Balances: accounts.CurrencyBalances{currency.BTC: wallet}},
			&accounts.SubAccount{AssetType: asset.Futures, Balances: accounts.CurrencyBalances{currency.BTC: wallet}},
		)
		saved := func(id string, a asset.Item) *accounts.SubAccount {
			return &accounts.SubAccount{ID: id, AssetType: a, Balances: accounts.CurrencyBalances{currency.BTC: wallet}}
		}
		subAccounts, err := several.GetCachedSubAccounts(t.Context(), asset.Options)
		require.NoError(t, err, "GetCachedSubAccounts must not error")
		assert.ElementsMatch(t, accounts.SubAccounts{saved("", asset.Options), saved("sub", asset.Options)}, subAccounts, "GetCachedSubAccounts should return every subaccount saved under spot, labelled with the asset asked for")
		subAccounts, err = several.GetCachedSubAccounts(t.Context(), asset.All)
		require.NoError(t, err, "GetCachedSubAccounts must not error")
		assert.ElementsMatch(t, accounts.SubAccounts{saved("", asset.Spot), saved("sub", asset.Spot), saved("", asset.Futures)}, subAccounts, "GetCachedSubAccounts should return every subaccount saved, under its own asset, for asset.All")
	})
}

func TestGetCachedCurrencyBalances(t *testing.T) {
	t.Parallel()
	wallet := accounts.Balance{Currency: currency.BTC, Total: 2, Hold: 0.5, Free: 1.5, UpdatedAt: time.UnixMilli(1797811200000)}
	ex := newAccountTestExchange(t, &accounts.SubAccount{AssetType: asset.Spot, Balances: accounts.CurrencyBalances{currency.BTC: wallet}})
	require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.OptionCombo, false), "SetAssetEnabled must not error")
	for _, a := range append(ex.GetAssetTypes(false), asset.All) {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			balances, err := ex.GetCachedCurrencyBalances(t.Context(), a)
			require.NoErrorf(t, err, "GetCachedCurrencyBalances must not error for %s", a)
			assert.Equalf(t, accounts.CurrencyBalances{currency.BTC: wallet}, balances, "GetCachedCurrencyBalances should return the balances saved under spot for %s", a)
		})
	}

	t.Run("unsupported asset", func(t *testing.T) {
		t.Parallel()
		_, err := ex.GetCachedCurrencyBalances(t.Context(), asset.Margin)
		assert.ErrorIs(t, err, asset.ErrNotSupported, "GetCachedCurrencyBalances should reject an unsupported asset")
	})

	t.Run("nothing saved", func(t *testing.T) {
		t.Parallel()
		empty := newAccountTestExchange(t)
		for _, a := range []asset.Item{asset.Futures, asset.All} {
			_, err := empty.GetCachedCurrencyBalances(t.Context(), a)
			assert.ErrorIsf(t, err, accounts.ErrNoBalances, "GetCachedCurrencyBalances should return no balances for %s", a)
		}
	})

	t.Run("several saved", func(t *testing.T) {
		t.Parallel()
		several := newAccountTestExchange(
			t,
			&accounts.SubAccount{AssetType: asset.Spot, Balances: accounts.CurrencyBalances{currency.BTC: wallet}},
			&accounts.SubAccount{AssetType: asset.Futures, Balances: accounts.CurrencyBalances{currency.BTC: {Total: 1}}},
		)
		balances, err := several.GetCachedCurrencyBalances(t.Context(), asset.Options)
		require.NoError(t, err, "GetCachedCurrencyBalances must not error")
		assert.Equal(t, 2.0, balances[currency.BTC].Total, "GetCachedCurrencyBalances should return the balances saved under spot for an asset")
		balances, err = several.GetCachedCurrencyBalances(t.Context(), asset.All)
		require.NoError(t, err, "GetCachedCurrencyBalances must not error")
		assert.Equal(t, 3.0, balances[currency.BTC].Total, "GetCachedCurrencyBalances should total every asset saved for asset.All")
	})
}

func TestValidateAPICredentials(t *testing.T) {
	t.Parallel()
	t.Run("credentials Deribit refuses", func(t *testing.T) {
		t.Parallel()
		refused := newResponseServerExchange(t, `{"jsonrpc":"2.0","error":{"code":13004,"message":"invalid_credentials"}}`)
		err := refused.ValidateAPICredentials(t.Context(), asset.Futures)
		assert.ErrorIs(t, err, request.ErrAuthRequestFailed, "ValidateAPICredentials should report the refusal as a failed authenticated request")
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "ValidateAPICredentials must return Deribit's error")
		assert.Equal(t, int64(13004), apiErr.Code, "ValidateAPICredentials should return the code Deribit refuses the credentials with")
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	assert.NoError(t, newTestExchange(t).ValidateAPICredentials(t.Context(), asset.Futures), "ValidateAPICredentials should not error")
}

// newWalletHistoryServerExchange returns an exchange whose account lists USDC, without any history, ahead of ETH, which
// has a deposit and a withdrawal following the withdrawal of Deribit's Coinbase wallet documentation, once its
// transaction is broadcast
func newWalletHistoryServerExchange(t *testing.T) *Exchange {
	t.Helper()
	return newWrapperServerExchange(t, func(method string, params json.RawMessage) string {
		switch {
		case method == "private/get_currencies":
			return `{"jsonrpc":"2.0","result":[{"currency":"USDC"},{"currency":"ETH"}]}`
		case strings.Contains(string(params), `"USDC"`):
			return `{"jsonrpc":"2.0","result":{"count":0,"data":[]}}`
		case method == "private/get_deposits":
			return `{"jsonrpc":"2.0","result":{"count":2,"data":[{"address":"0x742d35Cc6634C0532925a3b844Bc454e4438f44e","amount":1.25,"currency":"ETH","received_timestamp":1719993000000,"state":"completed","transaction_id":"0x88df016429689c079f3b2f6ad39fa052532c56795b733da78a91ebe6a713944b","source_address":"0x8ba1f109551bD432803012645Ac136ddd64DBA72","updated_timestamp":1719993010000,"note":"note","clearance_state":"success","refund_transaction_id":"refund"},{"address":"0x742d35Cc6634C0532925a3b844Bc454e4438f44e","amount":0.75,"currency":"ETH","received_timestamp":1719992000000,"state":"pending","transaction_id":null,"source_address":"0x8ba1f109551bD432803012645Ac136ddd64DBA72","updated_timestamp":1719992000000}]}}`
		default:
			return `{"jsonrpc":"2.0","result":{"count":2,"data":[{"id":"01912f4e-8b6a-7c1d-9e2f-3a4b5c6d7e8f","currency":"ETH","state":"completed","amount":0.5,"fee":0.00042,"address":"0x742d35Cc6634C0532925a3b844Bc454e4438f44e","network":"networks/ethereum-mainnet","network_display_name":"Ethereum","transaction_id":"0x1b1fb5568515e2b79503501e3d3680b2d0838d5dfc2d15a04eb8cd9fbbe0b572","created_timestamp":1719993033041,"updated_timestamp":1719993093041,"confirmed_timestamp":1719993063041,"priority":0.15,"nonce":"nonce","transfer_idem":"idempotency","destination_tag":"tag","payment_id":"payment","source_ctn_id":"source","destination_ctn_id":"destination","clearance_state":"success","note":"note"},{"id":"01912f4e-8b6a-7c1d-9e2f-3a4b5c6d7e90","currency":"ETH","state":"prepared","amount":0.25,"fee":null,"address":"0x8ba1f109551bD432803012645Ac136ddd64DBA72","network":"networks/base-mainnet","transaction_id":null,"created_timestamp":1719992033041,"updated_timestamp":1719992093041,"confirmed_timestamp":null}]}}`
		}
	})
}

func TestGetAccountFundingHistory(t *testing.T) {
	t.Parallel()
	coinbase := newWalletHistoryServerExchange(t)
	funding, err := coinbase.GetAccountFundingHistory(t.Context())
	require.NoError(t, err, "GetAccountFundingHistory must not error for a broadcast withdrawal")
	expFunding := []exchange.FundingHistory{
		{
			ExchangeName:      coinbase.Name,
			Status:            "completed",
			TransferID:        "0x88df016429689c079f3b2f6ad39fa052532c56795b733da78a91ebe6a713944b",
			Timestamp:         time.UnixMilli(1719993000000),
			Currency:          "ETH",
			Amount:            1.25,
			TransferType:      "deposit",
			CryptoToAddress:   "0x742d35Cc6634C0532925a3b844Bc454e4438f44e",
			CryptoFromAddress: "0x8ba1f109551bD432803012645Ac136ddd64DBA72",
			CryptoTxID:        "0x88df016429689c079f3b2f6ad39fa052532c56795b733da78a91ebe6a713944b",
		},
		{
			ExchangeName:      coinbase.Name,
			Status:            "pending",
			Timestamp:         time.UnixMilli(1719992000000),
			Currency:          "ETH",
			Amount:            0.75,
			TransferType:      "deposit",
			CryptoToAddress:   "0x742d35Cc6634C0532925a3b844Bc454e4438f44e",
			CryptoFromAddress: "0x8ba1f109551bD432803012645Ac136ddd64DBA72",
		},
		{
			ExchangeName:    coinbase.Name,
			Status:          "completed",
			TransferID:      "01912f4e-8b6a-7c1d-9e2f-3a4b5c6d7e8f",
			Timestamp:       time.UnixMilli(1719993033041),
			Currency:        "ETH",
			Amount:          0.5,
			Fee:             0.00042,
			TransferType:    "withdrawal",
			CryptoToAddress: "0x742d35Cc6634C0532925a3b844Bc454e4438f44e",
			CryptoTxID:      "0x1b1fb5568515e2b79503501e3d3680b2d0838d5dfc2d15a04eb8cd9fbbe0b572",
			CryptoChain:     "networks/ethereum-mainnet",
		},
		{
			ExchangeName:    coinbase.Name,
			Status:          "prepared",
			TransferID:      "01912f4e-8b6a-7c1d-9e2f-3a4b5c6d7e90",
			Timestamp:       time.UnixMilli(1719992033041),
			Currency:        "ETH",
			Amount:          0.25,
			TransferType:    "withdrawal",
			CryptoToAddress: "0x8ba1f109551bD432803012645Ac136ddd64DBA72",
			CryptoChain:     "networks/base-mainnet",
		},
	}
	assert.Equal(t, expFunding, funding, "GetAccountFundingHistory should convert each deposit and withdrawal, with its transaction ID and network")

	for _, refused := range []string{"private/get_deposits", "private/get_withdrawals"} {
		t.Run(refused+" refused", func(t *testing.T) {
			t.Parallel()
			ex := newWrapperServerExchange(t, func(method string, _ json.RawMessage) string {
				switch method {
				case refused:
					return `{"jsonrpc":"2.0","error":{"code":13009,"message":"unauthorized"}}`
				case "private/get_currencies":
					return `{"jsonrpc":"2.0","result":[{"currency":"ETH"}]}`
				default:
					return `{"jsonrpc":"2.0","result":{"count":0,"data":[]}}`
				}
			})
			history, err := ex.GetAccountFundingHistory(t.Context())
			assert.ErrorIsf(t, err, request.ErrAuthRequestFailed, "GetAccountFundingHistory should return the refusal of %s", refused)
			assert.Nil(t, history, "GetAccountFundingHistory should return no history with an error")
		})
	}

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	history, err := e.GetAccountFundingHistory(t.Context())
	require.NoError(t, err, "GetAccountFundingHistory must not error")
	if !mockTests || e.HTTPRecording {
		return
	}
	exp := []exchange.FundingHistory{
		{
			ExchangeName:    e.Name,
			Status:          "completed",
			TransferID:      "230669110fdaf0a0dbcdc079b6b8b43d5af29cc73683835b9bc6b3406c065fda",
			Timestamp:       time.UnixMilli(1549295017670),
			Currency:        "BTC",
			Amount:          5,
			TransferType:    "deposit",
			CryptoToAddress: "2N35qDKDY22zmJq9eSyiAerMD4enJ1xx6ax",
			CryptoTxID:      "230669110fdaf0a0dbcdc079b6b8b43d5af29cc73683835b9bc6b3406c065fda",
		},
		{
			ExchangeName:    e.Name,
			Status:          "unconfirmed",
			TransferID:      "1",
			Timestamp:       time.UnixMilli(1550571443070),
			Currency:        "BTC",
			Amount:          0.5,
			Fee:             0.0001,
			TransferType:    "withdrawal",
			CryptoToAddress: "2NBqqD5GRJ8wHy1PYyCXTe9ke5226FhavBz",
		},
		{
			ExchangeName:    e.Name,
			Status:          "prepared",
			TransferID:      "01912f4e-8b6a-7c1d-9e2f-3a4b5c6d7e8f",
			Timestamp:       time.UnixMilli(1719993033041),
			Currency:        "ETH",
			Amount:          0.5,
			TransferType:    "withdrawal",
			CryptoToAddress: "0x742d35Cc6634C0532925a3b844Bc454e4438f44e",
			CryptoChain:     "networks/ethereum-mainnet",
		},
	}
	assert.Equal(t, exp, history, "GetAccountFundingHistory should convert the deposits and withdrawals of each currency available to the account")
}

func TestGetWithdrawalsHistory(t *testing.T) {
	t.Parallel()
	expWithdrawals := []exchange.WithdrawalHistory{{
		Status:          "completed",
		TransferID:      "01912f4e-8b6a-7c1d-9e2f-3a4b5c6d7e8f",
		Timestamp:       time.UnixMilli(1719993093041),
		Currency:        "ETH",
		Amount:          0.5,
		Fee:             0.00042,
		TransferType:    "withdrawal",
		CryptoToAddress: "0x742d35Cc6634C0532925a3b844Bc454e4438f44e",
		CryptoTxID:      "0x1b1fb5568515e2b79503501e3d3680b2d0838d5dfc2d15a04eb8cd9fbbe0b572",
		CryptoChain:     "networks/ethereum-mainnet",
	}, {
		Status:          "prepared",
		TransferID:      "01912f4e-8b6a-7c1d-9e2f-3a4b5c6d7e90",
		Timestamp:       time.UnixMilli(1719992093041),
		Currency:        "ETH",
		Amount:          0.25,
		TransferType:    "withdrawal",
		CryptoToAddress: "0x8ba1f109551bD432803012645Ac136ddd64DBA72",
		CryptoChain:     "networks/base-mainnet",
	}}
	for _, tc := range []struct {
		name     string
		currency currency.Code
	}{
		{name: "ETH", currency: currency.ETH},
		{name: "every currency, past USDC without any withdrawals", currency: currency.EMPTYCODE},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			withdrawals, err := newWalletHistoryServerExchange(t).GetWithdrawalsHistory(t.Context(), tc.currency, asset.Futures)
			require.NoError(t, err, "GetWithdrawalsHistory must not error for a broadcast withdrawal")
			assert.Equal(t, expWithdrawals, withdrawals, "GetWithdrawalsHistory should convert each of a currency's withdrawals, with its transaction ID and network")
		})
	}

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	history, err := e.GetWithdrawalsHistory(t.Context(), currency.BTC, asset.Futures)
	require.NoError(t, err, "GetWithdrawalsHistory must not error")
	exp := []exchange.WithdrawalHistory{{
		Status:          "unconfirmed",
		TransferID:      "1",
		Timestamp:       time.UnixMilli(1550571443070),
		Currency:        "BTC",
		Amount:          0.5,
		Fee:             0.0001,
		TransferType:    "withdrawal",
		CryptoToAddress: "2NBqqD5GRJ8wHy1PYyCXTe9ke5226FhavBz",
	}}
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, exp, history, "GetWithdrawalsHistory should convert the withdrawals")
	}
	all, err := e.GetWithdrawalsHistory(t.Context(), currency.EMPTYCODE, asset.Futures)
	require.NoError(t, err, "GetWithdrawalsHistory must not error for every currency")
	if mockTests && !e.HTTPRecording {
		exp = append(exp, exchange.WithdrawalHistory{
			Status:          "prepared",
			TransferID:      "01912f4e-8b6a-7c1d-9e2f-3a4b5c6d7e8f",
			Timestamp:       time.UnixMilli(1719993033041),
			Currency:        "ETH",
			Amount:          0.5,
			TransferType:    "withdrawal",
			CryptoToAddress: "0x742d35Cc6634C0532925a3b844Bc454e4438f44e",
			CryptoChain:     "networks/ethereum-mainnet",
		})
		assert.Equal(t, exp, all, "GetWithdrawalsHistory should return the withdrawals of each currency available to the account")
	}
}

func TestGetRecentTrades(t *testing.T) {
	t.Parallel()
	spot, err := currency.NewPairFromString(wrapperTradesSpot)
	require.NoError(t, err, "NewPairFromString must not error")
	// The assets run serially on e before the mock check fetches the futures trades again, so a second fetch that relies
	// on the first fails
	for a, pair := range map[asset.Item]currency.Pair{asset.Futures: wrapperTestPair(t, asset.Futures), asset.Spot: spot} {
		t.Run(a.String(), func(t *testing.T) {
			trades, err := e.GetRecentTrades(t.Context(), pair, a)
			require.NoErrorf(t, err, "GetRecentTrades must not error for %s", a)
			require.NotEmptyf(t, trades, "GetRecentTrades must return %s trades", a)
			assert.Equalf(t, a, trades[0].AssetType, "GetRecentTrades should return %s trades", a)
		})
	}
	if mockTests && !e.HTTPRecording {
		pair := wrapperTestPair(t, asset.Futures)
		trades, err := e.GetRecentTrades(t.Context(), pair, asset.Futures)
		require.NoError(t, err, "GetRecentTrades must not error")
		exp := []trade.Data{
			{TID: "452905643", Exchange: e.Name, CurrencyPair: pair, AssetType: asset.Futures, Side: order.Buy, Price: 82043, Amount: 25450, Timestamp: time.UnixMilli(1792117615950)},
			{TID: "452905642", Exchange: e.Name, CurrencyPair: pair, AssetType: asset.Futures, Side: order.Buy, Price: 82042.5, Amount: 10, Timestamp: time.UnixMilli(1792117615950)},
			{TID: "452905641", Exchange: e.Name, CurrencyPair: pair, AssetType: asset.Futures, Side: order.Buy, Price: 82044, Amount: 90, Timestamp: time.UnixMilli(1792117613787)},
			{TID: "452905640", Exchange: e.Name, CurrencyPair: pair, AssetType: asset.Futures, Side: order.Buy, Price: 82043.5, Amount: 18900, Timestamp: time.UnixMilli(1792117613787)},
			{TID: "452905639", Exchange: e.Name, CurrencyPair: pair, AssetType: asset.Futures, Side: order.Buy, Price: 82043.5, Amount: 5270, Timestamp: time.UnixMilli(1792117613787)},
		}
		assert.Equal(t, exp, trades, "GetRecentTrades should convert each trade")
		t.Run("each spot trade", func(t *testing.T) {
			t.Parallel()
			trades, err := e.GetRecentTrades(t.Context(), spot, asset.Spot)
			require.NoError(t, err, "GetRecentTrades must not error for spot")
			exp := []trade.Data{
				{TID: "ETH_BTC-38492184", Exchange: e.Name, CurrencyPair: spot, AssetType: asset.Spot, Side: order.Buy, Price: 0.0297, Amount: 0.0304, Timestamp: time.UnixMilli(1792117175019)},
				{TID: "ETH_BTC-38491998", Exchange: e.Name, CurrencyPair: spot, AssetType: asset.Spot, Side: order.Sell, Price: 0.0296, Amount: 0.0186, Timestamp: time.UnixMilli(1792114185927)},
				{TID: "ETH_BTC-38491809", Exchange: e.Name, CurrencyPair: spot, AssetType: asset.Spot, Side: order.Buy, Price: 0.0298, Amount: 0.3098, Timestamp: time.UnixMilli(1792109916735)},
				{TID: "ETH_BTC-38491773", Exchange: e.Name, CurrencyPair: spot, AssetType: asset.Spot, Side: order.Buy, Price: 0.0297, Amount: 0.0173, Timestamp: time.UnixMilli(1792108832369)},
				{TID: "ETH_BTC-38491772", Exchange: e.Name, CurrencyPair: spot, AssetType: asset.Spot, Side: order.Buy, Price: 0.0297, Amount: 0.0173, Timestamp: time.UnixMilli(1792108832369)},
			}
			assert.Equal(t, exp, trades, "GetRecentTrades should convert each spot trade")
		})
	}
	_, err = e.GetRecentTrades(t.Context(), currency.EMPTYPAIR, asset.Futures)
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetRecentTrades should reject an empty pair")
	t.Run("a linear perpetual", func(t *testing.T) {
		t.Parallel()
		ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
			return `{"jsonrpc":"2.0","result":{"has_more":false,"trades":[]}}`
		})
		_, err := ex.GetRecentTrades(t.Context(), currency.NewPairWithDelimiter("BTC", "USDC-PERPETUAL", currency.DashDelimiter), asset.Futures)
		require.NoError(t, err, "GetRecentTrades must not error for a linear perpetual")
		assert.Equal(t, []string{`public/get_last_trades_by_instrument {"instrument_name":"BTC_USDC-PERPETUAL","count":1000}`}, sent(), "GetRecentTrades should name a linear perpetual as Deribit does")
	})
	t.Run("a trade without a side", func(t *testing.T) {
		t.Parallel()
		undirected := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":{"has_more":false,"trades":[{"trade_id":"1","direction":"up","price":1,"amount":2}]}}`)
		_, err := undirected.GetRecentTrades(t.Context(), wrapperTestPair(t, asset.Futures), asset.Futures)
		assert.ErrorIs(t, err, order.ErrSideIsInvalid, "GetRecentTrades should report a trade it cannot convert")
	})
}

func TestGetHistoricTrades(t *testing.T) { //nolint:tparallel // Its limits can run out beside other tests, so only its cases run in parallel
	pair := wrapperTestPair(t, asset.Futures)
	start, end := wrapperHistoricTradesWindow()
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute) // Ends a pager that never stops
	t.Cleanup(cancel)
	trades, err := e.GetHistoricTrades(ctx, pair, asset.Futures, start, end)
	require.NoError(t, err, "GetHistoricTrades must not error")
	require.NotEmpty(t, trades, "GetHistoricTrades must return trades")
	for i := range trades {
		assert.Falsef(t, trades[i].Timestamp.Before(start) || trades[i].Timestamp.After(end), "GetHistoricTrades should return trade %s within the range", trades[i].TID)
	}
	if mockTests && !e.HTTPRecording {
		exp := []trade.Data{
			{TID: "452901060", Exchange: e.Name, CurrencyPair: pair, AssetType: asset.Futures, Side: order.Buy, Price: 82003, Amount: 10, Timestamp: time.UnixMilli(1792116001473)},
			{TID: "452901061", Exchange: e.Name, CurrencyPair: pair, AssetType: asset.Futures, Side: order.Buy, Price: 82003, Amount: 20, Timestamp: time.UnixMilli(1792116001473)},
			{TID: "452901062", Exchange: e.Name, CurrencyPair: pair, AssetType: asset.Futures, Side: order.Sell, Price: 82002.5, Amount: 40, Timestamp: time.UnixMilli(1792116004209)},
			{TID: "452901063", Exchange: e.Name, CurrencyPair: pair, AssetType: asset.Futures, Side: order.Sell, Price: 82001.5, Amount: 10, Timestamp: time.UnixMilli(1792116004209)},
			{TID: "452901064", Exchange: e.Name, CurrencyPair: pair, AssetType: asset.Futures, Side: order.Sell, Price: 82000, Amount: 500, Timestamp: time.UnixMilli(1792116004209)},
		}
		assert.Equal(t, exp, trades, "GetHistoricTrades should convert each trade")
	}
	for _, tc := range []struct {
		name       string
		pair       currency.Pair
		start, end time.Time
		err        error
	}{
		{name: "no start", pair: pair, end: end, err: common.ErrDateUnset},
		{name: "no end", pair: pair, start: start, err: common.ErrDateUnset},
		{name: "a start after the end", pair: pair, start: end, end: start, err: common.ErrStartAfterEnd},
		{name: "a start at the end", pair: pair, start: start, end: start, err: common.ErrStartEqualsEnd},
		{name: "a start yet to come", pair: pair, start: time.Now().Add(time.Hour), end: time.Now().Add(2 * time.Hour), err: common.ErrStartAfterTimeNow},
		{name: "an empty pair", start: start, end: end, err: currency.ErrCurrencyPairEmpty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
				return `{"jsonrpc":"2.0","result":{"has_more":false,"trades":[]}}`
			})
			_, err := ex.GetHistoricTrades(t.Context(), tc.pair, asset.Futures, tc.start, tc.end)
			assert.ErrorIsf(t, err, tc.err, "GetHistoricTrades should reject %s", tc.name)
			assert.Emptyf(t, sent(), "GetHistoricTrades should send nothing for %s", tc.name)
		})
	}
	t.Run("a trade without a side", func(t *testing.T) {
		t.Parallel()
		undirected := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":{"has_more":false,"trades":[{"trade_id":"1","direction":"up","price":1,"amount":2}]}}`)
		_, err := undirected.GetHistoricTrades(t.Context(), pair, asset.Futures, start, end)
		assert.ErrorIs(t, err, order.ErrSideIsInvalid, "GetHistoricTrades should report a trade it cannot convert")
	})
	t.Run("a linear perpetual", func(t *testing.T) {
		t.Parallel()
		ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
			return `{"jsonrpc":"2.0","result":{"has_more":false,"trades":[]}}`
		})
		_, err := ex.GetHistoricTrades(t.Context(), currency.NewPairWithDelimiter("BTC", "USDC-PERPETUAL", currency.DashDelimiter), asset.Futures, time.UnixMilli(1792116000000), time.UnixMilli(1792116060000))
		require.NoError(t, err, "GetHistoricTrades must not error for a linear perpetual")
		assert.Equal(t, []string{`public/get_last_trades_by_instrument_and_time {"instrument_name":"BTC_USDC-PERPETUAL","count":1000,"sorting":"asc","start_timestamp":1792116000000,"end_timestamp":1792116060000}`}, sent(), "GetHistoricTrades should name a linear perpetual as Deribit does")
	})

	t.Run("paging", func(t *testing.T) {
		t.Parallel()
		const start = 1792116000000
		page := func(hasMore bool, trades ...string) string {
			return `{"jsonrpc":"2.0","result":{"has_more":` + strconv.FormatBool(hasMore) + `,"trades":[` + strings.Join(trades, ",") + `]}}`
		}
		// tradeAt is a sell some milliseconds after the start, its price and amount told by its ID, and converted what it
		// converts to
		tradeAt := func(id, offset int64) string {
			n := strconv.FormatInt(id, 10)
			return `{"trade_id":"` + n + `","instrument_name":"BTC-PERPETUAL","direction":"sell","price":8200` + n + `.5,"amount":1` + n + `.5,"timestamp":` + strconv.FormatInt(start+offset, 10) + `}`
		}
		converted := func(ex *Exchange, id, offset int64) trade.Data {
			return trade.Data{TID: strconv.FormatInt(id, 10), Exchange: ex.Name, CurrencyPair: pair, AssetType: asset.Futures, Side: order.Sell, Price: 82000.5 + float64(id), Amount: 10.5 + float64(id), Timestamp: time.UnixMilli(start + offset)}
		}
		pageRequest := func(offset int64) string {
			return `public/get_last_trades_by_instrument_and_time {"instrument_name":"BTC-PERPETUAL","count":1000,"sorting":"asc","start_timestamp":` + strconv.FormatInt(start+offset, 10) + `,"end_timestamp":1792116060000}`
		}

		t.Run("forward without repeating trades", func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int64
			ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
				switch requests.Add(1) {
				case 1:
					return page(true, tradeAt(1, 1), tradeAt(2, 3), tradeAt(3, 3))
				case 2:
					return page(false, tradeAt(2, 3), tradeAt(3, 3), tradeAt(4, 3), tradeAt(5, 4))
				default:
					return unexpectedRequestReply
				}
			})
			trades, err := ex.GetHistoricTrades(t.Context(), pair, asset.Futures, time.UnixMilli(start), time.UnixMilli(start+60000))
			require.NoError(t, err, "GetHistoricTrades must not error")
			exp := []trade.Data{converted(ex, 1, 1), converted(ex, 2, 3), converted(ex, 3, 3), converted(ex, 4, 3), converted(ex, 5, 4)}
			assert.Equal(t, exp, trades, "GetHistoricTrades should page forward without repeating trades")
			assert.Equal(t, []string{pageRequest(0), pageRequest(3)}, sent(), "GetHistoricTrades should start each page at the last page's final trade")
		})

		t.Run("stops at an empty page, even one saying there are more trades", func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int64
			ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
				switch requests.Add(1) {
				case 1:
					return page(true, tradeAt(1, 1))
				case 2:
					return page(true)
				default:
					return unexpectedRequestReply
				}
			})
			trades, err := ex.GetHistoricTrades(t.Context(), pair, asset.Futures, time.UnixMilli(start), time.UnixMilli(start+60000))
			require.NoError(t, err, "GetHistoricTrades must not error")
			assert.Equal(t, []trade.Data{converted(ex, 1, 1)}, trades, "GetHistoricTrades should return the trades of the pages before")
			assert.Equal(t, []string{pageRequest(0), pageRequest(1)}, sent(), "GetHistoricTrades should request nothing after an empty page")
		})

		t.Run("stops when a page cannot advance", func(t *testing.T) {
			t.Parallel()
			var requests atomic.Int64
			stalled := newWrapperServerExchange(t, func(string, json.RawMessage) string {
				if requests.Add(1) > 1 {
					return unexpectedRequestReply
				}
				return page(true, tradeAt(1, 0), tradeAt(2, 0))
			})
			_, err := stalled.GetHistoricTrades(t.Context(), pair, asset.Futures, time.UnixMilli(start), time.UnixMilli(start+60000))
			require.ErrorIs(t, err, errTradePagingStalled, "GetHistoricTrades must stop when a page cannot advance")
			assert.ErrorContains(t, err, "BTC-PERPETUAL at "+time.UnixMilli(start).String(), "GetHistoricTrades should say which instrument's trades and when")
			assert.Equal(t, int64(1), requests.Load(), "GetHistoricTrades should not ask for the page again")
		})

		t.Run("a last page of one more trade alike in all but its ID", func(t *testing.T) {
			t.Parallel()
			// The trades share their block trade's ID, and the last one's own ID sorts before the others as text
			blockTrade := func(id string) string {
				return strings.Replace(tradeAt(2, 3), `"trade_id":"2"`, `"block_trade_id":"BLOCK-1","trade_id":"`+id+`"`, 1)
			}
			var requests atomic.Int64
			ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
				switch requests.Add(1) {
				case 1:
					return page(true, tradeAt(1, 1), blockTrade("2"))
				case 2:
					return page(false, blockTrade("2"), blockTrade("10"))
				default:
					return unexpectedRequestReply
				}
			})
			trades, err := ex.GetHistoricTrades(t.Context(), pair, asset.Futures, time.UnixMilli(start), time.UnixMilli(start+60000))
			require.NoError(t, err, "GetHistoricTrades must not error for a last page ending when it starts")
			alike := converted(ex, 2, 3)
			alike.TID = "10"
			assert.Equal(t, []trade.Data{converted(ex, 1, 1), converted(ex, 2, 3), alike}, trades, "GetHistoricTrades should return the last page's trade")
			assert.Equal(t, []string{pageRequest(0), pageRequest(3)}, sent(), "GetHistoricTrades should request nothing after the last page")
		})
	})
}

// wrapperCandlesWindow returns the 4 hours of BTC-PERPETUAL candles the candle tests ask for: the mock range, or the
// last 4 whole hours live
func wrapperCandlesWindow() (start, end time.Time) {
	if mockTests {
		return time.UnixMilli(marketDataRangeStart), time.UnixMilli(marketDataRangeEnd)
	}
	end = time.Now().Truncate(time.Hour)
	return end.Add(-4 * time.Hour), end
}

// candleAt returns the nth candle of an interval from marketDataRangeStart, each value unlike the others
func candleAt(n int64, interval kline.Interval) kline.Candle {
	v := float64(10*n) + 0.25
	return kline.Candle{
		Time: time.UnixMilli(marketDataRangeStart).Add(time.Duration(n) * interval.Duration()).UTC(),
		Open: v + 2, High: v + 4, Low: v + 1, Close: v + 3, Volume: v + 5, QuoteVolume: v + 6,
	}
}

// newCandleServerExchange returns an exchange whose chart data requests are answered with an interval's candles from the
// start asked for to the end asked for, both included as Deribit does, out of the eight hours of candles it holds, or of
// those from the listed one on. sent lists the queries received
func newCandleServerExchange(t *testing.T, interval kline.Interval, listed int64) (ex *Exchange, sent func() []string) {
	t.Helper()
	var mu sync.Mutex
	var queries []string
	ex = newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		query := r.URL.Query()
		mu.Lock()
		queries = append(queries, query.Encode())
		mu.Unlock()
		start, err := strconv.ParseInt(query.Get("start_timestamp"), 10, 64)
		assert.NoError(t, err, "the start should be in Unix milliseconds")
		end, err := strconv.ParseInt(query.Get("end_timestamp"), 10, 64)
		assert.NoError(t, err, "the end should be in Unix milliseconds")
		result := map[string][]float64{"ticks": {}, "open": {}, "high": {}, "low": {}, "close": {}, "volume": {}, "cost": {}}
		for n := max(listed, (start-marketDataRangeStart)/interval.Duration().Milliseconds()); ; n++ {
			c := candleAt(n, interval)
			if at := c.Time.UnixMilli(); at > end || at >= marketDataRangeStart+8*time.Hour.Milliseconds() {
				break
			}
			for name, value := range map[string]float64{"ticks": float64(c.Time.UnixMilli()), "open": c.Open, "high": c.High, "low": c.Low, "close": c.Close, "volume": c.Volume, "cost": c.QuoteVolume} {
				result[name] = append(result[name], value)
			}
		}
		assert.NoError(t, json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "result": result}), "Writing the response should not error")
	}))
	return ex, func() []string {
		mu.Lock()
		defer mu.Unlock()
		return slices.Clone(queries)
	}
}

// candleQuery is the chart data query for a resolution between two hours from marketDataRangeStart
func candleQuery(resolution string, fromHour, toHour int64) string {
	at := func(hour int64) string {
		return strconv.FormatInt(marketDataRangeStart+hour*time.Hour.Milliseconds(), 10)
	}
	return "end_timestamp=" + at(toHour) + "&instrument_name=BTC-PERPETUAL&resolution=" + resolution + "&start_timestamp=" + at(fromHour)
}

func TestGetHistoricCandles(t *testing.T) {
	t.Parallel()
	pair := wrapperTestPair(t, asset.Futures)
	start, end := wrapperCandlesWindow()
	candles, err := e.GetHistoricCandles(t.Context(), pair, asset.Futures, kline.OneHour, start, end)
	require.NoError(t, err, "GetHistoricCandles must not error")
	require.Len(t, candles.Candles, 4, "GetHistoricCandles must return a candle per hour")
	if mockTests && !e.HTTPRecording {
		exp := kline.Candle{Time: time.UnixMilli(marketDataRangeStart).UTC(), Open: 81600, High: 81763, Low: 81312, Close: 81588, Volume: 962.20147922, QuoteVolume: 78526730}
		assert.Equal(t, exp, candles.Candles[0], "GetHistoricCandles should convert the candles")
	} else if !mockTests {
		assert.Positive(t, candles.Candles[0].QuoteVolume, "GetHistoricCandles should return a candle's quote volume")
	}
	_, err = e.GetHistoricCandles(t.Context(), pair, asset.Futures, kline.FifteenSecond, start, end)
	assert.ErrorIs(t, err, kline.ErrCannotConstructInterval, "GetHistoricCandles should reject an interval Deribit's candles cannot build")

	rangeStart := time.UnixMilli(marketDataRangeStart)
	lowercase := currency.NewPairWithDelimiter("btc", "perpetual", currency.UnderscoreDelimiter)
	t.Run("a start and an end within an hour", func(t *testing.T) {
		t.Parallel()
		ex, sent := newCandleServerExchange(t, kline.OneHour, 0)
		candles, err := ex.GetHistoricCandles(t.Context(), lowercase, asset.Futures, kline.OneHour, rangeStart.Add(20*time.Minute), rangeStart.Add(160*time.Minute))
		require.NoError(t, err, "GetHistoricCandles must not error")
		assert.Equal(t, []string{candleQuery("60", 0, 3)}, sent(), "GetHistoricCandles should request the whole hours once")
		exp := &kline.Item{Exchange: ex.Name, Pair: lowercase, Asset: asset.Futures, Interval: kline.OneHour, Candles: []kline.Candle{candleAt(0, kline.OneHour), candleAt(1, kline.OneHour), candleAt(2, kline.OneHour)}}
		assert.Equal(t, exp, candles, "GetHistoricCandles should return each hour's candle under the pair asked for")
	})
	t.Run("an interval built from a shorter one", func(t *testing.T) {
		t.Parallel()
		ex, sent := newCandleServerExchange(t, kline.TwoHour, 0)
		candles, err := ex.GetHistoricCandles(t.Context(), pair, asset.Futures, kline.FourHour, rangeStart, rangeStart.Add(8*time.Hour))
		require.NoError(t, err, "GetHistoricCandles must not error")
		assert.Equal(t, []string{candleQuery("120", 0, 8)}, sent(), "GetHistoricCandles should request the longest interval that builds the one asked for")
		assert.Equal(t, kline.FourHour, candles.Interval, "GetHistoricCandles should return the interval asked for")
		require.Len(t, candles.Candles, 2, "GetHistoricCandles must return a candle for each interval asked for")
		assert.Equal(t, candleAt(3, kline.TwoHour).Close, candles.Candles[1].Close, "GetHistoricCandles should close the last on the last candle Deribit holds")
	})
	t.Run("a linear perpetual", func(t *testing.T) {
		t.Parallel()
		linear := currency.NewPairWithDelimiter("BTC", "USDC-PERPETUAL", currency.DashDelimiter)
		ex, sent := newCandleServerExchange(t, kline.OneHour, 0)
		setWrapperTestPairs(t, ex, asset.Futures, linear)
		_, err := ex.GetHistoricCandles(t.Context(), linear, asset.Futures, kline.OneHour, rangeStart, rangeStart.Add(3*time.Hour))
		require.NoError(t, err, "GetHistoricCandles must not error for a linear perpetual")
		assert.Equal(t, []string{strings.Replace(candleQuery("60", 0, 3), "BTC-PERPETUAL", "BTC_USDC-PERPETUAL", 1)}, sent(), "GetHistoricCandles should name a linear perpetual as Deribit does")
	})
}

func TestGetHistoricCandlesExtended(t *testing.T) {
	t.Parallel()
	pair := wrapperTestPair(t, asset.Futures)
	start, end := wrapperCandlesWindow()
	candles, err := e.GetHistoricCandlesExtended(t.Context(), pair, asset.Futures, kline.OneHour, start, end)
	require.NoError(t, err, "GetHistoricCandlesExtended must not error")
	assert.Len(t, candles.Candles, 4, "GetHistoricCandlesExtended should return a candle per hour")
	t.Run("an interval Deribit's candles cannot build", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetHistoricCandlesExtended(t.Context(), pair, asset.Futures, kline.FifteenSecond, start, end)
		assert.ErrorIs(t, err, kline.ErrCannotConstructInterval, "GetHistoricCandlesExtended should reject an interval Deribit's candles cannot build")
	})
	t.Run("candles without prices", func(t *testing.T) {
		t.Parallel()
		mismatched := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":{"status":"ok","ticks":[1792022400000],"open":[],"high":[],"low":[],"close":[],"volume":[],"cost":[]}}`)
		_, err := mismatched.GetHistoricCandlesExtended(t.Context(), pair, asset.Futures, kline.OneHour, start, end)
		assert.ErrorIs(t, err, errCandleFieldsMismatch, "GetHistoricCandlesExtended should report candles it cannot convert")
	})

	rangeStart := time.UnixMilli(marketDataRangeStart)
	lowercase := currency.NewPairWithDelimiter("btc", "perpetual", currency.UnderscoreDelimiter)
	t.Run("a request for each range Deribit serves at once", func(t *testing.T) {
		t.Parallel()
		ex, sent := newCandleServerExchange(t, kline.OneHour, 0)
		ex.Features.Enabled.Kline.GlobalResultLimit = 2
		candles, err := ex.GetHistoricCandlesExtended(t.Context(), lowercase, asset.Futures, kline.OneHour, rangeStart.Add(20*time.Minute), rangeStart.Add(280*time.Minute))
		require.NoError(t, err, "GetHistoricCandlesExtended must not error")
		assert.Equal(t, []string{candleQuery("60", 0, 2), candleQuery("60", 2, 4), candleQuery("60", 4, 5)}, sent(), "GetHistoricCandlesExtended should request each range once")
		exp := &kline.Item{Exchange: ex.Name, Pair: lowercase, Asset: asset.Futures, Interval: kline.OneHour, Candles: []kline.Candle{candleAt(0, kline.OneHour), candleAt(1, kline.OneHour), candleAt(2, kline.OneHour), candleAt(3, kline.OneHour), candleAt(4, kline.OneHour)}}
		assert.Equal(t, exp, candles, "GetHistoricCandlesExtended should return each hour's candle once under the pair asked for")
	})
	t.Run("an instrument listed after the first range", func(t *testing.T) {
		t.Parallel()
		ex, sent := newCandleServerExchange(t, kline.OneHour, 3)
		ex.Features.Enabled.Kline.GlobalResultLimit = 2
		candles, err := ex.GetHistoricCandlesExtended(t.Context(), pair, asset.Futures, kline.OneHour, rangeStart, rangeStart.Add(4*time.Hour))
		require.NoError(t, err, "GetHistoricCandlesExtended must not error")
		assert.Equal(t, []string{candleQuery("60", 0, 2), candleQuery("60", 2, 4)}, sent(), "GetHistoricCandlesExtended should request each range, though Deribit holds no candles in the first")
		exp := &kline.Item{Exchange: ex.Name, Pair: pair, Asset: asset.Futures, Interval: kline.OneHour, Candles: []kline.Candle{{Time: candleAt(0, kline.OneHour).Time}, {Time: candleAt(1, kline.OneHour).Time}, {Time: candleAt(2, kline.OneHour).Time}, candleAt(3, kline.OneHour)}}
		assert.Equal(t, exp, candles, "GetHistoricCandlesExtended should leave the hours before the instrument was listed empty")
	})
	t.Run("an interval built from a shorter one", func(t *testing.T) {
		t.Parallel()
		ex, sent := newCandleServerExchange(t, kline.TwoHour, 0)
		candles, err := ex.GetHistoricCandlesExtended(t.Context(), pair, asset.Futures, kline.FourHour, rangeStart, rangeStart.Add(8*time.Hour))
		require.NoError(t, err, "GetHistoricCandlesExtended must not error")
		assert.Equal(t, []string{candleQuery("120", 0, 8)}, sent(), "GetHistoricCandlesExtended should request the longest interval that builds the one asked for")
		assert.Equal(t, kline.FourHour, candles.Interval, "GetHistoricCandlesExtended should return the interval asked for")
		require.Len(t, candles.Candles, 2, "GetHistoricCandlesExtended must return a candle for each interval asked for")
		assert.Equal(t, candleAt(3, kline.TwoHour).Close, candles.Candles[1].Close, "GetHistoricCandlesExtended should close the last on the last candle Deribit holds")
	})
	t.Run("a linear perpetual", func(t *testing.T) {
		t.Parallel()
		linear := currency.NewPairWithDelimiter("BTC", "USDC-PERPETUAL", currency.DashDelimiter)
		ex, sent := newCandleServerExchange(t, kline.OneHour, 0)
		setWrapperTestPairs(t, ex, asset.Futures, linear)
		_, err := ex.GetHistoricCandlesExtended(t.Context(), linear, asset.Futures, kline.OneHour, rangeStart, rangeStart.Add(3*time.Hour))
		require.NoError(t, err, "GetHistoricCandlesExtended must not error for a linear perpetual")
		assert.Equal(t, []string{strings.Replace(candleQuery("60", 0, 3), "BTC-PERPETUAL", "BTC_USDC-PERPETUAL", 1)}, sent(), "GetHistoricCandlesExtended should name a linear perpetual as Deribit does")
	})
}

func TestChartCandles(t *testing.T) {
	t.Parallel()
	pair := wrapperTestPair(t, asset.Futures)
	t.Run("a linear perpetual", func(t *testing.T) {
		t.Parallel()
		var instrument string
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			instrument = r.URL.Query().Get("instrument_name")
			_, err := w.Write([]byte(`{"jsonrpc":"2.0","result":{"status":"no_data","ticks":[],"open":[],"high":[],"low":[],"close":[],"volume":[],"cost":[]}}`))
			assert.NoError(t, err, "Writing the response should not error")
		}))
		_, err := ex.chartCandles(t.Context(), currency.NewPairWithDelimiter("BTC", "USDC-PERPETUAL", currency.DashDelimiter), asset.Futures, kline.OneHour, time.UnixMilli(marketDataRangeStart), time.UnixMilli(marketDataRangeEnd))
		require.NoError(t, err, "chartCandles must not error for a linear perpetual")
		assert.Equal(t, "BTC_USDC-PERPETUAL", instrument, "chartCandles should name a linear perpetual as Deribit does")
	})
	for _, tc := range []struct {
		name   string
		result string
		exp    []kline.Candle
		err    error
	}{
		{
			name:   "every field",
			result: `{"status":"ok","ticks":[1792022400000,1792026000000],"open":[1,2],"high":[3,4],"low":[0.5,1],"close":[2,3],"volume":[10,20],"cost":[15,50]}`,
			exp: []kline.Candle{
				{Time: time.UnixMilli(1792022400000).UTC(), Open: 1, High: 3, Low: 0.5, Close: 2, Volume: 10, QuoteVolume: 15},
				{Time: time.UnixMilli(1792026000000).UTC(), Open: 2, High: 4, Low: 1, Close: 3, Volume: 20, QuoteVolume: 50},
			},
		},
		{name: "no data", result: `{"status":"no_data","ticks":[],"open":[],"high":[],"low":[],"close":[],"volume":[],"cost":[]}`, exp: []kline.Candle{}},
		{name: "an open short", result: `{"status":"ok","ticks":[1792022400000,1792026000000],"open":[1],"high":[3,4],"low":[0.5,1],"close":[2,3],"volume":[10,20],"cost":[15,50]}`, err: errCandleFieldsMismatch},
		{name: "a high short", result: `{"status":"ok","ticks":[1792022400000,1792026000000],"open":[1,2],"high":[3],"low":[0.5,1],"close":[2,3],"volume":[10,20],"cost":[15,50]}`, err: errCandleFieldsMismatch},
		{name: "a low short", result: `{"status":"ok","ticks":[1792022400000,1792026000000],"open":[1,2],"high":[3,4],"low":[0.5],"close":[2,3],"volume":[10,20],"cost":[15,50]}`, err: errCandleFieldsMismatch},
		{name: "a close short", result: `{"status":"ok","ticks":[1792022400000,1792026000000],"open":[1,2],"high":[3,4],"low":[0.5,1],"close":[2],"volume":[10,20],"cost":[15,50]}`, err: errCandleFieldsMismatch},
		{name: "a volume short", result: `{"status":"ok","ticks":[1792022400000,1792026000000],"open":[1,2],"high":[3,4],"low":[0.5,1],"close":[2,3],"volume":[10],"cost":[15,50]}`, err: errCandleFieldsMismatch},
		{name: "a cost short", result: `{"status":"ok","ticks":[1792022400000,1792026000000],"open":[1,2],"high":[3,4],"low":[0.5,1],"close":[2,3],"volume":[10,20],"cost":[15]}`, err: errCandleFieldsMismatch},
		{name: "no costs", result: `{"status":"ok","ticks":[1792022400000,1792026000000],"open":[1,2],"high":[3,4],"low":[0.5,1],"close":[2,3],"volume":[10,20]}`, err: errCandleFieldsMismatch},
		{name: "a cost over", result: `{"status":"ok","ticks":[1792022400000,1792026000000],"open":[1,2],"high":[3,4],"low":[0.5,1],"close":[2,3],"volume":[10,20],"cost":[15,50,60]}`, err: errCandleFieldsMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":`+tc.result+`}`)
			candles, err := ex.chartCandles(t.Context(), pair, asset.Futures, kline.OneHour, time.UnixMilli(marketDataRangeStart), time.UnixMilli(marketDataRangeEnd))
			require.ErrorIsf(t, err, tc.err, "chartCandles must return the expected error for %s", tc.name)
			assert.Equalf(t, tc.exp, candles, "chartCandles should convert %s", tc.name)
		})
	}
}

func TestGetServerTime(t *testing.T) {
	t.Parallel()
	serverTime, err := e.GetServerTime(t.Context(), asset.Futures)
	require.NoError(t, err, "GetServerTime must not error")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, time.UnixMilli(1792107016663), serverTime, "GetServerTime should return Deribit's time")
	} else {
		assert.WithinDuration(t, time.Now(), serverTime, time.Minute, "GetServerTime should return the current time")
	}

	t.Run("zero time", func(t *testing.T) {
		t.Parallel()
		_, err := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":0}`).GetServerTime(t.Context(), asset.Futures)
		assert.ErrorIs(t, err, common.ErrNoResponse, "GetServerTime should reject a zero time")
	})

	for _, tc := range []struct {
		name        string
		newExchange func(*testing.T) (*Exchange, *websocketVenue)
	}{
		{name: "authenticated websocket", newExchange: newWebsocketTestExchange},
		{name: "unauthenticated websocket", newExchange: newUnauthenticatedWebsocketTestExchange},
		{name: "websocket without credentials", newExchange: func(t *testing.T) (*Exchange, *websocketVenue) {
			t.Helper()
			ex, venue := newUnauthenticatedWebsocketTestExchange(t)
			ex.SetCredentials(nil)
			return ex, venue
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if !mockTests {
				t.Skip("the mock websocket venue's answers are checked in mock mode")
			}
			ex, venue := tc.newExchange(t)
			serverTime, err := ex.GetServerTime(t.Context(), asset.Futures)
			require.NoError(t, err, "GetServerTime must not error")
			assert.Equal(t, time.UnixMilli(mockServerTime), serverTime, "GetServerTime should return the mock websocket's time")

			venue.answerNext("public/get_time", `{"result":0}`)
			_, err = ex.GetServerTime(t.Context(), asset.Futures)
			assert.ErrorIs(t, err, common.ErrNoResponse, "GetServerTime should reject a zero time")

			venue.answerNext("public/get_time", `{"error":{"code":10028,"message":"too_many_requests"}}`)
			_, err = ex.GetServerTime(t.Context(), asset.Futures)
			var apiErr *APIError
			require.ErrorAs(t, err, &apiErr, "GetServerTime must return Deribit's error")
			assert.Equal(t, int64(10028), apiErr.Code, "GetServerTime should return Deribit's error code")

			assert.Len(t, venue.received("public/get_time"), 3, "GetServerTime should request each time over the websocket")
		})
	}

	t.Run("refusal", func(t *testing.T) {
		t.Parallel()
		ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusBadRequest)
			_, err := w.Write([]byte(`{"jsonrpc":"2.0","error":{"code":13025,"message":"method_switched_off_by_admin"}}`))
			assert.NoError(t, err, "Writing the response should not error")
		}))
		_, err := ex.GetServerTime(t.Context(), asset.Futures)
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "GetServerTime must return Deribit's error")
		assert.Equal(t, &APIError{Code: errorCodeMethodSwitchedOff, Message: "method_switched_off_by_admin"}, apiErr, "GetServerTime should return Deribit's error code and message")
	})

	t.Run("request failure", func(t *testing.T) {
		t.Parallel()
		_, err := newUnavailableServerExchange(t).GetServerTime(t.Context(), asset.Futures)
		assert.ErrorIs(t, err, request.ErrBadStatus, "GetServerTime should return the request failure")
		assert.NotErrorIs(t, err, common.ErrNoResponse, "GetServerTime should not report a failed request as no response")
	})
}

// newLiveWrapperOrder returns a post only BTC-PERPETUAL limit buy no market move fills while the test runs, which is
// cancelled when the test ends
func newLiveWrapperOrder(t *testing.T) *order.Submit {
	t.Helper()
	arg := newLiveTradingOrderRequest(t, DirectionBuy)
	return &order.Submit{
		Exchange:      e.Name,
		Pair:          wrapperTestPair(t, asset.Futures),
		AssetType:     asset.Futures,
		Side:          order.Buy,
		Type:          order.Limit,
		Amount:        arg.Amount,
		Price:         arg.Price,
		ClientOrderID: arg.Label,
		TimeInForce:   order.PostOnly,
	}
}

func TestSubmitOrder(t *testing.T) {
	t.Parallel()
	_, err := e.SubmitOrder(t.Context(), nil)
	assert.ErrorIs(t, err, order.ErrSubmissionIsNil, "SubmitOrder should reject a nil order")
	liquidation := mockWrapperBuySubmit()
	liquidation.Type = order.Liquidation
	_, err = e.SubmitOrder(t.Context(), liquidation)
	assert.ErrorIs(t, err, order.ErrUnsupportedOrderType, "SubmitOrder should reject an order type Deribit cannot place")

	t.Run("pair naming another asset's instrument", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperServerExchange(t, func(method string, _ json.RawMessage) string {
			assert.Failf(t, "unexpected request", "SubmitOrder should not request %s for a pair of another asset", method)
			return `{"jsonrpc":"2.0","error":{"code":10009,"message":"invalid_arguments"}}`
		})
		for _, tc := range []struct {
			name string
			pair currency.Pair
			a    asset.Item
			// side is the order's side, a buy when unset
			side order.Side
			// orderType is the order's type, a limit order at 0.01 when unset
			orderType  order.Type
			reduceOnly bool
			err        error
			errText    string
		}{
			{name: "options order for a linear perpetual", pair: currency.NewPair(currency.BTC, currency.NewCode("USDC-PERPETUAL")), a: asset.Options, err: errAssetMismatch, errText: "instrument does not belong to the order's asset: BTC_USDC-PERPETUAL is a futures instrument, not options"},
			{name: "options order for an inverse perpetual", pair: currency.NewPairWithDelimiter("BTC", perpString, currency.DashDelimiter), a: asset.Options, err: errAssetMismatch},
			{name: "options market order for an inverse perpetual", pair: currency.NewPairWithDelimiter("BTC", perpString, currency.DashDelimiter), a: asset.Options, orderType: order.Market, err: errAssetMismatch},
			{name: "reduce-only options sell order for an inverse perpetual", pair: currency.NewPairWithDelimiter("BTC", perpString, currency.DashDelimiter), a: asset.Options, side: order.Sell, reduceOnly: true, err: errAssetMismatch},
			{name: "options order for an option combo", pair: currency.NewPairWithDelimiter("BTC", "CS-26MAR27-100000_130000", currency.DashDelimiter), a: asset.Options, err: errAssetMismatch},
			{name: "futures order for an option", pair: currency.NewPair(currency.BTC, currency.NewCode("25DEC26-45000-C")), a: asset.Futures, err: errAssetMismatch},
			{name: "option combo order for a futures spread", pair: currency.NewPairWithDelimiter("ETH", "FS-25DEC26_PERP", currency.DashDelimiter), a: asset.OptionCombo, err: errAssetMismatch},
			{name: "option combo order for an option", pair: currency.NewPairWithDelimiter("BTC", "25DEC26-45000-C", currency.DashDelimiter), a: asset.OptionCombo, err: errAssetMismatch},
			{name: "futures spread order for an inverse perpetual", pair: currency.NewPairWithDelimiter("BTC", perpString, currency.DashDelimiter), a: asset.FutureCombo, err: errAssetMismatch},
			{name: "spot order for a linear perpetual", pair: currency.NewPair(currency.BTC, currency.NewCode("USDC-PERPETUAL")), a: asset.Spot, err: errAssetMismatch},
			{name: "spot sell order for a linear perpetual", pair: currency.NewPair(currency.BTC, currency.NewCode("USDC-PERPETUAL")), a: asset.Spot, side: order.Sell, err: errAssetMismatch},
			{name: "options order for an option missing its put or call", pair: currency.NewPair(currency.BTC, currency.NewCode("25DEC26-45000")), a: asset.Options, err: errUnsupportedInstrumentFormat},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				s := &order.Submit{Exchange: ex.Name, Pair: tc.pair, AssetType: tc.a, Side: cmp.Or(tc.side, order.Buy), Type: cmp.Or(tc.orderType, order.Limit), Amount: 1, ReduceOnly: tc.reduceOnly}
				if s.Type == order.Limit {
					s.Price = 0.01
				}
				_, err := ex.SubmitOrder(t.Context(), s)
				assert.ErrorIsf(t, err, tc.err, "SubmitOrder should refuse the %s", tc.name)
				if tc.errText != "" {
					assert.EqualErrorf(t, err, tc.errText, "SubmitOrder should name the instrument, its asset and the order's for the %s", tc.name)
				}
			})
		}

		t.Run("spot order for a linear perpetual over the websocket", func(t *testing.T) {
			t.Parallel()
			if !mockTests {
				t.Skip("the mock websocket records the requests it receives in mock mode")
			}
			wsEx, venue := newWebsocketTestExchange(t)
			s := &order.Submit{Exchange: wsEx.Name, Pair: currency.NewPair(currency.BTC, currency.NewCode("USDC-PERPETUAL")), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Amount: 1, Price: 0.01}
			_, err := wsEx.SubmitOrder(t.Context(), s)
			assert.ErrorIs(t, err, errAssetMismatch, "SubmitOrder should refuse the spot order for a linear perpetual over the websocket")
			assert.Empty(t, venue.received("private/buy"), "SubmitOrder should not request private/buy over the websocket for a pair of another asset")
		})
	})

	// Deribit's documented sell example, with the order filled by two trades
	twoTrades := newWrapperServerExchange(t, func(string, json.RawMessage) string {
		return `{"jsonrpc":"2.0","result":{"trades":[` +
			`{"trade_seq":1966068,"trade_id":"ETH-2696097","timestamp":1590486335742,"tick_direction":0,"state":"filled","reduce_only":true,"price":202.8,"post_only":false,"order_type":"limit","order_id":"ETH-584864807","mark_price":202.79,"liquidity":"T","instrument_name":"ETH-PERPETUAL","index_price":202.86,"fee_currency":"ETH","fee":4.068e-05,"direction":"sell","amount":11},` +
			`{"trade_seq":1966069,"trade_id":"ETH-2696098","timestamp":1590486335742,"tick_direction":1,"state":"filled","reduce_only":true,"price":202.8,"post_only":false,"order_type":"limit","order_id":"ETH-584864807","mark_price":202.79,"liquidity":"T","instrument_name":"ETH-PERPETUAL","index_price":202.86,"fee_currency":"ETH","fee":3.698e-05,"direction":"sell","amount":10}],` +
			`"order":{"web":false,"time_in_force":"good_til_cancelled","replaced":false,"reduce_only":true,"price":198.75,"post_only":false,"order_type":"limit","order_state":"filled","order_id":"ETH-584864807","max_show":21,"last_update_timestamp":1590486335742,"label":"","is_rebalance":false,"is_liquidation":false,"instrument_name":"ETH-PERPETUAL","filled_amount":21,"direction":"sell","creation_timestamp":1590486335742,"average_price":202.8,"api":true,"amount":21}}}`
	})
	filled, err := twoTrades.SubmitOrder(t.Context(), mockWrapperSellSubmit())
	require.NoError(t, err, "SubmitOrder must not error for an order filled by two trades")
	assert.InDelta(t, 7.766e-05, filled.Fee, 1e-12, "SubmitOrder should total every trade's fee")
	expTrades := []order.TradeHistory{
		{Price: 202.8, Amount: 11, Fee: 4.068e-05, Exchange: twoTrades.Name, TID: "ETH-2696097", Type: order.Limit, Side: order.Sell, Timestamp: time.UnixMilli(1590486335742), FeeAsset: "ETH"},
		{Price: 202.8, Amount: 10, Fee: 3.698e-05, Exchange: twoTrades.Name, TID: "ETH-2696098", Type: order.Limit, Side: order.Sell, Timestamp: time.UnixMilli(1590486335742), FeeAsset: "ETH"},
	}
	assert.Equal(t, expTrades, filled.Trades, "SubmitOrder should return every trade the order made")

	t.Run("response to the placed order", func(t *testing.T) {
		t.Parallel()
		ethPerpetual := currency.NewPairWithDelimiter("ETH", perpString, currency.DashDelimiter)
		ethUSDCFuture := currency.NewPair(currency.ETH, currency.NewCode("USDC-25DEC26"))
		ethUSDCPerpetual := currency.NewPair(currency.ETH, currency.NewCode("USDC-PERPETUAL"))
		btcCall := currency.NewPair(currency.BTC, currency.NewCode("25DEC26-45000-C"))
		ethSpot := currency.NewPair(currency.ETH, currency.USDT)
		ethSpread := currency.NewPairWithDelimiter("ETH", "FS-25DEC26_PERP", currency.DashDelimiter)
		for _, tc := range []struct {
			name  string
			s     *order.Submit
			sent  string
			reply string
			exp   *order.SubmitResponse
		}{
			{
				name:  "Deribit's documented market buy",
				s:     mockWrapperBuySubmit(),
				sent:  `private/buy {"instrument_name":"ETH-PERPETUAL","amount":40,"type":"market","label":"market0000234","post_only":false}`,
				reply: `{"jsonrpc":"2.0","result":{"trades":[{"trade_seq":1966056,"trade_id":"ETH-2696083","timestamp":1590483938456,"tick_direction":0,"state":"filled","reduce_only":false,"price":203.3,"post_only":false,"order_type":"market","order_id":"ETH-584849853","matching_id":null,"mark_price":203.28,"liquidity":"T","label":"market0000234","instrument_name":"ETH-PERPETUAL","index_price":203.33,"fee_currency":"ETH","fee":0.00014757,"direction":"buy","amount":40}],"order":{"web":false,"time_in_force":"good_til_cancelled","replaced":false,"reduce_only":false,"price":207.3,"post_only":false,"order_type":"market","order_state":"filled","order_id":"ETH-584849853","max_show":40,"last_update_timestamp":1590483938456,"label":"market0000234","is_rebalance":false,"is_liquidation":false,"instrument_name":"ETH-PERPETUAL","filled_amount":40,"direction":"buy","creation_timestamp":1590483938456,"average_price":203.3,"api":true,"amount":40}}}`,
				exp: &order.SubmitResponse{
					Exchange: "Deribit", Type: order.Market, Side: order.Buy, Pair: ethPerpetual, AssetType: asset.Futures, Price: 207.3, Amount: 40, ClientOrderID: "market0000234",
					AverageExecutedPrice: 203.3, LastUpdated: time.UnixMilli(1590483938456), Date: time.UnixMilli(1590483938456), Status: order.New, OrderID: "ETH-584849853",
					Trades: []order.TradeHistory{{Price: 203.3, Amount: 40, Fee: 0.00014757, TID: "ETH-2696083", Type: order.Market, Side: order.Buy, Timestamp: time.UnixMilli(1590483938456), FeeAsset: "ETH"}},
					Fee:    0.00014757, FeeAsset: currency.ETH,
				},
			},
			{
				name:  "Deribit's documented untriggered stop limit sell",
				s:     mockWrapperSellSubmit(),
				sent:  `private/sell {"instrument_name":"ETH-PERPETUAL","amount":123,"type":"stop_limit","price":145.61,"post_only":false,"trigger_price":145,"trigger":"last_price"}`,
				reply: `{"jsonrpc":"2.0","result":{"trades":[],"order":{"triggered":false,"trigger":"last_price","time_in_force":"good_til_cancelled","trigger_price":145,"reduce_only":false,"price":145.61,"post_only":false,"order_type":"stop_limit","order_state":"untriggered","order_id":"ETH-SLTS-28","max_show":123,"last_update_timestamp":1550659803407,"label":"","is_rebalance":false,"is_liquidation":false,"instrument_name":"ETH-PERPETUAL","direction":"sell","creation_timestamp":1550659803407,"api":true,"amount":123}}}`,
				exp: &order.SubmitResponse{
					Exchange: "Deribit", Type: order.StopLimit, Side: order.Sell, Pair: ethPerpetual, AssetType: asset.Futures, Price: 145.61, Amount: 123, TriggerPrice: 145, RemainingAmount: 123,
					LastUpdated: time.UnixMilli(1550659803407), Date: time.UnixMilli(1550659803407), Status: order.Pending, OrderID: "ETH-SLTS-28", Trades: []order.TradeHistory{},
				},
			},
			{
				name:  "an untriggered stop limit sell, whose trigger price Deribit returns differs",
				s:     &order.Submit{Exchange: "Deribit", Pair: ethPerpetual, AssetType: asset.Futures, Side: order.Sell, Type: order.StopLimit, Amount: 20, Price: 1345.5, TriggerPrice: 1350, TriggerPriceType: order.IndexPrice},
				sent:  `private/sell {"instrument_name":"ETH-PERPETUAL","amount":20,"type":"stop_limit","price":1345.5,"post_only":false,"trigger_price":1350,"trigger":"index_price"}`,
				reply: `{"jsonrpc":"2.0","result":{"trades":[],"order":{"instrument_name":"ETH-PERPETUAL","order_id":"ETH-SLIS-29","label":"","direction":"sell","order_type":"stop_limit","reduce_only":false,"time_in_force":"good_til_cancelled","api":true,"post_only":false,"order_state":"untriggered","triggered":false,"trigger":"index_price","trigger_price":1350.25,"creation_timestamp":1797811500000,"last_update_timestamp":1797811500001,"amount":20,"contracts":20,"filled_amount":0,"price":1345.5,"average_price":0}}}`,
				exp: &order.SubmitResponse{
					Exchange: "Deribit", Pair: ethPerpetual, AssetType: asset.Futures, Side: order.Sell, Type: order.StopLimit, Amount: 20, Price: 1345.5, TriggerPrice: 1350.25, RemainingAmount: 20,
					Date: time.UnixMilli(1797811500000), LastUpdated: time.UnixMilli(1797811500001), OrderID: "ETH-SLIS-29", Status: order.Pending, Trades: []order.TradeHistory{},
				},
			},
			{
				name:  "an untriggered spot stop limit buy, whose reply leaves out the trigger price",
				s:     &order.Submit{Exchange: "Deribit", Pair: ethSpot, AssetType: asset.Spot, Side: order.Buy, Type: order.StopLimit, Amount: 1, Price: 1455.5, TriggerPrice: 1450},
				sent:  `private/buy {"instrument_name":"ETH_USDT","amount":1,"type":"stop_limit","price":1455.5,"post_only":false,"trigger_price":1450,"trigger":"last_price"}`,
				reply: `{"jsonrpc":"2.0","result":{"trades":[],"order":{"instrument_name":"ETH_USDT","order_id":"ETH_USDT-SLIB-3","label":"","direction":"buy","order_type":"stop_limit","time_in_force":"good_til_cancelled","api":true,"post_only":false,"order_state":"untriggered","triggered":false,"trigger":"last_price","creation_timestamp":1797811600000,"last_update_timestamp":1797811600001,"amount":1,"filled_amount":0,"price":1455.5,"average_price":0}}}`,
				exp: &order.SubmitResponse{
					Exchange: "Deribit", Pair: ethSpot, AssetType: asset.Spot, Side: order.Buy, Type: order.StopLimit, Amount: 1, Price: 1455.5, TriggerPrice: 1450, RemainingAmount: 1,
					Date: time.UnixMilli(1797811600000), LastUpdated: time.UnixMilli(1797811600001), OrderID: "ETH_USDT-SLIB-3", Status: order.Pending, Trades: []order.TradeHistory{},
				},
			},
			{
				name:  "an untriggered spot stop limit sell, whose reply gives a zero trigger price",
				s:     &order.Submit{Exchange: "Deribit", Pair: ethSpot, AssetType: asset.Spot, Side: order.Sell, Type: order.StopLimit, Amount: 1, Price: 1345.5, TriggerPrice: 1350},
				sent:  `private/sell {"instrument_name":"ETH_USDT","amount":1,"type":"stop_limit","price":1345.5,"post_only":false,"trigger_price":1350,"trigger":"last_price"}`,
				reply: `{"jsonrpc":"2.0","result":{"trades":[],"order":{"instrument_name":"ETH_USDT","order_id":"ETH_USDT-SLIS-4","label":"","direction":"sell","order_type":"stop_limit","time_in_force":"good_til_cancelled","api":true,"post_only":false,"order_state":"untriggered","triggered":false,"trigger":"last_price","trigger_price":0,"creation_timestamp":1797811650000,"last_update_timestamp":1797811650001,"amount":1,"filled_amount":0,"price":1345.5,"average_price":0}}}`,
				exp: &order.SubmitResponse{
					Exchange: "Deribit", Pair: ethSpot, AssetType: asset.Spot, Side: order.Sell, Type: order.StopLimit, Amount: 1, Price: 1345.5, TriggerPrice: 1350, RemainingAmount: 1,
					Date: time.UnixMilli(1797811650000), LastUpdated: time.UnixMilli(1797811650001), OrderID: "ETH_USDT-SLIS-4", Status: order.Pending, Trades: []order.TradeHistory{},
				},
			},
			{
				name:  "an untriggered stop limit buy, whose trigger price Deribit returns lower",
				s:     &order.Submit{Exchange: "Deribit", Pair: ethPerpetual, AssetType: asset.Futures, Side: order.Buy, Type: order.StopLimit, Amount: 20, Price: 1455.5, TriggerPrice: 1450, TriggerPriceType: order.MarkPrice},
				sent:  `private/buy {"instrument_name":"ETH-PERPETUAL","amount":20,"type":"stop_limit","price":1455.5,"post_only":false,"trigger_price":1450,"trigger":"mark_price"}`,
				reply: `{"jsonrpc":"2.0","result":{"trades":[],"order":{"instrument_name":"ETH-PERPETUAL","order_id":"ETH-SLMB-30","label":"","direction":"buy","order_type":"stop_limit","reduce_only":false,"time_in_force":"good_til_cancelled","api":true,"post_only":false,"order_state":"untriggered","triggered":false,"trigger":"mark_price","trigger_price":1449.75,"creation_timestamp":1797811700000,"last_update_timestamp":1797811700001,"amount":20,"contracts":20,"filled_amount":0,"price":1455.5,"average_price":0}}}`,
				exp: &order.SubmitResponse{
					Exchange: "Deribit", Pair: ethPerpetual, AssetType: asset.Futures, Side: order.Buy, Type: order.StopLimit, Amount: 20, Price: 1455.5, TriggerPrice: 1449.75, RemainingAmount: 20,
					Date: time.UnixMilli(1797811700000), LastUpdated: time.UnixMilli(1797811700001), OrderID: "ETH-SLMB-30", Status: order.Pending, Trades: []order.TradeHistory{},
				},
			},
			{
				name:  "an untriggered take profit limit sell, whose reply leaves out the trigger price",
				s:     &order.Submit{Exchange: "Deribit", Pair: ethPerpetual, AssetType: asset.Futures, Side: order.Sell, Type: order.TakeProfitLimit, Amount: 20, Price: 1455.5, TriggerPrice: 1450, TriggerPriceType: order.IndexPrice},
				sent:  `private/sell {"instrument_name":"ETH-PERPETUAL","amount":20,"type":"take_limit","price":1455.5,"post_only":false,"trigger_price":1450,"trigger":"index_price"}`,
				reply: `{"jsonrpc":"2.0","result":{"trades":[],"order":{"instrument_name":"ETH-PERPETUAL","order_id":"ETH-584849863","label":"","direction":"sell","order_type":"take_limit","reduce_only":false,"time_in_force":"good_til_cancelled","api":true,"post_only":false,"order_state":"untriggered","triggered":false,"trigger":"index_price","creation_timestamp":1797811800000,"last_update_timestamp":1797811800001,"amount":20,"contracts":20,"filled_amount":0,"price":1455.5,"average_price":0}}}`,
				exp: &order.SubmitResponse{
					Exchange: "Deribit", Pair: ethPerpetual, AssetType: asset.Futures, Side: order.Sell, Type: order.TakeProfitLimit, Amount: 20, Price: 1455.5, TriggerPrice: 1450, RemainingAmount: 20,
					Date: time.UnixMilli(1797811800000), LastUpdated: time.UnixMilli(1797811800001), OrderID: "ETH-584849863", Status: order.Pending, Trades: []order.TradeHistory{},
				},
			},
			{
				name: "a linear futures market buy left at the price band",
				s:    &order.Submit{Exchange: "Deribit", Pair: ethUSDCFuture, AssetType: asset.Futures, Side: order.Long, Type: order.Market, TimeInForce: order.GoodTillCancel, Amount: 0.5, ClientOrderID: "market0000117"},
				sent: `private/buy {"instrument_name":"ETH_USDC-25DEC26","amount":0.5,"type":"market","label":"market0000117","time_in_force":"good_til_cancelled","post_only":false}`,
				reply: `{"jsonrpc":"2.0","result":{"trades":[` +
					`{"trade_seq":22720,"trade_id":"USDC-186341020","timestamp":1797401538703,"starbase_timestamp":1797401538703418224,"starbase_match_id":258838631349760000,"starbase_order_id":103148386170,"tick_direction":0,"state":"open","reduce_only":false,"price":1408.5,"post_only":false,"order_type":"limit","original_order_type":"market","order_id":"USDC-60527734","matching_id":null,"mark_price":1403.19,"liquidity":"T","label":"market0000117","instrument_name":"ETH_USDC-25DEC26","index_price":1403.86,"fee_currency":"USDC","fee":0.059157,"direction":"buy","contracts":120,"amount":0.12},` +
					`{"trade_seq":22721,"trade_id":"USDC-186341021","timestamp":1797401538704,"starbase_timestamp":1797401538704027915,"starbase_match_id":258838631353954304,"starbase_order_id":103148386170,"tick_direction":0,"state":"open","reduce_only":false,"price":1409,"post_only":false,"order_type":"limit","original_order_type":"market","order_id":"USDC-60527734","matching_id":null,"mark_price":1403.19,"liquidity":"T","label":"market0000117","instrument_name":"ETH_USDC-25DEC26","index_price":1403.86,"fee_currency":"USDC","fee":0.088767,"direction":"buy","contracts":180,"amount":0.18}],` +
					`"order":{"web":false,"time_in_force":"good_til_cancelled","replaced":false,"reduce_only":false,"price":1424.25,"post_only":false,"order_type":"limit","original_order_type":"market","order_state":"open","order_id":"USDC-60527734","starbase_order_id":103148386170,"last_update_timestamp":1797401538706,"starbase_last_update_timestamp":1797401538706112087,"label":"market0000117","is_liquidation":false,"instrument_name":"ETH_USDC-25DEC26","filled_amount":0.3,"direction":"buy","creation_timestamp":1797401538700,"average_price":1408.8,"api":true,"contracts":500,"amount":0.5}}}`,
				exp: &order.SubmitResponse{
					Exchange: "Deribit", Type: order.Market, Side: order.Long, Pair: ethUSDCFuture, AssetType: asset.Futures, TimeInForce: order.GoodTillCancel, Price: 1424.25, Amount: 0.5, RemainingAmount: 0.2,
					ClientOrderID: "market0000117", AverageExecutedPrice: 1408.8, LastUpdated: time.UnixMilli(1797401538706), Date: time.UnixMilli(1797401538700), Status: order.PartiallyFilled, OrderID: "USDC-60527734",
					Trades: []order.TradeHistory{
						{Price: 1408.5, Amount: 0.12, Fee: 0.059157, TID: "USDC-186341020", Type: order.Market, Side: order.Buy, Timestamp: time.UnixMilli(1797401538703), FeeAsset: "USDC"},
						{Price: 1409, Amount: 0.18, Fee: 0.088767, TID: "USDC-186341021", Type: order.Market, Side: order.Buy, Timestamp: time.UnixMilli(1797401538704), FeeAsset: "USDC"},
					},
					Fee: 0.147924, FeeAsset: currency.USDC,
				},
			},
			{
				name: "a linear perpetual market sell partly filled then cancelled",
				s:    &order.Submit{Exchange: "Deribit", Pair: ethUSDCPerpetual, AssetType: asset.Futures, Side: order.Short, Type: order.Market, TimeInForce: order.ImmediateOrCancel, ReduceOnly: true, Amount: 0.5, ClientOrderID: "close-eth"},
				sent: `private/sell {"instrument_name":"ETH_USDC-PERPETUAL","amount":0.5,"type":"market","label":"close-eth","time_in_force":"immediate_or_cancel","post_only":false,"reduce_only":true}`,
				reply: `{"jsonrpc":"2.0","result":{"trades":[` +
					`{"instrument_name":"ETH_USDC-PERPETUAL","order_id":"USDC-60527814","label":"close-eth","direction":"sell","order_type":"limit","original_order_type":"market","reduce_only":true,"trade_seq":52486528,"trade_id":"USDC-186341040","timestamp":1797401540101,"starbase_timestamp":1797401540101342008,"starbase_order_id":103148386200,"starbase_match_id":258838637213396992,"price":1403.4,"amount":0.1,"contracts":1000,"matching_id":null,"state":"cancelled","liquidity":"T","tick_direction":2,"fee":0.049119,"fee_currency":"USDC","index_price":1403.41,"mark_price":1403.53,"profit_loss":0.34},` +
					`{"instrument_name":"ETH_USDC-PERPETUAL","order_id":"USDC-60527814","label":"close-eth","direction":"sell","order_type":"limit","original_order_type":"market","reduce_only":true,"trade_seq":52486529,"trade_id":"USDC-186341041","timestamp":1797401540102,"starbase_timestamp":1797401540102342008,"starbase_order_id":103148386200,"starbase_match_id":258838637217591296,"price":1403.3,"amount":0.1,"contracts":1000,"matching_id":null,"state":"cancelled","liquidity":"T","tick_direction":2,"fee":0.0491155,"fee_currency":"USDC","index_price":1403.41,"mark_price":1403.53,"profit_loss":0.33},` +
					`{"instrument_name":"ETH_USDC-PERPETUAL","order_id":"USDC-60527814","label":"close-eth","direction":"sell","order_type":"limit","original_order_type":"market","reduce_only":true,"trade_seq":52486530,"trade_id":"USDC-186341042","timestamp":1797401540103,"starbase_timestamp":1797401540103342008,"starbase_order_id":103148386200,"starbase_match_id":258838637221785600,"price":1403.2,"amount":0.1,"contracts":1000,"matching_id":null,"state":"cancelled","liquidity":"T","tick_direction":2,"fee":0.049112,"fee_currency":"USDC","index_price":1403.41,"mark_price":1403.53,"profit_loss":0.32}],"order":` +
					`{"instrument_name":"ETH_USDC-PERPETUAL","order_id":"USDC-60527814","label":"close-eth","direction":"sell","order_type":"limit","original_order_type":"market","reduce_only":true,"time_in_force":"immediate_or_cancel","api":true,"post_only":false,"order_state":"cancelled","creation_timestamp":1797401540100,"last_update_timestamp":1797401540106,"starbase_order_id":103148386200,"starbase_last_update_timestamp":1797401540106112087,"amount":0.5,"contracts":5000,"filled_amount":0.3,"price":1382.5,"average_price":1403.3}}}`,
				exp: &order.SubmitResponse{
					Exchange: "Deribit", Pair: ethUSDCPerpetual, AssetType: asset.Futures, Side: order.Short, Type: order.Market, TimeInForce: order.ImmediateOrCancel, ReduceOnly: true, Amount: 0.5, ClientOrderID: "close-eth",
					Price: 1382.5, AverageExecutedPrice: 1403.3, RemainingAmount: 0.2, Status: order.New,
					Date: time.UnixMilli(1797401540100), LastUpdated: time.UnixMilli(1797401540106), OrderID: "USDC-60527814",
					Trades: []order.TradeHistory{
						{Price: 1403.4, Amount: 0.1, Fee: 0.049119, TID: "USDC-186341040", Type: order.Market, Side: order.Sell, Timestamp: time.UnixMilli(1797401540101), FeeAsset: "USDC"},
						{Price: 1403.3, Amount: 0.1, Fee: 0.0491155, TID: "USDC-186341041", Type: order.Market, Side: order.Sell, Timestamp: time.UnixMilli(1797401540102), FeeAsset: "USDC"},
						{Price: 1403.2, Amount: 0.1, Fee: 0.049112, TID: "USDC-186341042", Type: order.Market, Side: order.Sell, Timestamp: time.UnixMilli(1797401540103), FeeAsset: "USDC"},
					},
					Fee: 0.1473465, FeeAsset: currency.USDC,
				},
			},
			{
				name: "a reduce-only option sell repriced to the band",
				s:    &order.Submit{Exchange: "Deribit", Pair: btcCall, AssetType: asset.Options, Side: order.Sell, Type: order.Limit, ReduceOnly: true, Amount: 1, Price: 0.01},
				sent: `private/sell {"instrument_name":"BTC-25DEC26-45000-C","amount":1,"type":"limit","price":0.01,"post_only":false,"reduce_only":true}`,
				reply: `{"jsonrpc":"2.0","result":{"trades":[` +
					`{"instrument_name":"BTC-25DEC26-45000-C","order_id":"12308402","direction":"sell","order_type":"limit","reduce_only":true,"trade_seq":272,"trade_id":"490078500","timestamp":1797403810103,"starbase_timestamp":1797403810103342008,"starbase_order_id":103148386250,"starbase_match_id":258848158291865600,"price":0.038,"amount":0.5,"contracts":0.5,"matching_id":null,"state":"open","liquidity":"T","tick_direction":2,"fee":0.00015,"fee_currency":"BTC","index_price":44318.8,"mark_price":0.0382,"underlying_price":44275.28,"iv":72.23}],"order":` +
					`{"instrument_name":"BTC-25DEC26-45000-C","order_id":"12308402","label":"","direction":"sell","order_type":"limit","reduce_only":true,"time_in_force":"good_til_cancelled","api":true,"post_only":false,"order_state":"open","creation_timestamp":1797403810100,"last_update_timestamp":1797403810106,"starbase_order_id":103148386250,"starbase_last_update_timestamp":1797403810106097544,"amount":1,"contracts":1,"filled_amount":0.5,"price":0.011,"average_price":0.038}}}`,
				exp: &order.SubmitResponse{
					Exchange: "Deribit", Pair: btcCall, AssetType: asset.Options, Side: order.Sell, Type: order.Limit, ReduceOnly: true, Amount: 1,
					Price: 0.011, AverageExecutedPrice: 0.038, RemainingAmount: 0.5, Status: order.PartiallyFilled,
					Date: time.UnixMilli(1797403810100), LastUpdated: time.UnixMilli(1797403810106), OrderID: "12308402",
					Trades: []order.TradeHistory{
						{Price: 0.038, Amount: 0.5, Fee: 0.00015, TID: "490078500", Type: order.Limit, Side: order.Sell, Timestamp: time.UnixMilli(1797403810103), FeeAsset: "BTC"},
					},
					Fee: 0.00015, FeeAsset: currency.BTC,
				},
			},
			{
				name:  "a resting reduce-only option sell",
				s:     &order.Submit{Exchange: "Deribit", Pair: btcCall, AssetType: asset.Options, Side: order.Sell, Type: order.Limit, ReduceOnly: true, Amount: 1, Price: 0.04},
				sent:  `private/sell {"instrument_name":"BTC-25DEC26-45000-C","amount":1,"type":"limit","price":0.04,"post_only":false,"reduce_only":true}`,
				reply: `{"jsonrpc":"2.0","result":{"trades":[],"order":{"instrument_name":"BTC-25DEC26-45000-C","order_id":"12308405","label":"","direction":"sell","order_type":"limit","reduce_only":true,"time_in_force":"good_til_cancelled","api":true,"post_only":false,"order_state":"open","creation_timestamp":1797403810110,"last_update_timestamp":1797403810111,"amount":1,"contracts":1,"filled_amount":0,"price":0.04,"average_price":0}}}`,
				exp: &order.SubmitResponse{
					Exchange: "Deribit", Pair: btcCall, AssetType: asset.Options, Side: order.Sell, Type: order.Limit, ReduceOnly: true, Amount: 1, Price: 0.04, RemainingAmount: 1,
					Date: time.UnixMilli(1797403810110), LastUpdated: time.UnixMilli(1797403810111), OrderID: "12308405", Status: order.Open, Trades: []order.TradeHistory{},
				},
			},
			{
				name:  "a resting post-only buy",
				s:     &order.Submit{Exchange: "Deribit", Pair: ethPerpetual, AssetType: asset.Futures, Side: order.Buy, Type: order.Limit, TimeInForce: order.GoodTillCancel | order.PostOnly, Amount: 10, Price: 1380.5},
				sent:  `private/buy {"instrument_name":"ETH-PERPETUAL","amount":10,"type":"limit","price":1380.5,"time_in_force":"good_til_cancelled","post_only":true,"reject_post_only":true}`,
				reply: `{"jsonrpc":"2.0","result":{"trades":[],"order":{"instrument_name":"ETH-PERPETUAL","order_id":"ETH-584849861","label":"","direction":"buy","order_type":"limit","reduce_only":false,"time_in_force":"good_til_cancelled","api":true,"post_only":true,"reject_post_only":true,"order_state":"open","creation_timestamp":1797811300000,"last_update_timestamp":1797811300001,"amount":10,"contracts":10,"filled_amount":0,"price":1380.5,"average_price":0}}}`,
				exp: &order.SubmitResponse{
					Exchange: "Deribit", Pair: ethPerpetual, AssetType: asset.Futures, Side: order.Buy, Type: order.Limit, TimeInForce: order.GoodTillCancel | order.PostOnly, Amount: 10, Price: 1380.5, RemainingAmount: 10,
					Date: time.UnixMilli(1797811300000), LastUpdated: time.UnixMilli(1797811300001), OrderID: "ETH-584849861", Status: order.Open, Trades: []order.TradeHistory{},
				},
			},
			{
				name:  "an untriggered trailing stop, whose trigger price Deribit sets",
				s:     &order.Submit{Exchange: "Deribit", Pair: ethPerpetual, AssetType: asset.Futures, Side: order.Sell, Type: order.TrailingStop, Amount: 20, TriggerPriceType: order.MarkPrice, TrackingMode: order.Distance, TrackingValue: 50},
				sent:  `private/sell {"instrument_name":"ETH-PERPETUAL","amount":20,"type":"trailing_stop","post_only":false,"trigger_offset":50,"trigger":"mark_price"}`,
				reply: `{"jsonrpc":"2.0","result":{"trades":[],"order":{"instrument_name":"ETH-PERPETUAL","order_id":"ETH-584849862","label":"","direction":"sell","order_type":"trailing_stop","reduce_only":false,"time_in_force":"good_til_cancelled","api":true,"post_only":false,"order_state":"untriggered","triggered":false,"trigger":"mark_price","trigger_offset":50,"trigger_reference_price":1400,"trigger_price":1350,"creation_timestamp":1797811400000,"last_update_timestamp":1797811400001,"amount":20,"contracts":20,"filled_amount":0,"price":"market_price","average_price":0}}}`,
				exp: &order.SubmitResponse{
					Exchange: "Deribit", Pair: ethPerpetual, AssetType: asset.Futures, Side: order.Sell, Type: order.TrailingStop, Amount: 20, TriggerPrice: 1350, RemainingAmount: 20,
					Date: time.UnixMilli(1797811400000), LastUpdated: time.UnixMilli(1797811400001), OrderID: "ETH-584849862", Status: order.Pending, Trades: []order.TradeHistory{},
				},
			},
			{
				name: "a futures spread partly filled at a negative price",
				s:    &order.Submit{Exchange: "Deribit", Pair: ethSpread, AssetType: asset.FutureCombo, Side: order.Sell, Type: order.Market, Amount: 1000},
				sent: `private/sell {"instrument_name":"ETH-FS-25DEC26_PERP","amount":1000,"type":"market","post_only":false}`,
				reply: `{"jsonrpc":"2.0","result":{"trades":[` +
					`{"timestamp":1797402970483,"price":-0.8,"direction":"sell","index_price":1392.8,"instrument_name":"ETH-FS-25DEC26_PERP","trade_seq":7825,"amount":500.0,"mark_price":-1.04,"tick_direction":2,"starbase_match_id":258844636670341120,"trade_id":"ETH-324975157","contracts":500.0,"starbase_timestamp":1797402970483496119,"order_id":"ETH-60211002","matching_id":null,"order_type":"limit","original_order_type":"market","state":"open","liquidity":"T","fee":0.00012572,"fee_currency":"ETH"}],"order":` +
					`{"instrument_name":"ETH-FS-25DEC26_PERP","order_id":"ETH-60211002","label":"","direction":"sell","order_type":"limit","original_order_type":"market","time_in_force":"good_til_cancelled","api":true,"post_only":false,"order_state":"open","creation_timestamp":1797402970482,"last_update_timestamp":1797402970484,"amount":1000,"contracts":1000,"filled_amount":500,"price":-6.45,"average_price":-0.8}}}`,
				exp: &order.SubmitResponse{
					Exchange: "Deribit", Pair: ethSpread, AssetType: asset.FutureCombo, Side: order.Sell, Type: order.Market, Amount: 1000, Price: -6.45,
					AverageExecutedPrice: -0.8, RemainingAmount: 500, Status: order.PartiallyFilled, OrderID: "ETH-60211002",
					Date: time.UnixMilli(1797402970482), LastUpdated: time.UnixMilli(1797402970484), Fee: 0.00012572, FeeAsset: currency.ETH,
					Trades: []order.TradeHistory{{Price: -0.8, Amount: 500, Fee: 0.00012572, TID: "ETH-324975157", Type: order.Market, Side: order.Sell, Timestamp: time.UnixMilli(1797402970483), FeeAsset: "ETH"}},
				},
			},
			{
				name: "a futures spread partly filled at zero",
				s:    &order.Submit{Exchange: "Deribit", Pair: ethSpread, AssetType: asset.FutureCombo, Side: order.Sell, Type: order.Market, Amount: 1000},
				sent: `private/sell {"instrument_name":"ETH-FS-25DEC26_PERP","amount":1000,"type":"market","post_only":false}`,
				reply: `{"jsonrpc":"2.0","result":{"trades":[` +
					`{"timestamp":1797333402565,"price":0.0,"direction":"sell","index_price":1385.54,"instrument_name":"ETH-FS-25DEC26_PERP","trade_seq":7746,"amount":493.0,"mark_price":-0.62,"tick_direction":1,"starbase_match_id":258552847673602048,"trade_id":"ETH-324897070","contracts":493.0,"starbase_timestamp":1797333402565317633,"order_id":"ETH-60211001","matching_id":null,"order_type":"limit","original_order_type":"market","state":"open","liquidity":"T","fee":0.0001246,"fee_currency":"ETH"}],"order":` +
					`{"instrument_name":"ETH-FS-25DEC26_PERP","order_id":"ETH-60211001","label":"","direction":"sell","order_type":"limit","original_order_type":"market","time_in_force":"good_til_cancelled","api":true,"post_only":false,"order_state":"open","creation_timestamp":1797333402564,"last_update_timestamp":1797333402566,"amount":1000,"contracts":1000,"filled_amount":493,"price":-6.45,"average_price":0}}}`,
				exp: &order.SubmitResponse{
					Exchange: "Deribit", Pair: ethSpread, AssetType: asset.FutureCombo, Side: order.Sell, Type: order.Market, Amount: 1000, Price: -6.45,
					AverageExecutedPrice: 0, RemainingAmount: 507, Status: order.PartiallyFilled, OrderID: "ETH-60211001",
					Date: time.UnixMilli(1797333402564), LastUpdated: time.UnixMilli(1797333402566), Fee: 0.0001246, FeeAsset: currency.ETH,
					Trades: []order.TradeHistory{{Price: 0, Amount: 493, Fee: 0.0001246, TID: "ETH-324897070", Type: order.Market, Side: order.Sell, Timestamp: time.UnixMilli(1797333402565), FeeAsset: "ETH"}},
				},
			},
			{
				name: "an order and trades holding every other field Deribit documents",
				s:    &order.Submit{Exchange: "Deribit", Pair: ethPerpetual, AssetType: asset.Futures, Side: order.Sell, Type: order.Limit, TimeInForce: order.GoodTillCancel, Amount: 100, Price: 1400, ClientID: "account", ClientOrderID: "gct"},
				sent: `private/sell {"instrument_name":"ETH-PERPETUAL","amount":100,"type":"limit","label":"gct","price":1400,"time_in_force":"good_til_cancelled","post_only":false}`,
				reply: `{"jsonrpc":"2.0","result":{"trades":[` +
					`{"instrument_name":"ETH-PERPETUAL","order_id":"ETH-584849860","label":"gct","direction":"sell","order_type":"limit","trade_id":"ETH-2696101","timestamp":1797811210000,"price":1401,"amount":30,"liquidity":"T","fee":0.0005,"fee_currency":"ETH",` + mockOtherTradeFields + `},` +
					`{"instrument_name":"ETH-PERPETUAL","order_id":"ETH-584849860","label":"gct","direction":"sell","order_type":"limit","trade_id":"ETH-2696102","timestamp":1797811210001,"price":1401.875,"amount":40,"liquidity":"M","fee":-0.00025,"fee_currency":"ETH",` + mockOtherTradeFields + `}],"order":` +
					`{"instrument_name":"ETH-PERPETUAL","order_id":"ETH-584849860","label":"gct","direction":"sell","order_type":"limit","time_in_force":"good_til_cancelled","post_only":false,"order_state":"open","creation_timestamp":1797811200000,"last_update_timestamp":1797811260000,"amount":100,"filled_amount":70,"price":1400,"average_price":1401.5,` + mockOtherOrderFields + `}}}`,
				exp: &order.SubmitResponse{
					Exchange: "Deribit", Pair: ethPerpetual, AssetType: asset.Futures, Side: order.Sell, Type: order.Limit, TimeInForce: order.GoodTillCancel, Amount: 100, Price: 1400, ClientID: "account", ClientOrderID: "gct",
					AverageExecutedPrice: 1401.5, RemainingAmount: 30, Status: order.PartiallyFilled, OrderID: "ETH-584849860",
					Date: time.UnixMilli(1797811200000), LastUpdated: time.UnixMilli(1797811260000), Fee: 0.00025, FeeAsset: currency.ETH,
					Trades: []order.TradeHistory{
						{Price: 1401, Amount: 30, Fee: 0.0005, TID: "ETH-2696101", Type: order.Limit, Side: order.Sell, Timestamp: time.UnixMilli(1797811210000), FeeAsset: "ETH"},
						{Price: 1401.875, Amount: 40, Fee: -0.00025, TID: "ETH-2696102", Type: order.Limit, Side: order.Sell, Timestamp: time.UnixMilli(1797811210001), IsMaker: true, FeeAsset: "ETH"},
					},
				},
			},
			{
				name: "a spot buy with a fee currency on a zero fee",
				s:    &order.Submit{Exchange: "Deribit", Pair: ethSpot, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Amount: 1, Price: 1405, Leverage: 1, MarginType: margin.NoMargin, ClientID: "account"},
				sent: `private/buy {"instrument_name":"ETH_USDT","amount":1,"type":"limit","price":1405,"post_only":false}`,
				reply: `{"jsonrpc":"2.0","result":{"trades":[` +
					`{"instrument_name":"ETH_USDT","order_id":"ETH_USDT-6201","direction":"buy","order_type":"limit","trade_seq":180,"trade_id":"ETH_USDT-307","timestamp":1797403810203,"price":1403,"amount":1,"matching_id":null,"state":"filled","liquidity":"T","tick_direction":0,"fee":0,"fee_currency":"USDT","index_price":1391.78,"mark_price":1391.78}],"order":` +
					`{"instrument_name":"ETH_USDT","order_id":"ETH_USDT-6201","label":"","direction":"buy","order_type":"limit","time_in_force":"good_til_cancelled","api":true,"post_only":false,"order_state":"filled","creation_timestamp":1797403810200,"last_update_timestamp":1797403810206,"amount":1,"filled_amount":1,"price":1405,"average_price":1403}}}`,
				exp: &order.SubmitResponse{
					Exchange: "Deribit", Pair: ethSpot, AssetType: asset.Spot, Side: order.Buy, Type: order.Limit, Amount: 1, Price: 1405, Leverage: 1, MarginType: margin.NoMargin, ClientID: "account",
					AverageExecutedPrice: 1403, Status: order.New,
					Date: time.UnixMilli(1797403810200), LastUpdated: time.UnixMilli(1797403810206), OrderID: "ETH_USDT-6201",
					Trades: []order.TradeHistory{
						{Price: 1403, Amount: 1, TID: "ETH_USDT-307", Type: order.Limit, Side: order.Buy, Timestamp: time.UnixMilli(1797403810203), FeeAsset: "USDT"},
					},
					Fee: 0, FeeAsset: currency.USDT,
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string { return tc.reply })
				resp, err := ex.SubmitOrder(t.Context(), tc.s)
				require.NoErrorf(t, err, "SubmitOrder must not error for %s", tc.name)
				assert.Equalf(t, []string{tc.sent}, sent(), "SubmitOrder should send one request placing %s", tc.name)
				exp := *tc.exp
				exp.Trades = slices.Clone(tc.exp.Trades)
				for i := range exp.Trades {
					exp.Trades[i].Exchange = ex.Name
				}
				assert.Equalf(t, &exp, resp, "SubmitOrder should return the response to %s", tc.name)
				if tc.s.ReduceOnly {
					t.Run("order larger than the position", func(t *testing.T) {
						t.Parallel()
						larger := *tc.s
						larger.Amount *= 2
						reduced, err := ex.SubmitOrder(t.Context(), &larger)
						require.NoError(t, err, "SubmitOrder must accept a reduce-only order capped at the position")
						assert.Equal(t, &exp, reduced, "SubmitOrder should return the size and unfilled amount of Deribit's reply, not the size asked for")
					})
				}
			})
		}
	})

	t.Run("a setting Deribit does not take", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			submit order.Submit
			err    error
		}{
			{name: "a slippage tolerance", submit: order.Submit{Side: order.Sell, Type: order.Market, SlippageTolerance: 0.01}, err: errSlippageUnsupported},
			{name: "an end time", submit: order.Submit{Side: order.Buy, Type: order.Limit, Price: 9000, TimeInForce: order.GoodTillCancel, EndTime: time.Unix(1798185600, 0)}, err: errEndTimeUnsupported},
			{name: "a limit order's trigger price", submit: order.Submit{Side: order.Buy, Type: order.Limit, Price: 9000, TriggerPrice: 8900}, err: errTriggerUnsupported},
			{name: "a market order's trigger price", submit: order.Submit{Side: order.Sell, Type: order.Market, TriggerPrice: 8900}, err: errTriggerUnsupported},
			{name: "a side that buys and sells", submit: order.Submit{Side: order.Buy | order.Sell, Type: order.Market}, err: order.ErrSideIsInvalid},
			{name: "a side that is long and an ask", submit: order.Submit{Side: order.Long | order.Ask, Type: order.Market}, err: order.ErrSideIsInvalid},
			{name: "a side that is a bid and short", submit: order.Submit{Side: order.Bid | order.Short, Type: order.Market}, err: order.ErrSideIsInvalid},
		} {
			tc.submit.Exchange, tc.submit.Pair, tc.submit.AssetType, tc.submit.Amount = "Deribit", wrapperTestPair(t, asset.Futures), asset.Futures, 10
			t.Run(tc.name+" over REST", func(t *testing.T) {
				t.Parallel()
				ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string { return `{"jsonrpc":"2.0","result":{}}` })
				_, err := ex.SubmitOrder(t.Context(), &tc.submit)
				assert.ErrorIsf(t, err, tc.err, "SubmitOrder should refuse %s", tc.name)
				assert.Emptyf(t, sent(), "SubmitOrder should send nothing for %s", tc.name)
			})
			t.Run(tc.name+" over the websocket", func(t *testing.T) {
				t.Parallel()
				if !mockTests {
					t.Skip("the mock websocket records the requests it receives in mock mode")
				}
				ex, venue := newWebsocketTestExchange(t)
				_, err := ex.SubmitOrder(t.Context(), &tc.submit)
				assert.ErrorIsf(t, err, tc.err, "SubmitOrder should refuse %s over the websocket", tc.name)
				assert.Emptyf(t, append(venue.received("private/buy"), venue.received("private/sell")...), "SubmitOrder should place nothing over the websocket for %s", tc.name)
			})
		}
	})

	t.Run("a trailing stop's trigger price over the websocket", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock websocket answers with the placed order in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		venue.answerNext("private/sell", `{"result":{"order":{"order_id":"SLTB-1","order_state":"untriggered","order_type":"trailing_stop","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"sell","amount":10,"trigger":"mark_price","trigger_offset":50,"trigger_price":29950},"trades":[]}}`)
		before := venue.requestCount()
		resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: wrapperTestPair(t, asset.Futures), AssetType: asset.Futures, Side: order.Sell, Type: order.TrailingStop, Amount: 10, TriggerPrice: 29900, TriggerPriceType: order.MarkPrice, TrackingMode: order.Distance, TrackingValue: 50})
		require.NoError(t, err, "SubmitOrder must not error over the websocket")
		assert.Equal(t, []string{`private/sell {"instrument_name":"BTC-PERPETUAL","amount":10,"type":"trailing_stop","post_only":false,"trigger_price":29900,"trigger_offset":50,"trigger":"mark_price"}`}, venue.sentSince(before), "SubmitOrder should place the order over the websocket")
		assert.Equal(t, 29950.0, resp.TriggerPrice, "SubmitOrder should return the trigger price in Deribit's reply rather than the one given")
	})

	t.Run("an order refused or a reply that cannot be converted", func(t *testing.T) {
		t.Parallel()
		sent := []string{`private/buy {"instrument_name":"BTC-PERPETUAL","amount":10,"type":"limit","label":"gct","price":9000,"post_only":false}`}
		placed := func(orderID, state, tradeType string) string {
			return `{"jsonrpc":"2.0","result":{"order":{"order_id":"` + orderID + `","order_state":"` + state + `","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","label":"gct","direction":"buy","amount":10,"filled_amount":10,"price":9000},` +
				`"trades":[{"trade_id":"1","order_id":"17","instrument_name":"BTC-PERPETUAL","direction":"buy","order_type":"` + tradeType + `","amount":10,"price":9000}]}}`
		}
		for _, tc := range []struct {
			name    string
			a       asset.Item
			reply   string
			sent    []string
			err     error
			errText string
		}{
			{name: "an asset Deribit does not trade", a: asset.Margin, err: asset.ErrNotSupported},
			{name: "an order Deribit refuses", reply: `{"jsonrpc":"2.0","error":{"code":10009,"message":"not_enough_funds"}}`, sent: sent, errText: "authenticated request failed: code 10009: not_enough_funds"},
			{name: "an order in a state Deribit does not document", reply: placed("17", "lost", "limit"), sent: sent, err: errUnsupportedOrderStatus},
			{name: "an order without an ID", reply: placed("", "filled", "limit"), sent: sent, err: order.ErrOrderIDNotSet},
			{name: "a trade of a type Deribit does not document", reply: placed("17", "filled", "iceberg"), sent: sent, err: errUnsupportedOrderType},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string { return tc.reply })
				resp, err := ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Pair: wrapperTestPair(t, asset.Futures), AssetType: cmp.Or(tc.a, asset.Futures), Side: order.Buy, Type: order.Limit, Amount: 10, Price: 9000, ClientOrderID: "gct"})
				if tc.errText != "" {
					assert.EqualError(t, err, tc.errText, "SubmitOrder should return Deribit's refusal alone")
				} else {
					assert.ErrorIsf(t, err, tc.err, "SubmitOrder should return the expected error for %s", tc.name)
				}
				assert.Nil(t, resp, "SubmitOrder should return no response with an error")
				assert.Equalf(t, tc.sent, sent(), "SubmitOrder should send the requests expected for %s", tc.name)
			})
		}
	})

	t.Run("status of the placed order", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name       string
			instrument string
			a          asset.Item
			side       order.Side
			orderType  order.Type
			wireType   string
			state      string
			filled     float64
			exp        order.Status
		}{
			{name: "futures limit buy open", instrument: "BTC-PERPETUAL", a: asset.Futures, side: order.Buy, orderType: order.Limit, wireType: "limit", state: "open", exp: order.Open},
			{name: "futures limit buy filled", instrument: "BTC-PERPETUAL", a: asset.Futures, side: order.Buy, orderType: order.Limit, wireType: "limit", state: "filled", filled: 21, exp: order.New},
			{name: "futures limit buy rejected", instrument: "BTC-PERPETUAL", a: asset.Futures, side: order.Buy, orderType: order.Limit, wireType: "limit", state: "rejected", exp: order.Rejected},
			{name: "futures limit buy archived", instrument: "BTC-PERPETUAL", a: asset.Futures, side: order.Buy, orderType: order.Limit, wireType: "limit", state: "archive", filled: 21, exp: order.New},
			{name: "futures limit sell cancelled", instrument: "BTC-PERPETUAL", a: asset.Futures, side: order.Sell, orderType: order.Limit, wireType: "limit", state: "cancelled", exp: order.New},
			{name: "futures stop limit buy untriggered", instrument: "BTC-PERPETUAL", a: asset.Futures, side: order.Buy, orderType: order.StopLimit, wireType: "stop_limit", state: "untriggered", exp: order.Pending},
			{name: "futures stop limit buy triggered", instrument: "BTC-PERPETUAL", a: asset.Futures, side: order.Buy, orderType: order.StopLimit, wireType: "stop_limit", state: "triggered", exp: order.New},
			{name: "spot market buy filled", instrument: "USDC_USDT", a: asset.Spot, side: order.Buy, orderType: order.Market, wireType: "market", state: "filled", filled: 21, exp: order.New},
			{name: "spot market buy partly filled then cancelled", instrument: "USDC_USDT", a: asset.Spot, side: order.Buy, orderType: order.Market, wireType: "market", state: "cancelled", filled: 10, exp: order.New},
			{name: "spot limit buy partly filled", instrument: "USDC_USDT", a: asset.Spot, side: order.Buy, orderType: order.Limit, wireType: "limit", state: "open", filled: 10, exp: order.PartiallyFilled},
			{name: "spot limit buy cancelled", instrument: "USDC_USDT", a: asset.Spot, side: order.Buy, orderType: order.Limit, wireType: "limit", state: "cancelled", exp: order.New},
			{name: "option limit buy filled", instrument: "BTC-30DEC22-40000-C", a: asset.Options, side: order.Buy, orderType: order.Limit, wireType: "limit", state: "filled", filled: 21, exp: order.New},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				filled := strconv.FormatFloat(tc.filled, 'f', -1, 64)
				var average float64
				if tc.filled > 0 {
					average = 30050
				}
				ex := newWrapperServerExchange(t, func(string, json.RawMessage) string {
					return `{"jsonrpc":"2.0","result":{"order":{"order_id":"1","order_state":"` + tc.state + `","order_type":"` + tc.wireType + `","time_in_force":"good_til_cancelled","instrument_name":"` + tc.instrument + `","direction":"` + tc.side.Lower() + `","amount":21,"filled_amount":` + filled + `,"average_price":` + strconv.FormatFloat(average, 'f', -1, 64) + `,"price":30100},"trades":[]}}`
				})
				pair, err := currency.NewPairFromString(tc.instrument)
				require.NoErrorf(t, err, "NewPairFromString must not error for %s", tc.instrument)
				s := &order.Submit{Exchange: ex.Name, Pair: pair, AssetType: tc.a, Side: tc.side, Type: tc.orderType, Amount: 21, Price: 30100}
				if tc.orderType == order.StopLimit {
					s.TriggerPrice = 30000
				}
				resp, err := ex.SubmitOrder(t.Context(), s)
				require.NoErrorf(t, err, "SubmitOrder must not error for a %s", tc.name)
				assert.Equalf(t, tc.exp, resp.Status, "SubmitOrder should report the placement status of a %s", tc.name)
				assert.Equalf(t, 21-tc.filled, resp.RemainingAmount, "SubmitOrder should report the unfilled amount of a %s", tc.name)
				assert.Equalf(t, average, resp.AverageExecutedPrice, "SubmitOrder should report the average price of a %s", tc.name)
				assert.Equalf(t, currency.EMPTYCODE, resp.FeeAsset, "SubmitOrder should report no fee currency for a %s without trades", tc.name)
			})
		}
	})

	t.Run("status of orders of every kind placed in each state", func(t *testing.T) {
		t.Parallel()
		type placement struct {
			instrument string
			a          asset.Item
			side       order.Side
			orderType  order.Type
			tif        order.TimeInForce
			reduceOnly bool
		}
		assets := []struct {
			instrument string
			a          asset.Item
		}{
			{instrument: "BTC-PERPETUAL", a: asset.Futures},
			{instrument: "USDC_USDT", a: asset.Spot},
			{instrument: "BTC-30DEC22-40000-C", a: asset.Options},
		}
		sides := []order.Side{order.Buy, order.Sell}
		orderTypes := []order.Type{order.Limit, order.Market, order.StopLimit, order.StopMarket, order.TakeProfit, order.TakeProfitLimit, order.TakeProfitMarket, order.TrailingStop}
		limitOrders := []placement{
			{instrument: "BTC-PERPETUAL", a: asset.Futures, side: order.Buy, orderType: order.Limit, tif: order.GoodTillCancel},
			{instrument: "USDC_USDT", a: asset.Spot, side: order.Sell, orderType: order.Limit, tif: order.ImmediateOrCancel},
			{instrument: "BTC-30DEC22-40000-C", a: asset.Options, side: order.Buy, orderType: order.Limit, tif: order.FillOrKill},
			{instrument: "BTC-PERPETUAL", a: asset.Futures, side: order.Sell, orderType: order.Limit, tif: order.GoodTillDay},
			{instrument: "USDC_USDT", a: asset.Spot, side: order.Buy, orderType: order.Limit, tif: order.PostOnly},
			{instrument: "BTC-PERPETUAL", a: asset.Futures, side: order.Sell, orderType: order.Limit, reduceOnly: true},
			{instrument: "BTC-PERPETUAL", a: asset.Futures, side: order.Long, orderType: order.Limit},
			{instrument: "BTC-30DEC22-40000-C", a: asset.Options, side: order.Short, orderType: order.Limit},
			{instrument: "USDC_USDT", a: asset.Spot, side: order.Bid, orderType: order.Limit},
			{instrument: "USDC_USDT", a: asset.Spot, side: order.Ask, orderType: order.Limit},
			{instrument: "ETH-FS-26JUN26_26DEC25", a: asset.FutureCombo, side: order.Buy, orderType: order.Limit},
			{instrument: "BTC-CS-26MAR27-100000_130000", a: asset.OptionCombo, side: order.Sell, orderType: order.Limit},
		}
		placements := make([]placement, 0, len(assets)*len(sides)*len(orderTypes)+len(limitOrders))
		for _, a := range assets {
			for _, side := range sides {
				for _, orderType := range orderTypes {
					// Deribit takes no trigger orders for options
					if a.a != asset.Options || orderType == order.Limit || orderType == order.Market {
						placements = append(placements, placement{instrument: a.instrument, a: a.a, side: side, orderType: orderType})
					}
				}
			}
		}
		placements = append(placements, limitOrders...)
		wireTypes := map[order.Type]string{order.Limit: "limit", order.Market: "market", order.StopLimit: "stop_limit", order.StopMarket: "stop_market", order.TakeProfit: "take_limit", order.TakeProfitLimit: "take_limit", order.TakeProfitMarket: "take_market", order.TrailingStop: "trailing_stop"}
		// The price is that of every order but an option left open at its price band, set below
		wirePrices := map[order.Type]map[string]any{
			order.Limit:            {"price": 30100.0},
			order.StopLimit:        {"price": 30100.0, "trigger_price": 30000.0, "trigger": "last_price"},
			order.StopMarket:       {"trigger_price": 30000.0, "trigger": "last_price"},
			order.TakeProfit:       {"price": 30100.0, "trigger_price": 30000.0, "trigger": "last_price"},
			order.TakeProfitLimit:  {"price": 30100.0, "trigger_price": 30000.0, "trigger": "last_price"},
			order.TakeProfitMarket: {"trigger_price": 30000.0, "trigger": "last_price"},
			order.TrailingStop:     {"trigger_price": 30000.0, "trigger_offset": 10.0, "trigger": "last_price"},
		}
		wireTimesInForce := map[order.TimeInForce]string{order.GoodTillCancel: "good_til_cancelled", order.ImmediateOrCancel: "immediate_or_cancel", order.FillOrKill: "fill_or_kill", order.GoodTillDay: "good_til_day"}
		for _, p := range placements {
			pair, err := currency.NewPairFromString(p.instrument)
			require.NoErrorf(t, err, "NewPairFromString must not error for %s", p.instrument)
			direction := "buy"
			if p.side.IsShort() {
				direction = "sell"
			}
			replyTimeInForce := cmp.Or(wireTimesInForce[p.tif], "good_til_cancelled")
			name := p.a.String() + " " + p.orderType.Lower() + " " + p.side.Lower()
			if p.tif != order.UnknownTIF {
				name += " " + p.tif.Lower()
			}
			if p.reduceOnly {
				name += " reduce only"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				var (
					mu      sync.Mutex
					reply   string
					placed  []websocketVenueRequest
					venueEx = newWrapperServerExchange(t, func(method string, params json.RawMessage) string {
						mu.Lock()
						defer mu.Unlock()
						placed = append(placed, websocketVenueRequest{Method: method, Params: params})
						return reply
					})
				)
				// The states run in turn, as they share the placement's test venue
				for _, st := range []struct {
					name   string
					state  string
					filled string
					exp    order.Status
				}{
					{name: "open", state: "open", filled: "0", exp: order.Open},
					{name: "partly filled", state: "open", filled: "10", exp: order.PartiallyFilled},
					{name: "partly filled by a fraction", state: "open", filled: "0.5", exp: order.PartiallyFilled},
					{name: "untriggered", state: "untriggered", filled: "0", exp: order.Pending},
					{name: "triggered", state: "triggered", filled: "0", exp: order.New},
					{name: "filled", state: "filled", filled: "21", exp: order.New},
					{name: "cancelled", state: "cancelled", filled: "0", exp: order.New},
					{name: "partly filled then cancelled", state: "cancelled", filled: "10", exp: order.New},
					{name: "partly filled by a fraction then cancelled", state: "cancelled", filled: "0.5", exp: order.New},
					{name: "rejected", state: "rejected", filled: "0", exp: order.Rejected},
					{name: "archived", state: "archive", filled: "21", exp: order.New},
				} {
					// No part of an immediate or cancel or a fill or kill order rests, and a fill or kill order is never partly filled
					partly := st.filled != "0" && st.filled != "21"
					if st.state == "open" && (p.tif == order.ImmediateOrCancel || p.tif == order.FillOrKill) || partly && p.tif == order.FillOrKill {
						continue
					}
					t.Run(st.name, func(t *testing.T) {
						filled, err := strconv.ParseFloat(st.filled, 64)
						require.NoErrorf(t, err, "filled amount %s must be a number", st.filled)
						var average float64
						if filled > 0 {
							average = 30050
							if p.side.IsShort() {
								average = 30150
							}
						}
						requestPrice, price, wirePrice := 30100.0, 30100.0, "30100"
						if p.orderType == order.StopMarket && st.state == "untriggered" {
							price, wirePrice = 0, `"market_price"`
						} else if p.a == asset.Options && p.orderType == order.Limit && p.side == order.Buy && p.tif == order.UnknownTIF && st.exp == order.Open {
							requestPrice, price, wirePrice = 0.1, 0.08, "0.08"
						}
						var requestTriggerPrice, triggerPrice float64
						var wireTriggerPrice string
						if p.orderType != order.Limit && p.orderType != order.Market {
							requestTriggerPrice, triggerPrice, wireTriggerPrice = 30000, 30010, `,"trigger_price":30010`
						}
						mu.Lock()
						placed = nil
						reply = `{"jsonrpc":"2.0","result":{"order":{"order_id":"1","order_state":"` + st.state + `","order_type":"` + wireTypes[p.orderType] + `","time_in_force":"` + replyTimeInForce + `","post_only":` + strconv.FormatBool(p.tif.Is(order.PostOnly)) + `,"reduce_only":` + strconv.FormatBool(p.reduceOnly) + `,"instrument_name":"` + p.instrument + `","direction":"` + direction + `","amount":21,"filled_amount":` + st.filled + `,"average_price":` + strconv.FormatFloat(average, 'f', -1, 64) + `,"price":` + wirePrice + wireTriggerPrice + `,"label":"` + st.name + `","api":true,"creation_timestamp":1650000000123,"last_update_timestamp":1650000000456},"trades":[]}}`
						mu.Unlock()
						s := &order.Submit{Exchange: venueEx.Name, Pair: pair, AssetType: p.a, Side: p.side, Type: p.orderType, TimeInForce: p.tif, ReduceOnly: p.reduceOnly, Amount: 21, Price: requestPrice, TriggerPrice: requestTriggerPrice, ClientOrderID: st.name}
						if p.orderType == order.TrailingStop {
							s.TrackingMode, s.TrackingValue = order.Distance, 10
						}
						resp, err := venueEx.SubmitOrder(t.Context(), s)
						require.NoErrorf(t, err, "SubmitOrder must not error for a %s order %s", name, st.name)
						exp := &order.SubmitResponse{
							Exchange: venueEx.Name, Pair: pair, AssetType: p.a, Side: p.side, Type: p.orderType, TimeInForce: p.tif, ReduceOnly: p.reduceOnly,
							Amount: 21, Price: price, TriggerPrice: triggerPrice, ClientOrderID: st.name, OrderID: "1", Status: st.exp, RemainingAmount: 21 - filled, AverageExecutedPrice: average,
							Date: time.UnixMilli(1650000000123), LastUpdated: time.UnixMilli(1650000000456), Trades: []order.TradeHistory{},
						}
						assert.Equalf(t, exp, resp, "SubmitOrder should return the response for a %s order %s", name, st.name)

						mu.Lock()
						sent := placed
						mu.Unlock()
						require.Len(t, sent, 1, "SubmitOrder must send one request")
						assert.Equal(t, "private/"+direction, sent[0].Method, "SubmitOrder should send the order's side")
						var params map[string]any
						require.NoError(t, json.Unmarshal(sent[0].Params, &params), "Unmarshal must not error")
						expParams := map[string]any{"instrument_name": p.instrument, "amount": 21.0, "type": wireTypes[p.orderType], "label": st.name, "post_only": p.tif.Is(order.PostOnly)}
						maps.Copy(expParams, wirePrices[p.orderType])
						if p.orderType == order.Limit {
							expParams["price"] = requestPrice
						}
						if timeInForce, ok := wireTimesInForce[p.tif]; ok {
							expParams["time_in_force"] = timeInForce
						}
						if p.tif.Is(order.PostOnly) {
							expParams["reject_post_only"] = true
						}
						if p.reduceOnly {
							expParams["reduce_only"] = true
						}
						assert.Equal(t, expParams, params, "SubmitOrder should send every parameter of the order and no other")
					})
				}
			})
		}
	})

	if !mockTests || e.HTTPRecording {
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		resp, err := e.SubmitOrder(t.Context(), newLiveWrapperOrder(t))
		require.NoError(t, err, "SubmitOrder must not error")
		assert.Equal(t, order.Open, resp.Status, "SubmitOrder should leave the order open")
		return
	}
	for _, s := range []*order.Submit{mockWrapperBuySubmit(), mockWrapperSellSubmit()} {
		t.Run(s.Type.Lower()+" "+s.Side.Lower(), func(t *testing.T) {
			t.Parallel()
			resp, err := e.SubmitOrder(t.Context(), s)
			require.NoErrorf(t, err, "SubmitOrder must not error for a %s %s", s.Type, s.Side)
			assert.Equal(t, "ETH-584864807", resp.OrderID, "SubmitOrder should return the order's ID")
			assert.Equal(t, order.New, resp.Status, "SubmitOrder should report an order placed filled as new")
			assert.Equal(t, 198.75, resp.Price, "SubmitOrder should return the order's price")
			assert.Equal(t, 202.8, resp.AverageExecutedPrice, "SubmitOrder should return the order's average price")
			assert.Zero(t, resp.RemainingAmount, "SubmitOrder should return the order's remaining amount")
			assert.Equal(t, time.UnixMilli(1590486335742), resp.Date, "SubmitOrder should return the order's creation time")
			assert.Equal(t, 7.766e-05, resp.Fee, "SubmitOrder should total the trades' fees")
			assert.Equal(t, currency.ETH, resp.FeeAsset, "SubmitOrder should return the trades' fee currency")
			exp := []order.TradeHistory{{Price: 202.8, Amount: 21, Fee: 7.766e-05, Exchange: e.Name, TID: "ETH-2696097", Type: order.Limit, Side: order.Sell, Timestamp: time.UnixMilli(1590486335742), FeeAsset: "ETH"}}
			assert.Equal(t, exp, resp.Trades, "SubmitOrder should return the trades the order made")
		})
	}
}

func TestPlacementStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		status order.Status
		exp    order.Status
	}{
		{status: order.Open, exp: order.Open},
		{status: order.PartiallyFilled, exp: order.PartiallyFilled},
		{status: order.Pending, exp: order.Pending},
		{status: order.Filled, exp: order.New},
		{status: order.Cancelled, exp: order.New},
		{status: order.PartiallyFilledCancelled, exp: order.New},
		{status: order.Closed, exp: order.New},
		{status: order.Rejected, exp: order.Rejected},
	} {
		t.Run(tc.status.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, placementStatus(tc.status), "placementStatus should report an order filled or closed at placement as new, and any other status as it is")
		})
	}
}

func TestSubmitOrderRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		submit order.Submit
		exp    *OrderRequest
	}{
		{
			name:   "a post only limit order",
			submit: order.Submit{Type: order.Limit, Amount: 10, Price: 100, ClientOrderID: " GCT Order 1 ", ReduceOnly: true, TimeInForce: order.GoodTillCancel | order.PostOnly},
			exp:    &OrderRequest{Amount: 10, Type: "limit", Label: " GCT Order 1 ", Price: 100, TimeInForce: "good_til_cancelled", PostOnly: true, RejectPostOnly: true, ReduceOnly: true},
		},
		{
			name:   "an immediate or cancel market order",
			submit: order.Submit{Type: order.Market, Amount: 10, Price: 100, TimeInForce: order.ImmediateOrCancel},
			exp:    &OrderRequest{Amount: 10, Type: "market", TimeInForce: "immediate_or_cancel"},
		},
		{
			name:   "a fill or kill limit order",
			submit: order.Submit{Type: order.Limit, Amount: 10, Price: 100, TimeInForce: order.FillOrKill},
			exp:    &OrderRequest{Amount: 10, Type: "limit", Price: 100, TimeInForce: "fill_or_kill"},
		},
		{
			name:   "a stop limit order on the mark price",
			submit: order.Submit{Type: order.StopLimit, Amount: 10, Price: 100, TriggerPrice: 95, TriggerPriceType: order.MarkPrice},
			exp:    &OrderRequest{Amount: 10, Type: "stop_limit", Price: 100, TriggerPrice: 95, Trigger: "mark_price"},
		},
		{
			name:   "a stop market order on the index price",
			submit: order.Submit{Type: order.StopMarket, Amount: 10, TriggerPrice: 95, TriggerPriceType: order.IndexPrice},
			exp:    &OrderRequest{Amount: 10, Type: "stop_market", TriggerPrice: 95, Trigger: "index_price"},
		},
		{
			name:   "a take profit order on the last price",
			submit: order.Submit{Type: order.TakeProfit, Amount: 10, Price: 110, TriggerPrice: 105},
			exp:    &OrderRequest{Amount: 10, Type: "take_limit", Price: 110, TriggerPrice: 105, Trigger: "last_price"},
		},
		{
			name:   "a take profit limit order on the last price",
			submit: order.Submit{Type: order.TakeProfitLimit, Amount: 10, Price: 110, TriggerPrice: 105},
			exp:    &OrderRequest{Amount: 10, Type: "take_limit", Price: 110, TriggerPrice: 105, Trigger: "last_price"},
		},
		{
			name:   "a good till day take profit market order",
			submit: order.Submit{Type: order.TakeProfitMarket, Amount: 10, TriggerPrice: 105, TimeInForce: order.GoodTillDay},
			exp:    &OrderRequest{Amount: 10, Type: "take_market", TriggerPrice: 105, Trigger: "last_price", TimeInForce: "good_til_day"},
		},
		{
			name:   "a trailing stop",
			submit: order.Submit{Type: order.TrailingStop, Amount: 10, TriggerPriceType: order.MarkPrice, TrackingMode: order.Distance, TrackingValue: 50},
			exp:    &OrderRequest{Amount: 10, Type: "trailing_stop", Trigger: "mark_price", TriggerOffset: 50},
		},
		{
			name:   "an option limit order below a coin and a cent",
			submit: order.Submit{AssetType: asset.Options, Type: order.Limit, Amount: 0.1, Price: 0.0045},
			exp:    &OrderRequest{Amount: 0.1, Type: "limit", Price: 0.0045},
		},
		{
			name:   "a stop limit order below a cent",
			submit: order.Submit{AssetType: asset.Futures, Type: order.StopLimit, Amount: 0.1, Price: 0.0045, TriggerPrice: 0.0047},
			exp:    &OrderRequest{Amount: 0.1, Type: "stop_limit", Price: 0.0045, TriggerPrice: 0.0047, Trigger: "last_price"},
		},
		{
			name:   "a trailing stop below a cent away",
			submit: order.Submit{AssetType: asset.Futures, Type: order.TrailingStop, Amount: 0.1, TrackingMode: order.Distance, TrackingValue: 0.0003},
			exp:    &OrderRequest{Amount: 0.1, Type: "trailing_stop", TriggerOffset: 0.0003, Trigger: "last_price"},
		},
		{
			name:   "a spot cash order at a leverage of one",
			submit: order.Submit{AssetType: asset.Spot, Type: order.Limit, Amount: 10, Price: 100, Leverage: 1, MarginType: margin.NoMargin},
			exp:    &OrderRequest{Amount: 10, Type: "limit", Price: 100},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			req, err := submitOrderRequest(&tc.submit)
			require.NoErrorf(t, err, "submitOrderRequest must not error for %s", tc.name)
			assert.Equalf(t, tc.exp, req, "submitOrderRequest should request %s", tc.name)
		})
	}
	// An order holding every price, distance and ID is placed with those its type takes, but for a trigger price, which a
	// limit or market order refuses. A trailing stop is sent the trigger price too, which Deribit documents as required only
	// for stop and take orders
	every := order.Submit{
		AssetType: asset.Futures, Side: order.Sell, Amount: 10, Price: 100, TriggerPrice: 95, TriggerPriceType: order.MarkPrice, TrackingMode: order.Distance, TrackingValue: 50,
		ClientID: "account", ClientOrderID: "label", TimeInForce: order.GoodTillCancel, ReduceOnly: true, Leverage: 1,
	}
	for orderType, exp := range map[order.Type]*OrderRequest{
		order.Limit:            {Type: "limit", Price: 100},
		order.Market:           {Type: "market"},
		order.StopLimit:        {Type: "stop_limit", Price: 100, Trigger: "mark_price", TriggerPrice: 95},
		order.StopMarket:       {Type: "stop_market", Trigger: "mark_price", TriggerPrice: 95},
		order.TakeProfit:       {Type: "take_limit", Price: 100, Trigger: "mark_price", TriggerPrice: 95},
		order.TakeProfitLimit:  {Type: "take_limit", Price: 100, Trigger: "mark_price", TriggerPrice: 95},
		order.TakeProfitMarket: {Type: "take_market", Trigger: "mark_price", TriggerPrice: 95},
		order.TrailingStop:     {Type: "trailing_stop", Trigger: "mark_price", TriggerPrice: 95, TriggerOffset: 50},
	} {
		t.Run("every setting given to a "+orderType.Lower()+" order", func(t *testing.T) {
			t.Parallel()
			submit := every
			submit.Type = orderType
			if orderType == order.Limit || orderType == order.Market {
				submit.TriggerPrice = 0
			}
			exp.Amount, exp.Label, exp.TimeInForce, exp.ReduceOnly = 10, "label", "good_til_cancelled", true
			req, err := submitOrderRequest(&submit)
			require.NoErrorf(t, err, "submitOrderRequest must not error for a %s order", orderType)
			assert.Equalf(t, exp, req, "submitOrderRequest should request a %s order with the settings its type takes", orderType)
		})
	}
	for _, tc := range []struct {
		name string
		set  func(*order.Submit)
		err  string
	}{
		{name: "a quote amount", set: func(s *order.Submit) { s.QuoteAmount = 500 }, err: "quote amount not supported, as Deribit sizes orders by amount: 500"},
		{name: "a leverage of two", set: func(s *order.Submit) { s.Leverage = 2 }, err: "leverage is not supported via order submission: 2"},
		{name: "a trailing stop without a distance", set: func(s *order.Submit) { s.Type, s.TrackingValue = order.TrailingStop, 0 }, err: errTrailingStopDistance.Error()},
		{name: "a slippage tolerance", set: func(s *order.Submit) { s.SlippageTolerance = 0.01 }, err: "slippage tolerance not supported: 0.01"},
		{name: "an end time", set: func(s *order.Submit) { s.EndTime = time.Unix(1798185600, 0).UTC() }, err: "end time not supported: 2026-12-25 08:00:00 +0000 UTC"},
		{name: "a trigger price", set: func(*order.Submit) {}, err: "trigger price not supported for a limit or market order: 95"},
	} {
		t.Run("every other setting given with "+tc.name, func(t *testing.T) {
			t.Parallel()
			submit := every
			submit.Type = order.Limit
			tc.set(&submit)
			_, err := submitOrderRequest(&submit)
			assert.EqualErrorf(t, err, tc.err, "submitOrderRequest should refuse %s, naming it alone", tc.name)
		})
	}
	for _, tc := range []struct {
		name   string
		submit order.Submit
		err    error
	}{
		{name: "a liquidation", submit: order.Submit{Type: order.Liquidation}, err: order.ErrUnsupportedOrderType},
		{name: "a good till time order", submit: order.Submit{Type: order.Limit, TimeInForce: order.GoodTillTime}, err: order.ErrUnsupportedTimeInForce},
		{name: "an unknown trigger price", submit: order.Submit{Type: order.StopMarket, TriggerPriceType: order.UnknownPriceType}, err: order.ErrUnknownPriceType},
		{name: "a trailing stop by percentage", submit: order.Submit{Type: order.TrailingStop, TrackingMode: order.Percentage, TrackingValue: 1}, err: errTrailingStopDistance},
		{name: "a trailing stop without a distance", submit: order.Submit{Type: order.TrailingStop, TrackingMode: order.Distance}, err: errTrailingStopDistance},
		{name: "a trailing stop with a negative distance", submit: order.Submit{Type: order.TrailingStop, TrackingMode: order.Distance, TrackingValue: -50}, err: errTrailingStopDistance},
		{name: "a quote amount", submit: order.Submit{Type: order.Market, Amount: 10, QuoteAmount: 500}, err: errQuoteAmountUnsupported},
		{name: "a limit order's quote amount", submit: order.Submit{Type: order.Limit, Amount: 10, Price: 100, QuoteAmount: 500}, err: errQuoteAmountUnsupported},
		{name: "a leverage of two", submit: order.Submit{Type: order.Limit, Amount: 10, Price: 100, Leverage: 2}, err: order.ErrSubmitLeverageNotSupported},
		{name: "a leverage of a half", submit: order.Submit{Type: order.Limit, Amount: 10, Price: 100, Leverage: 0.5}, err: order.ErrSubmitLeverageNotSupported},
		{name: "a negative leverage", submit: order.Submit{Type: order.Limit, Amount: 10, Price: 100, Leverage: -1}, err: order.ErrSubmitLeverageNotSupported},
		{name: "a quote amount below one", submit: order.Submit{Type: order.Market, Amount: 10, QuoteAmount: 0.5}, err: errQuoteAmountUnsupported},
		{name: "a leverage of one and a half", submit: order.Submit{Type: order.Limit, Amount: 10, Price: 100, Leverage: 1.5}, err: order.ErrSubmitLeverageNotSupported},
		{name: "a leverage that is not a number", submit: order.Submit{Type: order.Limit, Amount: 10, Price: 100, Leverage: math.NaN()}, err: order.ErrSubmitLeverageNotSupported},
		{name: "a slippage tolerance under a basis point", submit: order.Submit{Type: order.Market, Amount: 10, SlippageTolerance: 0.00001}, err: errSlippageUnsupported},
		{name: "a negative slippage tolerance", submit: order.Submit{Type: order.Market, Amount: 10, SlippageTolerance: -0.01}, err: errSlippageUnsupported},
		{name: "a good till day order's end time", submit: order.Submit{Type: order.Limit, Amount: 10, Price: 100, TimeInForce: order.GoodTillDay, EndTime: time.Unix(1798185600, 0)}, err: errEndTimeUnsupported},
		{name: "an end time already past", submit: order.Submit{Type: order.Limit, Amount: 10, Price: 100, EndTime: time.Unix(0, 0)}, err: errEndTimeUnsupported},
		{name: "a negative trigger price on a limit order", submit: order.Submit{Type: order.Limit, Amount: 10, Price: 100, TriggerPrice: -5}, err: errTriggerUnsupported},
		{name: "a trigger price below one on a market order", submit: order.Submit{Type: order.Market, Amount: 10, TriggerPrice: 0.0005}, err: errTriggerUnsupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			_, err := submitOrderRequest(&tc.submit)
			assert.ErrorIsf(t, err, tc.err, "submitOrderRequest should reject %s", tc.name)
		})
	}
	for _, a := range []asset.Item{asset.Spot, asset.Futures, asset.Options, asset.FutureCombo, asset.OptionCombo} {
		for _, m := range []margin.Type{margin.Isolated, margin.Multi, margin.SpotIsolated, margin.NoMargin, margin.Unknown} {
			if a == asset.Spot && m == margin.NoMargin {
				continue
			}
			t.Run(a.String()+" margin type "+m.String(), func(t *testing.T) {
				t.Parallel()
				_, err := submitOrderRequest(&order.Submit{AssetType: a, Type: order.Limit, Amount: 10, Price: 100, MarginType: m})
				assert.ErrorIsf(t, err, margin.ErrMarginTypeUnsupported, "submitOrderRequest should reject a %s order of margin type %s", a, m)
			})
		}
	}
	t.Run("isolated and cross margin together", func(t *testing.T) {
		t.Parallel()
		_, err := submitOrderRequest(&order.Submit{AssetType: asset.Futures, Type: order.Limit, Amount: 10, Price: 100, MarginType: margin.Isolated | margin.Multi})
		assert.ErrorIs(t, err, margin.ErrMarginTypeUnsupported, "submitOrderRequest should reject isolated and cross margin together")
	})
	t.Run("cash and isolated margin together on spot", func(t *testing.T) {
		t.Parallel()
		_, err := submitOrderRequest(&order.Submit{AssetType: asset.Spot, Type: order.Limit, Amount: 10, Price: 100, MarginType: margin.NoMargin | margin.Isolated})
		assert.ErrorIs(t, err, margin.ErrMarginTypeUnsupported, "submitOrderRequest should reject cash and isolated margin together on spot")
	})
	// Every take profit, stop loss and stop entry field, set alone, asks for a linked order Deribit is not sent
	for name, modes := range riskManagementModesEachField() {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			_, err := submitOrderRequest(&order.Submit{Type: order.Limit, Amount: 10, Price: 100, RiskManagementModes: modes})
			assert.ErrorIsf(t, err, common.ErrNotYetImplemented, "submitOrderRequest should reject %s", name)
		})
	}
	// Each refusal holds for every asset, order type and side Deribit places
	for _, a := range []asset.Item{asset.Spot, asset.Futures, asset.Options, asset.FutureCombo, asset.OptionCombo} {
		for _, orderType := range []order.Type{order.Limit, order.Market, order.StopLimit, order.StopMarket, order.TakeProfit, order.TakeProfitLimit, order.TakeProfitMarket, order.TrailingStop} {
			for _, side := range []order.Side{order.Buy, order.Sell} {
				for _, tc := range []struct {
					name   string
					submit order.Submit
					err    error
				}{
					{name: "a quote amount", submit: order.Submit{QuoteAmount: 500}, err: errQuoteAmountUnsupported},
					{name: "a leverage of two", submit: order.Submit{Leverage: 2}, err: order.ErrSubmitLeverageNotSupported},
					{name: "an isolated margin type", submit: order.Submit{MarginType: margin.Isolated}, err: margin.ErrMarginTypeUnsupported},
					{name: "a take profit", submit: order.Submit{RiskManagementModes: order.RiskManagementModes{TakeProfit: order.RiskManagement{Enabled: true, Price: 110}}}, err: common.ErrNotYetImplemented},
					{name: "a slippage tolerance", submit: order.Submit{SlippageTolerance: 0.01}, err: errSlippageUnsupported},
					{name: "an end time", submit: order.Submit{EndTime: time.Unix(1798185600, 0)}, err: errEndTimeUnsupported},
					{name: "a trigger price", err: errTriggerUnsupported},
				} {
					if errors.Is(tc.err, errTriggerUnsupported) && orderType != order.Limit && orderType != order.Market {
						continue // The other types take a trigger price
					}
					t.Run(a.String()+" "+orderType.Lower()+" "+side.Lower()+" with "+tc.name, func(t *testing.T) {
						t.Parallel()
						submit := tc.submit
						submit.AssetType, submit.Type, submit.Side, submit.Amount, submit.Price, submit.TriggerPrice = a, orderType, side, 10, 100, 95
						submit.TrackingMode, submit.TrackingValue = order.Distance, 50
						_, err := submitOrderRequest(&submit)
						assert.ErrorIsf(t, err, tc.err, "submitOrderRequest should reject a %s %s %s order with %s", a, orderType, side, tc.name)
					})
				}
			}
		}
	}
}

func TestValidateMarginType(t *testing.T) {
	t.Parallel()
	for a, accepted := range map[asset.Item][]margin.Type{
		asset.Spot:        {margin.Unset, margin.NoMargin},
		asset.Futures:     {margin.Unset},
		asset.Options:     {margin.Unset},
		asset.FutureCombo: {margin.Unset},
		asset.OptionCombo: {margin.Unset},
	} {
		for name, m := range map[string]margin.Type{
			"no margin type":             margin.Unset,
			"cash":                       margin.NoMargin,
			"isolated margin":            margin.Isolated,
			"cross margin":               margin.Multi,
			"isolated spot margin":       margin.SpotIsolated,
			"an unknown margin type":     margin.Unknown,
			"cash and isolated together": margin.NoMargin | margin.Isolated,
		} {
			t.Run(a.String()+" "+name, func(t *testing.T) {
				t.Parallel()
				err := validateMarginType(a, m)
				if slices.Contains(accepted, m) {
					assert.NoErrorf(t, err, "validateMarginType should accept %s for a %s order", name, a)
				} else {
					assert.ErrorIsf(t, err, margin.ErrMarginTypeUnsupported, "validateMarginType should refuse %s for a %s order", name, a)
				}
			})
		}
	}
}

// refusalTestPairs returns a pair of each asset Deribit trades, for requests refused before anything is sent, so none
// needs to be listed
func refusalTestPairs(t *testing.T) map[asset.Item]currency.Pair {
	t.Helper()
	pairs := make(map[asset.Item]currency.Pair, 5)
	for a, instrument := range map[asset.Item]string{
		asset.Spot:        "BTC_USDC",
		asset.Futures:     "BTC-PERPETUAL",
		asset.Options:     "BTC-15FEB19-3250-P",
		asset.FutureCombo: "BTC-FS-27NOV26_PERP",
		asset.OptionCombo: "ETH_USDC-PS-21OCT26-2420_2400",
	} {
		pair, err := currency.NewPairFromString(instrument)
		require.NoErrorf(t, err, "NewPairFromString must not error for %s", instrument)
		pairs[a] = pair
	}
	return pairs
}

// riskManagementModesEachField returns risk management modes each setting one field alone, named after it
func riskManagementModesEachField() map[string]order.RiskManagementModes {
	modes := map[string]order.RiskManagementModes{"a full risk management mode": {Mode: "full"}, "a partial risk management mode": {Mode: "partial"}}
	for name, set := range map[string]func(*order.RiskManagementModes) *order.RiskManagement{
		"take profit": func(m *order.RiskManagementModes) *order.RiskManagement { return &m.TakeProfit },
		"stop loss":   func(m *order.RiskManagementModes) *order.RiskManagement { return &m.StopLoss },
		"stop entry":  func(m *order.RiskManagementModes) *order.RiskManagement { return &m.StopEntry },
	} {
		for field, fill := range map[string]func(*order.RiskManagement){
			"enabled":            func(r *order.RiskManagement) { r.Enabled = true },
			"trigger price type": func(r *order.RiskManagement) { r.TriggerPriceType = order.MarkPrice },
			"price":              func(r *order.RiskManagement) { r.Price = 90 },
			"limit price":        func(r *order.RiskManagement) { r.LimitPrice = 89 },
			"order type":         func(r *order.RiskManagement) { r.OrderType = order.Market },
		} {
			var m order.RiskManagementModes
			fill(set(&m))
			modes["a "+name+" "+field] = m
		}
	}
	return modes
}

func TestTradeData(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	pair := currency.NewPairWithDelimiter("BTC", "PERPETUAL", currency.DashDelimiter)
	publicTrade := &PublicTrade{
		TradeID: "48079254", TradeSequence: 1, InstrumentName: "BTC-PERPETUAL", Timestamp: types.Time(time.UnixMilli(1590484156350)), StarbaseTimestamp: types.Time(time.UnixMilli(1590484156351)), StarbaseMatchID: 2,
		Direction: DirectionSell, TickDirection: 3, Price: 8954, Amount: 20, Contracts: 4, MarkPrice: 8955, IndexPrice: 8956, ImpliedVolatility: 5,
		Liquidation: "M", BlockTradeID: "6", BlockTradeLegCount: 7, BlockRFQID: 8, ComboID: "BTC-FS-25DEC26_PERP", ComboTradeID: "9",
	}
	result, err := ex.tradeData(publicTrade, pair, asset.Futures)
	require.NoError(t, err, "tradeData must not error")
	exp := &trade.Data{TID: "48079254", Exchange: ex.Name, CurrencyPair: pair, AssetType: asset.Futures, Side: order.Sell, Price: 8954, Amount: 20, Timestamp: time.UnixMilli(1590484156350)}
	assert.Equal(t, exp, result, "tradeData should convert the trade under the pair and asset given")

	publicTrade.Direction = "sideways"
	_, err = ex.tradeData(publicTrade, pair, asset.Futures)
	assert.ErrorIs(t, err, order.ErrSideIsInvalid, "tradeData should reject a trade without a valid direction")
}

func TestOrderTypeParam(t *testing.T) {
	t.Parallel()
	for orderType, exp := range map[order.Type]string{
		order.Limit:            OrderTypeLimit,
		order.Market:           OrderTypeMarket,
		order.StopLimit:        OrderTypeStopLimit,
		order.StopMarket:       OrderTypeStopMarket,
		order.TakeProfit:       OrderTypeTakeLimit,
		order.TakeProfitLimit:  OrderTypeTakeLimit,
		order.TakeProfitMarket: OrderTypeTakeMarket,
		order.TrailingStop:     OrderTypeTrailingStop,
	} {
		t.Run(orderType.String(), func(t *testing.T) {
			t.Parallel()
			result, err := orderTypeParam(orderType)
			require.NoErrorf(t, err, "orderTypeParam must not error for %s", orderType)
			assert.Equalf(t, exp, result, "orderTypeParam should place %s as %s", orderType, exp)
		})
	}
	for _, orderType := range []order.Type{
		order.UnknownType, order.AnyType, order.Stop, order.ConditionalStop, order.Trigger, order.TrailingStopLimit, order.Bracket, order.OCO, order.IOS, order.LimitMaker,
		order.OptimalLimit, order.Liquidation, order.TWAP, order.Chase, order.MarketMakerProtection,
	} {
		t.Run(orderType.String(), func(t *testing.T) {
			t.Parallel()
			_, err := orderTypeParam(orderType)
			assert.ErrorIsf(t, err, order.ErrUnsupportedOrderType, "orderTypeParam should refuse %s", orderType)
		})
	}
}

func TestTimeInForceParam(t *testing.T) {
	t.Parallel()
	for tif, exp := range map[order.TimeInForce]string{
		order.UnknownTIF:                         "",
		order.PostOnly:                           "",
		order.GoodTillCancel:                     "good_til_cancelled",
		order.GoodTillCancel | order.PostOnly:    "good_til_cancelled",
		order.GoodTillDay:                        "good_til_day",
		order.GoodTillDay | order.PostOnly:       "good_til_day",
		order.FillOrKill:                         "fill_or_kill",
		order.ImmediateOrCancel:                  "immediate_or_cancel",
		order.ImmediateOrCancel | order.PostOnly: "immediate_or_cancel",
	} {
		t.Run(subtestName(tif.String()), func(t *testing.T) {
			t.Parallel()
			result, err := timeInForceParam(tif)
			require.NoErrorf(t, err, "timeInForceParam must not error for %s", tif)
			assert.Equalf(t, exp, result, "timeInForceParam should place %s as %q, leaving post only to its own param", tif, exp)
		})
	}
	for _, tif := range []order.TimeInForce{order.GoodTillTime, order.GoodTillCrossing, order.StopOrReduce, order.FillOrKill | order.ImmediateOrCancel} {
		t.Run(tif.String(), func(t *testing.T) {
			t.Parallel()
			_, err := timeInForceParam(tif)
			assert.ErrorIsf(t, err, order.ErrUnsupportedTimeInForce, "timeInForceParam should refuse %s", tif)
		})
	}
}

func TestTriggerParam(t *testing.T) {
	t.Parallel()
	for priceType, exp := range map[order.PriceType]string{
		order.LastPrice:  "last_price",
		order.IndexPrice: "index_price",
		order.MarkPrice:  "mark_price",
	} {
		t.Run(priceType.String(), func(t *testing.T) {
			t.Parallel()
			result, err := triggerParam(priceType)
			require.NoErrorf(t, err, "triggerParam must not error for %s", priceType)
			assert.Equalf(t, exp, result, "triggerParam should trigger on %s as %s", priceType, exp)
		})
	}
	_, err := triggerParam(order.PriceType(255))
	assert.ErrorIs(t, err, order.ErrUnknownPriceType, "triggerParam should refuse an unknown price type")
}

func TestTradeHistory(t *testing.T) {
	t.Parallel()
	var userTrade *UserTradeResponse
	require.NoError(t, json.Unmarshal([]byte(`{"trade_id":"ETH-2696097","instrument_name":"ETH-PERPETUAL","order_id":"ETH-584864807","label":"client-1","direction":"sell","order_type":"limit","price":202.8,"amount":21,"fee":7.766e-05,"fee_currency":"ETH","liquidity":"M","timestamp":1590486335742,`+mockOtherTradeFields+`}`), &userTrade), "Decoding the trade must not error")
	history, err := tradeHistory("Deribit", userTrade)
	require.NoError(t, err, "tradeHistory must not error")
	exp := order.TradeHistory{Price: 202.8, Amount: 21, Fee: 7.766e-05, Exchange: "Deribit", TID: "ETH-2696097", Type: order.Limit, Side: order.Sell, Timestamp: time.UnixMilli(1590486335742), IsMaker: true, FeeAsset: "ETH"}
	assert.Equal(t, exp, history, "tradeHistory should convert the trade")
	for _, tc := range []struct {
		name, liquidity string
		fee             float64
	}{
		{name: "a taker's trade, whoever was being liquidated", liquidity: "T", fee: 7.766e-05},
		{name: "a trade without a liquidity role, given a rebate", fee: -7.766e-05},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			taken := *userTrade
			taken.Liquidity, taken.Fee = tc.liquidity, tc.fee
			history, err := tradeHistory("Deribit", &taken)
			require.NoError(t, err, "tradeHistory must not error")
			takenExp := exp
			takenExp.IsMaker, takenExp.Fee = false, tc.fee
			assert.Equalf(t, takenExp, history, "tradeHistory should not report %s as a maker's, and keep its fee", tc.name)
		})
	}

	for _, originalOrderType := range []string{OrderTypeMarket, OrderTypeMarketLimit} {
		t.Run(subtestName(originalOrderType), func(t *testing.T) {
			t.Parallel()
			held := *userTrade
			held.OriginalOrderType = originalOrderType
			history, err := tradeHistory("Deribit", &held)
			require.NoErrorf(t, err, "tradeHistory must not error for a trade of a %s order held as a limit order", originalOrderType)
			heldExp := exp
			heldExp.Type = order.Market
			assert.Equalf(t, heldExp, history, "tradeHistory should convert a trade of a %s order held as a limit order as a market order's", originalOrderType)
		})
	}
	t.Run("liquidation", func(t *testing.T) {
		t.Parallel()
		liquidated := *userTrade
		liquidated.OrderType = "liquidation"
		history, err := tradeHistory("Deribit", &liquidated)
		require.NoError(t, err, "tradeHistory must not error for a liquidation's trade")
		liquidatedExp := exp
		liquidatedExp.Type = order.Liquidation
		assert.Equal(t, liquidatedExp, history, "tradeHistory should convert a liquidation's trade as one")
	})

	bad := *userTrade
	bad.Direction = "up"
	_, err = tradeHistory("Deribit", &bad)
	assert.ErrorIs(t, err, order.ErrSideIsInvalid, "tradeHistory should reject an unknown direction")
	bad = *userTrade
	bad.OrderType = "iceberg"
	_, err = tradeHistory("Deribit", &bad)
	assert.ErrorIs(t, err, errUnsupportedOrderType, "tradeHistory should reject an unknown order type")
	bad = *userTrade
	bad.OriginalOrderType = "iceberg"
	_, err = tradeHistory("Deribit", &bad)
	assert.ErrorIs(t, err, errUnsupportedOrderType, "tradeHistory should reject an unknown original order type")
}

func TestModifyOrder(t *testing.T) {
	t.Parallel()
	_, err := e.ModifyOrder(t.Context(), nil)
	assert.ErrorIs(t, err, order.ErrModifyOrderIsNil, "ModifyOrder should reject a nil modification")
	t.Run("take profit or stop loss", func(t *testing.T) {
		t.Parallel()
		pair := wrapperTestPair(t, asset.Futures)
		for name, modes := range riskManagementModesEachField() {
			for shape, m := range map[string]order.Modify{
				"by order ID with an amount":    {OrderID: mockWrapperEditOrderID, Pair: pair, AssetType: asset.Futures, Amount: 4, Price: 222},
				"by label with an amount":       {ClientOrderID: "label", Pair: pair, AssetType: asset.Futures, Amount: 4, Price: 222},
				"by order ID without an amount": {OrderID: mockWrapperEditOrderID, Pair: pair, AssetType: asset.Futures, Price: 222},
				"by label without an amount":    {ClientOrderID: "label", Pair: pair, AssetType: asset.Futures, Price: 222},
			} {
				t.Run(name+" "+shape, func(t *testing.T) {
					t.Parallel()
					var requests atomic.Int64
					ex := newWrapperServerExchange(t, func(string, json.RawMessage) string {
						requests.Add(1)
						return `{"jsonrpc":"2.0","result":{}}`
					})
					m.RiskManagementModes = modes
					_, err := ex.ModifyOrder(t.Context(), &m)
					assert.ErrorIsf(t, err, common.ErrFunctionNotSupported, "ModifyOrder should reject %s %s", name, shape)
					assert.Zerof(t, requests.Load(), "ModifyOrder should send nothing for %s %s", name, shape)
				})
			}
		}
	})
	t.Run("a setting no edit takes", func(t *testing.T) {
		t.Parallel()
		settings := []struct {
			name             string
			slippage         float64
			triggerPriceType order.PriceType
			err              error
		}{
			{name: "a slippage tolerance", slippage: 0.01, err: errSlippageUnsupported},
			{name: "a small slippage tolerance", slippage: 0.00001, err: errSlippageUnsupported},
			{name: "a negative slippage tolerance", slippage: -0.01, err: errSlippageUnsupported},
			{name: "an index price trigger", triggerPriceType: order.IndexPrice, err: common.ErrFunctionNotSupported},
			{name: "a mark price trigger", triggerPriceType: order.MarkPrice, err: common.ErrFunctionNotSupported},
			{name: "an unknown price trigger", triggerPriceType: order.UnknownPriceType, err: common.ErrFunctionNotSupported},
		}
		for _, tc := range settings {
			for a, pair := range refusalTestPairs(t) {
				for shape, m := range map[string]order.Modify{
					"by order ID with an amount":    {OrderID: mockWrapperEditOrderID, Pair: pair, AssetType: a, Side: order.Sell, Type: order.Limit, Amount: 4, Price: 222},
					"by label with an amount":       {ClientOrderID: "label", Pair: pair, AssetType: a, Side: order.Buy, Type: order.Stop, Amount: 4, Price: 222},
					"by order ID without an amount": {OrderID: mockWrapperEditOrderID, Pair: pair, AssetType: a, Price: 222},
					"by label without an amount":    {ClientOrderID: "label", Pair: pair, AssetType: a, Price: 222},
					"moving a trigger price":        {OrderID: mockWrapperEditOrderID, Pair: pair, AssetType: a, Type: order.StopLimit, Amount: 4, Price: 222, TriggerPrice: 220},
				} {
					t.Run(tc.name+" on a "+a.String()+" order "+shape, func(t *testing.T) {
						t.Parallel()
						ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string { return `{"jsonrpc":"2.0","result":{}}` })
						m.SlippageTolerance, m.TriggerPriceType = tc.slippage, tc.triggerPriceType
						_, err := ex.ModifyOrder(t.Context(), &m)
						assert.ErrorIsf(t, err, tc.err, "ModifyOrder should reject %s on a %s order %s", tc.name, a, shape)
						assert.Emptyf(t, sent(), "ModifyOrder should send nothing for %s on a %s order %s", tc.name, a, shape)
					})
				}
			}
			t.Run(tc.name+" over the websocket", func(t *testing.T) {
				t.Parallel()
				if !mockTests {
					t.Skip("the mock websocket records the requests it receives in mock mode")
				}
				ex, venue := newWebsocketTestExchange(t)
				_, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: mockWrapperEditOrderID, Pair: wrapperTestPair(t, asset.Futures), AssetType: asset.Futures, Price: 222, SlippageTolerance: tc.slippage, TriggerPriceType: tc.triggerPriceType})
				assert.ErrorIsf(t, err, tc.err, "ModifyOrder should reject %s over the websocket", tc.name)
				assert.Emptyf(t, append(venue.received("private/get_order_state"), venue.received("private/edit")...), "ModifyOrder should send nothing over the websocket for %s", tc.name)
			})
		}
	})
	t.Run("a stop order by its label, keeping its trigger price", func(t *testing.T) {
		t.Parallel()
		ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
			return `{"jsonrpc":"2.0","result":{"order":{"order_id":"BTC-SLIS-12","label":"label","order_state":"untriggered","order_type":"stop_limit","direction":"buy","instrument_name":"BTC-PERPETUAL","amount":4,"price":222,"trigger":"last_price","trigger_price":220,` + mockOtherOrderFields + `},"trades":[]}}`
		})
		resp, err := ex.ModifyOrder(t.Context(), &order.Modify{ClientOrderID: "label", Pair: wrapperTestPair(t, asset.Futures), AssetType: asset.Futures, Side: order.Buy, Type: order.Stop, Amount: 4, Price: 222})
		require.NoError(t, err, "ModifyOrder must not error for a stop order edited without a trigger price")
		assert.Equal(t, []string{`private/edit_by_label {"label":"label","instrument_name":"BTC-PERPETUAL","amount":4,"price":222}`}, sent(), "ModifyOrder should send no trigger price, so that the order keeps its own")
		assert.Equal(t, 220.0, resp.TriggerPrice, "ModifyOrder should return the trigger price the order keeps")
	})
	t.Run("a stop loss on each asset and side", func(t *testing.T) {
		t.Parallel()
		for a, pair := range refusalTestPairs(t) {
			for _, side := range []order.Side{order.Buy, order.Sell} {
				for shape, m := range map[string]order.Modify{
					"by order ID with an amount":             {OrderID: mockWrapperEditOrderID, Pair: pair, AssetType: a, Side: side, Amount: 4, Price: 222},
					"by label with an amount":                {ClientOrderID: "label", Pair: pair, AssetType: a, Side: side, Amount: 4, Price: 222},
					"by order ID without an amount":          {OrderID: mockWrapperEditOrderID, Pair: pair, AssetType: a, Side: side, Price: 222},
					"by label without an amount":             {ClientOrderID: "label", Pair: pair, AssetType: a, Side: side, Price: 222},
					"by order ID with a trigger price alone": {OrderID: mockWrapperEditOrderID, Pair: pair, AssetType: a, Side: side, TriggerPrice: 200},
					"by label with a trigger price alone":    {ClientOrderID: "label", Pair: pair, AssetType: a, Side: side, TriggerPrice: 200},
					"by order ID post only":                  {OrderID: mockWrapperEditOrderID, Pair: pair, AssetType: a, Side: side, Amount: 4, Price: 222, TimeInForce: order.PostOnly},
				} {
					t.Run(a.String()+" "+side.Lower()+" "+shape, func(t *testing.T) {
						t.Parallel()
						var requests atomic.Int64
						ex := newWrapperServerExchange(t, func(string, json.RawMessage) string {
							requests.Add(1)
							return `{"jsonrpc":"2.0","result":{}}`
						})
						m.RiskManagementModes = order.RiskManagementModes{StopLoss: order.RiskManagement{Enabled: true, Price: 90}}
						_, err := ex.ModifyOrder(t.Context(), &m)
						assert.ErrorIsf(t, err, common.ErrFunctionNotSupported, "ModifyOrder should reject a stop loss on a %s %s order %s", a, side, shape)
						assert.Zerof(t, requests.Load(), "ModifyOrder should send nothing for a stop loss on a %s %s order %s", a, side, shape)
					})
				}
			}
		}
	})
	t.Run("status of the edited order", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name       string
			instrument string
			state      string
			amount     float64
			filled     float64
			exp        order.Status
			err        error
		}{
			{name: "open", instrument: "BTC-PERPETUAL", state: "open", amount: 10, exp: order.Open},
			{name: "partly filled", instrument: "BTC-PERPETUAL", state: "open", amount: 10, filled: 4, exp: order.PartiallyFilled},
			{name: "untriggered", instrument: "BTC-PERPETUAL", state: "untriggered", amount: 10, exp: order.Pending},
			{name: "filled", instrument: "BTC-PERPETUAL", state: "filled", amount: 10, filled: 10},
			{name: "spot filled", instrument: "USDC_USDT", state: "filled", amount: 21, filled: 21},
			{name: "cancelled", instrument: "BTC-PERPETUAL", state: "cancelled", amount: 10, err: errEditCancelledOrder},
			{name: "partly filled then cancelled", instrument: "BTC-PERPETUAL", state: "cancelled", amount: 10, filled: 4, err: errEditCancelledOrder},
			{name: "rejected", instrument: "BTC-PERPETUAL", state: "rejected", amount: 10},
			{name: "triggered", instrument: "BTC-PERPETUAL", state: "triggered", amount: 10},
			{name: "archived", instrument: "BTC-PERPETUAL", state: "archive", amount: 10, filled: 10},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				amount := strconv.FormatFloat(tc.amount, 'f', -1, 64)
				filled := strconv.FormatFloat(tc.filled, 'f', -1, 64)
				ex := newWrapperServerExchange(t, func(string, json.RawMessage) string {
					return `{"jsonrpc":"2.0","result":{"order":{"order_id":"1","order_state":"` + tc.state + `","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"` + tc.instrument + `","direction":"sell","amount":` + amount + `,"filled_amount":` + filled + `,"price":30100},"trades":[]}}`
				})
				pair, err := currency.NewPairFromString(tc.instrument)
				require.NoErrorf(t, err, "NewPairFromString must not error for %s", tc.instrument)
				resp, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "1", Pair: pair, AssetType: asset.Futures, Amount: tc.amount, Price: 30100})
				if tc.err != nil {
					require.ErrorIsf(t, err, tc.err, "ModifyOrder must return an error for an order left %s", tc.name)
					return
				}
				require.NoErrorf(t, err, "ModifyOrder must not error for an order left %s", tc.name)
				assert.Equalf(t, tc.exp, resp.Status, "ModifyOrder should report the status of an order left %s only while it is active", tc.name)

				stored := &order.Detail{Exchange: ex.Name, OrderID: "1", Pair: pair, Side: order.Sell, Type: order.Limit, Status: order.Open, Amount: tc.amount, Price: 30000}
				stored.UpdateOrderFromModifyResponse(resp)
				assert.Falsef(t, stored.IsInactive(), "an open order's details should stay active after an edit leaves it %s", tc.name)
			})
		}
	})
	t.Run("an order Deribit cancels in answer to its edit", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, orderID, label           string
			timeInForce                    order.TimeInForce
			method, reason, filled, trades string
		}{
			{name: "post only edit by order ID", orderID: "1", timeInForce: order.GoodTillCancel | order.PostOnly, method: "private/edit", reason: "edit_post_only_reject", filled: "0"},
			{name: "post only edit of a partly filled order by label", label: "label", timeInForce: order.PostOnly, method: "private/edit_by_label", reason: "edit_post_only_reject", filled: "10"},
			{name: "edit of a partly filled order that would match the account's own order", orderID: "1", method: "private/edit", reason: "order_overlap", filled: "10"},
			{name: "edit that would match another subaccount's order", label: "label", method: "private/edit_by_label", reason: "order_overlap_another_sub", filled: "0"},
			{name: "edit whose fill trips market maker protection", orderID: "1", method: "private/edit", reason: "mmp_trigger", filled: "10", trades: `{"trade_id":"2","order_id":"1","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":10,"price":30200}`},
			{name: "edit answered without a reason", orderID: "1", method: "private/edit", filled: "0"},
			{name: "edit of a partly filled order by label answered without a reason", label: "label", method: "private/edit_by_label", filled: "10"},
		} {
			m := &order.Modify{OrderID: tc.orderID, ClientOrderID: tc.label, Pair: wrapperTestPair(t, asset.Futures), AssetType: asset.Futures, Amount: 20, Price: 30200, TimeInForce: tc.timeInForce}
			reasonField, expReason := `"cancel_reason":"`+tc.reason+`",`, tc.reason
			if tc.reason == "" {
				reasonField, expReason = "", "no reason given"
			}
			result := `{"result":{"order":{"order_id":"1","order_state":"cancelled",` + reasonField + `"order_type":"limit","time_in_force":"good_til_cancelled","label":"label","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":20,"filled_amount":` + tc.filled + `,"price":30100},"trades":[` + tc.trades + `]}}`
			t.Run(tc.name+" over REST", func(t *testing.T) {
				t.Parallel()
				resp, err := newResponseServerExchange(t, result).ModifyOrder(t.Context(), m)
				require.ErrorIs(t, err, errEditCancelledOrder, "ModifyOrder must report that the edit cancelled the order")
				assert.EqualError(t, err, "order cancelled on edit: order 1, "+expReason, "ModifyOrder should name the order and Deribit's reason")
				assert.Nil(t, resp, "ModifyOrder should return no modification with an error")
			})
			t.Run(tc.name+" over the websocket", func(t *testing.T) {
				t.Parallel()
				if !mockTests {
					t.Skip("the mock websocket answers with the cancelled order in mock mode")
				}
				ex, venue := newWebsocketTestExchange(t)
				venue.answerNext(tc.method, result)
				resp, err := ex.ModifyOrder(t.Context(), m)
				require.ErrorIs(t, err, errEditCancelledOrder, "ModifyOrder must report that the edit cancelled the order over the websocket")
				assert.EqualError(t, err, "order cancelled on edit: order 1, "+expReason, "ModifyOrder should name the order and Deribit's reason over the websocket")
				assert.Nil(t, resp, "ModifyOrder should return no modification with an error over the websocket")
			})
		}
	})
	t.Run("post only setting of the edit", func(t *testing.T) {
		t.Parallel()
		option, err := currency.NewPairFromString(mockWrapperLabelInstrument)
		require.NoError(t, err, "NewPairFromString must not error")
		type restingOrder struct {
			name        string
			timeInForce string
			postOnly    bool
			base        order.TimeInForce
		}
		goodTillCancel := []restingOrder{
			{name: "good till cancel", timeInForce: "good_til_cancelled", base: order.GoodTillCancel},
			{name: "good till cancel post only", timeInForce: "good_til_cancelled", postOnly: true, base: order.GoodTillCancel},
		}
		goodTillDay := []restingOrder{
			{name: "good till day", timeInForce: "good_til_day", base: order.GoodTillDay},
			{name: "good till day post only", timeInForce: "good_til_day", postOnly: true, base: order.GoodTillDay},
		}
		type instrumentCase struct {
			a       asset.Item
			pair    currency.Pair
			name    string
			amount  float64
			price   float64
			created int64
			orders  []restingOrder
		}
		instruments := []instrumentCase{
			{a: asset.Futures, pair: wrapperTestPair(t, asset.Futures), name: "BTC-PERPETUAL", amount: 10, price: 30100, created: 1700000000000, orders: slices.Concat(goodTillCancel, goodTillDay)},
			// Deribit takes no good till day spot order
			{a: asset.Spot, pair: wrapperTestPair(t, asset.Spot), name: "BTC_USDC", amount: 0.5, price: 30100, created: 1700000000000, orders: goodTillCancel},
			// An order on the option was placed before its expiry on 15 February 2019
			{a: asset.Options, pair: option, name: mockWrapperLabelInstrument, amount: 1, price: 0.003, created: 1549000000000, orders: slices.Concat(goodTillCancel, goodTillDay)},
		}
		routes := []struct {
			name         string
			orderID      string
			label        string
			withAmount   bool
			withoutPrice bool
			lookup       string
			method       string
		}{
			{name: "by order ID", orderID: "1", withAmount: true, method: "private/edit"},
			{name: "by order ID without an amount", orderID: "1", lookup: "private/get_order_state", method: "private/edit"},
			{name: "by order ID without a price", orderID: "1", withAmount: true, withoutPrice: true, method: "private/edit"},
			{name: "by label", label: "label", withAmount: true, method: "private/edit_by_label"},
			{name: "by label without an amount", label: "label", lookup: "private/get_open_orders_by_label", method: "private/edit"},
			{name: "by label without an amount or a price", label: "label", withoutPrice: true, lookup: "private/get_open_orders_by_label", method: "private/edit"},
			{name: "by order ID and label", orderID: "1", label: "label", withAmount: true, method: "private/edit"},
		}
		timesInForce := []struct {
			name     string
			tif      order.TimeInForce
			postOnly bool
		}{
			{name: "without a time in force"},
			{name: "good till cancel", tif: order.GoodTillCancel},
			{name: "good till day", tif: order.GoodTillDay},
			{name: "good till crossing", tif: order.GoodTillCrossing},
			{name: "immediate or cancel", tif: order.ImmediateOrCancel},
			{name: "fill or kill", tif: order.FillOrKill},
			{name: "stop or reduce", tif: order.StopOrReduce},
			{name: "post only", tif: order.PostOnly, postOnly: true},
			{name: "good till cancel post only", tif: order.GoodTillCancel | order.PostOnly, postOnly: true},
			{name: "good till day post only", tif: order.GoodTillDay | order.PostOnly, postOnly: true},
			{name: "good till time", tif: order.GoodTillTime},
			{name: "good till time post only", tif: order.GoodTillTime | order.PostOnly, postOnly: true},
			{name: "good till crossing post only", tif: order.GoodTillCrossing | order.PostOnly, postOnly: true},
			{name: "stop or reduce post only", tif: order.StopOrReduce | order.PostOnly, postOnly: true},
		}
		// Deribit reports reject_post_only only for a post only order
		orderJSON := func(instrument instrumentCase, resting restingOrder, postOnly, rejectPostOnly bool) string {
			flags := `"post_only":false`
			if postOnly {
				flags = `"post_only":true,"reject_post_only":` + strconv.FormatBool(rejectPostOnly)
			}
			return `{"order_id":"1","order_state":"open","order_type":"limit","time_in_force":"` + resting.timeInForce + `",` + flags +
				`,"label":"label","instrument_name":"` + instrument.name + `","direction":"buy","amount":` + strconv.FormatFloat(instrument.amount, 'f', -1, 64) +
				`,"filled_amount":0,"price":` + strconv.FormatFloat(instrument.price, 'f', -1, 64) + `,"creation_timestamp":` + strconv.FormatInt(instrument.created, 10) +
				`,"last_update_timestamp":` + strconv.FormatInt(instrument.created+1, 10) + `,"api":true}`
		}
		editParams := func(method string, instrument instrumentCase, price float64, postOnly bool) string {
			params := `{"order_id":"1"`
			if method == "private/edit_by_label" {
				params = `{"label":"label","instrument_name":"` + instrument.name + `"`
			}
			params += `,"amount":` + strconv.FormatFloat(instrument.amount, 'f', -1, 64)
			if price != 0 {
				params += `,"price":` + strconv.FormatFloat(price, 'f', -1, 64)
			}
			if postOnly {
				params += `,"post_only":true,"reject_post_only":true`
			}
			return params + "}"
		}
		// Deribit keeps an order's post-only setting through an edit leaving post_only out
		editedTimeInForce := func(resting restingOrder, postOnlyEdit bool) order.TimeInForce {
			if resting.postOnly || postOnlyEdit {
				return resting.base | order.PostOnly
			}
			return resting.base
		}
		for _, instrument := range instruments {
			for _, route := range routes {
				t.Run(instrument.a.String()+" "+route.name, func(t *testing.T) {
					t.Parallel()
					var (
						mu            sync.Mutex
						before, after string
						sent          []websocketVenueRequest
					)
					ex := newWrapperServerExchange(t, func(method string, params json.RawMessage) string {
						mu.Lock()
						defer mu.Unlock()
						sent = append(sent, websocketVenueRequest{Method: method, Params: params})
						switch method {
						case "private/get_order_state":
							return `{"jsonrpc":"2.0","result":` + before + `}`
						case "private/get_open_orders_by_label":
							return `{"jsonrpc":"2.0","result":[` + before + `]}`
						}
						return `{"jsonrpc":"2.0","result":{"order":` + after + `,"trades":[]}}`
					})
					expMethods := []string{route.method}
					if route.lookup != "" {
						expMethods = []string{route.lookup, route.method}
					}
					var amount float64
					if route.withAmount {
						amount = instrument.amount
					}
					price := instrument.price
					if route.withoutPrice {
						price = 0
					}
					// The edits run in turn, as they share the route's test venue
					for _, tif := range timesInForce {
						for _, resting := range instrument.orders {
							t.Run(tif.name+" edit of a "+resting.name+" order", func(t *testing.T) {
								mu.Lock()
								before = orderJSON(instrument, resting, resting.postOnly, false)
								// A post only edit also sends reject_post_only, which Deribit then reports
								after = orderJSON(instrument, resting, resting.postOnly || tif.postOnly, tif.postOnly)
								sent = nil
								mu.Unlock()
								m := &order.Modify{OrderID: route.orderID, ClientOrderID: route.label, Pair: instrument.pair, AssetType: instrument.a, Amount: amount, Price: price, TimeInForce: tif.tif}
								resp, err := ex.ModifyOrder(t.Context(), m)
								require.NoErrorf(t, err, "ModifyOrder must not error for a %s edit of a %s order", tif.name, resting.name)

								mu.Lock()
								requests := slices.Clone(sent)
								mu.Unlock()
								methods := make([]string, len(requests))
								for i := range requests {
									methods[i] = requests[i].Method
								}
								require.Equalf(t, expMethods, methods, "ModifyOrder must send the requests of an edit %s", route.name)
								assert.JSONEqf(t, editParams(route.method, instrument, price, tif.postOnly), string(requests[len(requests)-1].Params), "ModifyOrder should send post_only and reject_post_only only for a post only edit, for a %s edit of a %s order", tif.name, resting.name)
								assert.Equalf(t, editedTimeInForce(resting, tif.postOnly), resp.TimeInForce, "ModifyOrder should return the time in force Deribit reports for a %s edit of a %s order", tif.name, resting.name)
							})
						}
					}
				})
			}
		}
		t.Run("authenticated websocket", func(t *testing.T) {
			t.Parallel()
			if !mockTests {
				t.Skip("the mock websocket venue is checked in mock mode")
			}
			perpetual := instruments[0]
			methods := []string{"private/get_order_state", "private/get_open_orders_by_label", "private/edit", "private/edit_by_label"}
			for _, route := range routes {
				t.Run(route.name, func(t *testing.T) {
					t.Parallel()
					ex, venue := newWebsocketTestExchange(t)
					require.True(t, ex.websocketForWrapper(true), "websocketForWrapper must send private requests over the authenticated mock websocket")
					received := func() map[string][]websocketVenueRequest {
						requests := make(map[string][]websocketVenueRequest, len(methods))
						for _, method := range methods {
							requests[method] = venue.received(method)
						}
						return requests
					}
					var amount float64
					if route.withAmount {
						amount = perpetual.amount
					}
					price := perpetual.price
					if route.withoutPrice {
						price = 0
					}
					// The edits run in turn, as they share the route's mock websocket
					for _, tif := range timesInForce {
						for _, resting := range perpetual.orders {
							t.Run(tif.name+" edit of a "+resting.name+" order", func(t *testing.T) {
								before := orderJSON(perpetual, resting, resting.postOnly, false)
								switch route.lookup {
								case "private/get_order_state":
									venue.answerNext(route.lookup, `{"result":`+before+`}`)
								case "private/get_open_orders_by_label":
									venue.answerNext(route.lookup, `{"result":[`+before+`]}`)
								}
								venue.answerNext(route.method, `{"result":{"order":`+orderJSON(perpetual, resting, resting.postOnly || tif.postOnly, tif.postOnly)+`,"trades":[]}}`)
								sentBefore := received()
								m := &order.Modify{OrderID: route.orderID, ClientOrderID: route.label, Pair: perpetual.pair, AssetType: perpetual.a, Amount: amount, Price: price, TimeInForce: tif.tif}
								resp, err := ex.ModifyOrder(t.Context(), m)
								require.NoErrorf(t, err, "ModifyOrder must not error for a %s edit of a %s order over the websocket", tif.name, resting.name)

								sentAfter := received()
								for _, method := range methods {
									exp := 0
									if method == route.lookup || method == route.method {
										exp = 1
									}
									require.Lenf(t, sentAfter[method], len(sentBefore[method])+exp, "ModifyOrder must send %d %s over the websocket for an edit %s", exp, method, route.name)
								}
								edits := sentAfter[route.method]
								assert.JSONEqf(t, editParams(route.method, perpetual, price, tif.postOnly), string(edits[len(edits)-1].Params), "ModifyOrder should send post_only and reject_post_only only for a post only edit over the websocket, for a %s edit of a %s order", tif.name, resting.name)
								assert.Equalf(t, editedTimeInForce(resting, tif.postOnly), resp.TimeInForce, "ModifyOrder should return the time in force Deribit reports for a %s edit of a %s order over the websocket", tif.name, resting.name)
							})
						}
					}
				})
			}
		})
		// An edit's reply describes the order after the edit, which another caller can have made post only since the order
		// was looked up for its amount
		t.Run("reply over a stale lookup", func(t *testing.T) {
			t.Parallel()
			perpetual := instruments[0]
			for _, tc := range []struct {
				name, orderID, label          string
				lookup, method                string
				lookupPostOnly, replyPostOnly bool
				reply                         restingOrder
				exp                           order.TimeInForce
			}{
				{name: "by order ID made post only meanwhile", orderID: "1", lookup: "private/get_order_state", method: "private/edit", reply: goodTillCancel[0], replyPostOnly: true, exp: order.GoodTillCancel | order.PostOnly},
				{name: "by order ID no longer post only", orderID: "1", lookup: "private/get_order_state", method: "private/edit", lookupPostOnly: true, reply: goodTillCancel[0], exp: order.GoodTillCancel},
				{name: "by label made post only meanwhile", label: "label", lookup: "private/get_open_orders_by_label", method: "private/edit", reply: goodTillCancel[0], replyPostOnly: true, exp: order.GoodTillCancel | order.PostOnly},
				{name: "by label no longer post only", label: "label", lookup: "private/get_open_orders_by_label", method: "private/edit", lookupPostOnly: true, reply: goodTillCancel[0], exp: order.GoodTillCancel},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					lookedUp := orderJSON(perpetual, goodTillCancel[0], tc.lookupPostOnly, false)
					var (
						mu      sync.Mutex
						methods []string
					)
					ex := newWrapperServerExchange(t, func(method string, _ json.RawMessage) string {
						mu.Lock()
						defer mu.Unlock()
						methods = append(methods, method)
						switch method {
						case "private/get_order_state":
							return `{"jsonrpc":"2.0","result":` + lookedUp + `}`
						case "private/get_open_orders_by_label":
							return `{"jsonrpc":"2.0","result":[` + lookedUp + `]}`
						}
						return `{"jsonrpc":"2.0","result":{"order":` + orderJSON(perpetual, tc.reply, tc.replyPostOnly, false) + `,"trades":[]}}`
					})
					resp, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: tc.orderID, ClientOrderID: tc.label, Pair: perpetual.pair, AssetType: perpetual.a, Price: perpetual.price})
					require.NoError(t, err, "ModifyOrder must not error")
					mu.Lock()
					defer mu.Unlock()
					require.Equal(t, []string{tc.lookup, tc.method}, methods, "ModifyOrder must look the order up for its amount, then edit it")
					assert.Equal(t, tc.exp, resp.TimeInForce, "ModifyOrder should return the time in force of the edit's reply rather than of the order it looked up")
				})
			}
		})
		// Deribit takes post_only on an edit of any order type but market
		t.Run("order type of the edit", func(t *testing.T) {
			t.Parallel()
			perpetual := instruments[0]
			for _, orderType := range []order.Type{order.UnknownType, order.Limit, order.StopLimit} {
				t.Run(orderType.String(), func(t *testing.T) {
					t.Parallel()
					var (
						mu   sync.Mutex
						sent []json.RawMessage
					)
					ex := newWrapperServerExchange(t, func(_ string, params json.RawMessage) string {
						mu.Lock()
						defer mu.Unlock()
						sent = append(sent, params)
						return `{"jsonrpc":"2.0","result":{"order":` + orderJSON(perpetual, goodTillCancel[1], true, true) + `,"trades":[]}}`
					})
					m := &order.Modify{OrderID: "1", Type: orderType, Pair: perpetual.pair, AssetType: perpetual.a, Amount: perpetual.amount, Price: perpetual.price, TimeInForce: order.PostOnly}
					_, err := ex.ModifyOrder(t.Context(), m)
					require.NoErrorf(t, err, "ModifyOrder must not error for a post only edit of a %s order", orderType)
					mu.Lock()
					defer mu.Unlock()
					require.Lenf(t, sent, 1, "ModifyOrder must send one edit of a %s order", orderType)
					assert.JSONEqf(t, editParams("private/edit", perpetual, perpetual.price, true), string(sent[0]), "ModifyOrder should send post_only and reject_post_only for a post only edit of a %s order", orderType)
				})
			}
		})
		t.Run("time in force of the reply", func(t *testing.T) {
			t.Parallel()
			perpetual := instruments[0]
			for _, tc := range []struct {
				name                     string
				timeInForce              string
				postOnly, rejectPostOnly bool
				filled                   bool
				exp                      order.TimeInForce
			}{
				{name: "good till cancel", timeInForce: "good_til_cancelled", exp: order.GoodTillCancel},
				{name: "good till day", timeInForce: "good_til_day", exp: order.GoodTillDay},
				{name: "fill or kill", timeInForce: "fill_or_kill", exp: order.FillOrKill},
				{name: "immediate or cancel", timeInForce: "immediate_or_cancel", exp: order.ImmediateOrCancel},
				{name: "post only", timeInForce: "good_til_cancelled", postOnly: true, exp: order.GoodTillCancel | order.PostOnly},
				{name: "post only in reject mode", timeInForce: "good_til_cancelled", postOnly: true, rejectPostOnly: true, exp: order.GoodTillCancel | order.PostOnly},
				// Deribit can fill an edited order at once, and the reply still gives its time in force
				{name: "filled by the edit", timeInForce: "good_til_cancelled", filled: true, exp: order.GoodTillCancel},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					reply := orderJSON(perpetual, restingOrder{timeInForce: tc.timeInForce}, tc.postOnly, tc.rejectPostOnly)
					if tc.filled {
						reply = strings.NewReplacer(`"order_state":"open"`, `"order_state":"filled"`, `"filled_amount":0`, `"filled_amount":`+strconv.FormatFloat(perpetual.amount, 'f', -1, 64)).Replace(reply)
					}
					ex := newWrapperServerExchange(t, func(string, json.RawMessage) string {
						return `{"jsonrpc":"2.0","result":{"order":` + reply + `,"trades":[]}}`
					})
					resp, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "1", Pair: perpetual.pair, AssetType: perpetual.a, Amount: perpetual.amount, Price: perpetual.price})
					require.NoError(t, err, "ModifyOrder must not error")
					assert.Equal(t, tc.exp, resp.TimeInForce, "ModifyOrder should return each time in force Deribit reports for an order")
				})
			}
		})
	})

	ethPair := currency.NewPairWithDelimiter("ETH", perpString, currency.DashDelimiter)
	labelled, err := currency.NewPairFromString(mockWrapperLabelInstrument)
	require.NoError(t, err, "NewPairFromString must not error")

	t.Run("an order Deribit does not know", func(t *testing.T) {
		t.Parallel()
		pair := wrapperTestPair(t, asset.Futures)
		for _, tc := range []struct {
			name   string
			modify order.Modify
			// answer is Deribit's answer to sent, the only request ModifyOrder should send
			answer string
			sent   string
			err    error
		}{
			{name: "by order ID with an amount", modify: order.Modify{OrderID: "1", Pair: pair, AssetType: asset.Futures, Amount: liveTradingOrderAmount, Price: 1000}, answer: orderNotFoundReply, sent: `private/edit {"order_id":"1","amount":10,"price":1000}`},
			{name: "by order ID without an amount", modify: order.Modify{OrderID: "1", Pair: pair, AssetType: asset.Futures, Price: 1000}, answer: orderNotFoundReply, sent: `private/get_order_state {"order_id":"1"}`},
			{name: "by label with an amount", modify: order.Modify{ClientOrderID: liveForeignName, Pair: pair, AssetType: asset.Futures, Amount: liveTradingOrderAmount, Price: 1000}, answer: orderNotFoundReply, sent: `private/edit_by_label {"label":"` + liveForeignName + `","instrument_name":"BTC-PERPETUAL","amount":10,"price":1000}`},
			// Deribit's documentation gives the label's open orders as its answer, so a label no order has is taken to find
			// none rather than be refused; this has not been checked against Deribit itself
			{name: "by label without an amount", modify: order.Modify{ClientOrderID: liveForeignName, Pair: pair, AssetType: asset.Futures, Price: 1000}, answer: `{"jsonrpc":"2.0","result":[]}`, sent: `private/get_open_orders_by_label {"currency":"BTC","label":"` + liveForeignName + `"}`, err: errOrderLabelNotUnique},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
				ex, sent := newUnknownOrderExchange(t, func(string) string { return tc.answer })
				resp, err := ex.ModifyOrder(t.Context(), &tc.modify)
				if tc.err != nil {
					require.ErrorIs(t, err, tc.err, "ModifyOrder must find no order to edit")
				} else {
					requireOrderNotFound(t, err, "ModifyOrder")
				}
				assert.Nil(t, resp, "ModifyOrder should return no modification when it edits no order")
				if mockTests {
					assert.Equal(t, []string{tc.sent}, sent(), "ModifyOrder should send nothing after Deribit finds no order")
				}
			})
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, sent := newRecordedReplyExchange(t)
		futuresPair := wrapperTestPair(t, asset.Futures)
		resp, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: mockWrapperEditOrderID, Pair: futuresPair, AssetType: asset.Futures, Amount: 4, Price: 222})
		require.NoError(t, err, "ModifyOrder must not error")
		exp := &order.ModifyResponse{
			Exchange:        ex.Name,
			OrderID:         "94166",
			ClientOrderID:   "i_love_deribit",
			Pair:            futuresPair,
			Type:            order.Limit,
			Side:            order.Buy,
			Status:          order.Open,
			AssetType:       asset.Futures,
			TimeInForce:     order.GoodTillCancel,
			Price:           50111,
			Amount:          150,
			RemainingAmount: 150,
			Date:            time.UnixMilli(1616155547764),
			LastUpdated:     time.UnixMilli(1616155550773),
		}
		assert.Equal(t, exp, resp, "ModifyOrder should return the edited order")
		editByID := `private/edit {"order_id":"438994","amount":4,"price":222}`
		assert.Equal(t, []string{editByID}, sent(), "ModifyOrder should send one edit of the order with the amount given")

		// The recorded replies answer every edit with Deribit's documented example, a BTC-PERPETUAL order
		resp, err = ex.ModifyOrder(t.Context(), &order.Modify{OrderID: mockWrapperStateOrderID, Pair: ethPair, AssetType: asset.Futures, Price: 118.94, TimeInForce: order.PostOnly})
		require.NoError(t, err, "ModifyOrder must keep the amount of an order edited without one")
		assert.Equal(t, exp, resp, "ModifyOrder should return the order edited without an amount")
		stateLookup := `private/get_order_state {"order_id":"ETH-331562"}`
		editWithoutAmount := `private/edit {"order_id":"ETH-331562","amount":37,"price":118.94,"post_only":true,"reject_post_only":true}`
		assert.Equal(t, []string{editByID, stateLookup, editWithoutAmount}, sent(), "ModifyOrder should look up the order's amount once and edit the order with it")
		resp, err = ex.ModifyOrder(t.Context(), &order.Modify{ClientOrderID: mockWrapperLabel, Pair: labelled, AssetType: asset.Options, Price: 0.003})
		require.NoError(t, err, "ModifyOrder must edit an order by its label")
		assert.Equal(t, exp, resp, "ModifyOrder should return the order edited by its label")
		labelLookup := `private/get_open_orders_by_label {"currency":"BTC","label":"fooBar"}`
		editLabelled := `private/edit {"order_id":"146062","amount":10,"price":0.003}`
		assert.Equal(t, []string{editByID, stateLookup, editWithoutAmount, labelLookup, editLabelled}, sent(), "ModifyOrder should look up the labelled order once and edit it by its ID with its amount")
	})

	t.Run("an order found by its label", func(t *testing.T) {
		t.Parallel()
		lookup := `private/get_open_orders_by_label {"currency":"BTC","label":"gct"}`
		for _, tc := range []struct {
			name     string
			labelled string
			sent     []string
			err      error
			errText  string
		}{
			{
				name:     "among the label's orders of other instruments",
				labelled: `{"jsonrpc":"2.0","result":[{"order_id":"2","label":"gct","instrument_name":"BTC-15FEB19-3250-P","amount":40},{"order_id":"1","label":"gct","instrument_name":"BTC-PERPETUAL","amount":30},{"order_id":"3","label":"gct","instrument_name":"BTC-27NOV26","amount":50}]}`,
				sent:     []string{lookup, `private/edit {"order_id":"1","amount":30,"price":1000}`},
			},
			{
				name:     "when the label's only order is of another instrument",
				labelled: `{"jsonrpc":"2.0","result":[{"order_id":"2","label":"gct","instrument_name":"BTC-15FEB19-3250-P","amount":40}]}`,
				sent:     []string{lookup},
				err:      errOrderLabelNotUnique,
				errText:  `label does not identify one open order: 0 orders labelled "gct" in BTC-PERPETUAL`,
			},
			{
				name:     "when two of the instrument's orders carry the label",
				labelled: `{"jsonrpc":"2.0","result":[{"order_id":"1","label":"gct","instrument_name":"BTC-PERPETUAL","amount":30},{"order_id":"4","label":"gct","instrument_name":"BTC-PERPETUAL","amount":20}]}`,
				sent:     []string{lookup},
				err:      errOrderLabelNotUnique,
				errText:  `label does not identify one open order: 2 orders labelled "gct" in BTC-PERPETUAL`,
			},
			{
				name:     "when Deribit refuses the lookup",
				labelled: `{"jsonrpc":"2.0","error":{"code":13009,"message":"unauthorized"}}`,
				sent:     []string{lookup},
				err:      request.ErrAuthRequestFailed,
				errText:  "authenticated request failed: code 13009: unauthorized",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, sent := newRequestListingExchange(t, func(method string, _ json.RawMessage) string {
					if method == "private/get_open_orders_by_label" {
						return tc.labelled
					}
					return `{"jsonrpc":"2.0","result":{"order":{"order_id":"1","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","label":"gct","direction":"buy","amount":30,"price":1000},"trades":[]}}`
				})
				resp, err := ex.ModifyOrder(t.Context(), &order.Modify{ClientOrderID: "gct", Pair: wrapperTestPair(t, asset.Futures), AssetType: asset.Futures, Price: 1000})
				if tc.err != nil {
					assert.ErrorIsf(t, err, tc.err, "ModifyOrder should return the error expected %s", tc.name)
					assert.EqualErrorf(t, err, tc.errText, "ModifyOrder should return that error alone %s", tc.name)
					assert.Nil(t, resp, "ModifyOrder should return no modification when it edits no order")
				} else {
					require.NoError(t, err, "ModifyOrder must not error")
					assert.Equal(t, "1", resp.OrderID, "ModifyOrder should return the edited order")
				}
				assert.Equalf(t, tc.sent, sent(), "ModifyOrder should send the requests expected %s", tc.name)
			})
		}
	})

	// The order looked up for its amount fills before the edit arrives, and a smaller one opens under its label
	t.Run("a label another order takes before the edit", func(t *testing.T) {
		t.Parallel()
		m := &order.Modify{ClientOrderID: "gct", Pair: wrapperTestPair(t, asset.Futures), AssetType: asset.Futures, Price: 1000}
		answers := map[string]string{
			"private/get_open_orders_by_label": `{"jsonrpc":"2.0","result":[{"order_id":"1","label":"gct","instrument_name":"BTC-PERPETUAL","amount":30}]}`,
			"private/edit":                     `{"jsonrpc":"2.0","error":{"code":11044,"message":"not_open_order"}}`,
			"private/edit_by_label":            `{"jsonrpc":"2.0","result":{"order":{"order_id":"2","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","label":"gct","direction":"sell","amount":30,"price":1000},"trades":[]}}`,
		}
		const edit = `{"order_id":"1","amount":30,"price":1000}`
		t.Run("over REST", func(t *testing.T) {
			t.Parallel()
			ex, sent := newRequestListingExchange(t, func(method string, _ json.RawMessage) string { return answers[method] })
			resp, err := ex.ModifyOrder(t.Context(), m)
			require.ErrorContains(t, err, "not_open_order", "ModifyOrder must return Deribit's error for the order it looked up")
			assert.Nil(t, resp, "ModifyOrder should return no modification with an error")
			assert.Equal(t, []string{`private/get_open_orders_by_label {"currency":"BTC","label":"gct"}`, `private/edit ` + edit}, sent(), "ModifyOrder should edit only the order it looked up")
		})
		t.Run("over the websocket", func(t *testing.T) {
			t.Parallel()
			if !mockTests {
				t.Skip("the mock websocket answers for the two orders in mock mode")
			}
			ex, venue := newWebsocketTestExchange(t)
			for method, answer := range answers {
				venue.answerNext(method, answer)
			}
			resp, err := ex.ModifyOrder(t.Context(), m)
			require.ErrorContains(t, err, "not_open_order", "ModifyOrder must return Deribit's error for the order it looked up over the websocket")
			assert.Nil(t, resp, "ModifyOrder should return no modification with an error over the websocket")
			edits := venue.received("private/edit")
			require.Len(t, edits, 1, "ModifyOrder must send one edit over the websocket")
			assert.JSONEq(t, edit, string(edits[0].Params), "ModifyOrder should edit the order it looked up over the websocket")
			assert.Empty(t, venue.received("private/edit_by_label"), "ModifyOrder should not edit by the label over the websocket")
		})
	})

	for name, amount := range map[string]float64{"with an amount": 10, "without an amount": 0} {
		t.Run("a label in an asset Deribit does not trade "+name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string { return `{"jsonrpc":"2.0","result":[]}` })
			resp, err := ex.ModifyOrder(t.Context(), &order.Modify{ClientOrderID: "gct", Pair: wrapperTestPair(t, asset.Futures), AssetType: asset.Margin, Amount: amount, Price: 1000})
			assert.ErrorIsf(t, err, asset.ErrNotSupported, "ModifyOrder should reject the asset %s", name)
			assert.Nilf(t, resp, "ModifyOrder should return no modification %s", name)
			assert.Empty(t, sent(), "ModifyOrder should send nothing for an asset Deribit does not trade")
		})
	}
	t.Run("an edited order in a state Deribit does not document", func(t *testing.T) {
		t.Parallel()
		ex := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":{"order":{"order_id":"17","order_state":"lost","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":10,"price":1000},"trades":[]}}`)
		resp, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "17", Pair: wrapperTestPair(t, asset.Futures), AssetType: asset.Futures, Amount: 10, Price: 1000})
		assert.ErrorIs(t, err, errUnsupportedOrderStatus, "ModifyOrder should reject an order state it does not know")
		assert.Nil(t, resp, "ModifyOrder should return no modification with an error")
	})

	twoOrders := `{"jsonrpc":"2.0","result":[{"order_id":"1","label":"fooBar","instrument_name":"BTC-15FEB19-3250-P","amount":10},{"order_id":"2","label":"fooBar","instrument_name":"BTC-15FEB19-3250-P","amount":10}]}`
	_, err = newResponseServerExchange(t, twoOrders).ModifyOrder(t.Context(), &order.Modify{ClientOrderID: mockWrapperLabel, Pair: labelled, AssetType: asset.Options, Price: 0.003})
	assert.ErrorIs(t, err, errOrderLabelNotUnique, "ModifyOrder should reject a label several orders share")
	t.Run("an order ID with another pair and asset", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			instrument string
			pair       currency.Pair
			a          asset.Item
		}{
			{instrument: "BTC-PERPETUAL", pair: currency.NewPairWithDelimiter("BTC", perpString, currency.DashDelimiter), a: asset.Futures},
			{instrument: "BTC-15FEB19-3250-P", pair: currency.NewPairWithDelimiter("BTC", "15FEB19-3250-P", currency.DashDelimiter), a: asset.Options},
			{instrument: "BTC_USDC", pair: currency.NewPairWithDelimiter("BTC", "USDC", currency.UnderscoreDelimiter), a: asset.Spot},
		} {
			// Each asset is named with another pair, the order's own asset too, and each edit is made with and without an amount
			for _, a := range []asset.Item{asset.Spot, asset.Futures, asset.Options, asset.FutureCombo, asset.Margin} {
				for _, edit := range []struct {
					name   string
					amount float64
				}{{name: "with an amount", amount: 10}, {name: "without an amount"}} {
					t.Run(tc.instrument+" named "+a.String()+" "+edit.name, func(t *testing.T) {
						t.Parallel()
						edited := `{"order_id":"1","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"` + tc.instrument + `","direction":"buy","amount":10,"price":30100}`
						ex := newWrapperServerExchange(t, func(method string, _ json.RawMessage) string {
							if method == "private/get_order_state" {
								return `{"jsonrpc":"2.0","result":` + edited + `}`
							}
							return `{"jsonrpc":"2.0","result":{"order":` + edited + `,"trades":[]}}`
						})
						resp, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "1", Pair: ethPair, AssetType: a, Amount: edit.amount, Price: 30100})
						require.NoErrorf(t, err, "ModifyOrder must not error for an order ID of %s named with the asset %s", tc.instrument, a)
						assert.Equalf(t, tc.pair, resp.Pair, "ModifyOrder should return %s's pair when named with the asset %s", tc.instrument, a)
						assert.Equalf(t, tc.a, resp.AssetType, "ModifyOrder should return %s's asset when named with the asset %s", tc.instrument, a)
					})
				}
			}
		}
	})

	for _, pair := range linearPerpetualPairs {
		t.Run("a linear perpetual of base "+pair.Base.String(), func(t *testing.T) {
			t.Parallel()
			ex := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":{"order":`+openOrClosedOrder("19", "BTC_USDC-PERPETUAL", "open")+`,"trades":[]}}`)
			resp, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "19", Pair: pair, AssetType: asset.Futures, Amount: 0.02, Price: 48000})
			require.NoError(t, err, "ModifyOrder must not error for a linear perpetual")
			assert.Equal(t, pair, resp.Pair, "ModifyOrder should return the order under the pair given for its instrument")
		})
	}
	t.Run("a pair that names the order's instrument with another asset", func(t *testing.T) {
		t.Parallel()
		ex := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":{"order":`+openOrClosedOrder("19", "BTC-FS-25DEC26_PERP", "open")+`,"trades":[]}}`)
		resp, err := ex.ModifyOrder(t.Context(), &order.Modify{OrderID: "19", Pair: currency.NewPairWithDelimiter("BTC-FS-25DEC26", "PERP", currency.UnderscoreDelimiter), AssetType: asset.Spot, Amount: 0.02, Price: 48000})
		require.NoError(t, err, "ModifyOrder must not error for an order ID named with another asset")
		assert.Equal(t, currency.NewPairWithDelimiter("BTC", "FS-25DEC26_PERP", currency.DashDelimiter), resp.Pair, "ModifyOrder should return a pair that names the instrument with the asset it returns")
	})

	t.Run("an edit's trigger price and fill", func(t *testing.T) {
		t.Parallel()
		// The replies give a trigger price other than the one sent, an average price other than the limit price and every
		// other field Deribit documents, among them the ID of the stop that placed the order, so each row shows which
		// ModifyOrder returns
		const (
			untriggered  = `"order_type":"stop_limit","order_state":"untriggered","trigger_price":8910,"filled_amount":0`
			omitsTrigger = `"order_type":"stop_limit","order_state":"untriggered","filled_amount":0`
			zeroTrigger  = `"order_type":"stop_limit","order_state":"untriggered","trigger_price":0,"filled_amount":0`
			takeProfit   = `"order_type":"take_limit","order_state":"untriggered","filled_amount":0`
			triggered    = `"order_type":"stop_limit","order_state":"open","trigger_price":8910,"filled_amount":0`
			partlyFilled = `"order_type":"limit","order_state":"open","filled_amount":40,"average_price":8950`
			unfilled     = `"order_type":"limit","order_state":"open","filled_amount":0`
		)
		const spacedLabel = " GCT Order 1 "
		lookupByLabel := `private/get_open_orders_by_label {"currency":"BTC","label":"` + mockWrapperLabel + `"}`
		editByLabel := `private/edit_by_label {"label":"` + mockWrapperLabel + `","instrument_name":"BTC-PERPETUAL","amount":100,"price":9000`
		for _, tc := range []struct {
			name   string
			modify order.Modify
			// reply is the rest of the order Deribit returns from a lookup or an edit
			reply                    string
			sent                     []string
			expType                  order.Type
			expStatus                order.Status
			expTrigger, expRemaining float64
		}{
			{name: "a stop limit order's trigger price", modify: order.Modify{OrderID: "17", Amount: 100, Price: 9000, TriggerPrice: 8900}, reply: untriggered, sent: []string{`private/edit {"order_id":"17","amount":100,"price":9000,"trigger_price":8900}`}, expType: order.StopLimit, expStatus: order.Pending, expTrigger: 8910, expRemaining: 100},
			{name: "a stop limit order's trigger price, by label", modify: order.Modify{ClientOrderID: mockWrapperLabel, Amount: 100, Price: 9000, TriggerPrice: 8900}, reply: untriggered, sent: []string{editByLabel + `,"trigger_price":8900}`}, expType: order.StopLimit, expStatus: order.Pending, expTrigger: 8910, expRemaining: 100},
			{name: "a stop limit order's trigger price, which the reply leaves out", modify: order.Modify{OrderID: "17", Amount: 100, Price: 9000, TriggerPrice: 8900}, reply: omitsTrigger, sent: []string{`private/edit {"order_id":"17","amount":100,"price":9000,"trigger_price":8900}`}, expType: order.StopLimit, expStatus: order.Pending, expTrigger: 8900, expRemaining: 100},
			{name: "a stop limit order's trigger price, which the reply gives as zero", modify: order.Modify{OrderID: "17", Amount: 100, Price: 9000, TriggerPrice: 8900}, reply: zeroTrigger, sent: []string{`private/edit {"order_id":"17","amount":100,"price":9000,"trigger_price":8900}`}, expType: order.StopLimit, expStatus: order.Pending, expTrigger: 8900, expRemaining: 100},
			{name: "a stop limit order's trigger price, which the reply gives as lower", modify: order.Modify{OrderID: "17", Amount: 100, Price: 9000, TriggerPrice: 8920}, reply: untriggered, sent: []string{`private/edit {"order_id":"17","amount":100,"price":9000,"trigger_price":8920}`}, expType: order.StopLimit, expStatus: order.Pending, expTrigger: 8910, expRemaining: 100},
			{name: "a take profit limit order's trigger price, which the reply leaves out", modify: order.Modify{OrderID: "17", Amount: 100, Price: 9000, TriggerPrice: 8900}, reply: takeProfit, sent: []string{`private/edit {"order_id":"17","amount":100,"price":9000,"trigger_price":8900}`}, expType: order.TakeProfitLimit, expStatus: order.Pending, expTrigger: 8900, expRemaining: 100},
			{name: "a stop limit order that has triggered", modify: order.Modify{OrderID: "17", Amount: 100, Price: 9000}, reply: triggered, sent: []string{`private/edit {"order_id":"17","amount":100,"price":9000}`}, expType: order.StopLimit, expStatus: order.Open, expTrigger: 8910, expRemaining: 100},
			{name: "a partly filled order", modify: order.Modify{OrderID: "17", Amount: 100, Price: 9000}, reply: partlyFilled, sent: []string{`private/edit {"order_id":"17","amount":100,"price":9000}`}, expType: order.Limit, expStatus: order.PartiallyFilled, expRemaining: 60},
			{name: "a partly filled order's amount, looked up by its ID", modify: order.Modify{OrderID: "17", Price: 9000}, reply: partlyFilled, sent: []string{`private/get_order_state {"order_id":"17"}`, `private/edit {"order_id":"17","amount":100,"price":9000}`}, expType: order.Limit, expStatus: order.PartiallyFilled, expRemaining: 60},
			{name: "a partly filled order's amount, looked up by its ID beside its label", modify: order.Modify{OrderID: "17", ClientOrderID: mockWrapperLabel, Price: 9000}, reply: partlyFilled, sent: []string{`private/get_order_state {"order_id":"17"}`, `private/edit {"order_id":"17","amount":100,"price":9000}`}, expType: order.Limit, expStatus: order.PartiallyFilled, expRemaining: 60},
			{name: "an order a stop placed, edited naming another type, side and client order ID", modify: order.Modify{OrderID: "17", Type: order.Market, Side: order.Sell, NewClientOrderID: "amended", Amount: 100, Price: 9000}, reply: unfilled, sent: []string{`private/edit {"order_id":"17","amount":100,"price":9000}`}, expType: order.Limit, expStatus: order.Open, expRemaining: 100},
			{name: "a labelled order edited naming another type, side and client order ID", modify: order.Modify{ClientOrderID: mockWrapperLabel, Type: order.Market, Side: order.Sell, NewClientOrderID: "amended", Amount: 100, Price: 9000}, reply: unfilled, sent: []string{editByLabel + `}`}, expType: order.Limit, expStatus: order.Open, expRemaining: 100},
			{name: "a stop limit order's trigger price alone, its amount looked up by its ID", modify: order.Modify{OrderID: "17", TriggerPrice: 8900}, reply: untriggered, sent: []string{`private/get_order_state {"order_id":"17"}`, `private/edit {"order_id":"17","amount":100,"trigger_price":8900}`}, expType: order.StopLimit, expStatus: order.Pending, expTrigger: 8910, expRemaining: 100},
			{name: "a stop limit order's trigger price alone, its amount looked up by its label", modify: order.Modify{ClientOrderID: mockWrapperLabel, TriggerPrice: 8900}, reply: untriggered, sent: []string{lookupByLabel, `private/edit {"order_id":"17","amount":100,"trigger_price":8900}`}, expType: order.StopLimit, expStatus: order.Pending, expTrigger: 8910, expRemaining: 100},
			{name: "a stop limit order's price and trigger price, its amount looked up by its label", modify: order.Modify{ClientOrderID: mockWrapperLabel, Price: 9000, TriggerPrice: 8900}, reply: untriggered, sent: []string{lookupByLabel, `private/edit {"order_id":"17","amount":100,"price":9000,"trigger_price":8900}`}, expType: order.StopLimit, expStatus: order.Pending, expTrigger: 8910, expRemaining: 100},
			{name: "a labelled order edited naming an exchange, type, side and client order ID, its amount looked up", modify: order.Modify{Exchange: "another", ClientOrderID: mockWrapperLabel, Type: order.Market, Side: order.Sell, NewClientOrderID: "amended", Price: 9000}, reply: unfilled, sent: []string{lookupByLabel, `private/edit {"order_id":"17","amount":100,"price":9000}`}, expType: order.Limit, expStatus: order.Open, expRemaining: 100},
			{name: "a partly filled order's amount, looked up by its label", modify: order.Modify{ClientOrderID: mockWrapperLabel, Price: 9000}, reply: partlyFilled, sent: []string{lookupByLabel, `private/edit {"order_id":"17","amount":100,"price":9000}`}, expType: order.Limit, expStatus: order.PartiallyFilled, expRemaining: 60},
			{name: "a label with spaces around it", modify: order.Modify{ClientOrderID: spacedLabel, Price: 9000}, reply: unfilled, sent: []string{strings.Replace(lookupByLabel, mockWrapperLabel, spacedLabel, 1), `private/edit {"order_id":"17","amount":100,"price":9000}`}, expType: order.Limit, expStatus: order.Open, expRemaining: 100},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				// A stop waiting on its trigger says so in triggered as well as in its state
				fields := strings.Replace(mockOtherOrderFields, `"triggered":true`, `"triggered":`+strconv.FormatBool(tc.expStatus != order.Pending), 1)
				label := cmp.Or(tc.modify.ClientOrderID, mockWrapperLabel)
				detail := `{"order_id":"17","instrument_name":"BTC-PERPETUAL","label":"` + label + `","direction":"buy","time_in_force":"good_til_cancelled","post_only":false,"amount":100,"price":9000,"creation_timestamp":1797811200000,"last_update_timestamp":1797811260000,` + fields + `,` + tc.reply + `}`
				ex, sent := newRequestListingExchange(t, func(method string, _ json.RawMessage) string {
					switch method {
					case "private/get_order_state":
						return `{"jsonrpc":"2.0","result":` + detail + `}`
					case "private/get_open_orders_by_label":
						return `{"jsonrpc":"2.0","result":[` + detail + `]}`
					}
					return `{"jsonrpc":"2.0","result":{"order":` + detail + `,"trades":[]}}`
				})
				m := tc.modify
				m.Pair = wrapperTestPair(t, asset.Futures)
				m.AssetType = asset.Futures
				given := m
				resp, err := ex.ModifyOrder(t.Context(), &m)
				require.NoError(t, err, "ModifyOrder must not error")
				assert.Equalf(t, tc.sent, sent(), "ModifyOrder should send the requests expected for %s", tc.name)
				assert.Equal(t, given, m, "ModifyOrder should leave the modification as it was given")
				exp := &order.ModifyResponse{
					Exchange:        ex.Name,
					OrderID:         "17",
					ClientOrderID:   label,
					Pair:            m.Pair,
					Type:            tc.expType,
					Side:            order.Buy,
					Status:          tc.expStatus,
					AssetType:       asset.Futures,
					TimeInForce:     order.GoodTillCancel,
					Price:           9000,
					Amount:          100,
					TriggerPrice:    tc.expTrigger,
					RemainingAmount: tc.expRemaining,
					Date:            time.UnixMilli(1797811200000),
					LastUpdated:     time.UnixMilli(1797811260000),
				}
				assert.Equal(t, exp, resp, "ModifyOrder should return the edited order as Deribit returns it")
			})
		}
	})

	t.Run("a spot order's trigger price, which the reply leaves out", func(t *testing.T) {
		t.Parallel()
		for name, tc := range map[string]struct {
			modify order.Modify
			sent   string
		}{
			"by order ID": {modify: order.Modify{OrderID: "ETH_USDT-SLIB-3"}, sent: `private/edit {"order_id":"ETH_USDT-SLIB-3","amount":1,"price":1455.5,"trigger_price":1450.25}`},
			"by label":    {modify: order.Modify{ClientOrderID: mockWrapperLabel}, sent: `private/edit_by_label {"label":"` + mockWrapperLabel + `","instrument_name":"ETH_USDT","amount":1,"price":1455.5,"trigger_price":1450.25}`},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
					return `{"jsonrpc":"2.0","result":{"trades":[],"order":{"instrument_name":"ETH_USDT","order_id":"ETH_USDT-SLIB-3","label":"` + mockWrapperLabel + `","direction":"buy","order_type":"stop_limit","order_state":"untriggered","triggered":false,"trigger":"last_price","time_in_force":"good_til_cancelled","post_only":false,"amount":1,"filled_amount":0,"price":1455.5,"creation_timestamp":1797811600000,"last_update_timestamp":1797811660000}}}`
				})
				m := tc.modify
				m.Pair, m.AssetType, m.Amount, m.Price, m.TriggerPrice = currency.NewPair(currency.ETH, currency.USDT), asset.Spot, 1, 1455.5, 1450.25
				resp, err := ex.ModifyOrder(t.Context(), &m)
				require.NoError(t, err, "ModifyOrder must not error")
				assert.Equal(t, []string{tc.sent}, sent(), "ModifyOrder should send one edit of the order")
				assert.Equal(t, 1450.25, resp.TriggerPrice, "ModifyOrder should return the trigger price it sent")
			})
		}
	})

	t.Run("a fraction left and a negative price", func(t *testing.T) {
		t.Parallel()
		call := currency.NewPairWithDelimiter("BTC", "25DEC26-45000-C", currency.DashDelimiter)
		spread := currency.NewPairWithDelimiter("ETH", "FS-25DEC26_PERP", currency.DashDelimiter)
		for _, tc := range []struct {
			name   string
			modify order.Modify
			sent   string
			reply  string
			exp    order.ModifyResponse
		}{
			{
				name: "an option order half filled", modify: order.Modify{Pair: call, AssetType: asset.Options, Amount: 1, Price: 0.04}, sent: `private/edit {"order_id":"17","amount":1,"price":0.04}`,
				reply: `"instrument_name":"BTC-25DEC26-45000-C","amount":1,"filled_amount":0.5,"price":0.0405,"average_price":0.041`,
				exp:   order.ModifyResponse{Pair: call, AssetType: asset.Options, Status: order.PartiallyFilled, Amount: 1, Price: 0.0405, RemainingAmount: 0.5},
			},
			{
				name: "an option order of an amount with a fraction", modify: order.Modify{Pair: call, AssetType: asset.Options, Amount: 1.5, Price: 0.04}, sent: `private/edit {"order_id":"17","amount":1.5,"price":0.04}`,
				reply: `"instrument_name":"BTC-25DEC26-45000-C","amount":1.5,"filled_amount":0,"price":0.0405,"average_price":0`,
				exp:   order.ModifyResponse{Pair: call, AssetType: asset.Options, Status: order.Open, Amount: 1.5, Price: 0.0405, RemainingAmount: 1.5},
			},
			{
				name: "a futures spread order at a negative price", modify: order.Modify{Pair: spread, AssetType: asset.FutureCombo, Amount: 1000, Price: -6.5}, sent: `private/edit {"order_id":"17","amount":1000,"price":-6.5}`,
				reply: `"instrument_name":"ETH-FS-25DEC26_PERP","amount":1000,"filled_amount":0,"price":-6.45,"average_price":0`,
				exp:   order.ModifyResponse{Pair: spread, AssetType: asset.FutureCombo, Status: order.Open, Amount: 1000, Price: -6.45, RemainingAmount: 1000},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
					return `{"jsonrpc":"2.0","result":{"trades":[],"order":{"order_id":"17","label":"","direction":"sell","order_type":"limit","order_state":"open","time_in_force":"good_til_cancelled","post_only":false,"creation_timestamp":1797811200000,"last_update_timestamp":1797811260000,` + tc.reply + `}}}`
				})
				tc.modify.OrderID = "17"
				resp, err := ex.ModifyOrder(t.Context(), &tc.modify)
				require.NoError(t, err, "ModifyOrder must not error")
				assert.Equal(t, []string{tc.sent}, sent(), "ModifyOrder should send one edit of the order")
				tc.exp.Exchange, tc.exp.OrderID, tc.exp.Type, tc.exp.Side, tc.exp.TimeInForce = ex.Name, "17", order.Limit, order.Sell, order.GoodTillCancel
				tc.exp.Date, tc.exp.LastUpdated = time.UnixMilli(1797811200000), time.UnixMilli(1797811260000)
				assert.Equal(t, &tc.exp, resp, "ModifyOrder should return the edited order as Deribit returns it")
			})
		}
	})

	for _, tc := range []struct {
		a          asset.Item
		instrument string
		exp        currency.Code
	}{
		{a: asset.Futures, instrument: "SOL_USDC-PERPETUAL", exp: currency.USDC},
		{a: asset.Futures, instrument: "BTC_USDC-PERPETUAL", exp: currency.USDC},
		{a: asset.Options, instrument: "XRP_USDC-31OCT26-0d625-C", exp: currency.USDC},
		{a: asset.Futures, instrument: "BTC-PERPETUAL", exp: currency.BTC},
		{a: asset.OptionCombo, instrument: "ETH_USDC-PS-21OCT26-2420_2400", exp: currency.USDC},
		{a: asset.OptionCombo, instrument: "XRP_USDC-CS-30OCT26-2d3_2d4", exp: currency.USDC},
		{a: asset.FutureCombo, instrument: "BTC_USDC-FS-30OCT26_PERP", exp: currency.USDC},
		{a: asset.FutureCombo, instrument: "BTC-FS-27NOV26_PERP", exp: currency.BTC},
		{a: asset.Spot, instrument: "SOL_USDC", exp: currency.SOL},
	} {
		t.Run(tc.instrument, func(t *testing.T) {
			t.Parallel()
			ex, sent := newRequestListingExchange(t, func(method string, _ json.RawMessage) string {
				if method != "private/get_open_orders_by_label" {
					return `{"jsonrpc":"2.0","result":{"order":{"order_id":"1","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"` + tc.instrument + `","direction":"buy","amount":10,"price":0.003},"trades":[]}}`
				}
				return `{"jsonrpc":"2.0","result":[{"order_id":"1","instrument_name":"` + tc.instrument + `","amount":10}]}`
			})
			pair, err := currency.NewPairFromString(tc.instrument)
			require.NoErrorf(t, err, "NewPairFromString must not error for %s", tc.instrument)
			_, err = ex.ModifyOrder(t.Context(), &order.Modify{ClientOrderID: mockWrapperLabel, Pair: pair, AssetType: tc.a, Price: 0.003})
			assert.NoErrorf(t, err, "ModifyOrder should not error for %s", tc.instrument)
			lookup := `private/get_open_orders_by_label {"currency":"` + tc.exp.String() + `","label":"` + mockWrapperLabel + `"}`
			edit := `private/edit {"order_id":"1","amount":10,"price":0.003}`
			assert.Equalf(t, []string{lookup, edit}, sent(), "ModifyOrder should look up %s's labelled order once under %s, then edit it", tc.instrument, tc.exp)
		})
	}
}

func TestCancelOrder(t *testing.T) {
	t.Parallel()
	assert.ErrorIs(t, e.CancelOrder(t.Context(), &order.Cancel{}), order.ErrOrderIDNotSet, "CancelOrder should reject an order without an ID")

	t.Run("an order Deribit does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, sent := newUnknownOrderExchange(t, func(string) string { return orderNotFoundReply })
		err := ex.CancelOrder(t.Context(), &order.Cancel{OrderID: "1", Pair: wrapperTestPair(t, asset.Futures), AssetType: asset.Futures})
		requireOrderNotFound(t, err, "CancelOrder")
		if mockTests {
			assert.Equal(t, []string{`private/cancel {"order_id":"1"}`}, sent(), "CancelOrder should send one cancel of order ID 1")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, sent := newRecordedReplyExchange(t)
		assert.NoError(t, ex.CancelOrder(t.Context(), &order.Cancel{OrderID: mockWrapperCancelOrderID, AssetType: asset.Futures}), "CancelOrder should not error")
		assert.Equal(t, []string{`private/cancel {"order_id":"ETH-SLIS-12"}`}, sent(), "CancelOrder should send one cancel of the order")
	})

	t.Run("an order with a label as well", func(t *testing.T) {
		t.Parallel()
		ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
			return `{"jsonrpc":"2.0","result":{"order_id":"17","order_state":"cancelled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","label":"gct","direction":"buy","amount":100,"price":9000}}`
		})
		require.NoError(t, ex.CancelOrder(t.Context(), &order.Cancel{OrderID: "17", ClientOrderID: "gct", Pair: wrapperTestPair(t, asset.Futures), AssetType: asset.Futures}), "CancelOrder must not error")
		assert.Equal(t, []string{`private/cancel {"order_id":"17"}`}, sent(), "CancelOrder should cancel the order by its ID rather than its label")
	})

	t.Run("an order with a label alone", func(t *testing.T) {
		t.Parallel()
		ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
			return `{"jsonrpc":"2.0","result":0}`
		})
		err := ex.CancelOrder(t.Context(), &order.Cancel{ClientOrderID: "gct", Pair: wrapperTestPair(t, asset.Futures), AssetType: asset.Futures})
		assert.ErrorIs(t, err, order.ErrOrderIDNotSet, "CancelOrder should refuse an order named by its label alone")
		assert.Empty(t, sent(), "CancelOrder should send nothing for an order named by its label alone")
	})
}

func TestCancelBatchOrders(t *testing.T) {
	t.Parallel()
	ex := newWrapperServerExchange(t, func(method string, params json.RawMessage) string {
		assert.Failf(t, "CancelBatchOrders should send no request", "sent %s %s", method, params)
		return `{"jsonrpc":"2.0","result":{"order_id":"ETH-1","order_state":"cancelled"}}`
	})
	cancel := func(orderID string) order.Cancel {
		return order.Cancel{OrderID: orderID, Pair: currency.NewPairWithDelimiter("ETH", "PERPETUAL", "-"), AssetType: asset.Futures, Side: order.Buy, Type: order.Limit}
	}
	for name, cancels := range map[string][]order.Cancel{
		"nil":                         nil,
		"empty":                       {},
		"no order ID":                 {{}},
		"client order ID alone":       {{ClientOrderID: "label-1"}},
		"order ID alone":              {{OrderID: "known"}},
		"order and one without an ID": {{OrderID: "known"}, {}},
		"two order IDs":               {{OrderID: "known"}, {OrderID: "unknown"}},
		"one order":                   {cancel("ETH-1")},
		"two orders":                  {cancel("ETH-1"), cancel("ETH-2")},
		"three orders":                {cancel("ETH-1"), cancel("ETH-2"), cancel("ETH-3")},
		"the same order twice":        {cancel("ETH-1"), cancel("ETH-1")},
		"one spot order":              {{OrderID: "ETH_USDC-1", Pair: currency.NewPair(currency.ETH, currency.USDC), AssetType: asset.Spot, Side: order.Buy, Type: order.Limit}},
		"one option order":            {{OrderID: "ETH-4", Pair: currency.NewPairWithDelimiter("ETH", "27MAR26-2000-C", "-"), AssetType: asset.Options, Side: order.Sell, Type: order.Limit}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			resp, err := ex.CancelBatchOrders(t.Context(), cancels)
			assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "CancelBatchOrders should refuse a batch, as Deribit cancels no list of order IDs")
			assert.Nil(t, resp, "CancelBatchOrders should return no response")
		})
	}

	t.Run("authenticated websocket", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the mock websocket venue is checked in mock mode")
		}
		ws, venue := newWebsocketTestExchange(t)
		require.True(t, ws.websocketForWrapper(true), "websocketForWrapper must send private requests over the authenticated mock websocket")
		requests := venue.requestCount()
		resp, err := ws.CancelBatchOrders(t.Context(), []order.Cancel{cancel("ETH-1"), cancel("ETH-2")})
		assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "CancelBatchOrders should refuse a batch over the websocket too")
		assert.Nil(t, resp, "CancelBatchOrders should return no response")
		assert.Empty(t, venue.received("private/cancel"), "CancelBatchOrders should send no cancel over the websocket")
		assert.Equal(t, requests, venue.requestCount(), "CancelBatchOrders should send no request over the websocket")
	})
}

func TestCancelAllOrders(t *testing.T) {
	t.Parallel()
	_, err := e.CancelAllOrders(t.Context(), nil)
	assert.ErrorIs(t, err, order.ErrCancelOrderIsNil, "CancelAllOrders should reject a nil cancellation")
	_, err = e.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Futures, Type: order.Market})
	assert.ErrorIs(t, err, order.ErrUnsupportedOrderType, "CancelAllOrders should reject market orders, which never rest")
	// Deribit cancels a pair's or an asset's orders on both sides together, so naming one side sends nothing, whatever the
	// type or asset cancelled
	for _, tc := range []struct {
		side      order.Side
		orderType order.Type
	}{
		{order.Buy, order.Limit},
		{order.Sell, order.Limit},
		{order.Bid, order.Limit},
		{order.Ask, order.Limit},
		{order.Long, order.Limit},
		{order.Short, order.Limit},
		{order.ClosePosition, order.Limit},
		{order.Buy, order.UnknownType},
		{order.Buy, order.AnyType},
		{order.Buy, order.Stop},
		{order.Buy, order.TrailingStop},
	} {
		for name, pair := range map[string]currency.Pair{"a pair": wrapperTestPair(t, asset.Futures), "no pair": currency.EMPTYPAIR} {
			t.Run("side "+tc.side.String()+" type "+tc.orderType.String()+" with "+name, func(t *testing.T) {
				t.Parallel()
				var requests atomic.Int64
				ex := newWrapperServerExchange(t, func(string, json.RawMessage) string {
					requests.Add(1)
					return `{"jsonrpc":"2.0","result":0}`
				})
				_, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Pair: pair, AssetType: asset.Futures, Type: tc.orderType, Side: tc.side})
				assert.ErrorIsf(t, err, common.ErrFunctionNotSupported, "CancelAllOrders should reject cancelling the %s %s orders of %s alone", tc.side, tc.orderType, name)
				assert.Zerof(t, requests.Load(), "CancelAllOrders should send nothing for the %s %s orders of %s", tc.side, tc.orderType, name)
			})
		}
	}
	filters := []struct {
		filter      string
		side        order.Side
		timeInForce order.TimeInForce
		marginType  margin.Type
		err         error
	}{
		{filter: "side buy", side: order.Buy, err: common.ErrFunctionNotSupported},
		{filter: "side sell", side: order.Sell, err: common.ErrFunctionNotSupported},
		{filter: "good till cancel", timeInForce: order.GoodTillCancel, err: common.ErrFunctionNotSupported},
		{filter: "post only", timeInForce: order.PostOnly, err: common.ErrFunctionNotSupported},
		{filter: "isolated margin", marginType: margin.Isolated, err: margin.ErrMarginTypeUnsupported},
		{filter: "cross margin", marginType: margin.Multi, err: margin.ErrMarginTypeUnsupported},
		{filter: "cash", marginType: margin.NoMargin, err: margin.ErrMarginTypeUnsupported},
	}
	for a, pair := range refusalTestPairs(t) {
		for name, p := range map[string]currency.Pair{"a pair": pair, "no pair": currency.EMPTYPAIR} {
			for _, tc := range filters {
				if a == asset.Spot && tc.marginType == margin.NoMargin {
					continue // Every spot order is a cash order, so the cancellation is accepted, as checked below
				}
				for _, orderType := range []order.Type{order.Limit, order.UnknownType, order.AnyType} {
					t.Run(a.String()+" "+tc.filter+" type "+orderType.String()+" with "+name, func(t *testing.T) {
						t.Parallel()
						ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string { return `{"jsonrpc":"2.0","result":0}` })
						_, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Pair: p, AssetType: a, Type: orderType, Side: tc.side, TimeInForce: tc.timeInForce, MarginType: tc.marginType})
						assert.ErrorIsf(t, err, tc.err, "CancelAllOrders should reject cancelling the %s %s orders of %s alone", a, tc.filter, name)
						assert.Emptyf(t, sent(), "CancelAllOrders should send nothing for the %s %s orders of %s", a, tc.filter, name)
					})
				}
			}
		}
	}
	for _, tc := range filters {
		t.Run(tc.filter+" over the websocket", func(t *testing.T) {
			t.Parallel()
			if !mockTests {
				t.Skip("the mock websocket records the requests it receives in mock mode")
			}
			ex, venue := newWebsocketTestExchange(t)
			for name, pair := range map[string]currency.Pair{"a pair": wrapperTestPair(t, asset.Futures), "no pair": currency.EMPTYPAIR} {
				for _, orderType := range []order.Type{order.Limit, order.UnknownType, order.AnyType} {
					_, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Pair: pair, AssetType: asset.Futures, Type: orderType, Side: tc.side, TimeInForce: tc.timeInForce, MarginType: tc.marginType})
					assert.ErrorIsf(t, err, tc.err, "CancelAllOrders should reject cancelling the %s %s orders of %s alone over the websocket", tc.filter, orderType, name)
				}
			}
			assert.Emptyf(t, append(venue.received("private/cancel_all_by_instrument"), venue.received("private/cancel_all_by_kind_or_type")...), "CancelAllOrders should send nothing over the websocket for the %s orders", tc.filter)
		})
	}
	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		btc := wrapperTestPair(t, asset.Futures)
		for _, tc := range []struct {
			name   string
			cancel order.Cancel
			sent   []string
			err    error
		}{
			{name: "a pair of an asset Deribit does not trade", cancel: order.Cancel{Pair: btc, AssetType: asset.Margin}, err: asset.ErrNotSupported},
			{name: "every pair of an asset Deribit does not trade", cancel: order.Cancel{AssetType: asset.Margin}, err: asset.ErrNotSupported},
			{name: "a pair Deribit refuses", cancel: order.Cancel{Pair: btc, AssetType: asset.Futures}, sent: []string{`private/cancel_all_by_instrument {"instrument_name":"BTC-PERPETUAL","type":"all","detailed":true,"include_combos":true}`}, err: request.ErrAuthRequestFailed},
			{name: "a linear pair Deribit refuses", cancel: order.Cancel{Pair: currency.NewPairWithDelimiter("BTC", "USDC-PERPETUAL", currency.DashDelimiter), AssetType: asset.Futures}, sent: []string{`private/cancel_all_by_instrument {"instrument_name":"BTC_USDC-PERPETUAL","type":"all","detailed":true,"include_combos":true}`}, err: request.ErrAuthRequestFailed},
			{name: "every pair of an asset Deribit refuses", cancel: order.Cancel{AssetType: asset.Futures}, sent: []string{`private/cancel_all_by_kind_or_type {"kind":"future","type":"all","detailed":true,"currency":"any"}`}, err: request.ErrAuthRequestFailed},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
					return `{"jsonrpc":"2.0","error":{"code":13009,"message":"unauthorized"}}`
				})
				resp, err := ex.CancelAllOrders(t.Context(), &tc.cancel)
				assert.ErrorIsf(t, err, tc.err, "CancelAllOrders should return the refusal of %s", tc.name)
				assert.Zero(t, resp, "CancelAllOrders should report no cancelled orders")
				assert.Equalf(t, tc.sent, sent(), "CancelAllOrders should send the requests expected for %s", tc.name)
			})
		}
	})
	// Deribit cancels by currency, order type and book, and answers a part that fails with an error in place of its orders
	for _, tc := range []struct {
		name    string
		pair    currency.Pair
		method  string
		request string
		reports string
		status  map[string]string
		err     string
		codes   []int64
	}{
		{
			name:    "part of the cancellation fails",
			method:  "private/cancel_all_by_kind_or_type",
			request: `{"kind":"future","type":"all","detailed":true,"currency":"any"}`,
			reports: `[{"currency":"BTC","type":"limit","result":[{"order_id":"146474","order_state":"cancelled"}]},{"currency":"ETH","type":"limit","error":{"message":"matching_engine_queue_full","code":10047}},{"currency":"BTC","type":"trigger","instrument_name":"BTC-PERPETUAL","result":[{"order_id":"BTC-SLIS-12","order_state":"untriggered"}]}]`,
			status:  map[string]string{"146474": "cancelled", "BTC-SLIS-12": "untriggered"},
			err:     "error cancelling ETH limit orders: code 10047: matching_engine_queue_full",
			codes:   []int64{10047},
		},
		{
			name:    "all of the cancellation fails",
			pair:    wrapperTestPair(t, asset.Futures),
			method:  "private/cancel_all_by_instrument",
			request: `{"instrument_name":"BTC-PERPETUAL","type":"all","detailed":true,"include_combos":true}`,
			reports: `[{"currency":"BTC","type":"limit","error":{"message":"matching_engine_queue_full","code":10047}},{"currency":"BTC","type":"trigger","instrument_name":"BTC-PERPETUAL","error":{"message":"settlement_in_progress","code":10041}}]`,
			err:     "error cancelling BTC limit orders: code 10047: matching_engine_queue_full, error cancelling BTC-PERPETUAL trigger orders: code 10041: settlement_in_progress",
			codes:   []int64{10047, 10041},
		},
	} {
		check := func(t *testing.T, ex *Exchange) {
			t.Helper()
			resp, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Pair: tc.pair, AssetType: asset.Futures})
			assert.EqualError(t, err, tc.err, "CancelAllOrders should return the error of each part that fails")
			assert.Equal(t, tc.status, resp.Status, "CancelAllOrders should report the orders Deribit did cancel")
			failures := []error{err}
			var joined interface{ Unwrap() []error }
			if errors.As(err, &joined) {
				failures = joined.Unwrap()
			}
			require.Len(t, failures, len(tc.codes), "CancelAllOrders must return an error for each part that fails")
			for i, code := range tc.codes {
				var apiErr *APIError
				require.ErrorAsf(t, failures[i], &apiErr, "CancelAllOrders must return Deribit's error for failed part %d", i)
				assert.Equalf(t, code, apiErr.Code, "CancelAllOrders should return Deribit's error for failed part %d", i)
			}
		}
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			check(t, newResponseServerExchange(t, `{"jsonrpc":"2.0","result":`+tc.reports+`}`))
		})
		t.Run(tc.name+" over the websocket", func(t *testing.T) {
			t.Parallel()
			if !mockTests {
				t.Skip("the mock websocket answers with the failed parts in mock mode")
			}
			ex, venue := newWebsocketTestExchange(t)
			venue.answerNext(tc.method, `{"result":`+tc.reports+`}`)
			check(t, ex)
			requests := venue.received(tc.method)
			require.Len(t, requests, 1, "CancelAllOrders must send one request over the websocket")
			assert.JSONEq(t, tc.request, string(requests[0].Params), "CancelAllOrders should send the cancellation's request over the websocket")
		})
	}
	for a, pair := range refusalTestPairs(t) {
		t.Run("a pair of "+a.String()+" and the combos that affect its position", func(t *testing.T) {
			t.Parallel()
			ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string { return `{"jsonrpc":"2.0","result":[]}` })
			_, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Pair: pair, AssetType: a})
			require.NoErrorf(t, err, "CancelAllOrders must not error for a pair of %s", a)
			assert.Equalf(t, []string{`private/cancel_all_by_instrument {"instrument_name":"` + pair.String() + `","type":"all","detailed":true,"include_combos":true}`}, sent(), "CancelAllOrders should cancel the orders of a pair of %s and of the combos that affect its position", a)
		})
	}
	t.Run("any side", func(t *testing.T) {
		t.Parallel()
		ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
			return `{"jsonrpc":"2.0","result":[{"currency":"BTC","instrument_name":"BTC-PERPETUAL","type":"limit","result":[` +
				`{"order_id":"buy-1","order_state":"cancelled","order_type":"limit","direction":"buy","instrument_name":"BTC-PERPETUAL","label":"` + mockWrapperLabel + `","amount":30,"price":30000,` + mockOtherOrderFields + `},` +
				`{"order_id":"sell-1","order_state":"cancelled","order_type":"limit","direction":"sell","instrument_name":"BTC-PERPETUAL","label":"` + mockWrapperLabel + `","amount":20,"price":31000,` + mockOtherOrderFields + `}]}]}`
		})
		cancelled, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Pair: wrapperTestPair(t, asset.Futures), AssetType: asset.Futures, Type: order.Limit, Side: order.AnySide})
		require.NoError(t, err, "CancelAllOrders must not error for any side")
		assert.Equal(t, []string{`private/cancel_all_by_instrument {"instrument_name":"BTC-PERPETUAL","type":"limit","detailed":true,"include_combos":true}`}, sent(), "CancelAllOrders should cancel the pair's limit orders in one request")
		assert.Equal(t, map[string]string{"buy-1": "cancelled", "sell-1": "cancelled"}, cancelled.Status, "CancelAllOrders should cancel the orders of any side")
	})
	for _, tc := range []struct {
		name string
		pair currency.Pair
		sent string
	}{
		{"a pair", currency.NewPairWithDelimiter("BTC", "USDC", currency.UnderscoreDelimiter), `private/cancel_all_by_instrument {"instrument_name":"BTC_USDC","type":"limit","detailed":true,"include_combos":true}`},
		{"no pair", currency.EMPTYPAIR, `private/cancel_all_by_kind_or_type {"kind":"spot","type":"limit","detailed":true,"currency":"any"}`},
	} {
		t.Run("spot cash with "+tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string { return `{"jsonrpc":"2.0","result":[]}` })
			_, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Pair: tc.pair, AssetType: asset.Spot, Type: order.Limit, MarginType: margin.NoMargin})
			require.NoError(t, err, "CancelAllOrders must not error for spot cash orders, as every spot order is")
			assert.Equalf(t, []string{tc.sent}, sent(), "CancelAllOrders should cancel the spot limit orders of %s", tc.name)
		})
	}

	for orderType, param := range map[order.Type]string{order.Stop: "stop", order.TrailingStop: "trailing_stop"} {
		t.Run(orderType.String()+" orders alone", func(t *testing.T) {
			t.Parallel()
			ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string { return `{"jsonrpc":"2.0","result":[]}` })
			for _, pair := range (currency.Pairs{wrapperTestPair(t, asset.Futures), currency.EMPTYPAIR}) {
				_, err := ex.CancelAllOrders(t.Context(), &order.Cancel{Pair: pair, AssetType: asset.Futures, Type: orderType})
				require.NoErrorf(t, err, "CancelAllOrders must not error for the %s orders of pair %q", orderType, pair)
			}
			assert.Equalf(t, []string{
				`private/cancel_all_by_instrument {"instrument_name":"BTC-PERPETUAL","type":"` + param + `","detailed":true,"include_combos":true}`,
				`private/cancel_all_by_kind_or_type {"kind":"future","type":"` + param + `","detailed":true,"currency":"any"}`,
			}, sent(), "CancelAllOrders should cancel the %s orders of a pair and of an asset and no others", orderType)
		})
	}

	// The execution reports of no spot order, of limit orders and of a stop order cancelled before it triggered, which keeps
	// its state
	reports := newWrapperServerExchange(t, func(string, json.RawMessage) string {
		return `{"jsonrpc":"2.0","result":[` +
			`{"currency":"BTC_USDC","instrument_name":"BTC_USDC","type":"limit","result":[]},` +
			`{"currency":"BTC","instrument_name":"BTC-PERPETUAL","type":"limit","result":[{"amount":30,"api":true,"cancel_reason":"user_request","creation_timestamp":1715302998260,"direction":"buy","filled_amount":0,"instrument_name":"BTC-PERPETUAL","label":"test","last_update_timestamp":1715303041949,"order_id":"31533713612","order_state":"cancelled","order_type":"limit","price":30000,"time_in_force":"good_til_cancelled"},` +
			`{"amount":20,"api":true,"cancel_reason":"user_request","creation_timestamp":1715302998260,"direction":"sell","filled_amount":10,"instrument_name":"BTC-PERPETUAL","last_update_timestamp":1715303041949,"order_id":"31533713613","order_state":"cancelled","order_type":"limit","price":31000,"time_in_force":"good_til_cancelled"}]},` +
			`{"currency":"BTC","instrument_name":"BTC-PERPETUAL","type":"stop","result":[{"amount":40,"api":true,"cancel_reason":"user_request","creation_timestamp":1715302998260,"direction":"sell","filled_amount":0,"instrument_name":"BTC-PERPETUAL","last_update_timestamp":1715303041949,"order_id":"BTC-SLIS-12","order_state":"untriggered","order_type":"stop_market","price":"market_price","time_in_force":"good_til_cancelled","trigger":"index_price","trigger_price":29000}]}]}`
	})
	cancelled, err := reports.CancelAllOrders(t.Context(), &order.Cancel{Pair: wrapperTestPair(t, asset.Futures), AssetType: asset.Futures, Type: order.AnyType})
	require.NoError(t, err, "CancelAllOrders must not error for several execution reports")
	assert.Equal(t, map[string]string{"31533713612": "cancelled", "31533713613": "cancelled", "BTC-SLIS-12": "untriggered"}, cancelled.Status, "CancelAllOrders should report each order's state as Deribit sends it")

	if !mockTests || e.HTTPRecording {
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		_, err = e.CancelAllOrders(t.Context(), &order.Cancel{Pair: wrapperTestPair(t, asset.Futures), AssetType: asset.Futures, Type: order.AnyType})
		assert.NoError(t, err, "CancelAllOrders should not error")
		return
	}
	exp := map[string]string{"BTC_USDC-13133482": "cancelled"}
	resp, err := e.CancelAllOrders(t.Context(), &order.Cancel{Pair: wrapperTestPair(t, asset.Futures), AssetType: asset.Futures, Type: order.AnyType})
	require.NoError(t, err, "CancelAllOrders must not error for a pair")
	assert.Equal(t, exp, resp.Status, "CancelAllOrders should report the pair's cancelled orders")
	resp, err = e.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot, Type: order.Limit})
	require.NoError(t, err, "CancelAllOrders must not error for an asset")
	assert.Equal(t, exp, resp.Status, "CancelAllOrders should report the asset's cancelled orders")
}

func TestCancelOrderTypeParam(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		orderType order.Type
		exp       string
		err       error
	}{
		{orderType: order.AnyType, exp: "all"},
		{orderType: order.UnknownType, exp: "all"},
		{orderType: order.Limit, exp: "limit"},
		{orderType: order.Stop, exp: "stop"},
		{orderType: order.TrailingStop, exp: "trailing_stop"},
		{orderType: order.Market, err: order.ErrUnsupportedOrderType},
		{orderType: order.StopLimit, err: order.ErrUnsupportedOrderType},
		{orderType: order.StopMarket, err: order.ErrUnsupportedOrderType},
		{orderType: order.TakeProfit, err: order.ErrUnsupportedOrderType},
		{orderType: order.TakeProfitLimit, err: order.ErrUnsupportedOrderType},
		{orderType: order.TakeProfitMarket, err: order.ErrUnsupportedOrderType},
		{orderType: order.ConditionalStop, err: order.ErrUnsupportedOrderType},
		{orderType: order.Trigger, err: order.ErrUnsupportedOrderType},
		{orderType: order.TrailingStopLimit, err: order.ErrUnsupportedOrderType},
		{orderType: order.Bracket, err: order.ErrUnsupportedOrderType},
		{orderType: order.OCO, err: order.ErrUnsupportedOrderType},
		{orderType: order.IOS, err: order.ErrUnsupportedOrderType},
		{orderType: order.LimitMaker, err: order.ErrUnsupportedOrderType},
		{orderType: order.OptimalLimit, err: order.ErrUnsupportedOrderType},
		{orderType: order.Liquidation, err: order.ErrUnsupportedOrderType},
		{orderType: order.TWAP, err: order.ErrUnsupportedOrderType},
		{orderType: order.Chase, err: order.ErrUnsupportedOrderType},
		{orderType: order.MarketMakerProtection, err: order.ErrUnsupportedOrderType},
	} {
		t.Run(tc.orderType.Lower(), func(t *testing.T) {
			t.Parallel()
			param, err := cancelOrderTypeParam(tc.orderType)
			require.ErrorIsf(t, err, tc.err, "cancelOrderTypeParam must return the expected error for %s", tc.orderType)
			assert.Equalf(t, tc.exp, param, "cancelOrderTypeParam should cancel %s orders as %q", tc.orderType, tc.exp)
		})
	}
}

func TestGetOrderInfo(t *testing.T) {
	t.Parallel()
	const (
		orderNotFound = orderNotFoundReply
		unauthorised  = `{"jsonrpc":"2.0","error":{"code":13009,"message":"unauthorized"}}`
		// unavailable is answered with a 503 status and no error object
		unavailable = ""
	)
	// The order listed first names the ID looked for everywhere, and its own ID only starts and ends with it
	historicalOrders := func(orderType string) string {
		return `{"jsonrpc":"2.0","result":[{"order_id":"146475146475","label":"146475","trigger_order_id":"146475","primary_order_id":"146475","combo_order_id":"146475","quote_id":"146475","oco_ref":"146475","order_state":"cancelled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"sell","amount":10,"price":3900,"creation_timestamp":1550661800000,"last_update_timestamp":1550661800000},{"order_id":"146475","order_state":"filled","order_type":"` + orderType + `","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":40,"filled_amount":40,"price":3886.5,"average_price":3659.8,"creation_timestamp":1550661808761,"last_update_timestamp":1550661808761,` + mockOtherOrderFields + `}]}`
	}
	btc := wrapperTestPair(t, asset.Futures)
	filled := order.Detail{OrderID: "146475", Pair: btc, AssetType: asset.Futures, Side: order.Buy, Type: order.Limit, Status: order.Filled, TimeInForce: order.GoodTillCancel, Price: 3886.5, Amount: 40, ExecutedAmount: 40, AverageExecutedPrice: 3659.8, Date: time.UnixMilli(1550661808761), LastUpdated: time.UnixMilli(1550661808761)}
	mostlyFilled := order.Detail{OrderID: "146475", Pair: btc, AssetType: asset.Futures, Side: order.Buy, Type: order.Limit, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel, Price: 3886.5, Amount: 100, ExecutedAmount: 60, RemainingAmount: 40, AverageExecutedPrice: 3659.8, Date: time.UnixMilli(1550661808761), LastUpdated: time.UnixMilli(1550661808761)}
	partlyFilled := mostlyFilled
	partlyFilled.ExecutedAmount, partlyFilled.RemainingAmount = 40, 60
	halfFilled := mostlyFilled
	halfFilled.ExecutedAmount, halfFilled.RemainingAmount = 50, 50
	mostlyFilledCancelled := mostlyFilled
	mostlyFilledCancelled.Status = order.PartiallyFilledCancelled
	mostlyFilledSell := mostlyFilled
	mostlyFilledSell.Side = order.Sell
	mostlyFilledPostOnly := mostlyFilled
	mostlyFilledPostOnly.TimeInForce = order.GoodTillCancel | order.PostOnly
	optionPair := currency.NewPairWithDelimiter("BTC", "25DEC26-45000-C", currency.DashDelimiter)
	mostlyFilledOption := mostlyFilled
	mostlyFilledOption.Pair, mostlyFilledOption.AssetType, mostlyFilledOption.Price, mostlyFilledOption.AverageExecutedPrice = optionPair, asset.Options, 0.0525, 0.05
	mostlyFilledOption.Amount, mostlyFilledOption.ExecutedAmount, mostlyFilledOption.RemainingAmount = 0.5, 0.3, 0.2
	search := OrderHistoryByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", Count: maximumTradingCount, IncludeOld: true, IncludeUnfilled: true, Historical: true}
	linearSearch := search
	linearSearch.InstrumentName = "BTC_USDC-PERPETUAL"
	for _, tc := range []struct {
		name    string
		pair    currency.Pair
		a       asset.Item
		state   string
		history string
		// searches holds the historical order requests expected
		searches []OrderHistoryByInstrumentRequest
		exp      *order.Detail
		// errText is the error expected when Deribit's error is returned alone; code is the code of Deribit's error
		// expected with others, and errs those others
		errText string
		code    int64
		errs    []error
	}{
		{name: "an order Deribit knows", pair: btc, a: asset.Futures, state: `{"jsonrpc":"2.0","result":{"order_id":"146475","order_state":"filled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":40,"filled_amount":40,"price":3886.5,"average_price":3659.8,"creation_timestamp":1550661808761,"last_update_timestamp":1550661808761}}`, exp: &filled},
		{name: "an order with less open than filled", pair: btc, a: asset.Futures, state: `{"jsonrpc":"2.0","result":{"order_id":"146475","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":100,"filled_amount":60,"price":3886.5,"average_price":3659.8,"creation_timestamp":1550661808761,"last_update_timestamp":1550661808761}}`, exp: &mostlyFilled},
		{name: "an order holding every other field Deribit documents", pair: btc, a: asset.Futures, state: `{"jsonrpc":"2.0","result":{"order_id":"146475","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":100,"filled_amount":60,"price":3886.5,"average_price":3659.8,"creation_timestamp":1550661808761,"last_update_timestamp":1550661808761,` + mockOtherOrderFields + `}}`, exp: &mostlyFilled},
		{name: "a quote with less open than filled", pair: btc, a: asset.Futures, state: `{"jsonrpc":"2.0","result":{"order_id":"146475","quote":true,"quote_id":"1","quote_set_id":"futures","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":40,"filled_amount":60,"price":3886.5,"average_price":3659.8,"creation_timestamp":1550661808761,"last_update_timestamp":1550661808761}}`, exp: &mostlyFilled},
		{name: "a quote under market maker protection with less open than filled", pair: btc, a: asset.Futures, state: `{"jsonrpc":"2.0","result":{"order_id":"146475","quote":true,"quote_id":"1","quote_set_id":"futures","mmp":true,"order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":40,"contracts":4,"filled_amount":60,"price":3886.5,"average_price":3659.8,"creation_timestamp":1550661808761,"last_update_timestamp":1550661808761}}`, exp: &mostlyFilled},
		{name: "a sell quote with less open than filled", pair: btc, a: asset.Futures, state: `{"jsonrpc":"2.0","result":{"order_id":"146475","quote":true,"quote_id":"1","quote_set_id":"futures","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"sell","amount":40,"filled_amount":60,"price":3886.5,"average_price":3659.8,"creation_timestamp":1550661808761,"last_update_timestamp":1550661808761}}`, exp: &mostlyFilledSell},
		{name: "a quote looked up without a pair", pair: currency.EMPTYPAIR, a: asset.Futures, state: `{"jsonrpc":"2.0","result":{"order_id":"146475","quote":true,"quote_id":"1","quote_set_id":"futures","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":40,"filled_amount":60,"price":3886.5,"average_price":3659.8,"creation_timestamp":1550661808761,"last_update_timestamp":1550661808761}}`, exp: &mostlyFilled},
		{name: "a quote with more open than filled", pair: btc, a: asset.Futures, state: `{"jsonrpc":"2.0","result":{"order_id":"146475","quote":true,"quote_id":"1","quote_set_id":"futures","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":60,"filled_amount":40,"price":3886.5,"average_price":3659.8,"creation_timestamp":1550661808761,"last_update_timestamp":1550661808761}}`, exp: &partlyFilled},
		{name: "a filled quote without a quote ID or quote set ID", pair: btc, a: asset.Futures, state: `{"jsonrpc":"2.0","result":{"order_id":"146475","quote":true,"order_state":"filled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":0,"filled_amount":40,"price":3886.5,"average_price":3659.8,"creation_timestamp":1550661808761,"last_update_timestamp":1550661808761}}`, exp: &filled},
		{name: "a quote with as much open as filled", pair: btc, a: asset.Futures, state: `{"jsonrpc":"2.0","result":{"order_id":"146475","quote":true,"quote_id":"1","quote_set_id":"futures","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":50,"filled_amount":50,"price":3886.5,"average_price":3659.8,"creation_timestamp":1550661808761,"last_update_timestamp":1550661808761}}`, exp: &halfFilled},
		{name: "a quote cancelled with less open than filled", pair: btc, a: asset.Futures, state: `{"jsonrpc":"2.0","result":{"order_id":"146475","quote":true,"quote_id":"1","quote_set_id":"futures","order_state":"cancelled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":40,"filled_amount":60,"price":3886.5,"average_price":3659.8,"creation_timestamp":1550661808761,"last_update_timestamp":1550661808761}}`, exp: &mostlyFilledCancelled},
		{name: "an option quote with less open than filled", pair: optionPair, a: asset.Options, state: `{"jsonrpc":"2.0","result":{"order_id":"146475","quote":true,"quote_id":"1","quote_set_id":"options","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-25DEC26-45000-C","direction":"buy","amount":0.2,"filled_amount":0.3,"price":0.0525,"average_price":0.05,"creation_timestamp":1550661808761,"last_update_timestamp":1550661808761}}`, exp: &mostlyFilledOption},
		{name: "an order under market maker protection with less open than filled", pair: btc, a: asset.Futures, state: `{"jsonrpc":"2.0","result":{"order_id":"146475","mmp":true,"order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":100,"filled_amount":60,"price":3886.5,"average_price":3659.8,"creation_timestamp":1550661808761,"last_update_timestamp":1550661808761}}`, exp: &mostlyFilled},
		{name: "a post-only order with less open than filled", pair: btc, a: asset.Futures, state: `{"jsonrpc":"2.0","result":{"order_id":"146475","post_only":true,"order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":100,"filled_amount":60,"price":3886.5,"average_price":3659.8,"creation_timestamp":1550661808761,"last_update_timestamp":1550661808761}}`, exp: &mostlyFilledPostOnly},
		{name: "an order of another contract than the pair's", pair: currency.NewPairWithDelimiter("ETH", perpString, currency.DashDelimiter), a: asset.Futures, state: `{"jsonrpc":"2.0","result":{"order_id":"146475","order_state":"filled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":40,"filled_amount":40,"price":3886.5,"average_price":3659.8,"creation_timestamp":1550661808761,"last_update_timestamp":1550661808761}}`, exp: &filled},
		{name: "a historical order", pair: btc, a: asset.Futures, state: orderNotFound, history: historicalOrders("limit"), searches: []OrderHistoryByInstrumentRequest{search}, exp: &filled},
		{name: "a historical order listed before another", pair: btc, a: asset.Futures, state: orderNotFound, history: `{"jsonrpc":"2.0","result":[{"order_id":"146475","order_state":"filled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":40,"filled_amount":40,"price":3886.5,"average_price":3659.8,"creation_timestamp":1550661808761,"last_update_timestamp":1550661808761},{"order_id":"146474","order_state":"cancelled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"sell","amount":10,"price":3900,"creation_timestamp":1550661800000,"last_update_timestamp":1550661800000}]}`, searches: []OrderHistoryByInstrumentRequest{search}, exp: &filled},
		{name: "a historical order listed after ones with a higher and a lower ID", pair: btc, a: asset.Futures, state: orderNotFound, history: `{"jsonrpc":"2.0","result":[{"order_id":"146476","order_state":"cancelled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"sell","amount":10,"price":3900,"creation_timestamp":1550661800000,"last_update_timestamp":1550661800000},{"order_id":"146474","order_state":"cancelled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"sell","amount":10,"price":3900,"creation_timestamp":1550661800000,"last_update_timestamp":1550661800000},{"order_id":"146475","order_state":"filled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":40,"filled_amount":40,"price":3886.5,"average_price":3659.8,"creation_timestamp":1550661808761,"last_update_timestamp":1550661808761}]}`, searches: []OrderHistoryByInstrumentRequest{search}, exp: &filled},
		{name: "a historical quote", pair: btc, a: asset.Futures, state: orderNotFound, history: `{"jsonrpc":"2.0","result":[{"order_id":"146475","quote":true,"quote_id":"1","quote_set_id":"futures","order_state":"filled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":40,"filled_amount":40,"price":3886.5,"average_price":3659.8,"creation_timestamp":1550661808761,"last_update_timestamp":1550661808761}]}`, searches: []OrderHistoryByInstrumentRequest{search}, exp: &filled},
		{name: "a historical order that cannot be converted", pair: btc, a: asset.Futures, state: orderNotFound, history: historicalOrders("iceberg"), searches: []OrderHistoryByInstrumentRequest{search}, errs: []error{errUnsupportedOrderType}},
		{name: "an order missing from the historical orders", pair: btc, a: asset.Futures, state: orderNotFound, history: `{"jsonrpc":"2.0","result":[]}`, searches: []OrderHistoryByInstrumentRequest{search}, errText: "authenticated request failed: code 10004: order_not_found"},
		{name: "an order missing from a linear perpetual's historical orders", pair: currency.NewPairWithDelimiter("BTC", "USDC-PERPETUAL", currency.DashDelimiter), a: asset.Futures, state: orderNotFound, history: `{"jsonrpc":"2.0","result":[]}`, searches: []OrderHistoryByInstrumentRequest{linearSearch}, errText: "authenticated request failed: code 10004: order_not_found"},
		{name: "an order missing from historical orders that hold another", pair: btc, a: asset.Futures, state: orderNotFound, history: `{"jsonrpc":"2.0","result":[{"order_id":"146474","order_state":"filled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":40,"filled_amount":40,"price":3886.5,"average_price":3659.8,"creation_timestamp":1550661808761,"last_update_timestamp":1550661808761}]}`, searches: []OrderHistoryByInstrumentRequest{search}, errText: "authenticated request failed: code 10004: order_not_found"},
		{name: "an order whose historical orders fail", pair: btc, a: asset.Futures, state: orderNotFound, history: unavailable, searches: []OrderHistoryByInstrumentRequest{search}, code: errorCodeOrderNotFound, errs: []error{request.ErrBadStatus}},
		{name: "an order of a pair without an instrument", pair: btc, a: asset.Margin, state: orderNotFound, code: errorCodeOrderNotFound, errs: []error{asset.ErrNotSupported}},
		{name: "an order without a pair", pair: currency.EMPTYPAIR, a: asset.Futures, state: orderNotFound, errText: "authenticated request failed: code 10004: order_not_found"},
		{name: "an order Deribit refuses to look up", pair: btc, a: asset.Futures, state: unauthorised, errText: "authenticated request failed: code 13009: unauthorized"},
		{name: "an order lookup that fails", pair: btc, a: asset.Futures, state: unavailable, errs: []error{request.ErrBadStatus}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var searchesMtx sync.Mutex
			var searches []OrderHistoryByInstrumentRequest
			ex := newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				raw, err := io.ReadAll(r.Body)
				if !assert.NoError(t, err, "Reading the request body should not error") {
					return
				}
				var req websocketVenueRequest
				if !assert.NoError(t, json.Unmarshal(raw, &req), "Decoding the request body should not error") {
					return
				}
				body := tc.state
				if req.Method == "private/get_order_history_by_instrument" {
					var searched OrderHistoryByInstrumentRequest
					assert.NoError(t, json.Unmarshal(req.Params, &searched), "Decoding the historical order request should not error")
					searchesMtx.Lock()
					searches = append(searches, searched)
					searchesMtx.Unlock()
					body = tc.history
				}
				if body == unavailable {
					http.Error(w, "unavailable", http.StatusServiceUnavailable)
					return
				}
				_, err = w.Write([]byte(body))
				assert.NoError(t, err, "Writing the response should not error")
			}))
			detail, err := ex.GetOrderInfo(t.Context(), "146475", tc.pair, tc.a)
			if tc.exp != nil {
				require.NoErrorf(t, err, "GetOrderInfo must not error for %s", tc.name)
				exp := *tc.exp
				exp.Exchange = ex.Name
				assert.Equalf(t, &exp, detail, "GetOrderInfo should return %s", tc.name)
			} else {
				assert.Nilf(t, detail, "GetOrderInfo should return no order for %s", tc.name)
			}
			if tc.errText != "" {
				assert.EqualErrorf(t, err, tc.errText, "GetOrderInfo should return Deribit's error alone for %s", tc.name)
			}
			if tc.code != 0 {
				var apiErr *APIError
				require.ErrorAsf(t, err, &apiErr, "GetOrderInfo must return Deribit's error for %s", tc.name)
				assert.Equalf(t, tc.code, apiErr.Code, "GetOrderInfo should return Deribit's error for %s", tc.name)
			}
			for _, want := range tc.errs {
				assert.ErrorIsf(t, err, want, "GetOrderInfo should return the failure for %s", tc.name)
			}
			searchesMtx.Lock()
			assert.Equalf(t, tc.searches, searches, "GetOrderInfo should request the expected historical orders for %s", tc.name)
			searchesMtx.Unlock()
		})
	}

	for _, tc := range []struct {
		instrument string
		pair       currency.Pair
		a          asset.Item
	}{
		{instrument: "BTC_USDC", pair: currency.NewPairWithDelimiter("BTC", "USDC", currency.UnderscoreDelimiter), a: asset.Spot},
		{instrument: "BTC-PERPETUAL", pair: btc, a: asset.Futures},
		{instrument: "BTC-25DEC26-45000-C", pair: optionPair, a: asset.Options},
	} {
		for _, requested := range []asset.Item{asset.Spot, asset.Futures, asset.Options} {
			t.Run("an order of "+tc.instrument+" asked for as ETH-USD "+requested.String(), func(t *testing.T) {
				t.Parallel()
				ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
					return `{"jsonrpc":"2.0","result":{"order_id":"146475","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"` + tc.instrument + `","direction":"buy","amount":40,"filled_amount":0,"price":3886.5,"average_price":0,"label":"","post_only":false,"reduce_only":false,"api":true,"creation_timestamp":1550661808761,"last_update_timestamp":1550661868123}}`
				})
				detail, err := ex.GetOrderInfo(t.Context(), "146475", currency.NewPair(currency.ETH, currency.USD), requested)
				require.NoError(t, err, "GetOrderInfo must not error")
				assert.Equal(t, []string{`private/get_order_state {"order_id":"146475"}`}, sent(), "GetOrderInfo should ask for the order by its ID alone")
				assert.Equal(t, &order.Detail{
					Exchange: ex.Name, OrderID: "146475", Pair: tc.pair, AssetType: tc.a, Side: order.Buy, Type: order.Limit, Status: order.Open, TimeInForce: order.GoodTillCancel,
					Price: 3886.5, Amount: 40, RemainingAmount: 40, Date: time.UnixMilli(1550661808761), LastUpdated: time.UnixMilli(1550661868123),
				}, detail, "GetOrderInfo should take the pair, the asset and each time from the order Deribit returns")
			})
		}
	}

	for _, tc := range []struct {
		name    string
		state   string
		history string
		exp     order.Detail
	}{
		{name: "a historical order over the websocket", state: orderNotFound, history: historicalOrders("limit"), exp: filled},
		{name: "a quote over the websocket", exp: mostlyFilled, state: `{"result":{"order_id":"146475","quote":true,"quote_id":"1","quote_set_id":"futures","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":40,"filled_amount":60,"price":3886.5,"average_price":3659.8,"creation_timestamp":1550661808761,"last_update_timestamp":1550661808761}}`},
		{name: "an order with less open than filled over the websocket", exp: mostlyFilled, state: `{"result":{"order_id":"146475","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":100,"filled_amount":60,"price":3886.5,"average_price":3659.8,"creation_timestamp":1550661808761,"last_update_timestamp":1550661808761}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if !mockTests {
				t.Skip("the mock websocket answers with the order state in mock mode")
			}
			ex, venue := newWebsocketTestExchange(t)
			venue.answerNext("private/get_order_state", tc.state)
			exp, historyRequests := tc.exp, 0
			if tc.history != "" {
				venue.answerNext("private/get_order_history_by_instrument", tc.history)
				historyRequests = 1
			}
			detail, err := ex.GetOrderInfo(t.Context(), "146475", btc, asset.Futures)
			require.NoErrorf(t, err, "GetOrderInfo must not error for %s", tc.name)
			exp.Exchange = ex.Name
			assert.Equalf(t, &exp, detail, "GetOrderInfo should return %s", tc.name)
			assert.Lenf(t, venue.received("private/get_order_state"), 1, "GetOrderInfo should request the order state for %s", tc.name)
			assert.Lenf(t, venue.received("private/get_order_history_by_instrument"), historyRequests, "GetOrderInfo should request the historical orders over the websocket for %s", tc.name)
		})
	}

	for _, pair := range linearPerpetualPairs {
		for name, state := range map[string]string{
			"an order":           `{"jsonrpc":"2.0","result":` + openOrClosedOrder("19", "BTC_USDC-PERPETUAL", "open") + `}`,
			"a historical order": orderNotFound,
		} {
			t.Run(name+" on a linear perpetual of base "+pair.Base.String(), func(t *testing.T) {
				t.Parallel()
				ex := newWrapperServerExchange(t, func(method string, _ json.RawMessage) string {
					if method == "private/get_order_state" {
						return state
					}
					return `{"jsonrpc":"2.0","result":[` + openOrClosedOrder("19", "BTC_USDC-PERPETUAL", "filled") + `]}`
				})
				detail, err := ex.GetOrderInfo(t.Context(), "19", pair, asset.Futures)
				require.NoError(t, err, "GetOrderInfo must not error for a linear perpetual")
				assert.Equal(t, pair, detail.Pair, "GetOrderInfo should return the order under the pair given for its instrument")
			})
		}
	}

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		// liveTestOrderID is the order ID of a BTC-PERPETUAL order of the account's, open or closed within the last 30
		// minutes; please supply your own for live testing
		liveTestOrderID := ""
		if liveTestOrderID == "" {
			t.Skip("liveTestOrderID names no order of the account's to look up")
		}
		detail, err := e.GetOrderInfo(t.Context(), liveTestOrderID, btc, asset.Futures)
		require.NoError(t, err, "GetOrderInfo must not error")
		exp := &order.Detail{Exchange: e.Name, OrderID: liveTestOrderID, Pair: btc, AssetType: asset.Futures}
		assert.Equal(t, exp, &order.Detail{Exchange: detail.Exchange, OrderID: detail.OrderID, Pair: detail.Pair, AssetType: detail.AssetType}, "GetOrderInfo should return the order asked for")
		assert.NotEqual(t, order.UnknownSide, detail.Side, "GetOrderInfo should return the order's side")
		assert.NotEqual(t, order.UnknownType, detail.Type, "GetOrderInfo should return the order's type")
		assert.NotEqual(t, order.UnknownStatus, detail.Status, "GetOrderInfo should return the order's status")
		assert.False(t, detail.Date.IsZero(), "GetOrderInfo should return the order's creation time")
	})

	t.Run("an order Deribit does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, sent := newUnknownOrderExchange(t, func(method string) string {
			if method == "private/get_order_history_by_instrument" {
				return `{"jsonrpc":"2.0","result":[]}`
			}
			return orderNotFoundReply
		})
		detail, err := ex.GetOrderInfo(t.Context(), "1", btc, asset.Futures)
		requireOrderNotFound(t, err, "GetOrderInfo")
		assert.Nil(t, detail, "GetOrderInfo should return no order")
		if mockTests {
			assert.EqualError(t, err, "authenticated request failed: code 10004: order_not_found", "GetOrderInfo should return Deribit's refusal alone")
			exp := []string{
				`private/get_order_state {"order_id":"1"}`,
				`private/get_order_history_by_instrument {"instrument_name":"BTC-PERPETUAL","count":1000,"include_old":true,"include_unfilled":true,"historical":true}`,
			}
			assert.Equal(t, exp, sent(), "GetOrderInfo should look for the order in the pair's historical orders once Deribit refuses its state")
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ethPair := currency.NewPairWithDelimiter("ETH", perpString, currency.DashDelimiter)
		detail, err := e.GetOrderInfo(t.Context(), mockWrapperStateOrderID, ethPair, asset.Futures)
		require.NoError(t, err, "GetOrderInfo must not error")
		if e.HTTPRecording {
			return
		}
		exp := &order.Detail{
			Exchange:             e.Name,
			OrderID:              mockWrapperStateOrderID,
			Pair:                 ethPair,
			AssetType:            asset.Futures,
			Side:                 order.Sell,
			Type:                 order.Limit,
			Status:               order.Filled,
			TimeInForce:          order.GoodTillCancel,
			Price:                118.94,
			Amount:               37,
			ExecutedAmount:       37,
			AverageExecutedPrice: 118.94,
			Date:                 time.UnixMilli(1550219749176),
			LastUpdated:          time.UnixMilli(1550219810944),
		}
		assert.Equal(t, exp, detail, "GetOrderInfo should convert the order")
	})
}

func TestGetDepositAddress(t *testing.T) {
	t.Parallel()
	// The deposit address of Deribit's Coinbase wallet documentation, on a network that uses a destination tag
	const tagged = `{"jsonrpc":"2.0","result":{"id":"0190a1b2-7c3d-7e5f-8a9b-0c1d2e3f4a5b","currency":"XRP","address":"rPEPPER7kfTD9w2To4CQk6UCfuHM9c6GDY","type":"deposit","kind":"onchain","label":"deposit address","creation_timestamp":1719993033041,"updated_timestamp":1719993033041,"status":"active","info_required":true,"network":"networks/ripple-mainnet","network_display_name":"XRP Ledger","tag":"2860891"}}`
	for _, tc := range []struct{ name, network, sent string }{
		{"a tagged address on the network asked for", "networks/ripple-mainnet", `private/get_current_deposit_address {"currency":"XRP","network":"networks/ripple-mainnet"}`},
		{"a tagged address when no network is asked for", "", `private/get_current_deposit_address {"currency":"XRP"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string { return tagged })
			address, err := ex.GetDepositAddress(t.Context(), currency.XRP, "", tc.network)
			require.NoError(t, err, "GetDepositAddress must not error for a tagged address")
			assert.Equal(t, &deposit.Address{Address: "rPEPPER7kfTD9w2To4CQk6UCfuHM9c6GDY", Tag: "2860891", Chain: "networks/ripple-mainnet"}, address, "GetDepositAddress should return the tag and network Deribit reports")
			assert.Equal(t, []string{tc.sent}, sent(), "GetDepositAddress should request the currency's address on the network asked for")
		})
	}

	for name, network := range map[string]string{"no network": "", "another network": "networks/ethereum-mainnet"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			other := newWrapperServerExchange(t, func(string, json.RawMessage) string {
				return `{"jsonrpc":"2.0","result":{"currency":"USDC","address":"0x742d35Cc6634C0532925a3b844Bc454e4438f44e","type":"deposit","network":"` + network + `"}}`
			})
			_, err := other.GetDepositAddress(t.Context(), currency.USDC, "", "networks/solana-mainnet")
			require.ErrorIsf(t, err, errDepositAddressNetwork, "GetDepositAddress must refuse an address reported on network %q when another was requested", network)
			assert.ErrorContains(t, err, `USDC address on "`+network+`", not "networks/solana-mainnet"`, "GetDepositAddress should name the currency and both networks")
		})
	}
	untagged := newWrapperServerExchange(t, func(string, json.RawMessage) string {
		return `{"jsonrpc":"2.0","result":{"currency":"BTC","address":"2N8udZGBc1hLRCFsU9kGwMPpmYUwMFTuCwB","type":"deposit"}}`
	})
	address, err := untagged.GetDepositAddress(t.Context(), currency.BTC, "", "")
	require.NoError(t, err, "GetDepositAddress must not error without a network")
	assert.Equal(t, &deposit.Address{Address: "2N8udZGBc1hLRCFsU9kGwMPpmYUwMFTuCwB"}, address, "GetDepositAddress should return the address it is given without a network")
	networked := newWrapperServerExchange(t, func(string, json.RawMessage) string {
		return `{"jsonrpc":"2.0","result":{"currency":"USDC","address":"0x742d35Cc6634C0532925a3b844Bc454e4438f44e","type":"deposit","network":"networks/ethereum-mainnet"}}`
	})
	address, err = networked.GetDepositAddress(t.Context(), currency.USDC, "", "")
	require.NoError(t, err, "GetDepositAddress must not error for an address on a network when none was requested")
	assert.Equal(t, &deposit.Address{Address: "0x742d35Cc6634C0532925a3b844Bc454e4438f44e", Chain: "networks/ethereum-mainnet"}, address, "GetDepositAddress should return the network Deribit reports when none was requested")

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	address, err = e.GetDepositAddress(t.Context(), currency.BTC, "", "")
	require.NoError(t, err, "GetDepositAddress must not error")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, &deposit.Address{Address: "2N8udZGBc1hLRCFsU9kGwMPpmYUwMFTuCwB"}, address, "GetDepositAddress should return the current address")
	}
}

func TestGetAvailableTransferChains(t *testing.T) { //nolint:tparallel // Its currencies are looked up serially on one exchange
	t.Parallel()
	chains, err := newTestExchange(t).GetAvailableTransferChains(t.Context(), currency.XRP)
	require.NoError(t, err, "GetAvailableTransferChains must not error")
	if mockTests {
		assert.Equal(t, []string{"networks/ripple-mainnet"}, chains, "GetAvailableTransferChains should return the currency's network")
	} else {
		assert.NotEmpty(t, chains, "GetAvailableTransferChains should return the currency's networks")
	}

	ex := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":[`+
		`{"currency":"USDC","coinbase_networks":[{"display_name":"Arbitrum","resource_name":"networks/arbitrum-mainnet"},{"display_name":"Solana","resource_name":"networks/solana-mainnet"}]},`+
		`{"currency":"SEI","coinbase_networks":[]},`+
		`{"currency":"USYC"}]}`)
	for _, tc := range []struct {
		c   currency.Code
		exp []string
		err error
	}{
		{c: currency.USDC, exp: []string{"networks/arbitrum-mainnet", "networks/solana-mainnet"}},
		{c: currency.NewCode("SEI"), exp: []string{}},
		{c: currency.NewCode("USYC"), exp: []string{}},
		{c: currency.NewCode("UNLISTEDCOIN"), err: currency.ErrCurrencyNotSupported},
		{c: currency.EMPTYCODE, err: currency.ErrCurrencyCodeEmpty},
	} {
		t.Run(subtestName(tc.c.String()), func(t *testing.T) {
			chains, err := ex.GetAvailableTransferChains(t.Context(), tc.c)
			require.ErrorIsf(t, err, tc.err, "GetAvailableTransferChains must return the expected error for %q", tc.c)
			assert.Equalf(t, tc.exp, chains, "GetAvailableTransferChains should return %q's networks", tc.c)
		})
	}
	_, err = newUnavailableServerExchange(t).GetAvailableTransferChains(t.Context(), currency.XRP)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetAvailableTransferChains should return the request failure")
}

func TestWithdrawCryptocurrencyFunds(t *testing.T) {
	t.Parallel()
	_, err := e.WithdrawCryptocurrencyFunds(t.Context(), nil)
	assert.ErrorIs(t, err, withdraw.ErrRequestCannotBeNil, "WithdrawCryptocurrencyFunds should reject a nil request")

	// The withdrawal and the security key challenge of Deribit's documentation, and the request without and with the
	// challenge confirmed
	const (
		withdrawal   = `{"jsonrpc":"2.0","result":{"address":"2NBqqD5GRJ8wHy1PYyCXTe9ke5226FhavBz","amount":0.4,"created_timestamp":1550571443070,"currency":"BTC","fee":0.0001,"id":1,"priority":0.15,"state":"unconfirmed","updated_timestamp":1550571443070}}`
		challenged   = `{"jsonrpc":"2.0","result":` + testSecurityKeyChallengeResult + `}`
		unconfirmed  = `{"currency":"BTC","amount":0.4,"address":"2NBqqD5GRJ8wHy1PYyCXTe9ke5226FhavBz"}`
		confirmation = `{"currency":"BTC","amount":0.4,"address":"2NBqqD5GRJ8wHy1PYyCXTe9ke5226FhavBz","challenge":"` + testSecurityKeyChallenge + `","authorization_data":`
	)
	for _, tc := range []struct {
		name             string
		oneTimePassword  int64
		idempotencyToken string
		// unconfirmedResult and confirmedResult answer the withdrawal and its confirmation
		unconfirmedResult string
		confirmedResult   string
		// sent holds the params of each withdrawal request expected
		sent []string
		exp  *withdraw.ExchangeResponse
		// challenged expects the challenge to be returned, code Deribit's error, and err a refusal to send the withdrawal
		challenged bool
		code       int64
		err        error
	}{
		{name: "a withdrawal confirmed with its one-time password", oneTimePassword: 602051, unconfirmedResult: challenged, confirmedResult: withdrawal, sent: []string{unconfirmed, confirmation + `"602051"}`}, exp: &withdraw.ExchangeResponse{ID: "1", Status: "unconfirmed"}},
		{name: "a one-time password with leading zeros", oneTimePassword: 51, unconfirmedResult: challenged, confirmedResult: withdrawal, sent: []string{unconfirmed, confirmation + `"000051"}`}, exp: &withdraw.ExchangeResponse{ID: "1", Status: "unconfirmed"}},
		{name: "an idempotency token, repeated by the confirmation", oneTimePassword: 602051, idempotencyToken: "bF1_gfgcsd", unconfirmedResult: challenged, confirmedResult: withdrawal, sent: []string{`{"currency":"BTC","amount":0.4,"address":"2NBqqD5GRJ8wHy1PYyCXTe9ke5226FhavBz","nonce":"bF1_gfgcsd"}`, confirmation + `"602051","nonce":"bF1_gfgcsd"}`}, exp: &withdraw.ExchangeResponse{ID: "1", Status: "unconfirmed"}},
		{name: "an idempotency token with spaces around it", idempotencyToken: " bF1_gfgcsd ", unconfirmedResult: withdrawal, sent: []string{`{"currency":"BTC","amount":0.4,"address":"2NBqqD5GRJ8wHy1PYyCXTe9ke5226FhavBz","nonce":" bF1_gfgcsd "}`}, exp: &withdraw.ExchangeResponse{ID: "1", Status: "unconfirmed"}},
		{name: "a withdrawal Deribit gives a UUID", unconfirmedResult: strings.Replace(withdrawal, `"id":1`, `"id":"01912f4e-8b6a-7c1d-9e2f-3a4b5c6d7e8f"`, 1), sent: []string{unconfirmed}, exp: &withdraw.ExchangeResponse{ID: "01912f4e-8b6a-7c1d-9e2f-3a4b5c6d7e8f", Status: "unconfirmed"}},
		{name: "a withdrawal without a one-time password", unconfirmedResult: challenged, sent: []string{unconfirmed}, challenged: true},
		{name: "a confirmation Deribit refuses", oneTimePassword: 602051, unconfirmedResult: challenged, confirmedResult: `{"jsonrpc":"2.0","error":{"code":13006,"message":"security_error"}}`, sent: []string{unconfirmed, confirmation + `"602051"}`}, code: 13006},
		{name: "a withdrawal Deribit does not challenge", oneTimePassword: 602051, unconfirmedResult: withdrawal, sent: []string{unconfirmed}, exp: &withdraw.ExchangeResponse{ID: "1", Status: "unconfirmed"}},
		{name: "a withdrawal Deribit refuses", oneTimePassword: 602051, unconfirmedResult: `{"jsonrpc":"2.0","error":{"code":10009,"message":"not_enough_funds"}}`, sent: []string{unconfirmed}, code: 10009},
		{name: "an idempotency token under 8 characters", idempotencyToken: "bF1_gfg", unconfirmedResult: withdrawal, err: errInvalidIdempotencyNonce},
		{name: "an idempotency token over 128 characters", idempotencyToken: strings.Repeat("n", 129), unconfirmedResult: withdrawal, err: errInvalidIdempotencyNonce},
	} {
		check := func(t *testing.T, ex *Exchange, sent func() []string) {
			t.Helper()
			req := mockWrapperWithdrawRequest()
			req.OneTimePassword = tc.oneTimePassword
			req.IdempotencyToken = tc.idempotencyToken
			given := *req
			resp, err := ex.WithdrawCryptocurrencyFunds(t.Context(), req)
			assert.Equalf(t, given, *req, "WithdrawCryptocurrencyFunds should leave the request as it was, so it can be sent again, for %s", tc.name)
			switch {
			case tc.exp != nil:
				require.NoErrorf(t, err, "WithdrawCryptocurrencyFunds must not error for %s", tc.name)
				exp := *tc.exp
				exp.Name = ex.Name
				assert.Equalf(t, &exp, resp, "WithdrawCryptocurrencyFunds should return the withdrawal for %s", tc.name)
			case tc.challenged:
				var challenge *SecurityKeyChallengeError
				require.ErrorAsf(t, err, &challenge, "WithdrawCryptocurrencyFunds must return the security key challenge for %s", tc.name)
				assert.Equalf(t, testSecurityKeyChallengeError(), challenge, "WithdrawCryptocurrencyFunds should return the challenge for %s", tc.name)
			case tc.err != nil:
				assert.ErrorIsf(t, err, tc.err, "WithdrawCryptocurrencyFunds should refuse %s", tc.name)
			default:
				var apiErr *APIError
				require.ErrorAsf(t, err, &apiErr, "WithdrawCryptocurrencyFunds must return Deribit's error for %s", tc.name)
				assert.Equalf(t, tc.code, apiErr.Code, "WithdrawCryptocurrencyFunds should return Deribit's error for %s", tc.name)
			}
			requests := sent()
			require.Lenf(t, requests, len(tc.sent), "WithdrawCryptocurrencyFunds must send the expected withdrawal requests for %s", tc.name)
			for i := range requests {
				params, ok := strings.CutPrefix(requests[i], "private/withdraw ")
				assert.Truef(t, ok, "WithdrawCryptocurrencyFunds should send request %d to private/withdraw for %s", i, tc.name)
				assert.JSONEqf(t, tc.sent[i], params, "WithdrawCryptocurrencyFunds should send withdrawal request %d's params for %s", i, tc.name)
			}
		}
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newRequestListingExchange(t, func(_ string, params json.RawMessage) string {
				if strings.Contains(string(params), `"authorization_data"`) {
					return tc.confirmedResult
				}
				return tc.unconfirmedResult
			})
			check(t, ex, sent)
		})
		t.Run(tc.name+" over the websocket", func(t *testing.T) {
			t.Parallel()
			if !mockTests {
				t.Skip("the mock websocket venue's answers are checked in mock mode")
			}
			ex, venue := newWebsocketTestExchange(t)
			venue.answerNext("private/withdraw", tc.unconfirmedResult, tc.confirmedResult)
			before := venue.requestCount()
			check(t, ex, func() []string { return venue.sentSince(before) })
		})
	}

	t.Run("an address on a network with a tag", func(t *testing.T) {
		t.Parallel()
		ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string { return withdrawal })
		req := &withdraw.Request{Exchange: "Deribit", Currency: currency.XRP, Amount: 1.5, Type: withdraw.Crypto, Crypto: withdraw.CryptoRequest{Address: "address", AddressTag: "1234", Chain: "networks/xrp-mainnet"}}
		given := *req
		resp, err := ex.WithdrawCryptocurrencyFunds(t.Context(), req)
		require.NoError(t, err, "WithdrawCryptocurrencyFunds must not error")
		assert.Equal(t, given, *req, "WithdrawCryptocurrencyFunds should leave the request as it was, so it can be sent again")
		assert.Equal(t, &withdraw.ExchangeResponse{Name: ex.Name, ID: "1", Status: "unconfirmed"}, resp, "WithdrawCryptocurrencyFunds should return the withdrawal")
		assert.Equal(t, []string{`private/withdraw {"currency":"XRP","amount":1.5,"address":"address","network":"networks/xrp-mainnet","tag":"1234"}`}, sent(), "WithdrawCryptocurrencyFunds should send the address's network and tag")
	})

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests && !e.HTTPRecording {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		req := mockWrapperWithdrawRequest()
		req.Amount = 0.0001
		req.Crypto.Address = liveForeignAddress
		_, err := e.WithdrawCryptocurrencyFunds(t.Context(), req)
		requireRefusedOnMerits(t, err, "WithdrawCryptocurrencyFunds")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded replies are checked in mock mode")
		}
		resp, err := e.WithdrawCryptocurrencyFunds(t.Context(), mockWrapperWithdrawRequest())
		require.NoError(t, err, "WithdrawCryptocurrencyFunds must not error")
		assert.Equal(t, &withdraw.ExchangeResponse{Name: e.Name, ID: "1", Status: "cancelled"}, resp, "WithdrawCryptocurrencyFunds should return the withdrawal")
	})
}

func TestWithdrawFiatFunds(t *testing.T) {
	t.Parallel()
	_, err := e.WithdrawFiatFunds(t.Context(), &withdraw.Request{})
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "WithdrawFiatFunds should not be supported")
}

func TestWithdrawFiatFundsToInternationalBank(t *testing.T) {
	t.Parallel()
	_, err := e.WithdrawFiatFundsToInternationalBank(t.Context(), &withdraw.Request{})
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "WithdrawFiatFundsToInternationalBank should not be supported")
}

// linearPerpetualPairs are the two pairs BTC_USDC-PERPETUAL makes, split at its first punctuation and at its dash
var linearPerpetualPairs = currency.Pairs{
	currency.NewPairWithDelimiter("BTC", "USDC-PERPETUAL", currency.DashDelimiter),
	currency.NewPairWithDelimiter("BTC_USDC", "PERPETUAL", currency.DashDelimiter),
}

// openOrClosedOrder returns a limit order as Deribit's replies hold one, with just the fields these tests need
func openOrClosedOrder(orderID, instrument, state string) string {
	return `{"order_id":"` + orderID + `","order_state":"` + state + `","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"` + instrument + `","direction":"buy","amount":0.02,"price":48000}`
}

// testLinearPerpetualListing checks that a listing returns a linear perpetual's order under whichever of its pairs is
// asked for, or once, under the last of them, when both are. state is Deribit's name for the status, and one and both
// are the requests the listing sends for one of the pairs, and for both with ETH-PERPETUAL between them and
// BTC-PERPETUAL after them
func testLinearPerpetualListing(t *testing.T, list func(*Exchange, context.Context, *order.MultiOrderRequest) (order.FilteredOrders, error), state string, status order.Status, one, both []string) {
	t.Helper()
	eth := currency.NewPairWithDelimiter("ETH", perpString, currency.DashDelimiter)
	btc := currency.NewPairWithDelimiter("BTC", perpString, currency.DashDelimiter)
	for i, pair := range linearPerpetualPairs {
		for _, tc := range []struct {
			name  string
			pairs currency.Pairs
			sent  []string
			// listed holds the pairs the orders are returned under
			listed currency.Pairs
		}{
			{name: "a linear perpetual of base ", pairs: currency.Pairs{pair}, sent: one, listed: currency.Pairs{pair}},
			{name: "both pairs of a linear perpetual, the last of base ", pairs: currency.Pairs{linearPerpetualPairs[1-i], eth, pair, btc}, sent: both, listed: currency.Pairs{pair, eth, btc}},
		} {
			t.Run(tc.name+pair.Base.String(), func(t *testing.T) {
				t.Parallel()
				ex, sent := newRequestListingExchange(t, func(_ string, params json.RawMessage) string {
					var req OpenOrdersByInstrumentRequest
					assert.NoError(t, json.Unmarshal(params, &req), "Decoding the instrument requested should not error")
					return `{"jsonrpc":"2.0","result":[` + openOrClosedOrder(req.InstrumentName+" order", req.InstrumentName, state) + `]}`
				})
				orders, err := list(ex, t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType, Pairs: tc.pairs})
				require.NoError(t, err, "the listing must not error")
				assert.Equal(t, tc.sent, sent(), "the listing should name each perpetual as Deribit does")
				var exp order.FilteredOrders
				for i, instrument := range []string{"BTC_USDC-PERPETUAL", "ETH-PERPETUAL", "BTC-PERPETUAL"}[:len(tc.listed)] {
					exp = append(exp, order.Detail{Exchange: ex.Name, OrderID: instrument + " order", Pair: tc.listed[i], AssetType: asset.Futures, Side: order.Buy, Type: order.Limit, Status: status, TimeInForce: order.GoodTillCancel, Price: 48000, Amount: 0.02, RemainingAmount: 0.02})
				}
				assert.Equal(t, exp, orders, "the listing should return each order once, under the last pair that names its instrument")
			})
		}
	}
}

func TestGetActiveOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetActiveOrders(t.Context(), nil)
	assert.ErrorIs(t, err, order.ErrGetOrdersRequestIsNil, "GetActiveOrders should reject a nil request")

	// Deribit's documented open order, as an order of each instrument requested
	perPair := newWrapperServerExchange(t, func(_ string, params json.RawMessage) string {
		var req OpenOrdersByInstrumentRequest
		if !assert.NoError(t, json.Unmarshal(params, &req), "Decoding the open orders request should not error") {
			return `{"jsonrpc":"2.0","error":{"code":-32602,"message":"Invalid params"}}`
		}
		return `{"jsonrpc":"2.0","result":[{"time_in_force":"good_til_cancelled","reduce_only":false,"price":0.0028,"post_only":false,"order_type":"limit","order_state":"open","order_id":"` + req.InstrumentName + `-146062","max_show":10,"last_update_timestamp":1550050597136,"label":"fooBar","instrument_name":"` + req.InstrumentName + `","filled_amount":0,"direction":"buy","creation_timestamp":1550050597036,"average_price":0,"amount":10,` + mockOtherOrderFields + `},` +
			`{"time_in_force":"good_til_cancelled","price":0.0029,"order_type":"limit","order_state":"open","order_id":"` + req.InstrumentName + `-146063","last_update_timestamp":1550050597136,"label":"fooBar","instrument_name":"` + req.InstrumentName + `","filled_amount":5,"direction":"buy","creation_timestamp":1550050597036,"average_price":0.0027,"amount":20,` + mockOtherOrderFields + `}]}`
	})
	pairs := currency.Pairs{wrapperTestPair(t, asset.Futures), currency.NewPairWithDelimiter("ETH", perpString, currency.DashDelimiter)}
	open, err := perPair.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType, Pairs: pairs})
	require.NoError(t, err, "GetActiveOrders must not error for several pairs")
	expOpen := make(order.FilteredOrders, 0, 2*len(pairs))
	for _, pair := range pairs {
		unfilled := order.Detail{Exchange: perPair.Name, OrderID: pair.String() + "-146062", ClientOrderID: "fooBar", Pair: pair, AssetType: asset.Futures, Side: order.Buy, Type: order.Limit, Status: order.Open, TimeInForce: order.GoodTillCancel, Price: 0.0028, Amount: 10, RemainingAmount: 10, Date: time.UnixMilli(1550050597036), LastUpdated: time.UnixMilli(1550050597136)}
		partlyFilled := unfilled
		partlyFilled.OrderID, partlyFilled.Status, partlyFilled.Price = pair.String()+"-146063", order.PartiallyFilled, 0.0029
		partlyFilled.Amount, partlyFilled.ExecutedAmount, partlyFilled.RemainingAmount, partlyFilled.AverageExecutedPrice = 20, 5, 15, 0.0027
		expOpen = append(expOpen, unfilled, partlyFilled)
	}
	assert.Equal(t, expOpen, open, "GetActiveOrders should return every requested pair's open orders")

	t.Run("the second of two pairs alone holding open orders", func(t *testing.T) {
		t.Parallel()
		ex, sent := newRequestListingExchange(t, func(_ string, params json.RawMessage) string {
			if strings.Contains(string(params), "BTC-PERPETUAL") {
				return `{"jsonrpc":"2.0","result":[]}`
			}
			return `{"jsonrpc":"2.0","result":[{"order_id":"ETH-1","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"ETH-PERPETUAL","direction":"buy","amount":10,"price":3000}]}`
		})
		orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType, Pairs: pairs})
		require.NoError(t, err, "GetActiveOrders must not error for a pair without open orders")
		exp := order.FilteredOrders{{Exchange: ex.Name, OrderID: "ETH-1", Pair: pairs[1], AssetType: asset.Futures, Side: order.Buy, Type: order.Limit, Status: order.Open, TimeInForce: order.GoodTillCancel, Price: 3000, Amount: 10, RemainingAmount: 10}}
		assert.Equal(t, exp, orders, "GetActiveOrders should return the open orders of the pair after one without any")
		assert.Equal(t, []string{`private/get_open_orders_by_instrument {"instrument_name":"BTC-PERPETUAL"}`, `private/get_open_orders_by_instrument {"instrument_name":"ETH-PERPETUAL"}`}, sent(), "GetActiveOrders should ask for each pair's open orders")
	})

	requests := func(instrument string) []string {
		return []string{`private/get_open_orders_by_instrument {"instrument_name":"` + instrument + `"}`}
	}
	linear := requests("BTC_USDC-PERPETUAL")
	testLinearPerpetualListing(t, (*Exchange).GetActiveOrders, "open", order.Open, linear, slices.Concat(linear, requests("ETH-PERPETUAL"), requests("BTC-PERPETUAL")))

	t.Run("speed bumped order", func(t *testing.T) {
		t.Parallel()
		// An open order listing can hold an order waiting out its speed bump
		ex := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":[{"instrument_name":"BTC-PERPETUAL","order_id":"open","order_type":"limit","order_state":"open","direction":"buy","time_in_force":"good_til_cancelled","price":80000,"amount":20},`+
			`{"instrument_name":"BTC-PERPETUAL","order_id":"bumped","order_type":"limit","order_state":"speed_bumped","direction":"buy","time_in_force":"good_til_cancelled","price":80000,"amount":20,"filled_amount":10}]}`)
		orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{wrapperTestPair(t, asset.Futures)}})
		require.NoError(t, err, "GetActiveOrders must not error for a listing holding a speed bumped order")
		statuses := make(map[string]order.Status, len(orders))
		for i := range orders {
			statuses[orders[i].OrderID] = orders[i].Status
		}
		assert.Equal(t, map[string]order.Status{"open": order.Open, "bumped": order.PartiallyFilled}, statuses, "GetActiveOrders should return a speed bumped order as an open one")
	})

	t.Run("partly filled quote", func(t *testing.T) {
		t.Parallel()
		ex := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":[{"instrument_name":"BTC-PERPETUAL","order_id":"146475","quote":true,"quote_id":"1","quote_set_id":"futures","order_type":"limit","order_state":"open","direction":"buy","time_in_force":"good_til_cancelled","price":3886.5,"average_price":3659.8,"amount":100,"filled_amount":60,"creation_timestamp":1550661808761,"last_update_timestamp":1550661808761}]}`)
		exp := order.FilteredOrders{{Exchange: ex.Name, OrderID: "146475", Pair: wrapperTestPair(t, asset.Futures), AssetType: asset.Futures, Side: order.Buy, Type: order.Limit, Status: order.PartiallyFilled, TimeInForce: order.GoodTillCancel, Price: 3886.5, Amount: 100, ExecutedAmount: 60, RemainingAmount: 40, AverageExecutedPrice: 3659.8, Date: time.UnixMilli(1550661808761), LastUpdated: time.UnixMilli(1550661808761)}}
		for name, pairs := range map[string]currency.Pairs{"every pair": nil, "the quote's pair": {wrapperTestPair(t, asset.Futures)}} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType, Pairs: pairs})
				require.NoError(t, err, "GetActiveOrders must not error for a listing holding a quote")
				assert.Equal(t, exp, orders, "GetActiveOrders should return a quote's amount as the open orders listing gives it")
			})
		}
	})

	t.Run("every pair of an asset", func(t *testing.T) {
		t.Parallel()
		for a, tc := range map[asset.Item]struct{ kind, instrument string }{
			asset.Spot:        {kind: KindSpot, instrument: "SOL_USDC"},
			asset.Futures:     {kind: KindFuture, instrument: "BTC-PERPETUAL"},
			asset.Options:     {kind: KindOption, instrument: "XRP_USDC-31OCT26-0d625-C"},
			asset.FutureCombo: {kind: KindFutureCombo, instrument: "BTC-FS-27NOV26_PERP"},
			asset.OptionCombo: {kind: KindOptionCombo, instrument: "ETH_USDC-PS-21OCT26-2420_2400"},
		} {
			t.Run(a.String(), func(t *testing.T) {
				t.Parallel()
				listed := func(id string) string {
					return `{"order_id":"` + id + `","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"` + tc.instrument + `","label":"` + mockWrapperLabel + `","direction":"buy","amount":10,"price":0.003,` + mockOtherOrderFields + `}`
				}
				ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
					return `{"jsonrpc":"2.0","result":[` + listed("18") + `,` + listed("17") + `]}`
				})
				orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: a, Side: order.AnySide, Type: order.AnyType})
				require.NoErrorf(t, err, "GetActiveOrders must not error for every %s pair", a)
				assert.Equalf(t, []string{`private/get_open_orders {"kind":"` + tc.kind + `"}`}, sent(), "GetActiveOrders should ask for the open orders of %s instruments alone", a)
				ids := make([]string, len(orders))
				for i := range orders {
					ids[i] = orders[i].OrderID
				}
				assert.Equalf(t, []string{"18", "17"}, ids, "GetActiveOrders should return every open order listed for %s instruments, as listed", a)
			})
		}
	})

	t.Run("every open order listed, in the order listed", func(t *testing.T) {
		t.Parallel()
		// One more order than the 20 a history page returns by default, untriggered stops among them, updated out of order
		btc := wrapperTestPair(t, asset.Futures)
		listed := make([]string, 0, 21)
		exp := make(order.FilteredOrders, 0, 21)
		for i := 21; i > 0; i-- {
			updated := 1797811200000 + int64(i%4)*1000
			detail := order.Detail{OrderID: strconv.Itoa(i), ClientOrderID: mockWrapperLabel, Pair: btc, AssetType: asset.Futures, Side: order.Buy, Type: order.Limit, Status: order.Open, TimeInForce: order.GoodTillCancel, Price: 9000, Amount: 10, RemainingAmount: 10, Date: time.UnixMilli(1797811200000), LastUpdated: time.UnixMilli(updated)}
			state, fields := `"order_type":"limit","order_state":"open"`, mockOtherOrderFields
			if i%3 == 0 {
				detail.Type, detail.Status, detail.TriggerPrice = order.StopLimit, order.Pending, 8800
				state = `"order_type":"stop_limit","order_state":"untriggered","trigger_price":8800`
				fields = strings.Replace(fields, `"triggered":true`, `"triggered":false`, 1)
			}
			listed = append(listed, `{"order_id":"`+detail.OrderID+`",`+state+`,"time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","label":"`+mockWrapperLabel+`","direction":"buy","amount":10,"price":9000,"creation_timestamp":1797811200000,"last_update_timestamp":`+strconv.FormatInt(updated, 10)+`,`+fields+`}`)
			exp = append(exp, detail)
		}
		for _, tc := range []struct {
			name, sent string
			pairs      currency.Pairs
		}{
			{name: "every pair", sent: `private/get_open_orders {"kind":"future"}`},
			{name: "a pair", sent: `private/get_open_orders_by_instrument {"instrument_name":"BTC-PERPETUAL"}`, pairs: currency.Pairs{btc}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
					return `{"jsonrpc":"2.0","result":[` + strings.Join(listed, ",") + `]}`
				})
				orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType, Pairs: tc.pairs})
				require.NoError(t, err, "GetActiveOrders must not error")
				assert.Equal(t, []string{tc.sent}, sent(), "GetActiveOrders should ask once for the instruments' open orders")
				want := slices.Clone(exp)
				for i := range want {
					want[i].Exchange = ex.Name
				}
				assert.Equal(t, want, orders, "GetActiveOrders should return every open order listed, in the order listed")
			})
		}
	})

	t.Run("refused", func(t *testing.T) {
		t.Parallel()
		btc := wrapperTestPair(t, asset.Futures)
		byPair := `private/get_open_orders_by_instrument {"instrument_name":"BTC-PERPETUAL"}`
		for _, tc := range []struct {
			name  string
			a     asset.Item
			pairs currency.Pairs
			sent  []string
			err   error
		}{
			{name: "an asset Deribit does not trade", a: asset.Margin, err: asset.ErrNotSupported},
			{name: "an empty pair", a: asset.Futures, pairs: currency.Pairs{currency.EMPTYPAIR}, err: currency.ErrCurrencyPairEmpty},
			{name: "every pair, by Deribit", a: asset.Futures, sent: []string{`private/get_open_orders {"kind":"future"}`}, err: request.ErrAuthRequestFailed},
			{name: "the first of two pairs, by Deribit", a: asset.Futures, pairs: currency.Pairs{btc, currency.NewPairWithDelimiter("ETH", perpString, currency.DashDelimiter)}, sent: []string{byPair}, err: request.ErrAuthRequestFailed},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
					return `{"jsonrpc":"2.0","error":{"code":13009,"message":"unauthorized"}}`
				})
				orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: tc.a, Side: order.AnySide, Type: order.AnyType, Pairs: tc.pairs})
				assert.ErrorIsf(t, err, tc.err, "GetActiveOrders should return the refusal of %s", tc.name)
				assert.Nil(t, orders, "GetActiveOrders should return no orders with an error")
				assert.Equalf(t, tc.sent, sent(), "GetActiveOrders should send the requests expected for %s", tc.name)
			})
		}
	})

	t.Run("a side, type or time window filtered from the whole listing", func(t *testing.T) {
		t.Parallel()
		btc := currency.Pairs{wrapperTestPair(t, asset.Futures)}
		every, pairs := `private/get_open_orders {"kind":"future"}`, `private/get_open_orders_by_instrument {"instrument_name":"BTC-PERPETUAL"}`
		for _, tc := range []struct {
			name, sent string
			req        *order.MultiOrderRequest
			exp        []string
		}{
			{name: "a type", sent: every, req: &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.Limit}, exp: []string{"1", "2"}},
			{name: "a side", sent: every, req: &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.Buy, Type: order.AnyType}, exp: []string{"1", "3"}},
			{name: "a side and a type", sent: every, req: &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.Buy, Type: order.StopLimit}, exp: []string{"3"}},
			{name: "a side and a type of a pair's orders", sent: pairs, req: &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.Sell, Type: order.Limit, Pairs: btc}, exp: []string{"2"}},
			{name: "a time window", sent: every, req: &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType, StartTime: time.UnixMilli(1550054000000), EndTime: time.UnixMilli(1550058000000)}, exp: []string{"2", "3"}},
			{name: "a side and a time window of a pair's orders", sent: pairs, req: &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.Buy, Type: order.AnyType, StartTime: time.UnixMilli(1550050000000), EndTime: time.UnixMilli(1550055000000), Pairs: btc}, exp: []string{"1"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
					return `{"jsonrpc":"2.0","result":[{"order_id":"1","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":10,"price":9000,"creation_timestamp":1550050597036},` +
						`{"order_id":"2","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"sell","amount":10,"price":9100,"creation_timestamp":1550054197036},` +
						`{"order_id":"3","order_state":"untriggered","order_type":"stop_limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":10,"price":9200,"creation_timestamp":1550057797036,"trigger":"mark_price","trigger_price":9150,"triggered":false}]}`
				})
				orders, err := ex.GetActiveOrders(t.Context(), tc.req)
				require.NoError(t, err, "GetActiveOrders must not error")
				assert.Equal(t, []string{tc.sent}, sent(), "GetActiveOrders should ask for every open order of the instruments")
				ids := make([]string, len(orders))
				for i := range orders {
					ids[i] = orders[i].OrderID
				}
				assert.Equal(t, tc.exp, ids, "GetActiveOrders should return the orders the request's side, type and time window select")
			})
		}
	})

	t.Run("take profit limit orders", func(t *testing.T) {
		t.Parallel()
		ex := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":[{"order_id":"1","order_state":"open","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"sell","amount":10,"price":9000,"creation_timestamp":1550050597036},`+
			`{"order_id":"2","order_state":"untriggered","order_type":"take_limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"sell","amount":10,"price":9100,"creation_timestamp":1550054197036,"trigger":"mark_price","trigger_price":9150,"triggered":false}]}`)
		orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.TakeProfitLimit})
		require.NoError(t, err, "GetActiveOrders must not error for take profit limit orders")
		exp := order.FilteredOrders{{Exchange: ex.Name, OrderID: "2", Pair: wrapperTestPair(t, asset.Futures), AssetType: asset.Futures, Side: order.Sell, Type: order.TakeProfitLimit, Status: order.Pending, TimeInForce: order.GoodTillCancel, Price: 9100, TriggerPrice: 9150, Amount: 10, RemainingAmount: 10, Date: time.UnixMilli(1550054197036)}}
		assert.Equal(t, exp, orders, "GetActiveOrders should return the take profit limit order alone")
	})

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		// liveTestOrderID is the order ID of an open BTC-PERPETUAL order of the account's; please supply your own for live
		// testing
		liveTestOrderID := ""
		if liveTestOrderID == "" {
			t.Skip("liveTestOrderID names no open order of the account's to look for")
		}
		if canManipulateRealOrders {
			t.Skip("the cancel-all tests cancel the account's open orders when canManipulateRealOrders is set")
		}
		btc := wrapperTestPair(t, asset.Futures)
		for name, pairs := range map[string]currency.Pairs{"every pair": nil, "the order's pair": {btc}} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				orders, err := e.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType, Pairs: pairs})
				require.NoError(t, err, "GetActiveOrders must not error")
				i := slices.IndexFunc(orders, func(d order.Detail) bool { return d.OrderID == liveTestOrderID })
				require.NotEqual(t, -1, i, "GetActiveOrders must return the open order")
				exp := &order.Detail{Exchange: e.Name, OrderID: liveTestOrderID, Pair: btc, AssetType: asset.Futures}
				assert.Equal(t, exp, &order.Detail{Exchange: orders[i].Exchange, OrderID: orders[i].OrderID, Pair: orders[i].Pair, AssetType: orders[i].AssetType}, "GetActiveOrders should return the order looked for")
				assert.NotEqual(t, order.UnknownSide, orders[i].Side, "GetActiveOrders should return the order's side")
				assert.NotEqual(t, order.UnknownType, orders[i].Type, "GetActiveOrders should return the order's type")
				assert.Contains(t, []order.Status{order.Open, order.PartiallyFilled, order.Pending}, orders[i].Status, "GetActiveOrders should return the status of an open, partly filled or untriggered order")
				assert.False(t, orders[i].Date.IsZero(), "GetActiveOrders should return the order's creation time")
			})
		}
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		orders, err := e.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType})
		require.NoError(t, err, "GetActiveOrders must not error for every pair")
		labelled, err := currency.NewPairFromString(mockWrapperLabelInstrument)
		require.NoError(t, err, "NewPairFromString must not error")
		labelledOrders, err := e.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Options, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{labelled}})
		require.NoError(t, err, "GetActiveOrders must not error for a pair")
		filteredOrders, err := e.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.Sell, Type: order.AnyType, Pairs: currency.Pairs{wrapperTestPair(t, asset.Futures)}})
		require.NoError(t, err, "GetActiveOrders must not error for a filtered pair")
		if e.HTTPRecording {
			return
		}
		// The recorded replies answer every open orders request with Deribit's documented example, an option order
		exp := order.FilteredOrders{{
			Exchange:        e.Name,
			OrderID:         "146062",
			ClientOrderID:   "fooBar",
			Pair:            labelled,
			AssetType:       asset.Options,
			Side:            order.Buy,
			Type:            order.Limit,
			Status:          order.Open,
			TimeInForce:     order.GoodTillCancel,
			Price:           0.0028,
			Amount:          10,
			RemainingAmount: 10,
			Date:            time.UnixMilli(1550050597036),
			LastUpdated:     time.UnixMilli(1550050597036),
		}}
		assert.Equal(t, exp, orders, "GetActiveOrders should convert every field of the open order")
		assert.Equal(t, exp, labelledOrders, "GetActiveOrders should return every field of the pair's open order")
		assert.Empty(t, filteredOrders, "GetActiveOrders should filter out other pairs' and sides' orders")
	})
}

func TestGetOrderHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType})
	assert.ErrorIs(t, err, currency.ErrCurrencyPairsEmpty, "GetOrderHistory should require pairs")
	t.Run("a nil request", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetOrderHistory(t.Context(), nil)
		assert.ErrorIs(t, err, order.ErrGetOrdersRequestIsNil, "GetOrderHistory should reject a nil request")
	})
	for name, tc := range map[string]struct {
		a    asset.Item
		pair currency.Pair
		err  error
	}{
		"an empty pair":                   {a: asset.Futures, pair: currency.EMPTYPAIR, err: currency.ErrCurrencyPairEmpty},
		"an asset Deribit does not trade": {a: asset.Margin, pair: wrapperTestPair(t, asset.Futures), err: asset.ErrNotSupported},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string { return `{"jsonrpc":"2.0","result":[]}` })
			orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: tc.a, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{tc.pair}})
			assert.ErrorIsf(t, err, tc.err, "GetOrderHistory should reject %s", name)
			assert.Nilf(t, orders, "GetOrderHistory should return no orders for %s", name)
			assert.Emptyf(t, sent(), "GetOrderHistory should send nothing for %s", name)
		})
	}

	historyOrder := func(orderID string, updated int64) string {
		return `{"order_id":"` + orderID + `","order_state":"filled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","label":"` + mockWrapperLabel + `","direction":"buy","amount":40,"filled_amount":40,"price":3886.5,"average_price":3659.8,"creation_timestamp":1550661808761,"last_update_timestamp":` + strconv.FormatInt(updated, 10) + `,` + mockOtherOrderFields + `}`
	}
	btcRecent := OrderHistoryByInstrumentRequest{InstrumentName: "BTC-PERPETUAL", Count: maximumTradingCount, IncludeOld: true, IncludeUnfilled: true}
	btcHistorical, ethRecent, ethHistorical := btcRecent, btcRecent, btcRecent
	btcHistorical.Historical = true
	ethRecent.InstrumentName = "ETH-PERPETUAL"
	ethHistorical.InstrumentName, ethHistorical.Historical = "ETH-PERPETUAL", true
	const cancelledOrder = `{"order_id":"145000","order_state":"cancelled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","label":"never filled","direction":"sell","post_only":true,"amount":30,"filled_amount":0,"price":3990,"average_price":0,"creation_timestamp":1550599000000,"last_update_timestamp":1550600000000,` + mockOtherOrderFields + `}`
	const stopLimitOrder = `{"order_id":"ETH-145001","order_state":"filled","order_type":"stop_limit","time_in_force":"good_til_cancelled","instrument_name":"ETH-PERPETUAL","label":"stop","direction":"sell","reduce_only":true,"amount":20,"filled_amount":20,"price":140,"average_price":139.5,"trigger_price":145,"creation_timestamp":1550499000000,"last_update_timestamp":1550500000000,` + mockOtherOrderFields + `}`
	// Order 146476 is both a recent and a historical record, whose update times tell them apart
	pages := map[OrderHistoryByInstrumentRequest]string{
		btcRecent:     "[" + historyOrder("146475", 1550661808761) + "," + historyOrder("146476", 1550661900000) + "]",
		btcHistorical: "[" + historyOrder("146476", 1550661800000) + "," + cancelledOrder + "]",
		ethRecent:     "[]",
		ethHistorical: "[" + stopLimitOrder + "]",
	}
	var sentMtx sync.Mutex
	var sent []OrderHistoryByInstrumentRequest
	ex := newWrapperServerExchange(t, func(_ string, params json.RawMessage) string {
		var req OrderHistoryByInstrumentRequest
		if !assert.NoError(t, json.Unmarshal(params, &req), "Decoding the order history request should not error") {
			return `{"jsonrpc":"2.0","error":{"code":-32602,"message":"Invalid params"}}`
		}
		sentMtx.Lock()
		sent = append(sent, req)
		sentMtx.Unlock()
		page, ok := pages[req]
		if !ok {
			return `{"jsonrpc":"2.0","error":{"code":-32602,"message":"Invalid params"}}`
		}
		return `{"jsonrpc":"2.0","result":` + page + `}`
	})
	historyReq := &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{wrapperTestPair(t, asset.Futures), currency.NewPairWithDelimiter("ETH", perpString, currency.DashDelimiter)}}
	merged, err := ex.GetOrderHistory(t.Context(), historyReq)
	require.NoError(t, err, "GetOrderHistory must not error for recent and historical orders")
	sentMtx.Lock()
	assert.Equal(t, []OrderHistoryByInstrumentRequest{btcRecent, btcHistorical, ethRecent, ethHistorical}, sent, "GetOrderHistory should ask for each pair's recent and then historical orders")
	sentMtx.Unlock()
	filled := order.Detail{Exchange: ex.Name, OrderID: "146475", ClientOrderID: mockWrapperLabel, Pair: historyReq.Pairs[0], AssetType: asset.Futures, Side: order.Buy, Type: order.Limit, Status: order.Filled, TimeInForce: order.GoodTillCancel, Price: 3886.5, Amount: 40, ExecutedAmount: 40, AverageExecutedPrice: 3659.8, Date: time.UnixMilli(1550661808761), LastUpdated: time.UnixMilli(1550661808761)}
	recent := filled
	recent.OrderID, recent.LastUpdated = "146476", time.UnixMilli(1550661900000)
	neverFilled := order.Detail{Exchange: ex.Name, OrderID: "145000", ClientOrderID: "never filled", Pair: historyReq.Pairs[0], AssetType: asset.Futures, Side: order.Sell, Type: order.Limit, Status: order.Cancelled, TimeInForce: order.GoodTillCancel | order.PostOnly, Price: 3990, Amount: 30, RemainingAmount: 30, Date: time.UnixMilli(1550599000000), LastUpdated: time.UnixMilli(1550600000000)}
	stopLimit := order.Detail{Exchange: ex.Name, OrderID: "ETH-145001", ClientOrderID: "stop", Pair: historyReq.Pairs[1], AssetType: asset.Futures, Side: order.Sell, Type: order.StopLimit, Status: order.Filled, TimeInForce: order.GoodTillCancel, ReduceOnly: true, Price: 140, TriggerPrice: 145, Amount: 20, ExecutedAmount: 20, AverageExecutedPrice: 139.5, Date: time.UnixMilli(1550499000000), LastUpdated: time.UnixMilli(1550500000000)}
	assert.Equal(t, order.FilteredOrders{filled, recent, neverFilled, stopLimit}, merged, "GetOrderHistory should return each pair's recent and historical orders, each once and as its recent record when it has one")

	for _, tc := range []struct {
		name       string
		side       order.Side
		orderType  order.Type
		start, end time.Time
		exp        order.FilteredOrders
	}{
		{name: "a side", side: order.Sell, orderType: order.AnyType, exp: order.FilteredOrders{neverFilled, stopLimit}},
		{name: "a type", side: order.AnySide, orderType: order.StopLimit, exp: order.FilteredOrders{stopLimit}},
		{name: "a time window", side: order.AnySide, orderType: order.AnyType, start: time.UnixMilli(1550598000000), end: time.UnixMilli(1550662000000), exp: order.FilteredOrders{filled, recent, neverFilled}},
		{name: "a side and a time window", side: order.Sell, orderType: order.AnyType, start: time.UnixMilli(1550598000000), end: time.UnixMilli(1550662000000), exp: order.FilteredOrders{neverFilled}},
	} {
		t.Run(tc.name+" filtered from the whole history", func(t *testing.T) {
			t.Parallel()
			ex, sent := newRequestListingExchange(t, func(_ string, params json.RawMessage) string {
				var req OrderHistoryByInstrumentRequest
				assert.NoError(t, json.Unmarshal(params, &req), "Decoding the order history request should not error")
				return `{"jsonrpc":"2.0","result":` + cmp.Or(pages[req], "null") + `}`
			})
			orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: tc.side, Type: tc.orderType, StartTime: tc.start, EndTime: tc.end, Pairs: historyReq.Pairs})
			require.NoError(t, err, "GetOrderHistory must not error")
			for i := range tc.exp {
				tc.exp[i].Exchange = ex.Name
			}
			assert.Equal(t, tc.exp, orders, "GetOrderHistory should return the orders the request's side, type and time window select")
			assert.Len(t, sent(), 4, "GetOrderHistory should ask for each pair's recent and historical orders whatever it filters")
		})
	}
	requests := func(instrument string) []string {
		recent := `private/get_order_history_by_instrument {"instrument_name":"` + instrument + `","count":1000,"include_old":true,"include_unfilled":true`
		return []string{recent + "}", recent + `,"historical":true}`}
	}
	linear := requests("BTC_USDC-PERPETUAL")
	testLinearPerpetualListing(t, (*Exchange).GetOrderHistory, "cancelled", order.Cancelled, linear, slices.Concat(linear, requests("ETH-PERPETUAL"), linear, requests("BTC-PERPETUAL")))
	t.Run("a pair requested twice", func(t *testing.T) {
		t.Parallel()
		ex, sent := newRequestListingExchange(t, func(_ string, params json.RawMessage) string {
			var req OrderHistoryByInstrumentRequest
			assert.NoError(t, json.Unmarshal(params, &req), "Decoding the order history request should not error")
			return `{"jsonrpc":"2.0","result":` + cmp.Or(pages[req], "null") + `}`
		})
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{historyReq.Pairs[0], historyReq.Pairs[0]}})
		require.NoError(t, err, "GetOrderHistory must not error for a pair requested twice")
		exp := order.FilteredOrders{filled, recent, neverFilled}
		for i := range exp {
			exp[i].Exchange = ex.Name
		}
		assert.Equal(t, exp, orders, "GetOrderHistory should return each of a repeated pair's orders once")
		assert.Len(t, sent(), 4, "GetOrderHistory should ask for each requested pair's recent and historical orders")
	})
	for name, historical := range map[string]bool{"recent orders failing": false, "historical orders failing": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			failing := newWrapperServerExchange(t, func(_ string, params json.RawMessage) string {
				var req OrderHistoryByInstrumentRequest
				if assert.NoError(t, json.Unmarshal(params, &req), "Decoding the order history request should not error") && req.Historical != historical {
					return `{"jsonrpc":"2.0","result":[]}`
				}
				return `{"jsonrpc":"2.0","error":{"code":10001,"message":"error"}}`
			})
			_, err := failing.GetOrderHistory(t.Context(), historyReq)
			var apiErr *APIError
			assert.ErrorAsf(t, err, &apiErr, "GetOrderHistory should return the failure of the request for historical %t orders", historical)
		})
	}

	t.Run("filled quote", func(t *testing.T) {
		t.Parallel()
		quoted := newWrapperServerExchange(t, func(_ string, params json.RawMessage) string {
			var req OrderHistoryByInstrumentRequest
			if assert.NoError(t, json.Unmarshal(params, &req), "Decoding the order history request should not error") && req.Historical {
				return `{"jsonrpc":"2.0","result":[]}`
			}
			return `{"jsonrpc":"2.0","result":[{"order_id":"146475","quote":true,"quote_id":"1","quote_set_id":"futures","order_state":"filled","order_type":"limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"buy","amount":40,"filled_amount":40,"price":3886.5,"average_price":3659.8,"creation_timestamp":1550661808761,"last_update_timestamp":1550661808761}]}`
		})
		orders, err := quoted.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{wrapperTestPair(t, asset.Futures)}})
		require.NoError(t, err, "GetOrderHistory must not error for a filled quote")
		exp := order.FilteredOrders{{Exchange: quoted.Name, OrderID: "146475", Pair: wrapperTestPair(t, asset.Futures), AssetType: asset.Futures, Side: order.Buy, Type: order.Limit, Status: order.Filled, TimeInForce: order.GoodTillCancel, Price: 3886.5, Amount: 40, ExecutedAmount: 40, AverageExecutedPrice: 3659.8, Date: time.UnixMilli(1550661808761), LastUpdated: time.UnixMilli(1550661808761)}}
		assert.Equal(t, exp, orders, "GetOrderHistory should return a quote's amount as the order history gives it")
	})

	t.Run("take profit limit orders", func(t *testing.T) {
		t.Parallel()
		ex := newWrapperServerExchange(t, func(_ string, params json.RawMessage) string {
			var req OrderHistoryByInstrumentRequest
			if assert.NoError(t, json.Unmarshal(params, &req), "Decoding the order history request should not error") && req.Historical {
				return `{"jsonrpc":"2.0","result":[]}`
			}
			return `{"jsonrpc":"2.0","result":[` + historyOrder("146475", 1550661808761) +
				`,{"order_id":"146476","order_state":"cancelled","order_type":"take_limit","time_in_force":"good_til_cancelled","instrument_name":"BTC-PERPETUAL","direction":"sell","amount":10,"filled_amount":0,"price":4000,"creation_timestamp":1550661800000,"last_update_timestamp":1550661900000,"trigger":"mark_price","trigger_price":3990,"triggered":false}]}`
		})
		btc := wrapperTestPair(t, asset.Futures)
		orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.TakeProfitLimit, Pairs: currency.Pairs{btc}})
		require.NoError(t, err, "GetOrderHistory must not error for take profit limit orders")
		exp := order.FilteredOrders{{Exchange: ex.Name, OrderID: "146476", Pair: btc, AssetType: asset.Futures, Side: order.Sell, Type: order.TakeProfitLimit, Status: order.Cancelled, TimeInForce: order.GoodTillCancel, Price: 4000, TriggerPrice: 3990, Amount: 10, RemainingAmount: 10, Date: time.UnixMilli(1550661800000), LastUpdated: time.UnixMilli(1550661900000)}}
		assert.Equal(t, exp, orders, "GetOrderHistory should return the take profit limit order alone")
	})

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	pair := wrapperTestPair(t, asset.Futures)
	orders, err := e.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{pair}})
	require.NoError(t, err, "GetOrderHistory must not error")
	if mockTests && !e.HTTPRecording {
		require.Len(t, orders, 1, "GetOrderHistory must return the mock order")
		assert.Equal(t, "146475", orders[0].OrderID, "GetOrderHistory should convert the order")
		assert.Equal(t, order.Filled, orders[0].Status, "GetOrderHistory should convert the order's status")
	}
}

func TestFilteredOrders(t *testing.T) {
	t.Parallel()
	limitBuy := OrderResponse{OrderID: "1", InstrumentName: "BTC-PERPETUAL", Direction: "buy", OrderType: "limit", OrderState: "open", TimeInForce: "good_til_cancelled", Amount: 10, CreationTimestamp: types.Time(time.UnixMilli(1550050597036))}
	stopSell := OrderResponse{OrderID: "2", InstrumentName: "BTC-PERPETUAL", Direction: "sell", OrderType: "stop_limit", OrderState: "untriggered", TimeInForce: "good_til_cancelled", Amount: 20, TriggerPrice: 9000, CreationTimestamp: types.Time(time.UnixMilli(1550054197036))}
	ethBuy := OrderResponse{OrderID: "3", InstrumentName: "ETH-PERPETUAL", Direction: "buy", OrderType: "limit", OrderState: "filled", TimeInForce: "good_til_cancelled", Amount: 30, FilledAmount: 30, CreationTimestamp: types.Time(time.UnixMilli(1550057797036))}
	btc := wrapperTestPair(t, asset.Futures)
	for _, tc := range []struct {
		name       string
		side       order.Side
		orderType  order.Type
		pairs      currency.Pairs
		start, end time.Time
		exp        []OrderResponse
	}{
		{name: "everything", side: order.AnySide, orderType: order.AnyType, exp: []OrderResponse{limitBuy, stopSell, ethBuy}},
		{name: "a side", side: order.Buy, orderType: order.AnyType, exp: []OrderResponse{limitBuy, ethBuy}},
		{name: "bids", side: order.Bid, orderType: order.AnyType, exp: []OrderResponse{limitBuy, ethBuy}},
		{name: "longs", side: order.Long, orderType: order.AnyType, exp: []OrderResponse{limitBuy, ethBuy}},
		{name: "asks", side: order.Ask, orderType: order.AnyType, exp: []OrderResponse{stopSell}},
		{name: "shorts", side: order.Short, orderType: order.AnyType, exp: []OrderResponse{stopSell}},
		{name: "a type", side: order.AnySide, orderType: order.StopLimit, exp: []OrderResponse{stopSell}},
		{name: "a pair", side: order.AnySide, orderType: order.AnyType, pairs: currency.Pairs{btc}, exp: []OrderResponse{limitBuy, stopSell}},
		{name: "a time window", side: order.AnySide, orderType: order.AnyType, start: time.UnixMilli(1550054000000), end: time.UnixMilli(1550058000000), exp: []OrderResponse{stopSell, ethBuy}},
		{name: "a side, a pair and a time window that no order fits", side: order.Buy, orderType: order.AnyType, pairs: currency.Pairs{btc}, start: time.UnixMilli(1550054000000), end: time.UnixMilli(1550058000000)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			exp := make(order.FilteredOrders, len(tc.exp))
			for i := range tc.exp {
				detail, err := e.orderDetail(&tc.exp[i])
				require.NoError(t, err, "orderDetail must not error")
				exp[i] = *detail
			}
			req := order.MultiOrderRequest{AssetType: asset.Futures, Side: tc.side, Type: tc.orderType, Pairs: tc.pairs, StartTime: tc.start, EndTime: tc.end}
			given := req
			orders, err := e.filteredOrders(&req, []OrderResponse{limitBuy, stopSell, ethBuy})
			require.NoError(t, err, "filteredOrders must not error")
			assert.Equal(t, exp, orders, "filteredOrders should convert the orders the request selects")
			assert.Equal(t, given, req, "filteredOrders should leave the request as given")
		})
	}

	req := &order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType}
	orders, err := e.filteredOrders(req, []OrderResponse{limitBuy, {InstrumentName: "BTC-PERPETUAL", Direction: "up", OrderType: "limit", OrderState: "open", TimeInForce: "good_til_cancelled"}})
	assert.ErrorIs(t, err, order.ErrSideIsInvalid, "filteredOrders should reject an order it cannot convert")
	assert.Nil(t, orders, "filteredOrders should return no orders with an error")

	for a, contract := range map[asset.Item]string{asset.Futures: "PERPETUAL", asset.Options: "25DEC26-60000-C"} {
		t.Run("linear "+a.String()+" split at the dash", func(t *testing.T) {
			t.Parallel()
			listed := make([]OrderResponse, 4)
			for i, base := range []string{"BTC_USDC", "ETH_USDC", "BTC_USDC", "BTC"} {
				listed[i] = OrderResponse{OrderID: strconv.Itoa(i), InstrumentName: base + "-" + contract, Direction: "buy", OrderType: "limit", OrderState: "open", TimeInForce: "good_til_cancelled", Amount: 10}
			}
			listed[1].OrderState, listed[1].FilledAmount = "filled", 10
			btc, eth := currency.NewPairWithDelimiter("BTC_USDC", contract, currency.DashDelimiter), currency.NewPairWithDelimiter("ETH_USDC", contract, currency.ForwardSlashDelimiter).Lower()
			orders, err := e.filteredOrders(&order.MultiOrderRequest{AssetType: a, Side: order.Long, Type: order.Limit, Pairs: currency.Pairs{btc, eth}}, listed)
			require.NoError(t, err, "filteredOrders must not error")
			require.Len(t, orders, 3, "filteredOrders must leave out only the contract not requested")
			for i, pair := range []currency.Pair{btc, eth, btc} {
				assert.Equal(t, listed[i].OrderID, orders[i].OrderID, "filteredOrders should return every order of the contracts requested")
				assert.Equal(t, pair, orders[i].Pair, "filteredOrders should return each order under its own contract's pair")
			}
		})
	}
	t.Run("a pair that names the order's instrument with another asset", func(t *testing.T) {
		t.Parallel()
		pairs := currency.Pairs{currency.NewPairWithDelimiter("BTC-FS-25DEC26", "PERP", currency.UnderscoreDelimiter)}
		orders, err := e.filteredOrders(&order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType, Pairs: pairs}, []OrderResponse{{InstrumentName: "BTC-FS-25DEC26_PERP", Direction: "buy", OrderType: "limit", OrderState: "open", TimeInForce: "good_til_cancelled"}})
		require.NoError(t, err, "filteredOrders must not error")
		assert.Empty(t, orders, "filteredOrders should not return an order under a pair that does not name its instrument with its asset")
	})
	t.Run("both pairs that name the order's instrument", func(t *testing.T) {
		t.Parallel()
		first, last := linearPerpetualPairs[0], linearPerpetualPairs[1]
		for _, pairs := range []currency.Pairs{{first, last}, {last, first}} {
			orders, err := e.filteredOrders(&order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType, Pairs: pairs}, []OrderResponse{{InstrumentName: "BTC_USDC-PERPETUAL", Direction: "buy", OrderType: "limit", OrderState: "open", TimeInForce: "good_til_cancelled"}})
			require.NoError(t, err, "filteredOrders must not error")
			require.Len(t, orders, 1, "filteredOrders must return the order once")
			assert.Equal(t, pairs[1], orders[0].Pair, "filteredOrders should return the order under the later of the pairs")
		}
	})
	t.Run("a pair it cannot name", func(t *testing.T) {
		t.Parallel()
		orders, err := e.filteredOrders(&order.MultiOrderRequest{AssetType: asset.Futures, Side: order.AnySide, Type: order.AnyType, Pairs: currency.Pairs{currency.EMPTYPAIR}}, []OrderResponse{limitBuy})
		assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "filteredOrders should reject a pair it cannot name")
		assert.Nil(t, orders, "filteredOrders should return no orders with an error")
	})
}

// liquidityName names a maker or a taker case
func liquidityName(isMaker bool) string {
	if isMaker {
		return "maker"
	}
	return "taker"
}

func TestGetFeeByType(t *testing.T) {
	t.Parallel()
	_, err := e.GetFeeByType(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFeeByType must reject a nil builder")

	ex := newTestExchange(t)
	// The commissions are public, but without valid credentials a trade's fee is the offline estimate
	sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{Key: testClientID, Secret: testClientSecret})
	t.Run("offline estimate after online fees for the same pair", func(t *testing.T) {
		// Run the trade fees serially with futures last so the following offline estimate can catch reuse of either
		// mock BTC-PERPETUAL fee
		for _, tc := range []struct {
			a            asset.Item
			maker, taker float64
		}{
			{a: asset.Spot, maker: 0.06, taker: 0.15},
			{a: asset.Options, maker: 0.0009, taker: 0.0009},
			{a: asset.FutureCombo},
			{a: asset.OptionCombo},
			{a: asset.Futures, maker: 0.00045, taker: 0.00105},
		} {
			t.Run(tc.a.String(), func(t *testing.T) {
				pair := wrapperTestPair(t, tc.a)
				for isMaker, exp := range map[bool]float64{true: tc.maker, false: tc.taker} {
					t.Run(liquidityName(isMaker), func(t *testing.T) {
						fee, err := ex.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: pair, IsMaker: isMaker, Amount: 3, PurchasePrice: 100})
						require.NoErrorf(t, err, "GetFeeByType must not error for a %s trade with maker %t", tc.a, isMaker)
						if mockTests {
							assert.InDeltaf(t, exp, fee, 1e-12, "GetFeeByType should charge a %s trade with maker %t its instrument's commission", tc.a, isMaker)
						} else {
							assert.GreaterOrEqualf(t, fee, 0.0, "GetFeeByType should not charge a %s trade a negative fee", tc.a)
						}
					})
				}
			})
		}
		fee, err := ex.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.OfflineTradeFee, Pair: wrapperTestPair(t, asset.Futures), Amount: 3, PurchasePrice: 100})
		require.NoError(t, err, "GetFeeByType must not error for an inverse perpetual's offline fee")
		assert.InDelta(t, 0.0015, fee, 1e-12, "GetFeeByType should estimate an inverse perpetual's offline fee on its USD amount")
	})

	_, err = ex.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Amount: 3, PurchasePrice: 100})
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetFeeByType should reject a trade without a pair")

	fee, err := ex.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.OfflineTradeFee, Amount: 3, PurchasePrice: 100})
	require.NoError(t, err, "GetFeeByType must not error for an offline trade fee")
	assert.InDelta(t, 0.15, fee, 1e-12, "GetFeeByType should estimate an offline trade fee")

	fee, err = ex.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyWithdrawalFee, Pair: currency.NewPair(currency.XRP, currency.USDC)})
	require.NoError(t, err, "GetFeeByType must not error for a withdrawal fee")
	if mockTests {
		assert.Equal(t, 0.0001, fee, "GetFeeByType should return the currency's withdrawal fee")
	} else {
		assert.GreaterOrEqual(t, fee, 0.0, "GetFeeByType should not return a negative withdrawal fee")
	}
	t.Run("a withdrawal fee above the minimum", func(t *testing.T) {
		t.Parallel()
		charged := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":[{"currency":"BTC","withdrawal_fee":0.0003,"min_withdrawal_fee":0.0002},{"currency":"XRP","withdrawal_fee":0.25,"min_withdrawal_fee":0.1}]}`)
		withdrawalFee, err := charged.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyWithdrawalFee, Pair: currency.NewPair(currency.XRP, currency.USDC)})
		require.NoError(t, err, "GetFeeByType must not error for a withdrawal fee above the minimum")
		assert.Equal(t, 0.25, withdrawalFee, "GetFeeByType should return the currency's withdrawal fee rather than the least it can be")
	})
	_, err = ex.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyWithdrawalFee, Pair: currency.NewPair(currency.NewCode("UNLISTEDCOIN"), currency.USDC)})
	assert.ErrorIs(t, err, currency.ErrCurrencyNotSupported, "GetFeeByType should reject a withdrawal of a currency Deribit does not list")

	rebate := newWrapperServerExchange(t, func(string, json.RawMessage) string {
		return `{"jsonrpc":"2.0","result":{"instrument_name":"BTC-PERPETUAL","maker_commission":-0.0001,"taker_commission":0.00035}}`
	})
	fee, err = rebate.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: wrapperTestPair(t, asset.Futures), IsMaker: true, Amount: 3, PurchasePrice: 100})
	require.NoError(t, err, "GetFeeByType must not error for a maker rebate")
	assert.Zero(t, fee, "GetFeeByType should report a maker rebate as no fee")

	t.Run("trade with credentials only in the context", func(t *testing.T) {
		t.Parallel()
		contextOnly := newWrapperServerExchange(t, func(method string, params json.RawMessage) string {
			assert.Equal(t, "public/get_instrument", method, "GetFeeByType should look up the trade's instrument")
			assert.JSONEq(t, `{"instrument_name":"BTC-PERPETUAL"}`, string(params), "GetFeeByType should look up the instrument the trade names")
			return `{"jsonrpc":"2.0","result":{"instrument_name":"BTC-PERPETUAL","kind":"future","instrument_type":"reversed","maker_commission":-0.0001,"taker_commission":0.00035}}`
		})
		contextOnly.SetCredentials(nil)
		fee, err := contextOnly.GetFeeByType(accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: testClientID, Secret: testClientSecret}), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: wrapperTestPair(t, asset.Futures), Amount: 3, PurchasePrice: 100})
		require.NoError(t, err, "GetFeeByType must not error for a trade with credentials only in the context")
		assert.InDelta(t, 0.00105, fee, 1e-12, "GetFeeByType should charge a trade its instrument's commission with credentials only in the context")
	})

	noRequest := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Fail(t, "GetFeeByType should not send a request for an offline estimate, but requested "+r.URL.Path)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	})
	keyed := newTestServerExchange(t, noRequest)
	offline := newTestServerExchange(t, noRequest)
	offline.SetCredentials(nil)
	keyOnly := newTestServerExchange(t, noRequest)
	keyOnly.SetCredentials(&accounts.Credentials{Key: testClientID})
	secretOnly := newTestServerExchange(t, noRequest)
	secretOnly.SetCredentials(&accounts.Credentials{Secret: testClientSecret})
	authDisabled := newTestServerExchange(t, noRequest)
	authDisabled.API.AuthenticatedSupport = false
	authDisabled.API.AuthenticatedWebsocketSupport = false
	for _, x := range []*Exchange{keyed, offline, keyOnly, secretOnly, authDisabled} {
		setInverseFutureTestPairs(t, x)
	}
	trades := []struct {
		name            string
		amount, price   float64
		exp, inverseExp float64
	}{
		{name: "3 at 100", amount: 3, price: 100, exp: 0.15, inverseExp: 0.0015},
		{name: "0.5 at 100.4", amount: 0.5, price: 100.4, exp: 0.0251, inverseExp: 0.00025},
		{name: "0.5 at 100", amount: 0.5, price: 100, exp: 0.025, inverseExp: 0.00025},
		{name: "0.05 at 47515.5", amount: 0.05, price: 47515.5, exp: 1.1878875, inverseExp: 0.000025},
		{name: "10 at 0.3445", amount: 10, price: 0.3445, exp: 0.0017225, inverseExp: 0.005},
		{name: "1000 at 0.02", amount: 1000, price: 0.02, exp: 0.01, inverseExp: 0.5},
		{name: "3 without a price", amount: 3, inverseExp: 0.0015},
		{name: "nothing at 100", price: 100},
		{name: "3 at -2", amount: 3, price: -2, inverseExp: 0.0015},
		{name: "-3 at 100", amount: -3, price: 100},
	}
	for _, est := range []struct {
		name         string
		ex           *Exchange
		feeType      exchange.FeeType
		keyInContext bool
	}{
		{name: "offline with credentials", ex: keyed, feeType: exchange.OfflineTradeFee},
		{name: "offline without credentials", ex: offline, feeType: exchange.OfflineTradeFee},
		{name: "trade without credentials", ex: offline, feeType: exchange.CryptocurrencyTradeFee},
		{name: "trade with a key but no secret", ex: keyOnly, feeType: exchange.CryptocurrencyTradeFee},
		{name: "trade with a secret but no key", ex: secretOnly, feeType: exchange.CryptocurrencyTradeFee},
		{name: "trade with authenticated support disabled", ex: authDisabled, feeType: exchange.CryptocurrencyTradeFee},
		{name: "trade with only a key in the context", ex: keyed, feeType: exchange.CryptocurrencyTradeFee, keyInContext: true},
	} {
		t.Run(est.name, func(t *testing.T) {
			t.Parallel()
			estimate := func(t *testing.T, b exchange.FeeBuilder, exp float64) {
				t.Helper()
				ctx := t.Context()
				if est.keyInContext {
					ctx = accounts.DeployCredentialsToContext(ctx, &accounts.Credentials{Key: testClientID})
				}
				want := b
				fee, err := est.ex.GetFeeByType(ctx, &b)
				require.NoErrorf(t, err, "GetFeeByType must not error for %q", b.Pair)
				assert.InDeltaf(t, exp, fee, 1e-12, "GetFeeByType should return the expected estimate for %q", b.Pair)
				if est.feeType == exchange.CryptocurrencyTradeFee {
					// The fallback to an offline estimate rewrites a trade's fee type
					want.FeeType = b.FeeType
				}
				assert.Equal(t, want, b, "GetFeeByType should leave the builder as given")
			}
			for _, tc := range inverseFutureTestCases {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					for _, spelling := range pairSpellings {
						t.Run(spelling.name, func(t *testing.T) {
							t.Parallel()
							exp := 0.15
							if tc.inverse {
								exp = 0.0015
							}
							estimate(t, exchange.FeeBuilder{FeeType: est.feeType, Pair: spelling.format(tc.pair), Amount: 3, PurchasePrice: 100}, exp)
						})
					}
					for _, trade := range trades {
						for _, isMaker := range []bool{false, true} {
							t.Run(trade.name+" "+liquidityName(isMaker), func(t *testing.T) {
								t.Parallel()
								exp := trade.exp
								if tc.inverse {
									exp = trade.inverseExp
								}
								estimate(t, exchange.FeeBuilder{FeeType: est.feeType, Pair: tc.pair, IsMaker: isMaker, Amount: trade.amount, PurchasePrice: trade.price}, exp)
							})
						}
					}
				})
			}
		})
	}

	t.Run("pair listed, its asset disabled and the pair delisted", func(t *testing.T) {
		t.Parallel()
		for _, lc := range []struct {
			name        string
			feeType     exchange.FeeType
			a           asset.Item
			other, pair currency.Pair
		}{
			{name: "inverse perpetual offline", feeType: exchange.OfflineTradeFee, a: asset.Futures, other: currency.NewPairWithDelimiter("BTC", "PERPETUAL", currency.DashDelimiter), pair: currency.NewPairWithDelimiter("ETH", "PERPETUAL", currency.DashDelimiter)},
			{name: "inverse perpetual trade without credentials", feeType: exchange.CryptocurrencyTradeFee, a: asset.Futures, other: currency.NewPairWithDelimiter("BTC", "PERPETUAL", currency.DashDelimiter), pair: currency.NewPairWithDelimiter("ETH", "PERPETUAL", currency.DashDelimiter)},
			{name: "inverse future combo offline", feeType: exchange.OfflineTradeFee, a: asset.FutureCombo, other: currency.NewPairWithDelimiter("BTC", "FS-25DEC26_PERP", currency.DashDelimiter), pair: currency.NewPairWithDelimiter("ETH", "FS-25DEC26_PERP", currency.DashDelimiter)},
			{name: "inverse future combo trade without credentials", feeType: exchange.CryptocurrencyTradeFee, a: asset.FutureCombo, other: currency.NewPairWithDelimiter("BTC", "FS-25DEC26_PERP", currency.DashDelimiter), pair: currency.NewPairWithDelimiter("ETH", "FS-25DEC26_PERP", currency.DashDelimiter)},
		} {
			t.Run(lc.name, func(t *testing.T) {
				t.Parallel()
				listed := newTestServerExchange(t, noRequest)
				listed.SetCredentials(nil)
				// Each step changes listed for the next, so they run serially and in order
				for _, step := range []struct {
					name         string
					listed       bool
					assetEnabled bool
					exp          float64
				}{
					{name: "before its listing", assetEnabled: true, exp: 0.15},
					{name: "listed", listed: true, assetEnabled: true, exp: 0.0015},
					{name: "its asset disabled", listed: true, exp: 0.0015},
					{name: "delisted", exp: 0.15},
				} {
					t.Run(step.name, func(t *testing.T) {
						available := currency.Pairs{lc.other}
						if step.listed {
							available = append(available, lc.pair)
						}
						require.NoError(t, listed.SetPairs(available, lc.a, false), "SetPairs must not error")
						require.NoError(t, listed.CurrencyPairs.SetAssetEnabled(lc.a, step.assetEnabled), "SetAssetEnabled must not error")
						fee, err := listed.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: lc.feeType, Pair: lc.pair, Amount: 3, PurchasePrice: 100})
						require.NoError(t, err, "GetFeeByType must not error")
						assert.InDelta(t, step.exp, fee, 1e-12, "GetFeeByType should estimate an inverse future on its USD amount only while it is available")
					})
				}
			})
		}
	})

	// Each other fee type follows a trade's fee for the same pair on offline, so a fee kept from the one before fails
	for name, feeType := range map[string]exchange.FeeType{"bank": exchange.BankFee, "international bank deposit": exchange.InternationalBankDepositFee, "international bank withdrawal": exchange.InternationalBankWithdrawalFee, "cryptocurrency deposit": exchange.CryptocurrencyDepositFee} {
		t.Run(name, func(t *testing.T) {
			fee, err := offline.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: currency.NewPair(currency.XRP, currency.USDC), Amount: 3, PurchasePrice: 100})
			require.NoError(t, err, "GetFeeByType must not error for a trade")
			require.NotZero(t, fee, "GetFeeByType must estimate a trade's fee")
			fee, err = offline.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: feeType, Pair: currency.NewPair(currency.XRP, currency.USDC), Amount: 3, PurchasePrice: 100})
			require.NoErrorf(t, err, "GetFeeByType must not error for fee type %d", feeType)
			assert.Zerof(t, fee, "GetFeeByType should charge nothing for fee type %d", feeType)
		})
	}
}

func TestTradeFee(t *testing.T) {
	t.Parallel()
	pair := currency.NewPairWithDelimiter("BTC", "USDC-PERPETUAL", currency.DashDelimiter)
	ex := newWrapperServerExchange(t, func(_ string, params json.RawMessage) string {
		assert.JSONEq(t, `{"instrument_name":"BTC_USDC-PERPETUAL"}`, string(params), "tradeFee should request the pair's instrument")
		return `{"jsonrpc":"2.0","result":{"instrument_name":"BTC_USDC-PERPETUAL","kind":"future","instrument_type":"linear","maker_commission":-0.0001,"taker_commission":0.0005}}`
	})
	setWrapperTestPairs(t, ex, asset.Futures, pair)
	// The maker and taker fees are worked out serially on ex, so a fee kept from the one before fails
	for isMaker, exp := range map[bool]float64{true: -0.03, false: 0.15} {
		t.Run(liquidityName(isMaker), func(t *testing.T) {
			fee, err := ex.tradeFee(t.Context(), &exchange.FeeBuilder{Pair: pair, IsMaker: isMaker, Amount: 3, PurchasePrice: 100})
			require.NoErrorf(t, err, "tradeFee must not error with maker %t", isMaker)
			assert.InDeltaf(t, exp, fee, 1e-12, "tradeFee should charge a linear future's commission on the value traded with maker %t", isMaker)
		})
	}
	_, err := ex.tradeFee(t.Context(), &exchange.FeeBuilder{Amount: 3, PurchasePrice: 100})
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "tradeFee should reject an empty pair")
	_, err = newUnavailableServerExchange(t).tradeFee(t.Context(), &exchange.FeeBuilder{Pair: wrapperTestPair(t, asset.Futures), Amount: 3, PurchasePrice: 100})
	assert.ErrorIs(t, err, request.ErrBadStatus, "tradeFee should return the request failure")

	const refusedTicker = `{"jsonrpc":"2.0","error":{"code":-32602,"message":"Invalid params"}}`
	for _, tc := range []struct {
		name        string
		instrument  string
		commissions string
		ticker      string
		price       float64
		maker       bool
		exp         float64
		refused     bool
		// lookup is whether the estimate needs the instrument's ticker, which only a linear option's does
		lookup bool
	}{
		{name: "inverse future", instrument: `"kind":"future","instrument_type":"reversed"`, price: 100, exp: 0.00105},
		{name: "inverse future maker", instrument: `"kind":"future","instrument_type":"reversed"`, price: 100, maker: true, exp: 0.00045},
		{name: "inverse option", instrument: `"kind":"option","instrument_type":"reversed"`, price: 0.05, exp: 0.00105},
		{name: "inverse option capped", instrument: `"kind":"option","instrument_type":"reversed"`, price: 0.002, exp: 0.00075},
		{name: "linear option", instrument: `"kind":"option","instrument_type":"linear"`, ticker: `{"jsonrpc":"2.0","result":{"underlying_price":20}}`, price: 1, exp: 0.021, lookup: true},
		{name: "linear option on an underlying price with a fraction", instrument: `"kind":"option","instrument_type":"linear"`, ticker: `{"jsonrpc":"2.0","result":{"underlying_price":20.5}}`, price: 1, exp: 0.021525, lookup: true},
		{name: "linear option capped", instrument: `"kind":"option","instrument_type":"linear"`, ticker: `{"jsonrpc":"2.0","result":{"underlying_price":20}}`, price: 0.04, exp: 0.015, lookup: true},
		{name: "linear option ticker refused", instrument: `"kind":"option","instrument_type":"linear"`, ticker: refusedTicker, price: 1, refused: true, lookup: true},
		{name: "spot", instrument: `"kind":"spot","instrument_type":"linear"`, price: 100, exp: 0.105},
		// Deribit lists combos with no commission of their own, and charges their legs' fees on the legs
		{name: "future combo", instrument: `"kind":"future_combo","instrument_type":"reversed"`, commissions: `"maker_commission":0,"taker_commission":0`, ticker: refusedTicker, price: 100},
		{name: "linear option combo", instrument: `"kind":"option_combo","instrument_type":"linear"`, commissions: `"maker_commission":0,"taker_commission":0`, ticker: refusedTicker, price: 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			commissions := tc.commissions
			if commissions == "" {
				commissions = `"maker_commission":0.00015,"taker_commission":0.00035`
			}
			var lookups atomic.Int32
			ex := newWrapperServerExchange(t, func(method string, params json.RawMessage) string {
				assert.JSONEqf(t, `{"instrument_name":"BTC-PERPETUAL"}`, string(params), "tradeFee should name the pair's instrument to %s", method)
				if method == "public/ticker" {
					lookups.Add(1)
					return tc.ticker
				}
				return `{"jsonrpc":"2.0","result":{"instrument_name":"BTC-PERPETUAL",` + tc.instrument + `,` + commissions + `,"state":"open","future_type":"linear","option_type":"call","settlement_period":"month","price_index":"btc_usd","underlying_type":"crypto"}}`
			})
			fee, err := ex.tradeFee(t.Context(), &exchange.FeeBuilder{Pair: wrapperTestPair(t, asset.Futures), IsMaker: tc.maker, Amount: 3, PurchasePrice: tc.price})
			assert.Equal(t, tc.lookup, lookups.Load() > 0, "tradeFee should request the ticker only for a linear option")
			if tc.refused {
				var apiErr *APIError
				require.ErrorAs(t, err, &apiErr, "tradeFee must return the ticker request's error")
				return
			}
			require.NoError(t, err, "tradeFee must not error")
			assert.InDelta(t, tc.exp, fee, 1e-12, "tradeFee should charge the commission on what Deribit charges it on")
		})
	}
}

func TestPairInstrumentWithoutAsset(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	linear := currency.NewPairWithDelimiter("BTC", "USDC-PERPETUAL", currency.DashDelimiter)
	setWrapperTestPairs(t, ex, asset.Futures, linear)
	for _, tc := range []struct {
		pair currency.Pair
		exp  string
		err  error
	}{
		{pair: linear, exp: "BTC_USDC-PERPETUAL"},
		{pair: currency.NewPairWithDelimiter("BTC", "USDC", currency.UnderscoreDelimiter), exp: "BTC_USDC"},
		{pair: currency.NewPairWithDelimiter("XRP", "USDC-27NOV26-2d5-C", currency.UnderscoreDelimiter), exp: "XRP_USDC-27NOV26-2d5-C"},
		{pair: currency.NewPairWithDelimiter("ETH", "USDC-PERPETUAL", currency.DashDelimiter), err: errUnsupportedInstrumentFormat},
		{pair: currency.NewPair(currency.BTC, currency.NewCode("XYZ")), err: errUnsupportedInstrumentFormat},
		{pair: currency.EMPTYPAIR, err: currency.ErrCurrencyPairEmpty},
	} {
		t.Run(subtestName(tc.pair.String()), func(t *testing.T) {
			t.Parallel()
			name, err := ex.pairInstrumentWithoutAsset(tc.pair)
			require.ErrorIsf(t, err, tc.err, "pairInstrumentWithoutAsset must return the expected error for %s", tc.pair)
			assert.Equalf(t, tc.exp, name, "pairInstrumentWithoutAsset should return %s's instrument name", tc.pair)
		})
	}
}

func TestIsInverseFuture(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	setInverseFutureTestPairs(t, ex)
	for _, tc := range inverseFutureTestCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, spelling := range pairSpellings {
				t.Run(spelling.name, func(t *testing.T) {
					t.Parallel()
					p := spelling.format(tc.pair)
					assert.Equalf(t, tc.inverse, ex.isInverseFuture(p), "isInverseFuture should report whether %q is an available inverse future or inverse future combo", p)
				})
			}
		})
	}
	t.Run("available inverse perpetual whose asset has no request format", func(t *testing.T) {
		t.Parallel()
		unformatted := newTestExchange(t)
		setInverseFutureTestPairs(t, unformatted)
		unformatted.CurrencyPairs.Pairs[asset.Futures].RequestFormat = nil
		assert.False(t, unformatted.isInverseFuture(currency.NewPairWithDelimiter("BTC", "PERPETUAL", currency.DashDelimiter)), "isInverseFuture should not report a pair whose instrument name cannot be formatted")
	})
}

func TestCurrencyDetail(t *testing.T) { //nolint:tparallel // Its currencies are looked up serially on one exchange before the refusals
	t.Parallel()
	ex := newTestExchange(t)
	// The currencies are looked up serially on ex before the refusals below, so a lookup that relies on the one before
	// fails
	for _, c := range []currency.Code{currency.XRP, currency.NewCode("xrp")} {
		t.Run(c.String(), func(t *testing.T) {
			detail, err := ex.currencyDetail(t.Context(), c)
			require.NoErrorf(t, err, "currencyDetail must not error for %s", c)
			assert.Truef(t, currency.XRP.Equal(detail.Currency), "currencyDetail should return %s's detail", c)
			if mockTests {
				assert.Equalf(t, 0.0001, detail.WithdrawalFee, "currencyDetail should return %s's withdrawal fee", c)
			}
		})
	}
	_, err := ex.currencyDetail(t.Context(), currency.NewCode("UNLISTEDCOIN"))
	assert.ErrorIs(t, err, currency.ErrCurrencyNotSupported, "currencyDetail should reject a currency Deribit does not list")
	_, err = ex.currencyDetail(t.Context(), currency.EMPTYCODE)
	assert.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "currencyDetail should reject an empty currency")
	_, err = newUnavailableServerExchange(t).currencyDetail(t.Context(), currency.XRP)
	assert.ErrorIs(t, err, request.ErrBadStatus, "currencyDetail should return the request failure")
}

func TestGetFuturesContractDetails(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesContractDetails(t.Context(), asset.Spot)
	assert.ErrorIs(t, err, futures.ErrNotFuturesAsset, "GetFuturesContractDetails should reject spot")
	_, err = e.GetFuturesContractDetails(t.Context(), asset.FutureCombo)
	assert.ErrorIs(t, err, asset.ErrNotSupported, "GetFuturesContractDetails should reject future combos")

	contracts, err := e.GetFuturesContractDetails(t.Context(), asset.Futures)
	require.NoError(t, err, "GetFuturesContractDetails must not error")
	pair := wrapperTestPair(t, asset.Futures)
	index := slices.IndexFunc(contracts, func(c futures.Contract) bool { return c.Name.Equal(pair) })
	require.NotEqual(t, -1, index, "GetFuturesContractDetails must return BTC-PERPETUAL")
	perpetual := contracts[index]
	assert.Equal(t, futures.Perpetual, perpetual.Type, "GetFuturesContractDetails should return a perpetual")
	assert.Equal(t, futures.Inverse, perpetual.SettlementType, "GetFuturesContractDetails should return an inverse contract")
	assert.Zero(t, perpetual.EndDate, "GetFuturesContractDetails should leave out a perpetual's expiry")
	if mockTests && !e.HTTPRecording {
		exp := futures.Contract{
			Exchange:           e.Name,
			Name:               pair,
			Underlying:         currency.NewBTCUSD(),
			Asset:              asset.Futures,
			StartDate:          time.UnixMilli(1534242287000),
			IsActive:           true,
			Status:             "open",
			Type:               futures.Perpetual,
			SettlementType:     futures.Inverse,
			SettlementCurrency: currency.BTC,
			Multiplier:         10,
			MaxLeverage:        50,
		}
		assert.Equal(t, exp, perpetual, "GetFuturesContractDetails should convert the contract")
	}

	t.Run("an inverse perpetual and a linear future", func(t *testing.T) {
		t.Parallel()
		ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
			return `{"jsonrpc":"2.0","result":[` +
				`{"instrument_name":"ETH-PERPETUAL","instrument_type":"reversed","settlement_period":"perpetual","state":"open","is_active":true,"base_currency":"ETH","quote_currency":"USD","settlement_currency":"ETH","creation_timestamp":1534242287000,"expiration_timestamp":32503708800000,"contract_size":1,"max_leverage":100},` +
				`{"instrument_name":"ETH_USDC-25DEC26","instrument_type":"linear","settlement_period":"month","state":"closed","is_active":false,"base_currency":"ETH","quote_currency":"USDC","settlement_currency":"USDC","creation_timestamp":1791532800000,"expiration_timestamp":1798185600000,"contract_size":0.01,"max_leverage":25}]}`
		})
		contracts, err := ex.GetFuturesContractDetails(t.Context(), asset.Futures)
		require.NoError(t, err, "GetFuturesContractDetails must not error")
		assert.Equal(t, []string{`public/get_instruments {"currency":"any","kind":"future"}`}, sent(), "GetFuturesContractDetails should request every future once")
		exp := []futures.Contract{
			{
				Exchange:           ex.Name,
				Name:               currency.NewPairWithDelimiter("ETH", perpString, currency.DashDelimiter),
				Underlying:         currency.NewPair(currency.ETH, currency.USD),
				Asset:              asset.Futures,
				StartDate:          time.UnixMilli(1534242287000),
				IsActive:           true,
				Status:             "open",
				Type:               futures.Perpetual,
				SettlementType:     futures.Inverse,
				SettlementCurrency: currency.ETH,
				Multiplier:         1,
				MaxLeverage:        100,
			},
			{
				Exchange:           ex.Name,
				Name:               currency.NewPairWithDelimiter("ETH", "USDC-25DEC26", currency.UnderscoreDelimiter),
				Underlying:         currency.NewPair(currency.ETH, currency.USDC),
				Asset:              asset.Futures,
				StartDate:          time.UnixMilli(1791532800000),
				EndDate:            time.UnixMilli(1798185600000),
				Status:             "closed",
				Type:               futures.Monthly,
				SettlementType:     futures.Linear,
				SettlementCurrency: currency.USDC,
				Multiplier:         0.01,
				MaxLeverage:        25,
			},
		}
		assert.Equal(t, exp, contracts, "GetFuturesContractDetails should convert every future, in the order listed")
	})

	t.Run("a future without a name", func(t *testing.T) {
		t.Parallel()
		unnamed := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":[{"instrument_name":""}]}`)
		_, err := unnamed.GetFuturesContractDetails(t.Context(), asset.Futures)
		assert.ErrorIs(t, err, currency.ErrCreatingPair, "GetFuturesContractDetails should report a future it cannot read as a pair")
	})
}

func TestFuturesContract(t *testing.T) {
	t.Parallel()
	instrument := &InstrumentResponse{
		InstrumentName:      "ETH_USDC-6NOV26",
		InstrumentType:      "linear",
		SettlementPeriod:    "week",
		State:               "open",
		IsActive:            true,
		BaseCurrency:        currency.ETH,
		QuoteCurrency:       currency.USDC,
		SettlementCurrency:  currency.USDC,
		CreationTimestamp:   types.Time(time.UnixMilli(1791532800000)),
		ExpirationTimestamp: types.Time(time.UnixMilli(1793952000000)),
		ContractSize:        0.01,
		MaxLeverage:         25,
	}
	contract, err := e.futuresContract(instrument)
	require.NoError(t, err, "futuresContract must not error")
	exp := &futures.Contract{
		Exchange:           e.Name,
		Name:               currency.NewPairWithDelimiter("ETH", "USDC-6NOV26", currency.UnderscoreDelimiter),
		Underlying:         currency.NewPair(currency.ETH, currency.USDC),
		Asset:              asset.Futures,
		StartDate:          time.UnixMilli(1791532800000),
		EndDate:            time.UnixMilli(1793952000000),
		IsActive:           true,
		Status:             "open",
		Type:               futures.Weekly,
		SettlementType:     futures.Linear,
		SettlementCurrency: currency.USDC,
		Multiplier:         0.01,
		MaxLeverage:        25,
	}
	assert.Equal(t, exp, contract, "futuresContract should convert a linear weekly future")
	_, err = e.futuresContract(&InstrumentResponse{})
	assert.ErrorIs(t, err, currency.ErrCreatingPair, "futuresContract should reject an instrument it cannot parse")
}

func TestFuturesContractType(t *testing.T) {
	t.Parallel()
	for period, exp := range map[string]futures.ContractType{
		"perpetual": futures.Perpetual,
		"day":       futures.Daily,
		"week":      futures.Weekly,
		"month":     futures.Monthly,
		"hour":      futures.Unknown,
	} {
		t.Run(subtestName(period), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, futuresContractType(period), "futuresContractType should convert %s", period)
		})
	}
}

func TestUpdateOrderExecutionLimits(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	assert.ErrorIs(t, ex.UpdateOrderExecutionLimits(t.Context(), asset.Margin), asset.ErrNotSupported, "UpdateOrderExecutionLimits should reject an unsupported asset")
	require.NoError(t, ex.UpdateOrderExecutionLimits(t.Context(), asset.Futures), "UpdateOrderExecutionLimits must not error")
	level, err := limits.GetOrderExecutionLimits(key.NewExchangeAssetPair(ex.Name, asset.Futures, wrapperTestPair(t, asset.Futures)))
	require.NoError(t, err, "GetOrderExecutionLimits must not error")
	assert.Equal(t, 0.5, level.PriceStepIncrementSize, "UpdateOrderExecutionLimits should load the tick size")
	assert.Equal(t, 10.0, level.MinimumBaseAmount, "UpdateOrderExecutionLimits should load the minimum amount")
	assert.Equal(t, 10.0, level.AmountStepIncrementSize, "UpdateOrderExecutionLimits should load the amount increment")

	for a, kind := range map[asset.Item]string{
		asset.Spot:        "spot",
		asset.Futures:     "future",
		asset.Options:     "option",
		asset.FutureCombo: "future_combo",
		asset.OptionCombo: "option_combo",
	} {
		t.Run("every "+kind+" instrument", func(t *testing.T) {
			t.Parallel()
			ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
				return `{"jsonrpc":"2.0","result":[{"instrument_name":"BTC-ONE","tick_size":0.5,"min_trade_amount":10},{"instrument_name":"ETH-TWO","tick_size":0.05,"min_trade_amount":0.1},{"instrument_name":"SOL-THREE","tick_size":0.01,"contract_size":1,"min_trade_amount":0.1}]}`
			})
			require.NoErrorf(t, ex.UpdateOrderExecutionLimits(t.Context(), a), "UpdateOrderExecutionLimits must not error for %s", a)
			assert.Equalf(t, []string{`public/get_instruments {"currency":"any","kind":"` + kind + `"}`}, sent(), "UpdateOrderExecutionLimits should request %s's instruments once", a)
			for name, increments := range map[string][2]float64{"BTC-ONE": {0.5, 10}, "ETH-TWO": {0.05, 0.1}, "SOL-THREE": {0.01, 0.1}} {
				t.Run(name, func(t *testing.T) {
					t.Parallel()
					pair, err := currency.NewPairFromString(name)
					require.NoErrorf(t, err, "NewPairFromString must not error for %s", name)
					k := key.NewExchangeAssetPair(ex.Name, a, pair)
					level, err := limits.GetOrderExecutionLimits(k)
					require.NoErrorf(t, err, "GetOrderExecutionLimits must not error for %s", name)
					level.UpdatedAt = time.Time{}
					exp := limits.MinMaxLevel{Key: k, PriceStepIncrementSize: increments[0], MinimumBaseAmount: increments[1], AmountStepIncrementSize: increments[1]}
					assert.Equalf(t, exp, level, "UpdateOrderExecutionLimits should load %s's own tick size and minimum amount", name)
				})
			}
		})
	}
	t.Run("an instrument without a name", func(t *testing.T) {
		t.Parallel()
		unnamed := newResponseServerExchange(t, `{"jsonrpc":"2.0","result":[{"instrument_name":""}]}`)
		assert.ErrorIs(t, unnamed.UpdateOrderExecutionLimits(t.Context(), asset.Futures), currency.ErrCreatingPair, "UpdateOrderExecutionLimits should report an instrument it cannot read as a pair")
	})
}

func TestGetFuturesPositionSummary(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesPositionSummary(t.Context(), nil)
	assert.ErrorIs(t, err, common.ErrNilPointer, "GetFuturesPositionSummary should reject a nil request")
	_, err = e.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Spot, Pair: currency.NewBTCUSDT()})
	assert.ErrorIs(t, err, futures.ErrNotFuturesAsset, "GetFuturesPositionSummary should reject spot")
	_, err = e.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Futures})
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetFuturesPositionSummary should reject an empty pair")
	t.Run("offline calculation", func(t *testing.T) {
		t.Parallel()
		offline := &futures.PositionSummaryRequest{Asset: asset.Futures, Pair: wrapperTestPair(t, asset.Futures), CalculateOffline: true}
		ex := newWrapperServerExchange(t, func(method string, _ json.RawMessage) string {
			assert.Failf(t, "unexpected request", "GetFuturesPositionSummary should not request %s to calculate offline", method)
			return `{"jsonrpc":"2.0","result":{}}`
		})
		_, err := ex.GetFuturesPositionSummary(t.Context(), offline)
		assert.ErrorIs(t, err, common.ErrCannotCalculateOffline, "GetFuturesPositionSummary should refuse an offline calculation")
		if mockTests {
			ws, venue := newWebsocketTestExchange(t)
			before := venue.requestCount()
			_, err = ws.GetFuturesPositionSummary(t.Context(), offline)
			assert.ErrorIs(t, err, common.ErrCannotCalculateOffline, "GetFuturesPositionSummary should refuse an offline calculation over the websocket")
			assert.Empty(t, venue.sentSince(before), "GetFuturesPositionSummary should send nothing over the websocket to calculate offline")
		}
	})

	// The instruments are trimmed from live responses; heldPosition is the BTC-PERPETUAL position of Deribit's
	// documented user.changes notification, with an estimated liquidation price added, which Deribit now sends as null
	const (
		inverseInstrument   = `{"jsonrpc":"2.0","result":{"instrument_name":"BTC-PERPETUAL","kind":"future","instrument_type":"reversed","contract_size":10,"settlement_currency":"BTC","settlement_period":"perpetual","base_currency":"BTC","quote_currency":"USD"}}`
		noContractSize      = `{"jsonrpc":"2.0","result":{"instrument_name":"BTC-PERPETUAL","kind":"future","instrument_type":"reversed","settlement_currency":"BTC","settlement_period":"perpetual","base_currency":"BTC","quote_currency":"USD","tick_size":0.5,"lot_size":1,"maker_commission":0.00015,"taker_commission":0.00035,"max_liquidation_commission":0.0075,"block_trade_commission":0.0002,"block_trade_tick_size":0.01,"block_trade_min_trade_amount":200000,"max_leverage":50,"max_non_default_leverage":25}}`
		linearInstrument    = `{"jsonrpc":"2.0","result":{"instrument_name":"BTC_USDC-PERPETUAL","kind":"future","instrument_type":"linear","contract_size":0.0001,"settlement_currency":"USDC","settlement_period":"perpetual","base_currency":"BTC","quote_currency":"USDC"}}`
		heldPosition        = `{"jsonrpc":"2.0","result":{"total_profit_loss":1.69711368,"size_currency":10.646886321,"size":185160,"settlement_price":16025.83,"realized_profit_loss":0.012454598,"realized_funding":0.01235663,"mark_price":17391,"maintenance_margin":0.234575865,"leverage":33,"kind":"future","interest_value":1.7362511643080387,"instrument_name":"BTC-PERPETUAL","initial_margin":0.319750953,"index_price":17501.88,"floating_profit_loss":0.906961435,"estimated_liquidation_price":11500.5,"direction":"buy","delta":10.646886321,"average_price":15000}}`
		shortLinearPosition = `{"jsonrpc":"2.0","result":{"total_profit_loss":1000,"size_currency":-0.5,"size":-0.5,"realized_profit_loss":12.5,"mark_price":82000,"maintenance_margin":1025,"leverage":20.5,"kind":"future","instrument_name":"BTC_USDC-PERPETUAL","initial_margin":2050,"estimated_liquidation_price":95000.5,"direction":"sell","average_price":84000}}`
	)
	btc := wrapperTestPair(t, asset.Futures)
	btcUSDC, err := currency.NewPairFromString("BTC_USDC-PERPETUAL")
	require.NoError(t, err, "NewPairFromString must not error")
	held := futures.PositionSummary{
		Pair:                         btc,
		Asset:                        asset.Futures,
		Currency:                     currency.BTC,
		NotionalSize:                 decimal.MustFromFloat(185160.000008511),
		Leverage:                     decimal.MustFromFloat(33),
		MaintenanceMarginRequirement: decimal.MustFromFloat(0.234575865),
		InitialMarginRequirement:     decimal.MustFromFloat(0.319750953),
		EstimatedLiquidationPrice:    decimal.MustFromFloat(11500.5),
		MarkPrice:                    decimal.MustFromFloat(17391),
		CurrentSize:                  decimal.MustFromFloat(10.646886321),
		ContractSize:                 decimal.MustFromFloat(18516),
		ContractMultiplier:           decimal.MustFromFloat(10),
		ContractSettlementType:       futures.Inverse,
		AverageOpenPrice:             decimal.MustFromFloat(15000),
		UnrealisedPNL:                decimal.MustFromFloat(1.69711368),
		RealisedPNL:                  decimal.MustFromFloat(0.012454598),
	}
	withoutContractSize := held
	withoutContractSize.ContractSize = decimal.MustFromFloat(0)
	withoutContractSize.ContractMultiplier = decimal.MustFromFloat(0)
	heldLinear := futures.PositionSummary{
		Pair:                         btcUSDC,
		Asset:                        asset.Futures,
		Currency:                     currency.USDC,
		NotionalSize:                 decimal.MustFromFloat(-41000),
		Leverage:                     decimal.MustFromFloat(20.5),
		MaintenanceMarginRequirement: decimal.MustFromFloat(1025),
		InitialMarginRequirement:     decimal.MustFromFloat(2050),
		EstimatedLiquidationPrice:    decimal.MustFromFloat(95000.5),
		MarkPrice:                    decimal.MustFromFloat(82000),
		CurrentSize:                  decimal.MustFromFloat(-0.5),
		ContractSize:                 decimal.MustFromFloat(-5000),
		ContractMultiplier:           decimal.MustFromFloat(0.0001),
		ContractSettlementType:       futures.Linear,
		AverageOpenPrice:             decimal.MustFromFloat(84000),
		UnrealisedPNL:                decimal.MustFromFloat(1000),
		RealisedPNL:                  decimal.MustFromFloat(12.5),
	}
	heldDashed := heldLinear
	heldDashed.Pair = currency.NewPairWithDelimiter("BTC", "USDC-PERPETUAL", currency.DashDelimiter)
	for _, tc := range []struct {
		name string
		pair currency.Pair
		// instrumentName is the name both requests of an expected summary must give
		instrumentName string
		instrument     string
		position       string
		exp            *futures.PositionSummary
		// code is the code of the Deribit error expected
		code int64
	}{
		{name: "a held inverse position", pair: btc, instrumentName: "BTC-PERPETUAL", instrument: inverseInstrument, position: heldPosition, exp: &held},
		{name: "a held linear position", pair: btcUSDC, instrumentName: "BTC_USDC-PERPETUAL", instrument: linearInstrument, position: shortLinearPosition, exp: &heldLinear},
		{name: "a held linear position of a pair written with a dash", pair: heldDashed.Pair, instrumentName: "BTC_USDC-PERPETUAL", instrument: linearInstrument, position: shortLinearPosition, exp: &heldDashed},
		{name: "a position in an instrument without a contract size", pair: btc, instrumentName: "BTC-PERPETUAL", instrument: noContractSize, position: heldPosition, exp: &withoutContractSize},
		{name: "an instrument Deribit does not return", pair: btc, instrument: `{"jsonrpc":"2.0","error":{"code":-32602,"message":"Invalid params"}}`, code: -32602},
		{name: "a position Deribit does not return", pair: btc, instrument: inverseInstrument, position: `{"jsonrpc":"2.0","error":{"code":13009,"message":"unauthorized"}}`, code: 13009},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, sent := newRequestListingExchange(t, func(method string, _ json.RawMessage) string {
				if method == "public/get_instrument" {
					return tc.instrument
				}
				return tc.position
			})
			summary, err := ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Futures, Pair: tc.pair})
			if tc.code != 0 {
				var apiErr *APIError
				require.ErrorAsf(t, err, &apiErr, "GetFuturesPositionSummary must return Deribit's error for %s", tc.name)
				assert.Equalf(t, tc.code, apiErr.Code, "GetFuturesPositionSummary should return Deribit's error for %s", tc.name)
				return
			}
			require.NoErrorf(t, err, "GetFuturesPositionSummary must not error for %s", tc.name)
			assert.Equalf(t, tc.exp, summary, "GetFuturesPositionSummary should convert every field of %s", tc.name)
			assert.Equalf(t, []string{`public/get_instrument {"instrument_name":"` + tc.instrumentName + `"}`, `private/get_position {"instrument_name":"` + tc.instrumentName + `"}`}, sent(), "GetFuturesPositionSummary should ask for the instrument and position of %s", tc.name)
		})
	}

	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	pair := wrapperTestPair(t, asset.Futures)
	summary, err := e.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Futures, Pair: pair})
	require.NoError(t, err, "GetFuturesPositionSummary must not error")
	if mockTests && !e.HTTPRecording {
		exp := &futures.PositionSummary{
			Pair:                         pair,
			Asset:                        asset.Futures,
			Currency:                     currency.BTC,
			NotionalSize:                 decimal.MustFromFloat(0),
			Leverage:                     decimal.MustFromFloat(100),
			MaintenanceMarginRequirement: decimal.MustFromFloat(0),
			InitialMarginRequirement:     decimal.MustFromFloat(0),
			EstimatedLiquidationPrice:    decimal.MustFromFloat(0),
			MarkPrice:                    decimal.MustFromFloat(3556.62),
			CurrentSize:                  decimal.MustFromFloat(0),
			ContractSize:                 decimal.MustFromFloat(0),
			ContractMultiplier:           decimal.MustFromFloat(10),
			ContractSettlementType:       futures.Inverse,
			AverageOpenPrice:             decimal.MustFromFloat(0),
			UnrealisedPNL:                decimal.MustFromFloat(0),
			RealisedPNL:                  decimal.MustFromFloat(0),
		}
		assert.Equal(t, exp, summary, "GetFuturesPositionSummary should convert the position")
	}
}

func TestGetOpenInterest(t *testing.T) {
	t.Parallel()
	_, err := e.GetOpenInterest(t.Context())
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "GetOpenInterest should require a pair")
	for _, a := range []asset.Item{asset.Spot, asset.Margin} {
		t.Run(a.String()+" refused", func(t *testing.T) {
			t.Parallel()
			_, err := e.GetOpenInterest(t.Context(), key.PairAsset{Base: currency.BTC.Item, Quote: currency.USDC.Item, Asset: a})
			assert.ErrorIsf(t, err, asset.ErrNotSupported, "GetOpenInterest should reject %s", a)
		})
	}

	pair := wrapperTestPair(t, asset.Futures)
	unsummarised := newWrapperServerExchange(t, func(string, json.RawMessage) string { return `{"jsonrpc":"2.0","result":[]}` })
	assert.NotPanics(t, func() {
		_, err = unsummarised.GetOpenInterest(t.Context(), key.PairAsset{Base: pair.Base.Item, Quote: pair.Quote.Item, Asset: asset.Futures})
	}, "GetOpenInterest should not panic without a book summary")
	assert.ErrorIs(t, err, errBookSummaryNotFound, "GetOpenInterest should report a pair Deribit does not summarise")

	resp, err := e.GetOpenInterest(t.Context(), key.PairAsset{Base: pair.Base.Item, Quote: pair.Quote.Item, Asset: asset.Futures})
	require.NoError(t, err, "GetOpenInterest must not error")
	require.Len(t, resp, 1, "GetOpenInterest must return the pair's open interest")
	if mockTests && !e.HTTPRecording {
		assert.Equal(t, 862167020.0, resp[0].OpenInterest, "GetOpenInterest should return the summary's open interest")
	} else {
		assert.Positive(t, resp[0].OpenInterest, "GetOpenInterest should return the pair's open interest")
	}

	t.Run("a spot pair after a futures one", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetOpenInterest(t.Context(), key.PairAsset{Base: pair.Base.Item, Quote: pair.Quote.Item, Asset: asset.Futures}, key.PairAsset{Base: currency.BTC.Item, Quote: currency.USDC.Item, Asset: asset.Spot})
		assert.ErrorIs(t, err, asset.ErrNotSupported, "GetOpenInterest should reject a spot pair after a futures one")
	})
	t.Run("a spot pair before a futures one", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetOpenInterest(t.Context(), key.PairAsset{Base: currency.BTC.Item, Quote: currency.USDC.Item, Asset: asset.Spot}, key.PairAsset{Base: pair.Base.Item, Quote: pair.Quote.Item, Asset: asset.Futures})
		assert.ErrorIs(t, err, asset.ErrNotSupported, "GetOpenInterest should reject a spot pair before a futures one")
	})
	type instrument struct {
		name         string
		a            asset.Item
		pair         currency.Pair
		currencies   string
		openInterest float64
	}
	future := instrument{name: "BTC-PERPETUAL", a: asset.Futures, pair: pair, currencies: `"base_currency":"BTC","quote_currency":"USD"`, openInterest: 20}
	option := instrument{name: "BTC-25DEC26-104000-C", a: asset.Options, pair: currency.NewPairWithDelimiter("BTC", "25DEC26-104000-C", currency.DashDelimiter), currencies: `"base_currency":"BTC","quote_currency":"BTC"`, openInterest: 21}
	linearOption := instrument{name: "XRP_USDC-27NOV26-2d5-C", a: asset.Options, pair: currency.NewPairWithDelimiter("XRP", "USDC-27NOV26-2d5-C", currency.UnderscoreDelimiter), currencies: `"base_currency":"XRP","quote_currency":"USDC"`, openInterest: 22.5}
	linearFuture := instrument{name: "BTC_USDC-PERPETUAL", a: asset.Futures, pair: currency.NewPairWithDelimiter("BTC", "USDC-PERPETUAL", currency.DashDelimiter), currencies: `"base_currency":"BTC","quote_currency":"USDC"`, openInterest: 23.25}
	for name, instruments := range map[string][]instrument{
		"an option before a future":       {option, future},
		"a future before a linear option": {future, linearOption},
		"a linear option before another":  {linearOption, option},
		"a linear future before another":  {linearFuture, future},
	} {
		t.Run("each pair's own open interest, "+name, func(t *testing.T) {
			t.Parallel()
			summaries := make(map[string]string, len(instruments))
			ex, sent := newRequestListingExchange(t, func(_ string, params json.RawMessage) string { return summaries[string(params)] })
			keys := make([]key.PairAsset, len(instruments))
			requests := make([]string, len(instruments))
			exp := make([]futures.OpenInterest, len(instruments))
			for i, in := range instruments {
				params := `{"instrument_name":"` + in.name + `"}`
				summaries[params] = `{"jsonrpc":"2.0","result":[{"instrument_name":"` + in.name + `",` + in.currencies + `,"creation_timestamp":1792117610661,"bid_price":1,"ask_price":2,"mid_price":3,"mark_price":4,"last":5,"high":6,"low":7,"price_change":8,"volume":9,"volume_usd":10,"volume_notional":11,` +
					`"open_interest":` + strconv.FormatFloat(in.openInterest, 'f', -1, 64) + `,"estimated_delivery_price":12,"current_funding":13,"funding_8h":14,"mark_iv":15,"interest_rate":16,"underlying_index":"index_price","underlying_price":17}]}`
				keys[i] = key.PairAsset{Base: in.pair.Base.Item, Quote: in.pair.Quote.Item, Asset: in.a}
				requests[i] = "public/get_book_summary_by_instrument " + params
				exp[i] = futures.OpenInterest{Key: key.NewExchangeAssetPair(ex.Name, in.a, in.pair), OpenInterest: in.openInterest}
			}
			resp, err := ex.GetOpenInterest(t.Context(), keys...)
			require.NoError(t, err, "GetOpenInterest must not error")
			assert.Equal(t, requests, sent(), "GetOpenInterest should ask once for each pair's summary, by its instrument's name")
			assert.Equal(t, exp, resp, "GetOpenInterest should return each pair's open interest under its own key, in the order requested")
		})
	}
}

// wrapperFundingRecords is the mock hourly funding history of BTC-PERPETUAL, as Deribit sends it
const wrapperFundingRecords = `[{"index_price":81556.85,"interest_1h":1.3808122211552417e-05,"interest_8h":6.311465614099483e-05,"prev_index_price":81576.93,"timestamp":1792026000000},{"index_price":80827.82,"interest_1h":1.105698059002636e-05,"interest_8h":7.917005619894089e-05,"prev_index_price":81416.4,"timestamp":1792036800000}]`

func TestGetLatestFundingRates(t *testing.T) {
	t.Parallel()
	pair := wrapperTestPair(t, asset.Futures)
	_, err := e.GetLatestFundingRates(t.Context(), nil)
	assert.ErrorIs(t, err, common.ErrNilPointer, "GetLatestFundingRates should reject a nil request")
	_, err = e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Futures, Pair: currency.NewPairWithDelimiter("BTC", "27NOV26", currency.DashDelimiter)})
	assert.ErrorIs(t, err, futures.ErrNotPerpetualFuture, "GetLatestFundingRates should reject a dated future")
	_, err = newResponseServerExchange(t, `{"jsonrpc":"2.0","result":[]}`).GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Futures, Pair: pair})
	assert.ErrorIs(t, err, fundingrate.ErrNoFundingRatesFound, "GetLatestFundingRates should report no funding records")

	ex := e
	var sent func() []string
	if mockTests {
		// The request covers the hours before now, which a recording cannot match
		ex, sent = newRequestListingExchange(t, func(string, json.RawMessage) string {
			return `{"jsonrpc":"2.0","result":` + wrapperFundingRecords + `}`
		})
	}
	before := time.Now()
	rates, err := ex.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Futures, Pair: pair})
	require.NoError(t, err, "GetLatestFundingRates must not error")
	require.Len(t, rates, 1, "GetLatestFundingRates must return the pair's rate")
	assert.Equal(t, pair, rates[0].Pair, "GetLatestFundingRates should return the pair's rate")
	assert.WithinRange(t, rates[0].TimeChecked, before, time.Now(), "GetLatestFundingRates should return when it asked for the rate")
	if mockTests {
		checked := rates[0].TimeChecked
		assert.Equal(t, []string{`public/get_funding_rate_history {"instrument_name":"BTC-PERPETUAL","start_timestamp":` + strconv.FormatInt(checked.Add(-16*time.Hour).UnixMilli(), 10) + `,"end_timestamp":` + strconv.FormatInt(checked.UnixMilli(), 10) + `}`},
			sent(), "GetLatestFundingRates should ask once for the perpetual's last 16 hours of rates")
		exp := fundingrate.LatestRateResponse{
			Exchange:       ex.Name,
			Asset:          asset.Futures,
			Pair:           pair,
			LatestRate:     fundingrate.Rate{Time: time.UnixMilli(1792036800000), Rate: decimal.MustFromFloat(1.105698059002636e-05)},
			TimeOfNextRate: time.UnixMilli(1792040400000),
			TimeChecked:    rates[0].TimeChecked,
		}
		assert.Equal(t, exp, rates[0], "GetLatestFundingRates should return the latest record's hourly rate and the next record's time")
	} else {
		assert.Equal(t, rates[0].LatestRate.Time.Add(time.Hour), rates[0].TimeOfNextRate, "GetLatestFundingRates should expect the next record an hour after the latest")
	}

	t.Run("a linear perpetual", func(t *testing.T) {
		t.Parallel()
		ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
			return `{"jsonrpc":"2.0","result":` + wrapperFundingRecords + `}`
		})
		_, err := ex.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Futures, Pair: currency.NewPairWithDelimiter("BTC", "USDC-PERPETUAL", currency.DashDelimiter)})
		require.NoError(t, err, "GetLatestFundingRates must not error")
		require.Len(t, sent(), 1, "GetLatestFundingRates must ask once")
		assert.Contains(t, sent()[0], `public/get_funding_rate_history {"instrument_name":"BTC_USDC-PERPETUAL",`, "GetLatestFundingRates should name a linear perpetual as Deribit does")
	})
}

func TestGetHistoricalFundingRates(t *testing.T) { //nolint:tparallel // Its limits can run out beside other tests, so only its cases run in parallel
	pair := wrapperTestPair(t, asset.Futures)
	start, end := time.UnixMilli(marketDataRangeStart), time.UnixMilli(marketDataRangeEnd)
	_, err := e.GetHistoricalFundingRates(t.Context(), nil)
	assert.ErrorIs(t, err, common.ErrNilPointer, "GetHistoricalFundingRates should reject a nil request")
	_, err = e.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.Futures, Pair: pair, StartDate: start, EndDate: end, IncludePayments: true})
	assert.ErrorIs(t, err, common.ErrNotYetImplemented, "GetHistoricalFundingRates should reject payments")
	_, err = e.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.Futures, Pair: pair, StartDate: end, EndDate: start})
	assert.ErrorIs(t, err, common.ErrStartAfterEnd, "GetHistoricalFundingRates should reject a start after the end")

	if !mockTests {
		end = time.Now()
		start = end.Add(-48 * time.Hour)
	}
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute) // Ends a pager that never stops
	t.Cleanup(cancel)
	rates, err := e.GetHistoricalFundingRates(ctx, &fundingrate.HistoricalRatesRequest{Asset: asset.Futures, Pair: pair, StartDate: start, EndDate: end})
	require.NoError(t, err, "GetHistoricalFundingRates must not error")
	require.NotEmpty(t, rates.FundingRates, "GetHistoricalFundingRates must return rates")
	assert.True(t, slices.IsSortedFunc(rates.FundingRates, func(a, b fundingrate.Rate) int { return a.Time.Compare(b.Time) }), "GetHistoricalFundingRates should return the rates oldest first")
	if mockTests && !e.HTTPRecording {
		require.Len(t, rates.FundingRates, 4, "GetHistoricalFundingRates must return the mock hours")
		exp := fundingrate.Rate{Time: time.UnixMilli(1792026000000), Rate: decimal.MustFromFloat(1.3808122211552417e-05)}
		assert.Equal(t, exp, rates.FundingRates[0], "GetHistoricalFundingRates should return each hour's rate")
		assert.Equal(t, exp.Time, rates.StartDate, "GetHistoricalFundingRates should start at the first rate")
		assert.Equal(t, rates.FundingRates[3], rates.LatestRate, "GetHistoricalFundingRates should return the last rate as the latest")
	}

	t.Run("paging", func(t *testing.T) {
		t.Parallel()
		const end = 1792036800000
		const hour = int64(time.Hour / time.Millisecond)
		records := func(last int64, count int) string {
			parts := make([]string, count)
			for i := range parts {
				parts[i] = `{"interest_1h":0.00001,"interest_8h":0.00008,"timestamp":` + strconv.FormatInt(last-int64(count-1-i)*hour, 10) + `}`
			}
			return `{"jsonrpc":"2.0","result":[` + strings.Join(parts, ",") + `]}`
		}
		var mu sync.Mutex
		var ends []int64
		ex := newWrapperServerExchange(t, func(_ string, params json.RawMessage) string {
			var req struct {
				EndTimestamp int64 `json:"end_timestamp"`
			}
			assert.NoError(t, json.Unmarshal(params, &req), "Decoding the params should not error")
			mu.Lock()
			ends = append(ends, req.EndTimestamp)
			requests := len(ends)
			mu.Unlock()
			if requests > 4 {
				return unexpectedRequestReply
			}
			if req.EndTimestamp == end {
				return records(end, maximumFundingRatePage)
			}
			return records(req.EndTimestamp+1-hour, 2)
		})
		pair := wrapperTestPair(t, asset.Futures)
		rates, err := ex.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.Futures, Pair: pair, StartDate: time.UnixMilli(end - 1000*hour), EndDate: time.UnixMilli(end)})
		require.NoError(t, err, "GetHistoricalFundingRates must not error")
		firstOfLast := end - int64(maximumFundingRatePage-1)*hour
		assert.Equal(t, []int64{end, firstOfLast - 1}, ends, "GetHistoricalFundingRates should end each earlier page before the last page's first record")
		exp := make([]fundingrate.Rate, maximumFundingRatePage+2)
		for i := range exp {
			exp[i] = fundingrate.Rate{Time: time.UnixMilli(firstOfLast + int64(i-2)*hour), Rate: decimal.MustFromFloat(0.00001)}
		}
		assert.Equal(t, exp, rates.FundingRates, "GetHistoricalFundingRates should combine the pages, oldest first")
	})

	t.Run("page overlap", func(t *testing.T) {
		t.Parallel()
		// Deribit returns at most 744 hourly funding records a page
		const pageSize = 744
		epoch := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
		// The rates rise by one an hour, from below zero
		rate := func(ts time.Time) int64 { return int64(ts.Sub(epoch)/time.Hour) - 2 }
		for _, window := range []struct {
			start, end time.Time
			// past is how far past the end asked for each page runs
			past time.Duration
		}{
			{start: epoch, end: epoch.Add(time.Hour)},
			{start: epoch, end: epoch.Add((pageSize - 1) * time.Hour)},
			{start: epoch, end: epoch.Add(pageSize * time.Hour)},
			{start: epoch, end: epoch.Add((pageSize + 1) * time.Hour)},
			{start: epoch, end: epoch.Add((2*pageSize + 1) * time.Hour)},
			// Two full pages, the earlier overlapping the later, with a third to come
			{start: epoch, end: epoch.Add((2*pageSize + 12) * time.Hour), past: 7 * time.Hour},
			// A single record at the end, with the next page's end falling on the start, then a full page of them
			{start: epoch.Add(time.Hour - time.Millisecond), end: epoch.Add(time.Hour)},
			{start: epoch.Add(time.Hour - time.Millisecond), end: epoch.Add(pageSize * time.Hour)},
		} {
			t.Run(window.end.Sub(window.start).String(), func(t *testing.T) {
				t.Parallel()
				var requests atomic.Int64
				// Return ascending hourly records after the requested start, including the end, keeping only the latest page,
				// so a page ending at the previous page's first record repeats it
				ex := newWrapperServerExchange(t, func(method string, params json.RawMessage) string {
					var req struct {
						InstrumentName string `json:"instrument_name"`
						StartTimestamp int64  `json:"start_timestamp"`
						EndTimestamp   int64  `json:"end_timestamp"`
					}
					if requests.Add(1) > 4 || method != "public/get_funding_rate_history" || json.Unmarshal(params, &req) != nil || req.InstrumentName != "BTC-PERPETUAL" {
						return unexpectedRequestReply
					}
					hour := time.Hour.Milliseconds()
					var records []string
					for ts := req.StartTimestamp/hour*hour + hour; ts <= min(req.EndTimestamp+window.past.Milliseconds(), window.end.UnixMilli()); ts += hour {
						records = append(records, `{"timestamp":`+strconv.FormatInt(ts, 10)+`,"interest_1h":`+strconv.FormatInt(rate(time.UnixMilli(ts)), 10)+`}`)
					}
					records = records[max(0, len(records)-pageSize):]
					return `{"jsonrpc":"2.0","result":[` + strings.Join(records, ",") + `]}`
				})
				pair := wrapperTestPair(t, asset.Futures)
				result, err := ex.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{
					Asset:           asset.Futures,
					Pair:            pair,
					PaymentCurrency: currency.USDT,
					StartDate:       window.start,
					EndDate:         window.end,
				})
				require.NoError(t, err, "GetHistoricalFundingRates must not error")
				// Compare semantic values, not timezone locations or decimal coefficient/exponent representations.
				result.StartDate = result.StartDate.UTC()
				result.LatestRate.Time = result.LatestRate.Time.UTC()
				result.LatestRate.Rate = decimal.MustFromString(result.LatestRate.Rate.String())
				for i := range result.FundingRates {
					result.FundingRates[i].Time = result.FundingRates[i].Time.UTC()
					result.FundingRates[i].Rate = decimal.MustFromString(result.FundingRates[i].Rate.String())
				}
				var expected []fundingrate.Rate
				for ts := window.start.Truncate(time.Hour).Add(time.Hour); !ts.After(window.end); ts = ts.Add(time.Hour) {
					expected = append(expected, fundingrate.Rate{Time: ts, Rate: decimal.NewFromInt(rate(ts))})
				}
				require.NotEmpty(t, expected, "the window must hold an hourly record")
				assert.Equal(t, &fundingrate.HistoricalRates{
					Exchange: ex.Name, Asset: asset.Futures, Pair: pair,
					PaymentCurrency: currency.USDT, StartDate: expected[0].Time, EndDate: window.end,
					FundingRates: expected, LatestRate: expected[len(expected)-1],
				}, result, "GetHistoricalFundingRates should retain every rate and its metadata across page boundaries")
				assert.LessOrEqual(t, requests.Load(), int64(1+int(window.end.Sub(window.start)/time.Hour)/pageSize), "pagination should stop after the last partial page")
			})
		}
	})

	t.Run("a dated future", func(t *testing.T) {
		t.Parallel()
		ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
			return `{"jsonrpc":"2.0","result":` + wrapperFundingRecords + `}`
		})
		_, err := ex.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.Futures, Pair: currency.NewPairWithDelimiter("BTC", "27NOV26", currency.DashDelimiter), StartDate: start, EndDate: end})
		assert.ErrorIs(t, err, futures.ErrNotPerpetualFuture, "GetHistoricalFundingRates should reject a dated future")
		assert.Empty(t, sent(), "GetHistoricalFundingRates should send nothing for a dated future")
	})

	t.Run("a linear perpetual", func(t *testing.T) {
		t.Parallel()
		ex, sent := newRequestListingExchange(t, func(string, json.RawMessage) string {
			return `{"jsonrpc":"2.0","result":` + wrapperFundingRecords + `}`
		})
		_, err := ex.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.Futures, Pair: currency.NewPairWithDelimiter("BTC", "USDC-PERPETUAL", currency.DashDelimiter), StartDate: time.UnixMilli(1792022400000), EndDate: time.UnixMilli(1792036800000)})
		require.NoError(t, err, "GetHistoricalFundingRates must not error")
		assert.Equal(t, []string{`public/get_funding_rate_history {"instrument_name":"BTC_USDC-PERPETUAL","start_timestamp":1792022400000,"end_timestamp":1792036800000}`}, sent(), "GetHistoricalFundingRates should name a linear perpetual as Deribit does")
	})

	t.Run("a full page Deribit repeats", func(t *testing.T) {
		t.Parallel()
		end := time.Date(2026, 3, 1, 0, 0, 0, 0, time.UTC)
		records := make([]string, 744)
		exp := make([]fundingrate.Rate, 744)
		for i := range records {
			recorded := end.Add(time.Duration(i-743) * time.Hour).UnixMilli()
			records[i] = `{"interest_1h":0.00001,"timestamp":` + strconv.FormatInt(recorded, 10) + `}`
			exp[i] = fundingrate.Rate{Time: time.UnixMilli(recorded), Rate: decimal.MustFromFloat(0.00001)}
		}
		var requests atomic.Int64
		ex := newWrapperServerExchange(t, func(string, json.RawMessage) string {
			if requests.Add(1) > 4 {
				return unexpectedRequestReply
			}
			return `{"jsonrpc":"2.0","result":[` + strings.Join(records, ",") + `]}`
		})
		rates, err := ex.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.Futures, Pair: wrapperTestPair(t, asset.Futures), StartDate: end.AddDate(0, 0, -60), EndDate: end})
		require.NoError(t, err, "GetHistoricalFundingRates must not error")
		assert.EqualValues(t, 2, requests.Load(), "GetHistoricalFundingRates should stop asking once a page starts no earlier than the last")
		assert.Equal(t, exp, rates.FundingRates, "GetHistoricalFundingRates should return each repeated hour once")
	})

	t.Run("empty window", func(t *testing.T) {
		t.Parallel()
		var requests atomic.Int64
		ex := newWrapperServerExchange(t, func(method string, params json.RawMessage) string {
			var req struct {
				InstrumentName string `json:"instrument_name"`
			}
			if requests.Add(1) > 4 || method != "public/get_funding_rate_history" || json.Unmarshal(params, &req) != nil || req.InstrumentName != "BTC-PERPETUAL" {
				return unexpectedRequestReply
			}
			return `{"jsonrpc":"2.0","result":[]}`
		})
		// The window holds hourly timestamps, so the pager has to ask; live, Deribit has no funding history this early
		start := time.Date(2018, 1, 1, 0, 0, 0, 0, time.UTC)
		_, err := ex.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{
			Asset:           asset.Futures,
			Pair:            wrapperTestPair(t, asset.Futures),
			PaymentCurrency: currency.USDT,
			StartDate:       start,
			EndDate:         start.Add(2 * time.Hour),
		})
		assert.ErrorIs(t, err, fundingrate.ErrNoFundingRatesFound, "GetHistoricalFundingRates should report a window without funding rates")
		assert.EqualValues(t, 1, requests.Load(), "GetHistoricalFundingRates should stop after an empty page")
	})
}

func TestPerpetualInstrument(t *testing.T) {
	t.Parallel()
	name, err := e.perpetualInstrument(asset.Futures, wrapperTestPair(t, asset.Futures))
	require.NoError(t, err, "perpetualInstrument must not error")
	assert.Equal(t, "BTC-PERPETUAL", name, "perpetualInstrument should return the perpetual's instrument name")
	_, err = e.perpetualInstrument(asset.Spot, currency.NewBTCUSDT())
	assert.ErrorIs(t, err, futures.ErrNotPerpetualFuture, "perpetualInstrument should reject spot")
	_, err = e.perpetualInstrument(asset.Futures, currency.EMPTYPAIR)
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "perpetualInstrument should reject an empty pair")
	t.Run("a linear perpetual", func(t *testing.T) {
		t.Parallel()
		name, err := e.perpetualInstrument(asset.Futures, currency.NewPairWithDelimiter("BTC", "USDC-PERPETUAL", currency.DashDelimiter))
		require.NoError(t, err, "perpetualInstrument must not error for a linear perpetual")
		assert.Equal(t, "BTC_USDC-PERPETUAL", name, "perpetualInstrument should name a linear perpetual as Deribit does")
	})
}

func TestAuthenticateWebsocket(t *testing.T) {
	t.Parallel()

	t.Run("live API", func(t *testing.T) {
		t.Parallel()
		if mockTests {
			t.Skip("the mocked case below checks the recorded replies")
		}
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex, _ := newWebsocketTestExchange(t)
		require.NoError(t, ex.AuthenticateWebsocket(t.Context()), "AuthenticateWebsocket must not error")
		assert.True(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "AuthenticateWebsocket should allow authenticated requests")
	})

	t.Run("mocked", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded replies are checked in mock mode")
		}
		ex, venue := newWebsocketTestExchange(t)
		require.NoError(t, ex.AuthenticateWebsocket(t.Context()), "AuthenticateWebsocket must not error")
		assert.True(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "AuthenticateWebsocket should allow authenticated requests")
		assert.Len(t, venue.receivedOn(requestVenueConnection, "public/auth"), 2, "AuthenticateWebsocket should log the request connection in, which the manager logged in first")
		assert.Len(t, venue.receivedOn(subscriptionVenueConnection, "public/auth"), 1, "AuthenticateWebsocket should log no other connection in")

		// The mock websocket authenticates only the test client ID's signature
		ex.SetCredentials(&accounts.Credentials{Key: "other-client-id", Secret: testClientSecret})
		var apiErr *APIError
		require.ErrorAs(t, ex.AuthenticateWebsocket(t.Context()), &apiErr, "AuthenticateWebsocket must return a failed login")
		assert.Equal(t, int64(13004), apiErr.Code, "AuthenticateWebsocket should return Deribit's invalid credentials error")
		assert.False(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "AuthenticateWebsocket should stop authenticated requests after a failed login")
	})

	t.Run("mocked, with another account's credentials carried", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the live tests share one websocket, whose logins they leave as they are")
		}
		ex, venue := newWebsocketTestExchange(t)
		venue.answerNext("public/auth", `{"result":{"access_token":"token"}}`)
		other := &accounts.Credentials{Key: "other-client-id", Secret: "other-client-secret"}
		require.NoError(t, ex.AuthenticateWebsocket(accounts.DeployCredentialsToContext(t.Context(), other)), "AuthenticateWebsocket must not error")
		assert.Equal(t, other, ex.connectionLogin(requestConnection(t, ex)), "AuthenticateWebsocket should log the request connection in as the account its caller names")
	})

	assert.ErrorIs(t, newTestExchange(t).AuthenticateWebsocket(t.Context()), websocket.ErrNotConnected, "AuthenticateWebsocket should error without a connection")
}

func TestSetup(t *testing.T) { //nolint:tparallel // Its saved orderbook depths case reads what Setup logs to the exchange sublogger through the process-wide log hook, so it runs serially while the parallel tests, which log there too, wait
	t.Run("disabled", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		require.NoError(t, ex.Setup(new(config.Exchange)), "Setup must not error for a disabled exchange")
		assert.False(t, ex.IsEnabled(), "Setup should leave a disabled exchange disabled")
	})

	t.Run("no configuration", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		assert.ErrorContains(t, ex.Setup(nil), "exchange config is nil", "Setup should reject a missing configuration")
	})

	t.Run("invalid proxy address", func(t *testing.T) {
		t.Parallel()
		err := testexch.SetupWithConfig(new(Exchange), func(c *config.Exchange) { c.ProxyAddress = "://" })
		assert.ErrorIs(t, err, exchange.ErrSettingProxyAddress, "Setup should return a failure to apply the configuration")
	})

	t.Run("websocket traffic timeout under a second", func(t *testing.T) {
		t.Parallel()
		err := testexch.SetupWithConfig(new(Exchange), func(c *config.Exchange) { c.WebsocketTrafficTimeout = time.Second - 1 })
		assert.ErrorContains(t, err, "invalid traffic timeout", "Setup should return a failure to set the websocket up")
	})

	t.Run("no websocket URL", func(t *testing.T) {
		t.Parallel()
		var exchCfg *config.Exchange
		require.NoError(t, testexch.SetupWithConfig(new(Exchange), func(c *config.Exchange) { exchCfg = c }), "SetupWithConfig must not error")
		ex := new(Exchange)
		ex.SetDefaults()
		ex.API.Endpoints = ex.NewEndpoints()
		ex.Accounts = accounts.MustNewAccounts(ex)
		assert.ErrorIs(t, ex.Setup(exchCfg), exchange.ErrEndpointPathNotFound, "Setup should need a websocket URL")
	})

	t.Run("connection failure", func(t *testing.T) {
		t.Parallel()
		var exchCfg *config.Exchange
		require.NoError(t, testexch.SetupWithConfig(new(Exchange), func(c *config.Exchange) { exchCfg = c }), "SetupWithConfig must not error")
		ex := new(Exchange)
		ex.SetDefaults()
		// The manager sets up no connection without the channel its connections signal traffic on
		ex.Websocket.TrafficAlert = nil
		ex.Accounts = accounts.MustNewAccounts(ex)
		assert.ErrorContains(t, ex.Setup(exchCfg), "traffic alert is nil", "Setup should return a failure to set a connection up")
	})

	for name, messageFilter := range map[string]any{
		"request connection already set up":      WebsocketRequestConnection,
		"subscription connection already set up": WebsocketSubscriptionConnection,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			var exchCfg *config.Exchange
			err := testexch.SetupWithConfig(ex, func(c *config.Exchange) {
				c.WebsocketTrafficTimeout = 0
				exchCfg = c
			})
			require.ErrorContains(t, err, "invalid traffic timeout", "SetupWithConfig must leave the manager named but not set up, as it then takes a connection of the test's")
			require.NoError(t, ex.Websocket.SetupNewConnection(&websocket.ConnectionSetup{
				URL:                      websocketURL,
				Connector:                ex.connectRequestConnection,
				Handler:                  ex.wsHandleData,
				MessageFilter:            messageFilter,
				SubscriptionsNotRequired: true,
			}), "SetupNewConnection must not error")
			exchCfg.WebsocketTrafficTimeout = time.Minute
			assert.ErrorContains(t, ex.Setup(exchCfg), "duplicate connection setup", "Setup should return a failure to set up either connection, though the other could be")
		})
	}

	for _, fills := range []bool{true, false} {
		for _, others := range []bool{true, false} {
			t.Run(fmt.Sprintf("fills feed %t, trade feed and trade saving %t", fills, others), func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.SetupWithConfig(ex, func(c *config.Exchange) {
					c.Features.Enabled.FillsFeed, c.Features.Enabled.TradeFeed, c.Features.Enabled.SaveTradeData = fills, others, others
				}), "SetupWithConfig must not error")
				notified := notification("user.trades.BTC-PERPETUAL.100ms", `[{"trade_id":"48079254","order_id":"4008965646","timestamp":1590484156350,"instrument_name":"BTC-PERPETUAL","direction":"sell","price":8954,"amount":20}]`)
				require.NoError(t, ex.wsHandleData(t.Context(), nil, notified), "wsHandleData must not error for the account's trade")
				if fills {
					exp := []fill.Data{{
						ID: "48079254", TradeID: "48079254", OrderID: "4008965646", Timestamp: time.UnixMilli(1590484156350), Exchange: ex.Name, AssetType: asset.Futures,
						CurrencyPair: currency.NewPairWithDelimiter("BTC", perpString, currency.DashDelimiter), Side: order.Sell, Price: 8954, Amount: 20,
					}}
					assert.Equal(t, exp, relayed(t, ex), "Setup should turn on the fills feed the configuration enables")
				} else {
					assert.ErrorIs(t, ex.Websocket.Fills.Update(fill.Data{}), fill.ErrFeedDisabled, "Setup should leave the fills feed off")
				}
				assertNothingRelayed(t, ex)
			})
		}
	}

	t.Run("websocket URL", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.SetupWithConfig(ex, func(c *config.Exchange) {
			c.API.Endpoints = map[string]string{exchange.WebsocketSpot.String(): testnetWebsocketURL}
		}), "SetupWithConfig must not error")
		urls, err := ex.Websocket.GetConfiguredWebsocketURLs()
		require.NoError(t, err, "GetConfiguredWebsocketURLs must not error")
		assert.Equal(t, []string{testnetWebsocketURL}, urls, "Setup should connect every connection to the configured websocket URL")
		// The connections are set up serially on ex, so setting one up must not disturb the other
		for _, filter := range []string{WebsocketRequestConnection, WebsocketSubscriptionConnection} {
			t.Run(subtestName(filter), func(t *testing.T) {
				_, err := ex.Websocket.CreateTestConnection(filter)
				assert.NoErrorf(t, err, "Setup should set up the %s connection", filter)
			})
		}
		defaultURL, err := ex.API.Endpoints.GetURL(exchange.RestFutures)
		require.NoError(t, err, "GetURL must not error")
		assert.Equal(t, apiURL, defaultURL, "Setup should keep the default REST URL")
	})

	t.Run("saved orderbook depths", func(t *testing.T) {
		// Not parallel: Setup's warnings are read through the process-wide log hook
		root, err := testutils.RootPathFromCWD()
		require.NoError(t, err, "RootPathFromCWD must not error")
		logs := logtest.Capture(t)
		type savedBook struct {
			channel  string
			asset    asset.Item
			pairs    currency.Pairs
			interval kline.Interval
			levels   int
			params   map[string]any
			suffix   string
			reset    bool
		}
		type savedCase struct {
			name                    string
			books                   []savedBook
			websocketDisabled       bool
			verbose                 bool
			autoPairUpdatesDisabled bool
		}
		btcPerp := currency.NewPairWithDelimiter("BTC", "PERPETUAL", currency.DashDelimiter)
		ethPerp := currency.NewPairWithDelimiter("ETH", "PERPETUAL", currency.DashDelimiter)
		channels := []string{subscription.OrderbookChannel, ChannelBook}
		scopes := []asset.Item{asset.All, asset.Futures}
		depths := []struct {
			name   string
			levels int
			suffix string
			reset  bool
		}{
			{name: "without levels", suffix: ".100ms"},
			{name: "at levels 1", levels: 1, suffix: ".none.1.100ms"},
			{name: "at levels 5", levels: 5, suffix: ".100ms", reset: true},
			{name: "at levels 10", levels: 10, suffix: ".none.10.100ms"},
			{name: "at levels 20", levels: 20, suffix: ".none.20.100ms"},
		}
		others := []savedCase{
			{name: "orderbook grouped by none at levels 5", books: []savedBook{{channel: subscription.OrderbookChannel, asset: asset.Futures, interval: kline.HundredMilliseconds, levels: 5, params: map[string]any{"group": "none"}, suffix: ".100ms", reset: true}}},
			{name: "orderbook grouped by the number 5 at levels 5", books: []savedBook{{channel: subscription.OrderbookChannel, asset: asset.Futures, interval: kline.HundredMilliseconds, levels: 5, params: map[string]any{"group": float64(5)}, suffix: ".100ms", reset: true}}},
			{name: "orderbook grouped by the number 5 at levels 10", books: []savedBook{{channel: subscription.OrderbookChannel, asset: asset.Futures, interval: kline.HundredMilliseconds, levels: 10, params: map[string]any{"group": float64(5)}, suffix: ".5.10.100ms"}}},
			{name: "orderbook at 1s at levels 5", books: []savedBook{{channel: subscription.OrderbookChannel, asset: asset.Futures, interval: kline.ThousandMilliseconds, levels: 5, suffix: ".agg2", reset: true}}},
			{name: "two books at unsupported levels", books: []savedBook{
				{channel: subscription.OrderbookChannel, asset: asset.Futures, interval: kline.HundredMilliseconds, levels: 5, suffix: ".100ms", reset: true},
				{channel: ChannelBook, asset: asset.Options, interval: kline.HundredMilliseconds, levels: 7, suffix: ".100ms", reset: true},
			}},
			{name: "two futures orderbooks for different pairs at unsupported levels", books: []savedBook{
				{channel: subscription.OrderbookChannel, asset: asset.Futures, pairs: currency.Pairs{btcPerp}, interval: kline.HundredMilliseconds, levels: 5, suffix: ".100ms", reset: true},
				{channel: subscription.OrderbookChannel, asset: asset.Futures, pairs: currency.Pairs{ethPerp}, interval: kline.HundredMilliseconds, levels: 7, suffix: ".100ms", reset: true},
			}},
			{name: "orderbook at levels 5 with the websocket disabled", websocketDisabled: true, books: []savedBook{{channel: subscription.OrderbookChannel, asset: asset.All, interval: kline.HundredMilliseconds, levels: 5, suffix: ".100ms", reset: true}}},
			{name: "orderbook at levels 5 with verbose logging", verbose: true, books: []savedBook{{channel: subscription.OrderbookChannel, asset: asset.Futures, interval: kline.HundredMilliseconds, levels: 5, suffix: ".100ms", reset: true}}},
			{name: "orderbook at levels 5 without automatic pair updates", autoPairUpdatesDisabled: true, books: []savedBook{{channel: subscription.OrderbookChannel, asset: asset.Futures, interval: kline.HundredMilliseconds, levels: 5, suffix: ".100ms", reset: true}}},
		}
		cases := make([]savedCase, 0, len(channels)*len(scopes)*len(depths)+len(others))
		for _, channel := range channels {
			for _, a := range scopes {
				for _, depth := range depths {
					cases = append(cases, savedCase{
						name:  channel + " for " + a.String() + " " + depth.name,
						books: []savedBook{{channel: channel, asset: a, interval: kline.HundredMilliseconds, levels: depth.levels, suffix: depth.suffix, reset: depth.reset}},
					})
				}
			}
		}
		cases = append(cases, others...)
		// Setup may change the exchange's websocket support, so the books expected come from that of an exchange not set up
		defaults := new(Exchange)
		defaults.SetDefaults()
		for _, tc := range cases {
			t.Run(tc.name, func(t *testing.T) {
				// Not parallel: each case reads the warnings its own Setup logs through the shared hook
				cfg := &config.Config{}
				require.NoError(t, cfg.LoadConfig(filepath.Join(root, "testdata", "configtest.json"), true), "LoadConfig must not error")
				exchCfg, err := cfg.GetExchangeConfig("Deribit")
				require.NoError(t, err, "GetExchangeConfig must not error")
				subs := exchCfg.Features.Subscriptions
				bookAt := slices.IndexFunc(subs, func(s *subscription.Subscription) bool { return s.Channel == subscription.OrderbookChannel })
				require.NotEqual(t, -1, bookAt, "the test config must subscribe Deribit's orderbooks")
				tickerAt := slices.IndexFunc(subs, func(s *subscription.Subscription) bool { return s.Channel == subscription.TickerChannel })
				require.NotEqual(t, -1, tickerAt, "the test config must subscribe Deribit's tickers")
				subs[tickerAt].Asset = asset.Futures
				subs[tickerAt].Pairs = currency.Pairs{ethPerp}
				booksAt := make(map[int]savedBook, len(tc.books))
				for i, b := range tc.books {
					s := &subscription.Subscription{Enabled: true, Channel: b.channel, Asset: b.asset, Pairs: b.pairs, Interval: b.interval, Levels: b.levels, Params: maps.Clone(b.params)}
					if i == 0 {
						subs[bookAt] = s
						booksAt[bookAt] = b
						continue
					}
					booksAt[len(subs)] = b
					subs = append(subs, s)
				}
				subs = append(subs, &subscription.Subscription{Channel: ChannelBook, Asset: asset.FutureCombo, Interval: kline.HundredMilliseconds, Levels: 5})
				exchCfg.Features.Subscriptions = subs
				exchCfg.Features.Enabled.Websocket = !tc.websocketDisabled
				exchCfg.Verbose = tc.verbose
				exchCfg.Features.Enabled.AutoPairUpdates = !tc.autoPairUpdatesDisabled
				path := filepath.Join(t.TempDir(), "config.json")
				require.NoError(t, cfg.SaveConfigToFile(path), "SaveConfigToFile must not error")

				saved := &config.Config{}
				require.NoError(t, saved.LoadConfig(path, true), "LoadConfig must not error for the saved configuration")
				exchCfg, err = saved.GetExchangeConfig("Deribit")
				require.NoError(t, err, "GetExchangeConfig must not error for the saved configuration")
				require.Len(t, exchCfg.Features.Subscriptions, len(subs), "the saved configuration must hold every subscription")
				configured := slices.Clone(exchCfg.Features.Subscriptions)
				savedSubs, err := json.Marshal(configured)
				require.NoError(t, err, "Marshal must not error for the saved subscriptions")
				var expSubs subscription.List
				var expWarnings []logtest.Line
				for i, s := range exchCfg.Features.Subscriptions {
					b, isBook := booksAt[i]
					if isBook {
						require.Equalf(t, b.levels, s.Levels, "the saved configuration must hold the %s book's levels", b.asset)
					}
					switch {
					case !s.Enabled:
					case isBook && b.reset:
						expSubs = append(expSubs, &subscription.Subscription{Enabled: true, Channel: b.channel, Asset: b.asset, Pairs: slices.Clone(s.Pairs), Interval: b.interval, Params: maps.Clone(b.params)})
						expWarnings = append(expWarnings, logtest.Line{Header: "[WARN]", SubLogger: "EXCHANGE", Message: "Deribit " + b.channel + " subscription for asset " + b.asset.String() + ": levels " + strconv.Itoa(b.levels) + " is unsupported, as a grouped book sends 1, 10 or 20 levels; using the default, the ungrouped book"})
					default:
						expSubs = append(expSubs, s)
					}
				}
				var expBooks []string
				for _, b := range tc.books {
					if len(b.pairs) != 0 {
						for _, p := range b.pairs {
							expBooks = append(expBooks, ChannelBook+"."+formatPairString(b.asset, p)+b.suffix)
						}
						continue
					}
					for _, a := range exchCfg.CurrencyPairs.GetAssetTypes(true) {
						if !defaults.IsAssetWebsocketSupported(a) || (b.asset != asset.All && a != b.asset) {
							continue
						}
						pairs, err := exchCfg.CurrencyPairs.GetPairs(a, true)
						require.NoErrorf(t, err, "GetPairs must not error for the saved %s pairs", a)
						for _, p := range pairs {
							expBooks = append(expBooks, ChannelBook+"."+formatPairString(a, p)+b.suffix)
						}
					}
				}
				require.NotEmpty(t, expBooks, "the test config must enable pairs for the books' assets")

				loggedBefore := len(logs())
				ex := new(Exchange)
				ex.SetDefaults()
				ex.Accounts = accounts.MustNewAccounts(ex)
				require.NoError(t, ex.Setup(exchCfg), "Setup must not error")
				warnings := slices.DeleteFunc(logs()[loggedBefore:], func(line logtest.Line) bool { return line.Header == "[INFO]" || line.Header == "[DEBUG]" })
				if len(expWarnings) == 0 {
					assert.Empty(t, warnings, "Setup should log no warning or error for saved books at levels Deribit sends")
				} else {
					assert.Equal(t, expWarnings, warnings, "Setup should log one warning for each saved book at unsupported levels, naming its levels and the default it uses")
				}

				assert.Equal(t, !tc.websocketDisabled, ex.Websocket.IsEnabled(), "Setup should enable the websocket as saved")
				assert.Equal(t, !tc.websocketDisabled, exchCfg.Features.Enabled.Websocket, "Setup should leave the saved websocket setting as saved")
				require.Len(t, exchCfg.Features.Subscriptions, len(configured), "Setup must keep every subscription in the configuration")
				for i, s := range configured {
					assert.Samef(t, s, exchCfg.Features.Subscriptions[i], "Setup should keep the configuration's %s subscription", s.Channel)
				}
				require.Len(t, ex.Features.Subscriptions, len(expSubs), "Setup must keep every enabled saved subscription")
				for i, exp := range expSubs {
					if slices.Contains(configured, exp) {
						assert.Samef(t, exp, ex.Features.Subscriptions[i], "Setup should keep the saved %s subscription", exp.Channel)
					} else {
						assert.Equalf(t, exp, ex.Features.Subscriptions[i], "Setup should subscribe the saved %s ungrouped, otherwise as saved", exp.Channel)
					}
				}

				// Recording that Deribit routes no spot pair to Coinbase Exchange keeps generating from requesting instruments
				_, err = ex.tradablePairs(asset.Spot, nil)
				require.NoError(t, err, "tradablePairs must not error")
				generated, err := ex.generateSubscriptions(t.Context())
				require.NoError(t, err, "generateSubscriptions must not error")
				setupSubs, err := json.Marshal(exchCfg.Features.Subscriptions)
				require.NoError(t, err, "Marshal must not error for the configuration's subscriptions after Setup")
				assert.JSONEq(t, string(savedSubs), string(setupSubs), "Setup and generating the subscriptions should leave the saved configuration's subscriptions as saved")
				var books, tickers []string
				for _, s := range generated {
					switch {
					case strings.HasPrefix(s.QualifiedChannel, ChannelBook+"."):
						books = append(books, s.QualifiedChannel)
					case strings.HasPrefix(s.QualifiedChannel, ChannelTicker+"."):
						tickers = append(tickers, s.QualifiedChannel)
					}
				}
				assert.ElementsMatch(t, expBooks, books, "generateSubscriptions should subscribe each pair's book at the saved levels, or ungrouped for levels Deribit does not send")
				assert.Equal(t, []string{"ticker.ETH-PERPETUAL.100ms"}, tickers, "generateSubscriptions should subscribe the ticker for its saved pair alone")

				if b := tc.books[0]; b.reset {
					ex.Features.Subscriptions = subscription.List{{Enabled: true, Channel: b.channel, Asset: b.asset, Interval: b.interval, Levels: b.levels, Params: maps.Clone(b.params)}}
					_, err = ex.generateSubscriptions(t.Context())
					assert.ErrorIs(t, err, subscription.ErrInvalidLevel, "generateSubscriptions should refuse a book set in code at levels Deribit does not send")
				}
			})
		}
	})
}
