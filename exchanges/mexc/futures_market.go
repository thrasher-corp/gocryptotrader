package mexc

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"

	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/types"
)

const (
	// futuresDefaultPageSizeLimit is the page size cap of most paged futures endpoints
	futuresDefaultPageSizeLimit = 100
	// futuresOpenOrdersOverlap is the fewest orders a page of the open orders repeats from the page before it, so that up
	// to 19 can close between the two reads without the list having to be read again
	futuresOpenOrdersOverlap = 20
	// futuresFundingRateHistoryPageSizeLimit is the page size cap of the funding rate history
	futuresFundingRateHistoryPageSizeLimit = 1000
	// futuresRecentTradesLimit is the most trades a recent trades request returns
	futuresRecentTradesLimit = 100
	// futuresDepthSnapshotsLimit is the most order book changes a depth snapshots request returns
	futuresDepthSnapshotsLimit = 1000
)

var futuresIntervals = []struct {
	interval kline.Interval
	value    string
}{
	{kline.OneMin, "Min1"},
	{kline.FiveMin, "Min5"},
	{kline.FifteenMin, "Min15"},
	{kline.ThirtyMin, "Min30"},
	{kline.OneHour, "Min60"},
	{kline.FourHour, "Hour4"},
	{kline.EightHour, "Hour8"},
	{kline.OneDay, "Day1"},
	{kline.OneWeek, "Week1"},
	{kline.OneMonth, "Month1"},
}

// futuresIntervalString returns the futures API's name for a candle interval
func futuresIntervalString(interval kline.Interval) (string, error) {
	for _, i := range futuresIntervals {
		if i.interval == interval {
			return i.value, nil
		}
	}
	return "", fmt.Errorf("%w: %s", kline.ErrUnsupportedInterval, interval)
}

// futuresIntervalFromString returns the candle interval the futures API names
func futuresIntervalFromString(value string) (kline.Interval, error) {
	for _, i := range futuresIntervals {
		if i.value == value {
			return i.interval, nil
		}
	}
	return 0, fmt.Errorf("%w: %q", kline.ErrInvalidInterval, value)
}

// setFuturesPage sets the paging parameters of a paged futures request after checking the page size against the
// endpoint's cap; an unset page asks for the first page and an unset size leaves the venue's default of 20
func setFuturesPage(params url.Values, page *FuturesPageRequest, sizeLimit uint64) error {
	pageNumber, pageSize := uint64(1), uint64(0)
	if page != nil {
		pageNumber, pageSize = max(page.PageNumber, 1), page.PageSize
	}
	if pageSize > sizeLimit {
		return fmt.Errorf("%w: page size %d, at most %d", errInvalidLimit, pageSize, sizeLimit)
	}
	params.Set("page_num", strconv.FormatUint(pageNumber, 10))
	if pageSize > 0 {
		params.Set("page_size", strconv.FormatUint(pageSize, 10))
	}
	return nil
}

// futuresPageFrom returns the page holding a row of a list, counted from zero, that reads furthest past it, and the
// largest of those ending on the same row. MEXC takes a page number and size rather than an offset, so the page can start
// before the row
func futuresPageFrom(row uint64) *FuturesPageRequest {
	var page FuturesPageRequest
	for size := uint64(futuresDefaultPageSizeLimit); size > 0; size-- {
		if number := row/size + 1; number*size > page.PageNumber*page.PageSize {
			page = FuturesPageRequest{PageNumber: number, PageSize: size}
		}
	}
	return &page
}

// GetFuturesServerTime returns the futures API's server time
func (e *Exchange) GetFuturesServerTime(ctx context.Context) (time.Time, error) {
	var resp types.Time
	if err := e.SendFuturesHTTPRequest(ctx, futuresServerTimeEPL, http.MethodGet, "contract/ping", nil, nil, &resp, false); err != nil {
		return time.Time{}, err
	}
	return resp.Time(), nil
}

// GetFuturesContracts returns the details of every contract the venue lists, or of one when symbol is set. The list leaves
// out contracts the venue has delisted or hides, whose details it returns only when asked for one by symbol
func (e *Exchange) GetFuturesContracts(ctx context.Context, symbol currency.Pair) ([]*FuturesContractResponse, error) {
	params := url.Values{}
	if !symbol.IsEmpty() {
		params.Set("symbol", symbol.String())
	}
	var resp oneOrMany[*FuturesContractResponse]
	if err := e.SendFuturesHTTPRequest(ctx, futuresContractsEPL, http.MethodGet, "contract/detail/country", params, nil, &resp, false); err != nil {
		return nil, err
	}
	// A null entry describes no contract, and the callers read each entry's fields
	contracts := slices.DeleteFunc([]*FuturesContractResponse(resp), func(c *FuturesContractResponse) bool { return c == nil })
	e.storeFuturesContracts(contracts)
	return contracts, nil
}

