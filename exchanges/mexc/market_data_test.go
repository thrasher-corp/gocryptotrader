package mexc

import (
	"context"
	"net/http"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
)

// TestTickerListUnmarshalJSON decodes the 24hr ticker in both of the shapes the endpoint returns: an
// object for a single symbol and an array otherwise. The first byte decides which is decoded, so a
// malformed array reports its own fault rather than a failed retry as a single object.
func TestTickerListUnmarshalJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, input string
		want        []string
	}{
		{"object", `{"symbol":"BTCUSDT","lastPrice":"1"}`, []string{"BTCUSDT"}},
		{"object after whitespace", " \n\t{\"symbol\":\"BTCUSDT\"}", []string{"BTCUSDT"}},
		{"array", `[{"symbol":"BTCUSDT"},{"symbol":"ETHUSDT"}]`, []string{"BTCUSDT", "ETHUSDT"}},
		{"empty array", `[]`, []string{}},
		{"null", `null`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var list TickerList
			require.NoError(t, json.Unmarshal([]byte(tc.input), &list), "Unmarshal must not error")
			got := make([]string, 0, len(list))
			for i := range list {
				got = append(got, list[i].Symbol)
			}
			if tc.want == nil {
				assert.Empty(t, list, "null should decode to an empty list")
				return
			}
			assert.Equal(t, tc.want, got, "the decoded symbols should match")
		})
	}
	var list TickerList
	err := json.Unmarshal([]byte(`[{"symbol":1}]`), &list)
	require.Error(t, err, "a malformed array element must be reported")
	assert.NotContains(t, err.Error(), "array", "the error should describe the malformed element, not a retry as a single object")
}

func TestGetSystemTime(t *testing.T) {
	t.Parallel()
	result, err := e.GetSystemTime(t.Context())
	require.NoError(t, err, "GetSystemTime must not error")
	assert.False(t, result.Time().IsZero(), "GetSystemTime should return the server's time")
}

