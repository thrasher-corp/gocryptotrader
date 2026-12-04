package mexc

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// GetSystemTime check server time
func (e *Exchange) GetSystemTime(ctx context.Context) (types.Time, error) {
	var resp struct {
		ServerTime types.Time `json:"serverTime"`
	}
	return resp.ServerTime, e.SendHTTPRequest(ctx, exchange.RestSpot, systemTimeEPL, http.MethodGet, "time", nil, nil, &resp)
}

// GetDefaultSymbols retrieves all default symbols
func (e *Exchange) GetDefaultSymbols(ctx context.Context) ([]string, error) {
	var resp struct {
		Symbols []string `json:"data"`
	}
	return resp.Symbols, e.SendHTTPRequest(ctx, exchange.RestSpot, defaultSymbolsEPL, http.MethodGet, "defaultSymbols", nil, nil, &resp)
}

// GetOfflineSymbols retrieves the symbols taken off the market. State is 2 for suspended and 3 for
// delisted; OfflineTime is absent on some entries.
func (e *Exchange) GetOfflineSymbols(ctx context.Context) ([]*OfflineSymbol, error) {
	var resp struct {
		Data []*OfflineSymbol `json:"data"`
	}
	return resp.Data, e.SendHTTPRequest(ctx, exchange.RestSpot, offlineSymbolsEPL, http.MethodGet, "symbol/offline", nil, nil, &resp)
}

// GetSymbols retrieves current exchange trading rules and symbol information
func (e *Exchange) GetSymbols(ctx context.Context, symbols []string) (*ExchangeConfig, error) {
	params := url.Values{}
	if len(symbols) > 1 {
		params.Set("symbols", strings.Join(symbols, ","))
	} else if len(symbols) == 1 {
		params.Set("symbol", symbols[0])
	}
	var resp *ExchangeConfig
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, getSymbolsEPL, http.MethodGet, "exchangeInfo", params, nil, &resp)
}

// GetOrderbook retrieves orderbook data of a symbol
func (e *Exchange) GetOrderbook(ctx context.Context, symbol currency.Pair, limit uint64) (*Orderbook, error) {
	if symbol.IsEmpty() {
		return nil, currency.ErrSymbolStringEmpty
	}
	params := url.Values{}
	params.Set("symbol", symbol.String())
	if limit > 0 {
		params.Set("limit", strconv.FormatUint(limit, 10))
	}
	var resp *Orderbook
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, orderbooksEPL, http.MethodGet, "depth", params, nil, &resp)
}

// GetRecentTradesList retrieves recent trades list
func (e *Exchange) GetRecentTradesList(ctx context.Context, symbol currency.Pair, limit uint64) ([]TradeDetail, error) {
	if symbol.IsEmpty() {
		return nil, currency.ErrSymbolStringEmpty
	}
	params := url.Values{}
	params.Set("symbol", symbol.String())
	if limit > 0 {
		params.Set("limit", strconv.FormatUint(limit, 10))
	}
	var resp []TradeDetail
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, recentTradesListEPL, http.MethodGet, "trades", params, nil, &resp)
}

// GetAggregatedTrades get compressed, aggregate trades. Trades that fill at the time, from the same order, with the same price will have the quantity aggregated.
func (e *Exchange) GetAggregatedTrades(ctx context.Context, symbol currency.Pair, startTime, endTime time.Time, limit uint64) ([]*AggregatedTradeDetail, error) {
	if symbol.IsEmpty() {
		return nil, currency.ErrSymbolStringEmpty
	}
	// The venue takes startTime and endTime together or not at all.
	if !startTime.IsZero() || !endTime.IsZero() {
		if err := common.StartEndTimeCheck(startTime, endTime); err != nil {
			return nil, err
		}
	}
	params := url.Values{}
	params.Set("symbol", symbol.String())
	if !startTime.IsZero() {
		params.Set("startTime", strconv.FormatInt(startTime.UnixMilli(), 10))
	}
	if !endTime.IsZero() {
		params.Set("endTime", strconv.FormatInt(endTime.UnixMilli(), 10))
	}
	if limit > 0 {
		params.Set("limit", strconv.FormatUint(limit, 10))
	}
	var resp []*AggregatedTradeDetail
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, aggregatedTradesEPL, http.MethodGet, "aggTrades", params, nil, &resp)
}

var intervalsList = []*struct {
	i           kline.Interval
	str         string
	isWebsocket bool
}{
	{i: kline.HundredMilliseconds, str: "100ms", isWebsocket: true},
	{i: kline.FiftyMilliseconds, str: "50ms", isWebsocket: true},
	{i: kline.TenMilliseconds, str: "10ms", isWebsocket: true},
	{i: kline.OneMin, str: "Min1", isWebsocket: true},
	{i: kline.FiveMin, str: "Min5", isWebsocket: true},
	{i: kline.FifteenMin, str: "Min15", isWebsocket: true},
	{i: kline.ThirtyMin, str: "Min30", isWebsocket: true},
	{i: kline.OneHour, str: "Min60", isWebsocket: true},
	{i: kline.FourHour, str: "Hour4", isWebsocket: true},
	{i: kline.EightHour, str: "Hour8", isWebsocket: true},
	{i: kline.OneDay, str: "Day1", isWebsocket: true},
	{i: kline.OneWeek, str: "Week1", isWebsocket: true},
	{i: kline.OneMonth, str: "Month1", isWebsocket: true},
	{i: kline.OneMin, str: "1m"},
	{i: kline.FiveMin, str: "5m"},
	{i: kline.FifteenMin, str: "15m"},
	{i: kline.ThirtyMin, str: "30m"},
	{i: kline.OneHour, str: "60m"},
	{i: kline.FourHour, str: "4h"},
	{i: kline.OneDay, str: "1d"},
	{i: kline.OneWeek, str: "1W"},
	{i: kline.OneMonth, str: "1M"},
}

