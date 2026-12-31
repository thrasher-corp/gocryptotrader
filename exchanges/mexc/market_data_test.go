package mexc

import (
	"context"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// marketDataTestSentRequest checks that call, run as captureRequest runs it, sends one unsigned GET request to
// path, carrying params in its query and nothing else
func marketDataTestSentRequest(t *testing.T, reply string, call func(*Exchange) error, path string, params url.Values) {
	t.Helper()
	sent := captureRequest(t, reply, call)
	assert.Equal(t, http.MethodGet, sent.method, "the request method should be GET")
	assert.Equal(t, path, sent.path, "the request path should be the endpoint's")
	assert.Empty(t, sent.keys, "a public request should carry no API key header")
	assert.Empty(t, sent.body, "the request should carry no body")
	assert.Equal(t, params, sent.query, "the request should carry every field set and nothing else")
}

// marketDataAssertSymbolNames checks a live list of symbol names holds each once, written as the venue writes them:
// upper case and without whitespace
func marketDataAssertSymbolNames(t *testing.T, symbols []string) {
	t.Helper()
	assert.Len(t, slices.Compact(slices.Sorted(slices.Values(symbols))), len(symbols), "each symbol should be listed once")
	for _, symbol := range symbols {
		assert.NotEmpty(t, symbol, "every symbol should carry its name")
		assert.Equalf(t, strings.ToUpper(symbol), symbol, "%s should be written in upper case", symbol)
		assert.Falsef(t, strings.ContainsFunc(symbol, unicode.IsSpace), "%s should hold no whitespace", symbol)
	}
}

// TestTickerListUnmarshalJSON decodes the 24hr ticker in both of the shapes the endpoint returns: an
// object for a single symbol and an array otherwise. The first byte decides which is decoded, so a
// malformed array reports its own fault rather than a failed retry as a single object.
func TestTickerListUnmarshalJSON(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, input string
		exp         TickerList
	}{
		{"object", `{"symbol":"BTCUSDT","lastPrice":"1"}`, TickerList{{Symbol: "BTCUSDT", LastPrice: 1}}},
		{"object after whitespace", " \n\t{\"symbol\":\"BTCUSDT\"}", TickerList{{Symbol: "BTCUSDT"}}},
		{"array", `[{"symbol":"BTCUSDT"},{"symbol":"ETHUSDT"}]`, TickerList{{Symbol: "BTCUSDT"}, {Symbol: "ETHUSDT"}}},
		{"empty array", `[]`, TickerList{}},
		{"null", `null`, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var list TickerList
			require.NoError(t, json.Unmarshal([]byte(tc.input), &list), "Unmarshal must not error")
			assert.Equal(t, tc.exp, list, "the decoded tickers should match")
		})
	}
	t.Run("malformed array element", func(t *testing.T) {
		t.Parallel()
		var list TickerList
		err := json.Unmarshal([]byte(`[{"symbol":1}]`), &list)
		require.Error(t, err, "a malformed array element must be reported")
		assert.NotContains(t, err.Error(), "array", "the error should describe the malformed element, not a retry as a single object")
	})
}

func TestGetSystemTime(t *testing.T) {
	t.Parallel()
	start := time.Now()
	result, err := e.GetSystemTime(t.Context())
	require.NoError(t, err, "GetSystemTime must not error")
	if !mockTests {
		assert.WithinRange(t, result.Time(), start.Add(-10*time.Second), time.Now().Add(10*time.Second), "the server time should lie within 10 s of the local time around the call")
		return
	}
	assert.Equal(t, types.Time(time.UnixMilli(1767211150479)), result, "GetSystemTime should decode the recorded server time")
}

func TestGetDefaultSymbols(t *testing.T) {
	t.Parallel()
	result, err := e.GetDefaultSymbols(t.Context())
	require.NoError(t, err, "GetDefaultSymbols must not error")
	if !mockTests {
		require.NotEmpty(t, result, "the venue must list its API default symbols")
		marketDataAssertSymbolNames(t, result)
		return
	}
	var exp []string
	require.NoError(t, json.Unmarshal([]byte(recordedData(t, "/api/v3/defaultSymbols", "")), &exp), "Unmarshal must not error for the recorded symbols")
	require.Len(t, exp, 1991, "the recording must keep every symbol MEXC listed")
	assert.Equal(t, exp, result, "GetDefaultSymbols should decode every recorded symbol in order")
}