// GetFuturesTransferableCurrencies returns the currencies which can be transferred to and from the futures account
func (e *Exchange) GetFuturesTransferableCurrencies(ctx context.Context) ([]currency.Code, error) {
	var resp []currency.Code
	return resp, e.SendFuturesHTTPRequest(ctx, futuresTransferableCurrenciesEPL, http.MethodGet, "contract/support_currencies", nil, nil, &resp, false)
}

// GetFuturesOrderbook returns a contract's order book. limit sets the number of levels on each side; 0 leaves the
// venue's default
func (e *Exchange) GetFuturesOrderbook(ctx context.Context, symbol currency.Pair, limit uint64) (*FuturesOrderbookResponse, error) {
	if symbol.IsEmpty() {
		return nil, currency.ErrSymbolStringEmpty
	}
	params := url.Values{}
	if limit > 0 {
		params.Set("limit", strconv.FormatUint(limit, 10))
	}
	var resp *FuturesOrderbookResponse
	return resp, e.SendFuturesHTTPRequest(ctx, futuresOrderbookEPL, http.MethodGet, "contract/depth/"+symbol.String(), params, nil, &resp, false)
}

// GetFuturesDepthSnapshots returns a contract's latest order book changes, newest first, one per version
func (e *Exchange) GetFuturesDepthSnapshots(ctx context.Context, symbol currency.Pair, limit uint64) ([]*FuturesDepthSnapshotResponse, error) {
	if symbol.IsEmpty() {
		return nil, currency.ErrSymbolStringEmpty
	}
	if limit == 0 || limit > futuresDepthSnapshotsLimit {
		return nil, fmt.Errorf("%w: %d, must be between 1 and %d", errInvalidLimit, limit, futuresDepthSnapshotsLimit)
	}
	var resp []*FuturesDepthSnapshotResponse
	return resp, e.SendFuturesHTTPRequest(ctx, futuresDepthSnapshotsEPL, http.MethodGet, "contract/depth_commits/"+symbol.String()+"/"+strconv.FormatUint(limit, 10), nil, nil, &resp, false)
}

// GetFuturesIndexPrice returns a contract's index price
func (e *Exchange) GetFuturesIndexPrice(ctx context.Context, symbol currency.Pair) (*FuturesIndexPriceResponse, error) {
	if symbol.IsEmpty() {
		return nil, currency.ErrSymbolStringEmpty
	}
	var resp *FuturesIndexPriceResponse
	return resp, e.SendFuturesHTTPRequest(ctx, futuresIndexPriceEPL, http.MethodGet, "contract/index_price/"+symbol.String(), nil, nil, &resp, false)
}

// GetFuturesFairPrice returns a contract's fair price
func (e *Exchange) GetFuturesFairPrice(ctx context.Context, symbol currency.Pair) (*FuturesFairPriceResponse, error) {
	if symbol.IsEmpty() {
		return nil, currency.ErrSymbolStringEmpty
	}
	var resp *FuturesFairPriceResponse
	return resp, e.SendFuturesHTTPRequest(ctx, futuresFairPriceEPL, http.MethodGet, "contract/fair_price/"+symbol.String(), nil, nil, &resp, false)
}

// GetFuturesFundingRates returns the current funding rate of a contract, or of every contract when symbol is unset
func (e *Exchange) GetFuturesFundingRates(ctx context.Context, symbol currency.Pair) ([]*FuturesFundingRateResponse, error) {
	path := "contract/funding_rate"
	if !symbol.IsEmpty() {
		path += "/" + symbol.String()
	}
	var resp oneOrMany[*FuturesFundingRateResponse]
	return resp, e.SendFuturesHTTPRequest(ctx, futuresFundingRateEPL, http.MethodGet, path, nil, nil, &resp, false)
}

// GetFuturesCandles returns a contract's candles. A reply spans at most 2000 intervals, both ends included, so it can
// hold 2001 candles. The span runs forwards from the start time when only it is set, and otherwise back from the end
// time, even one ahead of now, or back from now without one. On some contracts, such as stocks, MEXC can send flat
// candles with no volume, for intervals ahead of now and in place of the candle an unaligned start falls in
func (e *Exchange) GetFuturesCandles(ctx context.Context, req *FuturesCandlesRequest) (*FuturesCandlesResponse, error) {
	return e.getFuturesCandles(ctx, futuresCandlesEPL, "contract/kline/", req)
}

