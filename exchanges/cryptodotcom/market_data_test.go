package cryptodotcom

import (
	"context"
	"maps"
	"net/http"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// newQueryCheckExchange returns an exchange whose test server checks it receives one request, a GET of the method with
// exactly the params expected, and answers it with result
func newQueryCheckExchange(t *testing.T, method string, exp url.Values, result string) *Exchange {
	t.Helper()
	requests := new(atomic.Int32)
	t.Cleanup(func() {
		assert.EqualValuesf(t, 1, requests.Load(), "%s should be requested once", method)
	})
	return newTestServerExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		assert.Equal(t, http.MethodGet, r.Method, "the request should be a GET")
		assert.Equal(t, "/exchange/v1/"+method, r.URL.Path, "the request should be for the method")
		assert.Equal(t, exp, r.URL.Query(), "the request should send only the params set")
		_, err := w.Write([]byte(`{"id":-1,"method":"` + method + `","code":0,"result":` + result + `}`))
		assert.NoError(t, err, "Writing the response should not error")
	}))
}

// testEpochBoundSent checks that call, given a start or an end in the first millisecond from the Unix epoch, sends it as
// whole units with the params in exp to the method, which answers it with result
func testEpochBoundSent(t *testing.T, method string, unit time.Duration, exp url.Values, result string, call func(ctx context.Context, ex *Exchange, start, end time.Time) error) {
	t.Helper()
	for _, after := range []time.Duration{0, time.Millisecond - 1} {
		bound := time.Unix(0, 0).Add(after)
		for param, window := range map[string]struct{ start, end time.Time }{
			"start_ts": {start: bound},
			"end_ts":   {end: bound},
		} {
			t.Run(param+" "+after.String()+" after the Unix epoch", func(t *testing.T) {
				t.Parallel()
				query := maps.Clone(exp)
				query.Set(param, strconv.FormatInt(int64(after/unit), 10))
				assert.NoErrorf(t, call(t.Context(), newQueryCheckExchange(t, method, query, result), window.start, window.end), "%s should not error for a time this near the Unix epoch", method)
			})
		}
	}
}