func TestGetOfflineSymbols(t *testing.T) {
	t.Parallel()
	t.Run("request and reply", func(t *testing.T) {
		t.Parallel()
		result, err := e.GetOfflineSymbols(t.Context())
		require.NoError(t, err, "GetOfflineSymbols must not error")
		if !mockTests {
			require.NotEmpty(t, result, "the venue must list offline symbols")
			end := time.Now()
			symbols := make([]string, 0, len(result))
			for _, s := range result {
				require.NotNil(t, s, "every offline symbol must be decoded")
				symbols = append(symbols, s.Symbol)
				assert.Containsf(t, []uint8{2, 3}, s.State, "%s State should be suspended or delisted", s.Symbol)
				if s.State == 3 && !s.OfflineTime.Time().IsZero() {
					assert.WithinRangef(t, s.OfflineTime.Time(), time.Date(2018, time.January, 1, 0, 0, 0, 0, time.UTC), end.Add(10*time.Second), "%s should have been delisted between the venue's launch and the call", s.Symbol)
				}
			}
			marketDataAssertSymbolNames(t, symbols)
			return
		}
		exp := []*OfflineSymbol{
			{Symbol: "RUNOLD1USDT", State: 3},
			{Symbol: "EDOMUSDT", State: 3, OfflineTime: types.Time(time.UnixMilli(1785420307000))},
			{Symbol: "NATUSDT", State: 3, OfflineTime: types.Time(time.UnixMilli(1782482766000))},
			{Symbol: "索拉拉USDT", State: 3, OfflineTime: types.Time(time.UnixMilli(1771510084000))},
			{Symbol: "DEVVEUSDT", State: 3, OfflineTime: types.Time(time.UnixMilli(1787407604000))},
		}
		assert.Equal(t, exp, result, "GetOfflineSymbols should decode the recorded symbols, with and without an offline time")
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

	t.Run("two symbols", func(t *testing.T) {
		t.Parallel()
		handler, requests := countRequests(spotHandler(t, spotRoute{method: http.MethodGet, path: "exchangeInfo", params: url.Values{"symbols": {"BTCUSDT,ETHUSDT"}}, public: true, reply: "{}"}))
		ex := testExchangeFor(t, handler, liveUnavailable)
		_, err := ex.GetSymbols(t.Context(), []string{"BTCUSDT", "ETHUSDT"})
		require.NoError(t, err, "GetSymbols must ask for both symbols")
		assert.EqualValues(t, 1, requests.Load(), "the request should be sent once")
	})

	btcUSDT := &SymbolDetail{
		Symbol:                     "BTCUSDT",
		Status:                     1,
		BaseAsset:                  currency.BTC,
		BaseAssetPrecision:         8,
		QuoteAsset:                 currency.USDT,
		QuotePrecision:             2,
		QuoteAssetPrecision:        2,
		BaseCommissionPrecision:    8,
		QuoteCommissionPrecision:   2,
		OrderTypes:                 []string{"LIMIT", "MARKET", "LIMIT_MAKER"},
		QuoteAmountPrecision:       1,
		BaseSizePrecision:          0.000001,
		Permissions:                []string{"SPOT"},
		Filters:                    []SymbolFilter{{FilterType: filterPercentPriceBySide, BidMultiplierUp: 0.005, AskMultiplierDown: 0.005}},
		MaxQuoteAmount:             4000000,
		TakerCommission:            0.0005,
		QuoteAmountPrecisionMarket: 1,
		MaxQuoteAmountMarket:       4000000,
		FullName:                   "Bitcoin",
		TradeSideType:              1,
	}
	// listedUSDT is a recorded USDT market listed for spot trading through the API
	listedUSDT := func(base, fullName string, baseAssetPrecision, quotePrecision float64, baseSizePrecision, multiplier, maxQuoteAmountMarket types.Number) *SymbolDetail {
		return &SymbolDetail{
			Symbol:                     base + "USDT",
			Status:                     1,
			BaseAsset:                  currency.NewCode(base),
			BaseAssetPrecision:         baseAssetPrecision,
			QuoteAsset:                 currency.USDT,
			QuotePrecision:             quotePrecision,
			QuoteAssetPrecision:        quotePrecision,
			BaseCommissionPrecision:    baseAssetPrecision,
			QuoteCommissionPrecision:   quotePrecision,
			OrderTypes:                 []string{"LIMIT", "MARKET", "LIMIT_MAKER"},
			IsSpotTradingAllowed:       true,
			QuoteAmountPrecision:       1,
			BaseSizePrecision:          baseSizePrecision,
			Permissions:                []string{"SPOT"},
			Filters:                    []SymbolFilter{{FilterType: filterPercentPriceBySide, BidMultiplierUp: multiplier, AskMultiplierDown: multiplier}},
			MaxQuoteAmount:             2000000,
			TakerCommission:            0.0005,
			QuoteAmountPrecisionMarket: 1,
			MaxQuoteAmountMarket:       maxQuoteAmountMarket,
			FullName:                   fullName,
			TradeSideType:              1,
		}
	}
	catalogue := &ExchangeConfig{
		Timezone:        "CST",
		ServerTime:      types.Time(time.UnixMilli(1767211147355)),
		RateLimits:      json.RawMessage(`[]`),
		ExchangeFilters: json.RawMessage(`[]`),
		Symbols: []*SymbolDetail{
			btcUSDT,
			listedUSDT("METAL", "Metal Blockchain", 2, 5, 0.1, 0.2, 100000),
			listedUSDT("RARI", "Rarible", 2, 4, 0.0001, 0.2, 100000),
			listedUSDT("PYTH", "Pyth Network", 2, 5, 0, 0.02, 200000),
			listedUSDT("AO", "AO", 2, 3, 0, 0.2, 100000),
			listedUSDT("AMPED", "Amped Finance", 2, 5, 0, 0.2, 100000),
		},
	}
	for _, tc := range []struct {
		name    string
		symbols []string
		exp     *ExchangeConfig
	}{
		{name: "nil symbols", exp: catalogue},
		{name: "no symbols", symbols: []string{}, exp: catalogue},
		{
			name:    "a symbol",
			symbols: []string{spotTradablePair.String()},
			exp: &ExchangeConfig{
				Timezone:        "CST",
				ServerTime:      types.Time(time.UnixMilli(1767211169287)),
				RateLimits:      json.RawMessage(`[]`),
				ExchangeFilters: json.RawMessage(`[]`),
				Symbols:         []*SymbolDetail{btcUSDT},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			result, err := e.GetSymbols(t.Context(), tc.symbols)
			require.NoError(t, err, "GetSymbols must not error")
			if !mockTests {
				require.NotNil(t, result, "GetSymbols must return the catalogue")
				// The venue caches the catalogue for a while, so its server time trails the call
				assert.WithinRange(t, result.ServerTime.Time(), start.Add(-time.Hour), time.Now().Add(10*time.Second), "the catalogue's server time should be recent")
				require.NotEmpty(t, result.Symbols, "the catalogue must hold symbols")
				names := make([]string, 0, len(result.Symbols))
				for _, s := range result.Symbols {
					require.NotNil(t, s, "every symbol must be decoded")
					names = append(names, s.Symbol)
					assert.Containsf(t, []types.Number{1, 2, 3}, s.Status, "%s should be online, paused or offline", s.Symbol)
					assert.Containsf(t, []uint8{1, 2, 3, 4}, s.TradeSideType, "%s should carry a documented trade side type", s.Symbol)
					assert.Falsef(t, s.BaseAsset.IsEmpty() || s.QuoteAsset.IsEmpty(), "%s should name its base and quote assets", s.Symbol)
				}
				marketDataAssertSymbolNames(t, names)
				assert.Contains(t, names, spotTradablePair.String(), "the catalogue should list the test pair")
				if len(tc.symbols) == 1 {
					require.Len(t, result.Symbols, 1, "a symbol's catalogue must hold that symbol alone")
					s := result.Symbols[0]
					assert.True(t, s.BaseAsset.Equal(currency.BTC) && s.QuoteAsset.Equal(currency.USDT), "the symbol should be BTC quoted in USDT")
					assert.Subset(t, []string{"LIMIT", "MARKET", "LIMIT_MAKER", "IMMEDIATE_OR_CANCEL", "FILL_OR_KILL", "STOP_MARKET_ORDER"}, s.OrderTypes, "the symbol's order types should be documented ones")
					assert.Contains(t, s.Permissions, "SPOT", "the symbol should be traded on spot")
					assert.Positive(t, s.MaxQuoteAmount.Float64(), "the symbol's maximum quote amount should be positive")
					assert.GreaterOrEqual(t, s.TakerCommission.Float64(), s.MakerCommission.Float64(), "the taker rate should be at least the maker rate")
					for _, f := range s.Filters {
						assert.Equal(t, filterPercentPriceBySide, f.FilterType, "the symbol's filters should be documented ones")
						assert.Positive(t, f.BidMultiplierUp.Float64(), "the buy price bound should be positive")
						assert.Positive(t, f.AskMultiplierDown.Float64(), "the sell price bound should be positive")
					}
				}
				return
			}
			assert.Equal(t, tc.exp, result, "GetSymbols should decode the recorded catalogue")
		})
	}
}

var marketDataLimitRequestCases = []struct {
	name  string
	limit uint64
	want  url.Values
}{
	{name: "a limit", limit: 10, want: url.Values{"symbol": {"BTCUSDT"}, "limit": {"10"}}},
	{name: "a limit of 1", limit: 1, want: url.Values{"symbol": {"BTCUSDT"}, "limit": {"1"}}},
	{name: "no limit", want: url.Values{"symbol": {"BTCUSDT"}}},
	{name: "a limit at or above 2^63", limit: math.MaxUint64, want: url.Values{"symbol": {"BTCUSDT"}, "limit": {"18446744073709551615"}}},
}

func TestGetOrderbook(t *testing.T) {
	t.Parallel()
	t.Run("empty pair is refused", func(t *testing.T) {
		t.Parallel()
		_, err := newUnsentTestExchange(t).GetOrderbook(t.Context(), currency.EMPTYPAIR, 10)
		assert.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "GetOrderbook should refuse an empty pair")
	})
	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range marketDataLimitRequestCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				marketDataTestSentRequest(t, `{}`, func(ex *Exchange) error {
					_, err := ex.GetOrderbook(t.Context(), currency.NewBTCUSDT(), tc.limit)
					return err
				}, "/api/v3/depth", tc.want)
			})
		}
	})

	start := time.Now()
	result, err := e.GetOrderbook(t.Context(), spotTradablePair, 10)
	require.NoError(t, err, "GetOrderbook must not error")
	if !mockTests {
		require.NotNil(t, result, "GetOrderbook must return the book")
		assert.Positive(t, result.LastUpdateID, "the book should carry its update ID")
		assert.WithinRange(t, result.Timestamp.Time(), start.Add(-10*time.Second), time.Now().Add(10*time.Second), "the book should be stamped at the time of the call")
		for name, side := range map[string]orderbook.LevelsArrayPriceAmount{"bids": result.Bids, "asks": result.Asks} {
			require.NotEmptyf(t, side, "BTCUSDT's book must hold %s", name)
			assert.LessOrEqualf(t, len(side), 10, "the book should hold at most the 10 %s asked for", name)
			for i, level := range side {
				assert.Positivef(t, level.Price, "every level of the %s should carry a positive price", name)
				assert.Positivef(t, level.Amount, "every level of the %s should carry a positive amount", name)
				if i > 0 && name == "bids" {
					assert.Less(t, level.Price, side[i-1].Price, "the bids should be listed best first")
				}
				if i > 0 && name == "asks" {
					assert.Greater(t, level.Price, side[i-1].Price, "the asks should be listed best first")
				}
			}
		}
		assert.LessOrEqual(t, result.Bids[0].Price, result.Asks[0].Price, "the best bid should not exceed the best ask")
		return
	}
	exp := &Orderbook{
		LastUpdateID: 56217769552,
		Bids: orderbook.LevelsArrayPriceAmount{
			{Price: 87900, Amount: 0.05661525},
			{Price: 87899.76, Amount: 2.480768},
			{Price: 87899.75, Amount: 0.0047469},
			{Price: 87899.74, Amount: 0.01524338},
			{Price: 87899.71, Amount: 0.00242383},
		},
		Asks: orderbook.LevelsArrayPriceAmount{
			{Price: 87903.98, Amount: 5.121816},
			{Price: 87904.48, Amount: 0.00235992},
			{Price: 87905.8, Amount: 0.00237122},
			{Price: 87907.94, Amount: 1.1889723},
			{Price: 87908.29, Amount: 0.056264},
		},
		Timestamp: types.Time(time.UnixMilli(1767205854814)),
	}
	assert.Equal(t, exp, result, "GetOrderbook should decode the recorded book")
}