func TestGetDefaultSymbols(t *testing.T) {
	t.Parallel()
	result, err := e.GetDefaultSymbols(t.Context())
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetOfflineSymbols(t *testing.T) {
	t.Parallel()
	t.Run("request and reply", func(t *testing.T) {
		t.Parallel()
		testDocumentedEndpoint(t, &documentedEndpoint{
			method: http.MethodGet,
			path:   "/api/v3/symbol/offline",
			body:   `{"data":[{"symbol":"LVNUSDT","state":3},{"symbol":"LOKAUSDT","state":3,"offlineTime":1724125694000}]}`,
			call: func(ctx context.Context, t *testing.T, e *Exchange) {
				t.Helper()
				symbols, err := e.GetOfflineSymbols(ctx)
				require.NoError(t, err, "GetOfflineSymbols must not error")
				require.Len(t, symbols, 2, "both offline symbols must be decoded")
				assert.Equal(t, uint8(3), symbols[0].State, "State should be decoded")
				assert.True(t, symbols[0].OfflineTime.Time().IsZero(), "an absent offlineTime should decode to the zero time")
				assert.Equal(t, int64(1724125694000), symbols[1].OfflineTime.Time().UnixMilli(), "OfflineTime should be decoded")
			},
			live: func(ctx context.Context, t *testing.T) {
				t.Helper()
				symbols, err := e.GetOfflineSymbols(ctx)
				require.NoError(t, err, "GetOfflineSymbols must not error")
				require.NotEmpty(t, symbols, "the venue must list offline symbols")
				for _, s := range symbols {
					assert.NotEmpty(t, s.Symbol, "Symbol should be decoded")
					assert.Containsf(t, []uint8{2, 3}, s.State, "%s State should be suspended or delisted", s.Symbol)
				}
			},
		})
	})
}

func TestGetSymbols(t *testing.T) {
	t.Parallel()
	// Decodes the base and quote assets into currency codes, so callers compare them with Code.Equal rather than
	// by string.
	t.Run("currency fields decode as codes", func(t *testing.T) {
		t.Parallel()
		var symbol SymbolDetail
		require.NoError(t, json.Unmarshal([]byte(`{"symbol":"BTCUSDT","baseAsset":"BTC","quoteAsset":"USDT"}`), &symbol), "Unmarshal must not error")
		assert.True(t, symbol.BaseAsset.Equal(currency.BTC), "BaseAsset should decode as BTC")
		assert.True(t, symbol.QuoteAsset.Equal(currency.USDT), "QuoteAsset should decode as USDT")
	})

	_, err := e.GetSymbols(t.Context(), nil)
	assert.NoError(t, err)

	result, err := e.GetSymbols(t.Context(), []string{})
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetOrderbook(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrderbook(t.Context(), currency.EMPTYPAIR, 10)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetOrderbook(t.Context(), spotTradablePair, 10)
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetRecentTradesList(t *testing.T) {
	t.Parallel()
	_, err := e.GetRecentTradesList(t.Context(), currency.EMPTYPAIR, 10)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetRecentTradesList(t.Context(), spotTradablePair, 10)
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetAggregatedTrades(t *testing.T) {
	t.Parallel()
	startTime, endTime := recentWindow()
	_, err := e.GetAggregatedTrades(t.Context(), currency.EMPTYPAIR, endTime, startTime, 0)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	_, err = e.GetAggregatedTrades(t.Context(), spotTradablePair, endTime, startTime, 0)
	require.ErrorIs(t, err, common.ErrStartAfterEnd)
	_, err = e.GetAggregatedTrades(t.Context(), spotTradablePair, startTime, time.Time{}, 0)
	assert.ErrorIs(t, err, common.ErrDateUnset, "a start time without an end time should be rejected")
	_, err = e.GetAggregatedTrades(t.Context(), spotTradablePair, time.Time{}, endTime, 0)
	assert.ErrorIs(t, err, common.ErrDateUnset, "an end time without a start time should be rejected")

	result, err := e.GetAggregatedTrades(t.Context(), spotTradablePair, startTime, endTime, 0)
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestIntervalToString(t *testing.T) {
	t.Parallel()
	_, err := intervalToString(kline.TenMin)
	require.ErrorIs(t, err, kline.ErrUnsupportedInterval)

	intervalString, err := intervalToString(kline.FiveMin)
	require.NoError(t, err)
	assert.NotEmpty(t, intervalString)
}

func TestIntervalFromString(t *testing.T) {
	t.Parallel()
	_, err := IntervalFromString("invalid")
	require.ErrorIs(t, err, kline.ErrInvalidInterval)

	interval, err := IntervalFromString("Min5")
	require.NoError(t, err)
	assert.Equal(t, kline.FiveMin, interval)

	interval, err = IntervalFromString("1d")
	require.NoError(t, err)
	assert.Equal(t, kline.OneDay, interval)
}

func TestGetCandlestick(t *testing.T) {
	t.Parallel()
	t.Run("nil request is refused", func(t *testing.T) {
		t.Parallel()
		_, err := e.GetCandlestick(t.Context(), nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "GetCandlestick should refuse a nil request")
	})
	t.Run("start after end is refused", func(t *testing.T) {
		t.Parallel()
		startTime, endTime := recentWindow()
		_, err := newUnsentTestExchange(t).GetCandlestick(t.Context(), &CandlestickRequest{Symbol: spotTradablePair, Interval: "5m", StartTime: endTime, EndTime: startTime})
		assert.ErrorIs(t, err, common.ErrStartAfterEnd, "GetCandlestick should refuse a start after the end")
	})
	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			req  *CandlestickRequest
			want url.Values
		}{
			{
				name: "every field",
				req:  &CandlestickRequest{Symbol: currency.NewBTCUSDT(), Interval: "5m", StartTime: requestFieldsStart, EndTime: requestFieldsEnd, Limit: 100},
				want: url.Values{"symbol": {"BTCUSDT"}, "interval": {"5m"}, "startTime": {"1793491200123"}, "endTime": {"1793577600456"}, "limit": {"100"}},
			},
			{
				name: "every field but the window",
				req:  &CandlestickRequest{Symbol: currency.NewBTCUSDT(), Interval: "5m", Limit: 100},
				want: url.Values{"symbol": {"BTCUSDT"}, "interval": {"5m"}, "limit": {"100"}},
			},
			{
				name: "a start without an end",
				req:  &CandlestickRequest{Symbol: currency.NewBTCUSDT(), Interval: "5m", StartTime: requestFieldsStart},
				want: url.Values{"symbol": {"BTCUSDT"}, "interval": {"5m"}, "startTime": {"1793491200123"}},
			},
			{
				name: "an end without a start",
				req:  &CandlestickRequest{Symbol: currency.NewBTCUSDT(), Interval: "5m", EndTime: requestFieldsEnd},
				want: url.Values{"symbol": {"BTCUSDT"}, "interval": {"5m"}, "endTime": {"1793577600456"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				sent := captureRequest(t, `[]`, func(ex *Exchange) error {
					_, err := ex.GetCandlestick(t.Context(), tc.req)
					return err
				})
				assert.Equal(t, http.MethodGet, sent.method, "the request method should be GET")
				assert.Equal(t, "/api/v3/klines", sent.path, "the request path should be the candle endpoint's")
				assert.Empty(t, sent.keys, "a public request should carry no API key header")
				assert.Empty(t, sent.body, "the request should carry no body")
				assert.Equal(t, tc.want, sent.query, "the request should carry every field set and nothing else")
			})
		}
	})

	intervalString, err := intervalToString(kline.FiveMin)
	require.NoError(t, err)

	startTime, endTime := recentWindow()
	_, err = e.GetCandlestick(t.Context(), &CandlestickRequest{Interval: intervalString, StartTime: startTime, EndTime: endTime})
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	_, err = e.GetCandlestick(t.Context(), &CandlestickRequest{Symbol: spotTradablePair, StartTime: startTime, EndTime: endTime})
	require.ErrorIs(t, err, kline.ErrUnsupportedInterval)

	result, err := e.GetCandlestick(t.Context(), &CandlestickRequest{Symbol: spotTradablePair, Interval: "5m", StartTime: startTime, EndTime: endTime, Limit: 100})
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetCurrentAveragePrice(t *testing.T) {
	t.Parallel()
	_, err := e.GetCurrentAveragePrice(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetCurrentAveragePrice(t.Context(), spotTradablePair)
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGet24HourTickerPriceChangeStatistics(t *testing.T) {
	t.Parallel()
	result, err := e.Get24HourTickerPriceChangeStatistics(t.Context(), []string{})
	require.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.Get24HourTickerPriceChangeStatistics(t.Context(), []string{spotTradablePair.String()})
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetSymbolPriceTicker(t *testing.T) {
	t.Parallel()
	_, err := e.GetSymbolPriceTicker(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty)

	result, err := e.GetSymbolPriceTicker(t.Context(), spotTradablePair)
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetSymbolsPriceTicker(t *testing.T) {
	result, err := e.GetSymbolsPriceTicker(t.Context(), []string{})
	require.NoError(t, err)
	assert.NotNil(t, result)

	result, err = e.GetSymbolsPriceTicker(t.Context(), []string{spotTradablePair.String()})
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetSymbolOrderbookTicker(t *testing.T) {
	t.Parallel()
	_, err := e.GetSymbolOrderbookTicker(t.Context(), currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrSymbolStringEmpty)

	result, err := e.GetSymbolOrderbookTicker(t.Context(), spotTradablePair)
	require.NoError(t, err)
	assert.NotNil(t, result)
}

func TestGetOrderbookTickers(t *testing.T) {
	t.Parallel()
	result, err := e.GetOrderbookTickers(t.Context())
	require.NoError(t, err)
	assert.NotNil(t, result)
}