func intervalToString(interval kline.Interval, isWebsocket ...bool) (string, error) {
	isWs := len(isWebsocket) > 0 && isWebsocket[0]
	for _, val := range intervalsList {
		if val.i == interval && val.isWebsocket == isWs {
			return val.str, nil
		}
	}
	return "", fmt.Errorf("%w: %s", kline.ErrUnsupportedInterval, interval)
}

// IntervalFromString returns a kline.Interval from string input.
func IntervalFromString(interval string) (kline.Interval, error) {
	for x := range intervalsList {
		if intervalsList[x].str == interval {
			return intervalsList[x].i, nil
		}
	}
	return 0, fmt.Errorf("%w interval: %v", kline.ErrInvalidInterval, interval)
}

// GetCandlestick retrieves kline/candlestick bars for a symbol.
// Klines are uniquely identified by their open time.
func (e *Exchange) GetCandlestick(ctx context.Context, req *CandlestickRequest) ([]*CandlestickData, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if req.Symbol.IsEmpty() {
		return nil, currency.ErrSymbolStringEmpty
	}
	if req.Interval == "" {
		return nil, kline.ErrUnsupportedInterval
	}
	if !req.StartTime.IsZero() && !req.EndTime.IsZero() {
		if err := common.StartEndTimeCheck(req.StartTime, req.EndTime); err != nil {
			return nil, err
		}
	}
	params := url.Values{}
	params.Set("symbol", req.Symbol.String())
	params.Set("interval", req.Interval)
	if !req.StartTime.IsZero() {
		params.Set("startTime", strconv.FormatInt(req.StartTime.UnixMilli(), 10))
	}
	if !req.EndTime.IsZero() {
		params.Set("endTime", strconv.FormatInt(req.EndTime.UnixMilli(), 10))
	}

	if req.Limit > 0 {
		params.Set("limit", strconv.FormatUint(req.Limit, 10))
	}
	var resp []*CandlestickData
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, candlestickEPL, http.MethodGet, "klines", params, nil, &resp)
}

// GetCurrentAveragePrice retrieves current average price of symbol
func (e *Exchange) GetCurrentAveragePrice(ctx context.Context, symbol currency.Pair) (*SymbolAveragePrice, error) {
	if symbol.IsEmpty() {
		return nil, currency.ErrSymbolStringEmpty
	}
	params := url.Values{}
	params.Set("symbol", symbol.String())
	var resp *SymbolAveragePrice
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, currentAveragePriceEPL, http.MethodGet, "avgPrice", params, nil, &resp)
}

// Get24HourTickerPriceChangeStatistics retrieves ticker price change statistics
func (e *Exchange) Get24HourTickerPriceChangeStatistics(ctx context.Context, symbols []string) (TickerList, error) {
	params := url.Values{}
	if len(symbols) > 1 {
		// MEXC ignores the plural `symbols` filter on the ticker endpoints and returns the whole
		// catalogue regardless; only the singular `symbol` below narrows the response.
		params.Set("symbols", strings.Join(symbols, ","))
	} else if len(symbols) == 1 {
		params.Set("symbol", symbols[0])
	}
	epl := symbolsTickerPriceChangeStatEPL
	if len(symbols) == 1 {
		epl = symbolTickerPriceChangeStatEPL
	}
	var resp TickerList
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, epl, http.MethodGet, "ticker/24hr", params, nil, &resp)
}

// GetSymbolPriceTicker represents a symbol price ticker detail
func (e *Exchange) GetSymbolPriceTicker(ctx context.Context, symbol currency.Pair) (*SymbolPriceTicker, error) {
	if symbol.IsEmpty() {
		return nil, currency.ErrCurrencyPairEmpty
	}
	params := url.Values{}
	params.Set("symbol", symbol.String())
	var resp *SymbolPriceTicker
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, symbolPriceTickerEPL, http.MethodGet, "ticker/price", params, nil, &resp)
}

// GetSymbolsPriceTicker returns price tickers for spot symbols. MEXC ignores the plural `symbols`
// filter on this endpoint and returns the whole catalogue whatever is passed, so callers receive
// every symbol regardless of the argument; use GetSymbolPriceTicker for a single symbol.
func (e *Exchange) GetSymbolsPriceTicker(ctx context.Context, symbols []string) ([]*SymbolPriceTicker, error) {
	params := url.Values{}
	if len(symbols) > 0 {
		params.Set("symbols", strings.Join(symbols, ","))
	}
	var resp []*SymbolPriceTicker
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, symbolsPriceTickerEPL, http.MethodGet, "ticker/price", params, nil, &resp)
}

// GetSymbolOrderbookTicker represents an orderbook detail for a symbol
func (e *Exchange) GetSymbolOrderbookTicker(ctx context.Context, symbol currency.Pair) (*SymbolOrderbookTicker, error) {
	if symbol.IsEmpty() {
		return nil, currency.ErrSymbolStringEmpty
	}
	params := url.Values{}
	params.Set("symbol", symbol.String())
	var resp *SymbolOrderbookTicker
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, symbolOrderbookTickerEPL, http.MethodGet, "ticker/bookTicker", params, nil, &resp)
}

// GetOrderbookTickers represents an orderbook detail for all symbols
func (e *Exchange) GetOrderbookTickers(ctx context.Context) ([]*SymbolOrderbookTicker, error) {
	var resp []*SymbolOrderbookTicker
	return resp, e.SendHTTPRequest(ctx, exchange.RestSpot, symbolOrderbookTickerEPL, http.MethodGet, "ticker/bookTicker", nil, nil, &resp)
}