func TestGetRecentTradesList(t *testing.T) {
	t.Parallel()
	t.Run("empty pair is refused", func(t *testing.T) {
		t.Parallel()
		_, err := newUnsentTestExchange(t).GetRecentTradesList(t.Context(), currency.EMPTYPAIR, 10)
		assert.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "GetRecentTradesList should refuse an empty pair")
	})
	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range marketDataLimitRequestCases {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				marketDataTestSentRequest(t, `[]`, func(ex *Exchange) error {
					_, err := ex.GetRecentTradesList(t.Context(), currency.NewBTCUSDT(), tc.limit)
					return err
				}, "/api/v3/trades", tc.want)
			})
		}
	})

	start := time.Now()
	result, err := e.GetRecentTradesList(t.Context(), spotTradablePair, 10)
	require.NoError(t, err, "GetRecentTradesList must not error")
	if !mockTests {
		require.NotEmpty(t, result, "the venue must return BTCUSDT's recent trades")
		assert.LessOrEqual(t, len(result), 10, "GetRecentTradesList should return at most the 10 trades asked for")
		end := time.Now()
		for i := range result {
			trade := &result[i]
			assert.Positive(t, trade.Price.Float64(), "every trade should carry a positive price")
			assert.Positive(t, trade.Quantity.Float64(), "every trade should carry a positive quantity")
			assert.InEpsilon(t, trade.Price.Float64()*trade.Quantity.Float64(), trade.QuoteQuantity.Float64(), 1e-6, "a trade's quote quantity should be its price times its quantity")
			assert.WithinRange(t, trade.Time.Time(), start.Add(-24*time.Hour), end.Add(10*time.Second), "a recent trade should be from the last day")
			assert.Contains(t, []string{"BID", "ASK"}, trade.TradeType, "every trade should be a bid or an ask")
			if i > 0 {
				assert.False(t, trade.Time.Time().After(result[i-1].Time.Time()), "the trades should be listed newest first")
			}
		}
		return
	}
	exp := []TradeDetail{
		{Price: 87924.49, Quantity: 0.00722558, QuoteQuantity: 635.3054364542, Time: types.Time(time.UnixMilli(1767205820300)), IsBestMatch: true, TradeType: "BID"},
		{Price: 87924.48, Quantity: 0.00273119, QuoteQuantity: 240.1384605312, Time: types.Time(time.UnixMilli(1767205820299)), IsBuyerMaker: true, IsBestMatch: true, TradeType: "ASK"},
		{Price: 87924.49, Quantity: 0.00356736, QuoteQuantity: 313.6583086464, Time: types.Time(time.UnixMilli(1767205820298)), IsBuyerMaker: true, IsBestMatch: true, TradeType: "ASK"},
		{Price: 87924.48, Quantity: 0.00607586, QuoteQuantity: 534.2168310528, Time: types.Time(time.UnixMilli(1767205820298)), IsBuyerMaker: true, IsBestMatch: true, TradeType: "ASK"},
		{Price: 87924.49, Quantity: 0.00576229, QuoteQuantity: 506.6464094821, Time: types.Time(time.UnixMilli(1767205820298)), IsBuyerMaker: true, IsBestMatch: true, TradeType: "ASK"},
	}
	assert.Equal(t, exp, result, "GetRecentTradesList should decode the recorded trades")
}