func TestGetRiskParameters(t *testing.T) {
	t.Parallel()
	result, err := e.GetRiskParameters(t.Context())
	require.NoError(t, err, "GetRiskParameters must not error")
	if mockTests {
		exp := &RiskParametersResponse{
			DefaultMaximumProductLeverageForSpot:         1,
			DefaultMaximumProductLeverageForPerpetuals:   20,
			DefaultMaximumProductLeverageForFutures:      20,
			DefaultUnitMarginRateMultiplierForSpot:       1,
			DefaultUnitMarginRateMultiplierForPerpetuals: 1,
			DefaultUnitMarginRateMultiplierForFutures:    2,
			DefaultLongPositionLimitPerpetuals:           -1,
			DefaultShortPositionLimitPerpetuals:          -1,
			DefaultLongPositionLimitFutures:              -1,
			DefaultShortPositionLimitFutures:             -1,
			DefaultUnitMarginRate:                        0.05,
			UpdateTime:                                   types.Time(time.UnixMilli(1792728159827)),
			BaseCurrencyConfig: []BaseCurrencyRiskConfig{
				{
					InstrumentName:                      "BTC",
					CollateralCapNotional:               20000000,
					MinimumHaircut:                      0.0625,
					MaximumProductLeverageForSpot:       16,
					MaximumProductLeverageForPerpetuals: 50,
					UnitMarginRate:                      0.006,
					MaximumShortSellLimit:               200,
					OrderLimit:                          1000000,
					MaximumOrderNotionalUSD:             1000000,
					MinimumOrderNotionalUSD:             1,
					LongPositionLimitPerpetuals:         9700,
					ShortPositionLimitPerpetuals:        9700,
					LongPositionLimitFutures:            512,
					ShortPositionLimitFutures:           512,
				},
				{
					InstrumentName:                      "BASECAT",
					MaximumProductLeverageForPerpetuals: 10,
					UnitMarginRate:                      0.0002,
					DailyNotionalLimit:                  100000,
					OrderLimit:                          10000,
					MaximumOrderNotionalUSD:             10000,
					MinimumOrderNotionalUSD:             1,
					LongPositionLimitPerpetuals:         25000000,
					ShortPositionLimitPerpetuals:        25000000,
				},
				{
					InstrumentName:          "USD_Stable_Coin",
					CollateralCapNotional:   -1,
					MaximumShortSellLimit:   4000000,
					OrderLimit:              5000000,
					MaximumOrderNotionalUSD: 5000000,
					MinimumOrderNotionalUSD: 1,
				},
			},
			PerpetualSwapConfig: []BaseCurrencyOrderLimit{{InstrumentName: "1INCH", MaximumOrderNotionalUSD: 500000}},
			FuturesConfig:       []BaseCurrencyOrderLimit{{InstrumentName: "1INCH", MaximumOrderNotionalUSD: 2500000}},
		}
		assert.Equal(t, exp, result, "GetRiskParameters should decode every field")
	} else {
		assert.NotEmpty(t, result.BaseCurrencyConfig, "GetRiskParameters should return the base currencies' parameters")
	}

	_, err = newResponseServerExchange(t, `{"id":-1,"method":"public/get-risk-parameters","code":0,"result":null}`).GetRiskParameters(t.Context())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetRiskParameters should error for a null result")
	_, err = newUnavailableServerExchange(t).GetRiskParameters(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetRiskParameters should return a request failure")
}

func TestGetInstruments(t *testing.T) {
	t.Parallel()
	result, err := e.GetInstruments(t.Context())
	require.NoError(t, err, "GetInstruments must not error")
	if mockTests {
		exp := []InstrumentResponse{
			{
				Symbol:            "BTC_USD",
				InstrumentType:    InstrumentTypeCurrencyPair,
				DisplayName:       "BTC/USD",
				BaseCurrency:      currency.BTC,
				QuoteCurrency:     currency.USD,
				QuoteDecimals:     2,
				QuantityDecimals:  5,
				PriceTickSize:     0.01,
				QuantityTickSize:  0.00001,
				MaximumLeverage:   50,
				Tradable:          true,
				ProductType:       ProductTypeDigitalCurrencies,
				MarginBuyEnabled:  true,
				MarginSellEnabled: true,
			},
			{
				Symbol:           "BTCUSD-PERP",
				InstrumentType:   InstrumentTypePerpetualSwap,
				DisplayName:      "BTCUSD Perpetual",
				BaseCurrency:     currency.BTC,
				QuoteCurrency:    currency.USD,
				QuoteDecimals:    1,
				QuantityDecimals: 4,
				PriceTickSize:    0.1,
				QuantityTickSize: 0.0001,
				MaximumLeverage:  100,
				Tradable:         true,
				UnderlyingSymbol: "BTCUSD-INDEX",
				ProductType:      ProductTypeDigitalCurrencies,
				ContractSize:     1,
			},
			{
				Symbol:           "BTCUSD-261030",
				InstrumentType:   InstrumentTypeFuture,
				DisplayName:      "BTCUSD Futures 20261030",
				BaseCurrency:     currency.BTC,
				QuoteCurrency:    currency.USD,
				QuoteDecimals:    1,
				QuantityDecimals: 4,
				PriceTickSize:    0.1,
				QuantityTickSize: 0.0001,
				MaximumLeverage:  100,
				Tradable:         true,
				ExpiryTime:       types.Time(time.UnixMilli(1793347200000)),
				UnderlyingSymbol: "BTCUSD-INDEX",
				ProductType:      ProductTypeDigitalCurrencies,
				ContractSize:     1,
			},
			{
				Symbol:            "SHIB_BTC@OEX_HK",
				InstrumentType:    InstrumentTypeCurrencyPair,
				DisplayName:       "SHIB/BTC",
				BaseCurrency:      currency.SHIB,
				QuoteCurrency:     currency.BTC,
				QuoteDecimals:     14,
				PriceTickSize:     0.00000000000001,
				QuantityTickSize:  10000,
				MaximumLeverage:   50,
				Tradable:          true,
				MarginBuyEnabled:  true,
				MarginSellEnabled: true,
			},
		}
		assert.Equal(t, exp, result, "GetInstruments should decode every field")
	} else {
		assert.NotEmpty(t, result, "GetInstruments should return instruments")
	}

	_, err = newResponseServerExchange(t, `{"id":-1,"method":"public/get-instruments","code":0,"result":null}`).GetInstruments(t.Context())
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetInstruments should error for a null result")
	_, err = newUnavailableServerExchange(t).GetInstruments(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetInstruments should return a request failure")
}

func TestGetOrderbook(t *testing.T) { //nolint:tparallel // the cases run in order before the later calls of the same function
	t.Parallel()
	_, err := e.GetOrderbook(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetOrderbook must refuse a nil request")
	_, err = e.GetOrderbook(t.Context(), &OrderbookRequest{Depth: 3})
	require.ErrorIs(t, err, errInstrumentNameRequired, "GetOrderbook must refuse a request without an instrument name")

	// The cases run in order before the GetOrderbook calls below, so each also checks that a call keeps
	// nothing from the last
	for _, tc := range []struct {
		req *OrderbookRequest
		exp *OrderbookResponse
	}{
		{
			req: &OrderbookRequest{InstrumentName: "BTC_USD", Depth: 3},
			exp: &OrderbookResponse{
				Depth:          3,
				InstrumentName: "BTC_USD",
				Data: []OrderbookSnapshot{
					{
						Bids: []OrderbookLevel{
							{Price: 80815.15, Quantity: 0.47123, OrderCount: 11},
							{Price: 80814.77, Quantity: 0.03094, OrderCount: 1},
							{Price: 80814.46, Quantity: 0.0028, OrderCount: 1},
						},
						Asks: []OrderbookLevel{
							{Price: 80815.16, Quantity: 0.43305, OrderCount: 7},
							{Price: 80815.22, Quantity: 0.03094, OrderCount: 1},
							{Price: 80815.97, Quantity: 0.24, OrderCount: 2},
						},
						Timestamp: types.Time(time.UnixMilli(1792893935228)),
					},
				},
			},
		},
		{
			req: &OrderbookRequest{InstrumentName: "BTCUSD-PERP", Depth: 3},
			exp: &OrderbookResponse{
				Depth:          3,
				InstrumentName: "BTCUSD-PERP",
				Data: []OrderbookSnapshot{
					{
						Bids: []OrderbookLevel{
							{Price: 80817.5, Quantity: 0.0027, OrderCount: 2},
							{Price: 80816.4, Quantity: 0.0712, OrderCount: 2},
							{Price: 80816.3, Quantity: 0.0775, OrderCount: 1},
						},
						Asks: []OrderbookLevel{
							{Price: 80817.6, Quantity: 0.0301, OrderCount: 2},
							{Price: 80818.1, Quantity: 0.003, OrderCount: 1},
							{Price: 80821.6, Quantity: 0.0001, OrderCount: 1},
						},
						Timestamp: types.Time(time.UnixMilli(1792893936026)),
					},
				},
			},
		},
	} {
		t.Run(tc.req.InstrumentName, func(t *testing.T) {
			result, err := e.GetOrderbook(t.Context(), tc.req)
			require.NoErrorf(t, err, "GetOrderbook must not error for %s", tc.req.InstrumentName)
			if mockTests {
				assert.Equalf(t, tc.exp, result, "GetOrderbook should decode every field for %s", tc.req.InstrumentName)
			} else {
				require.Lenf(t, result.Data, 1, "GetOrderbook must return one book for %s", tc.req.InstrumentName)
				assert.Lenf(t, result.Data[0].Bids, 3, "GetOrderbook should return the depth of bids requested for %s", tc.req.InstrumentName)
				assert.Lenf(t, result.Data[0].Asks, 3, "GetOrderbook should return the depth of asks requested for %s", tc.req.InstrumentName)
			}
		})
	}

	ex := newQueryCheckExchange(t, "public/get-book", url.Values{"instrument_name": {"BTC_USD"}}, `{"depth":150,"data":[],"instrument_name":"BTC_USD"}`)
	_, err = ex.GetOrderbook(t.Context(), &OrderbookRequest{InstrumentName: "BTC_USD"})
	require.NoError(t, err, "GetOrderbook must not error without a depth")
	_, err = newResponseServerExchange(t, `{"id":-1,"method":"public/get-book","code":0,"result":null}`).GetOrderbook(t.Context(), &OrderbookRequest{InstrumentName: "BTC_USD"})
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetOrderbook should error for a null result")
	_, err = newUnavailableServerExchange(t).GetOrderbook(t.Context(), &OrderbookRequest{InstrumentName: "BTC_USD"})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetOrderbook should return a request failure")
}

func TestGetCandlestick(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC)
	_, err := e.GetCandlestick(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetCandlestick must refuse a nil request")
	_, err = e.GetCandlestick(t.Context(), &CandlestickRequest{Interval: kline.OneHour})
	require.ErrorIs(t, err, errInstrumentNameRequired, "GetCandlestick must refuse a request without an instrument name")
	_, err = e.GetCandlestick(t.Context(), &CandlestickRequest{InstrumentName: "BTC_USD", Interval: kline.ThreeMin})
	require.ErrorIs(t, err, kline.ErrUnsupportedInterval, "GetCandlestick must refuse an interval Crypto.com has no timeframe for")
	_, err = e.GetCandlestick(t.Context(), &CandlestickRequest{InstrumentName: "BTC_USD", StartTime: start.Add(time.Hour), EndTime: start})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetCandlestick must refuse a start after the end")
	_, err = e.GetCandlestick(t.Context(), &CandlestickRequest{InstrumentName: "BTC_USD", StartTime: time.UnixMilli(-1)})
	require.ErrorIs(t, err, common.ErrTimeBeforeUnixEpoch, "GetCandlestick must refuse a time before the Unix epoch")

	// The cases run in order before the GetCandlestick calls below, so each also checks that a call keeps
	// nothing from the last
	for _, tc := range []struct {
		req *CandlestickRequest
		exp *CandlestickResponse
	}{
		{
			req: &CandlestickRequest{InstrumentName: "BTC_USD", Interval: kline.OneHour, Count: 3, StartTime: start, EndTime: start.Add(3 * time.Hour)},
			exp: &CandlestickResponse{
				Interval:       "1h",
				InstrumentName: "BTC_USD",
				Data: []Candle{
					{Open: 81097, High: 81120.26, Low: 80508.11, Close: 80535.23, Volume: 202.44773, StartTime: types.Time(time.UnixMilli(1792800000000))},
					{Open: 80533.86, High: 80886.45, Low: 80524.08, Close: 80837.08, Volume: 138.48729, StartTime: types.Time(time.UnixMilli(1792803600000))},
					{Open: 80837.08, High: 80907.2, Low: 80744, Close: 80905.17, Volume: 55.85107, StartTime: types.Time(time.UnixMilli(1792807200000))},
				},
			},
		},
		{
			req: &CandlestickRequest{InstrumentName: "BTCUSD-PERP", Interval: kline.OneDay, Count: 2, EndTime: start},
			exp: &CandlestickResponse{
				Interval:       "1D",
				InstrumentName: "BTCUSD-PERP",
				Data: []Candle{
					{Open: 84030.9, High: 84307.8, Low: 80829.1, Close: 81322.9, Volume: 4043.4965, StartTime: types.Time(time.UnixMilli(1792627200000))},
					{Open: 81323.8, High: 81964.8, Low: 80413.9, Close: 81089.6, Volume: 2882.9591, StartTime: types.Time(time.UnixMilli(1792713600000))},
				},
			},
		},
	} {
		t.Run(tc.req.InstrumentName, func(t *testing.T) {
			result, err := e.GetCandlestick(t.Context(), tc.req)
			require.NoErrorf(t, err, "GetCandlestick must not error for %s", tc.req.InstrumentName)
			if mockTests {
				assert.Equalf(t, tc.exp, result, "GetCandlestick should decode every field for %s", tc.req.InstrumentName)
			} else {
				assert.Lenf(t, result.Data, len(tc.exp.Data), "GetCandlestick should return the candles of the window for %s", tc.req.InstrumentName)
				assert.Equalf(t, tc.exp.Interval, result.Interval, "GetCandlestick should return the timeframe requested for %s", tc.req.InstrumentName)
			}
		})
	}

	ex := newQueryCheckExchange(t, "public/get-candlestick", url.Values{"instrument_name": {"BTC_USD"}}, `{"interval":"1m","data":[],"instrument_name":"BTC_USD"}`)
	_, err = ex.GetCandlestick(t.Context(), &CandlestickRequest{InstrumentName: "BTC_USD"})
	require.NoError(t, err, "GetCandlestick must not error without optional params")
	_, err = newResponseServerExchange(t, `{"id":-1,"method":"public/get-candlestick","code":0,"result":null}`).GetCandlestick(t.Context(), &CandlestickRequest{InstrumentName: "BTC_USD"})
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetCandlestick should error for a null result")
	_, err = newUnavailableServerExchange(t).GetCandlestick(t.Context(), &CandlestickRequest{InstrumentName: "BTC_USD"})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetCandlestick should return a request failure")

	testEpochBoundSent(t, "public/get-candlestick", time.Millisecond, url.Values{"instrument_name": {"BTC_USD"}}, `{"interval":"1m","data":[],"instrument_name":"BTC_USD"}`, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetCandlestick(ctx, &CandlestickRequest{InstrumentName: "BTC_USD", StartTime: start, EndTime: end})
		return err
	})
}

func TestGetTrades(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 10, 25, 1, 46, 26, 0, time.UTC)
	_, err := e.GetTrades(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetTrades must refuse a nil request")
	_, err = e.GetTrades(t.Context(), &TradesRequest{Count: 3})
	require.ErrorIs(t, err, errInstrumentNameRequired, "GetTrades must refuse a request without an instrument name")
	_, err = e.GetTrades(t.Context(), &TradesRequest{InstrumentName: "BTC_USD", StartTime: start.Add(time.Second), EndTime: start})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetTrades must refuse a start after the end")
	_, err = e.GetTrades(t.Context(), &TradesRequest{InstrumentName: "BTC_USD", EndTime: time.Unix(0, -1)})
	require.ErrorIs(t, err, common.ErrTimeBeforeUnixEpoch, "GetTrades must refuse a time before the Unix epoch")

	// The cases run in order before the GetTrades calls below, so each also checks that a call keeps
	// nothing from the last
	for _, tc := range []struct {
		req *TradesRequest
		exp []TradeResponse
	}{
		{
			// The window holds one taker order's three fills, which share a nanosecond time and a match ID
			req: &TradesRequest{InstrumentName: "BTC_USD", Count: 3, StartTime: start, EndTime: start.Add(time.Second)},
			exp: []TradeResponse{
				{TradeID: "1792892786513932606", TradeTime: types.Time(time.UnixMilli(1792892786513)), TradeTimeNano: types.Time(time.Unix(0, 1792892786513932604)), Quantity: 0.02992, Price: 80778, Side: "buy", InstrumentName: "BTC_USD", MatchID: "4611686018750829219"},
				{TradeID: "1792892786513932605", TradeTime: types.Time(time.UnixMilli(1792892786513)), TradeTimeNano: types.Time(time.Unix(0, 1792892786513932604)), Quantity: 0.00003, Price: 80778, Side: "buy", InstrumentName: "BTC_USD", MatchID: "4611686018750829219"},
				{TradeID: "1792892786513932604", TradeTime: types.Time(time.UnixMilli(1792892786513)), TradeTimeNano: types.Time(time.Unix(0, 1792892786513932604)), Quantity: 0.00005, Price: 80778, Side: "buy", InstrumentName: "BTC_USD", MatchID: "4611686018750829219"},
			},
		},
		{
			req: &TradesRequest{InstrumentName: "BTCUSD-PERP", Count: 3},
			exp: []TradeResponse{
				{TradeID: "1792893935765996075", TradeTime: types.Time(time.UnixMilli(1792893935765)), TradeTimeNano: types.Time(time.Unix(0, 1792893935765996075)), Quantity: 0.0025, Price: 80816.4, Side: "buy", InstrumentName: "BTCUSD-PERP", MatchID: "4611686018798094314"},
				{TradeID: "1792893935765994309", TradeTime: types.Time(time.UnixMilli(1792893935765)), TradeTimeNano: types.Time(time.Unix(0, 1792893935765994309)), Quantity: 0.0001, Price: 80815.4, Side: "buy", InstrumentName: "BTCUSD-PERP", MatchID: "4611686018798094313"},
				{TradeID: "1792893933495739253", TradeTime: types.Time(time.UnixMilli(1792893933495)), TradeTimeNano: types.Time(time.Unix(0, 1792893933495739252)), Quantity: 0.0001, Price: 80810.2, Side: "buy", InstrumentName: "BTCUSD-PERP", MatchID: "4611686018798094312"},
			},
		},
	} {
		t.Run(tc.req.InstrumentName, func(t *testing.T) {
			result, err := e.GetTrades(t.Context(), tc.req)
			require.NoErrorf(t, err, "GetTrades must not error for %s", tc.req.InstrumentName)
			if mockTests {
				assert.Equalf(t, tc.exp, result, "GetTrades should decode every field for %s", tc.req.InstrumentName)
			} else {
				assert.Lenf(t, result, len(tc.exp), "GetTrades should return the trades requested for %s", tc.req.InstrumentName)
			}
		})
	}

	ex := newQueryCheckExchange(t, "public/get-trades", url.Values{"instrument_name": {"BTC_USD"}}, `{"data":[]}`)
	_, err = ex.GetTrades(t.Context(), &TradesRequest{InstrumentName: "BTC_USD"})
	require.NoError(t, err, "GetTrades must not error without optional params")
	_, err = newResponseServerExchange(t, `{"id":-1,"method":"public/get-trades","code":0,"result":null}`).GetTrades(t.Context(), &TradesRequest{InstrumentName: "BTC_USD"})
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetTrades should error for a null result")
	_, err = newUnavailableServerExchange(t).GetTrades(t.Context(), &TradesRequest{InstrumentName: "BTC_USD"})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetTrades should return a request failure")

	testEpochBoundSent(t, "public/get-trades", time.Nanosecond, url.Values{"instrument_name": {"BTC_USD"}}, `{"data":[]}`, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetTrades(ctx, &TradesRequest{InstrumentName: "BTC_USD", StartTime: start, EndTime: end})
		return err
	})
}

func TestGetTickers(t *testing.T) { //nolint:tparallel // the cases run in order before the later calls of the same function
	t.Parallel()
	_, err := e.GetTickers(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetTickers must refuse a nil request")

	// The cases run in order before the GetTickers calls below, so each also checks that a call keeps
	// nothing from the last
	for _, tc := range []struct {
		req *TickersRequest
		exp []TickerResponse
	}{
		{
			// The last ticker has no bids and no open interest, which Crypto.com sends as null
			req: &TickersRequest{},
			exp: []TickerResponse{
				{InstrumentName: "ACH_USD", High24Hour: 0.005229, Low24Hour: 0.004969, LastPrice: 0.005159, Volume24Hour: 479210, USDVolume24Hour: 2470.19, PriceChange24Hour: -0.0079, BestBidPrice: 0.005159, BestAskPrice: 0.005179, Timestamp: types.Time(time.UnixMilli(1792893939837))},
				{InstrumentName: "SHAZUSD-PERP", High24Hour: 23.09, Low24Hour: 22.38, LastPrice: 22.44, Volume24Hour: 16.48, USDVolume24Hour: 371.92, PriceChange24Hour: -0.0282, BestBidPrice: 22.76, BestAskPrice: 22.8, OpenInterest: 5.6, Timestamp: types.Time(time.UnixMilli(1792893900501))},
				{InstrumentName: "SHIB_BTC@OEX_HK", High24Hour: 0.000000000252, Low24Hour: 0.000000000252, LastPrice: 0.000000000252, BestAskPrice: 0.0000000003, Timestamp: types.Time(time.UnixMilli(1792893900131))},
			},
		},
		{
			req: &TickersRequest{InstrumentName: "BTC_USD"},
			exp: []TickerResponse{
				{InstrumentName: "BTC_USD", High24Hour: 81007.04, Low24Hour: 79128.21, LastPrice: 80815.22, Volume24Hour: 2201.6316, USDVolume24Hour: 176643650.4, PriceChange24Hour: -0.0002, BestBidPrice: 80816.57, BestAskPrice: 80816.58, Timestamp: types.Time(time.UnixMilli(1792893939611))},
			},
		},
		{
			req: &TickersRequest{InstrumentName: "BTCUSD-PERP"},
			exp: []TickerResponse{
				{InstrumentName: "BTCUSD-PERP", High24Hour: 81004.7, Low24Hour: 79117.7, LastPrice: 80816.4, Volume24Hour: 2497.9661, USDVolume24Hour: 200360781.94, PriceChange24Hour: -0.0001, BestBidPrice: 80818.1, BestAskPrice: 80818.2, OpenInterest: 6180.2299, Timestamp: types.Time(time.UnixMilli(1792893941098))},
			},
		},
	} {
		t.Run(subtestName(tc.req.InstrumentName), func(t *testing.T) {
			result, err := e.GetTickers(t.Context(), tc.req)
			require.NoErrorf(t, err, "GetTickers must not error for %q", tc.req.InstrumentName)
			if mockTests {
				assert.Equalf(t, tc.exp, result, "GetTickers should decode every field for %q", tc.req.InstrumentName)
				return
			}
			if tc.req.InstrumentName == "" {
				assert.NotEmpty(t, result, "GetTickers should return every instrument's ticker")
				return
			}
			require.Lenf(t, result, 1, "GetTickers must return one ticker for %s", tc.req.InstrumentName)
			assert.Equalf(t, tc.req.InstrumentName, result[0].InstrumentName, "GetTickers should return the ticker of %s", tc.req.InstrumentName)
		})
	}

	_, err = newResponseServerExchange(t, `{"id":-1,"method":"public/get-tickers","code":0,"result":null}`).GetTickers(t.Context(), &TickersRequest{})
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetTickers should error for a null result")
	_, err = newUnavailableServerExchange(t).GetTickers(t.Context(), &TickersRequest{})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetTickers should return a request failure")
}

func TestGetValuations(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC)
	_, err := e.GetValuations(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetValuations must refuse a nil request")
	_, err = e.GetValuations(t.Context(), &ValuationsRequest{ValuationType: ValuationTypeIndexPrice})
	require.ErrorIs(t, err, errInstrumentNameRequired, "GetValuations must refuse a request without an instrument name")
	_, err = e.GetValuations(t.Context(), &ValuationsRequest{InstrumentName: "BTCUSD-INDEX"})
	require.ErrorIs(t, err, errValuationTypeRequired, "GetValuations must refuse a request without a valuation type")
	_, err = e.GetValuations(t.Context(), &ValuationsRequest{InstrumentName: "BTCUSD-PERP", ValuationType: ValuationTypeFundingHistory, StartTime: start.Add(time.Hour), EndTime: start})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetValuations must refuse a start after the end")
	_, err = e.GetValuations(t.Context(), &ValuationsRequest{InstrumentName: "BTCUSD-PERP", ValuationType: ValuationTypeFundingHistory, StartTime: time.UnixMilli(-1)})
	require.ErrorIs(t, err, common.ErrTimeBeforeUnixEpoch, "GetValuations must refuse a time before the Unix epoch")

	// The cases run in order before the GetValuations calls below, so each also checks that a call keeps
	// nothing from the last
	for _, tc := range []struct {
		req *ValuationsRequest
		exp *ValuationsResponse
	}{
		{
			req: &ValuationsRequest{InstrumentName: "BTCUSD-INDEX", ValuationType: ValuationTypeIndexPrice, Count: 3},
			exp: &ValuationsResponse{
				InstrumentName: "BTCUSD-INDEX",
				Data: []Valuation{
					{Value: 80799, Timestamp: types.Time(time.UnixMilli(1792893906000))},
					{Value: 80796.52, Timestamp: types.Time(time.UnixMilli(1792893886000))},
					{Value: 80796.52, Timestamp: types.Time(time.UnixMilli(1792893885000))},
				},
			},
		},
		{
			req: &ValuationsRequest{InstrumentName: "BTC_USD", ValuationType: ValuationTypeMarkPrice, Count: 2},
			exp: &ValuationsResponse{
				InstrumentName: "BTC_USD",
				Data: []Valuation{
					{Value: 80727.6, Timestamp: types.Time(time.UnixMilli(1792894626000))},
					{Value: 80744.33, Timestamp: types.Time(time.UnixMilli(1792894605000))},
				},
			},
		},
		{
			req: &ValuationsRequest{InstrumentName: "BTCUSD-PERP", ValuationType: ValuationTypeFundingHistory, Count: 3, StartTime: start, EndTime: start.Add(3 * time.Hour)},
			exp: &ValuationsResponse{
				InstrumentName: "BTCUSD-PERP",
				Data: []Valuation{
					{Value: 0.000008003, Timestamp: types.Time(time.UnixMilli(1792807200000))},
					{Value: 0.000008003, Timestamp: types.Time(time.UnixMilli(1792803600000))},
					{Value: 0.000007063, Timestamp: types.Time(time.UnixMilli(1792800000000))},
				},
			},
		},
	} {
		t.Run(tc.req.ValuationType, func(t *testing.T) {
			result, err := e.GetValuations(t.Context(), tc.req)
			require.NoErrorf(t, err, "GetValuations must not error for %s %s", tc.req.InstrumentName, tc.req.ValuationType)
			if mockTests {
				assert.Equalf(t, tc.exp, result, "GetValuations should decode every field for %s %s", tc.req.InstrumentName, tc.req.ValuationType)
			} else {
				assert.Lenf(t, result.Data, len(tc.exp.Data), "GetValuations should return the values requested for %s %s", tc.req.InstrumentName, tc.req.ValuationType)
			}
		})
	}

	ex := newQueryCheckExchange(t, "public/get-valuations", url.Values{"instrument_name": {"BTCUSD-PERP"}, "valuation_type": {ValuationTypeMarkPrice}}, `{"data":[],"instrument_name":"BTCUSD-PERP"}`)
	_, err = ex.GetValuations(t.Context(), &ValuationsRequest{InstrumentName: "BTCUSD-PERP", ValuationType: ValuationTypeMarkPrice})
	require.NoError(t, err, "GetValuations must not error without optional params")
	_, err = newResponseServerExchange(t, `{"id":-1,"method":"public/get-valuations","code":0,"result":null}`).GetValuations(t.Context(), &ValuationsRequest{InstrumentName: "BTCUSD-PERP", ValuationType: ValuationTypeMarkPrice})
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetValuations should error for a null result")
	_, err = newUnavailableServerExchange(t).GetValuations(t.Context(), &ValuationsRequest{InstrumentName: "BTCUSD-PERP", ValuationType: ValuationTypeMarkPrice})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetValuations should return a request failure")

	testEpochBoundSent(t, "public/get-valuations", time.Millisecond, url.Values{"instrument_name": {"BTCUSD-PERP"}, "valuation_type": {ValuationTypeMarkPrice}}, `{"data":[],"instrument_name":"BTCUSD-PERP"}`, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetValuations(ctx, &ValuationsRequest{InstrumentName: "BTCUSD-PERP", ValuationType: ValuationTypeMarkPrice, StartTime: start, EndTime: end})
		return err
	})
}

func TestGetExpiredSettlementPrice(t *testing.T) { //nolint:tparallel // the cases run in order before the later calls of the same function
	t.Parallel()
	_, err := e.GetExpiredSettlementPrice(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetExpiredSettlementPrice must refuse a nil request")
	_, err = e.GetExpiredSettlementPrice(t.Context(), &ExpiredSettlementPriceRequest{Page: 1})
	require.ErrorIs(t, err, errInstrumentTypeRequired, "GetExpiredSettlementPrice must refuse a request without an instrument type")

	// The cases run in order before the GetExpiredSettlementPrice calls below, so each also checks that a call keeps
	// nothing from the last
	for _, tc := range []struct {
		req *ExpiredSettlementPriceRequest
		exp []ExpiredSettlementPriceResponse
	}{
		{
			req: &ExpiredSettlementPriceRequest{InstrumentType: InstrumentTypeFuture},
			exp: []ExpiredSettlementPriceResponse{
				{InstrumentName: "ETHUSD-260925", ExpiryTime: types.Time(time.UnixMilli(1790323200000)), SettlementPrice: 2672.67, Timestamp: types.Time(time.UnixMilli(1790323199500))},
				{InstrumentName: "BTCUSD-260925", ExpiryTime: types.Time(time.UnixMilli(1790323200000)), SettlementPrice: 83934.3, Timestamp: types.Time(time.UnixMilli(1790323199500))},
			},
		},
		{
			req: &ExpiredSettlementPriceRequest{InstrumentType: InstrumentTypeFuture, Page: 2},
			exp: []ExpiredSettlementPriceResponse{
				{InstrumentName: "BTCUSD-260424", ExpiryTime: types.Time(time.UnixMilli(1777017600000)), SettlementPrice: 77732.1, Timestamp: types.Time(time.UnixMilli(1777017599500))},
				{InstrumentName: "ETHUSD-260424", ExpiryTime: types.Time(time.UnixMilli(1777017600000)), SettlementPrice: 2313.94, Timestamp: types.Time(time.UnixMilli(1777017599500))},
			},
		},
	} {
		t.Run("page "+strconv.FormatUint(tc.req.Page, 10), func(t *testing.T) {
			result, err := e.GetExpiredSettlementPrice(t.Context(), tc.req)
			require.NoErrorf(t, err, "GetExpiredSettlementPrice must not error for page %d", tc.req.Page)
			if mockTests {
				assert.Equalf(t, tc.exp, result, "GetExpiredSettlementPrice should decode every field for page %d", tc.req.Page)
			} else {
				assert.NotEmptyf(t, result, "GetExpiredSettlementPrice should return settlement prices for page %d", tc.req.Page)
			}
		})
	}

	_, err = newResponseServerExchange(t, `{"id":-1,"method":"public/get-expired-settlement-price","code":0,"result":null}`).GetExpiredSettlementPrice(t.Context(), &ExpiredSettlementPriceRequest{InstrumentType: InstrumentTypeFuture})
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetExpiredSettlementPrice should error for a null result")
	_, err = newUnavailableServerExchange(t).GetExpiredSettlementPrice(t.Context(), &ExpiredSettlementPriceRequest{InstrumentType: InstrumentTypeFuture})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetExpiredSettlementPrice should return a request failure")
}

func TestGetDepositInstruments(t *testing.T) {
	t.Parallel()
	result, err := e.GetDepositInstruments(t.Context())
	require.NoError(t, err, "GetDepositInstruments must not error")
	if mockTests {
		exp := []DepositInstrumentResponse{
			{
				Symbol:             "BTC",
				InstrumentType:     InstrumentTypeCurrency,
				DisplayName:        "BTC",
				BaseCurrency:       currency.BTC,
				QuoteCurrency:      currency.BTC,
				QuoteDecimals:      8,
				QuantityDecimals:   8,
				Haircut:            0.0625,
				CollateralEligible: true,
				PriceTickSize:      0.00000001,
				QuantityTickSize:   0.00000001,
				MaximumLeverage:    1,
				ConversionFee:      0.4,
			},
			{
				Symbol:           "SOL.staked-COLLATERAL",
				InstrumentType:   InstrumentTypeCollateral,
				DisplayName:      "SOL.staked-COLLATERAL",
				BaseCurrency:     currency.SOL,
				QuoteCurrency:    currency.SOL,
				QuoteDecimals:    8,
				QuantityDecimals: 8,
				PriceTickSize:    0.00000001,
				QuantityTickSize: 0.00000001,
				MaximumLeverage:  1,
				ConversionFee:    0.4,
				UnderlyingSymbol: "SOL.staked",
			},
			{
				Symbol:           "HYPE",
				InstrumentType:   InstrumentTypeCurrency,
				DisplayName:      "HYPE",
				BaseCurrency:     currency.HYPE,
				QuoteCurrency:    currency.HYPE,
				QuoteDecimals:    8,
				QuantityDecimals: 8,
				Haircut:          1,
				PriceTickSize:    0.00000001,
				QuantityTickSize: 0.00000001,
				MaximumLeverage:  1,
				ConversionFee:    0.4,
				ProductType:      ProductTypeDigitalCurrencies,
			},
		}
		assert.Equal(t, exp, result, "GetDepositInstruments should decode every field")
	} else {
		assert.NotEmpty(t, result, "GetDepositInstruments should return deposit instruments")
	}

	result, err = newResponseServerExchange(t, `{"id":-1,"method":"public/get-deposit-instruments","code":0,"result":null}`).GetDepositInstruments(t.Context())
	require.NoError(t, err, "GetDepositInstruments must not error for a null result")
	assert.Empty(t, result, "GetDepositInstruments should return no deposit instruments for a null result")
	_, err = newUnavailableServerExchange(t).GetDepositInstruments(t.Context())
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetDepositInstruments should return a request failure")
}

func TestGetInsurance(t *testing.T) {
	t.Parallel()
	start := time.Date(2026, 10, 24, 0, 0, 0, 0, time.UTC)
	_, err := e.GetInsurance(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetInsurance must refuse a nil request")
	_, err = e.GetInsurance(t.Context(), &InsuranceRequest{Count: 3})
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetInsurance must refuse a request without a currency")
	_, err = e.GetInsurance(t.Context(), &InsuranceRequest{Currency: currency.USD, StartTime: start.Add(time.Hour), EndTime: start})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetInsurance must refuse a start after the end")
	_, err = e.GetInsurance(t.Context(), &InsuranceRequest{Currency: currency.USD, EndTime: time.UnixMilli(-1)})
	require.ErrorIs(t, err, common.ErrTimeBeforeUnixEpoch, "GetInsurance must refuse a time before the Unix epoch")

	// The cases run in order before the GetInsurance calls below, so each also checks that a call keeps
	// nothing from the last
	for _, tc := range []struct {
		req *InsuranceRequest
		exp *InsuranceResponse
	}{
		{
			req: &InsuranceRequest{Currency: currency.USD, Count: 3, StartTime: start, EndTime: start.Add(3 * time.Hour)},
			exp: &InsuranceResponse{
				Currency: currency.USD,
				Data: []InsuranceFundBalance{
					{Balance: 7351059.39615527389065578, Timestamp: types.Time(time.UnixMilli(1792807200028))},
					{Balance: 7351060.35128467012890248, Timestamp: types.Time(time.UnixMilli(1792803600028))},
					{Balance: 7351060.35128467012890248, Timestamp: types.Time(time.UnixMilli(1792800001961))},
				},
			},
		},
		{
			// Crypto.com keeps no insurance fund in BTC, so it returns an empty list
			req: &InsuranceRequest{Currency: currency.BTC, Count: 3},
			exp: &InsuranceResponse{Currency: currency.BTC, Data: []InsuranceFundBalance{}},
		},
	} {
		t.Run(tc.req.Currency.String(), func(t *testing.T) {
			result, err := e.GetInsurance(t.Context(), tc.req)
			require.NoErrorf(t, err, "GetInsurance must not error for %s", tc.req.Currency)
			if mockTests {
				assert.Equalf(t, tc.exp, result, "GetInsurance should decode every field for %s", tc.req.Currency)
			} else {
				assert.Equalf(t, tc.req.Currency, result.Currency, "GetInsurance should return the fund of %s", tc.req.Currency)
			}
		})
	}

	ex := newQueryCheckExchange(t, "public/get-insurance", url.Values{"instrument_name": {"USD"}}, `{"data":[],"instrument_name":"USD"}`)
	_, err = ex.GetInsurance(t.Context(), &InsuranceRequest{Currency: currency.USD.Lower()})
	require.NoError(t, err, "GetInsurance must not error without optional params")
	_, err = newResponseServerExchange(t, `{"id":-1,"method":"public/get-insurance","code":0,"result":null}`).GetInsurance(t.Context(), &InsuranceRequest{Currency: currency.USD})
	assert.ErrorIs(t, err, common.ErrNoResponse, "GetInsurance should error for a null result")
	_, err = newUnavailableServerExchange(t).GetInsurance(t.Context(), &InsuranceRequest{Currency: currency.USD})
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetInsurance should return a request failure")

	testEpochBoundSent(t, "public/get-insurance", time.Millisecond, url.Values{"instrument_name": {"USD"}}, `{"data":[],"instrument_name":"USD"}`, func(ctx context.Context, ex *Exchange, start, end time.Time) error {
		_, err := ex.GetInsurance(ctx, &InsuranceRequest{Currency: currency.USD, StartTime: start, EndTime: end})
		return err
	})
}

// candlestickTimeframes are the candlestick timeframes Crypto.com documents, with their intervals
var candlestickTimeframes = []struct {
	interval  kline.Interval
	timeframe string
}{
	{kline.OneMin, "1m"},
	{kline.FiveMin, "5m"},
	{kline.FifteenMin, "15m"},
	{kline.ThirtyMin, "30m"},
	{kline.OneHour, "1h"},
	{kline.TwoHour, "2h"},
	{kline.FourHour, "4h"},
	{kline.TwelveHour, "12h"},
	{kline.OneDay, "1D"},
	{kline.SevenDay, "7D"},
	{kline.TwoWeek, "14D"},
	{kline.OneMonth, "1M"},
}

func TestIntervalToTimeframe(t *testing.T) {
	t.Parallel()
	// The cases run in order before the later calls of the same function, so each also checks that a call keeps
	// nothing from the last
	for _, tc := range candlestickTimeframes {
		t.Run(tc.interval.Short(), func(t *testing.T) {
			timeframe, err := intervalToTimeframe(tc.interval)
			require.NoErrorf(t, err, "intervalToTimeframe must not error for %s", tc.interval)
			assert.Equalf(t, tc.timeframe, timeframe, "intervalToTimeframe should name %s as Crypto.com does", tc.interval)
		})
	}
	// A parallel subtest waits for its parent to return, so these follow the cases above; Crypto.com also serves 6h
	// candles, which its docs leave out
	for _, interval := range []kline.Interval{0, kline.ThreeMin, kline.SixHour, kline.ThreeDay} {
		t.Run("unsupported "+interval.Short(), func(t *testing.T) {
			t.Parallel()
			_, err := intervalToTimeframe(interval)
			assert.ErrorIsf(t, err, kline.ErrUnsupportedInterval, "intervalToTimeframe should refuse %s", interval)
		})
	}
}

func TestOrderbookLevelUnmarshalJSON(t *testing.T) {
	t.Parallel()
	exp := OrderbookLevel{Price: 80694.94, Quantity: 0.03103, OrderCount: 3}
	for name, data := range map[string]string{
		"quoted numbers": `["80694.94","0.03103","3"]`,
		"bare numbers":   `[80694.94,0.03103,3]`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var level OrderbookLevel
			require.NoErrorf(t, json.Unmarshal([]byte(data), &level), "Unmarshal must not error for %s", data)
			assert.Equalf(t, exp, level, "Unmarshal should decode the price, quantity and number of orders of %s", data)
		})
	}
	for _, tc := range []struct {
		name, data, reason string
	}{
		{name: "an object", data: `{"price":"1"}`, reason: "malformed order book level"},
		{name: "two values", data: `["1","2"]`, reason: "2 values"},
		{name: "four values", data: `["1","2","3","4"]`, reason: "4 values"},
		{name: "a boolean price", data: `[true,"2","3"]`, reason: "price"},
		{name: "an object quantity", data: `["1",{},"3"]`, reason: "quantity"},
		{name: "a non-numeric number of orders", data: `["1","2","x"]`, reason: "number of orders"},
		{name: "a negative number of orders", data: `["1","2","-1"]`, reason: "number of orders"},
		{name: "a fractional number of orders", data: `["1","2","1.5"]`, reason: "number of orders"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var level OrderbookLevel
			err := level.UnmarshalJSON([]byte(tc.data))
			assert.ErrorIsf(t, err, errMalformedOrderbookLevel, "UnmarshalJSON should refuse %s", tc.data)
			assert.ErrorContainsf(t, err, tc.reason, "UnmarshalJSON should say why it refuses %s", tc.data)
		})
	}
}