// GetFuturesIndexPriceCandles returns a contract's index price candles, as GetFuturesCandles does
func (e *Exchange) GetFuturesIndexPriceCandles(ctx context.Context, req *FuturesCandlesRequest) (*FuturesCandlesResponse, error) {
	return e.getFuturesCandles(ctx, futuresIndexPriceCandlesEPL, "contract/kline/index_price/", req)
}

// GetFuturesFairPriceCandles returns a contract's fair price candles, as GetFuturesCandles does
func (e *Exchange) GetFuturesFairPriceCandles(ctx context.Context, req *FuturesCandlesRequest) (*FuturesCandlesResponse, error) {
	return e.getFuturesCandles(ctx, futuresFairPriceCandlesEPL, "contract/kline/fair_price/", req)
}

func (e *Exchange) getFuturesCandles(ctx context.Context, epl request.EndpointLimit, path string, req *FuturesCandlesRequest) (*FuturesCandlesResponse, error) {
	if err := common.NilGuard(req); err != nil {
		return nil, err
	}
	if req.Symbol.IsEmpty() {
		return nil, currency.ErrSymbolStringEmpty
	}
	params := url.Values{}
	if err := common.SetTimeWindowParams(params, "start", req.StartTime, "end", req.EndTime, unixSecondParam); err != nil {
		return nil, err
	}
	if req.Interval != 0 {
		interval, err := futuresIntervalString(req.Interval)
		if err != nil {
			return nil, err
		}
		params.Set("interval", interval)
	}
	var resp *FuturesCandlesResponse
	return resp, e.SendFuturesHTTPRequest(ctx, epl, http.MethodGet, path+req.Symbol.String(), params, nil, &resp, false)
}

// unixSecondParam returns a time as the whole Unix seconds a request param takes, refusing the times
// common.UnixMilliParam does
func unixSecondParam(t time.Time) (uint64, error) {
	ms, err := common.UnixMilliParam(t)
	return ms / 1000, err
}

// GetFuturesRecentTrades returns a contract's latest trades, newest first; limit is at most 100 and 0 asks for 100
func (e *Exchange) GetFuturesRecentTrades(ctx context.Context, symbol currency.Pair, limit uint64) ([]*FuturesTradeResponse, error) {
	if symbol.IsEmpty() {
		return nil, currency.ErrSymbolStringEmpty
	}
	if limit > futuresRecentTradesLimit {
		return nil, fmt.Errorf("%w: %d, at most %d", errInvalidLimit, limit, futuresRecentTradesLimit)
	}
	params := url.Values{}
	if limit > 0 {
		params.Set("limit", strconv.FormatUint(limit, 10))
	}
	var resp []*FuturesTradeResponse
	return resp, e.SendFuturesHTTPRequest(ctx, futuresRecentTradesEPL, http.MethodGet, "contract/deals/"+symbol.String(), params, nil, &resp, false)
}

// GetFuturesTickers returns the ticker of a contract, or of every contract when symbol is unset
func (e *Exchange) GetFuturesTickers(ctx context.Context, symbol currency.Pair) ([]*FuturesTickerResponse, error) {
	params := url.Values{}
	if !symbol.IsEmpty() {
		params.Set("symbol", symbol.String())
	}
	var resp oneOrMany[*FuturesTickerResponse]
	return resp, e.SendFuturesHTTPRequest(ctx, futuresTickersEPL, http.MethodGet, "contract/ticker", params, nil, &resp, false)
}

// GetFuturesInsuranceFundBalances returns the insurance fund balance of a contract, or of every contract when symbol
// is unset
func (e *Exchange) GetFuturesInsuranceFundBalances(ctx context.Context, symbol currency.Pair) ([]*FuturesInsuranceFundResponse, error) {
	path := "contract/risk_reverse"
	if !symbol.IsEmpty() {
		path += "/" + symbol.String()
	}
	var resp oneOrMany[*FuturesInsuranceFundResponse]
	return resp, e.SendFuturesHTTPRequest(ctx, futuresInsuranceFundEPL, http.MethodGet, path, nil, nil, &resp, false)
}