func TestGetAggregatedTrades(t *testing.T) {
	t.Parallel()
	startTime, endTime := recentWindow()
	for _, tc := range []struct {
		name       string
		pair       currency.Pair
		start, end time.Time
		limit      uint64
		err        error
	}{
		{name: "empty pair", start: startTime, end: endTime, err: currency.ErrSymbolStringEmpty},
		{name: "start after end", pair: spotTradablePair, start: endTime, end: startTime, err: common.ErrStartAfterEnd},
		{name: "start without an end", pair: spotTradablePair, start: startTime, err: common.ErrDateUnset},
		{name: "end without a start", pair: spotTradablePair, end: endTime, err: common.ErrDateUnset},
		{name: "start before 1970", pair: spotTradablePair, start: time.UnixMilli(-1), end: endTime, err: common.ErrTimeBeforeUnixEpoch},
		{name: "start before 1970 with a limit", pair: spotTradablePair, start: time.UnixMilli(-1), end: endTime, limit: 50, err: common.ErrTimeBeforeUnixEpoch},
		{name: "end too late", pair: spotTradablePair, start: startTime, end: lateTime, err: common.ErrTimeTooLate},
		{name: "start ahead of now", pair: spotTradablePair, start: time.Now().Add(time.Hour), end: time.Now().Add(2 * time.Hour), err: common.ErrStartAfterTimeNow},
	} {
		t.Run(tc.name+" is refused", func(t *testing.T) {
			t.Parallel()
			_, err := newUnsentTestExchange(t).GetAggregatedTrades(t.Context(), tc.pair, tc.start, tc.end, tc.limit)
			assert.ErrorIs(t, err, tc.err, "GetAggregatedTrades should refuse the request before sending it")
		})
	}
	t.Run("request fields", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name       string
			start, end time.Time
			limit      uint64
			want       url.Values
		}{
			{
				name:  "every field",
				start: requestFieldsStart, end: requestFieldsEnd, limit: 1000,
				want: url.Values{"symbol": {"BTCUSDT"}, "startTime": {"1793491200123"}, "endTime": {"1793577600456"}, "limit": {"1000"}},
			},
			{name: "the symbol alone", want: url.Values{"symbol": {"BTCUSDT"}}},
			{name: "a limit of 1", limit: 1, want: url.Values{"symbol": {"BTCUSDT"}, "limit": {"1"}}},
			{name: "a limit at or above 2^63", limit: math.MaxUint64, want: url.Values{"symbol": {"BTCUSDT"}, "limit": {"18446744073709551615"}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				marketDataTestSentRequest(t, `[]`, func(ex *Exchange) error {
					_, err := ex.GetAggregatedTrades(t.Context(), currency.NewBTCUSDT(), tc.start, tc.end, tc.limit)
					return err
				}, "/api/v3/aggTrades", tc.want)
			})
		}
	})

	result, err := e.GetAggregatedTrades(t.Context(), spotTradablePair, startTime, endTime, 0)
	require.NoError(t, err, "GetAggregatedTrades must not error")
	if !mockTests {
		require.NotEmpty(t, result, "BTCUSDT must have traded in the window")
		for i, trade := range result {
			require.NotNil(t, trade, "every aggregated trade must be decoded")
			assert.Positive(t, trade.Price.Float64(), "every aggregated trade should carry a positive price")
			assert.Positive(t, trade.Quantity.Float64(), "every aggregated trade should carry a positive quantity")
			// The venue stamps aggregated trades to the whole second, so one in the start's second is stamped before it
			assert.WithinRange(t, trade.Timestamp.Time(), startTime.Truncate(time.Second), endTime, "every aggregated trade should lie in the window asked for")
			if i > 0 {
				assert.False(t, trade.Timestamp.Time().After(result[i-1].Timestamp.Time()), "the aggregated trades should be listed newest first")
			}
		}
		return
	}
	exp := []*AggregatedTradeDetail{
		{Price: 87644.58, Quantity: 0.61162371, Timestamp: types.Time(time.UnixMilli(1767204403000)), MathBestPrice: true},
		{Price: 87644.57, Quantity: 0.01, Timestamp: types.Time(time.UnixMilli(1767204403000)), MakerBuyer: true, MathBestPrice: true},
		{Price: 87644.58, Quantity: 0.65109611, Timestamp: types.Time(time.UnixMilli(1767204403000)), MakerBuyer: true, MathBestPrice: true},
		{Price: 87644.57, Quantity: 0.00029805, Timestamp: types.Time(time.UnixMilli(1767204402000)), MathBestPrice: true},
		{Price: 87644.57, Quantity: 0.00054193, Timestamp: types.Time(time.UnixMilli(1767204402000)), MakerBuyer: true, MathBestPrice: true},
	}
	assert.Equal(t, exp, result, "GetAggregatedTrades should decode the recorded trades")
}

func TestIntervalToString(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		interval  kline.Interval
		websocket bool
		exp       string
		err       error
	}{
		{interval: kline.HundredMilliseconds, err: kline.ErrUnsupportedInterval},
		{interval: kline.FiftyMilliseconds, err: kline.ErrUnsupportedInterval},
		{interval: kline.TenMilliseconds, err: kline.ErrUnsupportedInterval},
		{interval: kline.OneMin, exp: "1m"},
		{interval: kline.FiveMin, exp: "5m"},
		{interval: kline.FifteenMin, exp: "15m"},
		{interval: kline.ThirtyMin, exp: "30m"},
		{interval: kline.OneHour, exp: "60m"},
		{interval: kline.FourHour, exp: "4h"},
		{interval: kline.EightHour, err: kline.ErrUnsupportedInterval},
		{interval: kline.OneDay, exp: "1d"},
		{interval: kline.OneWeek, exp: "1W"},
		{interval: kline.OneMonth, exp: "1M"},
		{interval: kline.TenMin, err: kline.ErrUnsupportedInterval},
		{interval: kline.HundredMilliseconds, websocket: true, exp: "100ms"},
		{interval: kline.FiftyMilliseconds, websocket: true, exp: "50ms"},
		{interval: kline.TenMilliseconds, websocket: true, exp: "10ms"},
		{interval: kline.OneMin, websocket: true, exp: "Min1"},
		{interval: kline.FiveMin, websocket: true, exp: "Min5"},
		{interval: kline.FifteenMin, websocket: true, exp: "Min15"},
		{interval: kline.ThirtyMin, websocket: true, exp: "Min30"},
		{interval: kline.OneHour, websocket: true, exp: "Min60"},
		{interval: kline.FourHour, websocket: true, exp: "Hour4"},
		{interval: kline.EightHour, websocket: true, exp: "Hour8"},
		{interval: kline.OneDay, websocket: true, exp: "Day1"},
		{interval: kline.OneWeek, websocket: true, exp: "Week1"},
		{interval: kline.OneMonth, websocket: true, exp: "Month1"},
		{interval: kline.TenMin, websocket: true, err: kline.ErrUnsupportedInterval},
	} {
		name := tc.interval.Short() + " REST"
		if tc.websocket {
			name = tc.interval.Short() + " websocket"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			result, err := intervalToString(tc.interval, tc.websocket)
			require.ErrorIs(t, err, tc.err, "intervalToString must return the expected error")
			if tc.err != nil {
				assert.ErrorContains(t, err, tc.interval.String(), "intervalToString should name the interval it refuses")
			}
			assert.Equal(t, tc.exp, result, "intervalToString should return the venue's name for the interval")
		})
	}
	t.Run("REST by default", func(t *testing.T) {
		t.Parallel()
		result, err := intervalToString(kline.OneHour)
		require.NoError(t, err, "intervalToString must not error")
		assert.Equal(t, "60m", result, "intervalToString should return the REST name without a websocket flag")
	})
}

func TestIntervalFromString(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		input string
		exp   kline.Interval
		err   error
	}{
		{input: "100ms", exp: kline.HundredMilliseconds},
		{input: "50ms", exp: kline.FiftyMilliseconds},
		{input: "10ms", exp: kline.TenMilliseconds},
		{input: "Min1", exp: kline.OneMin},
		{input: "Min5", exp: kline.FiveMin},
		{input: "Min15", exp: kline.FifteenMin},
		{input: "Min30", exp: kline.ThirtyMin},
		{input: "Min60", exp: kline.OneHour},
		{input: "Hour4", exp: kline.FourHour},
		{input: "Hour8", exp: kline.EightHour},
		{input: "Day1", exp: kline.OneDay},
		{input: "Week1", exp: kline.OneWeek},
		{input: "Month1", exp: kline.OneMonth},
		{input: "1m", exp: kline.OneMin},
		{input: "5m", exp: kline.FiveMin},
		{input: "15m", exp: kline.FifteenMin},
		{input: "30m", exp: kline.ThirtyMin},
		{input: "60m", exp: kline.OneHour},
		{input: "4h", exp: kline.FourHour},
		{input: "1d", exp: kline.OneDay},
		{input: "1W", exp: kline.OneWeek},
		{input: "1M", exp: kline.OneMonth},
		{input: "1w", err: kline.ErrInvalidInterval},
		{input: "8h", err: kline.ErrInvalidInterval},
		{input: "invalid", err: kline.ErrInvalidInterval},
		{input: "", err: kline.ErrInvalidInterval},
	} {
		t.Run(strconv.Quote(tc.input), func(t *testing.T) {
			t.Parallel()
			result, err := IntervalFromString(tc.input)
			require.ErrorIs(t, err, tc.err, "IntervalFromString must return the expected error")
			assert.Equal(t, tc.exp, result, "IntervalFromString should return the interval the venue's name stands for")
		})
	}
}