// GetFuturesInsuranceFundBalanceHistory returns a page of a contract's insurance fund balance snapshots, newest
// first; the page size is at most 100
func (e *Exchange) GetFuturesInsuranceFundBalanceHistory(ctx context.Context, symbol currency.Pair, page *FuturesPageRequest) (*FuturesPageResponse[FuturesInsuranceFundSnapshotResponse], error) {
	if symbol.IsEmpty() {
		return nil, currency.ErrSymbolStringEmpty
	}
	params := url.Values{}
	params.Set("symbol", symbol.String())
	if err := setFuturesPage(params, page, futuresDefaultPageSizeLimit); err != nil {
		return nil, err
	}
	var resp *FuturesPageResponse[FuturesInsuranceFundSnapshotResponse]
	return resp, e.SendFuturesHTTPRequest(ctx, futuresInsuranceFundHistoryEPL, http.MethodGet, "contract/risk_reverse/history", params, nil, &resp, false)
}

// GetFuturesFundingRateHistory returns a page of a contract's settled funding rates, newest first; the page size is
// at most 1000
func (e *Exchange) GetFuturesFundingRateHistory(ctx context.Context, symbol currency.Pair, page *FuturesPageRequest) (*FuturesPageResponse[FuturesFundingRateHistoryResponse], error) {
	var resp *FuturesPageResponse[FuturesFundingRateHistoryResponse]
	return resp, e.getFuturesFundingRateHistoryInto(ctx, symbol, page, &resp)
}

// getFuturesFundingRateHistoryInto reads a page of a contract's settled funding rates into result. A reply without data
// leaves an allocated page as it was, and a nil page pointer nil, which the sender refuses with common.ErrNoResponse
func (e *Exchange) getFuturesFundingRateHistoryInto(ctx context.Context, symbol currency.Pair, page *FuturesPageRequest, result any) error {
	if symbol.IsEmpty() {
		return currency.ErrSymbolStringEmpty
	}
	params := url.Values{}
	params.Set("symbol", symbol.String())
	if err := setFuturesPage(params, page, futuresFundingRateHistoryPageSizeLimit); err != nil {
		return err
	}
	return e.SendFuturesHTTPRequest(ctx, futuresFundingRateHistoryEPL, http.MethodGet, "contract/funding_rate/history", params, nil, result, false)
}

// storeFuturesContracts records the details of contracts read, by symbol
func (e *Exchange) storeFuturesContracts(contracts []*FuturesContractResponse) {
	e.futuresContractsMu.Lock()
	defer e.futuresContractsMu.Unlock()
	if e.futuresContracts == nil {
		e.futuresContracts = make(map[string]*FuturesContractResponse, len(contracts))
	}
	for _, c := range contracts {
		if c != nil && c.Symbol != "" {
			e.futuresContracts[c.Symbol] = new(*c) // GetFuturesContracts' caller gets c, and may change it
		}
	}
}

// heldFuturesContract returns the details last read for a contract, or nil when none are held
func (e *Exchange) heldFuturesContract(symbol string) *FuturesContractResponse {
	e.futuresContractsMu.RLock()
	defer e.futuresContractsMu.RUnlock()
	return e.futuresContracts[symbol]
}

// futuresContract returns the details last read for a contract, reading every contract's when it is not yet known, and then
// its own if the list leaves it out. A failed read is no error if another caller's has stored the contract meanwhile
func (e *Exchange) futuresContract(ctx context.Context, symbol string) (*FuturesContractResponse, error) {
	if e.heldFuturesContract(symbol) == nil {
		if _, err := e.GetFuturesContracts(ctx, currency.EMPTYPAIR); err != nil && e.heldFuturesContract(symbol) == nil {
			return nil, fmt.Errorf("error reading the details of contract %s: %w", symbol, err)
		}
	}
	return e.futuresContractBySymbol(ctx, symbol)
}

// futuresContractBySymbol returns the details last read for a contract, reading that contract's alone when it is not yet
// known
func (e *Exchange) futuresContractBySymbol(ctx context.Context, symbol string) (*FuturesContractResponse, error) {
	if c := e.heldFuturesContract(symbol); c != nil {
		return c, nil
	}
	pair, err := currency.NewPairDelimiter(symbol, currency.UnderscoreDelimiter)
	if err != nil {
		return nil, err
	}
	_, err = e.GetFuturesContracts(ctx, pair)
	if c := e.heldFuturesContract(symbol); c != nil {
		return c, nil
	}
	if err != nil {
		return nil, fmt.Errorf("error reading the details of contract %s: %w", symbol, err)
	}
	return nil, fmt.Errorf("%w: %s", errContractNotFound, symbol)
}