func TestGetCandlestick(t *testing.T) {
	t.Parallel()
	startTime, endTime := recentWindow()
	t.Run("nil request is refused", func(t *testing.T) {
		t.Parallel()
		_, err := newUnsentTestExchange(t).GetCandlestick(t.Context(), nil)
		assert.ErrorIs(t, err, common.ErrNilPointer, "GetCandlestick should refuse a nil request")
	})
	t.Run("empty symbol is refused", func(t *testing.T) {
		t.Parallel()
		_, err := newUnsentTestExchange(t).GetCandlestick(t.Context(), &CandlestickRequest{Interval: "5m", StartTime: startTime, EndTime: endTime})
		assert.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "GetCandlestick should refuse an empty symbol")
	})
	t.Run("empty interval is refused", func(t *testing.T) {
		t.Parallel()
		_, err := newUnsentTestExchange(t).GetCandlestick(t.Context(), &CandlestickRequest{Symbol: spotTradablePair, StartTime: startTime, EndTime: endTime})
		assert.ErrorIs(t, err, kline.ErrUnsupportedInterval, "GetCandlestick should refuse an empty interval")
	})
	t.Run("start after end is refused", func(t *testing.T) {
		t.Parallel()
		_, err := newUnsentTestExchange(t).GetCandlestick(t.Context(), &CandlestickRequest{Symbol: spotTradablePair, Interval: "5m", StartTime: endTime, EndTime: startTime})
		assert.ErrorIs(t, err, common.ErrStartAfterEnd, "GetCandlestick should refuse a start after the end")
	})
	testTimeOutOfRangeRefused(t, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetCandlestick(ctx, &CandlestickRequest{Symbol: spotTradablePair, Interval: "5m", StartTime: start, EndTime: end})
		return err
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
			{
				name: "a limit of 1",
				req:  &CandlestickRequest{Symbol: currency.NewBTCUSDT(), Interval: "5m", Limit: 1},
				want: url.Values{"symbol": {"BTCUSDT"}, "interval": {"5m"}, "limit": {"1"}},
			},
			{
				name: "a limit at or above 2^63",
				req:  &CandlestickRequest{Symbol: currency.NewBTCUSDT(), Interval: "5m", Limit: math.MaxUint64},
				want: url.Values{"symbol": {"BTCUSDT"}, "interval": {"5m"}, "limit": {"18446744073709551615"}},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				marketDataTestSentRequest(t, `[]`, func(ex *Exchange) error {
					_, err := ex.GetCandlestick(t.Context(), tc.req)
					return err
				}, "/api/v3/klines", tc.want)
			})
		}
	})

	result, err := e.GetCandlestick(t.Context(), &CandlestickRequest{Symbol: spotTradablePair, Interval: "5m", StartTime: startTime, EndTime: endTime, Limit: 100})
	require.NoError(t, err, "GetCandlestick must not error")
	if !mockTests {
		require.NotEmpty(t, result, "the window must hold BTCUSDT candles")
		assert.LessOrEqual(t, len(result), 100, "GetCandlestick should return at most the 100 candles asked for")
		for i, candle := range result {
			require.NotNil(t, candle, "every candle must be decoded")
			assert.WithinRange(t, candle.OpenTime.Time(), startTime, endTime, "every candle should open in the window asked for")
			assert.Equal(t, candle.OpenTime.Time().Add(5*time.Minute), candle.CloseTime.Time(), "every candle should close five minutes after it opens")
			assert.Positive(t, candle.LowPrice.Float64(), "every candle should carry a positive low")
			for _, price := range []types.Number{candle.OpenPrice, candle.ClosePrice} {
				assert.GreaterOrEqual(t, price.Float64(), candle.LowPrice.Float64(), "a candle's open and close should be at least its low")
				assert.LessOrEqual(t, price.Float64(), candle.HighPrice.Float64(), "a candle's open and close should be at most its high")
			}
			assert.GreaterOrEqual(t, candle.Volume.Float64(), 0.0, "every candle's volume should not be negative")
			assert.GreaterOrEqual(t, candle.QuoteAssetVolume.Float64(), 0.0, "every candle's quote volume should not be negative")
			if i > 0 {
				assert.True(t, candle.OpenTime.Time().After(result[i-1].OpenTime.Time()), "the candles should be listed oldest first")
			}
		}
		return
	}
	candle := func(openTime int64, openPrice, highPrice, lowPrice, closePrice, volume, quoteAssetVolume types.Number) *CandlestickData {
		return &CandlestickData{
			OpenTime:         types.Time(time.UnixMilli(openTime)),
			OpenPrice:        openPrice,
			HighPrice:        highPrice,
			LowPrice:         lowPrice,
			ClosePrice:       closePrice,
			Volume:           volume,
			CloseTime:        types.Time(time.UnixMilli(openTime + 300000)),
			QuoteAssetVolume: quoteAssetVolume,
		}
	}
	exp := []*CandlestickData{
		candle(1767056100000, 87231.15, 87269.54, 87231.12, 87250.54, 17.48934453, 1525897.53),
		candle(1767056400000, 87250.54, 87250.67, 87152.32, 87167.48, 22.00108597, 1918550.31),
		candle(1767056700000, 87167.48, 87198.51, 87166.49, 87191.25, 13.39753125, 1168042.41),
		candle(1767057000000, 87191.25, 87286.44, 87188.02, 87222.86, 14.33095561, 1250194.25),
		candle(1767057300000, 87222.86, 87293.31, 87185.31, 87292.2, 8.1644158, 712261.33),
	}
	assert.Equal(t, exp, result, "GetCandlestick should decode the recorded candles")
}

func TestGetCurrentAveragePrice(t *testing.T) {
	t.Parallel()
	t.Run("empty pair is refused", func(t *testing.T) {
		t.Parallel()
		_, err := newUnsentTestExchange(t).GetCurrentAveragePrice(t.Context(), currency.EMPTYPAIR)
		assert.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "GetCurrentAveragePrice should refuse an empty pair")
	})

	result, err := e.GetCurrentAveragePrice(t.Context(), spotTradablePair)
	require.NoError(t, err, "GetCurrentAveragePrice must not error")
	if !mockTests {
		require.NotNil(t, result, "GetCurrentAveragePrice must return the average price")
		assert.Equal(t, 5*time.Minute, result.TimeFrame.Duration(), "the average should cover the venue's five minutes")
		assert.Positive(t, result.Price.Float64(), "the average price should be positive")
		return
	}
	assert.Equal(t, &SymbolAveragePrice{TimeFrame: types.DurationMinutes(5 * time.Minute), Price: 87920.64}, result, "GetCurrentAveragePrice should decode the recorded average price")
}

func TestGet24HourTickerPriceChangeStatistics(t *testing.T) {
	t.Parallel()
	at := func(ms int64) types.Time { return types.Time(time.UnixMilli(ms)) }
	null := json.RawMessage(`null`)
	for _, tc := range []struct {
		name    string
		symbols []string
		exp     TickerList
	}{
		{
			name:    "every symbol",
			symbols: []string{},
			exp: TickerList{
				{
					Symbol: "METALUSDT", PriceChange: -0.00263, PriceChangePercent: -0.0159, PreviousClosePrice: 0.16517,
					LastPrice: 0.16254, BidPrice: 0.16183, BidQuantity: 8.97, AskPrice: 0.16254, AskQuantity: 1570.54,
					OpenPrice: 0.16517, HighPrice: 0.16807, LowPrice: 0.16, Volume: 54907.58, QuoteVolume: 8996.36581,
					OpenTime: at(1767205983150), CloseTime: at(1767206027170), Count: null,
				},
				{
					Symbol: "RARIUSDT", PriceChange: -0.0478, PriceChangePercent: -0.1667, PreviousClosePrice: 0.2866,
					LastPrice: 0.2388, BidPrice: 0.2388, BidQuantity: 58.11, AskPrice: 0.2389, AskQuantity: 8.3,
					OpenPrice: 0.2866, HighPrice: 0.2983, LowPrice: 0.2343, Volume: 359690.8, QuoteVolume: 93433.7427,
					OpenTime: at(1767205998003), CloseTime: at(1767206027170), Count: null,
				},
				{
					Symbol: "PYTHUSDT", PriceChange: -0.00335, PriceChangePercent: -0.0575, PreviousClosePrice: 0.05818,
					LastPrice: 0.05483, BidPrice: 0.05478, BidQuantity: 177.1, AskPrice: 0.05486, AskQuantity: 82.44,
					OpenPrice: 0.05818, HighPrice: 0.05919, LowPrice: 0.0545, Volume: 4048827.77, QuoteVolume: 232354.62007,
					OpenTime: at(1767206010069), CloseTime: at(1767206027170), Count: null,
				},
				{
					Symbol: "AOUSDT", PriceChange: 0.012, PriceChangePercent: 0.0022, PreviousClosePrice: 5.342,
					LastPrice: 5.354, BidPrice: 5.336, BidQuantity: 1.77, AskPrice: 5.372, AskQuantity: 17.82,
					OpenPrice: 5.342, HighPrice: 5.476, LowPrice: 5.25, Volume: 11359.58, QuoteVolume: 60678.418,
					OpenTime: at(1767206010045), CloseTime: at(1767206027170), Count: null,
				},
				{
					Symbol: "AMPEDUSDT", PriceChange: -0.00016, PriceChangePercent: -0.0538, PreviousClosePrice: 0.00297,
					LastPrice: 0.00281, BidPrice: 0.00281, BidQuantity: 61099.3, AskPrice: 0.00282, AskQuantity: 3900.7,
					OpenPrice: 0.00297, HighPrice: 0.00299, LowPrice: 0.00278, Volume: 3692042.99, QuoteVolume: 10770.85564,
					OpenTime: at(1767205983109), CloseTime: at(1767206027170), Count: null,
				},
			},
		},
		{
			name:    "a symbol",
			symbols: []string{spotTradablePair.String()},
			exp: TickerList{
				{
					Symbol: "BTCUSDT", PriceChange: -491.05, PriceChangePercent: -0.0055, PreviousClosePrice: 88395.05,
					LastPrice: 87904, BidPrice: 87903.99, BidQuantity: 0.00011535, AskPrice: 87904.5, AskQuantity: 0.00639626,
					OpenPrice: 88395.05, HighPrice: 89190.19, LowPrice: 87405.97, Volume: 7670.80936815, QuoteVolume: 677764373.43,
					OpenTime: at(1767206022041), CloseTime: at(1767206031677), Count: null,
				},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			start := time.Now()
			result, err := e.Get24HourTickerPriceChangeStatistics(t.Context(), tc.symbols)
			require.NoError(t, err, "Get24HourTickerPriceChangeStatistics must not error")
			if !mockTests {
				require.NotEmpty(t, result, "the venue must return tickers")
				end := time.Now()
				symbols := make([]string, 0, len(result))
				for i := range result {
					ticker := &result[i]
					symbols = append(symbols, ticker.Symbol)
					assert.LessOrEqualf(t, ticker.LowPrice.Float64(), ticker.HighPrice.Float64(), "%s's low should not exceed its high", ticker.Symbol)
					assert.GreaterOrEqualf(t, ticker.Volume.Float64(), 0.0, "%s's volume should not be negative", ticker.Symbol)
					assert.GreaterOrEqualf(t, ticker.QuoteVolume.Float64(), 0.0, "%s's quote volume should not be negative", ticker.Symbol)
					assert.Falsef(t, ticker.OpenTime.Time().After(ticker.CloseTime.Time()), "%s's open time should not follow its close time", ticker.Symbol)
				}
				marketDataAssertSymbolNames(t, symbols)
				assert.Contains(t, symbols, spotTradablePair.String(), "the tickers should include the test pair's")
				if len(tc.symbols) == 1 {
					require.Len(t, result, 1, "a symbol's ticker must be returned alone")
					ticker := &result[0]
					// The venue caches tickers for a while, so the close time trails the call
					assert.WithinRange(t, ticker.CloseTime.Time(), start.Add(-time.Hour), end.Add(10*time.Second), "the ticker should be recent")
					assert.LessOrEqual(t, ticker.BidPrice.Float64(), ticker.AskPrice.Float64(), "the best bid should not exceed the best ask")
					for _, price := range []types.Number{ticker.OpenPrice, ticker.LastPrice} {
						assert.GreaterOrEqual(t, price.Float64(), ticker.LowPrice.Float64(), "the open and last prices should be at least the low")
						assert.LessOrEqual(t, price.Float64(), ticker.HighPrice.Float64(), "the open and last prices should be at most the high")
					}
					assert.Positive(t, ticker.LowPrice.Float64(), "the low should be positive")
					assert.Positive(t, ticker.Volume.Float64(), "BTCUSDT should have traded in the last day")
					assert.InDelta(t, ticker.LastPrice.Float64()-ticker.OpenPrice.Float64(), ticker.PriceChange.Float64(), 1e-6, "the price change should be the last price less the open")
					assert.InDelta(t, ticker.PriceChange.Float64()/ticker.OpenPrice.Float64(), ticker.PriceChangePercent.Float64(), 1e-4, "the price change ratio should be the change over the open, to four places")
				}
				return
			}
			assert.Equal(t, tc.exp, result, "Get24HourTickerPriceChangeStatistics should decode the recorded tickers")
		})
	}
}

func TestGetSymbolPriceTicker(t *testing.T) {
	t.Parallel()
	t.Run("empty pair is refused", func(t *testing.T) {
		t.Parallel()
		_, err := newUnsentTestExchange(t).GetSymbolPriceTicker(t.Context(), currency.EMPTYPAIR)
		assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetSymbolPriceTicker should refuse an empty pair")
	})

	result, err := e.GetSymbolPriceTicker(t.Context(), spotTradablePair)
	require.NoError(t, err, "GetSymbolPriceTicker must not error")
	if !mockTests {
		require.NotNil(t, result, "GetSymbolPriceTicker must return the ticker")
		assert.Equal(t, spotTradablePair.String(), result.Symbol, "the ticker should be the symbol asked for")
		assert.Positive(t, result.Price.Float64(), "the price should be positive")
		return
	}
	assert.Equal(t, &SymbolPriceTicker{Symbol: "BTCUSDT", Price: 87878.42}, result, "GetSymbolPriceTicker should decode the recorded ticker")
}

func TestGetSymbolsPriceTicker(t *testing.T) {
	t.Parallel()
	// The venue ignores the symbols filter, so both requests were answered with the whole list
	exp := []*SymbolPriceTicker{
		{Symbol: "METALUSDT", Price: 0.16254},
		{Symbol: "RARIUSDT", Price: 0.2397},
		{Symbol: "PYTHUSDT", Price: 0.05483},
		{Symbol: "AOUSDT", Price: 5.35},
		{Symbol: "AMPEDUSDT", Price: 0.00281},
	}
	for _, tc := range []struct {
		name    string
		symbols []string
	}{
		{name: "every symbol", symbols: []string{}},
		{name: "a symbol", symbols: []string{spotTradablePair.String()}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, err := e.GetSymbolsPriceTicker(t.Context(), tc.symbols)
			require.NoError(t, err, "GetSymbolsPriceTicker must not error")
			if !mockTests {
				require.NotEmpty(t, result, "the venue must return tickers")
				symbols := make([]string, 0, len(result))
				for _, ticker := range result {
					require.NotNil(t, ticker, "every ticker must be decoded")
					symbols = append(symbols, ticker.Symbol)
					assert.GreaterOrEqualf(t, ticker.Price.Float64(), 0.0, "%s's price should not be negative", ticker.Symbol)
					if ticker.Symbol == spotTradablePair.String() {
						assert.Positive(t, ticker.Price.Float64(), "the test pair's price should be positive")
					}
				}
				marketDataAssertSymbolNames(t, symbols)
				assert.Contains(t, symbols, spotTradablePair.String(), "the tickers should include the test pair's")
				return
			}
			assert.Equal(t, exp, result, "GetSymbolsPriceTicker should decode the recorded tickers")
		})
	}
	// The recorded replies are the same with and without the filter, so only the request shows that it is sent
	t.Run("a symbol is sent", func(t *testing.T) {
		t.Parallel()
		marketDataTestSentRequest(t, `[]`, func(ex *Exchange) error {
			_, err := ex.GetSymbolsPriceTicker(t.Context(), []string{"BTCUSDT"})
			return err
		}, "/api/v3/ticker/price", url.Values{"symbols": {"BTCUSDT"}})
	})
}

func TestGetSymbolOrderbookTicker(t *testing.T) {
	t.Parallel()
	t.Run("empty pair is refused", func(t *testing.T) {
		t.Parallel()
		_, err := newUnsentTestExchange(t).GetSymbolOrderbookTicker(t.Context(), currency.EMPTYPAIR)
		assert.ErrorIs(t, err, currency.ErrSymbolStringEmpty, "GetSymbolOrderbookTicker should refuse an empty pair")
	})

	result, err := e.GetSymbolOrderbookTicker(t.Context(), spotTradablePair)
	require.NoError(t, err, "GetSymbolOrderbookTicker must not error")
	if !mockTests {
		require.NotNil(t, result, "GetSymbolOrderbookTicker must return the ticker")
		assert.Equal(t, spotTradablePair.String(), result.Symbol, "the ticker should be the symbol asked for")
		assert.Positive(t, result.BidPrice.Float64(), "the best bid should be positive")
		assert.LessOrEqual(t, result.BidPrice.Float64(), result.AskPrice.Float64(), "the best bid should not exceed the best ask")
		assert.Positive(t, result.BidQuantity.Float64(), "the best bid's quantity should be positive")
		assert.Positive(t, result.AskQuantity.Float64(), "the best ask's quantity should be positive")
		return
	}
	exp := &SymbolOrderbookTicker{Symbol: "BTCUSDT", BidPrice: 87893.56, BidQuantity: 3.141912, AskPrice: 87894.45, AskQuantity: 1.783024}
	assert.Equal(t, exp, result, "GetSymbolOrderbookTicker should decode the recorded ticker")
}

func TestGetOrderbookTickers(t *testing.T) {
	t.Parallel()
	result, err := e.GetOrderbookTickers(t.Context())
	require.NoError(t, err, "GetOrderbookTickers must not error")
	if !mockTests {
		require.NotEmpty(t, result, "the venue must return tickers")
		symbols := make([]string, 0, len(result))
		for _, ticker := range result {
			require.NotNil(t, ticker, "every ticker must be decoded")
			symbols = append(symbols, ticker.Symbol)
			for _, value := range []types.Number{ticker.BidPrice, ticker.BidQuantity, ticker.AskPrice, ticker.AskQuantity} {
				assert.GreaterOrEqualf(t, value.Float64(), 0.0, "%s's prices and quantities should not be negative", ticker.Symbol)
			}
			if ticker.Symbol == spotTradablePair.String() {
				assert.Positive(t, ticker.BidPrice.Float64(), "the test pair's best bid should be positive")
				assert.LessOrEqual(t, ticker.BidPrice.Float64(), ticker.AskPrice.Float64(), "the test pair's best bid should not exceed its best ask")
			}
		}
		marketDataAssertSymbolNames(t, symbols)
		assert.Contains(t, symbols, spotTradablePair.String(), "the tickers should include the test pair's")
		return
	}
	exp := []*SymbolOrderbookTicker{
		{Symbol: "METALUSDT", BidPrice: 0.16183, BidQuantity: 8.97, AskPrice: 0.16254, AskQuantity: 1570.54},
		{Symbol: "RARIUSDT", BidPrice: 0.2396, BidQuantity: 58.3, AskPrice: 0.2397, AskQuantity: 14.72},
		{Symbol: "PYTHUSDT", BidPrice: 0.05481, BidQuantity: 94.03, AskPrice: 0.0549, AskQuantity: 176.72},
		{Symbol: "AOUSDT", BidPrice: 5.336, BidQuantity: 1.77, AskPrice: 5.373, AskQuantity: 17.82},
		{Symbol: "AMPEDUSDT", BidPrice: 0.00281, BidQuantity: 71306.33, AskPrice: 0.00283, AskQuantity: 83667.29},
	}
	assert.Equal(t, exp, result, "GetOrderbookTickers should decode the recorded tickers")
}
