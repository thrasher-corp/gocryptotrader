package cryptodotcom

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"maps"
	"math"
	"net/url"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"
	"uuid"
	"weak"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/core"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/dispatch"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/order/limits"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/collateral"
	"github.com/thrasher-corp/gocryptotrader/exchanges/deposit"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fundingrate"
	"github.com/thrasher-corp/gocryptotrader/exchanges/futures"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/margin"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/protocol"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	"github.com/thrasher-corp/gocryptotrader/log"
	"github.com/thrasher-corp/gocryptotrader/portfolio/withdraw"
	"github.com/thrasher-corp/gocryptotrader/types"
	"github.com/thrasher-corp/gocryptotrader/types/decimal"
)

var (
	// testSpotPair, testPerpetualPair and testFuturesPair are the pairs of the recorded instruments, which hold no
	// other pair but SHIB_BTC@OEX_HK's, which no pair names
	testSpotPair      = currency.NewPairWithDelimiter("BTC", "USD", currency.UnderscoreDelimiter)
	testPerpetualPair = currency.NewPairWithDelimiter("BTCUSD", "PERP", currency.DashDelimiter)
	testFuturesPair   = currency.NewPairWithDelimiter("BTCUSD", "261030", currency.DashDelimiter)
	// testInstrumentPairs are each asset's pairs of the recorded instruments
	testInstrumentPairs = map[asset.Item]currency.Pairs{
		asset.Spot:          {testSpotPair},
		asset.Margin:        {testSpotPair},
		asset.PerpetualSwap: {testPerpetualPair},
		asset.Futures:       {testFuturesPair},
	}
	// testWindowStart is the start of the windows the history tests request, 2026-10-24T00:00:00Z, a day before the
	// recordings were made, so the live venue serves the same windows; it is local, as the times the code decodes are
	testWindowStart = time.UnixMilli(1792800000000)
)

// liveTradablePairs fetches each asset's tradable pairs once, for the live tests
var liveTradablePairs = sync.OnceValues(func() (map[asset.Item]currency.Pairs, error) {
	pairs := make(map[asset.Item]currency.Pairs)
	for _, a := range e.GetAssetTypes(false) {
		p, err := e.FetchTradablePairs(context.Background(), a)
		if err != nil {
			return nil, err
		}
		pairs[a] = p
	}
	return pairs, nil
})

// testPair returns the pair a test of an asset uses: the recorded instruments' in mock mode, and live the asset's first
// enabled pair Crypto.com still trades, else, as the dated futures contract the recordings hold expires, the asset's
// first BTC pair, else its first pair
func testPair(t *testing.T, a asset.Item) currency.Pair {
	t.Helper()
	if mockTests {
		return testInstrumentPairs[a][0]
	}
	pairs, err := liveTradablePairs()
	require.NoError(t, err, "FetchTradablePairs must not error")
	require.NotEmptyf(t, pairs[a], "Crypto.com must trade %s pairs", a)
	enabled, err := e.GetEnabledPairs(a)
	require.NoErrorf(t, err, "GetEnabledPairs must not error for %s", a)
	for _, p := range enabled {
		if pairs[a].Contains(p, true) {
			return p
		}
	}
	for _, p := range pairs[a] {
		if p.Base.String() == "BTC" || p.Base.String() == "BTCUSD" {
			return p
		}
	}
	return pairs[a][0]
}

// numberDecimal returns a number's decimal as the code takes it from a types.Number, which decimals built otherwise
// may not equal in form
func numberDecimal(f float64) decimal.Decimal {
	return types.Number(f).Decimal()
}

func TestFetchTradablePairs(t *testing.T) { //nolint:tparallel // the cases share e and run in order
	t.Parallel()
	_, err := e.FetchTradablePairs(t.Context(), asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported, "FetchTradablePairs must refuse an unsupported asset")
	// The cases share e, so they send it their requests in order
	for _, a := range e.GetAssetTypes(false) {
		t.Run(a.String(), func(t *testing.T) {
			pairs, err := e.FetchTradablePairs(t.Context(), a)
			require.NoErrorf(t, err, "FetchTradablePairs must not error for %s", a)
			if mockTests {
				assert.Equalf(t, testInstrumentPairs[a], pairs, "FetchTradablePairs should return the pairs of the tradable %s instruments", a)
			} else {
				assert.NotEmptyf(t, pairs, "FetchTradablePairs should return %s pairs", a)
			}
		})
	}
}

func TestUpdateTradablePairs(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	require.NoError(t, ex.UpdateTradablePairs(t.Context()), "UpdateTradablePairs must not error")
	for _, a := range ex.GetAssetTypes(false) {
		pairs, err := ex.GetAvailablePairs(a)
		require.NoErrorf(t, err, "GetAvailablePairs must not error for %s", a)
		if mockTests && !ex.HTTPRecording {
			assert.Equalf(t, testInstrumentPairs[a].Strings(), pairs.Strings(), "UpdateTradablePairs should store the pairs of the tradable %s instruments", a)
		} else {
			assert.NotEmptyf(t, pairs, "UpdateTradablePairs should store %s pairs", a)
		}
	}
}

func TestTradablePairs(t *testing.T) { //nolint:tparallel // the cases share instruments in order, before the later call of the same function
	t.Parallel()
	instruments := []InstrumentResponse{
		{Symbol: "BTC_USD", InstrumentType: InstrumentTypeCurrencyPair, BaseCurrency: currency.BTC, QuoteCurrency: currency.USD, Tradable: true, MarginBuyEnabled: true},
		{Symbol: "ETH_USD", InstrumentType: InstrumentTypeCurrencyPair, BaseCurrency: currency.ETH, QuoteCurrency: currency.USD, Tradable: true},
		{Symbol: "XRP_USD", InstrumentType: InstrumentTypeCurrencyPair, BaseCurrency: currency.XRP, QuoteCurrency: currency.USD, MarginSellEnabled: true},
		{Symbol: "SHIB_BTC@OEX_HK", InstrumentType: InstrumentTypeCurrencyPair, BaseCurrency: currency.SHIB, QuoteCurrency: currency.BTC, Tradable: true, MarginBuyEnabled: true},
		{Symbol: "BTCUSD-PERP", InstrumentType: InstrumentTypePerpetualSwap, BaseCurrency: currency.BTC, QuoteCurrency: currency.USD, Tradable: true},
		{Symbol: "BTCUSD-261030", InstrumentType: InstrumentTypeFuture, BaseCurrency: currency.BTC, QuoteCurrency: currency.USD, Tradable: true},
	}
	// The cases share instruments in order, before the malformed name below, so each also checks that a call keeps
	// nothing from the last
	for a, exp := range map[asset.Item]currency.Pairs{
		asset.Spot:          {testSpotPair, currency.NewPairWithDelimiter("ETH", "USD", currency.UnderscoreDelimiter)},
		asset.Margin:        {testSpotPair},
		asset.PerpetualSwap: {testPerpetualPair},
		asset.Futures:       {testFuturesPair},
		asset.Options:       {},
	} {
		t.Run(a.String(), func(t *testing.T) {
			pairs, err := tradablePairs(instruments, a)
			require.NoErrorf(t, err, "tradablePairs must not error for %s", a)
			assert.Equalf(t, exp, pairs, "tradablePairs should return the pairs of the tradable %s instruments a pair names", a)
		})
	}
	_, err := tradablePairs([]InstrumentResponse{{Symbol: "BTCUSDPERP", InstrumentType: InstrumentTypePerpetualSwap, Tradable: true}}, asset.PerpetualSwap)
	assert.ErrorIs(t, err, errMalformedInstrumentName, "tradablePairs should refuse a derivative named without a dash")
}

func TestPairFromInstrument(t *testing.T) { //nolint:tparallel // the cases run in order before the later calls of the same function
	t.Parallel()
	// The cases run in order before the later calls of the same function, so each also checks that a call keeps
	// nothing from the last
	for _, tc := range []struct {
		a    asset.Item
		name string
		exp  currency.Pair
	}{
		{a: asset.Spot, name: "BTC_USD", exp: testSpotPair},
		{a: asset.Margin, name: "BTC_USD", exp: testSpotPair},
		{a: asset.PerpetualSwap, name: "BTCUSD-PERP", exp: testPerpetualPair},
		{a: asset.Futures, name: "BTCUSD-261030", exp: testFuturesPair},
	} {
		t.Run(tc.a.String(), func(t *testing.T) {
			p, err := pairFromInstrument(tc.a, tc.name)
			require.NoErrorf(t, err, "pairFromInstrument must not error for %s %s", tc.a, tc.name)
			assert.Equalf(t, tc.exp, p, "pairFromInstrument should split %s at its last delimiter", tc.name)
		})
	}
	// The cases run in order before the later calls of the same function, so each also checks that a call keeps
	// nothing from the last
	for _, name := range []string{"BTCUSDPERP", "-PERP", "BTCUSD-"} {
		t.Run(name, func(t *testing.T) {
			_, err := pairFromInstrument(asset.PerpetualSwap, name)
			assert.ErrorIsf(t, err, errMalformedInstrumentName, "pairFromInstrument should refuse %q", name)
		})
	}
	_, err := pairFromInstrument(asset.Options, "BTC_USD")
	assert.ErrorIs(t, err, asset.ErrNotSupported, "pairFromInstrument should refuse an unsupported asset")
	_, err = e.instrumentName(asset.Spot, currency.EMPTYPAIR)
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "instrumentName should refuse an empty pair")
}

func TestOrderAsset(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		execInst []string
		exp      asset.Item
	}{
		{name: "BTC_USD", exp: asset.Spot},
		{name: "BTC_USD", execInst: []string{ExecutionInstructionPostOnly, ExecutionInstructionMarginOrder}, exp: asset.Margin},
		{name: "BTCUSD-PERP", execInst: []string{ExecutionInstructionIsolatedMargin}, exp: asset.PerpetualSwap},
		{name: "BTCUSD-261030", exp: asset.Futures},
	} {
		t.Run(tc.exp.String(), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, orderAsset(tc.name, tc.execInst), "orderAsset should place an order on %s with %v", tc.name, tc.execInst)
		})
	}
}

func TestUpdateOrderExecutionLimits(t *testing.T) { //nolint:tparallel // the cases share ex and run in order
	t.Parallel()
	ex := newTestExchange(t)
	require.ErrorIs(t, ex.UpdateOrderExecutionLimits(t.Context(), asset.Options), asset.ErrNotSupported, "UpdateOrderExecutionLimits must refuse an unsupported asset")
	// The cases share ex in order, so each also checks that an update keeps nothing from the last
	for _, a := range ex.GetAssetTypes(false) {
		t.Run(a.String(), func(t *testing.T) {
			require.NoErrorf(t, ex.UpdateOrderExecutionLimits(t.Context(), a), "UpdateOrderExecutionLimits must not error for %s", a)
			p := testPair(t, a)
			l, err := ex.GetOrderExecutionLimits(a, p)
			require.NoErrorf(t, err, "GetOrderExecutionLimits must not error for %s %s", a, p)
			if !mockTests || ex.HTTPRecording {
				assert.Positivef(t, l.PriceStepIncrementSize, "UpdateOrderExecutionLimits should load %s %s's price step", a, p)
				assert.Positivef(t, l.AmountStepIncrementSize, "UpdateOrderExecutionLimits should load %s %s's quantity step", a, p)
				return
			}
			exp := limits.MinMaxLevel{
				Key:                     key.NewExchangeAssetPair(ex.Name, a, p),
				PriceStepIncrementSize:  0.01,
				AmountStepIncrementSize: 0.00001,
				MinimumBaseAmount:       0.00001,
			}
			switch a {
			case asset.PerpetualSwap:
				exp.PriceStepIncrementSize, exp.AmountStepIncrementSize, exp.MinimumBaseAmount = 0.1, 0.0001, 0.0001
			case asset.Futures:
				exp.PriceStepIncrementSize, exp.AmountStepIncrementSize, exp.MinimumBaseAmount = 0.1, 0.0001, 0.0001
				exp.Expiry = time.UnixMilli(1793347200000)
			}
			assert.NotZerof(t, l.UpdatedAt, "UpdateOrderExecutionLimits should time %s %s's limits", a, p)
			l.UpdatedAt = time.Time{}
			assert.Equalf(t, exp, l, "UpdateOrderExecutionLimits should load %s %s's steps", a, p)
		})
	}
}

func TestUpdateTickers(t *testing.T) { //nolint:tparallel // the cases share ex and run in order before the checks of what they stored
	t.Parallel()
	ex := newTestExchange(t)
	require.ErrorIs(t, ex.UpdateTickers(t.Context(), asset.Options), asset.ErrNotSupported, "UpdateTickers must refuse an unsupported asset")
	achUSD := currency.NewPairWithDelimiter("ACH", "USD", currency.UnderscoreDelimiter)
	shazPerpetual := currency.NewPairWithDelimiter("SHAZUSD", "PERP", currency.DashDelimiter)
	// The recorded tickers of every instrument hold ACH_USD's and SHAZUSD-PERP's, so those pairs are the ones enabled; live,
	// each asset's is one Crypto.com still trades, as it sends no ticker for a futures contract once that expires
	enabled := map[asset.Item]currency.Pair{asset.Spot: achUSD, asset.PerpetualSwap: shazPerpetual}
	if !mockTests {
		for _, a := range ex.GetAssetTypes(true) {
			enabled[a] = testPair(t, a)
		}
	}
	for a, p := range enabled {
		require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, currency.Pairs{p}, false), "StorePairs must store %s's available pair", a)
		require.NoErrorf(t, ex.CurrencyPairs.StorePairs(a, currency.Pairs{p}, true), "StorePairs must store %s's enabled pair", a)
	}
	// The cases share ex, whose stored tickers the checks below read, so they run in order before them
	for _, a := range ex.GetAssetTypes(true) {
		t.Run(a.String(), func(t *testing.T) {
			require.NoErrorf(t, ex.UpdateTickers(t.Context(), a), "UpdateTickers must not error for %s", a)
		})
	}
	if !mockTests {
		for _, a := range ex.GetAssetTypes(true) {
			pairs, err := ex.GetEnabledPairs(a)
			require.NoErrorf(t, err, "GetEnabledPairs must not error for %s", a)
			_, err = ticker.GetTicker(ex.Name, pairs[0], a)
			assert.NoErrorf(t, err, "UpdateTickers should store %s %s's ticker", a, pairs[0])
		}
		return
	}
	if ex.HTTPRecording {
		return
	}
	got, err := ticker.GetTicker(ex.Name, achUSD, asset.Spot)
	require.NoError(t, err, "UpdateTickers must store ACH_USD's ticker")
	exp := &ticker.Price{
		Last:                0.005159,
		High:                0.005229,
		Low:                 0.004969,
		Bid:                 0.005159,
		Ask:                 0.005179,
		BaseVolume:          479210,
		QuoteVolume:         2470.19,
		PercentChange24Hour: -0.79,
		Pair:                achUSD,
		ExchangeName:        ex.Name,
		AssetType:           asset.Spot,
		LastUpdated:         time.UnixMilli(1792893939837),
	}
	assert.Equal(t, exp, got, "UpdateTickers should store every field of a spot ticker, with its USD volume as the quote volume")
	got, err = ticker.GetTicker(ex.Name, shazPerpetual, asset.PerpetualSwap)
	require.NoError(t, err, "UpdateTickers must store SHAZUSD-PERP's ticker")
	exp = &ticker.Price{
		Last:                22.44,
		High:                23.09,
		Low:                 22.38,
		Bid:                 22.76,
		Ask:                 22.8,
		BaseVolume:          16.48,
		QuoteVolume:         371.92,
		PercentChange24Hour: -2.82,
		OpenInterest:        5.6,
		Pair:                shazPerpetual,
		ExchangeName:        ex.Name,
		AssetType:           asset.PerpetualSwap,
		LastUpdated:         time.UnixMilli(1792893900501),
	}
	assert.Equal(t, exp, got, "UpdateTickers should store every field of a perpetual swap's ticker")
}

func TestUpdateTicker(t *testing.T) { //nolint:tparallel // the cases share ex and run in order
	t.Parallel()
	ex := newTestExchange(t)
	_, err := ex.UpdateTicker(t.Context(), currency.EMPTYPAIR, asset.Spot)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "UpdateTicker must refuse an empty pair")
	// The cases share ex in order, so each also checks that an update keeps nothing from the last
	for _, a := range []asset.Item{asset.Spot, asset.Margin, asset.PerpetualSwap} {
		t.Run(a.String(), func(t *testing.T) {
			p := testPair(t, a)
			got, err := ex.UpdateTicker(t.Context(), p, a)
			require.NoErrorf(t, err, "UpdateTicker must not error for %s %s", a, p)
			if !mockTests || ex.HTTPRecording {
				assert.Positivef(t, got.Last, "UpdateTicker should return %s %s's last price", a, p)
				return
			}
			exp := &ticker.Price{
				Last:                80815.22,
				High:                81007.04,
				Low:                 79128.21,
				Bid:                 80816.57,
				Ask:                 80816.58,
				BaseVolume:          2201.6316,
				QuoteVolume:         176643650.4,
				PercentChange24Hour: -0.02,
				Pair:                p,
				ExchangeName:        ex.Name,
				AssetType:           a,
				LastUpdated:         time.UnixMilli(1792893939611),
			}
			if a == asset.PerpetualSwap {
				exp = &ticker.Price{
					Last:                80816.4,
					High:                81004.7,
					Low:                 79117.7,
					Bid:                 80818.1,
					Ask:                 80818.2,
					BaseVolume:          2497.9661,
					QuoteVolume:         200360781.94,
					PercentChange24Hour: -0.01,
					OpenInterest:        6180.2299,
					Pair:                p,
					ExchangeName:        ex.Name,
					AssetType:           a,
					LastUpdated:         time.UnixMilli(1792893941098),
				}
			}
			assert.Equalf(t, exp, got, "UpdateTicker should return every field of %s %s's ticker", a, p)
		})
	}
}

func TestTickerPrice(t *testing.T) {
	t.Parallel()
	ethBTC := currency.NewPairWithDelimiter("ETH", "BTC", currency.UnderscoreDelimiter)
	got := e.tickerPrice(&TickerResponse{InstrumentName: "ETH_BTC", LastPrice: 0.0325, Volume24Hour: 12, USDVolume24Hour: 31000}, asset.Spot, ethBTC)
	exp := &ticker.Price{Last: 0.0325, BaseVolume: 12, Pair: ethBTC, ExchangeName: e.Name, AssetType: asset.Spot}
	assert.Equal(t, exp, got, "tickerPrice should leave out the USD volume of a pair not quoted in USD")

	t.Run("every field of a pair quoted in USD", func(t *testing.T) {
		t.Parallel()
		updated := time.UnixMilli(1792836351902)
		resp := &TickerResponse{InstrumentName: "BTC_USD", High24Hour: 81000, Low24Hour: 79000, LastPrice: 80000, Volume24Hour: 12, USDVolume24Hour: 960000, PriceChange24Hour: -0.0078, BestBidPrice: 79999.5, BestAskPrice: 80000.5, OpenInterest: 5, Timestamp: types.Time(updated)}
		exp := &ticker.Price{Last: 80000, High: 81000, Low: 79000, Bid: 79999.5, Ask: 80000.5, BaseVolume: 12, QuoteVolume: 960000, PercentChange24Hour: -0.78, OpenInterest: 5, Pair: testSpotPair, ExchangeName: e.Name, AssetType: asset.Spot, LastUpdated: updated}
		assert.Equal(t, exp, e.tickerPrice(resp, asset.Spot, testSpotPair), "tickerPrice should map every field, the USD volume as a USD pair's quote volume")
	})
}

func TestPercentFromFraction(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		fraction types.Number
		exp      float64
	}{
		{-0.0078, -0.78},
		{-0.0156, -1.56},
		{0, 0},
		{0.0001, 0.01},
		{-1, -100},
	} {
		t.Run(strconv.FormatFloat(tc.fraction.Float64(), 'g', -1, 64), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, percentFromFraction(tc.fraction), "percentFromFraction should return %s as a percentage", tc.fraction)
		})
	}
}

func TestUpdateOrderbook(t *testing.T) { //nolint:tparallel // the cases share ex and run in order
	t.Parallel()
	ex := newTestExchange(t)
	_, err := ex.UpdateOrderbook(t.Context(), currency.EMPTYPAIR, asset.Spot)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "UpdateOrderbook must refuse an empty pair")
	// The cases share ex in order, before the call below, so each also checks that an update keeps nothing from the last
	for _, a := range []asset.Item{asset.Spot, asset.PerpetualSwap} {
		t.Run(a.String(), func(t *testing.T) {
			p := testPair(t, a)
			got, err := ex.UpdateOrderbook(t.Context(), p, a)
			require.NoErrorf(t, err, "UpdateOrderbook must not error for %s %s", a, p)
			if !mockTests || ex.HTTPRecording {
				assert.NotEmptyf(t, got.Bids, "UpdateOrderbook should return %s %s's bids", a, p)
				assert.NotEmptyf(t, got.Asks, "UpdateOrderbook should return %s %s's asks", a, p)
				return
			}
			exp := testOrderbooks[a]
			exp.Exchange, exp.Pair, exp.Asset, exp.ValidateOrderbook, exp.DeferToWebsocketWithin = ex.Name, p, a, ex.ValidateOrderbook, 10*time.Second
			assert.Equalf(t, &exp, got, "UpdateOrderbook should return %s %s's REST snapshot", a, p)
			stored, err := orderbook.Get(ex.Name, p, a)
			require.NoErrorf(t, err, "orderbook.Get must return %s %s's stored book", a, p)
			assert.NotZerof(t, stored.InsertedAt, "UpdateOrderbook should time when %s %s's book was stored", a, p)
			stored.InsertedAt = time.Time{}
			exp.DeferToWebsocketWithin = 0
			assert.Equalf(t, &exp, stored, "UpdateOrderbook should store %s %s's REST snapshot without a websocket book", a, p)
		})
	}

	empty := newResponseServerExchange(t, `{"id":1,"method":"public/get-book","code":0,"result":{"depth":150,"instrument_name":"BTC_USD","data":[]}}`)
	_, err = empty.UpdateOrderbook(t.Context(), testSpotPair, asset.Spot)
	assert.ErrorIs(t, err, orderbook.ErrOrderbookNotFound, "UpdateOrderbook should error for a response holding no book")
}

// testOrderbooks are the books recorded for each asset, as UpdateOrderbook stores them
var testOrderbooks = map[asset.Item]orderbook.Book{
	asset.Spot: {
		Bids: orderbook.Levels{
			{Price: 80848.56, Amount: 0.24979, OrderCount: 8},
			{Price: 80847.76, Amount: 0.15236, OrderCount: 2},
			{Price: 80847.75, Amount: 0.21313, OrderCount: 2},
		},
		Asks: orderbook.Levels{
			{Price: 80848.57, Amount: 1.0302, OrderCount: 12},
			{Price: 80849.33, Amount: 0.0025, OrderCount: 1},
			{Price: 80849.37, Amount: 0.18944, OrderCount: 1},
		},
		LastUpdated:  time.UnixMilli(1792899076792),
		RestSnapshot: true,
	},
	asset.PerpetualSwap: {
		Bids: orderbook.Levels{
			{Price: 80846.3, Amount: 0.1601, OrderCount: 5},
			{Price: 80846.2, Amount: 0.0012, OrderCount: 1},
			{Price: 80845.1, Amount: 0.03, OrderCount: 1},
		},
		Asks: orderbook.Levels{
			{Price: 80846.4, Amount: 0.0463, OrderCount: 6},
			{Price: 80847.4, Amount: 0.0876, OrderCount: 1},
			{Price: 80849.4, Amount: 0.0025, OrderCount: 1},
		},
		LastUpdated:  time.UnixMilli(1792899077501),
		RestSnapshot: true,
	},
}

// walletLockProbe records, each time the account store looks up the credentials it saves under, whether the wallet
// lock is held
type walletLockProbe struct {
	*Exchange
	lockHeld []bool
}

func (p *walletLockProbe) GetCredentials(ctx context.Context) (*accounts.Credentials, error) {
	held := !p.walletMu.TryLock()
	if !held {
		p.walletMu.Unlock()
	}
	p.lockHeld = append(p.lockHeld, held)
	return p.Exchange.GetCredentials(ctx)
}

func TestUpdateAccountBalances(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	_, err := ex.UpdateAccountBalances(t.Context(), asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported, "UpdateAccountBalances must refuse an unsupported asset")
	_, err = newUnavailableServerExchange(t).UpdateAccountBalances(t.Context(), asset.Spot)
	require.ErrorIs(t, err, request.ErrBadStatus, "UpdateAccountBalances must return the request's failure")
	older := newResponseServerExchange(t, `{"id":1,"code":0,"result":{"data":[{"position_balances":[{"instrument_name":"BTC","quantity":"1","update_timestamp_ms":1607063412000}]}]}}`)
	newer := accounts.NewSubAccount(asset.Spot, "")
	newer.Balances.Set(currency.BTC, accounts.Balance{Total: 2, Free: 2, UpdatedAt: time.UnixMilli(1607063412001)})
	require.NoError(t, older.Accounts.Save(t.Context(), accounts.SubAccounts{newer}, false), "Save must not error")
	refused, err := older.UpdateAccountBalances(t.Context(), asset.Margin)
	require.ErrorContains(t, err, "out of sequence", "UpdateAccountBalances must return the store's refusal of an older reply")
	assert.Nil(t, refused, "UpdateAccountBalances should return no wallet the store refused")

	t.Run("credentials refused before any request", func(t *testing.T) {
		t.Parallel()
		unauthenticated := newTestExchange(t)
		sharedtestvalues.SetTestCredentials(unauthenticated, &accounts.Credentials{})
		unauthenticated.SkipAuthCheck = false
		_, err := unauthenticated.UpdateAccountBalances(t.Context(), asset.Spot)
		assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "UpdateAccountBalances should refuse empty credentials")
		assert.True(t, walletUnlocked(unauthenticated), "UpdateAccountBalances should leave the wallet unlocked when it refuses the credentials")
	})
	t.Run("in-flight REST snapshot preserves newer websocket balances", func(t *testing.T) {
		t.Parallel()
		ctx := testServerContext(t)
		var exch *Exchange
		exch, received := newRoutesServerExchange(t, map[string]testRoute{
			"private/user-balance": func(string) (string, *APIError) {
				push := &websocketChannelPush{Data: []byte(`[{"position_balances":[{"instrument_name":"BTC","quantity":"2"},{"instrument_name":"ETH","quantity":"3"}]}]`)}
				_, err := callWithin(ctx, func() (any, error) { return nil, exch.wsHandleUserBalance(ctx, push) })
				assert.NoError(t, err, "the newer balance should be saved")
				return `{"data":[{"position_balances":[{"instrument_name":"BTC","quantity":"1"}]}]}`, nil
			},
		})
		got, err := exch.UpdateAccountBalances(ctx, asset.PerpetualSwap)
		require.NoError(t, err, "UpdateAccountBalances must return the stored wallet")
		require.Len(t, received(), 1, "the REST request must reach the server")
		require.Len(t, got, 1, "UpdateAccountBalances must return the one wallet")
		assert.Equal(t, asset.PerpetualSwap, got[0].AssetType, "the stored wallet should be labelled for the asset that asked")
		assert.Equal(t, 2.0, got[0].Balances[currency.BTC].Total, "the returned BTC balance should be the newer one")
		assert.Equal(t, 3.0, got[0].Balances[currency.ETH].Total, "the returned ETH balance should be the newer one")
		balances, err := exch.GetCachedCurrencyBalances(t.Context(), asset.Spot)
		require.NoError(t, err, "cached balances must be available")
		assert.Equal(t, 2.0, balances[currency.BTC].Total, "the newer BTC balance should survive")
		assert.Equal(t, 3.0, balances[currency.ETH].Total, "the newer ETH balance should survive")
	})
	t.Run("a push for other credentials leaves the snapshot to be saved", func(t *testing.T) {
		t.Parallel()
		ctx := testServerContext(t)
		var exch *Exchange
		exch, _ = newRoutesServerExchange(t, map[string]testRoute{
			"private/user-balance": func(string) (string, *APIError) {
				other := accounts.DeployCredentialsToContext(ctx, &accounts.Credentials{Key: "other-key", Secret: "other-secret"})
				push := &websocketChannelPush{Data: []byte(`[{"position_balances":[{"instrument_name":"ETH","quantity":"3"}]}]`)}
				_, err := callWithin(ctx, func() (any, error) { return nil, exch.wsHandleUserBalance(other, push) })
				assert.NoError(t, err, "the other credentials' balance should be saved")
				return `{"data":[{"position_balances":[{"instrument_name":"BTC","quantity":"1"}]}]}`, nil
			},
		})
		got, err := exch.UpdateAccountBalances(ctx, asset.Spot)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		require.Len(t, got, 1, "UpdateAccountBalances must return the one wallet")
		assert.Equal(t, 1.0, got[0].Balances[currency.BTC].Total, "the snapshot should be returned")
		balances, err := exch.GetCachedCurrencyBalances(t.Context(), asset.Spot)
		require.NoError(t, err, "cached balances must be available")
		assert.Equal(t, 1.0, balances[currency.BTC].Total, "the snapshot should be saved")
		assert.NotContains(t, balances, currency.ETH, "the other credentials' push should not reach this wallet")
	})
	t.Run("a push whose save fails still holds the snapshot back", func(t *testing.T) {
		t.Parallel()
		ctx := testServerContext(t)
		var exch *Exchange
		var pushes atomic.Int64
		exch, _ = newRoutesServerExchange(t, map[string]testRoute{
			"private/user-balance": func(string) (string, *APIError) {
				// A balance timed before the stored one fails the save, which still saves the balances beside it
				push := &websocketChannelPush{Data: []byte(`[{"position_balances":[{"instrument_name":"BTC","quantity":"5","update_timestamp_ms":1607063412000},{"instrument_name":"ETH","quantity":"3"}]}]`)}
				_, err := callWithin(ctx, func() (any, error) { return nil, exch.wsHandleUserBalance(ctx, push) })
				assert.ErrorContains(t, err, "out of sequence", "the push's older BTC balance should be refused")
				pushes.Add(1)
				return `{"data":[{"position_balances":[{"instrument_name":"BTC","quantity":"1"}]}]}`, nil
			},
		})
		stored := &websocketChannelPush{Data: []byte(`[{"position_balances":[{"instrument_name":"BTC","quantity":"2","update_timestamp_ms":1607063412001}]}]`)}
		require.NoError(t, exch.wsHandleUserBalance(t.Context(), stored), "the stored balance must be saved")
		_, err := exch.UpdateAccountBalances(ctx, asset.Spot)
		require.NoError(t, err, "UpdateAccountBalances must return the stored wallet")
		require.Equal(t, int64(1), pushes.Load(), "the push must arrive during the request")
		balances, err := exch.GetCachedCurrencyBalances(t.Context(), asset.Spot)
		require.NoError(t, err, "cached balances must be available")
		assert.Equal(t, 2.0, balances[currency.BTC].Total, "the stored BTC balance should survive")
		assert.Equal(t, 3.0, balances[currency.ETH].Total, "the ETH balance the failed save stored should survive")
	})
	t.Run("a snapshot whose save failed still holds an older one back", func(t *testing.T) {
		t.Parallel()
		ctx := testServerContext(t)
		var exch *Exchange
		var requests atomic.Int64
		exch, _ = newRoutesServerExchange(t, map[string]testRoute{
			"private/user-balance": func(string) (string, *APIError) {
				switch requests.Add(1) {
				case 1:
					_, err := callWithin(ctx, func() (accounts.SubAccounts, error) { return exch.UpdateAccountBalances(ctx, asset.Spot) })
					assert.ErrorContains(t, err, "out of sequence", "the newer snapshot's older BTC balance should be refused")
					return `{"data":[{"position_balances":[{"instrument_name":"BTC","quantity":"1"}]}]}`, nil
				default:
					// A balance timed before the stored one fails the save, which still saves the balances beside it
					return `{"data":[{"position_balances":[{"instrument_name":"BTC","quantity":"5","update_timestamp_ms":1607063412000},{"instrument_name":"ETH","quantity":"3"}]}]}`, nil
				}
			},
		})
		stored := &websocketChannelPush{Data: []byte(`[{"position_balances":[{"instrument_name":"BTC","quantity":"2","update_timestamp_ms":1607063412001}]}]`)}
		require.NoError(t, exch.wsHandleUserBalance(t.Context(), stored), "the stored balance must be saved")
		_, err := exch.UpdateAccountBalances(ctx, asset.Spot)
		require.NoError(t, err, "UpdateAccountBalances must return the stored wallet")
		require.Equal(t, int64(2), requests.Load(), "the newer snapshot must be requested during the older one")
		balances, err := exch.GetCachedCurrencyBalances(t.Context(), asset.Spot)
		require.NoError(t, err, "cached balances must be available")
		assert.Equal(t, 2.0, balances[currency.BTC].Total, "the stored BTC balance should survive")
		assert.Equal(t, 3.0, balances[currency.ETH].Total, "the ETH balance the failed save stored should survive")
	})
	t.Run("a snapshot requested later but read earlier is not saved over the one answered first", func(t *testing.T) {
		t.Parallel()
		ctx := testServerContext(t)
		earlierReached, laterRead, earlierSaved := make(chan struct{}), make(chan struct{}), make(chan struct{})
		var requests atomic.Int64
		exch, _ := newRoutesServerExchange(t, map[string]testRoute{
			"private/user-balance": func(string) (string, *APIError) {
				if requests.Add(1) == 1 {
					close(earlierReached)
					select {
					case <-laterRead:
					case <-ctx.Done():
					}
					return `{"data":[{"position_balances":[{"instrument_name":"BTC","quantity":"2"},{"instrument_name":"ETH","quantity":"3"}]}]}`, nil
				}
				close(laterRead)
				select {
				case <-earlierSaved:
				case <-ctx.Done():
				}
				return `{"data":[{"position_balances":[{"instrument_name":"BTC","quantity":"1"}]}]}`, nil
			},
		})
		earlierErr := make(chan error, 1)
		go func() {
			_, err := exch.UpdateAccountBalances(ctx, asset.Spot)
			earlierErr <- err
			close(earlierSaved)
		}()
		select {
		case <-earlierReached:
		case <-ctx.Done():
			require.FailNow(t, "the earlier snapshot must be requested")
		}
		got, err := callWithin(ctx, func() (accounts.SubAccounts, error) { return exch.UpdateAccountBalances(ctx, asset.Margin) })
		select {
		case err := <-earlierErr:
			require.NoError(t, err, "the snapshot answered first must be saved")
		case <-ctx.Done():
			require.FailNow(t, "the snapshot answered first must return")
		}
		require.NoError(t, err, "UpdateAccountBalances must return the stored wallet")
		require.Len(t, got, 1, "UpdateAccountBalances must return the one wallet")
		assert.Equal(t, asset.Margin, got[0].AssetType, "the stored wallet should be labelled for the asset that asked")
		assert.Equal(t, 2.0, got[0].Balances[currency.BTC].Total, "the stored BTC balance should be returned")
		assert.Equal(t, 3.0, got[0].Balances[currency.ETH].Total, "the stored ETH balance should be returned")
		balances, err := exch.GetCachedCurrencyBalances(t.Context(), asset.Spot)
		require.NoError(t, err, "cached balances must be available")
		assert.Equal(t, 2.0, balances[currency.BTC].Total, "the stored BTC balance should survive")
		assert.Equal(t, 3.0, balances[currency.ETH].Total, "the stored ETH balance should survive")
	})
	t.Run("a snapshot requested before a newer one completed is not saved over it", func(t *testing.T) {
		t.Parallel()
		// Every asset's snapshot saves the one wallet, so a newer one requested for any asset holds the older back
		for _, newer := range []asset.Item{asset.Spot, asset.Margin, asset.PerpetualSwap, asset.Futures} {
			t.Run(newer.String(), func(t *testing.T) {
				t.Parallel()
				ctx := testServerContext(t)
				var exch *Exchange
				var requests atomic.Int64
				exch, _ = newRoutesServerExchange(t, map[string]testRoute{
					"private/user-balance": func(string) (string, *APIError) {
						if requests.Add(1) == 1 {
							_, err := callWithin(ctx, func() (accounts.SubAccounts, error) { return exch.UpdateAccountBalances(ctx, newer) })
							assert.NoErrorf(t, err, "the newer snapshot requested for %s should be saved", newer)
							return `{"data":[{"position_balances":[{"instrument_name":"BTC","quantity":"1"}]}]}`, nil
						}
						return `{"data":[{"position_balances":[{"instrument_name":"ETH","quantity":"3"}]}]}`, nil
					},
				})
				got, err := exch.UpdateAccountBalances(ctx, asset.Spot)
				require.NoError(t, err, "UpdateAccountBalances must return the stored wallet")
				require.Len(t, got, 1, "UpdateAccountBalances must return the one wallet")
				assert.Equal(t, 3.0, got[0].Balances[currency.ETH].Total, "the newer snapshot should be returned")
				assert.NotContains(t, got[0].Balances, currency.BTC, "the older snapshot should not be returned")
				balances, err := exch.GetCachedCurrencyBalances(t.Context(), asset.Spot)
				require.NoError(t, err, "cached balances must be available")
				assert.Equal(t, 3.0, balances[currency.ETH].Total, "the newer snapshot should stay saved")
				assert.NotContains(t, balances, currency.BTC, "the older snapshot should not be saved")
			})
		}
	})
	t.Run("a snapshot holds the wallet lock while it is saved", func(t *testing.T) {
		t.Parallel()
		exch, _ := newRoutesServerExchange(t, map[string]testRoute{
			"private/user-balance": testResult(`{"data":[{"position_balances":[{"instrument_name":"BTC","quantity":"1"}]}]}`),
		})
		probe := &walletLockProbe{Exchange: exch}
		exch.Accounts = accounts.MustNewAccounts(probe)
		_, err := exch.UpdateAccountBalances(t.Context(), asset.Spot)
		require.NoError(t, err, "UpdateAccountBalances must save the snapshot")
		assert.Equal(t, []bool{true}, probe.lockHeld, "the wallet lock should be held while the snapshot is saved, so that no push is saved between its check and its save")
	})
	t.Run("snapshots and pushes count their saves under the wallet lock", func(t *testing.T) {
		t.Parallel()
		// Run under -race, which reports a count read or written without the lock. One round can miss a snapshot counting
		// its save once it has unlocked, so there are five, each on an exchange of its own as a test server takes at most
		// 100 requests
		push := userChannelPush(channelUserBalance, `[{"position_balances":[{"instrument_name":"BTC","quantity":"2"}]}]`)
		deadline := time.After(mockRequestTimeout)
		for range 5 {
			exch, _ := newRoutesServerExchange(t, map[string]testRoute{
				"private/user-balance": testResult(`{"data":[{"position_balances":[{"instrument_name":"BTC","quantity":"1"}]}]}`),
			})
			var wg sync.WaitGroup
			for i := range 8 {
				wg.Go(func() {
					for range 20 {
						if i%2 == 0 {
							_, err := exch.UpdateAccountBalances(t.Context(), asset.Spot)
							assert.NoError(t, err, "UpdateAccountBalances should not error")
						} else {
							assert.NoError(t, exch.wsHandleUserBalance(t.Context(), push), "wsHandleUserBalance should not error")
						}
					}
				})
			}
			done := make(chan struct{})
			go func() {
				wg.Wait()
				close(done)
			}()
			select {
			case <-done:
			case <-deadline:
				require.FailNow(t, "the snapshots and pushes must finish")
			}
		}
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
	// The cases share ex and its account store in order, so each also checks that an update keeps nothing from the last
	for _, a := range ex.GetAssetTypes(false) {
		t.Run(a.String(), func(t *testing.T) {
			got, err := ex.UpdateAccountBalances(t.Context(), a)
			require.NoErrorf(t, err, "UpdateAccountBalances must not error for %s", a)
			require.Lenf(t, got, 1, "UpdateAccountBalances must return the one account for %s", a)
			if !mockTests || ex.HTTPRecording {
				return
			}
			// Crypto.com does not time the balances, so saving them times them
			for c, b := range got[0].Balances {
				assert.NotZerof(t, b.UpdatedAt, "UpdateAccountBalances should time %s's %s balance", a, c)
				b.UpdatedAt = time.Time{}
				got[0].Balances[c] = b
			}
			exp := accounts.NewSubAccount(a, "")
			exp.Balances.Set(currency.CRO, accounts.Balance{Total: 24422.72427884, Hold: 22.72427884, Free: 24400})
			exp.Balances.Set(currency.USD, accounts.Balance{Total: 3113.50747209, Hold: 12.5, Free: 3101.00747209})
			assert.Equalf(t, accounts.SubAccounts{exp}, got, "UpdateAccountBalances should return each position balance for %s, its free quantity in decimal arithmetic", a)
		})
	}
	if !mockTests || ex.HTTPRecording {
		return
	}
	// The balances are saved as a snapshot, so a balance the response no longer holds is removed
	creds, err := ex.GetCredentials(t.Context())
	require.NoError(t, err, "GetCredentials must not error")
	// The cases each save a stale balance to the one wallet of ex and refresh it, so they run in order
	for _, a := range ex.GetAssetTypes(false) {
		t.Run("removes stale balance for "+a.String(), func(t *testing.T) {
			stale := accounts.NewSubAccount(asset.Spot, "")
			stale.Balances.Set(currency.BTC, accounts.Balance{Total: 1, Free: 1})
			require.NoErrorf(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{stale}, false), "Save must not error for %s", a)
			_, err := ex.UpdateAccountBalances(t.Context(), a)
			require.NoErrorf(t, err, "UpdateAccountBalances must not error for %s", a)
			stored, err := ex.Accounts.CurrencyBalances(creds, asset.Spot)
			require.NoErrorf(t, err, "CurrencyBalances must not error for %s", a)
			assert.NotContainsf(t, stored, currency.BTC, "UpdateAccountBalances should remove a %s balance the response no longer holds", a)
		})
	}
}

func TestUpdateAccountBalancesPublishesUnderSpot(t *testing.T) {
	// Not parallel: while a subscriber holds the global dispatcher open, every test's ticker and book publishes queue on it,
	// and a full queue returns them an error
	require.NoError(t, dispatch.EnsureRunning(dispatch.DefaultMaxWorkers, dispatch.DefaultJobsLimit), "dispatch.EnsureRunning must not error")
	ex := newResponseServerExchange(t, `{"id":1,"code":0,"result":{"data":[{"position_balances":[{"instrument_name":"BTC","quantity":"1"}]}]}}`)
	pipe, err := ex.SubscribeAccountBalances()
	require.NoError(t, err, "SubscribeAccountBalances must not error")
	t.Cleanup(func() { assert.NoError(t, pipe.Release(), "Release should not error") })
	got, err := ex.UpdateAccountBalances(t.Context(), asset.Margin)
	require.NoError(t, err, "UpdateAccountBalances must not error")
	require.Len(t, got, 1, "UpdateAccountBalances must return the one wallet")
	select {
	case published := <-pipe.Channel():
		wallet, ok := published.(*accounts.SubAccount)
		require.True(t, ok, "the store must publish a sub account")
		assert.Equal(t, asset.Spot, wallet.AssetType, "the store should publish the wallet under spot, whichever asset asks")
		assert.Equal(t, asset.Margin, got[0].AssetType, "UpdateAccountBalances should still label its copy for the asset that asked")
	case <-time.After(time.Minute):
		require.Fail(t, "the store must publish the wallet it saves")
	}
}

// TestAccountWallet holds every asset to the one wallet Crypto.com keeps: whichever asset refreshes it, each asset reads
// the wallet as the last refresh or push left it, and the store counts it once
func TestAccountWallet(t *testing.T) { //nolint:tparallel // the cases share ex and its one wallet and run in order
	t.Parallel()
	var refreshes atomic.Int64
	assets := asset.Items{asset.Spot, asset.Margin, asset.PerpetualSwap, asset.Futures}
	ex, _ := newRoutesServerExchange(t, map[string]testRoute{"private/user-balance": func(string) (string, *APIError) {
		switch n := refreshes.Add(1); {
		case n <= int64(len(assets)):
			return `{"data":[{"position_balances":[{"instrument_name":"BTC","quantity":"10","reserved_qty":"2"},{"instrument_name":"ETH","quantity":"3"}]}]}`, nil
		case n == int64(len(assets))+1:
			return `{"data":[{"position_balances":[{"instrument_name":"BTC","quantity":"5","reserved_qty":"1"}]}]}`, nil
		default:
			return `{"data":[{"position_balances":[]}]}`, nil
		}
	}})
	ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret, SubAccount: "sub-42"})
	requireWallet := func(step string, exp map[currency.Code]accounts.Balance) {
		t.Helper()
		for _, a := range append(assets, asset.All) {
			subAccts, err := ex.GetCachedSubAccounts(ctx, a)
			require.NoErrorf(t, err, "GetCachedSubAccounts must not error for %s %s", a, step)
			require.Lenf(t, subAccts, 1, "GetCachedSubAccounts must return the one wallet for %s %s", a, step)
			expAsset := a
			if a == asset.All {
				expAsset = asset.Spot
			}
			assert.Equalf(t, expAsset, subAccts[0].AssetType, "GetCachedSubAccounts should label the wallet for %s %s", a, step)
			currencies, err := ex.GetCachedCurrencyBalances(ctx, a)
			require.NoErrorf(t, err, "GetCachedCurrencyBalances must not error for %s %s", a, step)
			require.Lenf(t, subAccts[0].Balances, len(exp), "GetCachedSubAccounts must hold the wallet's currencies for %s %s", a, step)
			require.Lenf(t, currencies, len(exp), "GetCachedCurrencyBalances must hold the wallet's currencies for %s %s", a, step)
			for c, want := range exp {
				for name, got := range map[string]accounts.Balance{"GetCachedSubAccounts": subAccts[0].Balances[c], "GetCachedCurrencyBalances": currencies[c]} {
					assert.Equalf(t, want.Total, got.Total, "%s should hold %s's total for %s %s", name, c, a, step)
					assert.Equalf(t, want.Hold, got.Hold, "%s should hold %s's hold for %s %s", name, c, a, step)
					assert.Equalf(t, want.Free, got.Free, "%s should hold %s's free balance for %s %s", name, c, a, step)
				}
			}
		}
		stored, err := ex.Accounts.CurrencyBalances(nil, asset.All)
		require.NoErrorf(t, err, "CurrencyBalances must not error %s", step)
		require.Lenf(t, stored, len(exp), "the store must hold the wallet's currencies %s", step)
		for c, want := range exp {
			assert.Equalf(t, want.Total, stored[c].Total, "the store should count %s once %s", c, step)
		}
	}
	// The cases share ex and the route's count of refreshes, which the wallet checks below depend on, so they run in order
	for _, a := range assets {
		t.Run(a.String(), func(t *testing.T) {
			got, err := ex.UpdateAccountBalances(ctx, a)
			require.NoErrorf(t, err, "UpdateAccountBalances must not error for %s", a)
			require.Lenf(t, got, 1, "UpdateAccountBalances must return the one wallet for %s", a)
			assert.Equalf(t, a, got[0].AssetType, "UpdateAccountBalances should label the wallet for %s", a)
		})
	}
	requireWallet("after a refresh of each asset", map[currency.Code]accounts.Balance{
		currency.BTC: {Total: 10, Hold: 2, Free: 8},
		currency.ETH: {Total: 3, Free: 3},
	})
	require.NoError(t, ex.wsHandleUserBalance(ctx, &websocketChannelPush{Data: []byte(`[{"position_balances":[{"instrument_name":"BTC","quantity":"7","reserved_qty":"1"}]}]`)}), "wsHandleUserBalance must not error")
	requireWallet("after a push", map[currency.Code]accounts.Balance{
		currency.BTC: {Total: 7, Hold: 1, Free: 6},
		currency.ETH: {Total: 3, Free: 3},
	})
	_, err := ex.UpdateAccountBalances(ctx, asset.PerpetualSwap)
	require.NoError(t, err, "UpdateAccountBalances must not error")
	requireWallet("after a refresh that no longer holds a currency", map[currency.Code]accounts.Balance{
		currency.BTC: {Total: 5, Hold: 1, Free: 4},
	})
	require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Futures, false), "SetAssetEnabled must not error")
	requireWallet("with an asset disabled", map[currency.Code]accounts.Balance{
		currency.BTC: {Total: 5, Hold: 1, Free: 4},
	})

	_, err = ex.GetCachedSubAccounts(ctx, asset.Options)
	assert.ErrorIs(t, err, asset.ErrNotSupported, "GetCachedSubAccounts should refuse an unsupported asset")
	_, err = ex.GetCachedCurrencyBalances(ctx, asset.Options)
	assert.ErrorIs(t, err, asset.ErrNotSupported, "GetCachedCurrencyBalances should refuse an unsupported asset")

	other := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: testAPIKey, Secret: testAPISecret, SubAccount: "sub-43"})
	_, err = ex.GetCachedSubAccounts(other, asset.Margin)
	assert.ErrorIs(t, err, accounts.ErrNoSubAccounts, "GetCachedSubAccounts should hold other credentials' wallet apart")
	_, err = ex.GetCachedCurrencyBalances(other, asset.Margin)
	assert.ErrorIs(t, err, accounts.ErrNoBalances, "GetCachedCurrencyBalances should hold other credentials' wallet apart")

	_, err = ex.UpdateAccountBalances(ctx, asset.Margin)
	require.NoError(t, err, "UpdateAccountBalances must not error for an empty wallet")
	emptied, err := ex.GetCachedSubAccounts(ctx, asset.Spot)
	require.NoError(t, err, "GetCachedSubAccounts must not error for an empty wallet")
	require.Len(t, emptied, 1, "GetCachedSubAccounts must return the one wallet when it is empty")
	assert.Empty(t, emptied[0].Balances, "GetCachedSubAccounts should hold nothing of a wallet refreshed empty")
	_, err = ex.GetCachedCurrencyBalances(ctx, asset.Spot)
	assert.ErrorIs(t, err, accounts.ErrNoBalances, "GetCachedCurrencyBalances should hold nothing of a wallet refreshed empty")
}

func TestBalanceSubAccount(t *testing.T) {
	t.Parallel()
	got := balanceSubAccount(asset.Margin, []UserBalanceResponse{{PositionBalances: []CollateralBalance{
		{InstrumentName: "USD", Quantity: preciseNumber("-120.5"), UpdateTime: types.Time(time.UnixMilli(1792894000000))},
		{InstrumentName: "BTC", Quantity: preciseNumber("0.5"), ReservedQuantity: preciseNumber("0.6")},
	}}})
	exp := accounts.NewSubAccount(asset.Margin, "")
	exp.Balances.Set(currency.USD, accounts.Balance{Total: -120.5, Borrowed: 120.5, UpdatedAt: time.UnixMilli(1792894000000)})
	exp.Balances.Set(currency.BTC, accounts.Balance{Total: 0.5, Hold: 0.6})
	assert.Equal(t, exp, got, "balanceSubAccount should hold a negative quantity as borrowed, and no free balance below zero")

	got = balanceSubAccount(asset.Spot, []UserBalanceResponse{{
		PositionBalances:  []CollateralBalance{{InstrumentName: "USD", Quantity: preciseNumber("100"), ReservedQuantity: preciseNumber("10")}},
		IsolatedPositions: []IsolatedPositionBalance{{IsolationID: "19848526", PositionBalances: []CollateralBalance{{InstrumentName: "USD", Quantity: preciseNumber("8.9632670590686")}}}},
	}})
	exp = accounts.NewSubAccount(asset.Spot, "")
	exp.Balances.Set(currency.USD, accounts.Balance{Total: 108.9632670590686, Hold: 18.9632670590686, Free: 90})
	assert.Equal(t, exp, got, "balanceSubAccount should add an isolated position's balance to the account's, as held")

	got = balanceSubAccount(asset.Spot, []UserBalanceResponse{
		{IsolatedPositions: []IsolatedPositionBalance{{IsolationID: "1", PositionBalances: []CollateralBalance{
			{InstrumentName: "ETH", Quantity: preciseNumber("0.2"), UpdateTime: types.Time(time.UnixMilli(1792894002000))},
			{InstrumentName: "XRP", Quantity: preciseNumber("-0.2")},
			{InstrumentName: "CRO", Quantity: preciseNumber("20")},
		}}}},
		{
			PositionBalances: []CollateralBalance{
				{InstrumentName: "ETH", Quantity: preciseNumber("0.4"), ReservedQuantity: preciseNumber("0.1"), UpdateTime: types.Time(time.UnixMilli(1792894000000))},
				{InstrumentName: "BTC", Quantity: preciseNumber("-0.5")},
				{InstrumentName: "XRP", Quantity: preciseNumber("-0.1")},
			},
			IsolatedPositions: []IsolatedPositionBalance{
				{IsolationID: "2", PositionBalances: []CollateralBalance{{InstrumentName: "ETH", Quantity: preciseNumber("0.3"), UpdateTime: types.Time(time.UnixMilli(1792894001000))}}},
				{IsolationID: "3", PositionBalances: []CollateralBalance{{InstrumentName: "BTC", Quantity: preciseNumber("0.2")}}},
			},
		},
	})
	exp = accounts.NewSubAccount(asset.Spot, "")
	exp.Balances.Set(currency.ETH, accounts.Balance{Total: 0.9, Hold: 0.6, Free: 0.3, UpdatedAt: time.UnixMilli(1792894002000)})
	exp.Balances.Set(currency.BTC, accounts.Balance{Total: -0.3, Hold: 0.2, Borrowed: 0.5})
	exp.Balances.Set(currency.XRP, accounts.Balance{Total: -0.3, Borrowed: 0.3})
	exp.Balances.Set(currency.CRO, accounts.Balance{Total: 20, Hold: 20})
	assert.Equal(t, exp, got, "balanceSubAccount should add every entry's isolated balances in decimal arithmetic, a negative one as borrowed, keeping the latest update time")

	// A currency's amounts are summed exactly before they are converted, so amounts that cancel leave no total
	got = balanceSubAccount(asset.Spot, []UserBalanceResponse{{
		PositionBalances: []CollateralBalance{
			{InstrumentName: "USD", Quantity: preciseNumber("10000")},
			{InstrumentName: "EUR", Quantity: preciseNumber("10008.9632670590686")},
		},
		IsolatedPositions: []IsolatedPositionBalance{
			{IsolationID: "1", PositionBalances: []CollateralBalance{{InstrumentName: "USD", Quantity: preciseNumber("8.9632670590686")}}},
			{IsolationID: "2", PositionBalances: []CollateralBalance{
				{InstrumentName: "USD", Quantity: preciseNumber("-10008.9632670590686")},
				{InstrumentName: "EUR", Quantity: preciseNumber("-10008.9632670590686")},
			}},
		},
	}})
	exp = accounts.NewSubAccount(asset.Spot, "")
	exp.Balances.Set(currency.USD, accounts.Balance{Hold: 8.9632670590686, Free: 10000, Borrowed: 10008.9632670590686})
	exp.Balances.Set(currency.EUR, accounts.Balance{Free: 10008.9632670590686, Borrowed: 10008.9632670590686})
	assert.Equal(t, exp, got, "balanceSubAccount should sum a currency's amounts exactly, leaving no total where they cancel")

	got = balanceSubAccount(asset.Spot, []UserBalanceResponse{{
		PositionBalances: []CollateralBalance{
			{InstrumentName: "USD", Quantity: preciseNumber("10000"), ReservedQuantity: preciseNumber("10000")},
			{InstrumentName: "EUR", Quantity: preciseNumber("-10000")},
		},
		IsolatedPositions: []IsolatedPositionBalance{
			{IsolationID: "1", PositionBalances: []CollateralBalance{
				{InstrumentName: "USD", Quantity: preciseNumber("8.9632670590686")},
				{InstrumentName: "EUR", Quantity: preciseNumber("-8.9632670590686")},
			}},
			{IsolationID: "2", PositionBalances: []CollateralBalance{
				{InstrumentName: "USD", Quantity: preciseNumber("0.003")},
				{InstrumentName: "EUR", Quantity: preciseNumber("-0.003")},
			}},
		},
	}})
	exp = accounts.NewSubAccount(asset.Spot, "")
	exp.Balances.Set(currency.USD, accounts.Balance{Total: 10008.9662670590686, Hold: 10008.9662670590686})
	exp.Balances.Set(currency.EUR, accounts.Balance{Total: -10008.9662670590686, Borrowed: 10008.9662670590686})
	assert.Equal(t, exp, got, "balanceSubAccount should sum a currency's held and borrowed amounts exactly")
}

func TestValidateAPICredentials(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
	assert.NoError(t, ex.ValidateAPICredentials(t.Context(), asset.Spot), "ValidateAPICredentials should not error")
}

// testWalletRoutes answer the deposit and withdrawal history requests GetAccountFundingHistory and GetWithdrawalsHistory
// send with the docs' examples, made consistent
var testWalletRoutes = map[string]testRoute{
	"private/get-deposit-history": testResult(`{"deposit_list":[
		{"currency":"XRP","fee":0.0,"create_time":1607063412000,"id":"2220","update_time":1607063460000,"amount":"100","address":"2NBqqD5GRJ8wHy1PYyCXTe9ke5226FhavBf?1234567890","status":"1","txid":"0x2ac9d2c3b6f9c4a14b0db94f77b4d44ec7d5d0a33a8cb4fe6e47f21e8ebb2f05"}]}`),
	"private/get-withdrawal-history": testResult(`{"withdrawal_list":[
		{"currency":"XRP","client_wid":"my_withdrawal_002","fee":1.0,"create_time":1607063412000,"id":"2220","update_time":1607063460000,"amount":100,"address":"2NBqqD5GRJ8wHy1PYyCXTe9ke5226FhavBf?1234567890","status":"5","txid":"0x2ac9d2c3b6f9c4a14b0db94f77b4d44ec7d5d0a33a8cb4fe6e47f21e8ebb2f06","network_id":null},
		{"currency":"BTC","client_wid":"my_withdrawal_003","fee":0.0004,"create_time":1607063500000,"id":"2221","update_time":1607063560000,"amount":0.5,"address":"2NBqqD5GRJ8wHy1PYyCXTe9ke5226FhavBf","status":"1","txid":"","network_id":"BTC"}]}`),
}

func TestGetAccountFundingHistory(t *testing.T) { //nolint:tparallel // the cases run in order before the GetAccountFundingHistory call after them
	t.Parallel()

	// The cases run in order, before the GetAccountFundingHistory call below
	for history, routes := range map[string]map[string]testRoute{
		"deposit":    {"private/get-deposit-history": testRefusedOnce(`{"deposit_list":[]}`), "private/get-withdrawal-history": testResult(`{"withdrawal_list":[]}`)},
		"withdrawal": {"private/get-deposit-history": testResult(`{"deposit_list":[]}`), "private/get-withdrawal-history": testRefusedOnce(`{"withdrawal_list":[]}`)},
	} {
		t.Run(history, func(t *testing.T) {
			refusing, _ := newRoutesServerExchange(t, routes)
			_, err := refusing.GetAccountFundingHistory(t.Context())
			var apiErr *APIError
			require.ErrorAsf(t, err, &apiErr, "GetAccountFundingHistory must return a refused %s history's error", history)
			assert.Equalf(t, int64(50001), apiErr.Code, "GetAccountFundingHistory should return Crypto.com's refusal of the %s history", history)
		})
	}
	ex := e
	var received func() []testRequest
	if mockTests {
		ex, received = newRoutesServerExchange(t, testWalletRoutes)
	}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	got, err := ex.GetAccountFundingHistory(t.Context())
	require.NoError(t, err, "GetAccountFundingHistory must not error")
	if !mockTests {
		return
	}
	exp := []exchange.FundingHistory{
		{
			ExchangeName:    ex.Name,
			Status:          "arrived",
			TransferID:      "2220",
			Timestamp:       time.UnixMilli(1607063412000),
			Currency:        "XRP",
			Amount:          100,
			TransferType:    "deposit",
			CryptoToAddress: "2NBqqD5GRJ8wHy1PYyCXTe9ke5226FhavBf",
			CryptoTxID:      "0x2ac9d2c3b6f9c4a14b0db94f77b4d44ec7d5d0a33a8cb4fe6e47f21e8ebb2f05",
		},
		{
			ExchangeName:    ex.Name,
			Status:          "completed",
			TransferID:      "2220",
			Timestamp:       time.UnixMilli(1607063412000),
			Currency:        "XRP",
			Amount:          100,
			Fee:             1,
			TransferType:    "withdrawal",
			CryptoToAddress: "2NBqqD5GRJ8wHy1PYyCXTe9ke5226FhavBf",
			CryptoTxID:      "0x2ac9d2c3b6f9c4a14b0db94f77b4d44ec7d5d0a33a8cb4fe6e47f21e8ebb2f06",
		},
		{
			ExchangeName:    ex.Name,
			Status:          "processing",
			TransferID:      "2221",
			Timestamp:       time.UnixMilli(1607063500000),
			Currency:        "BTC",
			Amount:          0.5,
			Fee:             0.0004,
			TransferType:    "withdrawal",
			CryptoToAddress: "2NBqqD5GRJ8wHy1PYyCXTe9ke5226FhavBf",
			CryptoChain:     "BTC",
		},
	}
	assert.Equal(t, exp, got, "GetAccountFundingHistory should return every deposit and withdrawal")
	expRequests := []testRequest{
		{Method: "private/get-deposit-history", Params: `{"page_size":"200"}`},
		{Method: "private/get-withdrawal-history", Params: `{"page_size":"200"}`},
	}
	assert.Equal(t, expRequests, received(), "GetAccountFundingHistory should request a full page of each history")
}

func TestGetWithdrawalsHistory(t *testing.T) {
	t.Parallel()
	_, err := newRefusingServerExchange(t).GetWithdrawalsHistory(t.Context(), currency.XRP, asset.Spot)
	require.ErrorIs(t, err, request.ErrBadStatus, "GetWithdrawalsHistory must return the request's failure")
	ex := e
	var received func() []testRequest
	if mockTests {
		ex, received = newRoutesServerExchange(t, testWalletRoutes)
	}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	got, err := ex.GetWithdrawalsHistory(t.Context(), currency.XRP, asset.Spot)
	require.NoError(t, err, "GetWithdrawalsHistory must not error")
	if !mockTests {
		return
	}
	exp := []exchange.WithdrawalHistory{
		{
			Status:          "completed",
			TransferID:      "2220",
			Timestamp:       time.UnixMilli(1607063412000),
			Currency:        "XRP",
			Amount:          100,
			Fee:             1,
			TransferType:    "withdrawal",
			CryptoToAddress: "2NBqqD5GRJ8wHy1PYyCXTe9ke5226FhavBf",
			CryptoTxID:      "0x2ac9d2c3b6f9c4a14b0db94f77b4d44ec7d5d0a33a8cb4fe6e47f21e8ebb2f06",
		},
		{
			Status:          "processing",
			TransferID:      "2221",
			Timestamp:       time.UnixMilli(1607063500000),
			Currency:        "BTC",
			Amount:          0.5,
			Fee:             0.0004,
			TransferType:    "withdrawal",
			CryptoToAddress: "2NBqqD5GRJ8wHy1PYyCXTe9ke5226FhavBf",
			CryptoChain:     "BTC",
		},
	}
	assert.Equal(t, exp, got, "GetWithdrawalsHistory should return every withdrawal")
	assert.Equal(t, []testRequest{{Method: "private/get-withdrawal-history", Params: `{"currency":"XRP","page_size":"200"}`}}, received(), "GetWithdrawalsHistory should request a full page of the currency's withdrawals")
}

func TestWithdrawalHistory(t *testing.T) {
	t.Parallel()
	expIDs := make([]string, maxWalletHistoryPageSize+1)
	fullPage := make([]string, maxWalletHistoryPageSize)
	for i := range expIDs {
		expIDs[i] = strconv.Itoa(2220 + i)
		if i < maxWalletHistoryPageSize {
			fullPage[i] = `{"id":` + expIDs[i] + `}`
		}
	}
	ex, received := newRoutesServerExchange(t, map[string]testRoute{"private/get-withdrawal-history": func(params string) (string, *APIError) {
		if strings.Contains(params, `"page":"1"`) {
			return `{"withdrawal_list":[{"id":"` + expIDs[maxWalletHistoryPageSize] + `"}]}`, nil
		}
		return `{"withdrawal_list":[` + strings.Join(fullPage, ",") + `]}`, nil
	}})
	got, err := ex.withdrawalHistory(t.Context(), currency.XRP)
	require.NoError(t, err, "withdrawalHistory must not error")
	gotIDs := make([]string, len(got))
	for i := range got {
		gotIDs[i] = string(got[i].ID)
	}
	assert.Equal(t, expIDs, gotIDs, "withdrawalHistory should return every page's withdrawals, whichever way each sends its ID")
	assert.Equal(t, []testRequest{
		{Method: "private/get-withdrawal-history", Params: `{"currency":"XRP","page_size":"200"}`},
		{Method: "private/get-withdrawal-history", Params: `{"currency":"XRP","page_size":"200","page":"1"}`},
	}, received(), "withdrawalHistory should request the currency's withdrawals a full page at a time")

	_, err = newRefusingServerExchange(t).withdrawalHistory(t.Context(), currency.XRP)
	assert.ErrorIs(t, err, request.ErrBadStatus, "withdrawalHistory should return the request's failure")
}

func TestWalletRequestsUseContextCredentials(t *testing.T) {
	t.Parallel()
	ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "context-key", Secret: testAPISecret})
	for name, tc := range map[string]struct {
		call func(*Exchange) error
		keys []string
	}{
		"UpdateAccountBalances": {
			func(ex *Exchange) error { _, err := ex.UpdateAccountBalances(ctx, asset.Margin); return err },
			[]string{"context-key"},
		},
		"GetAccountFundingHistory": {
			func(ex *Exchange) error { _, err := ex.GetAccountFundingHistory(ctx); return err },
			[]string{"context-key", "context-key"},
		},
		"GetWithdrawalsHistory": {
			func(ex *Exchange) error {
				_, err := ex.GetWithdrawalsHistory(ctx, currency.XRP, asset.Spot)
				return err
			},
			[]string{"context-key"},
		},
		"withdrawalHistory": {
			func(ex *Exchange) error { _, err := ex.withdrawalHistory(ctx, currency.XRP); return err },
			[]string{"context-key"},
		},
		"WithdrawCryptocurrencyFunds": {
			func(ex *Exchange) error {
				_, err := ex.WithdrawCryptocurrencyFunds(ctx, &withdraw.Request{
					Exchange: ex.Name,
					Currency: currency.BTC,
					Amount:   1,
					Type:     withdraw.Crypto,
					Crypto:   withdraw.CryptoRequest{Address: "2NBqqD5GRJ8wHy1PYyCXTe9ke5226FhavBf"},
				})
				return err
			},
			[]string{"context-key"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex, keys := newAPIKeyRecorder(t, `{"id":1,"code":0,"result":{"data":[],"deposit_list":[],"withdrawal_list":[],"id":"2220"}}`)
			require.NoErrorf(t, tc.call(ex), "%s must not error", name)
			assert.Equalf(t, tc.keys, keys(), "%s should send each request with the context's credentials", name)
		})
	}
}

// testWalletRecord is a wallet history record, by its ID, with a detail a repeated record can differ in
type testWalletRecord struct {
	ID     string
	Status string
}

func TestPageWalletHistory(t *testing.T) {
	t.Parallel()
	ids := func(start, n int) []string {
		page := make([]string, n)
		for i := range page {
			page[i] = strconv.Itoa(start + i)
		}
		return page
	}
	t.Run("every page up to a short one", func(t *testing.T) {
		t.Parallel()
		var pages []uint64
		got, err := pageWalletHistory(t.Context(), func(_ context.Context, page uint64) ([]string, error) {
			pages = append(pages, page)
			require.LessOrEqual(t, len(pages), testServerRequestLimit, "pageWalletHistory must stop within the test server's request limit")
			if page == 0 {
				return ids(0, maxWalletHistoryPageSize), nil
			}
			return ids(maxWalletHistoryPageSize, 3), nil
		}, func(id *string) string { return *id })
		require.NoError(t, err, "pageWalletHistory must not error")
		assert.Equal(t, ids(0, maxWalletHistoryPageSize+3), got, "pageWalletHistory should return every page's records")
		assert.Equal(t, []uint64{0, 1}, pages, "pageWalletHistory should stop after a short page")
	})

	t.Run("a venue ignoring the page", func(t *testing.T) {
		t.Parallel()
		var pages []uint64
		got, err := pageWalletHistory(t.Context(), func(_ context.Context, page uint64) ([]string, error) {
			pages = append(pages, page)
			require.LessOrEqual(t, len(pages), testServerRequestLimit, "pageWalletHistory must stop within the test server's request limit")
			return ids(0, maxWalletHistoryPageSize), nil
		}, func(id *string) string { return *id })
		require.NoError(t, err, "pageWalletHistory must not error for a venue ignoring the page")
		assert.Equal(t, ids(0, maxWalletHistoryPageSize), got, "pageWalletHistory should return a repeated page's records once")
		assert.Equal(t, []uint64{0, 1}, pages, "pageWalletHistory should stop at a page holding nothing new")
	})

	t.Run("a record repeated on a later page or the same one", func(t *testing.T) {
		t.Parallel()
		first := make([]testWalletRecord, maxWalletHistoryPageSize)
		for i := range first {
			first[i] = testWalletRecord{ID: strconv.Itoa(i), Status: "first"}
		}
		var pages []uint64
		records, err := pageWalletHistory(t.Context(), func(_ context.Context, page uint64) ([]testWalletRecord, error) {
			pages = append(pages, page)
			require.LessOrEqual(t, len(pages), testServerRequestLimit, "pageWalletHistory must stop within the test server's request limit")
			if page == 0 {
				return first, nil
			}
			return []testWalletRecord{{ID: "0", Status: "repeated"}, {ID: "new", Status: "first"}, {ID: "new", Status: "repeated"}}, nil
		}, func(r *testWalletRecord) string { return r.ID })
		require.NoError(t, err, "pageWalletHistory must not error for pages repeating a record")
		assert.Equal(t, append(slices.Clone(first), testWalletRecord{ID: "new", Status: "first"}), records, "pageWalletHistory should keep the first of a record repeated on a later page or the same one")
		assert.Equal(t, []uint64{0, 1}, pages, "pageWalletHistory should stop after the short page")
	})

	t.Run("a full page holding one new record", func(t *testing.T) {
		t.Parallel()
		var pages []uint64
		got, err := pageWalletHistory(t.Context(), func(_ context.Context, page uint64) ([]string, error) {
			pages = append(pages, page)
			require.LessOrEqual(t, len(pages), testServerRequestLimit, "pageWalletHistory must stop within the test server's request limit")
			switch page {
			case 0:
				return ids(0, maxWalletHistoryPageSize), nil
			case 1:
				// A full page holding one record the page before did not
				return ids(1, maxWalletHistoryPageSize), nil
			default:
				return ids(maxWalletHistoryPageSize+1, 1), nil
			}
		}, func(id *string) string { return *id })
		require.NoError(t, err, "pageWalletHistory must not error for a full page holding one new record")
		assert.Equal(t, ids(0, maxWalletHistoryPageSize+2), got, "pageWalletHistory should go on past a full page holding one new record")
		assert.Equal(t, []uint64{0, 1, 2}, pages, "pageWalletHistory should stop at the short page, not at a full page holding one new record")
	})

	t.Run("a page's error", func(t *testing.T) {
		t.Parallel()
		var pages []uint64
		_, err := pageWalletHistory(t.Context(), func(_ context.Context, page uint64) ([]string, error) {
			pages = append(pages, page)
			require.LessOrEqual(t, len(pages), testServerRequestLimit, "pageWalletHistory must stop within the test server's request limit")
			return nil, errInvalidCount
		}, func(id *string) string { return *id })
		assert.ErrorIs(t, err, errInvalidCount, "pageWalletHistory should return a page's error")
		assert.Equal(t, []uint64{0}, pages, "pageWalletHistory should stop at a page's error")
	})
}

func TestTransferStatus(t *testing.T) {
	t.Parallel()
	for status, exp := range map[string]string{
		DepositStatusNotArrived: "not arrived",
		DepositStatusArrived:    "arrived",
		DepositStatusFailed:     "failed",
		DepositStatusPending:    "pending",
		"9":                     "9",
	} {
		t.Run("deposit status "+status, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, depositStatus(status), "depositStatus should describe status %s", status)
		})
	}
	for status, exp := range map[string]string{
		WithdrawalStatusPending:           "pending",
		WithdrawalStatusProcessing:        "processing",
		WithdrawalStatusRejected:          "rejected",
		WithdrawalStatusPaymentInProgress: "payment in progress",
		WithdrawalStatusPaymentFailed:     "payment failed",
		WithdrawalStatusCompleted:         "completed",
		WithdrawalStatusCancelled:         "cancelled",
		"9":                               "9",
	} {
		t.Run("withdrawal status "+status, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, withdrawalStatus(status), "withdrawalStatus should describe status %s", status)
		})
	}
	assert.Equal(t, currency.BTC, withdrawalCurrency(&WithdrawalResponse{Symbol: currency.BTC}), "withdrawalCurrency should fall back to the symbol create-withdrawal's example names")
}

func TestSplitAddressTag(t *testing.T) {
	t.Parallel()
	for in, exp := range map[string][2]string{
		"2NBqqD5GRJ8wHy1PYyCXTe9ke5226FhavBf?1234567890": {"2NBqqD5GRJ8wHy1PYyCXTe9ke5226FhavBf", "1234567890"},
		"2NBqqD5GRJ8wHy1PYyCXTe9ke5226FhavBf":            {"2NBqqD5GRJ8wHy1PYyCXTe9ke5226FhavBf", ""},
	} {
		t.Run(in, func(t *testing.T) {
			t.Parallel()
			address, tag := splitAddressTag(in)
			assert.Equalf(t, exp, [2]string{address, tag}, "splitAddressTag should split %s", in)
		})
	}
}

func TestGetRecentTrades(t *testing.T) {
	t.Parallel()
	_, err := e.GetRecentTrades(t.Context(), currency.EMPTYPAIR, asset.Spot)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetRecentTrades must refuse an empty pair")
	p := testPair(t, asset.Spot)
	got, err := e.GetRecentTrades(t.Context(), p, asset.Spot)
	require.NoError(t, err, "GetRecentTrades must not error")
	if !mockTests {
		assert.NotEmpty(t, got, "GetRecentTrades should return trades")
		return
	}
	exp := []trade.Data{
		{TID: "1792899071637623911", Exchange: e.Name, CurrencyPair: p, AssetType: asset.Spot, Side: order.Sell, Price: 80849.37, Amount: 0.00002, Timestamp: time.Unix(0, 1792899071637623911)},
		{TID: "1792899071550749165", Exchange: e.Name, CurrencyPair: p, AssetType: asset.Spot, Side: order.Sell, Price: 80850.58, Amount: 0.03092, Timestamp: time.Unix(0, 1792899071550749165)},
		{TID: "1792899071545150829", Exchange: e.Name, CurrencyPair: p, AssetType: asset.Spot, Side: order.Sell, Price: 80850.58, Amount: 0.00002, Timestamp: time.Unix(0, 1792899071545150827)},
	}
	assert.Equal(t, exp, got, "GetRecentTrades should return every field of the latest trades, timed to the nanosecond")
}

func TestGetHistoricTrades(t *testing.T) {
	t.Parallel()
	t.Run("requests seven days at a time", func(t *testing.T) {
		t.Parallel()
		ex, received := newRoutesServerExchange(t, map[string]testRoute{"public/get-trades": testResult(`{"data":[]}`)})
		start := testWindowStart.Add(-8 * 24 * time.Hour)
		_, err := ex.GetHistoricTrades(t.Context(), testSpotPair, asset.Spot, start, testWindowStart)
		require.NoError(t, err, "GetHistoricTrades must not error")
		ns := func(t time.Time) string { return strconv.FormatInt(t.UnixNano(), 10) }
		split := testWindowStart.Add(-tradesHistoryWindow)
		exp := []testRequest{
			{Method: "public/get-trades", Params: "count=150&end_ts=" + ns(testWindowStart) + "&instrument_name=BTC_USD&start_ts=" + ns(split)},
			{Method: "public/get-trades", Params: "count=150&end_ts=" + ns(split) + "&instrument_name=BTC_USD&start_ts=" + ns(start)},
		}
		assert.Equal(t, exp, received(), "GetHistoricTrades should request seven days at a time from the end")
	})
	// Serial, as live it requests the trades through e, which the calls below share
	t.Run("returns the trades before a window's last seven days", func(t *testing.T) {
		// BTCUSD-260626 expired on 2026-06-26, so the window's last seven days hold only its last two trades, and the three
		// before them only a second request returns; the test server answers each request as Crypto.com answered it live
		p := currency.NewPairWithDelimiter("BTCUSD", "260626", currency.DashDelimiter)
		start, end := time.Date(2026, time.June, 24, 0, 0, 0, 0, time.UTC), time.Date(2026, time.July, 2, 0, 0, 0, 0, time.UTC)
		ex := e
		if mockTests {
			ns := func(at time.Time) string { return strconv.FormatInt(at.UnixNano(), 10) }
			split := end.Add(-tradesHistoryWindow)
			answers := map[string]string{
				"count=150&end_ts=" + ns(end) + "&instrument_name=BTCUSD-260626&start_ts=" + ns(split): `{"data":[
					{"d":"1782395584888467444","t":1782395584888,"tn":1782395584888467444,"q":"0.0049","p":"58695.0","s":"sell","i":"BTCUSD-260626","m":"4611686018428638301"},
					{"d":"1782395584888465806","t":1782395584888,"tn":1782395584888465806,"q":"0.0001","p":"59016.4","s":"sell","i":"BTCUSD-260626","m":"4611686018428638300"}]}`,
				"count=150&end_ts=" + ns(split) + "&instrument_name=BTCUSD-260626&start_ts=" + ns(start): `{"data":[
					{"d":"1782323279014412130","t":1782323279014,"tn":1782323279014412130,"q":"0.0001","p":"59091.0","s":"sell","i":"BTCUSD-260626","m":"4611686018428638299"},
					{"d":"1782309868179660268","t":1782309868179,"tn":1782309868179660268,"q":"0.0001","p":"61220.7","s":"sell","i":"BTCUSD-260626","m":"4611686018428638298"},
					{"d":"1782269951061082861","t":1782269951061,"tn":1782269951061082861,"q":"0.0002","p":"62584.4","s":"buy","i":"BTCUSD-260626","m":"4611686018428638297"}]}`,
			}
			ex, _ = newRoutesServerExchange(t, map[string]testRoute{"public/get-trades": func(params string) (string, *APIError) {
				answer, ok := answers[params]
				if !ok {
					return "", &APIError{Code: 40004, Message: "no answer recorded for " + params}
				}
				return answer, nil
			}})
		}
		got, err := ex.GetHistoricTrades(t.Context(), p, asset.Futures, start, end)
		require.NoError(t, err, "GetHistoricTrades must not error")
		exp := []trade.Data{
			{TID: "1782269951061082861", Exchange: ex.Name, CurrencyPair: p, AssetType: asset.Futures, Side: order.Buy, Price: 62584.4, Amount: 0.0002, Timestamp: time.Unix(0, 1782269951061082861)},
			{TID: "1782309868179660268", Exchange: ex.Name, CurrencyPair: p, AssetType: asset.Futures, Side: order.Sell, Price: 61220.7, Amount: 0.0001, Timestamp: time.Unix(0, 1782309868179660268)},
			{TID: "1782323279014412130", Exchange: ex.Name, CurrencyPair: p, AssetType: asset.Futures, Side: order.Sell, Price: 59091, Amount: 0.0001, Timestamp: time.Unix(0, 1782323279014412130)},
			{TID: "1782395584888465806", Exchange: ex.Name, CurrencyPair: p, AssetType: asset.Futures, Side: order.Sell, Price: 59016.4, Amount: 0.0001, Timestamp: time.Unix(0, 1782395584888465806)},
			{TID: "1782395584888467444", Exchange: ex.Name, CurrencyPair: p, AssetType: asset.Futures, Side: order.Sell, Price: 58695, Amount: 0.0049, Timestamp: time.Unix(0, 1782395584888467444)},
		}
		assert.Equal(t, exp, got, "GetHistoricTrades should return the trades before the window's last seven days with those in them, oldest first")
	})
	_, err := e.GetHistoricTrades(t.Context(), testSpotPair, asset.Spot, testWindowStart, testWindowStart)
	require.ErrorIs(t, err, common.ErrStartEqualsEnd, "GetHistoricTrades must refuse an empty window")
	_, err = e.GetHistoricTrades(t.Context(), currency.EMPTYPAIR, asset.Spot, testWindowStart, testWindowStart.Add(time.Minute))
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetHistoricTrades must refuse an empty pair")
	_, err = newUnavailableServerExchange(t).GetHistoricTrades(t.Context(), testSpotPair, asset.Spot, testWindowStart, testWindowStart.Add(time.Minute))
	require.ErrorIs(t, err, request.ErrBadStatus, "GetHistoricTrades must return the request's failure")
	unknownSide := newResponseServerExchange(t, `{"id":-1,"method":"public/get-trades","code":0,"result":{"data":[{"d":"1","t":1792800000001,"tn":1792800000001000000,"q":"0.1","p":"81097","s":"hold","i":"BTC_USD"}]}}`)
	_, err = unknownSide.GetHistoricTrades(t.Context(), testSpotPair, asset.Spot, testWindowStart, testWindowStart.Add(time.Minute))
	require.ErrorIs(t, err, order.ErrSideIsInvalid, "GetHistoricTrades must refuse a trade of an unknown side")
	p := testPair(t, asset.Spot)
	end := testWindowStart.Add(time.Second)
	got, err := e.GetHistoricTrades(mockRequestContext(t), p, asset.Spot, testWindowStart, end)
	require.NoError(t, err, "GetHistoricTrades must not error")
	for i := range got {
		assert.Falsef(t, got[i].Timestamp.Before(testWindowStart) || !got[i].Timestamp.Before(end), "GetHistoricTrades should only return trades in the window, not %s", got[i].Timestamp)
	}
	if !mockTests {
		return
	}
	exp := []trade.Data{
		// The two fills of one taker order share a time, and keep the venue's order
		{TID: "1792800000042959688", Exchange: e.Name, CurrencyPair: p, AssetType: asset.Spot, Side: order.Buy, Price: 81097, Amount: 0.00009, Timestamp: time.Unix(0, 1792800000042959687)},
		{TID: "1792800000042959687", Exchange: e.Name, CurrencyPair: p, AssetType: asset.Spot, Side: order.Buy, Price: 81097, Amount: 0.00003, Timestamp: time.Unix(0, 1792800000042959687)},
	}
	assert.Equal(t, exp, got, "GetHistoricTrades should return the window's trades, oldest first")
}

// testPagedRecord is a record a paged history returns, by its ID and time
type testPagedRecord struct {
	ID string
	At time.Time
}

// testPager returns a history pager over records, which it serves newest first, limit at a time, as a history request
// does, recording each window requested; a pager asking for more windows than the test server would answer fails the
// test there, so one that no longer stops ends its test rather than hanging it
func testPager(t *testing.T, records []testPagedRecord, limit int, windows *[][2]time.Time) *historyPager[testPagedRecord] {
	t.Helper()
	return &historyPager[testPagedRecord]{
		exchangeName: "test",
		limit:        limit,
		fetch: func(_ context.Context, start, end time.Time) ([]testPagedRecord, error) {
			*windows = append(*windows, [2]time.Time{start, end})
			require.LessOrEqual(t, len(*windows), testServerRequestLimit, "the pager must stop within the test server's request limit")
			var page []testPagedRecord
			for _, r := range records {
				if !r.At.Before(start) && r.At.Before(end) && len(page) < limit {
					page = append(page, r)
				}
			}
			return page, nil
		},
		record: func(r *testPagedRecord) (string, time.Time) { return r.ID, r.At },
	}
}

func TestHistoryPagerBackwards(t *testing.T) {
	// Not parallel, nor is its case of passed-over times, as that case captures the global log; it runs first, so the
	// calls below cannot log the pager's first warnings before its capture starts
	t.Run("warns of passed-over times", func(t *testing.T) {
		takeWarnings := captureWarnings(t)
		start := testWindowStart
		end := start.Add(time.Hour)
		at := func(minutes int) time.Time { return start.Add(time.Duration(minutes) * time.Minute) }
		warning := func(limit int, at time.Time) string {
			return "test history holds " + strconv.Itoa(limit) + " or more records at " + at.String() + ", which no request can page within, so any more are left out"
		}
		// The cases share the log capture in order, so each takes only the warnings it logged
		for _, tc := range []struct {
			name    string
			records []testPagedRecord
			limit   int
			exp     []string
		}{
			{"a time a page splits", []testPagedRecord{{"6", at(50)}, {"5", at(40)}, {"4", at(30)}, {"3", at(30)}, {"2", at(20)}}, 3, nil},
			{"a time holding more records than a page", []testPagedRecord{{"C", at(30)}, {"B", at(30)}, {"A", at(30)}, {"D", at(10)}}, 2, []string{warning(2, at(30))}},
			{"the window's last time holding more records than a page", []testPagedRecord{{"B", end.Add(-time.Nanosecond)}, {"A", end.Add(-time.Nanosecond)}, {"C", end.Add(-time.Nanosecond)}}, 2, []string{warning(2, end.Add(-time.Nanosecond))}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				var windows [][2]time.Time
				_, err := testPager(t, tc.records, tc.limit, &windows).backwards(t.Context(), start, end, make(common.Seen[string]))
				require.NoErrorf(t, err, "backwards must not error for %s", tc.name)
				assert.Equalf(t, tc.exp, takeWarnings(), "backwards should warn of each time it passes over for %s", tc.name)
			})
		}
	})

	start := testWindowStart
	end := start.Add(time.Hour)
	at := func(minutes int) time.Time { return start.Add(time.Duration(minutes) * time.Minute) }

	// Two records share a time a page splits, and one falls before the window
	records := []testPagedRecord{{"6", at(50)}, {"5", at(40)}, {"4", at(30)}, {"3", at(30)}, {"2", at(20)}, {"1", at(-10)}}
	var windows [][2]time.Time
	got, err := testPager(t, records, 3, &windows).backwards(t.Context(), start, end, make(common.Seen[string]))
	require.NoError(t, err, "backwards must not error")
	assert.Equal(t, records[:5], got, "backwards should return every record in the window once")
	expWindows := [][2]time.Time{{start, end}, {start, at(30).Add(time.Nanosecond)}, {start, at(20).Add(time.Nanosecond)}}
	assert.Equal(t, expWindows, windows, "backwards should end each page a nanosecond after the oldest record so far")

	// A full page sharing one time holds nothing new when requested again, so its time is passed over
	records = []testPagedRecord{{"C", at(30)}, {"B", at(30)}, {"A", at(30)}, {"D", at(10)}}
	windows = nil
	got, err = testPager(t, records, 2, &windows).backwards(t.Context(), start, end, make(common.Seen[string]))
	require.NoError(t, err, "backwards must not error for a time a page cannot page within")
	assert.Equal(t, []testPagedRecord{records[0], records[1], records[3]}, got, "backwards should pass over a time holding more records than a page")
	expWindows = [][2]time.Time{{start, end}, {start, at(30).Add(time.Nanosecond)}, {start, at(30)}}
	assert.Equal(t, expWindows, windows, "backwards should end the page after a page holding nothing new at its oldest time")

	// A full page sharing the last time of the window passes over it at once, as a page ending a nanosecond later is
	// the page itself
	records = []testPagedRecord{{"B", end.Add(-time.Nanosecond)}, {"A", end.Add(-time.Nanosecond)}, {"C", end.Add(-time.Nanosecond)}, {"D", at(10)}}
	windows = nil
	got, err = testPager(t, records, 2, &windows).backwards(t.Context(), start, end, make(common.Seen[string]))
	require.NoError(t, err, "backwards must not error for the window's last time holding a page of records")
	assert.Equal(t, []testPagedRecord{records[0], records[1], records[3]}, got, "backwards should pass over the window's last time holding more records than a page")
	assert.Equal(t, [][2]time.Time{{start, end}, {start, end.Add(-time.Nanosecond)}}, windows, "backwards should end the next page at the window's last time")

	// A full page holding nothing before the window's end, as a venue ignoring it returns, holds none of the window
	windows = nil
	pager := testPager(t, nil, 2, &windows)
	pager.fetch = func(_ context.Context, start, end time.Time) ([]testPagedRecord, error) {
		windows = append(windows, [2]time.Time{start, end})
		require.LessOrEqual(t, len(windows), testServerRequestLimit, "the pager must stop within the test server's request limit")
		if len(windows) > 2 {
			// A pager that does not stop would request the same window again without end
			return nil, errInvalidCount
		}
		return []testPagedRecord{{"Y", end.Add(time.Minute)}, {"X", end}}, nil
	}
	got, err = pager.backwards(t.Context(), start, end, make(common.Seen[string]))
	require.NoError(t, err, "backwards must not error for a page after the window")
	assert.Empty(t, got, "backwards should leave out records after the window")
	assert.Len(t, windows, 1, "backwards should stop at a page holding nothing before the window's end")

	// Records seen before, and records outside the window a venue returns, are left out
	pager = testPager(t, nil, 3, &windows)
	pager.fetch = func(_ context.Context, start, end time.Time) ([]testPagedRecord, error) {
		windows = append(windows, [2]time.Time{start, end})
		require.LessOrEqual(t, len(windows), testServerRequestLimit, "the pager must stop within the test server's request limit")
		return []testPagedRecord{{"7", at(45)}, {"6", at(44)}, {"5", at(40)}, {"0", at(34)}}, nil
	}
	seen := common.Seen[string]{"6": true}
	got, err = pager.backwards(t.Context(), at(35), at(45), seen)
	require.NoError(t, err, "backwards must not error for records seen before")
	assert.Equal(t, []testPagedRecord{{"5", at(40)}}, got, "backwards should leave out records seen before and outside the window")
	assert.Equal(t, common.Seen[string]{"6": true, "5": true}, seen, "backwards should add the records it returns to those seen")

	pager.fetch = func(_ context.Context, start, end time.Time) ([]testPagedRecord, error) {
		windows = append(windows, [2]time.Time{start, end})
		require.LessOrEqual(t, len(windows), testServerRequestLimit, "the pager must stop within the test server's request limit")
		return nil, errInvalidCount
	}
	_, err = pager.backwards(t.Context(), start, end, make(common.Seen[string]))
	assert.ErrorIs(t, err, errInvalidCount, "backwards should return a page's error")

	windows = nil
	pager.fetch = func(_ context.Context, start, end time.Time) ([]testPagedRecord, error) {
		windows = append(windows, [2]time.Time{start, end})
		require.LessOrEqual(t, len(windows), testServerRequestLimit, "the pager must stop within the test server's request limit")
		if len(windows) == 1 {
			return []testPagedRecord{{"C", at(50)}, {"B", at(40)}, {"A", at(30)}}, nil
		}
		return nil, errInvalidCount
	}
	got, err = pager.backwards(t.Context(), start, end, make(common.Seen[string]))
	assert.ErrorIs(t, err, errInvalidCount, "backwards should return the error of a page following a full one")
	assert.Nil(t, got, "backwards should return no records when a later page fails")
	assert.Len(t, windows, 2, "backwards should not request a failed page again")
}

// captureWarnings has the log hand the warnings logged to the function returned, which takes those logged since it was
// last called. The log hook and config are process-wide, so a test capturing them must not run in parallel, and cleanup
// returns both to the log package's defaults
func captureWarnings(t *testing.T) func() []string {
	t.Helper()
	var mu sync.Mutex
	var warnings []string
	require.NoError(t, log.SetGlobalLogConfig(log.GenDefaultSettings()), "SetGlobalLogConfig must not error")
	// Setting the logger up gives it the default config's headers, by which the hook tells warnings apart
	require.NoError(t, log.SetupGlobalLogger(t.Name(), false), "SetupGlobalLogger must not error")
	log.SetCustomLogHook(func(header, _ string, a ...any) bool {
		if header == "[WARN]" {
			mu.Lock()
			warnings = append(warnings, fmt.Sprint(a...))
			mu.Unlock()
		}
		return true
	})
	t.Cleanup(func() {
		log.SetCustomLogHook(nil)
		assert.NoError(t, log.SetGlobalLogConfig(&log.Config{}), "SetGlobalLogConfig should not error")
	})
	return func() []string {
		mu.Lock()
		defer mu.Unlock()
		taken := warnings
		warnings = nil
		return taken
	}
}

func TestHistoryPagerPage(t *testing.T) {
	t.Parallel()
	// A window in the past, as one ending later is cut short at the current time
	start := testWindowStart.Add(-3 * privateHistoryWindow)
	end := start.Add(2*privateHistoryWindow + time.Hour)
	var windows [][2]time.Time
	pager := testPager(t, nil, 100, &windows)
	pager.fetch = func(_ context.Context, start, end time.Time) ([]testPagedRecord, error) {
		windows = append(windows, [2]time.Time{start, end})
		require.LessOrEqual(t, len(windows), testServerRequestLimit, "the pager must stop within the test server's request limit")
		// Each span holds a record of its own and one shared with the others, which page returns once
		return []testPagedRecord{{ID: end.String(), At: end.Add(-time.Minute)}, {ID: "shared", At: start}}, nil
	}
	got, err := pager.page(t.Context(), start, end, privateHistoryWindow)
	require.NoError(t, err, "page must not error")
	expWindows := [][2]time.Time{
		{end.Add(-privateHistoryWindow), end},
		{end.Add(-2 * privateHistoryWindow), end.Add(-privateHistoryWindow)},
		{start, end.Add(-2 * privateHistoryWindow)},
	}
	assert.Equal(t, expWindows, windows, "page should request the window a span at a time from its end")
	exp := []testPagedRecord{
		{ID: end.String(), At: end.Add(-time.Minute)},
		{ID: "shared", At: end.Add(-privateHistoryWindow)},
		{ID: end.Add(-privateHistoryWindow).String(), At: end.Add(-privateHistoryWindow - time.Minute)},
		{ID: end.Add(-2 * privateHistoryWindow).String(), At: end.Add(-2*privateHistoryWindow - time.Minute)},
	}
	assert.Equal(t, exp, got, "page should return each record once")

	windows = nil
	_, err = pager.page(t.Context(), time.Now().Add(-time.Hour), time.Now().Add(time.Hour), privateHistoryWindow)
	require.NoError(t, err, "page must not error for a window ending after the current time")
	require.Len(t, windows, 1, "page must request a window ending after the current time once")
	assert.WithinDuration(t, time.Now(), windows[0][1], time.Minute, "page should end a window ending after the current time at it")

	windows = nil
	pager.fetch = func(_ context.Context, start, end time.Time) ([]testPagedRecord, error) {
		windows = append(windows, [2]time.Time{start, end})
		require.LessOrEqual(t, len(windows), testServerRequestLimit, "the pager must stop within the test server's request limit")
		if len(windows) == 1 {
			return []testPagedRecord{{ID: "1", At: end.Add(-time.Minute)}}, nil
		}
		return nil, errInvalidCount
	}
	got, err = pager.page(t.Context(), start, end, privateHistoryWindow)
	assert.ErrorIs(t, err, errInvalidCount, "page should return the error of a span following one that returned records")
	assert.Nil(t, got, "page should return no records when a later span fails")
	assert.Len(t, windows, 2, "page should not request a failed span again")
}

func TestGetHistoricCandles(t *testing.T) {
	t.Parallel()
	t.Run("current two weeks", func(t *testing.T) {
		t.Parallel()
		start, firstWeek, bothWeeks := currentTwoWeeksReplies()
		for _, tc := range []struct {
			name  string
			reply string
			err   error
		}{
			{name: "first week has a candle", reply: firstWeek, err: kline.ErrInsufficientCandleData},
			{name: "both weeks have a candle", reply: bothWeeks},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, _ := newRoutesServerExchange(t, map[string]testRoute{"public/get-candlestick": testResult(tc.reply)})
				item, err := ex.GetHistoricCandles(t.Context(), testSpotPair, asset.Spot, kline.TwoWeek, start, start.Add(kline.TwoWeek.Duration()))
				skipIfTwoWeeksEnded(t, start)
				if tc.err != nil {
					assert.ErrorIs(t, err, tc.err, "GetHistoricCandles should error with too few weeks for a two-week candle")
					assert.Nil(t, item, "GetHistoricCandles should return no candles")
					return
				}
				require.NoError(t, err, "GetHistoricCandles must not error")
				require.Len(t, item.Candles, 1, "GetHistoricCandles must return the current two weeks' candle")
				exp := kline.Candle{Time: time.UnixMilli(start.UnixMilli()), Open: 100, High: 104, Low: 98, Close: 103, Volume: 8, ValidationIssues: kline.PartialCandle}
				assert.Equal(t, exp, item.Candles[0], "GetHistoricCandles should return the two weeks' candle, marked partial")
			})
		}
	})
	p := testPair(t, asset.Spot)
	end := testWindowStart.Add(3 * time.Hour)
	got, err := e.GetHistoricCandles(t.Context(), p, asset.Spot, kline.OneHour, testWindowStart, end)
	require.NoError(t, err, "GetHistoricCandles must not error")
	if !mockTests {
		assert.NotEmpty(t, got.Candles, "GetHistoricCandles should return candles")
		return
	}
	exp := &kline.Item{
		Exchange: e.Name,
		Pair:     p,
		Asset:    asset.Spot,
		Interval: kline.OneHour,
		Candles: []kline.Candle{
			{Time: testWindowStart, Open: 81097, High: 81120.26, Low: 80508.11, Close: 80535.23, Volume: 202.44773},
			{Time: testWindowStart.Add(time.Hour), Open: 80533.86, High: 80886.45, Low: 80524.08, Close: 80837.08, Volume: 138.48729},
			{Time: testWindowStart.Add(2 * time.Hour), Open: 80837.08, High: 80907.2, Low: 80744, Close: 80905.17, Volume: 55.85107},
		},
	}
	assert.Equal(t, exp, got, "GetHistoricCandles should return the window's candles")
	_, err = e.GetHistoricCandles(t.Context(), p, asset.Spot, kline.OneMin, testWindowStart, testWindowStart.Add(301*time.Minute))
	assert.ErrorIs(t, err, kline.ErrRequestExceedsExchangeLimits, "GetHistoricCandles should refuse a window of more candles than one request returns")

	// Crypto.com's 14D candles open on alternate Mondays, a week from GoCryptoTrader's two-week boundaries, so two-week
	// candles are built from 7D ones; each timeframe is answered with the candles Crypto.com returned live on 2026-10-28
	recorded := map[string]string{
		"7D": `{"interval":"7D","instrument_name":"BTC_USD","data":[
			{"o":"84467.87","h":"87240.82","l":"82513.99","c":"86510.00","v":"24803.36193","t":1790553600000},
			{"o":"86510.02","h":"86992.01","l":"80320.41","c":"83687.77","v":"23733.03674","t":1791158400000},
			{"o":"83687.78","h":"84276.15","l":"79688.01","c":"82015.65","v":"26721.30058","t":1791763200000},
			{"o":"82014.96","h":"84889.90","l":"79128.21","c":"80054.34","v":"22655.15212","t":1792368000000}]}`,
		"14D": `{"interval":"14D","instrument_name":"BTC_USD","data":[
			{"o":"86510.02","h":"86992.01","l":"79688.01","c":"82015.65","v":"50454.33732","t":1791158400000},
			{"o":"82014.96","h":"84889.90","l":"79128.21","c":"80833.01","v":"29548.97771","t":1792368000000}]}`,
	}
	ex, received := newRoutesServerExchange(t, map[string]testRoute{
		"public/get-candlestick": func(params string) (string, *APIError) {
			query, err := url.ParseQuery(params)
			if err != nil {
				return "", &APIError{Code: 40001, Message: err.Error()}
			}
			return recorded[query.Get("timeframe")], nil
		},
	})
	start, end := time.UnixMilli(1790553600000), time.UnixMilli(1792972800000)
	got, err = ex.GetHistoricCandles(t.Context(), testSpotPair, asset.Spot, kline.TwoWeek, start, end)
	require.NoError(t, err, "GetHistoricCandles must not error for two-week candles")
	firstVolume, secondVolume := 24803.36193, 26721.30058
	exp = &kline.Item{
		Exchange: ex.Name,
		Pair:     testSpotPair,
		Asset:    asset.Spot,
		Interval: kline.TwoWeek,
		Candles: []kline.Candle{
			{Time: start, Open: 84467.87, High: 87240.82, Low: 80320.41, Close: 83687.77, Volume: firstVolume + 23733.03674},
			{Time: start.Add(kline.TwoWeek.Duration()), Open: 83687.78, High: 84889.9, Low: 79128.21, Close: 80054.34, Volume: secondVolume + 22655.15212},
		},
	}
	assert.Equal(t, exp, got, "GetHistoricCandles should build each two-week candle from two weekly ones")
	expRequests := []testRequest{{Method: "public/get-candlestick", Params: "count=300&end_ts=1792972799999&instrument_name=BTC_USD&start_ts=1790553600000&timeframe=7D"}}
	assert.Equal(t, expRequests, received(), "GetHistoricCandles should request weekly candles for two-week ones")
}

func TestGetHistoricCandlesExtended(t *testing.T) {
	t.Parallel()
	t.Run("current two weeks", func(t *testing.T) {
		t.Parallel()
		start, firstWeek, bothWeeks := currentTwoWeeksReplies()
		for _, tc := range []struct {
			name  string
			reply string
			err   error
		}{
			{name: "first week has a candle", reply: firstWeek, err: kline.ErrInsufficientCandleData},
			{name: "both weeks have a candle", reply: bothWeeks},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, _ := newRoutesServerExchange(t, map[string]testRoute{"public/get-candlestick": testResult(tc.reply)})
				item, err := ex.GetHistoricCandlesExtended(t.Context(), testSpotPair, asset.Spot, kline.TwoWeek, start, start.Add(kline.TwoWeek.Duration()))
				skipIfTwoWeeksEnded(t, start)
				if tc.err != nil {
					assert.ErrorIs(t, err, tc.err, "GetHistoricCandlesExtended should error with too few weeks for a two-week candle")
					assert.Nil(t, item, "GetHistoricCandlesExtended should return no candles")
					return
				}
				require.NoError(t, err, "GetHistoricCandlesExtended must not error")
				require.Len(t, item.Candles, 1, "GetHistoricCandlesExtended must return the current two weeks' candle")
				exp := kline.Candle{Time: time.UnixMilli(start.UnixMilli()), Open: 100, High: 104, Low: 98, Close: 103, Volume: 8, ValidationIssues: kline.PartialCandle}
				assert.Equal(t, exp, item.Candles[0], "GetHistoricCandlesExtended should return the two weeks' candle, marked partial")
			})
		}
	})
	var received func() []testRequest
	ex := e
	if mockTests {
		ex, received = newRoutesServerExchange(t, map[string]testRoute{
			// Each window's request is answered with one candle, opening at the window's start
			"public/get-candlestick": func(params string) (string, *APIError) {
				query, err := url.ParseQuery(params)
				if err != nil {
					return "", &APIError{Code: 40001, Message: err.Error()}
				}
				return `{"interval":"1m","instrument_name":"BTCUSD-PERP","data":[{"o":"1","h":"2","l":"0.5","c":"1.5","v":"10","t":` + query.Get("start_ts") + `}]}`, nil
			},
		})
	}
	p := testPair(t, asset.PerpetualSwap)
	end := testWindowStart.Add(450 * time.Minute)
	got, err := ex.GetHistoricCandlesExtended(t.Context(), p, asset.PerpetualSwap, kline.OneMin, testWindowStart, end)
	require.NoError(t, err, "GetHistoricCandlesExtended must not error")
	if !mockTests {
		assert.NotEmpty(t, got.Candles, "GetHistoricCandlesExtended should return candles")
		return
	}
	expRequests := []testRequest{
		{Method: "public/get-candlestick", Params: "count=300&end_ts=1792817999999&instrument_name=BTCUSD-PERP&start_ts=1792800000000&timeframe=1m"},
		{Method: "public/get-candlestick", Params: "count=300&end_ts=1792826999999&instrument_name=BTCUSD-PERP&start_ts=1792818000000&timeframe=1m"},
	}
	assert.Equal(t, expRequests, received(), "GetHistoricCandlesExtended should request 300 candles at a time, each window ending a millisecond before the next opens")
	require.Len(t, got.Candles, 450, "GetHistoricCandlesExtended must return a candle for every minute, padding those not returned")
	assert.Equal(t, kline.Candle{Time: testWindowStart, Open: 1, High: 2, Low: 0.5, Close: 1.5, Volume: 10}, got.Candles[0], "GetHistoricCandlesExtended should return the first window's candle")
	assert.Equal(t, kline.Candle{Time: testWindowStart.Add(300 * time.Minute), Open: 1, High: 2, Low: 0.5, Close: 1.5, Volume: 10}, got.Candles[300], "GetHistoricCandlesExtended should return the second window's candle")
}

// currentTwoWeeksReplies returns the start of the current two weeks and Crypto.com's candlestick results holding its
// first week's 7D candle alone, and both weeks'. A request for the two weeks pads a result holding the first week alone
// with an empty second week, then drops that as an empty partial candle, leaving one week, too few to make the
// two-week candle
func currentTwoWeeksReplies() (start time.Time, firstWeek, bothWeeks string) {
	start = time.Now().UTC().Truncate(kline.TwoWeek.Duration())
	first := `{"o":"100","h":"102","l":"99","c":"101","v":"5","t":` + strconv.FormatInt(start.UnixMilli(), 10) + `}`
	second := `{"o":"101","h":"104","l":"98","c":"103","v":"3","t":` + strconv.FormatInt(start.AddDate(0, 0, 7).UnixMilli(), 10) + `}`
	reply := func(candles string) string {
		return `{"interval":"7D","instrument_name":"BTC_USD","data":[` + candles + `]}`
	}
	return start, reply(first), reply(first + "," + second)
}

// skipIfTwoWeeksEnded skips a test whose request for the two weeks from start was made as or after they ended, when the
// request could have fallen in the next two weeks
func skipIfTwoWeeksEnded(t *testing.T, start time.Time) {
	t.Helper()
	if !time.Now().UTC().Truncate(kline.TwoWeek.Duration()).Equal(start) {
		t.Skip("The current two weeks ended during the test, so its request could have fallen in the next two weeks")
	}
}

func TestCandles(t *testing.T) {
	t.Parallel()
	// Crypto.com takes in a monthly candle opening at a window's end, so the window ends a millisecond early: live, a window
	// ending at October's opening returns October's candle with the others. The reply was recorded live for this request
	ex := e
	var received func() []testRequest
	if mockTests {
		ex, received = newRoutesServerExchange(t, map[string]testRoute{
			"public/get-candlestick": testResult(`{"interval":"1M","data":[{"o":"58562.87","h":"66925.83","l":"57737.07","c":"62840.00","v":"126396.4943","t":1782864000000},{"o":"62843.05","h":"81500.00","l":"62216.48","c":"78559.98","v":"122373.96006","t":1785542400000},{"o":"78571.17","h":"87427.66","l":"74897.07","c":"83564.32","v":"109085.85444","t":1788220800000}],"instrument_name":"BTC_USD"}`),
		})
	}
	start, end := time.Date(2026, time.July, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, time.October, 1, 0, 0, 0, 0, time.UTC)
	got, err := ex.candles(t.Context(), "BTC_USD", kline.OneMonth, start, end)
	require.NoError(t, err, "candles must not error")
	exp := []kline.Candle{
		{Time: time.UnixMilli(1782864000000), Open: 58562.87, High: 66925.83, Low: 57737.07, Close: 62840, Volume: 126396.4943},
		{Time: time.UnixMilli(1785542400000), Open: 62843.05, High: 81500, Low: 62216.48, Close: 78559.98, Volume: 122373.96006},
		{Time: time.UnixMilli(1788220800000), Open: 78571.17, High: 87427.66, Low: 74897.07, Close: 83564.32, Volume: 109085.85444},
	}
	assert.Equal(t, exp, got, "candles should return the monthly candles opening within the window")
	if mockTests {
		assert.Equal(t, []testRequest{{Method: "public/get-candlestick", Params: "count=300&end_ts=1790812799999&instrument_name=BTC_USD&start_ts=1782864000000&timeframe=1M"}}, received(), "candles should end a monthly window a millisecond early")
	}
	_, err = newUnavailableServerExchange(t).candles(t.Context(), "BTC_USD", kline.OneMonth, start, end)
	assert.ErrorIs(t, err, request.ErrBadStatus, "candles should return the request's failure")
}

func TestGetDepositAddress(t *testing.T) {
	t.Parallel()
	_, err := e.GetDepositAddress(t.Context(), currency.EMPTYCODE, "", "")
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetDepositAddress must refuse an empty currency")
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		got, err := e.GetDepositAddress(t.Context(), currency.CRO, "", "")
		require.NoError(t, err, "GetDepositAddress must not error")
		if !mockTests || e.HTTPRecording {
			assert.NotEmpty(t, got.Address, "GetDepositAddress should return an address")
			return
		}
		exp := &deposit.Address{Address: "cro1q9vfn0fjtyfvx3h8k2rwwgvxnz9k4j6m3y5pth", Chain: "CRO"}
		assert.Equal(t, exp, got, "GetDepositAddress should return the currency's only active address")
		got, err = e.GetDepositAddress(t.Context(), currency.CRO, "", "cro")
		require.NoError(t, err, "GetDepositAddress must not error for a chain")
		assert.Equal(t, exp, got, "GetDepositAddress should match a chain in either case")
		_, err = e.GetDepositAddress(t.Context(), currency.CRO, "", "ETH")
		assert.ErrorIs(t, err, errNoDepositAddress, "GetDepositAddress should refuse a chain whose address is inactive")
	})

	ex := newResponseServerExchange(t, `{"id":1,"method":"private/get-deposit-address","code":0,"result":{"deposit_address_list":[
		{"currency":"USDC","address":"0xabc","status":"1","network":"ETH"},
		{"currency":"USDC","address":"Gh7?memo","status":"1","network":"SOL"}]}}`)
	_, err = ex.GetDepositAddress(t.Context(), currency.USDC, "", "")
	assert.ErrorIs(t, err, errChainRequired, "GetDepositAddress should refuse a currency with active addresses on several chains without a chain")
	assert.True(t, ex.Features.Supports.RESTCapabilities.MultiChainDepositRequiresChainSet, "Crypto.com should require a chain for a currency deposited on several networks, so the deposit address sync asks for each")
	got, err := ex.GetDepositAddress(t.Context(), currency.USDC, "", "SOL")
	require.NoError(t, err, "GetDepositAddress must not error for one of several chains")
	assert.Equal(t, &deposit.Address{Address: "Gh7", Tag: "memo", Chain: "SOL"}, got, "GetDepositAddress should split the address tag")
}

func TestGetAvailableTransferChains(t *testing.T) {
	t.Parallel()
	_, err := e.GetAvailableTransferChains(t.Context(), currency.EMPTYCODE)
	require.ErrorIs(t, err, currency.ErrCurrencyCodeEmpty, "GetAvailableTransferChains must refuse an empty currency")
	for _, tc := range []struct {
		name   string
		wallet string
		exp    []string
	}{
		{
			name: "leaves out the networks disabled for deposits and withdrawals alike",
			wallet: `"default_network":"SOL","network_list":[{"network_id":"SOL","withdraw_enabled":false,"deposit_enabled":false},` +
				`{"network_id":"ETH","withdraw_enabled":true,"deposit_enabled":true},{"network_id":"POLY","withdraw_enabled":false,"deposit_enabled":false},` +
				`{"network_id":"ARB","withdraw_enabled":true,"deposit_enabled":false},{"network_id":"BASE","withdraw_enabled":false,"deposit_enabled":true},` +
				`{"network_id":"TRON","withdraw_enabled":false,"deposit_enabled":false}]`,
			exp: []string{"ETH", "ARB", "BASE"},
		},
		{
			name: "returns no network when every one is disabled",
			wallet: `"default_network":"SOL","network_list":[{"network_id":"SOL","withdraw_enabled":false,"deposit_enabled":false},` +
				`{"network_id":"POLY","withdraw_enabled":false,"deposit_enabled":false},{"network_id":"TRON","withdraw_enabled":false,"deposit_enabled":false}]`,
		},
		{
			name:   "returns no network when the only one is disabled",
			wallet: `"default_network":"SOL","network_list":[{"network_id":"SOL","withdraw_enabled":false,"deposit_enabled":false}]`,
		},
		{
			name:   "keeps the only network when it is enabled",
			wallet: `"default_network":null,"network_list":[{"network_id":"ETH","withdraw_enabled":true,"deposit_enabled":true}]`,
			exp:    []string{"ETH"},
		},
		{
			name: "keeps each network enabled either way in Crypto.com's order, whatever its fee, minimum or confirmations",
			wallet: `"full_name":"USD Coin","default_network":"ETH","network_list":[` +
				`{"network_id":"BNB","withdrawal_fee":"0.80000000","withdraw_enabled":true,"min_withdrawal_amount":"1.6","deposit_enabled":false,"confirmation_required":"12"},` +
				`{"network_id":"ARB","withdrawal_fee":"0.00000000","withdraw_enabled":true,"min_withdrawal_amount":"0.2","deposit_enabled":false,"confirmation_required":"0"},` +
				`{"network_id":"POLY","withdrawal_fee":"0.50000000","withdraw_enabled":false,"min_withdrawal_amount":"1.0","deposit_enabled":false,"confirmation_required":"30"},` +
				`{"network_id":"TRON","withdrawal_fee":"1.00000000","withdraw_enabled":false,"min_withdrawal_amount":"2.0","deposit_enabled":false,"confirmation_required":"20"},` +
				`{"network_id":"SUI","withdrawal_fee":null,"withdraw_enabled":false,"min_withdrawal_amount":"0.5","deposit_enabled":false,"confirmation_required":"3"},` +
				`{"network_id":"ETH","withdrawal_fee":"20.00000000","withdraw_enabled":true,"min_withdrawal_amount":"40.0","deposit_enabled":false,"confirmation_required":"12"},` +
				`{"network_id":"SOL","withdrawal_fee":"0.01000000","withdraw_enabled":false,"min_withdrawal_amount":"0.02","deposit_enabled":false,"confirmation_required":"1"},` +
				`{"network_id":"BASE","withdrawal_fee":"0.20000000","withdraw_enabled":false,"min_withdrawal_amount":"0.5","deposit_enabled":true,"confirmation_required":"6"},` +
				`{"network_id":"AVAX","withdrawal_fee":"0.30000000","withdraw_enabled":false,"min_withdrawal_amount":"0.6","deposit_enabled":true,"confirmation_required":"4"},` +
				`{"network_id":"OP","withdrawal_fee":"0.50000000","withdraw_enabled":true,"min_withdrawal_amount":"0.3","deposit_enabled":true,"confirmation_required":"3"},` +
				`{"network_id":"ZK","withdrawal_fee":"0.10000000","withdraw_enabled":true,"min_withdrawal_amount":"0.2","deposit_enabled":true,"confirmation_required":"5"},` +
				`{"network_id":"STRK","withdrawal_fee":"0.40000000","withdraw_enabled":true,"min_withdrawal_amount":"0.8","deposit_enabled":false,"confirmation_required":"2"}]`,
			exp: []string{"BNB", "ARB", "ETH", "BASE", "AVAX", "OP", "ZK", "STRK"},
		},
		{
			name: "keeps a default network listed first and enabled for withdrawals alone, in Crypto.com's order",
			wallet: `"default_network":"SOL","network_list":[{"network_id":"SOL","withdraw_enabled":true,"deposit_enabled":false},` +
				`{"network_id":"TRON","withdraw_enabled":false,"deposit_enabled":true},{"network_id":"ARB","withdraw_enabled":true,"deposit_enabled":true}]`,
			exp: []string{"SOL", "TRON", "ARB"},
		},
		{
			name: "keeps a default network enabled for deposits alone",
			wallet: `"default_network":"BASE","network_list":[{"network_id":"ETH","withdraw_enabled":true,"deposit_enabled":true},` +
				`{"network_id":"BASE","withdraw_enabled":false,"deposit_enabled":true}]`,
			exp: []string{"ETH", "BASE"},
		},
		{
			name: "keeps every network when each takes deposits alone",
			wallet: `"default_network":"ETH","network_list":[{"network_id":"BNB","withdraw_enabled":false,"deposit_enabled":true},` +
				`{"network_id":"ETH","withdraw_enabled":false,"deposit_enabled":true},{"network_id":"MATIC","withdraw_enabled":false,"deposit_enabled":true}]`,
			exp: []string{"BNB", "ETH", "MATIC"},
		},
		{
			name: "keeps the default network when every other one is disabled",
			wallet: `"default_network":"ETH","network_list":[{"network_id":"BNB","withdraw_enabled":false,"deposit_enabled":false},` +
				`{"network_id":"ETH","withdraw_enabled":true,"deposit_enabled":false}]`,
			exp: []string{"ETH"},
		},
		{
			name: "leaves out a disabled default network listed between enabled ones",
			wallet: `"default_network":"ETH","network_list":[{"network_id":"BNB","withdraw_enabled":true,"deposit_enabled":true},` +
				`{"network_id":"ETH","withdraw_enabled":false,"deposit_enabled":false},{"network_id":"MATIC","withdraw_enabled":false,"deposit_enabled":true}]`,
			exp: []string{"BNB", "MATIC"},
		},
		{
			name: "keeps the only network when it takes withdrawals alone",
			wallet: `"full_name":"USD Coin","default_network":null,"network_list":[{"network_id":"ETH","withdrawal_fee":null,"withdraw_enabled":true,` +
				`"min_withdrawal_amount":"10.0","deposit_enabled":false,"confirmation_required":"12"}]`,
			exp: []string{"ETH"},
		},
		{
			name:   "keeps the only network when it takes deposits alone",
			wallet: `"default_network":null,"network_list":[{"network_id":"ETH","withdraw_enabled":false,"deposit_enabled":true}]`,
			exp:    []string{"ETH"},
		},
		{
			name:   "returns no network when the only one is disabled and no default is named",
			wallet: `"default_network":null,"network_list":[{"network_id":"ETH","withdraw_enabled":false,"deposit_enabled":false}]`,
		},
		{
			name:   "keeps the only network when it is also named the default",
			wallet: `"default_network":"ETH","network_list":[{"network_id":"ETH","withdraw_enabled":true,"deposit_enabled":true}]`,
			exp:    []string{"ETH"},
		},
		{
			name: "keeps networks taking withdrawals alone or deposits alone when none takes both and no default is named",
			wallet: `"default_network":null,"network_list":[{"network_id":"BNB","withdraw_enabled":true,"deposit_enabled":false},` +
				`{"network_id":"ETH","withdraw_enabled":false,"deposit_enabled":true},{"network_id":"MATIC","withdraw_enabled":false,"deposit_enabled":true}]`,
			exp: []string{"BNB", "ETH", "MATIC"},
		},
		{
			name: "keeps every network when each takes withdrawals alone",
			wallet: `"default_network":"ETH","network_list":[{"network_id":"BNB","withdraw_enabled":true,"deposit_enabled":false},` +
				`{"network_id":"ETH","withdraw_enabled":true,"deposit_enabled":false},{"network_id":"MATIC","withdraw_enabled":true,"deposit_enabled":false}]`,
			exp: []string{"BNB", "ETH", "MATIC"},
		},
		{
			name: "keeps networks taking deposits alone in Crypto.com's order when none takes withdrawals",
			wallet: `"default_network":"ETH","network_list":[{"network_id":"MATIC","withdraw_enabled":false,"deposit_enabled":true},` +
				`{"network_id":"ETH","withdraw_enabled":false,"deposit_enabled":false},{"network_id":"BNB","withdraw_enabled":false,"deposit_enabled":true}]`,
			exp: []string{"MATIC", "BNB"},
		},
		{
			name: "keeps a default network listed first and enabled for deposits alone",
			wallet: `"default_network":"ETH","network_list":[{"network_id":"ETH","withdraw_enabled":false,"deposit_enabled":true},` +
				`{"network_id":"BNB","withdraw_enabled":true,"deposit_enabled":true},{"network_id":"MATIC","withdraw_enabled":false,"deposit_enabled":true}]`,
			exp: []string{"ETH", "BNB", "MATIC"},
		},
		{
			name: "keeps the networks after a default listed first and enabled both ways, past a disabled one",
			wallet: `"default_network":"ETH","network_list":[{"network_id":"ETH","withdraw_enabled":true,"deposit_enabled":true},` +
				`{"network_id":"BNB","withdraw_enabled":false,"deposit_enabled":false},{"network_id":"MATIC","withdraw_enabled":false,"deposit_enabled":true},` +
				`{"network_id":"SOL","withdraw_enabled":true,"deposit_enabled":true}]`,
			exp: []string{"ETH", "MATIC", "SOL"},
		},
		{
			name: "keeps the networks around a default enabled both ways in Crypto.com's order",
			wallet: `"default_network":"ETH","network_list":[{"network_id":"MATIC","withdraw_enabled":false,"deposit_enabled":true},` +
				`{"network_id":"ETH","withdraw_enabled":true,"deposit_enabled":true},{"network_id":"BNB","withdraw_enabled":true,"deposit_enabled":true}]`,
			exp: []string{"MATIC", "ETH", "BNB"},
		},
		{
			name: "keeps a default network enabled both ways once when it is listed last",
			wallet: `"default_network":"ETH","network_list":[{"network_id":"MATIC","withdraw_enabled":false,"deposit_enabled":true},` +
				`{"network_id":"BNB","withdraw_enabled":true,"deposit_enabled":true},{"network_id":"ETH","withdraw_enabled":true,"deposit_enabled":true}]`,
			exp: []string{"MATIC", "BNB", "ETH"},
		},
		{
			name: "keeps a default network enabled both ways between disabled networks and before an enabled one",
			wallet: `"default_network":"ETH","network_list":[{"network_id":"BNB","withdraw_enabled":false,"deposit_enabled":false},` +
				`{"network_id":"ETH","withdraw_enabled":true,"deposit_enabled":true},{"network_id":"MATIC","withdraw_enabled":false,"deposit_enabled":true},` +
				`{"network_id":"SOL","withdraw_enabled":false,"deposit_enabled":false}]`,
			exp: []string{"ETH", "MATIC"},
		},
		{
			name: "keeps the only enabled network when the default, listed last, is disabled",
			wallet: `"default_network":"ETH","network_list":[{"network_id":"BNB","withdraw_enabled":true,"deposit_enabled":true},` +
				`{"network_id":"MATIC","withdraw_enabled":false,"deposit_enabled":false},{"network_id":"ETH","withdraw_enabled":false,"deposit_enabled":false}]`,
			exp: []string{"BNB"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, _ := newRoutesServerExchange(t, map[string]testRoute{"private/get-currency-networks": testResult(`{"currency_map":{"USDC":{` + tc.wallet + `}}}`)})
			got, err := ex.GetAvailableTransferChains(t.Context(), currency.USDC)
			require.NoError(t, err, "GetAvailableTransferChains must not error")
			if tc.exp == nil {
				assert.Empty(t, got, "GetAvailableTransferChains should return no network when every one is disabled")
				return
			}
			assert.Equal(t, tc.exp, got, "GetAvailableTransferChains should return the networks deposits or withdrawals are enabled on, in Crypto.com's order")
		})
	}
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		c := currency.NewCode("MATIC")
		if !mockTests || e.HTTPRecording {
			c = currency.BTC
		}
		got, err := e.GetAvailableTransferChains(t.Context(), c)
		require.NoError(t, err, "GetAvailableTransferChains must not error")
		if !mockTests || e.HTTPRecording {
			assert.NotEmpty(t, got, "GetAvailableTransferChains should return BTC's networks")
			return
		}
		assert.Equal(t, []string{"BNB", "ETH", "MATIC"}, got, "GetAvailableTransferChains should return the currency's networks")
		_, err = e.GetAvailableTransferChains(t.Context(), currency.NewCode("NOPE"))
		assert.ErrorIs(t, err, currency.ErrCurrencyNotFound, "GetAvailableTransferChains should refuse a currency without networks")
	})
}

func TestWithdrawCryptocurrencyFunds(t *testing.T) { //nolint:tparallel // the withdrawal runs on e in order, before the later call of the same method
	t.Parallel()
	_, err := e.WithdrawCryptocurrencyFunds(t.Context(), nil)
	require.ErrorIs(t, err, withdraw.ErrRequestCannotBeNil, "WithdrawCryptocurrencyFunds must validate the request")
	req := &withdraw.Request{
		Exchange: e.Name,
		Currency: currency.BTC,
		Amount:   1,
		Type:     withdraw.Crypto,
		Crypto:   withdraw.CryptoRequest{Address: "2NBqqD5GRJ8wHy1PYyCXTe9ke5226FhavBf"},
	}
	_, err = newUnavailableServerExchange(t).WithdrawCryptocurrencyFunds(t.Context(), req)
	require.ErrorIs(t, err, request.ErrBadStatus, "WithdrawCryptocurrencyFunds must return the request's failure")
	placed, err := newResponseServerExchange(t, `{"id":-1,"method":"private/create-withdrawal","code":0,"result":{"id":2220,"amount":1,"fee":0.0004,"symbol":"BTC","address":"2NBqqD5GRJ8wHy1PYyCXTe9ke5226FhavBf","client_wid":"my_withdrawal_002","create_time":1607063412000,"network_id":null}}`).WithdrawCryptocurrencyFunds(t.Context(), req)
	require.NoError(t, err, "WithdrawCryptocurrencyFunds must not report a withdrawal Crypto.com took, with a bare ID, as failed")
	assert.Equal(t, "2220", placed.ID, "WithdrawCryptocurrencyFunds should return a bare withdrawal ID")
	ctx := t.Context()
	t.Run("a BTC withdrawal", func(t *testing.T) {
		w := &withdraw.Request{
			Exchange:      e.Name,
			Currency:      currency.BTC,
			Amount:        1,
			Type:          withdraw.Crypto,
			ClientOrderID: "my_withdrawal_002",
			Crypto:        withdraw.CryptoRequest{Address: "2NBqqD5GRJ8wHy1PYyCXTe9ke5226FhavBf", Chain: "BTC"},
		}
		if !mockTests || e.HTTPRecording {
			sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
			// Live, a small amount goes to GoCryptoTrader's donation address, which the API key must have whitelisted
			w = &withdraw.Request{Exchange: e.Name, Currency: currency.BTC, Amount: 0.001, Type: withdraw.Crypto, Crypto: withdraw.CryptoRequest{Address: core.BitcoinDonationAddress, Chain: "BTC"}}
		}
		got, err := e.WithdrawCryptocurrencyFunds(ctx, w)
		require.NoError(t, err, "WithdrawCryptocurrencyFunds must not error")
		if mockTests && !e.HTTPRecording {
			assert.Equal(t, &withdraw.ExchangeResponse{Name: e.Name, ID: "2220"}, got, "WithdrawCryptocurrencyFunds should return the withdrawal's ID")
		} else {
			assert.NotEmpty(t, got.ID, "WithdrawCryptocurrencyFunds should return the withdrawal's ID")
		}
	})

	// The address tag, which currencies such as XRP need, is sent with the address
	ex, sent := newSignedRecorder(t, "private/create-withdrawal", `{"id":"2221"}`)
	_, err = ex.WithdrawCryptocurrencyFunds(t.Context(), &withdraw.Request{
		Exchange:      ex.Name,
		Currency:      currency.XRP,
		Amount:        25.5,
		Type:          withdraw.Crypto,
		ClientOrderID: "my_withdrawal_003",
		Crypto:        withdraw.CryptoRequest{Address: "rAddress", AddressTag: "1234567890", Chain: "XRP"},
	})
	require.NoError(t, err, "WithdrawCryptocurrencyFunds must not error for an address with a tag")
	params := sent()
	require.Len(t, params, 1, "WithdrawCryptocurrencyFunds must send one withdrawal")
	assert.JSONEq(t, `{"client_wid":"my_withdrawal_003","currency":"XRP","amount":"25.5","address":"rAddress","address_tag":"1234567890","network_id":"XRP"}`, params[0], "WithdrawCryptocurrencyFunds should send the address tag and chain")
}

func TestWithdrawFiatFunds(t *testing.T) {
	t.Parallel()
	_, err := e.WithdrawFiatFunds(t.Context(), &withdraw.Request{})
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "WithdrawFiatFunds should not be supported")
	_, err = e.WithdrawFiatFundsToInternationalBank(t.Context(), &withdraw.Request{})
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "WithdrawFiatFundsToInternationalBank should not be supported")
}

func TestGetFeeByType(t *testing.T) {
	t.Parallel()
	_, err := e.GetFeeByType(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFeeByType must refuse a nil fee builder")
	_, err = e.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.InternationalBankDepositFee})
	require.ErrorIs(t, err, common.ErrFunctionNotSupported, "GetFeeByType must refuse an unsupported fee type")
	// An estimate needs no credentials, which a backtest may not have
	offline := new(Exchange)
	offline.SetDefaults()
	offlineTaker, err := offline.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.OfflineTradeFee, PurchasePrice: 80000, Amount: 0.5})
	require.NoError(t, err, "GetFeeByType must not error for an offline taker fee")
	assert.Equal(t, 200.0, offlineTaker, "GetFeeByType should estimate a taker trade's fee at the schedule's highest taker rate")
	offlineMaker, err := offline.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.OfflineTradeFee, PurchasePrice: 80000, Amount: 0.5, IsMaker: true})
	require.NoError(t, err, "GetFeeByType must not error for an offline maker fee")
	assert.Equal(t, 100.0, offlineMaker, "GetFeeByType should estimate a maker trade's fee at the schedule's highest maker rate")
	_, err = offline.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: testSpotPair})
	assert.Error(t, err, "GetFeeByType should refuse a trade fee for a pair of no asset")
	require.NoError(t, offline.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{currency.EMPTYPAIR}, false), "StorePairs must store the available pairs")
	_, err = offline.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee})
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetFeeByType should refuse a trade fee for an empty pair")
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		taker, err := e.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: testSpotPair, PurchasePrice: 80000, Amount: 0.5})
		require.NoError(t, err, "GetFeeByType must not error for a taker fee")
		maker, err := e.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: testSpotPair, PurchasePrice: 80000, Amount: 0.5, IsMaker: true})
		require.NoError(t, err, "GetFeeByType must not error for a maker fee")
		if !mockTests || e.HTTPRecording {
			assert.Positive(t, taker, "GetFeeByType should return a taker fee")
		} else {
			assert.InDelta(t, 27.6, taker, 1e-9, "GetFeeByType should charge 6.9 basis points of a taker trade's value")
			assert.InDelta(t, 26, maker, 1e-9, "GetFeeByType should charge 6.5 basis points of a maker trade's value")
		}
		if !mockTests {
			return
		}
		for c, exp := range map[currency.Code]float64{currency.NewCode("MATIC"): 20, currency.NewCode("AGLD"): 0} {
			t.Run(c.String(), func(t *testing.T) {
				t.Parallel()
				fee, err := e.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyWithdrawalFee, Pair: currency.NewPair(c, currency.EMPTYCODE)})
				require.NoErrorf(t, err, "GetFeeByType must not error for %s's withdrawal fee", c)
				if !e.HTTPRecording {
					assert.Equalf(t, exp, fee, "GetFeeByType should return %s's withdrawal fee on its default network, or its only one", c)
				}
			})
		}
	})

	ex := newResponseServerExchange(t, `{"id":1,"method":"private/get-currency-networks","code":0,"result":{"currency_map":{"USDC":{"default_network":"SOL","network_list":[{"network_id":"ETH"},{"network_id":"BNB"}]}}}}`)
	_, err = ex.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyWithdrawalFee, Pair: currency.NewPair(currency.USDC, currency.EMPTYCODE)})
	assert.ErrorIs(t, err, errNoDefaultNetwork, "GetFeeByType should refuse a currency whose default network it does not list")
	ex = newResponseServerExchange(t, `{"id":1,"code":40101,"message":"Unauthorized"}`)
	var apiErr *APIError
	_, err = ex.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyTradeFee, Pair: testSpotPair})
	require.ErrorAs(t, err, &apiErr, "GetFeeByType must report a refused fee rate lookup")
	assert.Equal(t, &APIError{Code: 40101, Message: "Unauthorized"}, apiErr, "GetFeeByType should report the fee rate lookup's error")
	apiErr = nil
	_, err = ex.GetFeeByType(t.Context(), &exchange.FeeBuilder{FeeType: exchange.CryptocurrencyWithdrawalFee, Pair: currency.NewPair(currency.USDC, currency.EMPTYCODE)})
	require.ErrorAs(t, err, &apiErr, "GetFeeByType must report a refused network lookup")
	assert.Equal(t, &APIError{Code: 40101, Message: "Unauthorized"}, apiErr, "GetFeeByType should report the network lookup's error")
}

func TestGetServerTime(t *testing.T) {
	t.Parallel()
	_, err := e.GetServerTime(t.Context(), asset.Spot)
	assert.ErrorIs(t, err, common.ErrFunctionNotSupported, "GetServerTime should not be supported")
}

// testSubmit returns the order the order tests submit: tradingTestOrder, a post-only buy of BTCUSD-PERP far below its
// market
func testSubmit() *order.Submit {
	return &order.Submit{
		Exchange:      e.Name,
		Type:          order.Limit,
		Side:          order.Buy,
		Pair:          testPerpetualPair,
		AssetType:     asset.PerpetualSwap,
		TimeInForce:   order.GoodTillCancel | order.PostOnly,
		Price:         50000.5,
		Amount:        0.0001,
		ClientOrderID: tradingTestOrderClientOrderID,
	}
}

// testTriggerSubmit returns the trigger order the order tests submit: advancedTriggerOrder, a sell STOP_LIMIT of 10
// CRO_USD at 0.0279 placed once the last price falls to 0.028
func testTriggerSubmit() *order.Submit {
	return &order.Submit{
		Exchange:      e.Name,
		Type:          order.StopLimit,
		Side:          order.Sell,
		Pair:          currency.NewPairWithDelimiter("CRO", "USD", currency.UnderscoreDelimiter),
		AssetType:     asset.Spot,
		Price:         0.0279,
		Amount:        10,
		TriggerPrice:  0.028,
		ClientOrderID: tradingTestOrderClientOrderID,
	}
}

func TestNewOrderRequest(t *testing.T) { //nolint:tparallel // the cases build orders on e in order, among later calls of newOrderRequest
	t.Parallel()

	// The cases build their orders on e in order, before the calls below build more on e and on another exchange
	for _, tc := range []struct {
		name   string
		modify func(*order.Submit)
		exp    *orderRequest
	}{
		{
			name: "a post-only limit buy",
			exp: &orderRequest{clientOrderID: tradingTestOrderClientOrderID, instrument: "BTCUSD-PERP", side: SideBuy, order: &CreateOrderRequest{
				InstrumentName:        "BTCUSD-PERP",
				Side:                  SideBuy,
				OrderType:             OrderTypeLimit,
				Price:                 50000.5,
				Quantity:              0.0001,
				ClientOrderID:         tradingTestOrderClientOrderID,
				TimeInForce:           TimeInForceGoodTillCancel,
				ExecutionInstructions: []string{ExecutionInstructionPostOnly},
			}},
		},
		{
			name: "a reduce-only market sell on an isolated position",
			modify: func(s *order.Submit) {
				s.Type, s.Side, s.Price, s.TimeInForce, s.ReduceOnly, s.MarginType, s.Leverage = order.Market, order.Short, 80000, order.ImmediateOrCancel, true, margin.Isolated, 10
			},
			exp: &orderRequest{clientOrderID: tradingTestOrderClientOrderID, instrument: "BTCUSD-PERP", side: SideSell, order: &CreateOrderRequest{
				InstrumentName:        "BTCUSD-PERP",
				Side:                  SideSell,
				OrderType:             OrderTypeMarket,
				Quantity:              0.0001,
				ClientOrderID:         tradingTestOrderClientOrderID,
				TimeInForce:           TimeInForceImmediateOrCancel,
				ExecutionInstructions: []string{ExecutionInstructionReduceOnly, ExecutionInstructionIsolatedMargin},
				Leverage:              10,
			}},
		},
		{
			name: "a margin market buy by its quote amount",
			modify: func(s *order.Submit) {
				s.Type, s.Pair, s.AssetType, s.Price, s.Amount, s.QuoteAmount, s.TimeInForce, s.Leverage = order.Market, testSpotPair, asset.Margin, 0, 0, 25, order.UnknownTIF, 3
			},
			exp: &orderRequest{clientOrderID: tradingTestOrderClientOrderID, instrument: "BTC_USD", side: SideBuy, order: &CreateOrderRequest{
				InstrumentName: "BTC_USD",
				Side:           SideBuy,
				OrderType:      OrderTypeMarket,
				Notional:       25,
				ClientOrderID:  tradingTestOrderClientOrderID,
				SpotMargin:     SpotMarginMargin,
				Leverage:       3,
			}},
		},
		{
			name: "a spot limit buy stating no leverage",
			modify: func(s *order.Submit) {
				s.Pair, s.AssetType, s.TimeInForce, s.Leverage = testSpotPair, asset.Spot, order.UnknownTIF, 1
			},
			exp: &orderRequest{clientOrderID: tradingTestOrderClientOrderID, instrument: "BTC_USD", side: SideBuy, order: &CreateOrderRequest{
				InstrumentName: "BTC_USD",
				Side:           SideBuy,
				OrderType:      OrderTypeLimit,
				Price:          50000.5,
				Quantity:       0.0001,
				ClientOrderID:  tradingTestOrderClientOrderID,
			}},
		},
		{
			name:   "a stop limit",
			modify: func(s *order.Submit) { *s = *testTriggerSubmit(); s.Leverage = 1 },
			exp: &orderRequest{clientOrderID: tradingTestOrderClientOrderID, instrument: "CRO_USD", side: SideSell, trigger: &CreateAdvancedOrderRequest{
				InstrumentName:     "CRO_USD",
				Side:               SideSell,
				OrderType:          OrderTypeStopLimit,
				Quantity:           10,
				Price:              0.0279,
				ReferencePrice:     0.028,
				ReferencePriceType: ReferencePriceTypeLastPrice,
				ClientOrderID:      tradingTestOrderClientOrderID,
			}},
		},
		{
			name:   "a take profit limit",
			modify: func(s *order.Submit) { *s = *testTriggerSubmit(); s.Type = order.TakeProfitLimit },
			exp: &orderRequest{clientOrderID: tradingTestOrderClientOrderID, instrument: "CRO_USD", side: SideSell, trigger: &CreateAdvancedOrderRequest{
				InstrumentName:     "CRO_USD",
				Side:               SideSell,
				OrderType:          OrderTypeTakeProfitLimit,
				Quantity:           10,
				Price:              0.0279,
				ReferencePrice:     0.028,
				ReferencePriceType: ReferencePriceTypeLastPrice,
				ClientOrderID:      tradingTestOrderClientOrderID,
			}},
		},
		{
			name: "a margin take profit triggered by the mark price",
			modify: func(s *order.Submit) {
				*s = *testTriggerSubmit()
				s.Type, s.AssetType, s.TriggerPriceType, s.ReduceOnly = order.TakeProfit, asset.Margin, order.MarkPrice, true
			},
			exp: &orderRequest{clientOrderID: tradingTestOrderClientOrderID, instrument: "CRO_USD", side: SideSell, trigger: &CreateAdvancedOrderRequest{
				InstrumentName:        "CRO_USD",
				Side:                  SideSell,
				OrderType:             OrderTypeTakeProfit,
				Quantity:              10,
				ReferencePrice:        0.028,
				ReferencePriceType:    ReferencePriceTypeMarkPrice,
				ClientOrderID:         tradingTestOrderClientOrderID,
				ExecutionInstructions: []string{ExecutionInstructionReduceOnly, ExecutionInstructionMarginOrder},
			}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testSubmit()
			if tc.modify != nil {
				tc.modify(s)
			}
			got, err := e.newOrderRequest(s)
			require.NoErrorf(t, err, "newOrderRequest must not error for %s", tc.name)
			assert.Equalf(t, tc.exp, got, "newOrderRequest should place %s", tc.name)
		})
	}

	// A margin order without a client order ID is given a unique one, as Crypto.com would give it the request's nonce
	s := testSubmit()
	s.Pair, s.AssetType, s.ClientOrderID = testSpotPair, asset.Margin, ""
	got, err := e.newOrderRequest(s)
	require.NoError(t, err, "newOrderRequest must not error for a margin order without a client order ID")
	_, err = uuid.Parse(got.clientOrderID)
	require.NoError(t, err, "newOrderRequest must give a margin order without a client order ID a UUID")
	assert.Equal(t, got.clientOrderID, got.order.ClientOrderID, "newOrderRequest should send the client order ID it gave the order")
	again, err := e.newOrderRequest(s)
	require.NoError(t, err, "newOrderRequest must not error for a margin order without a client order ID")
	assert.NotEqual(t, got.clientOrderID, again.clientOrderID, "newOrderRequest should give each margin order its own client order ID")
	*s = *testTriggerSubmit()
	s.AssetType, s.ClientOrderID = asset.Margin, ""
	got, err = e.newOrderRequest(s)
	require.NoError(t, err, "newOrderRequest must not error for a margin trigger order without a client order ID")
	assert.NotEmpty(t, got.trigger.ClientOrderID, "newOrderRequest should give a margin trigger order without a client order ID one")
	s.AssetType = asset.Spot
	got, err = e.newOrderRequest(s)
	require.NoError(t, err, "newOrderRequest must not error for a spot order without a client order ID")
	assert.Empty(t, got.trigger.ClientOrderID, "newOrderRequest should leave a spot order's client order ID to Crypto.com")

	// The refusals run in order on e, before newOrderRequest builds an order on another exchange below
	for _, tc := range []struct {
		name   string
		modify func(*order.Submit)
		err    error
	}{
		{"an unsupported asset", func(s *order.Submit) { s.AssetType = asset.Options }, asset.ErrNotSupported},
		{"a take profit leg", func(s *order.Submit) { s.RiskManagementModes.TakeProfit.Price = 90000 }, errRiskManagementUnsupported},
		{"a trailing stop", func(s *order.Submit) { s.Type = order.TrailingStop }, order.ErrUnsupportedOrderType},
		{"a good till time order", func(s *order.Submit) { s.TimeInForce = order.GoodTillTime }, order.ErrUnsupportedTimeInForce},
		{"isolated margin on spot", func(s *order.Submit) { s.Pair, s.AssetType, s.MarginType = testSpotPair, asset.Spot, margin.Isolated }, margin.ErrMarginTypeUnsupported},
		{"leverage on spot", func(s *order.Submit) { s.Pair, s.AssetType, s.Leverage = testSpotPair, asset.Spot, 2 }, errLeverageUnsupported},
		{"leverage on a trigger order", func(s *order.Submit) { *s = *testTriggerSubmit(); s.AssetType, s.Leverage = asset.Margin, 1.5 }, errTriggerOrderMargin},
		{"a trigger order by its quote amount", func(s *order.Submit) { *s = *testTriggerSubmit(); s.Amount, s.QuoteAmount = 0, 1 }, errTriggerOrderQuantity},
		{"a trigger order with leverage", func(s *order.Submit) { *s = *testTriggerSubmit(); s.AssetType, s.Leverage = asset.Margin, 2 }, errTriggerOrderMargin},
		{"an unknown trigger price type", func(s *order.Submit) { *s = *testTriggerSubmit(); s.TriggerPriceType = order.UnknownPriceType }, errInvalidPriceType},
		{"a limit order with a trigger price", func(s *order.Submit) { s.TriggerPrice = 1 }, errTriggerPriceUnsupported},
		{"a limit order by its quote amount", func(s *order.Submit) { s.Amount, s.QuoteAmount = 0, 5 }, errQuoteAmountUnsupported},
		{"a market sell by its quote amount", func(s *order.Submit) {
			s.Type, s.Side, s.Price, s.Amount, s.QuoteAmount, s.TimeInForce = order.Market, order.Sell, 0, 0, 5, order.UnknownTIF
		}, errQuoteAmountUnsupported},
		{"a market buy by its amount and its quote amount", func(s *order.Submit) {
			s.Type, s.Price, s.QuoteAmount, s.TimeInForce = order.Market, 0, 5, order.UnknownTIF
		}, errQuoteAmountWithAmount},
		{"a limit order with a quote amount beside its amount", func(s *order.Submit) { s.QuoteAmount = 5 }, errQuoteAmountWithAmount},
		{"a trigger order with a quote amount beside its amount", func(s *order.Submit) { *s = *testTriggerSubmit(); s.QuoteAmount = 1 }, errQuoteAmountWithAmount},
		{"a market sell with a slippage tolerance", func(s *order.Submit) {
			s.Type, s.Side, s.Price, s.TimeInForce, s.SlippageTolerance = order.Market, order.Sell, 0, order.UnknownTIF, 0.01
		}, errSlippageUnsupported},
		{"a limit order with a slippage tolerance", func(s *order.Submit) { s.SlippageTolerance = 0.01 }, errSlippageUnsupported},
		{"a limit order with a negative slippage tolerance", func(s *order.Submit) { s.SlippageTolerance = -0.01 }, errSlippageUnsupported},
		{"a trigger order with a slippage tolerance", func(s *order.Submit) { *s = *testTriggerSubmit(); s.SlippageTolerance = 0.01 }, errSlippageUnsupported},
		{"an order without an amount", func(s *order.Submit) { s.Amount = 0 }, order.ErrAmountIsInvalid},
		{"a client order ID of 37 characters", func(s *order.Submit) { s.ClientOrderID = strings.Repeat("c", 37) }, errClientOrderIDTooLong},
		{"a trigger order without a trigger price", func(s *order.Submit) { *s = *testTriggerSubmit(); s.TriggerPrice = 0 }, errInvalidReferencePrice},
		// Validate accepts sides combined, which name no side to place
		{"a side both buy and sell", func(s *order.Submit) { s.Side = order.Buy | order.Sell }, order.ErrSideIsInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := testSubmit()
			tc.modify(s)
			_, err := e.newOrderRequest(s)
			assert.ErrorIsf(t, err, tc.err, "newOrderRequest should refuse %s", tc.name)
		})
	}

	for name, modes := range riskManagementFieldSettings() {
		t.Run(name, func(t *testing.T) {
			s := testSubmit()
			s.RiskManagementModes = modes
			_, err := e.newOrderRequest(s)
			assert.ErrorIsf(t, err, errRiskManagementUnsupported, "newOrderRequest should refuse %s", name)
		})
	}

	// An asset whose pairs have no request format names no instrument
	ex := newTestExchange(t)
	require.NoError(t, ex.CurrencyPairs.Store(asset.PerpetualSwap, &currency.PairStore{AssetEnabled: true}), "Store must store perpetual swaps without a request format")
	_, err = ex.newOrderRequest(testSubmit())
	assert.ErrorIs(t, err, currency.ErrPairFormatIsNil, "newOrderRequest should refuse a pair whose instrument it cannot name")

	pairs := map[asset.Item]currency.Pair{asset.Spot: testSpotPair, asset.Margin: testSpotPair, asset.PerpetualSwap: testPerpetualPair, asset.Futures: testFuturesPair}
	takes := map[asset.Item][]margin.Type{
		asset.Spot:          {margin.Unset, margin.NoMargin},
		asset.Margin:        {margin.Unset, margin.Multi},
		asset.PerpetualSwap: {margin.Unset, margin.Multi, margin.Isolated},
		asset.Futures:       {margin.Unset, margin.Multi, margin.Isolated},
	}
	for a, taken := range takes {
		t.Run(a.String()+" orders take only the margin types they trade on", func(t *testing.T) {
			for mt := margin.Type(0); ; mt++ {
				s := testSubmit()
				s.Pair, s.AssetType, s.MarginType = pairs[a], a, mt
				r, err := e.newOrderRequest(s)
				if !slices.Contains(taken, mt) {
					assert.ErrorIsf(t, err, margin.ErrMarginTypeUnsupported, "newOrderRequest should refuse a %s order on margin type %d", a, mt)
				} else if assert.NoErrorf(t, err, "newOrderRequest should take a %s order on margin type %s", a, mt) {
					assert.Equalf(t, mt == margin.Isolated, slices.Contains(r.order.ExecutionInstructions, ExecutionInstructionIsolatedMargin), "newOrderRequest should place a %s order on isolated margin only when asked, not on %s", a, mt)
					assert.Equalf(t, a == asset.Margin, r.order.SpotMargin == SpotMarginMargin, "newOrderRequest should place a %s order on %s on margin only as a margin order", a, mt)
				}
				trigger := testTriggerSubmit()
				trigger.Pair, trigger.AssetType, trigger.MarginType = pairs[a], a, mt
				_, err = e.newOrderRequest(trigger)
				switch {
				case !slices.Contains(taken, mt):
					assert.ErrorIsf(t, err, margin.ErrMarginTypeUnsupported, "newOrderRequest should refuse a %s trigger order on margin type %d", a, mt)
				case mt == margin.Isolated:
					assert.ErrorIsf(t, err, errTriggerOrderMargin, "newOrderRequest should refuse a %s trigger order on isolated margin", a)
				default:
					assert.NoErrorf(t, err, "newOrderRequest should take a %s trigger order on margin type %s", a, mt)
				}
				if mt == math.MaxUint8 {
					break
				}
			}
		})
	}

	// Crypto.com triggers a sell stop and a buy take profit as the price falls, and the others as it rises; StopDown is
	// the zero value, so only a rise can be told from a direction left unset, and a direction changes nothing sent
	falling := map[order.Type]bool{order.Stop: true, order.StopMarket: true, order.StopLimit: true, order.TakeProfit: false, order.TakeProfitMarket: false, order.TakeProfitLimit: false}
	for _, orderType := range []order.Type{order.Stop, order.StopMarket, order.StopLimit, order.TakeProfit, order.TakeProfitMarket, order.TakeProfitLimit} {
		for _, side := range []order.Side{order.Buy, order.Bid, order.Long, order.Sell, order.Ask, order.Short} {
			for a, p := range pairs {
				t.Run(fmt.Sprintf("a %s %s %s order's stop direction", side, a, orderType), func(t *testing.T) {
					reduceOnly := []bool{false}
					if a != asset.Spot {
						reduceOnly = append(reduceOnly, true)
					}
					// A limit form priced below, at and above its trigger price, and a market form with no price or such a price, which
					// it leaves unsent, as Crypto.com takes the direction from the type and side alone
					prices := []float64{0, 0.0279, 0.028, 0.0281}
					if orderType == order.StopLimit || orderType == order.TakeProfitLimit {
						prices = []float64{0.0279, 0.028, 0.0281}
					}
					// The margin types a trigger order of the asset trades on, unset or named
					marginTypes := map[asset.Item][]margin.Type{asset.Spot: {margin.Unset, margin.NoMargin}, asset.Margin: {margin.Unset, margin.Multi}, asset.PerpetualSwap: {margin.Unset, margin.Multi}, asset.Futures: {margin.Unset, margin.Multi}}[a]
					for _, priceType := range []order.PriceType{order.LastPrice, order.MarkPrice, order.IndexPrice} {
						for _, tif := range []order.TimeInForce{order.UnknownTIF, order.GoodTillCancel, order.ImmediateOrCancel, order.FillOrKill, order.PostOnly, order.GoodTillCancel | order.PostOnly} {
							for _, reduce := range reduceOnly {
								for _, price := range prices {
									// A leverage of one, which a trigger order may state, is no leverage
									for _, leverage := range []float64{0, 1} {
										for _, marginType := range marginTypes {
											s := testTriggerSubmit()
											s.Type, s.Side, s.Pair, s.AssetType, s.TriggerPriceType, s.TimeInForce, s.ReduceOnly, s.Price, s.Leverage, s.MarginType = orderType, side, p, a, priceType, tif, reduce, price, leverage, marginType
											down, err := e.newOrderRequest(s)
											require.NoErrorf(t, err, "newOrderRequest must take the order with price type %s, time in force %s, reduce only %t, price %v, leverage %v, margin type %s, with its stop direction left unset", priceType, tif, reduce, price, leverage, marginType)
											s.StopDirection = order.StopUp
											given := *s
											up, err := e.newOrderRequest(s)
											assert.Equalf(t, given, *s, "newOrderRequest should leave the order as given with price type %s, time in force %s, reduce only %t, price %v, leverage %v, margin type %s", priceType, tif, reduce, price, leverage, marginType)
											if side.IsShort() == falling[orderType] {
												assert.ErrorIsf(t, err, errStopDirectionUnsupported, "newOrderRequest should refuse a rise for the order with price type %s, time in force %s, reduce only %t, price %v, leverage %v, margin type %s", priceType, tif, reduce, price, leverage, marginType)
												continue
											}
											if assert.NoErrorf(t, err, "newOrderRequest should take a rise for the order with price type %s, time in force %s, reduce only %t, price %v, leverage %v, margin type %s", priceType, tif, reduce, price, leverage, marginType) {
												assert.Equalf(t, down, up, "newOrderRequest should build the order with price type %s, time in force %s, reduce only %t, price %v, leverage %v, margin type %s, the same for either direction", priceType, tif, reduce, price, leverage, marginType)
											}
											s.TriggerPrice = 0
											_, err = e.newOrderRequest(s)
											assert.ErrorIsf(t, err, errInvalidReferencePrice, "newOrderRequest should refuse a rise without a trigger price for the order with price type %s, time in force %s, reduce only %t, price %v, leverage %v, margin type %s", priceType, tif, reduce, price, leverage, marginType)
										}
									}
								}
							}
						}
					}
				})
			}
		}
	}
	for _, orderType := range []order.Type{order.Limit, order.Market} {
		t.Run(orderType.String()+" orders, which take no stop direction", func(t *testing.T) {
			for _, side := range []order.Side{order.Buy, order.Sell} {
				s := testSubmit()
				s.Type, s.Side, s.StopDirection = orderType, side, order.StopUp
				if orderType == order.Market {
					s.Price, s.TimeInForce = 0, order.UnknownTIF
				}
				_, err := e.newOrderRequest(s)
				assert.NoErrorf(t, err, "newOrderRequest should take a %s %s order given a stop direction", side, orderType)
			}
		})
	}
}

func TestAssetMarginType(t *testing.T) {
	t.Parallel()
	for a, taken := range map[asset.Item][]margin.Type{
		asset.Spot:          {margin.Unset, margin.NoMargin},
		asset.Margin:        {margin.Unset, margin.Multi},
		asset.PerpetualSwap: {margin.Unset, margin.Multi, margin.Isolated},
		asset.Futures:       {margin.Unset, margin.Multi, margin.Isolated},
	} {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			for mt := margin.Type(0); ; mt++ {
				assert.Equalf(t, slices.Contains(taken, mt), assetMarginType(a, mt), "assetMarginType should report whether %s orders trade on margin type %d", a, mt)
				if mt == math.MaxUint8 {
					break
				}
			}
		})
	}
}

func TestSetIsolationID(t *testing.T) { //nolint:tparallel // the cases run in order, before the failed position lookup
	t.Parallel()
	closing := func() *orderRequest {
		return &orderRequest{clientOrderID: "close", order: &CreateOrderRequest{
			InstrumentName:        "BTCUSD-PERP",
			Side:                  SideSell,
			OrderType:             OrderTypeMarket,
			Quantity:              0.0002,
			ClientOrderID:         "close",
			ExecutionInstructions: []string{ExecutionInstructionReduceOnly, ExecutionInstructionIsolatedMargin},
		}}
	}
	onPosition := closing()
	onPosition.order.IsolationID = "19848526"
	stopLoss := func() *orderRequest {
		return &orderRequest{clientOrderID: "stop", trigger: &CreateAdvancedOrderRequest{InstrumentName: "BTCUSD-PERP", Side: SideSell, OrderType: OrderTypeStopLoss, Quantity: 0.0002, ReferencePrice: 70000, ClientOrderID: "stop"}}
	}
	submit := func(marginType margin.Type) *order.Submit {
		return &order.Submit{Exchange: e.Name, Type: order.Market, Side: order.Sell, Pair: testPerpetualPair, AssetType: asset.PerpetualSwap, Amount: 0.0002, ReduceOnly: true, MarginType: marginType, ClientOrderID: "close"}
	}
	lookup := []testRequest{{Method: "private/get-positions", Params: `{"instrument_name":"BTCUSD-PERP"}`}}
	// The cases run in order, before setIsolationID's failed position lookup below
	for _, tc := range []struct {
		name       string
		marginType margin.Type
		req        *orderRequest
		positions  testRoute
		exp        *orderRequest
		requests   []testRequest
	}{
		{name: "a cross margin order", marginType: margin.Multi, req: closing(), exp: closing()},
		{name: "an isolated margin trigger order", marginType: margin.Isolated, req: stopLoss(), exp: stopLoss()},
		{
			name:       "an isolated margin order with an isolated position open",
			marginType: margin.Isolated,
			req:        closing(),
			positions:  testPositionRoutes["private/get-positions"],
			exp:        onPosition,
			requests:   lookup,
		},
		{
			name:       "an isolated margin order without an isolated position",
			marginType: margin.Isolated,
			req:        closing(),
			positions:  testResult(`{"data":[{"quantity":"-0.1984","instrument_name":"BTCUSD-PERP","type":"PERPETUAL_SWAP","isolation_id":"0"}]}`),
			exp:        closing(),
			requests:   lookup,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			routes := make(map[string]testRoute)
			if tc.positions != nil {
				routes["private/get-positions"] = tc.positions
			}
			ex, received := newRoutesServerExchange(t, routes)
			require.NoErrorf(t, ex.setIsolationID(t.Context(), submit(tc.marginType), tc.req), "setIsolationID must not error for %s", tc.name)
			assert.Equalf(t, tc.exp, tc.req, "setIsolationID should name the isolated position expected for %s", tc.name)
			assert.Equalf(t, tc.requests, received(), "setIsolationID should send the position lookups expected for %s", tc.name)
		})
	}

	r := closing()
	err := newUnavailableServerExchange(t).setIsolationID(t.Context(), submit(margin.Isolated), r)
	assert.ErrorIs(t, err, request.ErrBadStatus, "setIsolationID should return the error looking up the isolated position")
	assert.Equal(t, closing(), r, "setIsolationID should leave the order unchanged when it cannot look up the isolated position")
}

func TestReferencePriceType(t *testing.T) { //nolint:tparallel // the cases run in order before the later calls of the same function
	t.Parallel()
	// The cases run in order before the later calls of the same function, so each also checks that a call keeps
	// nothing from the last
	for pt, exp := range map[order.PriceType]string{
		order.LastPrice:  ReferencePriceTypeLastPrice,
		order.MarkPrice:  ReferencePriceTypeMarkPrice,
		order.IndexPrice: ReferencePriceTypeIndexPrice,
	} {
		t.Run(pt.String(), func(t *testing.T) {
			got, err := referencePriceType(pt)
			require.NoErrorf(t, err, "referencePriceType must not error for %s", pt)
			assert.Equalf(t, exp, got, "referencePriceType should map %s", pt)
		})
	}
	_, err := referencePriceType(order.UnknownPriceType)
	assert.ErrorIs(t, err, errInvalidPriceType, "referencePriceType should refuse an unknown price type")
}

// testSubmitResponse returns the submit response of a submitted order placed with an order ID, its wall-clock times
// cleared
func testSubmitResponse(t *testing.T, s *order.Submit, orderID string) *order.SubmitResponse {
	t.Helper()
	exp, err := s.DeriveSubmitResponse(orderID)
	require.NoError(t, err, "DeriveSubmitResponse must not error")
	exp.Date, exp.LastUpdated = time.Time{}, time.Time{}
	return exp
}

// clearSubmitTimes checks a submit response is timed and clears its wall-clock times
func clearSubmitTimes(t *testing.T, sr *order.SubmitResponse) {
	t.Helper()
	assert.NotZero(t, sr.Date, "The submit response should be dated")
	assert.NotZero(t, sr.LastUpdated, "The submit response should be timed")
	sr.Date, sr.LastUpdated = time.Time{}, time.Time{}
}

func TestSubmitOrder(t *testing.T) {
	t.Parallel()
	_, err := e.SubmitOrder(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrSubmissionIsNil, "SubmitOrder must refuse a nil order")

	ex, received := newRoutesServerExchange(t, map[string]testRoute{"private/advanced/create-order": testResult(advancedOrderIDResult)})
	trigger := testTriggerSubmit()
	trigger.ClientOrderID = ""
	got, err := ex.SubmitOrder(t.Context(), trigger)
	require.NoError(t, err, "SubmitOrder must not error for a trigger order")
	clearSubmitTimes(t, got)
	exp := testSubmitResponse(t, trigger, "5755600460443882762")
	exp.ClientOrderID = "c5f682ed-7108-4f1c-b755-972fcdca0f02"
	assert.Equal(t, exp, got, "SubmitOrder should return the client order ID Crypto.com gave an order placed without one")
	expRequests := []testRequest{{
		Method: "private/advanced/create-order",
		Params: `{"instrument_name":"CRO_USD","side":"SELL","type":"STOP_LIMIT","quantity":"10","price":"0.0279","ref_price":"0.028","ref_price_type":"LAST_PRICE"}`,
	}}
	assert.Equal(t, expRequests, received(), "SubmitOrder should place a trigger order with the advanced order methods")

	// Crypto.com answers before matching an order, so a market order is reported new rather than filled
	ex, _ = newRoutesServerExchange(t, map[string]testRoute{"private/create-order": testResult(`{"order_id":"1","client_oid":"market"}`)})
	got, err = ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Type: order.Market, Side: order.Sell, Pair: testSpotPair, AssetType: asset.Spot, Amount: 0.001, ClientOrderID: "market"})
	require.NoError(t, err, "SubmitOrder must not error for a market order")
	assert.Equal(t, order.New, got.Status, "SubmitOrder should report a market order new, as Crypto.com answers before matching it")

	// An isolated margin order names the instrument's isolated position, listed after its cross margin position, as
	// Crypto.com opens a new isolated position for an order naming none; the cases run in order, as they set ex,
	// received, err and expRequests, and SubmitOrder is called again below
	for _, tc := range []struct {
		name      string
		positions testRoute
		params    string
	}{
		{
			name:      "with an isolated position open",
			positions: testPositionRoutes["private/get-positions"],
			params:    `{"instrument_name":"BTCUSD-PERP","side":"SELL","type":"MARKET","quantity":"0.0002","client_oid":"close","exec_inst":["REDUCE_ONLY","ISOLATED_MARGIN"],"isolation_id":"19848526"}`,
		},
		{
			name:      "without an isolated position",
			positions: testResult(`{"data":[{"quantity":"-0.1984","instrument_name":"BTCUSD-PERP","type":"PERPETUAL_SWAP","isolation_id":"0"}]}`),
			params:    `{"instrument_name":"BTCUSD-PERP","side":"SELL","type":"MARKET","quantity":"0.0002","client_oid":"close","exec_inst":["REDUCE_ONLY","ISOLATED_MARGIN"]}`,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex, received = newRoutesServerExchange(t, map[string]testRoute{
				"private/get-positions": tc.positions,
				"private/create-order":  testResult(`{"order_id":"1","client_oid":"close"}`),
			})
			_, err = ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Type: order.Market, Side: order.Sell, Pair: testPerpetualPair, AssetType: asset.PerpetualSwap, Amount: 0.0002, ReduceOnly: true, MarginType: margin.Isolated, ClientOrderID: "close"})
			require.NoErrorf(t, err, "SubmitOrder must not error for an isolated margin order %s", tc.name)
			expRequests = []testRequest{
				{Method: "private/get-positions", Params: `{"instrument_name":"BTCUSD-PERP"}`},
				{Method: "private/create-order", Params: tc.params},
			}
			assert.Equalf(t, expRequests, received(), "SubmitOrder should look up the instrument's isolated position for an isolated margin order %s", tc.name)
		})
	}

	// An isolated margin order whose isolated position cannot be looked up is not placed, as it could open a second one
	ex, received = newRoutesServerExchange(t, map[string]testRoute{
		"private/get-positions": func(string) (string, *APIError) { return "", &APIError{Code: 50001, Message: "INTERNAL_SERVER_ERROR"} },
		"private/create-order":  testResult(`{"order_id":"1","client_oid":"close"}`),
	})
	_, err = ex.SubmitOrder(t.Context(), &order.Submit{Exchange: ex.Name, Type: order.Market, Side: order.Sell, Pair: testPerpetualPair, AssetType: asset.PerpetualSwap, Amount: 0.0002, ReduceOnly: true, MarginType: margin.Isolated, ClientOrderID: "close"})
	var lookupErr *APIError
	require.ErrorAs(t, err, &lookupErr, "SubmitOrder must return the error looking up the isolated position")
	assert.Equal(t, []testRequest{{Method: "private/get-positions", Params: `{"instrument_name":"BTCUSD-PERP"}`}}, received(), "SubmitOrder should not place an isolated margin order whose isolated position it could not look up")

	// A parallel subtest waits for its parent to return, so these follow the cases above
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		s := testSubmit()
		if !mockTests || e.HTTPRecording {
			sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
			s.ClientOrderID = newTradingTestClientOrderID()
		}
		got, err := e.SubmitOrder(t.Context(), s)
		require.NoError(t, err, "SubmitOrder must not error")
		if !mockTests || e.HTTPRecording {
			cancelTradingOrderAfterTest(t, got.OrderID)
			return
		}
		clearSubmitTimes(t, got)
		assert.Equal(t, testSubmitResponse(t, s, tradingTestOrderID), got, "SubmitOrder should return the order's ID")

		trigger := testTriggerSubmit()
		trigger.TriggerPriceType = order.UnknownPriceType
		_, err = e.SubmitOrder(t.Context(), trigger)
		require.ErrorIs(t, err, errInvalidPriceType, "SubmitOrder must refuse an order it cannot place")
	})

	t.Run("refuses a sell stop triggering as the price rises before any request", func(t *testing.T) {
		t.Parallel()
		refuser, refused := newRoutesServerExchange(t, nil)
		s := testTriggerSubmit()
		s.Exchange, s.StopDirection = refuser.Name, order.StopUp
		_, err := refuser.SubmitOrder(t.Context(), s)
		assert.ErrorIs(t, err, errStopDirectionUnsupported, "SubmitOrder should refuse a sell stop triggering as the price rises")
		assert.Empty(t, refused(), "SubmitOrder should send no request for a stop direction it refuses")
	})

	t.Run("refuses an order on a margin type its asset does not trade on before any request", func(t *testing.T) {
		t.Parallel()
		// The margin types the RPC server parses, each refused for one of the assets
		refusedTypes := map[asset.Item][]string{
			asset.Spot:          {"isolated", "multi", "cross", "crossed", "spot_isolated"},
			asset.Margin:        {"isolated", "spot_isolated", "cash"},
			asset.PerpetualSwap: {"spot_isolated", "cash"},
		}
		pairs := map[asset.Item]currency.Pair{asset.Spot: testSpotPair, asset.Margin: testSpotPair, asset.PerpetualSwap: testPerpetualPair}
		for a, names := range refusedTypes {
			for _, name := range names {
				t.Run(a.String()+" on "+name, func(t *testing.T) {
					t.Parallel()
					mt, err := margin.StringToMarginType(name)
					require.NoErrorf(t, err, "StringToMarginType must parse %q", name)
					refuser, refused := newRoutesServerExchange(t, nil)
					s := &order.Submit{Exchange: refuser.Name, Type: order.Limit, Side: order.Buy, Pair: pairs[a], AssetType: a, Price: 50000, Amount: 0.001, ClientOrderID: "margin_type", MarginType: mt}
					_, err = refuser.SubmitOrder(t.Context(), s)
					assert.ErrorIsf(t, err, margin.ErrMarginTypeUnsupported, "SubmitOrder should refuse a %s order on margin type %q", a, name)
					assert.Empty(t, refused(), "SubmitOrder should send no request for an order on a margin type it refuses")
				})
			}
		}
	})
}

func TestSubmitOrderWith(t *testing.T) {
	t.Parallel()
	t.Run("an older order's update keeps a reused client order ID tracked", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		older := []byte(`{"id":-1,"method":"subscribe","code":0,"result":{"subscription":"user.order","channel":"user.order","data":[{"order_id":"101","client_oid":"shared","instrument_name":"BTC_USD","exec_inst":["MARGIN_ORDER"],"side":"BUY","order_type":"LIMIT","status":"FILLED","quantity":"0.001","limit_price":"50000"}]}}`)
		require.NoError(t, ex.wsHandleChannelData(t.Context(), nil, older), "the older order's update must be handled")
		placing := func(_ context.Context, r *CreateOrderRequest) (*OrderIDResponse, error) {
			assert.NoError(t, ex.wsHandleChannelData(t.Context(), nil, older), "the older order's update should be handled while the new order is in flight")
			filled, err := ex.userTradeFill(&WebsocketUserTrade{OrderID: "102", ClientOrderID: r.ClientOrderID, InstrumentName: "BTC_USD", Side: "BUY"})
			if assert.NoError(t, err, "userTradeFill should not error for the new order's early trade") {
				assert.Equal(t, asset.Margin, filled.AssetType, "the new margin order's trade arriving before its order ID should still be filled as margin")
			}
			return &OrderIDResponse{OrderID: "102", ClientOrderID: r.ClientOrderID}, nil
		}
		_, err := ex.submitOrderWith(t.Context(), &order.Submit{Exchange: ex.Name, Type: order.Limit, Side: order.Buy, Pair: testSpotPair, AssetType: asset.Margin, Price: 50000, Amount: 0.001, ClientOrderID: "shared"}, placing, nil)
		require.NoError(t, err, "submitOrderWith must not error")
		assert.True(t, ex.isMarginOrder("101", "", "BTC_USD", "BUY"), "the older margin order should stay tracked by its order ID")
		assert.True(t, ex.isMarginOrder("102", "", "BTC_USD", "BUY"), "the new margin order should be tracked by its order ID")
		assert.False(t, ex.isMarginOrder("", "shared", "BTC_USD", "BUY"), "the reused client order ID should no longer be tracked once the new order's ID is known")
	})
	for _, tc := range []struct {
		name    string
		answer  func(context.Context, *CreateOrderRequest) (*OrderIDResponse, error)
		refused bool
	}{
		{name: "answered", answer: func(_ context.Context, r *CreateOrderRequest) (*OrderIDResponse, error) {
			return &OrderIDResponse{OrderID: "202", ClientOrderID: r.ClientOrderID}, nil
		}},
		{name: "refused as a duplicate", refused: true, answer: func(context.Context, *CreateOrderRequest) (*OrderIDResponse, error) {
			return nil, &APIError{Code: 204, Message: "DUPLICATE_CLORDID"}
		}},
	} {
		t.Run("a margin order sharing the client order ID "+tc.name+" while the order is in flight", func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			s := order.Submit{Exchange: ex.Name, Type: order.Limit, Side: order.Buy, Pair: testSpotPair, AssetType: asset.Margin, Price: 50000, Amount: 0.001, ClientOrderID: "shared"}
			placing := func(_ context.Context, r *CreateOrderRequest) (*OrderIDResponse, error) {
				other := s
				_, err := ex.submitOrderWith(t.Context(), &other, tc.answer, nil)
				if tc.refused {
					var apiErr *APIError
					assert.ErrorAs(t, err, &apiErr, "submitOrderWith should return Crypto.com's refusal of the other order")
				} else {
					assert.NoError(t, err, "submitOrderWith should not error for the other order")
				}
				filled, err := ex.userTradeFill(&WebsocketUserTrade{OrderID: "201", ClientOrderID: r.ClientOrderID, InstrumentName: "BTC_USD", Side: "BUY"})
				if assert.NoError(t, err, "userTradeFill should not error for the order's early trade") {
					assert.Equal(t, asset.Margin, filled.AssetType, "the margin order's trade arriving before its order ID should be filled as margin")
				}
				return &OrderIDResponse{OrderID: "201", ClientOrderID: r.ClientOrderID}, nil
			}
			_, err := ex.submitOrderWith(t.Context(), &s, placing, nil)
			require.NoError(t, err, "submitOrderWith must not error")
			assert.True(t, ex.isMarginOrder("201", "", "BTC_USD", "BUY"), "the margin order should be tracked by its order ID")
			assert.False(t, ex.isMarginOrder("", "shared", "BTC_USD", "BUY"), "the client order ID should no longer be tracked once both orders' outcomes are known")
		})
	}
	for _, tc := range []struct {
		name string
		err  error
	}{
		{name: "answered"},
		{name: "refused", err: &APIError{Code: 306, Message: "INSUFFICIENT_AVAILABLE_BALANCE"}},
	} {
		t.Run("a spot order "+tc.name+" while a margin order sent with its client order ID awaits its order ID", func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			placing := func(_ context.Context, r *CreateOrderRequest) (*OrderIDResponse, error) {
				ex.trackClientOrderID(asset.Margin, r.ClientOrderID, "BTC_USD", "BUY")
				if tc.err != nil {
					return nil, tc.err
				}
				return &OrderIDResponse{OrderID: "301", ClientOrderID: r.ClientOrderID}, nil
			}
			_, err := ex.submitOrderWith(t.Context(), &order.Submit{Exchange: ex.Name, Type: order.Limit, Side: order.Buy, Pair: testSpotPair, AssetType: asset.Spot, Price: 50000, Amount: 0.001, ClientOrderID: "mixed"}, placing, nil)
			require.ErrorIs(t, err, tc.err, "submitOrderWith must return the spot order's outcome")
			assert.True(t, ex.isMarginOrder("302", "mixed", "BTC_USD", "BUY"), "submitOrderWith should leave the client order ID tracked for the margin order awaiting its order ID")
		})
		t.Run("a spot order "+tc.name+" after a margin order sent with its client order ID, which awaits its outcome", func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			ex.trackClientOrderID(asset.Margin, "mixed", "BTC_USD", "BUY")
			placing := func(_ context.Context, r *CreateOrderRequest) (*OrderIDResponse, error) {
				assert.False(t, ex.isMarginOrder("", r.ClientOrderID, "BTC_USD", "BUY"), "the spot order's trades arriving before its order ID should be filled as spot")
				if tc.err != nil {
					return nil, tc.err
				}
				return &OrderIDResponse{OrderID: "301", ClientOrderID: r.ClientOrderID}, nil
			}
			_, err := ex.submitOrderWith(t.Context(), &order.Submit{Exchange: ex.Name, Type: order.Limit, Side: order.Buy, Pair: testSpotPair, AssetType: asset.Spot, Price: 50000, Amount: 0.001, ClientOrderID: "mixed"}, placing, nil)
			require.ErrorIs(t, err, tc.err, "submitOrderWith must return the spot order's outcome")
			assert.True(t, ex.isMarginOrder("302", "mixed", "BTC_USD", "BUY"), "submitOrderWith should leave the client order ID tracked for the margin order awaiting its outcome")
		})
	}
	t.Run("a margin order read while its answer replaces its client order ID", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		for range 200 {
			ex.marginOrders.Clear()
			// The order is read from when it is sent, tracked by its client order ID, until its answer is tracked
			var stop func()
			placing := func(_ context.Context, r *CreateOrderRequest) (*OrderIDResponse, error) {
				stop = readMarginOrder(t, ex, "m1", r.ClientOrderID, "BTC_USD", "BUY")
				return &OrderIDResponse{OrderID: "m1", ClientOrderID: r.ClientOrderID}, nil
			}
			_, err := ex.submitOrderWith(t.Context(), &order.Submit{Exchange: ex.Name, Type: order.Limit, Side: order.Buy, Pair: testSpotPair, AssetType: asset.Margin, Price: 50000, Amount: 0.001, ClientOrderID: "c1"}, placing, nil)
			require.NoError(t, err, "submitOrderWith must not error")
			stop()
		}
	})
	t.Run("orders sharing a client order ID on other instruments and sides", func(t *testing.T) {
		t.Parallel()
		// sharedSend is an order sent with client order ID shared while the orders sent before it await their answers, and
		// answered with orderID, or refused as a duplicate
		type sharedSend struct {
			a       asset.Item
			pair    currency.Pair
			side    order.Side
			trigger bool
			orderID string
			refused bool
		}
		for _, tc := range []struct {
			name  string
			sends []sharedSend
			// inFlight has the trade arrive while the last order sent awaits its answer, else once it is answered
			inFlight bool
			trade    WebsocketUserTrade
			exp      asset.Item
		}{
			{
				name:  "a spot order's trade, once a spot order on its instrument is refused behind a margin order on another",
				sends: []sharedSend{{a: asset.Spot, pair: testSpotPair, side: order.Buy, orderID: "101"}, {a: asset.Margin, pair: spotETHUSD, side: order.Buy, orderID: "202"}, {a: asset.Spot, pair: testSpotPair, side: order.Buy, refused: true}},
				trade: WebsocketUserTrade{OrderID: "101", ClientOrderID: "shared", InstrumentName: "BTC_USD", Side: "BUY"},
				exp:   asset.Spot,
			},
			{
				name:  "a spot order's trade, once a spot order on its side is refused behind a margin order on the other",
				sends: []sharedSend{{a: asset.Spot, pair: testSpotPair, side: order.Buy, orderID: "101"}, {a: asset.Margin, pair: testSpotPair, side: order.Sell, orderID: "202"}, {a: asset.Spot, pair: testSpotPair, side: order.Buy, refused: true}},
				trade: WebsocketUserTrade{OrderID: "101", ClientOrderID: "shared", InstrumentName: "BTC_USD", Side: "BUY"},
				exp:   asset.Spot,
			},
			{
				name:  "a spot trigger order's triggered order's trade by its exchange order ID, once the trigger order is placed behind a margin order on another instrument",
				sends: []sharedSend{{a: asset.Margin, pair: spotETHUSD, side: order.Buy, orderID: "202"}, {a: asset.Spot, pair: testSpotPair, side: order.Buy, trigger: true, orderID: "103"}},
				trade: WebsocketUserTrade{OrderID: "303", ClientOrderID: "shared", InstrumentName: "BTC_USD", Side: "BUY"},
				exp:   asset.Spot,
			},
			{
				name:     "a margin order's trade, while a spot order on another instrument sent behind it awaits its answer",
				sends:    []sharedSend{{a: asset.Margin, pair: spotETHUSD, side: order.Buy, orderID: "202"}, {a: asset.Spot, pair: testSpotPair, side: order.Buy, orderID: "101"}},
				inFlight: true,
				trade:    WebsocketUserTrade{OrderID: "202", ClientOrderID: "shared", InstrumentName: "ETH_USD", Side: "BUY"},
				exp:      asset.Margin,
			},
			{
				name:     "a margin trigger order's triggered order's trade, while the trigger order awaits its answer",
				sends:    []sharedSend{{a: asset.Margin, pair: testSpotPair, side: order.Buy, trigger: true, orderID: "103"}},
				inFlight: true,
				trade:    WebsocketUserTrade{OrderID: "303", ClientOrderID: "shared", InstrumentName: "BTC_USD", Side: "BUY"},
				exp:      asset.Margin,
			},
			{
				name:     "a margin order's trade, while it awaits its answer, of an order submitted on a pair without a delimiter as a bid",
				sends:    []sharedSend{{a: asset.Margin, pair: currency.NewBTCUSD(), side: order.Bid, orderID: "202"}},
				inFlight: true,
				trade:    WebsocketUserTrade{OrderID: "202", ClientOrderID: "shared", InstrumentName: "BTC_USD", Side: "BUY"},
				exp:      asset.Margin,
			},
			{
				name:     "a spot trigger order's triggered order's trade, while the trigger order sent behind a margin order on its instrument and side awaits its answer",
				sends:    []sharedSend{{a: asset.Margin, pair: testSpotPair, side: order.Buy, orderID: "202"}, {a: asset.Spot, pair: testSpotPair, side: order.Buy, trigger: true, orderID: "103"}},
				inFlight: true,
				trade:    WebsocketUserTrade{OrderID: "303", ClientOrderID: "shared", InstrumentName: "BTC_USD", Side: "BUY"},
				exp:      asset.Spot,
			},
			{
				name:     "a margin trigger order's triggered order's trade, while the trigger order, submitted on a pair without a delimiter as a bid, awaits its answer",
				sends:    []sharedSend{{a: asset.Margin, pair: currency.NewBTCUSD(), side: order.Bid, trigger: true, orderID: "103"}},
				inFlight: true,
				trade:    WebsocketUserTrade{OrderID: "303", ClientOrderID: "shared", InstrumentName: "BTC_USD", Side: "BUY"},
				exp:      asset.Margin,
			},
			{
				name:     "a spot trigger order's triggered order's trade, while the trigger order, submitted on a pair without a delimiter as a bid behind a margin order on its instrument and side, awaits its answer",
				sends:    []sharedSend{{a: asset.Margin, pair: testSpotPair, side: order.Buy, orderID: "202"}, {a: asset.Spot, pair: currency.NewBTCUSD(), side: order.Bid, trigger: true, orderID: "103"}},
				inFlight: true,
				trade:    WebsocketUserTrade{OrderID: "303", ClientOrderID: "shared", InstrumentName: "BTC_USD", Side: "BUY"},
				exp:      asset.Spot,
			},
			{
				name:     "a spot order's trade, while the order, submitted on a pair without a delimiter as a bid behind a margin order on its instrument and side, awaits its answer",
				sends:    []sharedSend{{a: asset.Margin, pair: testSpotPair, side: order.Buy, orderID: "202"}, {a: asset.Spot, pair: currency.NewBTCUSD(), side: order.Bid, orderID: "101"}},
				inFlight: true,
				trade:    WebsocketUserTrade{OrderID: "101", ClientOrderID: "shared", InstrumentName: "BTC_USD", Side: "BUY"},
				exp:      asset.Spot,
			},
			{
				name:     "a spot order's trade naming its instrument and side in lower case, while the order sent behind a margin order on its instrument and side awaits its answer",
				sends:    []sharedSend{{a: asset.Margin, pair: testSpotPair, side: order.Buy, orderID: "202"}, {a: asset.Spot, pair: testSpotPair, side: order.Buy, orderID: "101"}},
				inFlight: true,
				trade:    WebsocketUserTrade{OrderID: "101", ClientOrderID: "shared", InstrumentName: "btc_usd", Side: "buy"},
				exp:      asset.Spot,
			},
			{
				name:     "a margin order's trade, while it awaits its answer, of an order submitted on a pair with a dash as an ask",
				sends:    []sharedSend{{a: asset.Margin, pair: currency.NewBTCUSD().Format(currency.PairFormat{Uppercase: true, Delimiter: currency.DashDelimiter}), side: order.Ask, orderID: "202"}},
				inFlight: true,
				trade:    WebsocketUserTrade{OrderID: "202", ClientOrderID: "shared", InstrumentName: "BTC_USD", Side: "SELL"},
				exp:      asset.Margin,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newTestExchange(t)
				var filled bool
				fillTrade := func() {
					filled = true
					got, err := ex.userTradeFill(&tc.trade)
					if assert.NoError(t, err, "userTradeFill should not error") {
						assert.Equal(t, tc.exp, got.AssetType, "userTradeFill should fill the trade as the asset its own order trades as")
					}
				}
				var place func(i int)
				place = func(i int) {
					send, last := tc.sends[i], i == len(tc.sends)-1
					answer := func() (*OrderIDResponse, error) {
						switch {
						case !last:
							place(i + 1)
						case tc.inFlight:
							fillTrade()
						}
						if send.refused {
							return nil, &APIError{Code: 204, Message: "DUPLICATE_CLORDID"}
						}
						return &OrderIDResponse{OrderID: send.orderID, ClientOrderID: "shared"}, nil
					}
					s := &order.Submit{Exchange: ex.Name, Type: order.Limit, Side: send.side, Pair: send.pair, AssetType: send.a, Price: 50000, Amount: 0.001, ClientOrderID: "shared"}
					if send.trigger {
						s.Type, s.TriggerPrice = order.StopLimit, 49500
					}
					_, err := ex.submitOrderWith(t.Context(), s,
						func(context.Context, *CreateOrderRequest) (*OrderIDResponse, error) { return answer() },
						func(context.Context, *CreateAdvancedOrderRequest) (*OrderIDResponse, error) { return answer() })
					if send.refused {
						var apiErr *APIError
						assert.ErrorAs(t, err, &apiErr, "submitOrderWith should return Crypto.com's refusal")
					} else {
						assert.NoError(t, err, "submitOrderWith should not error")
					}
					if last && !tc.inFlight {
						fillTrade()
					}
				}
				place(0)
				require.True(t, filled, "the trade must be filled")
			})
		}
	})
	t.Run("a margin order's trade while the order awaits its answer", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			submit order.Submit
		}{
			{name: "a market order by notional with a client order ID in mixed case", submit: order.Submit{Type: order.Market, Side: order.Buy, Pair: currency.NewBTCUSD(), AssetType: asset.Margin, ClientOrderID: "CaseA", QuoteAmount: 25}},
			{name: "a trigger order going long with a generated client order ID", submit: order.Submit{Type: order.StopLimit, Side: order.Long, Pair: testSpotPair, AssetType: asset.Margin, TriggerPrice: 49500, Price: 50000, Amount: 0.001}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newTestExchange(t)
				tc.submit.Exchange = ex.Name
				var filled bool
				answer := func(clientOrderID, orderID string) *OrderIDResponse {
					require.NotEmpty(t, clientOrderID, "the request must carry a client order ID")
					got, err := ex.userTradeFill(&WebsocketUserTrade{OrderID: "101", ClientOrderID: clientOrderID, InstrumentName: "BTC_USD", Side: "BUY"})
					require.NoError(t, err, "userTradeFill must not error")
					assert.Equal(t, asset.Margin, got.AssetType, "userTradeFill should fill the trade arriving before the order's answer as margin")
					filled = true
					return &OrderIDResponse{OrderID: orderID, ClientOrderID: clientOrderID}
				}
				_, err := ex.submitOrderWith(t.Context(), &tc.submit,
					func(_ context.Context, r *CreateOrderRequest) (*OrderIDResponse, error) {
						return answer(r.ClientOrderID, "101"), nil
					},
					func(_ context.Context, r *CreateAdvancedOrderRequest) (*OrderIDResponse, error) {
						return answer(r.ClientOrderID, "103"), nil
					})
				require.NoError(t, err, "submitOrderWith must not error")
				assert.True(t, filled, "the trade should be filled before the order's answer")
			})
		}
	})
	ex := newTestExchange(t)
	// placing records the order sent and whether its client order ID was tracked as a margin order's when it was sent,
	// then answers it with orderID, or with err
	var sent *CreateOrderRequest
	var trackedWhenSent bool
	placing := func(orderID string, err error) func(context.Context, *CreateOrderRequest) (*OrderIDResponse, error) {
		return func(_ context.Context, r *CreateOrderRequest) (*OrderIDResponse, error) {
			sent, trackedWhenSent = r, ex.isMarginOrder("", r.ClientOrderID, "BTC_USD", "BUY")
			if err != nil {
				return nil, err
			}
			return &OrderIDResponse{OrderID: orderID, ClientOrderID: r.ClientOrderID}, nil
		}
	}
	s := &order.Submit{Exchange: ex.Name, Type: order.Limit, Side: order.Buy, Pair: testSpotPair, AssetType: asset.Margin, Price: 50000, Amount: 0.001}
	got, err := ex.submitOrderWith(t.Context(), s, placing("9", nil), nil)
	require.NoError(t, err, "submitOrderWith must not error for a margin order")
	require.NotEmpty(t, sent.ClientOrderID, "submitOrderWith must give a margin order without a client order ID one")
	assert.Equal(t, sent.ClientOrderID, got.ClientOrderID, "submitOrderWith should report the client order ID it gave the order")
	assert.True(t, trackedWhenSent, "submitOrderWith should track a margin order by its client order ID before placing it, as its trades can arrive first")
	assert.True(t, ex.isMarginOrder("9", "", "BTC_USD", "BUY"), "submitOrderWith should track a placed margin order by its order ID")
	assert.False(t, ex.isMarginOrder("", sent.ClientOrderID, "BTC_USD", "BUY"), "submitOrderWith should stop tracking a placed margin order by its client order ID, which other orders can share, once its order ID is known")

	// A spot order reusing the client order ID is tracked as no margin order, and the margin order still by its order ID
	s.AssetType, s.ClientOrderID = asset.Spot, sent.ClientOrderID
	_, err = ex.submitOrderWith(t.Context(), s, placing("10", nil), nil)
	require.NoError(t, err, "submitOrderWith must not error for a spot order")
	assert.False(t, trackedWhenSent, "submitOrderWith should not track a client order ID a spot order reuses when placing it")
	assert.False(t, ex.isMarginOrder("10", s.ClientOrderID, "BTC_USD", "BUY"), "submitOrderWith should track a placed spot order as no margin order")
	assert.True(t, ex.isMarginOrder("9", s.ClientOrderID, "BTC_USD", "BUY"), "the margin order should still be tracked by its order ID")

	// A margin order Crypto.com refuses is no longer tracked by its client order ID
	s.AssetType, s.ClientOrderID = asset.Margin, "refused"
	_, err = ex.submitOrderWith(t.Context(), s, placing("", &APIError{Code: 306, Message: "INSUFFICIENT_AVAILABLE_BALANCE"}), nil)
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr, "submitOrderWith must return Crypto.com's refusal")
	assert.True(t, trackedWhenSent, "submitOrderWith should track a margin order by its client order ID before placing it")
	assert.False(t, ex.isMarginOrder("", "refused", "BTC_USD", "BUY"), "submitOrderWith should stop tracking the client order ID of an order Crypto.com refused")

	// A margin order its own checks refuse is neither sent nor tracked by its client order ID
	s.ClientOrderID = strings.Repeat("c", 37)
	_, err = ex.submitOrderWith(t.Context(), s, placing("", nil), nil)
	require.ErrorIs(t, err, errClientOrderIDTooLong, "submitOrderWith must refuse a client order ID of 37 characters")
	assert.False(t, ex.isMarginOrder("", s.ClientOrderID, "BTC_USD", "BUY"), "submitOrderWith should not track the client order ID of an order its checks refuse")

	// A margin order whose request fails otherwise may have been placed, so is still tracked
	s.ClientOrderID = "unknown"
	_, err = ex.submitOrderWith(t.Context(), s, placing("", context.Canceled), nil)
	require.ErrorIs(t, err, context.Canceled, "submitOrderWith must return the request's error")
	assert.True(t, ex.isMarginOrder("", "unknown", "BTC_USD", "BUY"), "submitOrderWith should go on tracking the client order ID of an order whose outcome is unknown")

	t.Run("an answer without an order ID leaves the order tracked", func(t *testing.T) {
		t.Parallel()
		exch := newTestExchange(t)
		answer := func(_ context.Context, r *CreateOrderRequest) (*OrderIDResponse, error) {
			return &OrderIDResponse{ClientOrderID: r.ClientOrderID}, nil
		}
		got, err := exch.submitOrderWith(t.Context(), &order.Submit{Exchange: exch.Name, Type: order.Limit, Side: order.Buy, Pair: testSpotPair, AssetType: asset.Margin, Price: 50000, Amount: 0.001, ClientOrderID: "unnumbered"}, answer, nil)
		require.ErrorIs(t, err, order.ErrOrderIDNotSet, "submitOrderWith must refuse an answer without an order ID")
		assert.Nil(t, got, "submitOrderWith should return no response for an answer without an order ID")
		assert.True(t, exch.isMarginOrder("", "unnumbered", "BTC_USD", "BUY"), "submitOrderWith should go on tracking the client order ID of an order whose answer gives no order ID")
	})

	// A spot order reusing that client order ID is tracked behind the margin order until it is placed, as the spot
	// order's trades can arrive first
	s.AssetType = asset.Spot
	_, err = ex.submitOrderWith(t.Context(), s, placing("11", nil), nil)
	require.NoError(t, err, "submitOrderWith must not error for a spot order reusing a client order ID")
	assert.False(t, trackedWhenSent, "submitOrderWith should track a spot order reusing a client order ID as no margin order while placing it")
	assert.False(t, ex.isMarginOrder("11", s.ClientOrderID, "BTC_USD", "BUY"), "submitOrderWith should track a placed spot order as no margin order")
	assert.True(t, ex.isMarginOrder("", s.ClientOrderID, "BTC_USD", "BUY"), "submitOrderWith should leave the client order ID tracked for the margin order whose outcome is unknown once the spot order reusing it is placed")

	t.Run("acknowledgement without the client order ID sent", func(t *testing.T) {
		t.Parallel()
		// A margin order is sent with the client order ID it is given, else one generated for it, and its acknowledgement
		// omits that ID or names another
		for _, tc := range []struct {
			name, clientOrderID, echoed string
			trigger                     bool
		}{
			{name: "given, omitted", clientOrderID: "margin_given"},
			{name: "generated, omitted"},
			{name: "given, another named", clientOrderID: "margin_given", echoed: "other"},
			{name: "generated, another named", echoed: "other"},
			{name: "a trigger order's given, omitted", clientOrderID: "margin_given", trigger: true},
			{name: "a trigger order's generated, omitted", trigger: true},
			{name: "a trigger order's given, another named", clientOrderID: "margin_given", echoed: "other", trigger: true},
			{name: "a trigger order's generated, another named", echoed: "other", trigger: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newTestExchange(t)
				var sentClientOrderID string
				acknowledge := func(_ context.Context, r *CreateOrderRequest) (*OrderIDResponse, error) {
					sentClientOrderID = r.ClientOrderID
					return &OrderIDResponse{OrderID: "41", ClientOrderID: tc.echoed}, nil
				}
				acknowledgeTrigger := func(_ context.Context, r *CreateAdvancedOrderRequest) (*OrderIDResponse, error) {
					sentClientOrderID = r.ClientOrderID
					return &OrderIDResponse{OrderID: "41", ClientOrderID: tc.echoed}, nil
				}
				s := &order.Submit{Exchange: ex.Name, Type: order.Limit, Side: order.Buy, Pair: testSpotPair, AssetType: asset.Margin, Price: 50000, Amount: 0.001, ClientOrderID: tc.clientOrderID}
				if tc.trigger {
					s.Type, s.TriggerPrice = order.StopLimit, 49500
				}
				got, err := ex.submitOrderWith(t.Context(), s, acknowledge, acknowledgeTrigger)
				require.NoError(t, err, "submitOrderWith must not error for an acknowledgement without the client order ID sent")
				require.NotEmpty(t, sentClientOrderID, "submitOrderWith must send a margin order with a client order ID")
				require.Equal(t, cmp.Or(tc.clientOrderID, sentClientOrderID), sentClientOrderID, "submitOrderWith must send a margin order with the client order ID it is given")
				assert.Equal(t, sentClientOrderID, got.ClientOrderID, "submitOrderWith should return the client order ID it sent the margin order with")
				assert.True(t, ex.isMarginOrder("41", "", "BTC_USD", "BUY"), "submitOrderWith should track the placed margin order by its order ID")
				assert.False(t, ex.isMarginOrder("", sentClientOrderID, "BTC_USD", "BUY"), "submitOrderWith should stop tracking the client order ID it sent the margin order with")
			})
		}
	})
}

func TestWebsocketSubmitOrder(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketSubmitOrder(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrSubmissionIsNil, "WebsocketSubmitOrder must refuse a nil order")
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ex, venue := newWebsocketTestExchange(t)
	s := testSubmit()
	s.Exchange = ex.Name
	if !mockTests {
		s.ClientOrderID = newTradingTestClientOrderID()
	}
	got, err := ex.WebsocketSubmitOrder(t.Context(), s)
	require.NoError(t, err, "WebsocketSubmitOrder must not error")
	if !mockTests {
		cancelTradingOrderAfterTest(t, got.OrderID)
		return
	}
	clearSubmitTimes(t, got)
	assert.Equal(t, testSubmitResponse(t, s, tradingTestOrderID), got, "WebsocketSubmitOrder should return the order's ID")
	requests := venue.received("private/create-order")
	require.Len(t, requests, 1, "WebsocketSubmitOrder must send one order")
	assert.JSONEq(t, tradingTestOrderParams, string(requests[0].Params), "WebsocketSubmitOrder should send the order")

	trigger := testTriggerSubmit()
	trigger.Exchange = ex.Name
	got, err = ex.WebsocketSubmitOrder(t.Context(), trigger)
	require.NoError(t, err, "WebsocketSubmitOrder must not error for a trigger order")
	clearSubmitTimes(t, got)
	assert.Equal(t, testSubmitResponse(t, trigger, "5755600460443882762"), got, "WebsocketSubmitOrder should return the trigger order's ID")
	assert.Len(t, venue.received("private/advanced/create-order"), 1, "WebsocketSubmitOrder should place a trigger order with the advanced order methods")

	t.Run("refuses an order on a margin type its asset does not trade on before sending it", func(t *testing.T) {
		t.Parallel()
		refuseEx, refuseVenue := newWebsocketTestExchange(t)
		spotIsolated := testSubmit()
		spotIsolated.Exchange, spotIsolated.Pair, spotIsolated.AssetType, spotIsolated.MarginType = refuseEx.Name, testSpotPair, asset.Margin, margin.SpotIsolated
		_, err := refuseEx.WebsocketSubmitOrder(t.Context(), spotIsolated)
		assert.ErrorIs(t, err, margin.ErrMarginTypeUnsupported, "WebsocketSubmitOrder should refuse a margin order on spot isolated margin")
		assert.Empty(t, refuseVenue.received("private/create-order"), "WebsocketSubmitOrder should send no order on a margin type it refuses")
	})

	t.Run("refuses a sell stop triggering as the price rises before sending it", func(t *testing.T) {
		t.Parallel()
		refuseEx, refuseVenue := newWebsocketTestExchange(t)
		risingStop := testTriggerSubmit()
		risingStop.Exchange, risingStop.StopDirection = refuseEx.Name, order.StopUp
		_, err := refuseEx.WebsocketSubmitOrder(t.Context(), risingStop)
		assert.ErrorIs(t, err, errStopDirectionUnsupported, "WebsocketSubmitOrder should refuse a sell stop triggering as the price rises")
		assert.Empty(t, refuseVenue.received("private/advanced/create-order"), "WebsocketSubmitOrder should send no order for a stop direction it refuses")
	})
}

func TestWebsocketSubmitOrders(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketSubmitOrders(t.Context(), nil)
	require.ErrorIs(t, err, errOrderListEmpty, "WebsocketSubmitOrders must refuse no orders")
	_, err = e.WebsocketSubmitOrders(t.Context(), []*order.Submit{testSubmit(), nil})
	require.ErrorIs(t, err, order.ErrSubmissionIsNil, "WebsocketSubmitOrders must refuse a nil order")
	t.Run("orders placed in a list", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, venue := newWebsocketTestExchange(t)
		orders := []*order.Submit{testSubmit(), testSubmit()}
		orders[1].ClientOrderID = "api_leg2"
		for i, s := range orders {
			s.Exchange = ex.Name
			if !mockTests {
				s.ClientOrderID = newTradingTestClientOrderID() + "-" + strconv.Itoa(i)
			}
		}
		got, err := ex.WebsocketSubmitOrders(t.Context(), orders)
		if !mockTests {
			// Registered ahead of the checks below, which can stop the test, for each order the reply says was placed
			for i := range got {
				if got[i] != nil && got[i].SubmissionError == nil {
					cancelTradingOrderAfterTest(t, got[i].OrderID)
				}
			}
		}
		require.NoError(t, err, "WebsocketSubmitOrders must not error")
		require.Len(t, got, len(orders), "WebsocketSubmitOrders must return a response for every order")
		if !mockTests {
			for i := range got {
				assert.NoErrorf(t, got[i].SubmissionError, "WebsocketSubmitOrders should place order %d", i)
			}
			return
		}
		for i, orderID := range []string{"5755600460443882762", "5755600460443882763"} {
			clearSubmitTimes(t, got[i])
			assert.Equalf(t, testSubmitResponse(t, orders[i], orderID), got[i], "WebsocketSubmitOrders should return order %d's ID", i)
		}
		requests := venue.received("private/create-order-list")
		require.Len(t, requests, 1, "WebsocketSubmitOrders must send the orders in one list")
		assert.JSONEq(t, `{"contingency_type":"LIST","order_list":[`+tradingTestOrderParams+`,`+strings.Replace(tradingTestOrderParams, tradingTestOrderClientOrderID, "api_leg2", 1)+`]}`, string(requests[0].Params), "WebsocketSubmitOrders should send the orders in a list")
	})
	// The cases below set the mock websocket's answers and refusals, which Crypto.com cannot be made to give
	if !mockTests {
		return
	}
	t.Run("refuses an order on a margin type its asset does not trade on before sending any list", func(t *testing.T) {
		t.Parallel()
		refuseEx, refuseVenue := newWebsocketTestExchange(t)
		valid, spotIsolated := testSubmit(), testSubmit()
		valid.Exchange = refuseEx.Name
		spotIsolated.Exchange, spotIsolated.Pair, spotIsolated.AssetType, spotIsolated.MarginType = refuseEx.Name, testSpotPair, asset.Margin, margin.SpotIsolated
		spotIsolated.ClientOrderID = "spot_isolated"
		_, err := refuseEx.WebsocketSubmitOrders(t.Context(), []*order.Submit{valid, spotIsolated})
		assert.ErrorIs(t, err, margin.ErrMarginTypeUnsupported, "WebsocketSubmitOrders should refuse a margin order on spot isolated margin")
		assert.Empty(t, refuseVenue.received("private/create-order-list"), "WebsocketSubmitOrders should send no list holding an order on a margin type it refuses")
	})
	t.Run("refuses a sell stop triggering as the price rises before sending any list", func(t *testing.T) {
		t.Parallel()
		refuseEx, refuseVenue := newWebsocketTestExchange(t)
		fallingStop, risingStop := testTriggerSubmit(), testTriggerSubmit()
		fallingStop.Exchange = refuseEx.Name
		risingStop.Exchange, risingStop.ClientOrderID, risingStop.StopDirection = refuseEx.Name, "rising_stop", order.StopUp
		_, err := refuseEx.WebsocketSubmitOrders(t.Context(), []*order.Submit{fallingStop, risingStop})
		assert.ErrorIs(t, err, errStopDirectionUnsupported, "WebsocketSubmitOrders should refuse a sell stop triggering as the price rises")
		assert.Empty(t, refuseVenue.received("private/advanced/create-order-list"), "WebsocketSubmitOrders should send no list holding a stop direction it refuses")
	})
	t.Run("refuses a sell stop triggering as the price rises before sending the list of orders beside it", func(t *testing.T) {
		t.Parallel()
		refuseEx, refuseVenue := newWebsocketTestExchange(t)
		limitOrder, risingStop := testSubmit(), testTriggerSubmit()
		limitOrder.Exchange = refuseEx.Name
		risingStop.Exchange, risingStop.ClientOrderID, risingStop.StopDirection = refuseEx.Name, "rising_stop", order.StopUp
		_, err := refuseEx.WebsocketSubmitOrders(t.Context(), []*order.Submit{limitOrder, risingStop})
		assert.ErrorIs(t, err, errStopDirectionUnsupported, "WebsocketSubmitOrders should refuse a sell stop triggering as the price rises")
		assert.Empty(t, refuseVenue.received("private/create-order-list"), "WebsocketSubmitOrders should send no list of orders beside a stop direction it refuses")
		assert.Empty(t, refuseVenue.received("private/advanced/create-order-list"), "WebsocketSubmitOrders should send no list holding a stop direction it refuses")
	})
	t.Run("tracks margin orders", func(t *testing.T) {
		t.Parallel()
		ex, venue := newWebsocketTestExchange(t)
		marginOrder := func(clientOrderID string) *order.Submit {
			return &order.Submit{Exchange: ex.Name, Type: order.Limit, Side: order.Buy, Pair: testSpotPair, AssetType: asset.Margin, Price: 50000, Amount: 0.001, ClientOrderID: clientOrderID}
		}
		spot := marginOrder("spot_placed")
		spot.AssetType = asset.Spot
		trigger := marginOrder("margin_trigger")
		trigger.Type, trigger.Price, trigger.TriggerPrice = order.StopLimit, 49000, 49500
		var trackedWhenSent, triggerTrackedWhenSent, listTrackedWhenNextSent atomic.Bool
		venue.beforeAnswering("private/create-order-list", func() { trackedWhenSent.Store(ex.isMarginOrder("", "margin_placed", "BTC_USD", "BUY")) })
		venue.beforeAnswering("private/advanced/create-order-list", func() {
			triggerTrackedWhenSent.Store(ex.isMarginOrder("", "margin_trigger", "BTC_USD", "BUY"))
			listTrackedWhenNextSent.Store(ex.isMarginOrder("11", "", "BTC_USD", "BUY"))
		})
		venue.respond("private/create-order-list", `[{"code":0,"index":0,"client_oid":"margin_placed","order_id":"11"},{"code":318,"index":1,"message":"EXCEEDS_MAX_ALLOWED_ORDERS"},{"code":0,"index":2,"client_oid":"spot_placed","order_id":"13"}]`)
		venue.respond("private/advanced/create-order-list", `[{"code":0,"index":0,"client_oid":"margin_trigger","order_id":"21"}]`)
		_, err := ex.WebsocketSubmitOrders(t.Context(), []*order.Submit{marginOrder("margin_placed"), marginOrder("margin_rejected"), spot, trigger})
		require.NoError(t, err, "WebsocketSubmitOrders must not error")
		assert.True(t, trackedWhenSent.Load(), "WebsocketSubmitOrders should track a margin order by its client order ID before placing it, as its trades can arrive first")
		assert.True(t, triggerTrackedWhenSent.Load(), "WebsocketSubmitOrders should track a margin trigger order by its client order ID before placing it")
		assert.True(t, listTrackedWhenNextSent.Load(), "WebsocketSubmitOrders should track a list's placed orders by their order IDs before sending the next list")
		assert.True(t, ex.isMarginOrder("11", "", "BTC_USD", "BUY"), "WebsocketSubmitOrders should track a placed margin order by its order ID")
		assert.False(t, ex.isMarginOrder("", "margin_placed", "BTC_USD", "BUY"), "WebsocketSubmitOrders should stop tracking a placed margin order by its client order ID, which other orders can share, once its order ID is known")
		assert.False(t, ex.isMarginOrder("", "margin_rejected", "BTC_USD", "BUY"), "WebsocketSubmitOrders should stop tracking the client order ID of an order Crypto.com rejected")
		assert.False(t, ex.isMarginOrder("13", "spot_placed", "BTC_USD", "BUY"), "WebsocketSubmitOrders should track a placed spot order as no margin order")
		assert.True(t, ex.isMarginOrder("21", "", "BTC_USD", "BUY"), "WebsocketSubmitOrders should track a placed margin trigger order by its order ID")

		venue.fail("private/create-order-list", &APIError{Code: 40001, Message: "BAD_REQUEST"})
		_, err = ex.WebsocketSubmitOrders(t.Context(), []*order.Submit{marginOrder("margin_refused")})
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "WebsocketSubmitOrders must return Crypto.com's refusal of a list")
		assert.False(t, ex.isMarginOrder("", "margin_refused", "BTC_USD", "BUY"), "WebsocketSubmitOrders should stop tracking the client order IDs of a list Crypto.com refused")

		// A list whose request fails otherwise may have been placed, so its orders are still tracked
		done, cancel := context.WithCancel(t.Context())
		cancel()
		// A frame can be sent with its context already ended, so its refusal waits until the request has given up on it
		answered := make(chan struct{})
		venue.beforeAnswering("private/create-order-list", func() { <-answered })
		_, err = ex.WebsocketSubmitOrders(done, []*order.Submit{marginOrder("margin_unknown")})
		close(answered)
		venue.beforeAnswering("private/create-order-list", nil)
		require.ErrorIs(t, err, context.Canceled, "WebsocketSubmitOrders must return the request's error")
		assert.True(t, ex.isMarginOrder("", "margin_unknown", "BTC_USD", "BUY"), "WebsocketSubmitOrders should go on tracking the client order IDs of a list whose outcome is unknown")

		// An order an answered list gives no outcome for may have been placed, so is still tracked
		venue.fail("private/create-order-list", nil)
		venue.respond("private/create-order-list", `[{"code":0,"index":0,"client_oid":"margin_answered","order_id":"31"}]`)
		got, err := ex.WebsocketSubmitOrders(t.Context(), []*order.Submit{marginOrder("margin_answered"), marginOrder("margin_unanswered")})
		require.NoError(t, err, "WebsocketSubmitOrders must not error for a list answered for one of its orders")
		require.Len(t, got, 2, "WebsocketSubmitOrders must return a response for every order")
		assert.ErrorIs(t, got[1].SubmissionError, errOrderListOutcomeUnknown, "WebsocketSubmitOrders should report an order the answer gives no outcome for as having an unknown outcome")
		assert.True(t, ex.isMarginOrder("", "margin_unanswered", "BTC_USD", "BUY"), "WebsocketSubmitOrders should go on tracking the client order ID of an order the answer gives no outcome for")

		t.Run("acknowledgement omits client ID", func(t *testing.T) {
			t.Parallel()
			ex, venue := newWebsocketTestExchange(t)
			// A margin order is sent with the client order ID it is given, else one generated for it, and the answer names
			// neither
			given := &order.Submit{Exchange: ex.Name, Type: order.Limit, Side: order.Buy, Pair: testSpotPair, AssetType: asset.Margin, Price: 50000, Amount: 0.001, ClientOrderID: "margin_given"}
			generated := &order.Submit{Exchange: ex.Name, Type: order.Limit, Side: order.Buy, Pair: testSpotPair, AssetType: asset.Margin, Price: 50000, Amount: 0.001}
			venue.respond("private/create-order-list", `[{"code":0,"index":0,"order_id":"41"},{"code":0,"index":1,"order_id":"42"}]`)
			got, err := ex.WebsocketSubmitOrders(t.Context(), []*order.Submit{given, generated})
			require.NoError(t, err, "WebsocketSubmitOrders must not error for an answer without client order IDs")
			require.Len(t, got, 2, "WebsocketSubmitOrders must return a response for each order")
			requests := venue.received("private/create-order-list")
			require.Len(t, requests, 1, "WebsocketSubmitOrders must send both orders in one list")
			var sent createOrderListParams
			require.NoError(t, json.Unmarshal(requests[0].Params, &sent), "the list's params must decode")
			require.Len(t, sent.OrderList, 2, "the list must hold both orders")
			for i, orderID := range []string{"41", "42"} {
				clientOrderID := sent.OrderList[i].ClientOrderID
				require.NotEmptyf(t, clientOrderID, "order %s must be sent with a client order ID", orderID)
				require.NotNilf(t, got[i], "WebsocketSubmitOrders must return order %s's response", orderID)
				assert.Equalf(t, clientOrderID, got[i].ClientOrderID, "WebsocketSubmitOrders should return the client order ID order %s was sent with, which the answer omits", orderID)
				assert.Truef(t, ex.isMarginOrder(orderID, "", "BTC_USD", "BUY"), "WebsocketSubmitOrders should track margin order %s by its order ID", orderID)
				assert.Falsef(t, ex.isMarginOrder("", clientOrderID, "BTC_USD", "BUY"), "WebsocketSubmitOrders should stop tracking client order ID %q, which the answer omits, once order %s is placed", clientOrderID, orderID)
			}
		})
		t.Run("an order given no client order ID and no outcome carries the one generated for it", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct{ name, answer string }{
				{"no entry", `[]`},
				{"a null entry", `[null]`},
				{"an empty entry", `[{}]`},
				{"an entry missing its code", `[{"index":0}]`},
				{"an entry missing its code beside an order ID", `[{"index":0,"order_id":"41"}]`},
				{"an entry with a null code beside an order ID", `[{"index":0,"code":null,"order_id":"41"}]`},
				{"an acceptance missing its index", `[{"code":0,"order_id":"41"}]`},
				{"a rejection missing its index", `[{"code":306,"message":"INSUFFICIENT_AVAILABLE_BALANCE"}]`},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					ex, venue := newWebsocketTestExchange(t)
					venue.respond("private/create-order-list", tc.answer)
					venue.respond("private/advanced/create-order-list", tc.answer)
					limit := &order.Submit{Exchange: ex.Name, Type: order.Limit, Side: order.Buy, Pair: testSpotPair, AssetType: asset.Margin, Price: 50000, Amount: 0.001}
					trigger := &order.Submit{Exchange: ex.Name, Type: order.StopLimit, Side: order.Buy, Pair: testSpotPair, AssetType: asset.Margin, Price: 49000, TriggerPrice: 49500, Amount: 0.001}
					got, err := ex.WebsocketSubmitOrders(t.Context(), []*order.Submit{limit, trigger})
					require.NoErrorf(t, err, "WebsocketSubmitOrders must not error for an answer of %s", tc.name)
					require.Lenf(t, got, 2, "WebsocketSubmitOrders must return a response for each order for an answer of %s", tc.name)
					limitRequests := venue.received("private/create-order-list")
					require.Len(t, limitRequests, 1, "WebsocketSubmitOrders must send the limit order in a list")
					var sentLimits createOrderListParams
					require.NoError(t, json.Unmarshal(limitRequests[0].Params, &sentLimits), "the limit order list's params must decode")
					require.Len(t, sentLimits.OrderList, 1, "the limit order list must hold the limit order")
					triggerRequests := venue.received("private/advanced/create-order-list")
					require.Len(t, triggerRequests, 1, "WebsocketSubmitOrders must send the trigger order in a list")
					var sentTriggers advancedOrderListParams[CreateAdvancedOrderRequest]
					require.NoError(t, json.Unmarshal(triggerRequests[0].Params, &sentTriggers), "the trigger order list's params must decode")
					require.Len(t, sentTriggers.OrderList, 1, "the trigger order list must hold the trigger order")
					for i, clientOrderID := range []string{sentLimits.OrderList[0].ClientOrderID, sentTriggers.OrderList[0].ClientOrderID} {
						require.NotEmptyf(t, clientOrderID, "margin order %d must be sent with a client order ID generated for it", i)
						require.NotNilf(t, got[i], "WebsocketSubmitOrders must return a response for order %d for an answer of %s", i, tc.name)
						assert.Equalf(t, order.UnknownStatus, got[i].Status, "WebsocketSubmitOrders should give order %d an unknown status for an answer of %s", i, tc.name)
						assert.ErrorIsf(t, got[i].SubmissionError, errOrderListOutcomeUnknown, "WebsocketSubmitOrders should report order %d's outcome unknown for an answer of %s", i, tc.name)
						assert.Equalf(t, clientOrderID, got[i].ClientOrderID, "WebsocketSubmitOrders should return the client order ID order %d was sent with for an answer of %s", i, tc.name)
						assert.Emptyf(t, got[i].OrderID, "WebsocketSubmitOrders should return no order ID for order %d for an answer of %s", i, tc.name)
						assert.Truef(t, ex.isMarginOrder("", clientOrderID, "BTC_USD", "BUY"), "WebsocketSubmitOrders should go on tracking order %d's client order ID for an answer of %s", i, tc.name)
					}
					assert.NotEqualf(t, sentLimits.OrderList[0].ClientOrderID, sentTriggers.OrderList[0].ClientOrderID, "WebsocketSubmitOrders should generate a client order ID for each margin order for an answer of %s", tc.name)
					for i, o := range []*order.Submit{limit, trigger} {
						assert.Emptyf(t, o.ClientOrderID, "WebsocketSubmitOrders should leave order %d's submission without a client order ID for an answer of %s", i, tc.name)
					}
				})
			}
		})
		t.Run("entries naming an order differently leave its outcome unknown", func(t *testing.T) {
			t.Parallel()
			for _, tc := range []struct{ name, answer string }{
				{"an acceptance, then a rejection", `[{"code":0,"index":0,"order_id":"41"},{"code":306,"index":0,"message":"INSUFFICIENT_AVAILABLE_BALANCE"},{"code":0,"index":1,"order_id":"42"},{"code":0,"index":1,"order_id":"42"}]`},
				{"a rejection, then an acceptance", `[{"code":306,"index":0,"message":"INSUFFICIENT_AVAILABLE_BALANCE"},{"code":0,"index":0,"order_id":"41"},{"code":0,"index":1,"order_id":"42"},{"code":0,"index":1,"order_id":"42"}]`},
			} {
				t.Run(tc.name, func(t *testing.T) {
					t.Parallel()
					ex, venue := newWebsocketTestExchange(t)
					venue.respond("private/create-order-list", tc.answer)
					orders := make([]*order.Submit, 0, 2)
					for _, id := range []string{"contested", "agreed"} {
						orders = append(orders, &order.Submit{Exchange: ex.Name, Type: order.Limit, Side: order.Buy, Pair: testSpotPair, AssetType: asset.Margin, Price: 50000, Amount: 0.001, ClientOrderID: id})
					}
					got, err := ex.WebsocketSubmitOrders(t.Context(), orders)
					require.NoErrorf(t, err, "WebsocketSubmitOrders must not error for %s", tc.name)
					require.Lenf(t, got, 2, "WebsocketSubmitOrders must return a response for each order for %s", tc.name)
					assert.Equalf(t, order.UnknownStatus, got[0].Status, "WebsocketSubmitOrders should give the order whose entries conflict an unknown status for %s", tc.name)
					assert.ErrorIsf(t, got[0].SubmissionError, errOrderListOutcomeUnknown, "WebsocketSubmitOrders should report the outcome of the order whose entries conflict unknown for %s", tc.name)
					assert.Emptyf(t, got[0].OrderID, "WebsocketSubmitOrders should give the order whose entries conflict no order ID for %s", tc.name)
					assert.Equalf(t, "contested", got[0].ClientOrderID, "WebsocketSubmitOrders should give the order whose entries conflict its client order ID for %s", tc.name)
					assert.Truef(t, ex.isMarginOrder("", "contested", "BTC_USD", "BUY"), "WebsocketSubmitOrders should go on tracking the client order ID of the order whose entries conflict for %s", tc.name)
					assert.Falsef(t, ex.isMarginOrder("41", "", "BTC_USD", "BUY"), "WebsocketSubmitOrders should not track an order ID entries conflict over for %s", tc.name)
					assert.Equalf(t, order.New, got[1].Status, "WebsocketSubmitOrders should take identical entries for an order as one for %s", tc.name)
					assert.Equalf(t, "42", got[1].OrderID, "WebsocketSubmitOrders should return the order ID identical entries give for %s", tc.name)
					assert.Truef(t, ex.isMarginOrder("42", "", "BTC_USD", "BUY"), "WebsocketSubmitOrders should track the order identical entries place by its order ID for %s", tc.name)
				})
			}
		})
		t.Run("an answer whose entry is not an integer leaves the list's outcome unknown", func(t *testing.T) {
			t.Parallel()
			for _, answer := range []string{`[{"code":"","index":0,"order_id":"41"}]`, `[{"code":0.5,"index":0}]`, `[{"code":"NaN","index":0}]`, `[{"code":0,"index":"","order_id":"41"}]`, `[{"code":0,"index":0.5,"order_id":"41"}]`} {
				t.Run(answer, func(t *testing.T) {
					t.Parallel()
					ex, venue := newWebsocketTestExchange(t)
					venue.respond("private/create-order-list", answer)
					got, err := ex.WebsocketSubmitOrders(t.Context(), []*order.Submit{{Exchange: ex.Name, Type: order.Limit, Side: order.Buy, Pair: testSpotPair, AssetType: asset.Margin, Price: 50000, Amount: 0.001, ClientOrderID: "unread"}})
					assert.ErrorIsf(t, err, errInvalidInteger, "WebsocketSubmitOrders should refuse an answer of %s", answer)
					assert.Equalf(t, []*order.SubmitResponse{nil}, got, "WebsocketSubmitOrders should leave the list's responses unset for an answer of %s", answer)
					assert.Truef(t, ex.isMarginOrder("", "unread", "BTC_USD", "BUY"), "WebsocketSubmitOrders should go on tracking the client order ID of an order whose answer cannot be read, for %s", answer)
				})
			}
		})
		lists := []struct {
			name, method string
			trigger      bool
		}{
			{name: "orders", method: "private/create-order-list"},
			{name: "trigger orders", method: "private/advanced/create-order-list", trigger: true},
		}
		t.Run("an entry accepted without an order ID leaves the other orders' entries settled", func(t *testing.T) {
			t.Parallel()
			for _, list := range lists {
				for _, tc := range []struct{ name, answer, spotOrderID string }{
					{name: "the spot order refused", answer: `[{"code":306,"index":0,"message":"INSUFFICIENT_AVAILABLE_BALANCE"},{"code":0,"index":1},{"code":0,"index":2,"order_id":"52"}]`},
					{name: "the spot order placed", answer: `[{"code":0,"index":0,"order_id":"51"},{"code":0,"index":1},{"code":0,"index":2,"order_id":"52"}]`, spotOrderID: "51"},
				} {
					t.Run(list.name+", "+tc.name, func(t *testing.T) {
						t.Parallel()
						ex, venue := newWebsocketTestExchange(t)
						marginOrder := func(clientOrderID string) *order.Submit {
							return &order.Submit{Exchange: ex.Name, Type: order.Limit, Side: order.Buy, Pair: testSpotPair, AssetType: asset.Margin, Price: 50000, Amount: 0.001, ClientOrderID: clientOrderID}
						}
						// The margin order sent with client order ID shared is answered with no entry, so its outcome is unknown
						venue.respond("private/create-order-list", `[]`)
						_, err := ex.WebsocketSubmitOrders(t.Context(), []*order.Submit{marginOrder("shared")})
						require.NoError(t, err, "WebsocketSubmitOrders must not error for an answer without entries")
						require.True(t, ex.isMarginOrder("", "shared", "BTC_USD", "BUY"), "the margin order whose outcome is unknown must be tracked by its client order ID")
						spot := marginOrder("shared")
						spot.AssetType = asset.Spot
						listed := []*order.Submit{spot, marginOrder("unnumbered"), marginOrder("placed")}
						if list.trigger {
							for _, o := range listed {
								o.Type, o.Price, o.TriggerPrice = order.StopLimit, 49000, 49500
							}
						}
						venue.respond(list.method, tc.answer)
						_, err = ex.WebsocketSubmitOrders(t.Context(), listed)
						require.ErrorIsf(t, err, order.ErrOrderIDNotSet, "WebsocketSubmitOrders must refuse an acceptance without an order ID with %s", tc.name)
						assert.Truef(t, ex.isMarginOrder("", "shared", "BTC_USD", "BUY"), "WebsocketSubmitOrders should track the client order ID as the margin order's again once the spot order sharing it is settled, with %s", tc.name)
						assert.Falsef(t, ex.isMarginOrder("51", "", "BTC_USD", "BUY"), "WebsocketSubmitOrders should track no order ID as a margin order's but one it places, with %s", tc.name)
						if tc.spotOrderID != "" {
							assert.Falsef(t, ex.isMarginOrder(tc.spotOrderID, "shared", "BTC_USD", "BUY"), "WebsocketSubmitOrders should track the placed spot order by its order ID, telling it apart from the margin order sharing its client order ID, with %s", tc.name)
						}
						assert.Truef(t, ex.isMarginOrder("", "unnumbered", "BTC_USD", "BUY"), "WebsocketSubmitOrders should go on tracking the client order ID of an order accepted without an order ID, with %s", tc.name)
						assert.Truef(t, ex.isMarginOrder("52", "", "BTC_USD", "BUY"), "WebsocketSubmitOrders should track the placed margin order by its order ID, with %s", tc.name)
						assert.Falsef(t, ex.isMarginOrder("", "placed", "BTC_USD", "BUY"), "WebsocketSubmitOrders should stop tracking the placed margin order by its client order ID, with %s", tc.name)
					})
				}
			}
		})
		t.Run("entries in conflict beside an acceptance without an order ID leave the contested order unsettled", func(t *testing.T) {
			t.Parallel()
			for _, list := range lists {
				t.Run(list.name, func(t *testing.T) {
					t.Parallel()
					ex, venue := newWebsocketTestExchange(t)
					venue.respond(list.method, `[{"code":0,"index":0,"order_id":"41"},{"code":306,"index":0,"message":"INSUFFICIENT_AVAILABLE_BALANCE"},{"code":0,"index":1}]`)
					orders := make([]*order.Submit, 0, 2)
					for _, id := range []string{"contested", "unnumbered"} {
						o := &order.Submit{Exchange: ex.Name, Type: order.Limit, Side: order.Buy, Pair: testSpotPair, AssetType: asset.Margin, Price: 50000, Amount: 0.001, ClientOrderID: id}
						if list.trigger {
							o.Type, o.Price, o.TriggerPrice = order.StopLimit, 49000, 49500
						}
						orders = append(orders, o)
					}
					_, err := ex.WebsocketSubmitOrders(t.Context(), orders)
					require.ErrorIs(t, err, order.ErrOrderIDNotSet, "WebsocketSubmitOrders must refuse an acceptance without an order ID")
					assert.False(t, ex.isMarginOrder("41", "", "BTC_USD", "BUY"), "WebsocketSubmitOrders should not track an order ID entries conflict over")
					assert.True(t, ex.isMarginOrder("", "contested", "BTC_USD", "BUY"), "WebsocketSubmitOrders should go on tracking the client order ID of the order whose entries conflict")
					assert.True(t, ex.isMarginOrder("", "unnumbered", "BTC_USD", "BUY"), "WebsocketSubmitOrders should go on tracking the client order ID of the order accepted without an order ID")
				})
			}
		})
		t.Run("missing acknowledgement leaves the outcome unknown", func(t *testing.T) {
			t.Parallel()
			ex, venue := newWebsocketTestExchange(t)
			venue.respond("private/create-order-list", `[{"code":0,"index":0,"order_id":"41"},{"code":318,"index":2,"message":"EXCEEDS_MAX_ALLOWED_ORDERS"}]`)
			orders := make([]*order.Submit, 0, 3)
			for _, id := range []string{"answered", "unanswered", "rejected"} {
				orders = append(orders, &order.Submit{Exchange: ex.Name, Type: order.Limit, Side: order.Buy, Pair: testSpotPair, AssetType: asset.Margin, Price: 50000, Amount: 0.001, ClientOrderID: id})
			}
			got, err := ex.WebsocketSubmitOrders(t.Context(), orders)
			require.NoError(t, err, "WebsocketSubmitOrders must not error for a list answered for some of its orders")
			require.Len(t, got, len(orders), "WebsocketSubmitOrders must return a response for every order")
			assert.Equal(t, order.New, got[0].Status, "WebsocketSubmitOrders should report the accepted order new")
			assert.NoError(t, got[0].SubmissionError, "WebsocketSubmitOrders should report no error for the accepted order")
			assert.Equal(t, order.UnknownStatus, got[1].Status, "WebsocketSubmitOrders should give the unanswered order an unknown status")
			assert.ErrorIs(t, got[1].SubmissionError, errOrderListOutcomeUnknown, "WebsocketSubmitOrders should report the unanswered order's outcome unknown")
			assert.NotErrorIs(t, got[1].SubmissionError, order.ErrUnableToPlaceOrder, "WebsocketSubmitOrders should not report the unanswered order as not placed")
			assert.Equal(t, order.Rejected, got[2].Status, "WebsocketSubmitOrders should report the refused order rejected")
			assert.ErrorIs(t, got[2].SubmissionError, order.ErrUnableToPlaceOrder, "WebsocketSubmitOrders should report the refused order not placed")
			assert.True(t, ex.isMarginOrder("", "unanswered", "BTC_USD", "BUY"), "WebsocketSubmitOrders should go on tracking the unanswered order's client order ID")
			assert.False(t, ex.isMarginOrder("", "rejected", "BTC_USD", "BUY"), "WebsocketSubmitOrders should stop tracking the refused order's client order ID")
		})
	})
	t.Run("a spot order's trade, once a list of a spot order on its side is refused behind a margin order on the other", func(t *testing.T) {
		t.Parallel()
		venue := newWebsocketVenue(t)
		ex := newTestExchange(t)
		connectWebsocketVenue(t, ex, venue)
		venue.fail("private/create-order-list", &APIError{Code: 204, Message: "DUPLICATE_CLORDID"})
		buy := order.Submit{Exchange: ex.Name, Type: order.Limit, Side: order.Buy, Pair: testSpotPair, AssetType: asset.Spot, Price: 50000, Amount: 0.001, ClientOrderID: "shared"}
		sell := buy
		sell.Side, sell.AssetType = order.Sell, asset.Margin
		var filled bool
		// The spot buy and the margin sell await their answers while the list is refused and the spot buy's trade arrives
		_, err := ex.submitOrderWith(t.Context(), &buy, func(context.Context, *CreateOrderRequest) (*OrderIDResponse, error) {
			_, err := ex.submitOrderWith(t.Context(), &sell, func(context.Context, *CreateOrderRequest) (*OrderIDResponse, error) {
				listed := buy
				_, err := ex.WebsocketSubmitOrders(t.Context(), []*order.Submit{&listed})
				var apiErr *APIError
				assert.ErrorAs(t, err, &apiErr, "WebsocketSubmitOrders should return Crypto.com's refusal of the list")
				filled = true
				got, err := ex.userTradeFill(&WebsocketUserTrade{OrderID: "101", ClientOrderID: "shared", InstrumentName: "BTC_USD", Side: "BUY"})
				if assert.NoError(t, err, "userTradeFill should not error for the spot buy's trade") {
					assert.Equal(t, asset.Spot, got.AssetType, "userTradeFill should fill the spot buy's trade as spot")
				}
				return &OrderIDResponse{OrderID: "202", ClientOrderID: "shared"}, nil
			}, nil)
			assert.NoError(t, err, "submitOrderWith should not error for the margin sell")
			return &OrderIDResponse{OrderID: "101", ClientOrderID: "shared"}, nil
		}, nil)
		require.NoError(t, err, "submitOrderWith must not error for the spot buy")
		require.True(t, filled, "the spot buy's trade must be filled")
		assert.Len(t, venue.received("private/create-order-list"), 1, "WebsocketSubmitOrders should send the list")
	})
	t.Run("the margin order of each list split from orders on other instruments and sides, before the list is answered", func(t *testing.T) {
		t.Parallel()
		venue := newWebsocketVenue(t)
		ex := newTestExchange(t)
		connectWebsocketVenue(t, ex, venue)
		var regular, trigger atomic.Bool
		venue.beforeAnswering("private/create-order-list", func() { regular.Store(ex.isMarginOrder("12", "buy", "BTC_USD", "BUY")) })
		venue.beforeAnswering("private/advanced/create-order-list", func() { trigger.Store(ex.isMarginOrder("22", "stop", "BTC_USD", "BUY")) })
		venue.respond("private/create-order-list", `[{"code":0,"index":0,"order_id":"11"},{"code":0,"index":1,"order_id":"12"}]`)
		venue.respond("private/advanced/create-order-list", `[{"code":0,"index":0,"order_id":"21"},{"code":0,"index":1,"order_id":"22"}]`)
		_, err := ex.WebsocketSubmitOrders(t.Context(), []*order.Submit{
			{Exchange: ex.Name, Type: order.StopLimit, Side: order.Sell, Pair: testSpotPair, AssetType: asset.Spot, ClientOrderID: "stopSell", Amount: 0.001, TriggerPrice: 49500, Price: 49000},
			{Exchange: ex.Name, Type: order.Limit, Side: order.Sell, Pair: spotETHUSD, AssetType: asset.Spot, ClientOrderID: "sell", Amount: 0.01, Price: 3000},
			{Exchange: ex.Name, Type: order.Limit, Side: order.Long, Pair: currency.NewBTCUSD().Format(currency.PairFormat{Uppercase: true, Delimiter: currency.DashDelimiter}), AssetType: asset.Margin, ClientOrderID: "buy", Amount: 0.001, Price: 50000},
			{Exchange: ex.Name, Type: order.StopLimit, Side: order.Buy, Pair: testSpotPair, AssetType: asset.Margin, ClientOrderID: "stop", Amount: 0.001, TriggerPrice: 49500, Price: 50000},
		})
		require.NoError(t, err, "WebsocketSubmitOrders must not error")
		assert.True(t, regular.Load(), "WebsocketSubmitOrders should track the list's margin order by the instrument and side its request sends before the list is answered")
		assert.True(t, trigger.Load(), "WebsocketSubmitOrders should track the trigger list's margin order by the instrument and side its request sends before the list is answered")
	})
	ex, venue := newWebsocketTestExchange(t)
	orders := []*order.Submit{testSubmit(), testTriggerSubmit(), testSubmit()}
	for _, s := range orders {
		s.Exchange = ex.Name
	}
	orders[2].ClientOrderID = "api_leg2"
	venue.respond("private/create-order-list", `[{"code":0,"index":0,"client_oid":"api_leg1","order_id":"5755600460443882762"},{"code":318,"index":1,"message":"EXCEEDS_MAX_ALLOWED_ORDERS"}]`)
	got, err := ex.WebsocketSubmitOrders(t.Context(), orders)
	require.NoError(t, err, "WebsocketSubmitOrders must not error")
	require.Len(t, got, 3, "WebsocketSubmitOrders must return a response for every order")
	clearSubmitTimes(t, got[0])
	assert.Equal(t, testSubmitResponse(t, orders[0], "5755600460443882762"), got[0], "WebsocketSubmitOrders should return the first list order's ID")
	clearSubmitTimes(t, got[1])
	assert.Equal(t, testSubmitResponse(t, orders[1], "289991951579667814"), got[1], "WebsocketSubmitOrders should return the trigger order's ID from its own list")
	assert.ErrorIs(t, got[2].SubmissionError, order.ErrUnableToPlaceOrder, "WebsocketSubmitOrders should report an order Crypto.com rejects")
	var apiErr *APIError
	require.ErrorAs(t, got[2].SubmissionError, &apiErr, "WebsocketSubmitOrders must report Crypto.com's error")
	assert.Equal(t, &APIError{Code: 318, Message: "EXCEEDS_MAX_ALLOWED_ORDERS"}, apiErr, "WebsocketSubmitOrders should report Crypto.com's code and message")
	got[2].SubmissionError = nil
	exp := &order.SubmitResponse{Exchange: ex.Name, Type: order.Limit, Side: order.Buy, Pair: testPerpetualPair, AssetType: asset.PerpetualSwap, ClientOrderID: "api_leg2", Status: order.Rejected}
	assert.Equal(t, exp, got[2], "WebsocketSubmitOrders should mark a rejected order rejected")
	requests := venue.received("private/create-order-list")
	require.Len(t, requests, 1, "WebsocketSubmitOrders must send the orders in one list")
	assert.JSONEq(t, `{"contingency_type":"LIST","order_list":[`+tradingTestOrderParams+`,`+strings.Replace(tradingTestOrderParams, tradingTestOrderClientOrderID, "api_leg2", 1)+`]}`, string(requests[0].Params), "WebsocketSubmitOrders should list the orders other than trigger orders")
	assert.Len(t, venue.received("private/advanced/create-order-list"), 1, "WebsocketSubmitOrders should send the trigger order in a list of its own")

	// A list whose request fails stops the lists after it, and the responses of those placed before it come with the error
	venue.fail("private/advanced/create-order-list", &APIError{Code: 50001, Message: "INTERNAL_SERVER_ERROR"})
	got, err = ex.WebsocketSubmitOrders(t.Context(), orders)
	require.ErrorAs(t, err, &apiErr, "WebsocketSubmitOrders must return the error of a list whose request failed")
	require.Len(t, got, 3, "WebsocketSubmitOrders must return the orders' responses with the error")
	require.NotNil(t, got[0], "WebsocketSubmitOrders must return the response of an order placed before a list failed")
	assert.Equal(t, "5755600460443882762", got[0].OrderID, "WebsocketSubmitOrders should return the ID of an order placed before a list failed")
	assert.Nil(t, got[1], "WebsocketSubmitOrders should leave the response of an order whose list failed unset")

	t.Run("a list of orders whose request fails, or whose answer cannot be read, stops the list of trigger orders", func(t *testing.T) {
		t.Parallel()
		failEx, failVenue := newWebsocketTestExchange(t)
		both := []*order.Submit{testSubmit(), testTriggerSubmit()}
		for _, s := range both {
			s.Exchange = failEx.Name
		}
		failVenue.fail("private/create-order-list", &APIError{Code: 50001, Message: "INTERNAL_SERVER_ERROR"})
		responses, err := failEx.WebsocketSubmitOrders(t.Context(), both)
		var listErr *APIError
		require.ErrorAs(t, err, &listErr, "WebsocketSubmitOrders must return the error of the list of orders whose request failed")
		assert.Equal(t, make([]*order.SubmitResponse, 2), responses, "WebsocketSubmitOrders should return every response unset when the list of orders fails")
		failVenue.fail("private/create-order-list", nil)
		failVenue.respond("private/create-order-list", `[{"code":0,"index":0}]`)
		responses, err = failEx.WebsocketSubmitOrders(t.Context(), both)
		require.ErrorIs(t, err, order.ErrOrderIDNotSet, "WebsocketSubmitOrders must return the error reading the answer to the list of orders")
		assert.Equal(t, make([]*order.SubmitResponse, 2), responses, "WebsocketSubmitOrders should return every response unset when it cannot read the answer to the list of orders")
		assert.Empty(t, failVenue.received("private/advanced/create-order-list"), "WebsocketSubmitOrders should send no list of trigger orders after the list of orders failed")
	})

	t.Run("a list of trigger orders failing keeps the response of each order placed before it", func(t *testing.T) {
		t.Parallel()
		keepEx, keepVenue := newWebsocketTestExchange(t)
		kept := []*order.Submit{testSubmit(), testSubmit(), testSubmit(), testTriggerSubmit()}
		for i, s := range kept {
			s.Exchange, s.ClientOrderID = keepEx.Name, "kept_"+strconv.Itoa(i)
		}
		keepVenue.respond("private/create-order-list", `[{"code":0,"index":0,"order_id":"100"},{"code":0,"index":1,"order_id":"101"},{"code":0,"index":2,"order_id":"102"}]`)
		keepVenue.fail("private/advanced/create-order-list", &APIError{Code: 50001, Message: "INTERNAL_SERVER_ERROR"})
		responses, err := keepEx.WebsocketSubmitOrders(t.Context(), kept)
		var listErr *APIError
		require.ErrorAs(t, err, &listErr, "WebsocketSubmitOrders must return the error of the list of trigger orders whose request failed")
		require.Len(t, responses, len(kept), "WebsocketSubmitOrders must return the orders' responses with the error")
		for i, id := range []string{"100", "101", "102"} {
			require.NotNilf(t, responses[i], "WebsocketSubmitOrders must return the response of order %d, placed before the list of trigger orders failed", i)
			assert.Equalf(t, id, responses[i].OrderID, "WebsocketSubmitOrders should return order %d's ID", i)
		}
		assert.Nil(t, responses[3], "WebsocketSubmitOrders should leave the response of the trigger order whose list failed unset")
	})

	// Eleven orders, more than a list takes, which the cases below refuse, and the answer to a list of ten
	orders = make([]*order.Submit, 11)
	entries := make([]string, 10)
	for i := range orders {
		orders[i] = testSubmit()
		orders[i].Exchange = ex.Name
	}
	for i := range entries {
		entries[i] = `{"code":0,"index":` + strconv.Itoa(i) + `,"order_id":"` + strconv.Itoa(100+i) + `"}`
	}

	// As many orders as a list takes go in one list, the trigger orders in a list of their own
	for _, tc := range []struct {
		name              string
		regular, triggers int
	}{
		{"ten orders", 10, 0},
		{"ten trigger orders", 0, 10},
		{"nine orders and a trigger order", 9, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fullEx, fullVenue := newWebsocketTestExchange(t)
			full := make([]*order.Submit, 0, tc.regular+tc.triggers)
			for range tc.regular {
				full = append(full, testSubmit())
			}
			for range tc.triggers {
				full = append(full, testTriggerSubmit())
			}
			sentIDs := map[string][]string{"private/create-order-list": nil, "private/advanced/create-order-list": nil}
			for i, s := range full {
				s.ClientOrderID = "full_" + strconv.Itoa(i)
				method := "private/create-order-list"
				if i >= tc.regular {
					method = "private/advanced/create-order-list"
				}
				sentIDs[method] = append(sentIDs[method], s.ClientOrderID)
			}
			answer := func(count, firstID int) string {
				listed := make([]string, count)
				for i := range listed {
					listed[i] = `{"code":0,"index":` + strconv.Itoa(i) + `,"order_id":"` + strconv.Itoa(firstID+i) + `"}`
				}
				return "[" + strings.Join(listed, ",") + "]"
			}
			for _, s := range full {
				s.Exchange = fullEx.Name
			}
			fullVenue.respond("private/create-order-list", answer(tc.regular, 100))
			fullVenue.respond("private/advanced/create-order-list", answer(tc.triggers, 200))
			placed, err := fullEx.WebsocketSubmitOrders(t.Context(), full)
			require.NoError(t, err, "WebsocketSubmitOrders must place as many orders as a list takes")
			require.Len(t, placed, len(full), "WebsocketSubmitOrders must return a response for every order")
			for i := range full {
				exp := strconv.Itoa(100 + i)
				if i >= tc.regular {
					exp = strconv.Itoa(200 + i - tc.regular)
				}
				require.NotNilf(t, placed[i], "WebsocketSubmitOrders must return order %d's response", i)
				assert.Equalf(t, exp, placed[i].OrderID, "WebsocketSubmitOrders should return order %d's ID from its list", i)
			}
			for method, count := range map[string]int{"private/create-order-list": tc.regular, "private/advanced/create-order-list": tc.triggers} {
				lists := fullVenue.received(method)
				if count == 0 {
					assert.Emptyf(t, lists, "WebsocketSubmitOrders should send no %s request without orders for it", method)
					continue
				}
				require.Lenf(t, lists, 1, "WebsocketSubmitOrders must send its orders in one %s request", method)
				var sent struct {
					OrderList []struct {
						ClientOrderID string `json:"client_oid"`
					} `json:"order_list"`
				}
				require.NoErrorf(t, json.Unmarshal(lists[0].Params, &sent), "the %s params must decode", method)
				got := make([]string, len(sent.OrderList))
				for i := range sent.OrderList {
					got[i] = sent.OrderList[i].ClientOrderID
				}
				assert.Equalf(t, sentIDs[method], got, "WebsocketSubmitOrders should send every order in the %s request, in order", method)
			}
		})
	}

	// A later list's answer accepting an order without its ID keeps the responses of the list placed before it too; the
	// case sets the exchange of orders[0], which WebsocketSubmitOrders is called with again below
	for _, tc := range []struct {
		name   string
		orders []*order.Submit
		arm    func(*websocketVenue)
	}{
		{"the advanced order methods' list", []*order.Submit{orders[0], testTriggerSubmit()}, func(v *websocketVenue) {
			v.respond("private/advanced/create-order-list", `[{"code":0,"index":0}]`)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex, venue = newWebsocketTestExchange(t)
			for _, s := range tc.orders {
				s.Exchange = ex.Name
			}
			venue.respond("private/create-order-list", "["+strings.Join(entries, ",")+"]")
			tc.arm(venue)
			got, err = ex.WebsocketSubmitOrders(t.Context(), tc.orders)
			require.ErrorIsf(t, err, order.ErrOrderIDNotSet, "WebsocketSubmitOrders must return the error reading %s's answer", tc.name)
			require.Lenf(t, got, len(tc.orders), "WebsocketSubmitOrders must return the orders' responses with the error reading %s's answer", tc.name)
			require.NotNilf(t, got[0], "WebsocketSubmitOrders must return the responses of the list placed before %s", tc.name)
			assert.Equalf(t, "100", got[0].OrderID, "WebsocketSubmitOrders should return the IDs of the list placed before %s", tc.name)
			assert.Nilf(t, got[len(got)-1], "WebsocketSubmitOrders should leave the response of the order in %s unset, as its answer cannot be read", tc.name)
		})
	}

	// Every order is checked before any list is sent, so an order Crypto.com would refuse stops the lists before its own,
	// and is named by its index among the orders; more orders than a list takes are refused before any is checked, the
	// trigger orders counted with the rest
	ex, venue = newWebsocketTestExchange(t)
	marginOrders := make([]*order.Submit, 11)
	for i := range marginOrders {
		marginOrders[i] = &order.Submit{Exchange: ex.Name, Type: order.Limit, Side: order.Buy, Pair: testSpotPair, AssetType: asset.Margin, Price: 50000, Amount: 0.001, ClientOrderID: "margin_" + strconv.Itoa(i)}
	}
	marginOrders[10].ClientOrderID = strings.Repeat("c", 37)
	noTriggerPrice := testTriggerSubmit()
	noTriggerPrice.Exchange, noTriggerPrice.TriggerPrice = ex.Name, 0
	trigger := testTriggerSubmit()
	trigger.Exchange = ex.Name
	marginTriggers := make([]*order.Submit, 11)
	for i := range marginTriggers {
		marginTriggers[i] = &order.Submit{Exchange: ex.Name, Type: order.StopLimit, Side: order.Buy, Pair: testSpotPair, AssetType: asset.Margin, Price: 49000, TriggerPrice: 49500, Amount: 0.001, ClientOrderID: "margin_trigger_" + strconv.Itoa(i)}
	}
	noClientOrderID := testSubmit()
	noClientOrderID.Exchange, noClientOrderID.ClientOrderID = ex.Name, ""
	secondTrigger := testTriggerSubmit()
	secondTrigger.Exchange = ex.Name
	quoteBuy := &order.Submit{Exchange: ex.Name, Type: order.Market, Side: order.Buy, Pair: testSpotPair, AssetType: asset.Spot, QuoteAmount: 50}
	// The cases share ex and its venue in order, whose requests are checked after them
	for _, tc := range []struct {
		name   string
		orders []*order.Submit
	}{
		{"eleven orders", orders},
		{"ten orders and a trigger order", append(slices.Clone(orders[:10]), trigger)},
		{"ten orders then one with a client order ID of 37 characters", marginOrders},
		{"eleven margin trigger orders", marginTriggers},
		{"nine orders, the first again and a trigger order", append(slices.Clone(orders[:9]), orders[0], trigger)},
		{"nine orders, one without a client order ID and a trigger order", append(slices.Clone(orders[:9]), noClientOrderID, trigger)},
		{"nine orders, the last again and a trigger order", append(slices.Clone(orders[:9]), orders[8], trigger)},
		{"nine orders, a market buy sized in quote and a trigger order", append(slices.Clone(orders[:9]), quoteBuy, trigger)},
		{"ten orders and two trigger orders", append(slices.Clone(orders[:10]), trigger, secondTrigger)},
	} {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			_, err = ex.WebsocketSubmitOrders(t.Context(), tc.orders)
			require.ErrorIsf(t, err, errOrderListTooLong, "WebsocketSubmitOrders must refuse %s, more than a list takes", tc.name)
			for _, s := range tc.orders {
				assert.Falsef(t, ex.isMarginOrder("", s.ClientOrderID, "BTC_USD", "BUY"), "WebsocketSubmitOrders should not track client order ID %q of %s, sending none of them", s.ClientOrderID, tc.name)
			}
		})
	}
	// These cases share ex and its venue in order too
	for _, tc := range []struct {
		name   string
		orders []*order.Submit
		err    error
		named  string
	}{
		{"nine orders then one with a client order ID of 37 characters", marginOrders[1:], errClientOrderIDTooLong, "order 9: "},
		{"an order then a trigger order without a trigger price", []*order.Submit{marginOrders[0], noTriggerPrice}, errInvalidReferencePrice, "order 1: "},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err = ex.WebsocketSubmitOrders(t.Context(), tc.orders)
			require.ErrorIsf(t, err, tc.err, "WebsocketSubmitOrders must refuse %s", tc.name)
			assert.ErrorContainsf(t, err, tc.named, "WebsocketSubmitOrders should name the order it refuses by its index among %s", tc.name)
			for _, s := range tc.orders {
				assert.Falsef(t, ex.isMarginOrder("", s.ClientOrderID, "BTC_USD", "BUY"), "WebsocketSubmitOrders should not track client order ID %q of %s, sending none of them", s.ClientOrderID, tc.name)
			}
		})
	}
	assert.Empty(t, venue.received("private/create-order-list"), "WebsocketSubmitOrders should send no list of orders holding one it refuses")
	assert.Empty(t, venue.received("private/advanced/create-order-list"), "WebsocketSubmitOrders should send no list of trigger orders beside one it refuses")

	// An isolated margin order is listed on the instrument's isolated position, which the recorded positions hold
	ex, venue = newWebsocketTestExchange(t)
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
	isolated := testSubmit()
	isolated.Exchange, isolated.MarginType = ex.Name, margin.Isolated
	venue.respond("private/create-order-list", `[{"code":0,"index":0,"order_id":"1"}]`)
	_, err = ex.WebsocketSubmitOrders(t.Context(), []*order.Submit{isolated})
	require.NoError(t, err, "WebsocketSubmitOrders must not error for an isolated margin order")
	requests = venue.received("private/create-order-list")
	require.Len(t, requests, 1, "WebsocketSubmitOrders must send the isolated margin order in a list")
	isolatedParams := strings.Replace(tradingTestOrderParams, `"exec_inst":["POST_ONLY"]`, `"exec_inst":["POST_ONLY","ISOLATED_MARGIN"],"isolation_id":"19848526"`, 1)
	if !ex.HTTPRecording {
		assert.JSONEq(t, `{"contingency_type":"LIST","order_list":[`+isolatedParams+`]}`, string(requests[0].Params), "WebsocketSubmitOrders should list an isolated margin order on the instrument's isolated position")
	}

	// With the instrument's isolated position open, every isolated margin order on it is listed on that position
	ex, venue = newWebsocketTestExchange(t)
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
	first, second := testSubmit(), testSubmit()
	first.Exchange, first.MarginType = ex.Name, margin.Isolated
	second.Exchange, second.MarginType, second.ClientOrderID = ex.Name, margin.Isolated, "api_leg2"
	venue.respond("private/create-order-list", `[{"code":0,"index":0,"order_id":"1"},{"code":0,"index":1,"order_id":"2"}]`)
	_, err = ex.WebsocketSubmitOrders(t.Context(), []*order.Submit{first, second})
	require.NoError(t, err, "WebsocketSubmitOrders must not error for isolated margin orders on an open isolated position")
	requests = venue.received("private/create-order-list")
	require.Len(t, requests, 1, "WebsocketSubmitOrders must send both isolated margin orders in a list")
	if !ex.HTTPRecording {
		assert.JSONEq(t, `{"contingency_type":"LIST","order_list":[`+isolatedParams+`,`+strings.Replace(isolatedParams, tradingTestOrderClientOrderID, "api_leg2", 1)+`]}`, string(requests[0].Params), "WebsocketSubmitOrders should list every isolated margin order on the instrument's open isolated position")
	}

	// Crypto.com opens a new isolated position for each order naming none, and refuses a second on one instrument, so a
	// second isolated margin order on an instrument without one is refused before any order is sent
	routesEx, lookedUp := newRoutesServerExchange(t, map[string]testRoute{"private/get-positions": testResult(`{"data":[]}`)})
	dependent := []*order.Submit{testSubmit(), testSubmit(), testSubmit()}
	for i, pair := range []currency.Pair{testPerpetualPair, perpETHUSD, testPerpetualPair} {
		dependent[i].Exchange, dependent[i].Pair, dependent[i].MarginType, dependent[i].ClientOrderID = routesEx.Name, pair, margin.Isolated, "isolated_"+strconv.Itoa(i)
	}
	_, err = routesEx.WebsocketSubmitOrders(t.Context(), dependent)
	require.ErrorIs(t, err, errIsolatedPositionNotOpen, "WebsocketSubmitOrders must refuse a second isolated margin order on an instrument without an isolated position")
	assert.ErrorContains(t, err, "order 2: isolated position not open yet: order 0 opens the one on BTCUSD-PERP", "WebsocketSubmitOrders should name the order it refuses and the order opening the position")
	expLookups := []testRequest{
		{Method: "private/get-positions", Params: `{"instrument_name":"BTCUSD-PERP"}`},
		{Method: "private/get-positions", Params: `{"instrument_name":"ETHUSD-PERP"}`},
		{Method: "private/get-positions", Params: `{"instrument_name":"BTCUSD-PERP"}`},
	}
	assert.Equal(t, expLookups, lookedUp(), "WebsocketSubmitOrders should look up each isolated margin order's position and place none")

	// More orders than a list takes are refused before any position is looked up, and the refusal covers a reduce-only
	// close at the end of a full list, which names no position either
	isolatedOrders := func(ex *Exchange, count int) []*order.Submit {
		orders := make([]*order.Submit, count)
		for i := range orders {
			orders[i] = testSubmit()
			orders[i].Exchange, orders[i].ClientOrderID = ex.Name, "order_"+strconv.Itoa(i)
		}
		opener, closer := orders[0], orders[count-1]
		opener.Type, opener.Price, opener.TimeInForce, opener.MarginType = order.Market, 0, order.UnknownTIF, margin.Isolated
		closer.Type, closer.Side, closer.Price, closer.TimeInForce, closer.ReduceOnly, closer.MarginType = order.Market, order.Sell, 0, order.UnknownTIF, true, margin.Isolated
		return orders
	}
	t.Run("refuses eleven orders, an isolated open and its reduce-only close among them", func(t *testing.T) {
		t.Parallel()
		refuseEx, refuseLookups := newRoutesServerExchange(t, map[string]testRoute{"private/get-positions": testResult(`{"data":[]}`)})
		refuseVenue := newWebsocketVenue(t)
		connectWebsocketVenue(t, refuseEx, refuseVenue)
		placed, err := refuseEx.WebsocketSubmitOrders(t.Context(), isolatedOrders(refuseEx, 11))
		require.ErrorIs(t, err, errOrderListTooLong, "WebsocketSubmitOrders must refuse more orders than a list takes")
		assert.Nil(t, placed, "WebsocketSubmitOrders should return no responses for orders refused before any list is sent")
		assert.Empty(t, refuseLookups(), "WebsocketSubmitOrders should look up no position for orders it refuses for their number")
		assert.Empty(t, refuseVenue.received("private/create-order-list"), "WebsocketSubmitOrders should send no list of orders it refuses")
	})
	t.Run("an isolated reduce-only close at the end of a full list", func(t *testing.T) {
		t.Parallel()
		fullEx, fullLookups := newRoutesServerExchange(t, map[string]testRoute{"private/get-positions": testResult(`{"data":[]}`)})
		fullVenue := newWebsocketVenue(t)
		connectWebsocketVenue(t, fullEx, fullVenue)
		placed, err := fullEx.WebsocketSubmitOrders(t.Context(), isolatedOrders(fullEx, 10))
		require.ErrorIs(t, err, errIsolatedPositionNotOpen, "WebsocketSubmitOrders must refuse an isolated margin close in the list of the order opening its position")
		assert.ErrorContains(t, err, "order 9: isolated position not open yet: order 0 opens the one on BTCUSD-PERP", "WebsocketSubmitOrders should name the close and the order opening the position")
		assert.Nil(t, placed, "WebsocketSubmitOrders should return no responses for orders refused before any list is sent")
		assert.Equal(t, []testRequest{
			{Method: "private/get-positions", Params: `{"instrument_name":"BTCUSD-PERP"}`},
			{Method: "private/get-positions", Params: `{"instrument_name":"BTCUSD-PERP"}`},
		}, fullLookups(), "WebsocketSubmitOrders should look up the isolated position of each isolated margin order only")
		assert.Empty(t, fullVenue.received("private/create-order-list"), "WebsocketSubmitOrders should send no list of orders holding one it refuses")
	})

	// An isolated margin order whose isolated position cannot be looked up is refused before any order is sent, as it could
	// open a second one
	unknownEx, unknownLookups := newRoutesServerExchange(t, map[string]testRoute{
		"private/get-positions": func(string) (string, *APIError) { return "", &APIError{Code: 50001, Message: "INTERNAL_SERVER_ERROR"} },
	})
	unknown := []*order.Submit{testSubmit(), testSubmit()}
	for _, s := range unknown {
		s.Exchange = unknownEx.Name
	}
	unknown[1].MarginType = margin.Isolated
	got, err = unknownEx.WebsocketSubmitOrders(t.Context(), unknown)
	require.ErrorAs(t, err, &apiErr, "WebsocketSubmitOrders must return the error looking up an isolated margin order's position")
	assert.Equal(t, &APIError{Code: 50001, Message: "INTERNAL_SERVER_ERROR"}, apiErr, "WebsocketSubmitOrders should return Crypto.com's error looking up the position")
	assert.ErrorContains(t, err, "order 1: ", "WebsocketSubmitOrders should name the order whose position it could not look up by its index")
	assert.Nil(t, got, "WebsocketSubmitOrders should return no responses, sending no order")
	assert.Equal(t, []testRequest{{Method: "private/get-positions", Params: `{"instrument_name":"BTCUSD-PERP"}`}}, unknownLookups(), "WebsocketSubmitOrders should look up only the isolated margin order's position")
}

func TestListSubmitResponses(t *testing.T) {
	t.Parallel()
	sent := func(orders []*order.Submit) []*orderRequest {
		requests := make([]*orderRequest, len(orders))
		for i, s := range orders {
			requests[i] = &orderRequest{clientOrderID: s.ClientOrderID}
		}
		return requests
	}
	orders := []*order.Submit{testSubmit(), testSubmit()}
	responses := make([]*order.SubmitResponse, 2)
	require.NoError(t, listSubmitResponses(orders, sent(orders), []int{1}, []OrderListEntryResponse{{Index: 3}}, responses), "listSubmitResponses must not error for an entry out of range")
	assert.Nil(t, responses[0], "listSubmitResponses should only set the responses of the list's orders")
	assert.ErrorIs(t, responses[1].SubmissionError, errOrderListOutcomeUnknown, "listSubmitResponses should report an order without an entry as having an unknown outcome")
	assert.Equal(t, order.UnknownStatus, responses[1].Status, "listSubmitResponses should give an order without an entry an unknown status")
	t.Run("entries indexed at the list's length or below zero", func(t *testing.T) {
		t.Parallel()
		outside := make([]*order.SubmitResponse, 2)
		insideOrders := []*order.Submit{testSubmit(), testSubmit()}
		require.NoError(t, listSubmitResponses(insideOrders, sent(insideOrders), []int{1}, []OrderListEntryResponse{{Index: 1, Code: 306}, {Index: -1, Code: 306}}, outside), "listSubmitResponses must not error for entries outside the list")
		require.NotNil(t, outside[1], "listSubmitResponses must set the response of the list's order")
		assert.Equal(t, order.UnknownStatus, outside[1].Status, "listSubmitResponses should ignore entries outside the list")
	})
	t.Run("an order without an entry or rejected carries the client order ID it was sent with", func(t *testing.T) {
		t.Parallel()
		marginOrders := []*order.Submit{testSubmit(), testSubmit(), testSubmit()}
		for _, s := range marginOrders {
			s.Pair, s.AssetType, s.TimeInForce, s.ClientOrderID = testSpotPair, asset.Margin, order.GoodTillCancel, ""
		}
		requests := []*orderRequest{{clientOrderID: "generated_0"}, {clientOrderID: "generated_1"}, {clientOrderID: "generated_2"}}
		got := make([]*order.SubmitResponse, 3)
		// The rejection echoes another client order ID than the one sent, which is the one the order is found by
		require.NoError(t, listSubmitResponses(marginOrders, requests, []int{2, 0}, []OrderListEntryResponse{{Index: 1, Code: 306, Message: "INSUFFICIENT_AVAILABLE_BALANCE", ClientOrderID: "echoed"}}, got), "listSubmitResponses must not error")
		assert.Nil(t, got[1], "listSubmitResponses should only set the responses of the list's orders")
		require.NotNil(t, got[2], "listSubmitResponses must set the response of the order without an entry")
		assert.Equal(t, order.UnknownStatus, got[2].Status, "listSubmitResponses should give an order without an entry an unknown status")
		assert.Equal(t, "generated_2", got[2].ClientOrderID, "listSubmitResponses should give an order without an entry the client order ID its request was sent with")
		require.NotNil(t, got[0], "listSubmitResponses must set the response of the rejected order")
		assert.Equal(t, order.Rejected, got[0].Status, "listSubmitResponses should report the order its entry rejects rejected")
		assert.Equal(t, "generated_0", got[0].ClientOrderID, "listSubmitResponses should give a rejected order the client order ID its request was sent with")
		for i, s := range marginOrders {
			assert.Emptyf(t, s.ClientOrderID, "listSubmitResponses should leave order %d's submission without a client order ID", i)
		}
	})
	t.Run("an accepted order carries the client order ID it was sent with", func(t *testing.T) {
		t.Parallel()
		marginOrders := []*order.Submit{testSubmit(), testSubmit()}
		for _, s := range marginOrders {
			s.Pair, s.AssetType, s.TimeInForce, s.ClientOrderID = testSpotPair, asset.Margin, order.GoodTillCancel, ""
		}
		requests := []*orderRequest{{clientOrderID: "generated_0"}, {clientOrderID: "generated_1"}}
		got := make([]*order.SubmitResponse, 2)
		require.NoError(t, listSubmitResponses(marginOrders, requests, []int{0, 1}, []OrderListEntryResponse{{Index: 0, OrderID: "100"}, {Index: 1, OrderID: "101", ClientOrderID: "echoed"}}, got), "listSubmitResponses must not error")
		for i, orderID := range []string{"100", "101"} {
			require.NotNilf(t, got[i], "listSubmitResponses must set order %d's response", i)
			assert.Equalf(t, order.New, got[i].Status, "listSubmitResponses should report order %d new", i)
			assert.Equalf(t, orderID, got[i].OrderID, "listSubmitResponses should return order %d's order ID", i)
			assert.Equalf(t, requests[i].clientOrderID, got[i].ClientOrderID, "listSubmitResponses should give order %d the client order ID its request was sent with, whatever its entry names", i)
		}
	})
	accepted := OrderListEntryResponse{Index: 0, OrderID: "100"}
	rejected := OrderListEntryResponse{Index: 0, Code: 306, Message: "INSUFFICIENT_AVAILABLE_BALANCE"}
	for _, tc := range []struct {
		name    string
		entries []OrderListEntryResponse
	}{
		{"an acceptance, then a rejection", []OrderListEntryResponse{accepted, rejected}},
		{"a rejection, then an acceptance", []OrderListEntryResponse{rejected, accepted}},
		{"acceptances with different order IDs", []OrderListEntryResponse{accepted, {Index: 0, OrderID: "101"}}},
		{"an acceptance, a rejection and the acceptance again", []OrderListEntryResponse{accepted, rejected, accepted}},
	} {
		t.Run("entries naming an order differently: "+tc.name, func(t *testing.T) {
			t.Parallel()
			listOrders := []*order.Submit{testSubmit(), testSubmit()}
			got := make([]*order.SubmitResponse, 2)
			entries := append(slices.Clone(tc.entries), OrderListEntryResponse{Index: 1, OrderID: "102"}, OrderListEntryResponse{Index: 1, OrderID: "102"})
			require.NoError(t, listSubmitResponses(listOrders, sent(listOrders), []int{0, 1}, entries, got), "listSubmitResponses must not error")
			require.NotNil(t, got[0], "listSubmitResponses must set the response of the order whose entries conflict")
			assert.Equal(t, order.UnknownStatus, got[0].Status, "listSubmitResponses should give an order whose entries conflict an unknown status")
			assert.ErrorIs(t, got[0].SubmissionError, errOrderListOutcomeUnknown, "listSubmitResponses should report the outcome of an order whose entries conflict unknown")
			assert.Empty(t, got[0].OrderID, "listSubmitResponses should give an order whose entries conflict no order ID")
			assert.Equal(t, tradingTestOrderClientOrderID, got[0].ClientOrderID, "listSubmitResponses should give an order whose entries conflict the client order ID it was sent with")
			require.NotNil(t, got[1], "listSubmitResponses must set the response of the order whose entries agree")
			assert.Equal(t, order.New, got[1].Status, "listSubmitResponses should take identical entries for an order as one")
			assert.Equal(t, "102", got[1].OrderID, "listSubmitResponses should return the order ID identical entries give")
		})
	}
	err := listSubmitResponses(orders, sent(orders), []int{0}, []OrderListEntryResponse{{Index: 0}}, responses)
	assert.ErrorIs(t, err, order.ErrOrderIDNotSet, "listSubmitResponses should refuse an accepted entry without an order ID")
	assert.Nil(t, responses[0], "listSubmitResponses should leave a list's responses unset when it cannot read an entry")

	// The orders after an entry it cannot read may have been placed, so none of the list is reported rejected
	orders = []*order.Submit{testSubmit(), testSubmit(), testSubmit()}
	responses = make([]*order.SubmitResponse, 3)
	err = listSubmitResponses(orders, sent(orders), []int{0, 1, 2}, []OrderListEntryResponse{{Index: 0, OrderID: "100"}, {Index: 1}, {Index: 2, OrderID: "102"}}, responses)
	assert.ErrorIs(t, err, order.ErrOrderIDNotSet, "listSubmitResponses should refuse an accepted entry without an order ID among others")
	assert.Equal(t, make([]*order.SubmitResponse, 3), responses, "listSubmitResponses should leave every response of a list unset when it cannot read one of its entries")
}

func TestOrderListOutcomes(t *testing.T) {
	t.Parallel()
	accepted := OrderListEntryResponse{Index: 0, OrderID: "100"}
	rejected := OrderListEntryResponse{Index: 0, Code: 306, Message: "INSUFFICIENT_AVAILABLE_BALANCE"}
	second := OrderListEntryResponse{Index: 1, OrderID: "101"}
	for _, tc := range []struct {
		name        string
		orders      int
		entries     []OrderListEntryResponse
		outcomes    []*OrderListEntryResponse
		conflicting []bool
	}{
		{name: "no orders", outcomes: []*OrderListEntryResponse{}, conflicting: []bool{}},
		{name: "no entries", orders: 2, outcomes: []*OrderListEntryResponse{nil, nil}, conflicting: []bool{false, false}},
		{name: "an entry for each order, out of order", orders: 2, entries: []OrderListEntryResponse{second, accepted}, outcomes: []*OrderListEntryResponse{&accepted, &second}, conflicting: []bool{false, false}},
		{name: "an entry for one order of two", orders: 2, entries: []OrderListEntryResponse{second}, outcomes: []*OrderListEntryResponse{nil, &second}, conflicting: []bool{false, false}},
		{
			name:        "entries naming no order of the list",
			orders:      2,
			entries:     []OrderListEntryResponse{{Index: -1}, {Index: 2}, {Index: math.MaxInt64}, {Index: math.MinInt64}},
			outcomes:    []*OrderListEntryResponse{nil, nil},
			conflicting: []bool{false, false},
		},
		{name: "identical entries for an order", orders: 1, entries: []OrderListEntryResponse{accepted, accepted}, outcomes: []*OrderListEntryResponse{&accepted}, conflicting: []bool{false}},
		{name: "an acceptance and a rejection", orders: 2, entries: []OrderListEntryResponse{accepted, second, rejected}, outcomes: []*OrderListEntryResponse{nil, &second}, conflicting: []bool{true, false}},
		{name: "a rejection and an acceptance", orders: 1, entries: []OrderListEntryResponse{rejected, accepted}, outcomes: []*OrderListEntryResponse{nil}, conflicting: []bool{true}},
		{name: "conflicting entries, then one of them again", orders: 1, entries: []OrderListEntryResponse{accepted, rejected, accepted}, outcomes: []*OrderListEntryResponse{nil}, conflicting: []bool{true}},
		{name: "acceptances with different order IDs", orders: 1, entries: []OrderListEntryResponse{accepted, {Index: 0, OrderID: "200"}}, outcomes: []*OrderListEntryResponse{nil}, conflicting: []bool{true}},
		{name: "entries differing only in their messages", orders: 1, entries: []OrderListEntryResponse{rejected, {Index: 0, Code: 306, Message: "OTHER"}}, outcomes: []*OrderListEntryResponse{nil}, conflicting: []bool{true}},
		{name: "acceptances differing only in their messages", orders: 1, entries: []OrderListEntryResponse{accepted, {Index: 0, OrderID: "100", Message: "ok"}}, outcomes: []*OrderListEntryResponse{nil}, conflicting: []bool{true}},
		{name: "acceptances differing only in their client order IDs", orders: 1, entries: []OrderListEntryResponse{accepted, {Index: 0, OrderID: "100", ClientOrderID: "other"}}, outcomes: []*OrderListEntryResponse{nil}, conflicting: []bool{true}},
		{name: "entries differing only in their codes", orders: 1, entries: []OrderListEntryResponse{accepted, {Index: 0, Code: 316, OrderID: "100"}}, outcomes: []*OrderListEntryResponse{nil}, conflicting: []bool{true}},
		{name: "a conflict beside an entry out of range", orders: 1, entries: []OrderListEntryResponse{accepted, {Index: 1, Code: 306}, rejected}, outcomes: []*OrderListEntryResponse{nil}, conflicting: []bool{true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			outcomes, conflicting := orderListOutcomes(tc.orders, tc.entries)
			assert.Equal(t, tc.outcomes, outcomes, "orderListOutcomes should return the entry giving each order its outcome")
			assert.Equal(t, tc.conflicting, conflicting, "orderListOutcomes should report which orders' entries conflict")
		})
	}
	t.Run("an outcome is the entry itself", func(t *testing.T) {
		t.Parallel()
		entries := []OrderListEntryResponse{second, accepted}
		outcomes, _ := orderListOutcomes(2, entries)
		require.Len(t, outcomes, 2, "orderListOutcomes must return an outcome for each order")
		assert.Same(t, &entries[1], outcomes[0], "orderListOutcomes should point to the first order's entry")
		assert.Same(t, &entries[0], outcomes[1], "orderListOutcomes should point to the second order's entry")
	})
}

// riskManagementFieldSettings returns, by name, risk management modes each setting one of their fields alone
func riskManagementFieldSettings() map[string]order.RiskManagementModes {
	settings := map[string]order.RiskManagementModes{"a risk management mode": {Mode: "full"}}
	legs := map[string]func(*order.RiskManagementModes) *order.RiskManagement{
		"take profit": func(r *order.RiskManagementModes) *order.RiskManagement { return &r.TakeProfit },
		"stop loss":   func(r *order.RiskManagementModes) *order.RiskManagement { return &r.StopLoss },
		"stop entry":  func(r *order.RiskManagementModes) *order.RiskManagement { return &r.StopEntry },
	}
	fields := map[string]func(*order.RiskManagement){
		"enabled":            func(r *order.RiskManagement) { r.Enabled = true },
		"trigger price type": func(r *order.RiskManagement) { r.TriggerPriceType = order.MarkPrice },
		"price":              func(r *order.RiskManagement) { r.Price = 45000 },
		"limit price":        func(r *order.RiskManagement) { r.LimitPrice = 44000 },
		"order type":         func(r *order.RiskManagement) { r.OrderType = order.Limit },
	}
	for leg, of := range legs {
		for field, set := range fields {
			var modes order.RiskManagementModes
			set(of(&modes))
			settings["a "+leg+" "+field] = modes
		}
	}
	return settings
}

func TestNewOrderAmendment(t *testing.T) {
	t.Parallel()
	cro := currency.NewPairWithDelimiter("CRO", "USD", currency.UnderscoreDelimiter)
	croBTC := currency.NewPairWithDelimiter("CRO", "BTC", currency.UnderscoreDelimiter)
	notFound := func(string) (string, *APIError) { return "", &APIError{Code: 40401, Message: "NOT_FOUND"} }
	const limitOrder = `{"order_id":"1","order_type":"LIMIT","time_in_force":"GOOD_TILL_CANCEL","exec_inst":["POST_ONLY"],"side":"BUY","quantity":"0.0100","limit_price":"78000.0","status":"ACTIVE","instrument_name":"BTC_USD"}`
	const stopLossOrder = `{"order_id":"1","order_type":"STOP_LOSS","side":"SELL","quantity":"10","limit_price":"0","ref_price":"0.028","ref_price_type":"MARK_PRICE","status":"ACTIVE","instrument_name":"CRO_USD"}`
	const stopLimitOrder = `{"order_id":"1","order_type":"STOP_LIMIT","side":"SELL","quantity":"10","limit_price":"0.0278","ref_price":"0.028","status":"ACTIVE","instrument_name":"CRO_USD"}`
	orderLookup := []testRequest{{Method: "private/get-order-detail", Params: `{"order_id":"1"}`}}
	advancedLookup := []testRequest{
		{Method: "private/get-order-detail", Params: `{"order_id":"1"}`},
		{Method: "private/advanced/get-order-detail", Params: `{"order_id":"1"}`},
	}
	// The cases run in order, before the refusals below call newOrderAmendment too
	for _, tc := range []struct {
		name     string
		m        order.Modify
		routes   map[string]testRoute
		exp      *orderAmendment
		requests []testRequest
	}{
		{
			name: "a limit order given its price and quantity",
			m:    order.Modify{OrderID: "1", Type: order.Limit, AssetType: asset.Spot, Pair: testSpotPair, Price: 77000, Amount: 0.02},
			exp:  &orderAmendment{order: &AmendOrderRequest{OrderID: "1", NewPrice: 77000, NewQuantity: 0.02}, price: 77000, amount: 0.02},
		},
		{
			name: "a limit order named by its client order ID and given a new one",
			m:    order.Modify{ClientOrderID: "original", NewClientOrderID: "renamed", Type: order.Limit, AssetType: asset.PerpetualSwap, Pair: testPerpetualPair, Price: 77000, Amount: 0.02},
			exp:  &orderAmendment{order: &AmendOrderRequest{OriginalClientOrderID: "original", ClientOrderID: "renamed", NewPrice: 77000, NewQuantity: 0.02}, price: 77000, amount: 0.02},
		},
		{
			name: "a stop limit order given its prices and quantity",
			m:    order.Modify{OrderID: "5755600460443882762", Type: order.StopLimit, AssetType: asset.Spot, Pair: cro, Price: 0.0278, Amount: 10, TriggerPrice: 0.0279},
			exp:  &orderAmendment{trigger: &AmendAdvancedOrderRequest{OrderID: "5755600460443882762", NewQuantity: 10, NewPrice: new(types.Number(0.0278)), NewReferencePrice: 0.0279}, price: 0.0278, amount: 10},
		},
		{
			name: "a stop limit order named by its client order ID",
			m:    order.Modify{ClientOrderID: "stop", Type: order.StopLimit, AssetType: asset.Spot, Pair: cro, Price: 0.0278, Amount: 10, TriggerPrice: 0.0279},
			exp:  &orderAmendment{trigger: &AmendAdvancedOrderRequest{ClientOrderID: "stop", NewQuantity: 10, NewPrice: new(types.Number(0.0278)), NewReferencePrice: 0.0279}, price: 0.0278, amount: 10},
		},
		{
			name: "a stop order given a limit price, which would make it a stop limit order",
			m:    order.Modify{OrderID: "5755600460443882762", Type: order.Stop, AssetType: asset.Spot, Pair: cro, Price: 0.0278, Amount: 10, TriggerPrice: 0.0279},
			exp:  &orderAmendment{trigger: &AmendAdvancedOrderRequest{OrderID: "5755600460443882762", NewQuantity: 10, NewPrice: new(types.Number(0)), NewReferencePrice: 0.0279}, amount: 10},
		},
		{
			name: "a stop market order given its quantity alone",
			m:    order.Modify{OrderID: "5755600460443882762", Type: order.StopMarket, AssetType: asset.Spot, Pair: cro, Amount: 10, TriggerPrice: 0.0279},
			exp:  &orderAmendment{trigger: &AmendAdvancedOrderRequest{OrderID: "5755600460443882762", NewQuantity: 10, NewPrice: new(types.Number(0)), NewReferencePrice: 0.0279}, amount: 10},
		},
		{
			name: "a take profit order given its quantity alone",
			m:    order.Modify{OrderID: "5755600460443882762", Type: order.TakeProfit, AssetType: asset.Spot, Pair: cro, Amount: 10, TriggerPrice: 0.0281},
			exp:  &orderAmendment{trigger: &AmendAdvancedOrderRequest{OrderID: "5755600460443882762", NewQuantity: 10, NewPrice: new(types.Number(0)), NewReferencePrice: 0.0281}, amount: 10},
		},
		{
			name: "a take profit market order given a limit price, which would make it a take profit limit order",
			m:    order.Modify{OrderID: "5755600460443882762", Type: order.TakeProfitMarket, AssetType: asset.Spot, Pair: cro, Price: 0.0282, Amount: 10, TriggerPrice: 0.0281},
			exp:  &orderAmendment{trigger: &AmendAdvancedOrderRequest{OrderID: "5755600460443882762", NewQuantity: 10, NewPrice: new(types.Number(0)), NewReferencePrice: 0.0281}, amount: 10},
		},
		{
			name:     "a limit order given its price, its quantity restated",
			m:        order.Modify{OrderID: "1", Type: order.Limit, AssetType: asset.Spot, Pair: testSpotPair, Price: 77000},
			routes:   map[string]testRoute{"private/get-order-detail": testResult(limitOrder)},
			exp:      &orderAmendment{order: &AmendOrderRequest{OrderID: "1", NewPrice: 77000, NewQuantity: 0.01}, price: 77000, amount: 0.01, timeInForce: order.GoodTillCancel | order.PostOnly},
			requests: orderLookup,
		},
		{
			name:     "a limit order given its quantity, its price restated",
			m:        order.Modify{OrderID: "1", Type: order.Limit, AssetType: asset.Spot, Pair: testSpotPair, Amount: 0.02},
			routes:   map[string]testRoute{"private/get-order-detail": testResult(limitOrder)},
			exp:      &orderAmendment{order: &AmendOrderRequest{OrderID: "1", NewPrice: 78000, NewQuantity: 0.02}, price: 78000, amount: 0.02, timeInForce: order.GoodTillCancel | order.PostOnly},
			requests: orderLookup,
		},
		{
			name:     "a partly filled limit order given its type alone, its quantity and limit price restated",
			m:        order.Modify{OrderID: "1", Type: order.Limit, AssetType: asset.Spot, Pair: testSpotPair},
			routes:   map[string]testRoute{"private/get-order-detail": testResult(`{"order_id":"1","order_type":"LIMIT","time_in_force":"GOOD_TILL_CANCEL","side":"BUY","quantity":"0.01234","limit_price":"78000.0","avg_price":"77990.5","cumulative_quantity":"0.0040","status":"ACTIVE","instrument_name":"BTC_USD"}`)},
			exp:      &orderAmendment{order: &AmendOrderRequest{OrderID: "1", NewPrice: 78000, NewQuantity: 0.01234}, price: 78000, amount: 0.01234, timeInForce: order.GoodTillCancel},
			requests: orderLookup,
		},
		{
			name:     "a partly filled limit order given its price, its quantity restated",
			m:        order.Modify{OrderID: "1", Type: order.Limit, AssetType: asset.Spot, Pair: testSpotPair, Price: 77000},
			routes:   map[string]testRoute{"private/get-order-detail": testResult(`{"order_id":"1","order_type":"LIMIT","time_in_force":"GOOD_TILL_CANCEL","side":"BUY","quantity":"0.01234","limit_price":"78000.0","avg_price":"77990.5","cumulative_quantity":"0.0040","status":"ACTIVE","instrument_name":"BTC_USD"}`)},
			exp:      &orderAmendment{order: &AmendOrderRequest{OrderID: "1", NewPrice: 77000, NewQuantity: 0.01234}, price: 77000, amount: 0.01234, timeInForce: order.GoodTillCancel},
			requests: orderLookup,
		},
		{
			name: "a partly filled order list leg only the advanced order methods hold given its type alone, its quantity and limit price restated",
			m:    order.Modify{OrderID: "1", Type: order.Limit, AssetType: asset.Spot, Pair: croBTC},
			routes: map[string]testRoute{
				"private/get-order-detail":          notFound,
				"private/advanced/get-order-detail": testResult(`{"order_id":"1","order_type":"LIMIT","side":"BUY","quantity":"12000","limit_price":"0.0000012345","avg_price":"0.0000012340","cumulative_quantity":"4000","status":"ACTIVE","instrument_name":"CRO_BTC","list_id":"9","leg_id":"2"}`),
			},
			exp:      &orderAmendment{trigger: &AmendAdvancedOrderRequest{OrderID: "1", NewQuantity: 12000, NewPrice: new(types.Number(0.0000012345))}, price: 0.0000012345, amount: 12000},
			requests: advancedLookup,
		},
		{
			name: "a partly filled order list leg only the advanced order methods hold given its price, its quantity restated",
			m:    order.Modify{OrderID: "1", Type: order.Limit, AssetType: asset.Spot, Pair: croBTC, Price: 0.0000012347},
			routes: map[string]testRoute{
				"private/get-order-detail":          notFound,
				"private/advanced/get-order-detail": testResult(`{"order_id":"1","order_type":"LIMIT","side":"BUY","quantity":"12000","limit_price":"0.0000012345","avg_price":"0.0000012340","cumulative_quantity":"4000","status":"ACTIVE","instrument_name":"CRO_BTC","list_id":"9","leg_id":"2"}`),
			},
			exp:      &orderAmendment{trigger: &AmendAdvancedOrderRequest{OrderID: "1", NewQuantity: 12000, NewPrice: new(types.Number(0.0000012347))}, price: 0.0000012347, amount: 12000},
			requests: advancedLookup,
		},
		{
			name:     "a limit order given its price, quantity and own time in force",
			m:        order.Modify{OrderID: "1", Type: order.Limit, AssetType: asset.Spot, Pair: testSpotPair, Price: 77000, Amount: 0.02, TimeInForce: order.PostOnly},
			routes:   map[string]testRoute{"private/get-order-detail": testResult(limitOrder)},
			exp:      &orderAmendment{order: &AmendOrderRequest{OrderID: "1", NewPrice: 77000, NewQuantity: 0.02}, price: 77000, amount: 0.02, timeInForce: order.GoodTillCancel | order.PostOnly},
			requests: orderLookup,
		},
		{
			name: "a stop loss order modified without its type, which only the advanced order methods hold",
			m:    order.Modify{OrderID: "1", AssetType: asset.Spot, Pair: cro, Price: 0.0279, Amount: 10},
			routes: map[string]testRoute{
				"private/get-order-detail":          notFound,
				"private/advanced/get-order-detail": testResult(`{"order_id":"1","order_type":"STOP_LOSS","side":"SELL","quantity":"10","limit_price":"0","ref_price":"0.028","status":"ACTIVE","instrument_name":"CRO_USD"}`),
			},
			exp:      &orderAmendment{trigger: &AmendAdvancedOrderRequest{OrderID: "1", NewQuantity: 10, NewPrice: new(types.Number(0))}, amount: 10, orderType: order.StopMarket},
			requests: advancedLookup,
		},
		{
			name:     "a take profit order modified as any type, which the trading methods report",
			m:        order.Modify{OrderID: "1", Type: order.AnyType, AssetType: asset.Spot, Pair: cro, Price: 0.0279, Amount: 10},
			routes:   map[string]testRoute{"private/get-order-detail": testResult(`{"order_id":"1","order_type":"TAKE_PROFIT","side":"SELL","quantity":"10","limit_price":"0","ref_price":"0.03","status":"ACTIVE","instrument_name":"CRO_USD"}`)},
			exp:      &orderAmendment{trigger: &AmendAdvancedOrderRequest{OrderID: "1", NewQuantity: 10, NewPrice: new(types.Number(0))}, amount: 10, orderType: order.TakeProfitMarket},
			requests: orderLookup,
		},
		{
			name:     "a stop loss order modified as a stop market order",
			m:        order.Modify{OrderID: "1", Type: order.StopMarket, AssetType: asset.Spot, Pair: cro, TriggerPrice: 0.0279},
			routes:   map[string]testRoute{"private/get-order-detail": testResult(stopLossOrder)},
			exp:      &orderAmendment{trigger: &AmendAdvancedOrderRequest{OrderID: "1", NewQuantity: 10, NewPrice: new(types.Number(0)), NewReferencePrice: 0.0279}, amount: 10},
			requests: orderLookup,
		},
		{
			name:     "a stop limit order amended to a stop market order",
			m:        order.Modify{OrderID: "1", Type: order.Stop, AssetType: asset.Spot, Pair: cro, TriggerPrice: 0.0279},
			routes:   map[string]testRoute{"private/get-order-detail": testResult(stopLimitOrder)},
			exp:      &orderAmendment{trigger: &AmendAdvancedOrderRequest{OrderID: "1", NewQuantity: 10, NewPrice: new(types.Number(0)), NewReferencePrice: 0.0279}, amount: 10},
			requests: orderLookup,
		},
		{
			name:     "a stop loss order given a new trigger price and a price without its type, which keeps it a stop loss order",
			m:        order.Modify{OrderID: "1", AssetType: asset.Spot, Pair: cro, Price: 0.0279, TriggerPrice: 0.0281},
			routes:   map[string]testRoute{"private/get-order-detail": testResult(stopLossOrder)},
			exp:      &orderAmendment{trigger: &AmendAdvancedOrderRequest{OrderID: "1", NewQuantity: 10, NewPrice: new(types.Number(0)), NewReferencePrice: 0.0281}, amount: 10, orderType: order.StopMarket},
			requests: orderLookup,
		},
		{
			name:     "a take profit order given a new trigger price and a price without its type, which keeps it a take profit order",
			m:        order.Modify{OrderID: "1", AssetType: asset.Spot, Pair: cro, Price: 0.0279, TriggerPrice: 0.0281},
			routes:   map[string]testRoute{"private/get-order-detail": testResult(`{"order_id":"1","order_type":"TAKE_PROFIT","side":"SELL","quantity":"10","limit_price":"0","ref_price":"0.028","ref_price_type":"MARK_PRICE","status":"ACTIVE","instrument_name":"CRO_USD"}`)},
			exp:      &orderAmendment{trigger: &AmendAdvancedOrderRequest{OrderID: "1", NewQuantity: 10, NewPrice: new(types.Number(0)), NewReferencePrice: 0.0281}, amount: 10, orderType: order.TakeProfitMarket},
			requests: orderLookup,
		},
		{
			name:     "a stop limit order given a new trigger price without its type, which keeps its limit price",
			m:        order.Modify{OrderID: "1", AssetType: asset.Spot, Pair: cro, TriggerPrice: 0.0281},
			routes:   map[string]testRoute{"private/get-order-detail": testResult(stopLimitOrder)},
			exp:      &orderAmendment{trigger: &AmendAdvancedOrderRequest{OrderID: "1", NewQuantity: 10, NewPrice: new(types.Number(0.0278)), NewReferencePrice: 0.0281}, price: 0.0278, amount: 10, orderType: order.StopLimit},
			requests: orderLookup,
		},
		{
			name:     "a stop limit order priced at its reference price moved to its stop form by its type alone",
			m:        order.Modify{OrderID: "1", Type: order.Stop, AssetType: asset.Spot, Pair: cro},
			routes:   map[string]testRoute{"private/get-order-detail": testResult(`{"order_id":"1","order_type":"STOP_LIMIT","side":"SELL","quantity":"10","limit_price":"0.028","ref_price":"0.028","status":"ACTIVE","instrument_name":"CRO_USD"}`)},
			exp:      &orderAmendment{trigger: &AmendAdvancedOrderRequest{OrderID: "1", NewQuantity: 10, NewPrice: new(types.Number(0))}, amount: 10},
			requests: orderLookup,
		},
		{
			name:     "a stop loss order amended to a stop limit order",
			m:        order.Modify{OrderID: "1", Type: order.StopLimit, AssetType: asset.Spot, Pair: cro, Price: 0.0279, TriggerPrice: 0.028},
			routes:   map[string]testRoute{"private/get-order-detail": testResult(stopLossOrder)},
			exp:      &orderAmendment{trigger: &AmendAdvancedOrderRequest{OrderID: "1", NewQuantity: 10, NewPrice: new(types.Number(0.0279)), NewReferencePrice: 0.028}, price: 0.0279, amount: 10},
			requests: orderLookup,
		},
		{
			name:     "a stop limit order given its own trigger price type",
			m:        order.Modify{OrderID: "1", Type: order.StopLimit, AssetType: asset.Spot, Pair: cro, Price: 0.0278, Amount: 10, TriggerPrice: 0.0279, TriggerPriceType: order.MarkPrice},
			routes:   map[string]testRoute{"private/get-order-detail": testResult(`{"order_id":"1","order_type":"STOP_LIMIT","side":"SELL","quantity":"10","limit_price":"0.0278","ref_price":"0.028","ref_price_type":"MARK_PRICE","status":"ACTIVE","instrument_name":"CRO_USD"}`)},
			exp:      &orderAmendment{trigger: &AmendAdvancedOrderRequest{OrderID: "1", NewQuantity: 10, NewPrice: new(types.Number(0.0278)), NewReferencePrice: 0.0279}, price: 0.0278, amount: 10},
			requests: orderLookup,
		},
		{
			name: "an order list's limit leg, which only the advanced order methods hold",
			m:    order.Modify{OrderID: "1", Type: order.Limit, AssetType: asset.Spot, Pair: testSpotPair, Price: 77000},
			routes: map[string]testRoute{
				"private/get-order-detail":          notFound,
				"private/advanced/get-order-detail": testResult(`{"order_id":"1","order_type":"LIMIT","side":"BUY","quantity":"0.0100","limit_price":"78000.0","status":"ACTIVE","instrument_name":"BTC_USD"}`),
			},
			exp:      &orderAmendment{trigger: &AmendAdvancedOrderRequest{OrderID: "1", NewQuantity: 0.01, NewPrice: new(types.Number(77000))}, price: 77000, amount: 0.01},
			requests: advancedLookup,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex, received := newRoutesServerExchange(t, tc.routes)
			got, err := ex.newOrderAmendment(t.Context(), &tc.m)
			require.NoErrorf(t, err, "newOrderAmendment must not error for %s", tc.name)
			assert.Equalf(t, tc.exp, got, "newOrderAmendment should amend %s", tc.name)
			assert.Equalf(t, tc.requests, received(), "newOrderAmendment should send the order lookups expected for %s", tc.name)
		})
	}

	refuser, _ := newRoutesServerExchange(t, nil)
	answering := func(detail string) *Exchange {
		ex, _ := newRoutesServerExchange(t, map[string]testRoute{"private/get-order-detail": testResult(detail)})
		return ex
	}
	answeringAdvanced := func(detail string) *Exchange {
		ex, _ := newRoutesServerExchange(t, map[string]testRoute{"private/get-order-detail": notFound, "private/advanced/get-order-detail": testResult(detail)})
		return ex
	}
	// The refusals run in order, as the cases below call newOrderAmendment too
	for _, tc := range []struct {
		name string
		ex   *Exchange
		m    *order.Modify
		err  error
	}{
		{"a nil modification", refuser, nil, order.ErrModifyOrderIsNil},
		{"an unsupported asset", refuser, &order.Modify{OrderID: "1", Type: order.Limit, AssetType: asset.Options, Pair: testPerpetualPair, Price: 77000, Amount: 0.02}, asset.ErrNotSupported},
		{"a slippage tolerance, before looking the order up", refuser, &order.Modify{OrderID: "1", Type: order.Limit, AssetType: asset.Spot, Pair: testSpotPair, Price: 77000, SlippageTolerance: 0.01}, errSlippageUnsupported},
		{"a negative slippage tolerance", refuser, &order.Modify{OrderID: "1", Type: order.Limit, AssetType: asset.Spot, Pair: testSpotPair, Price: 77000, Amount: 0.02, SlippageTolerance: -0.01}, errSlippageUnsupported},
		{"an order whose lookup fails", newUnavailableServerExchange(t), &order.Modify{OrderID: "1", Type: order.Limit, AssetType: asset.Spot, Pair: testSpotPair, Price: 77000}, request.ErrBadStatus},
		{"an order of an unknown type", answering(strings.Replace(limitOrder, `"LIMIT"`, `"TRAILING_STOP"`, 1)), &order.Modify{OrderID: "1", Type: order.Limit, AssetType: asset.Spot, Pair: testSpotPair, Price: 77000}, order.ErrUnrecognisedOrderType},
		{"an order of an unknown time in force", answering(strings.Replace(limitOrder, `"GOOD_TILL_CANCEL"`, `"GOOD_TILL_DATE"`, 1)), &order.Modify{OrderID: "1", Type: order.Limit, AssetType: asset.Spot, Pair: testSpotPair, Price: 77000}, order.ErrInvalidTimeInForce},
		{"a time in force other than the order's", answering(limitOrder), &order.Modify{OrderID: "1", Type: order.Limit, AssetType: asset.Spot, Pair: testSpotPair, Price: 77000, Amount: 0.02, TimeInForce: order.ImmediateOrCancel}, errTimeInForceNotAmendable},
		{"a new client order ID for a trigger order", refuser, &order.Modify{OrderID: "5755600460443882762", NewClientOrderID: "renamed", Type: order.StopLimit, AssetType: asset.Spot, Pair: cro, Price: 0.0278, Amount: 10, TriggerPrice: 0.0279}, errClientOrderIDNotAmendable},
		{"a trigger price for a limit order", refuser, &order.Modify{OrderID: "1", Type: order.Limit, AssetType: asset.Spot, Pair: testSpotPair, Price: 77000, Amount: 0.02, TriggerPrice: 78000}, errTriggerPriceUnsupported},
		{"an unknown trigger price type", refuser, &order.Modify{OrderID: "1", Type: order.StopLimit, AssetType: asset.Spot, Pair: cro, Price: 0.0278, Amount: 10, TriggerPrice: 0.0279, TriggerPriceType: order.UnknownPriceType}, errInvalidPriceType},
		{"a trigger price type other than the order's", answering(`{"order_id":"1","order_type":"STOP_LIMIT","side":"SELL","quantity":"10","limit_price":"0.0278","ref_price":"0.028","ref_price_type":"LAST_PRICE","status":"ACTIVE","instrument_name":"CRO_USD"}`), &order.Modify{OrderID: "1", Type: order.StopLimit, AssetType: asset.Spot, Pair: cro, Price: 0.0278, Amount: 10, TriggerPrice: 0.0279, TriggerPriceType: order.MarkPrice}, errPriceTypeNotAmendable},
		{"a trigger price type for a limit order", answering(limitOrder), &order.Modify{OrderID: "1", Type: order.Limit, AssetType: asset.Spot, Pair: testSpotPair, Price: 77000, Amount: 0.02, TriggerPriceType: order.IndexPrice}, errPriceTypeNotAmendable},
		{"a trigger price and its price type for a limit order the trading methods hold", answering(limitOrder), &order.Modify{OrderID: "1", Type: order.Limit, AssetType: asset.Spot, Pair: testSpotPair, Price: 77000, Amount: 0.02, TriggerPrice: 78000, TriggerPriceType: order.MarkPrice}, errPriceTypeNotAmendable},
		{"a type other than the order's, given a trigger price and its price type", answeringAdvanced(stopLossOrder), &order.Modify{OrderID: "1", Type: order.Limit, AssetType: asset.Spot, Pair: cro, Price: 0.0278, Amount: 10, TriggerPrice: 0.0279, TriggerPriceType: order.MarkPrice}, errOrderTypeNotAmendable},
		{"a type other than the order's, restating its quantity", answering(stopLossOrder), &order.Modify{OrderID: "1", Type: order.Limit, AssetType: asset.Spot, Pair: cro, Price: 0.0278}, errOrderTypeNotAmendable},
		{"a type Crypto.com does not place", answering(limitOrder), &order.Modify{OrderID: "1", Type: order.TrailingStop, AssetType: asset.Spot, Pair: testSpotPair, Price: 77000}, order.ErrUnsupportedOrderType},
		{"a take profit type for a stop loss order", answering(stopLossOrder), &order.Modify{OrderID: "1", Type: order.TakeProfit, AssetType: asset.Spot, Pair: cro, TriggerPrice: 0.0279}, errOrderTypeNotAmendable},
		{"a market type for a limit order", answering(limitOrder), &order.Modify{OrderID: "1", Type: order.Market, AssetType: asset.Spot, Pair: testSpotPair, Price: 77000}, errOrderTypeNotAmendable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := tc.ex.newOrderAmendment(t.Context(), tc.m)
			assert.ErrorIsf(t, err, tc.err, "newOrderAmendment should refuse %s", tc.name)
		})
	}
	// These run in order too, as the cases below call newOrderAmendment
	for name, modes := range riskManagementFieldSettings() {
		t.Run("refuses "+name, func(t *testing.T) {
			// Without an amount, which the order's lookup would restate, so a lookup before the refusal fails the test
			m := &order.Modify{OrderID: "1", Type: order.Limit, AssetType: asset.Spot, Pair: testSpotPair, Price: 77000, RiskManagementModes: modes}
			_, err := refuser.newOrderAmendment(t.Context(), m)
			assert.ErrorIsf(t, err, errRiskManagementUnsupported, "newOrderAmendment should refuse %s", name)
		})
	}

	// An instrument name of each asset's form, and a margin order's execution instruction
	assetInstruments := map[asset.Item]string{
		asset.Spot:          `"instrument_name":"CRO_USD"`,
		asset.Margin:        `"instrument_name":"CRO_USD","exec_inst":["MARGIN_ORDER"]`,
		asset.PerpetualSwap: `"instrument_name":"CROUSD-PERP"`,
		asset.Futures:       `"instrument_name":"CROUSD-261030"`,
	}

	// A parallel subtest waits for its parent to return, so these follow the cases above
	t.Run("takes a type of the kind of the order it looks up and refuses another", func(t *testing.T) {
		t.Parallel()
		// Each order type Crypto.com reports, the kind of order an amendment keeps it, its limit price, and whether it is a
		// trigger order, which has a reference price and a reference price type
		stored := []struct {
			orderType  string
			kind       string
			limitPrice float64
			trigger    bool
		}{
			{OrderTypeLimit, OrderTypeLimit, 0.0278, false},
			{OrderTypeMarket, OrderTypeMarket, 0, false},
			{OrderTypeStopLoss, OrderTypeStopLoss, 0, true},
			{OrderTypeStopLimit, OrderTypeStopLoss, 0.0278, true},
			{OrderTypeTakeProfit, OrderTypeTakeProfit, 0, true},
			{OrderTypeTakeProfitLimit, OrderTypeTakeProfit, 0.0278, true},
		}
		storedTypes := map[string]order.Type{OrderTypeLimit: order.Limit, OrderTypeMarket: order.Market, OrderTypeStopLoss: order.StopMarket, OrderTypeStopLimit: order.StopLimit, OrderTypeTakeProfit: order.TakeProfitMarket, OrderTypeTakeProfitLimit: order.TakeProfitLimit}
		// Each type an amendment can give, the kind of order it names, none for the order's own, and whether it is a
		// trigger order's market form, amended without a price, or a limit form, which needs one
		amended := []struct {
			orderType  order.Type
			kind       string
			marketForm bool
			limitForm  bool
		}{
			{order.UnknownType, "", false, false},
			{order.AnyType, "", false, false},
			{order.Limit, OrderTypeLimit, false, true},
			{order.Market, OrderTypeMarket, false, false},
			{order.Stop, OrderTypeStopLoss, true, false},
			{order.StopMarket, OrderTypeStopLoss, true, false},
			{order.StopLimit, OrderTypeStopLoss, false, true},
			{order.TakeProfit, OrderTypeTakeProfit, true, false},
			{order.TakeProfitMarket, OrderTypeTakeProfit, true, false},
			{order.TakeProfitLimit, OrderTypeTakeProfit, false, true},
		}
		holders := []struct {
			name     string
			advanced bool
			listID   string
		}{
			{"the trading methods", false, ""},
			{"the advanced order methods", true, ""},
			{"the advanced order methods as an order list's leg", true, "9"},
		}
		// The order named by its order ID or by its client order ID, on each asset
		named := []order.Modify{
			{OrderID: "1", AssetType: asset.Spot, Pair: testSpotPair},
			{ClientOrderID: "client42", AssetType: asset.Margin, Pair: testSpotPair},
			{ClientOrderID: "client42", AssetType: asset.PerpetualSwap, Pair: testPerpetualPair},
			{OrderID: "1", AssetType: asset.Futures, Pair: testFuturesPair},
		}
		// Amendments that have the order looked up: leaving its quantity to it; leaving its price to it, unless the type
		// is a trigger order's market form, sent without one; giving the price, quantity and time in force, as the order
		// manager does from the order it stores; a new trigger price, for a trigger order's type, alone, with a price or, for
		// a limit form, with a quantity; the trigger price type of a trigger order; and a trigger order's type alone,
		// restating its quantity and sending the price for the form it names
		shapes := []struct {
			name         string
			price        float64
			amount       float64
			triggerPrice float64
			timeInForce  order.TimeInForce
			priceType    order.PriceType
			triggerOnly  bool
			limitOnly    bool
		}{
			{name: "the quantity left to the order", price: 0.0279},
			{name: "the price left to the order", amount: 5, limitOnly: true},
			{name: "the price, quantity and time in force given", price: 0.0279, amount: 5, timeInForce: order.GoodTillCancel},
			{name: "a new trigger price, the price and quantity left to the order", triggerPrice: 0.0281, triggerOnly: true},
			{name: "a new trigger price and the price given, the quantity left to the order", price: 0.0279, triggerPrice: 0.0281, triggerOnly: true},
			{name: "a new trigger price and the quantity given, the price left to the order", amount: 5, triggerPrice: 0.0281, triggerOnly: true, limitOnly: true},
			{name: "the mark price as the trigger price type", price: 0.0279, priceType: order.MarkPrice},
			{name: "the type alone", triggerOnly: true},
		}
		for _, h := range holders {
			for _, s := range stored {
				t.Run("a "+s.orderType+" order held by "+h.name, func(t *testing.T) {
					t.Parallel()
					fields := `"order_id":"1","client_oid":"client42","order_type":"` + s.orderType + `","side":"SELL","quantity":"10","limit_price":"` + strconv.FormatFloat(s.limitPrice, 'f', -1, 64) + `","status":"ACTIVE"`
					if s.trigger {
						fields += `,"ref_price":"0.028","ref_price_type":"MARK_PRICE"`
					}
					if h.listID != "" {
						fields += `,"list_id":"` + h.listID + `"`
					}
					// The order looked up is of the asset the modification names
					routes := make(map[asset.Item]map[string]testRoute, len(assetInstruments))
					for assetType, instrument := range assetInstruments {
						detail := testResult("{" + fields + "," + instrument + "}")
						routes[assetType] = map[string]testRoute{"private/get-order-detail": detail}
						if h.advanced {
							routes[assetType] = map[string]testRoute{"private/get-order-detail": notFound, "private/advanced/get-order-detail": detail}
						}
					}
					for _, a := range amended {
						t.Run("amended as "+a.orderType.String(), func(t *testing.T) {
							t.Parallel()
							for i := range named {
								t.Run(named[i].AssetType.String(), func(t *testing.T) {
									t.Parallel()
									ex, received := newRoutesServerExchange(t, routes[named[i].AssetType])
									for _, sh := range shapes {
										if (sh.triggerOnly && (a.kind == "" || a.kind == OrderTypeLimit || a.kind == OrderTypeMarket)) || (sh.limitOnly && a.marketForm) {
											continue
										}
										m := named[i]
										m.Type, m.Price, m.Amount, m.TriggerPrice, m.TimeInForce, m.TriggerPriceType = a.orderType, sh.price, sh.amount, sh.triggerPrice, sh.timeInForce, sh.priceType
										sent := len(received())
										// A copy is amended, so the expected amendment follows the modification as given
										given := m
										got, err := ex.newOrderAmendment(t.Context(), &given)
										params := `{"client_oid":"client42"}`
										if m.OrderID != "" {
											params = `{"order_id":"1"}`
										}
										lookups := []testRequest{{Method: "private/get-order-detail", Params: params}}
										if h.advanced {
											lookups = append(lookups, testRequest{Method: "private/advanced/get-order-detail", Params: params})
										}
										assert.Equalf(t, lookups, received()[sent:], "newOrderAmendment should look the %s order up by %s for %s", m.AssetType, params, sh.name)
										switch {
										case a.kind != "" && a.kind != s.kind:
											assert.ErrorIsf(t, err, errOrderTypeNotAmendable, "newOrderAmendment should refuse a %s order with %s", m.AssetType, sh.name)
											continue
										case sh.priceType != order.LastPrice && !s.trigger:
											assert.ErrorIsf(t, err, errPriceTypeNotAmendable, "newOrderAmendment should refuse a %s order with %s", m.AssetType, sh.name)
											continue
										}
										price, amount := cmp.Or(m.Price, s.limitPrice), cmp.Or(m.Amount, 10)
										if a.limitForm && price == 0 {
											assert.ErrorIsf(t, err, order.ErrPriceMustBeSetIfLimitOrder, "newOrderAmendment should refuse a %s order with %s, as it has no price", m.AssetType, sh.name)
											continue
										}
										var orderType order.Type
										marketForm := a.marketForm
										if a.kind == "" {
											orderType = storedTypes[s.orderType]
											marketForm = s.orderType == OrderTypeStopLoss || s.orderType == OrderTypeTakeProfit
										}
										if marketForm {
											price = 0
										}
										exp := &orderAmendment{price: price, amount: amount, orderType: orderType}
										if h.advanced || s.trigger {
											exp.trigger = &AmendAdvancedOrderRequest{OrderID: m.OrderID, ClientOrderID: m.ClientOrderID, NewQuantity: types.Number(amount), NewPrice: new(types.Number(price)), NewReferencePrice: types.Number(m.TriggerPrice)}
										} else {
											exp.order = &AmendOrderRequest{OrderID: m.OrderID, OriginalClientOrderID: m.ClientOrderID, NewPrice: types.Number(price), NewQuantity: types.Number(amount)}
										}
										if assert.NoErrorf(t, err, "newOrderAmendment should take a %s order with %s", m.AssetType, sh.name) {
											assert.Equalf(t, exp, got, "newOrderAmendment should amend a %s order as asked with %s", m.AssetType, sh.name)
										}
									}
								})
							}
						})
					}
				})
			}
		}
	})

	t.Run("refuses an order of another asset than the one named", func(t *testing.T) {
		t.Parallel()
		pairs := map[asset.Item]currency.Pair{asset.Spot: testSpotPair, asset.Margin: testSpotPair, asset.PerpetualSwap: testPerpetualPair, asset.Futures: testFuturesPair}
		// A limit order the trading methods hold, a trigger order either order methods report, and an order list's leg only
		// the advanced order methods hold
		holders := []struct {
			name      string
			advanced  bool
			trigger   bool
			orderType order.Type
			fields    string
		}{
			{"a limit order", false, false, order.Limit, `"order_type":"LIMIT"`},
			{"a trigger order the trading methods report", false, true, order.StopLimit, `"order_type":"STOP_LIMIT","ref_price":"79000","ref_price_type":"MARK_PRICE"`},
			{"a trigger order the advanced order methods hold", true, true, order.StopLimit, `"order_type":"STOP_LIMIT","ref_price":"79000","ref_price_type":"MARK_PRICE"`},
			{"an order list's leg", true, false, order.Limit, `"order_type":"LIMIT","list_id":"9"`},
		}
		// Modifications that have the order looked up: an untyped one with a side, time in force, price and quantity; without
		// a type, or with any type, restating the order's own price and quantity or not; leaving the quantity or the price to
		// the order; giving a time in force and a smaller quantity; giving a trigger order's price type or a new trigger price;
		// moving a trigger order to its market form; and giving an order the trading methods hold a new client order ID
		shapes := []struct {
			name        string
			typed       bool
			triggerOnly bool
			regularOnly bool
			orderType   order.Type
			m           order.Modify
		}{
			{"untyped with a side, time in force, price and quantity", false, false, false, order.UnknownType, order.Modify{Side: order.Buy, TimeInForce: order.GoodTillCancel, Price: 77000, Amount: 0.02}},
			{"without a type", false, false, false, order.UnknownType, order.Modify{Price: 77000, Amount: 0.02}},
			{"with any type", false, false, false, order.UnknownType, order.Modify{Type: order.AnyType, Price: 77000, Amount: 0.02}},
			{"restating the order's price and quantity without a type", false, false, false, order.UnknownType, order.Modify{Price: 78000, Amount: 0.01}},
			{"leaving the quantity to the order", true, false, false, order.UnknownType, order.Modify{Price: 77000}},
			{"leaving the price to the order", true, false, false, order.UnknownType, order.Modify{Amount: 0.02}},
			{"giving a time in force and a smaller quantity", true, false, false, order.UnknownType, order.Modify{Price: 77000, Amount: 0.005, TimeInForce: order.GoodTillCancel}},
			{"giving the order's trigger price type", true, true, false, order.UnknownType, order.Modify{Price: 77000, Amount: 0.02, TriggerPriceType: order.MarkPrice}},
			{"giving a new trigger price, leaving the quantity to the order", true, true, false, order.UnknownType, order.Modify{Price: 77000, TriggerPrice: 79500}},
			{"moving the order to its market form", false, true, false, order.Stop, order.Modify{}},
			{"giving a new client order ID, leaving the quantity to the order", true, false, true, order.UnknownType, order.Modify{Price: 77000, NewClientOrderID: "renamed"}},
		}
		ids := []order.Modify{{OrderID: "1"}, {ClientOrderID: "client42"}, {OrderID: "1", ClientOrderID: "client42"}}
		for _, h := range holders {
			for storedAsset, instrument := range assetInstruments {
				for namedAsset, pair := range pairs {
					t.Run(fmt.Sprintf("%s on %s named as a %s order", h.name, storedAsset, namedAsset), func(t *testing.T) {
						t.Parallel()
						detail := testResult(`{"order_id":"1","client_oid":"client42",` + h.fields + `,"side":"BUY","quantity":"0.0100","limit_price":"78000.0","status":"ACTIVE",` + instrument + `}`)
						routes := map[string]testRoute{"private/get-order-detail": detail}
						if h.advanced {
							routes = map[string]testRoute{"private/get-order-detail": notFound, "private/advanced/get-order-detail": detail}
						}
						ex, _ := newRoutesServerExchange(t, routes)
						for _, sh := range shapes {
							if (sh.triggerOnly && !h.trigger) || (sh.regularOnly && (h.trigger || h.advanced)) {
								continue
							}
							for _, id := range ids {
								t.Run(fmt.Sprintf("%s, by order ID %q and client order ID %q", sh.name, id.OrderID, id.ClientOrderID), func(t *testing.T) {
									t.Parallel()
									m := sh.m
									m.OrderID, m.ClientOrderID, m.AssetType, m.Pair = id.OrderID, id.ClientOrderID, namedAsset, pair
									switch {
									case sh.orderType != order.UnknownType:
										m.Type = sh.orderType
									case sh.typed:
										m.Type = h.orderType
									}
									_, err := ex.newOrderAmendment(t.Context(), &m)
									if namedAsset == storedAsset {
										assert.NoError(t, err, "newOrderAmendment should take an order of the asset named")
										return
									}
									assert.ErrorIs(t, err, errOrderAssetMismatch, "newOrderAmendment should refuse an order of another asset than the one named")
								})
							}
						}
					})
				}
			}
		}
	})

	t.Run("refuses a type Crypto.com does not place before any request", func(t *testing.T) {
		t.Parallel()
		placed := []order.Type{order.UnknownType, order.AnyType, order.Limit, order.Market, order.Stop, order.StopMarket, order.StopLimit, order.TakeProfit, order.TakeProfitMarket, order.TakeProfitLimit}
		// Every type of one or two of order.Type's bits that Crypto.com does not place, the hybrids TrailingStopLimit and
		// Bracket and AnyType combined with another type among them
		var unplaced []order.Type
		for low := order.Type(1); low != 0; low <<= 1 {
			for high := low; high != 0; high <<= 1 {
				if !slices.Contains(placed, low|high) {
					unplaced = append(unplaced, low|high)
				}
			}
		}
		typeRefuser, refused := newRoutesServerExchange(t, nil)
		for _, named := range []order.Modify{{OrderID: "1"}, {ClientOrderID: "client42"}} {
			for _, orderType := range unplaced {
				// Given its price and quantity, and leaving its quantity to the order, which would have it looked up
				for _, amount := range []float64{0.02, 0} {
					m := named
					m.Type, m.AssetType, m.Pair, m.Price, m.Amount = orderType, asset.Spot, testSpotPair, 77000, amount
					_, err := typeRefuser.newOrderAmendment(t.Context(), &m)
					assert.ErrorIsf(t, err, order.ErrUnsupportedOrderType, "newOrderAmendment should refuse order type %d, amount %v, for order %q, client order %q", orderType, amount, m.OrderID, m.ClientOrderID)
				}
			}
		}
		assert.Empty(t, refused(), "newOrderAmendment should send no request for an order type it refuses")
	})

	t.Run("compares a trigger price type given with the order's", func(t *testing.T) {
		t.Parallel()
		priceTypes := map[order.PriceType]string{order.LastPrice: ReferencePriceTypeLastPrice, order.IndexPrice: ReferencePriceTypeIndexPrice, order.MarkPrice: ReferencePriceTypeMarkPrice}
		for _, stored := range []string{"", ReferencePriceTypeLastPrice, ReferencePriceTypeMarkPrice, ReferencePriceTypeIndexPrice} {
			for priceType, name := range priceTypes {
				t.Run(name+" for an order of the price type "+cmp.Or(stored, "none"), func(t *testing.T) {
					t.Parallel()
					var priceTypeField string
					if stored != "" {
						priceTypeField = `"ref_price_type":"` + stored + `",`
					}
					ex, received := newRoutesServerExchange(t, map[string]testRoute{"private/get-order-detail": testResult(`{"order_id":"1","order_type":"STOP_LIMIT","side":"SELL","quantity":"10","limit_price":"0.0278","ref_price":"0.028",` + priceTypeField + `"status":"ACTIVE","instrument_name":"CRO_USD"}`)})
					// Without an amount, which the order's lookup restates, so the order is looked up whatever the price type
					m := &order.Modify{OrderID: "1", Type: order.StopLimit, AssetType: asset.Spot, Pair: cro, Price: 0.0279, TriggerPrice: 0.0281, TriggerPriceType: priceType}
					_, err := ex.newOrderAmendment(t.Context(), m)
					assert.Len(t, received(), 1, "newOrderAmendment should look the order up once")
					switch {
					case priceType == order.LastPrice:
						assert.NoError(t, err, "newOrderAmendment should take the last price, the zero price type, as no price type given")
					case name == stored:
						assert.NoError(t, err, "newOrderAmendment should take the order's own price type")
					default:
						assert.EqualError(t, err, errPriceTypeNotAmendable.Error()+": "+cmp.Or(stored, "none")+", not "+name, "newOrderAmendment should refuse another price type than the order's, naming the order's")
					}
				})
			}
		}
		t.Run("refuses every undefined price type before any request", func(t *testing.T) {
			t.Parallel()
			priceTypeRefuser, refused := newRoutesServerExchange(t, nil)
			for priceType := order.PriceType(0); ; priceType++ {
				if _, defined := priceTypes[priceType]; !defined {
					_, err := priceTypeRefuser.newOrderAmendment(t.Context(), &order.Modify{OrderID: "1", Type: order.StopLimit, AssetType: asset.Spot, Pair: cro, Price: 0.0279, TriggerPrice: 0.0281, TriggerPriceType: priceType})
					assert.ErrorIsf(t, err, errInvalidPriceType, "newOrderAmendment should refuse price type %d", priceType)
				}
				if priceType == math.MaxUint8 {
					break
				}
			}
			assert.Empty(t, refused(), "newOrderAmendment should send no request for a price type it refuses")
		})
	})
}

func TestOrderKind(t *testing.T) {
	t.Parallel()
	for orderType, exp := range map[string]string{
		OrderTypeLimit:           OrderTypeLimit,
		OrderTypeMarket:          OrderTypeMarket,
		OrderTypeStopLoss:        OrderTypeStopLoss,
		OrderTypeStopLimit:       OrderTypeStopLoss,
		OrderTypeTakeProfit:      OrderTypeTakeProfit,
		OrderTypeTakeProfitLimit: OrderTypeTakeProfit,
		"TRAILING_STOP":          "TRAILING_STOP",
		"TRAILING_STOP_LIMIT":    "TRAILING_STOP_LIMIT",
		"ICEBERG_LIMIT":          "ICEBERG_LIMIT",
	} {
		t.Run(orderType, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, orderKind(orderType), "orderKind should give %s the kind %s", orderType, exp)
		})
	}
}

func TestModifyOrder(t *testing.T) {
	t.Parallel()
	_, err := e.ModifyOrder(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrModifyOrderIsNil, "ModifyOrder must refuse a nil modification")
	_, err = e.ModifyOrder(t.Context(), &order.Modify{Pair: testPerpetualPair, AssetType: asset.Options, OrderID: "1"})
	require.ErrorIs(t, err, asset.ErrNotSupported, "ModifyOrder must refuse an unsupported asset")
	cro := currency.NewPairWithDelimiter("CRO", "USD", currency.UnderscoreDelimiter)
	t.Run("orders amended", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded orders are not the account's, so Crypto.com would refuse to amend them")
		}
		m := &order.Modify{Exchange: e.Name, OrderID: tradingTestOrderID, Type: order.Limit, Side: order.Buy, AssetType: asset.PerpetualSwap, Pair: testPerpetualPair, Price: 50000, Amount: 0.0002}
		got, err := e.ModifyOrder(t.Context(), m)
		require.NoError(t, err, "ModifyOrder must not error")
		exp := &order.ModifyResponse{Exchange: e.Name, OrderID: tradingTestOrderID, ClientOrderID: tradingTestOrderClientOrderID, Pair: testPerpetualPair, Type: order.Limit, Side: order.Buy, AssetType: asset.PerpetualSwap, Price: 50000, Amount: 0.0002}
		assert.Equal(t, exp, got, "ModifyOrder should amend the order's price and quantity")

		m = &order.Modify{Exchange: e.Name, OrderID: "5755600460443882762", Type: order.StopLimit, Side: order.Sell, AssetType: asset.Spot, Pair: cro, Price: 0.0278, Amount: 10, TriggerPrice: 0.0279}
		got, err = e.ModifyOrder(t.Context(), m)
		require.NoError(t, err, "ModifyOrder must not error for a trigger order")
		exp = &order.ModifyResponse{Exchange: e.Name, OrderID: "5755600460443882762", ClientOrderID: tradingTestOrderClientOrderID, Pair: cro, Type: order.StopLimit, Side: order.Sell, AssetType: asset.Spot, Price: 0.0278, Amount: 10, TriggerPrice: 0.0279}
		assert.Equal(t, exp, got, "ModifyOrder should amend a trigger order with the advanced order methods")
	})
	t.Run("orders Crypto.com does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex := e
		if mockTests {
			ex, _ = newRoutesServerExchange(t, map[string]testRoute{"private/amend-order": testRefusal(212, "INVALID_ORDERID"), "private/advanced/amend-order": testRefusal(40401, "NOT_FOUND")})
		}
		_, err := ex.ModifyOrder(t.Context(), &order.Modify{Exchange: ex.Name, OrderID: "1", Type: order.Limit, Side: order.Buy, AssetType: asset.PerpetualSwap, Pair: testPerpetualPair, Price: 50000, Amount: 0.0002})
		assertEachRefusedFor(t, err, []int64{212, 40401}, noActiveOrderCodes, "ModifyOrder")
		_, err = ex.ModifyOrder(t.Context(), &order.Modify{Exchange: ex.Name, OrderID: "1", Type: order.StopLimit, Side: order.Sell, AssetType: asset.Spot, Pair: cro, Price: 0.0278, Amount: 10, TriggerPrice: 0.0279})
		assertEachRefusedFor(t, err, []int64{40401}, noActiveOrderCodes, "ModifyOrder of a trigger order")
	})

	// An OTO list's limit leg, which only the advanced order methods know, has its quantity restated
	ex, received := newRoutesServerExchange(t, map[string]testRoute{
		"private/get-order-detail":          func(string) (string, *APIError) { return "", &APIError{Code: 40401, Message: "NOT_FOUND"} },
		"private/advanced/get-order-detail": testResult(`{"order_id":"5755600460443890101","order_type":"LIMIT","side":"BUY","quantity":"0.0100","limit_price":"78000.0","status":"ACTIVE","instrument_name":"BTC_USD"}`),
		"private/advanced/amend-order":      testResult(`{"order_id":"5755600460443890101","client_oid":"1792836351900"}`),
	})
	m := &order.Modify{Exchange: ex.Name, OrderID: "5755600460443890101", AssetType: asset.Spot, Pair: testSpotPair, Price: 77000}
	got, err := ex.ModifyOrder(t.Context(), m)
	require.NoError(t, err, "ModifyOrder must not error for an order list's leg")
	exp := &order.ModifyResponse{Exchange: ex.Name, OrderID: "5755600460443890101", ClientOrderID: "1792836351900", Pair: testSpotPair, Type: order.Limit, AssetType: asset.Spot, Price: 77000, Amount: 0.01}
	assert.Equal(t, exp, got, "ModifyOrder should restate the leg's quantity, and report its type")
	expRequests := []testRequest{
		{Method: "private/get-order-detail", Params: `{"order_id":"5755600460443890101"}`},
		{Method: "private/advanced/get-order-detail", Params: `{"order_id":"5755600460443890101"}`},
		{Method: "private/advanced/amend-order", Params: `{"order_id":"5755600460443890101","new_quantity":"0.01","new_price":"77000"}`},
	}
	assert.Equal(t, expRequests, received(), "ModifyOrder should look an order up among the advanced orders and amend it with the advanced order methods")

	_, err = ex.ModifyOrder(t.Context(), &order.Modify{Exchange: ex.Name, OrderID: "1", Type: order.Limit, AssetType: asset.Spot, Pair: testSpotPair, Price: 1, Amount: 1, TriggerPrice: 1})
	assert.ErrorIs(t, err, errTriggerPriceUnsupported, "ModifyOrder should refuse a trigger price for an order other than a trigger order")

	// An order fetched to restate its price reports its own time in force, which an amendment cannot change
	ex, _ = newRoutesServerExchange(t, map[string]testRoute{
		"private/get-order-detail": testResult(`{"order_id":"1","order_type":"LIMIT","time_in_force":"GOOD_TILL_CANCEL","exec_inst":["POST_ONLY"],"side":"BUY","quantity":"0.0100","limit_price":"78000.0","status":"ACTIVE","instrument_name":"BTC_USD"}`),
		"private/amend-order":      testResult(`{"order_id":"1"}`),
	})
	m = &order.Modify{Exchange: ex.Name, OrderID: "1", Type: order.Limit, AssetType: asset.Spot, Pair: testSpotPair, Amount: 0.02, TimeInForce: order.GoodTillCancel | order.PostOnly}
	got, err = ex.ModifyOrder(t.Context(), m)
	require.NoError(t, err, "ModifyOrder must not error for the order's own time in force")
	assert.Equal(t, order.GoodTillCancel|order.PostOnly, got.TimeInForce, "ModifyOrder should report the order's time in force")
	m.TimeInForce = order.ImmediateOrCancel
	_, err = ex.ModifyOrder(t.Context(), m)
	assert.ErrorIs(t, err, errTimeInForceNotAmendable, "ModifyOrder should refuse to change an order's time in force")

	// With its quantity and price given, the order is still fetched for the time in force the modification gives, which
	// may name Crypto.com's default or leave it to be taken
	ex, received = newRoutesServerExchange(t, map[string]testRoute{
		"private/get-order-detail": testResult(`{"order_id":"1","order_type":"LIMIT","time_in_force":"GOOD_TILL_CANCEL","exec_inst":["POST_ONLY"],"side":"BUY","quantity":"0.0100","limit_price":"78000.0","status":"ACTIVE","instrument_name":"BTC_USD"}`),
		"private/amend-order":      testResult(`{"order_id":"1"}`),
	})
	m = &order.Modify{Exchange: ex.Name, OrderID: "1", Type: order.Limit, AssetType: asset.Spot, Pair: testSpotPair, Price: 77000, Amount: 0.02, TimeInForce: order.ImmediateOrCancel}
	_, err = ex.ModifyOrder(t.Context(), m)
	assert.ErrorIs(t, err, errTimeInForceNotAmendable, "ModifyOrder should refuse to change an order's time in force with its quantity and price given")
	assert.Equal(t, []testRequest{{Method: "private/get-order-detail", Params: `{"order_id":"1"}`}}, received(), "ModifyOrder should fetch the order to compare its time in force, and send no amendment changing it")
	m.TimeInForce = order.PostOnly
	got, err = ex.ModifyOrder(t.Context(), m)
	require.NoError(t, err, "ModifyOrder must not error for a post only time in force, which Crypto.com places good till cancelled")
	assert.Equal(t, order.GoodTillCancel|order.PostOnly, got.TimeInForce, "ModifyOrder should report the order's time in force")
	m.TimeInForce = order.UnknownTIF
	_, err = ex.ModifyOrder(t.Context(), m)
	require.NoError(t, err, "ModifyOrder must not error without a time in force")
	amendment := testRequest{Method: "private/amend-order", Params: `{"order_id":"1","new_price":"77000","new_quantity":"0.02"}`}
	expRequests = []testRequest{
		{Method: "private/get-order-detail", Params: `{"order_id":"1"}`},
		{Method: "private/get-order-detail", Params: `{"order_id":"1"}`},
		amendment,
		amendment,
	}
	assert.Equal(t, expRequests, received(), "ModifyOrder should fetch the order for a time in force given, and not with its quantity and price given without one")

	// With its quantity and price given, the leg is amended at once, and by the advanced order methods once the trading
	// methods refuse it
	notFound := func(string) (string, *APIError) { return "", &APIError{Code: 212, Message: "INVALID_ORDERID"} }
	ex, received = newRoutesServerExchange(t, map[string]testRoute{
		"private/amend-order":          notFound,
		"private/advanced/amend-order": testResult(`{"order_id":"5755600460443890101","client_oid":"1792836351900"}`),
	})
	m = &order.Modify{Exchange: ex.Name, OrderID: "5755600460443890101", Type: order.Limit, AssetType: asset.Spot, Pair: testSpotPair, Price: 77000, Amount: 0.01}
	got, err = ex.ModifyOrder(t.Context(), m)
	require.NoError(t, err, "ModifyOrder must not error for an order list's leg the trading methods refuse")
	exp = &order.ModifyResponse{Exchange: ex.Name, OrderID: "5755600460443890101", ClientOrderID: "1792836351900", Pair: testSpotPair, Type: order.Limit, AssetType: asset.Spot, Price: 77000, Amount: 0.01}
	assert.Equal(t, exp, got, "ModifyOrder should amend the leg with the advanced order methods")
	requests := received()
	require.Len(t, requests, 2, "ModifyOrder must try the trading methods, then the advanced order methods")
	assert.Equal(t, "private/amend-order", requests[0].Method, "ModifyOrder should first amend with the trading methods")
	assert.Equal(t, "private/advanced/amend-order", requests[1].Method, "ModifyOrder should then amend with the advanced order methods")
	assert.JSONEq(t, `{"order_id":"5755600460443890101","new_quantity":"0.01","new_price":"77000"}`, requests[1].Params, "ModifyOrder should restate the amendment for the advanced order methods")

	// An order modified without its type, as the order manager modifies one, is amended as the type it has, which is
	// reported, and a trigger market order is sent no limit price, which would make it a trigger limit order; the cases
	// and their modification types run in order, as they set ex, received, got, err and requests, and ModifyOrder is
	// called again below
	for orderType, exp := range map[string]order.Type{"STOP_LOSS": order.StopMarket, "TAKE_PROFIT": order.TakeProfitMarket} {
		t.Run(orderType, func(t *testing.T) {
			for _, typ := range []order.Type{order.UnknownType, order.AnyType} {
				t.Run(typ.String(), func(t *testing.T) {
					ex, received = newRoutesServerExchange(t, map[string]testRoute{
						"private/get-order-detail":          notFound,
						"private/advanced/get-order-detail": testResult(`{"order_id":"1","order_type":"` + orderType + `","side":"SELL","quantity":"10","limit_price":"0","ref_price":"0.028","status":"ACTIVE","instrument_name":"CRO_USD"}`),
						"private/advanced/amend-order":      testResult(`{"order_id":"1"}`),
					})
					got, err = ex.ModifyOrder(t.Context(), &order.Modify{Exchange: ex.Name, OrderID: "1", Type: typ, AssetType: asset.Spot, Pair: cro, Price: 0.0279, Amount: 10})
					require.NoErrorf(t, err, "ModifyOrder must not error for a %s order modified with type %s", orderType, typ)
					requests = received()
					require.Lenf(t, requests, 3, "ModifyOrder must look a %s order up among the advanced orders, then amend it, for type %s", orderType, typ)
					assert.Equalf(t, testRequest{Method: "private/advanced/amend-order", Params: `{"order_id":"1","new_quantity":"10","new_price":"0"}`}, requests[2], "ModifyOrder should send no limit price for a %s order modified with type %s", orderType, typ)
					assert.Equalf(t, exp, got.Type, "ModifyOrder should report a %s order's own type for a modification with type %s", orderType, typ)
				})
			}
		})
	}

	// An order is amended by its order ID or its client order ID, and takes any new client order ID the modification
	// gives; the cases and their assets run in order, as they set ex, received and err, and ModifyOrder is called again
	// below
	for _, tc := range []struct {
		name string
		m    order.Modify
		exp  string
	}{
		{"named by its client order ID", order.Modify{ClientOrderID: "original"}, `{"orig_client_oid":"original","new_price":"77000","new_quantity":"0.01"}`},
		{"named by its client order ID and given a new one", order.Modify{ClientOrderID: "original", NewClientOrderID: "renamed"}, `{"orig_client_oid":"original","client_oid":"renamed","new_price":"77000","new_quantity":"0.01"}`},
		{"named by its order ID and given a client order ID", order.Modify{OrderID: "1", NewClientOrderID: "renamed"}, `{"order_id":"1","client_oid":"renamed","new_price":"77000","new_quantity":"0.01"}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for a, p := range map[asset.Item]currency.Pair{asset.Spot: testSpotPair, asset.PerpetualSwap: testPerpetualPair} {
				t.Run(a.String(), func(t *testing.T) {
					ex, received = newRoutesServerExchange(t, map[string]testRoute{"private/amend-order": testResult(`{"order_id":"1"}`)})
					m := tc.m
					m.Exchange, m.Type, m.AssetType, m.Pair, m.Price, m.Amount = ex.Name, order.Limit, a, p, 77000, 0.01
					_, err = ex.ModifyOrder(t.Context(), &m)
					require.NoErrorf(t, err, "ModifyOrder must not error for a %s order %s", a, tc.name)
					assert.Equalf(t, []testRequest{{Method: "private/amend-order", Params: tc.exp}}, received(), "ModifyOrder should amend a %s order %s", a, tc.name)
				})
			}
		})
	}

	// The advanced order methods' amend takes a client order ID only to name the order, so neither a trigger order nor an
	// order the trading methods refuse is given a new one
	ex, received = newRoutesServerExchange(t, map[string]testRoute{"private/amend-order": notFound})
	_, err = ex.ModifyOrder(t.Context(), &order.Modify{Exchange: ex.Name, OrderID: "5755600460443882762", NewClientOrderID: "renamed", Type: order.StopLimit, AssetType: asset.Spot, Pair: cro, Price: 0.0278, Amount: 10, TriggerPrice: 0.0279})
	assert.ErrorIs(t, err, errClientOrderIDNotAmendable, "ModifyOrder should refuse a new client order ID for a trigger order")
	_, err = ex.ModifyOrder(t.Context(), &order.Modify{Exchange: ex.Name, OrderID: "5755600460443890101", NewClientOrderID: "renamed", Type: order.Limit, AssetType: asset.Spot, Pair: testSpotPair, Price: 77000, Amount: 0.01})
	assert.ErrorIs(t, err, errClientOrderIDNotAmendable, "ModifyOrder should refuse a new client order ID for an order the trading methods refuse")
	expRequests = []testRequest{{Method: "private/amend-order", Params: `{"order_id":"5755600460443890101","client_oid":"renamed","new_price":"77000","new_quantity":"0.01"}`}}
	assert.Equal(t, expRequests, received(), "ModifyOrder should not amend an order it is to rename with the advanced order methods")

	// A trigger order, and an order the trading methods refuse, are named to the advanced order methods by the client order
	// ID the modification names them by
	ex, received = newRoutesServerExchange(t, map[string]testRoute{
		"private/amend-order":          notFound,
		"private/advanced/amend-order": testResult(`{"order_id":"1"}`),
	})
	_, err = ex.ModifyOrder(t.Context(), &order.Modify{Exchange: ex.Name, ClientOrderID: "stop", Type: order.StopLimit, AssetType: asset.Spot, Pair: cro, Price: 0.0278, Amount: 10, TriggerPrice: 0.0279})
	require.NoError(t, err, "ModifyOrder must not error for a trigger order named by its client order ID")
	_, err = ex.ModifyOrder(t.Context(), &order.Modify{Exchange: ex.Name, ClientOrderID: "leg", Type: order.Limit, AssetType: asset.Spot, Pair: testSpotPair, Price: 77000, Amount: 0.01})
	require.NoError(t, err, "ModifyOrder must not error for an order list's leg named by its client order ID")
	expRequests = []testRequest{
		{Method: "private/advanced/amend-order", Params: `{"client_oid":"stop","new_quantity":"10","new_price":"0.0278","new_ref_price":"0.0279"}`},
		{Method: "private/amend-order", Params: `{"orig_client_oid":"leg","new_price":"77000","new_quantity":"0.01"}`},
		{Method: "private/advanced/amend-order", Params: `{"client_oid":"leg","new_quantity":"0.01","new_price":"77000"}`},
	}
	assert.Equal(t, expRequests, received(), "ModifyOrder should name an order to the advanced order methods by its client order ID")

	// A trigger order the trading methods' order detail reports is amended by the advanced order methods
	ex, received = newRoutesServerExchange(t, map[string]testRoute{
		"private/get-order-detail":     testResult(`{"order_id":"1","order_type":"STOP_LOSS","side":"SELL","quantity":"10","limit_price":"0","ref_price":"0.028","status":"ACTIVE","instrument_name":"CRO_USD"}`),
		"private/advanced/amend-order": testResult(`{"order_id":"1"}`),
	})
	_, err = ex.ModifyOrder(t.Context(), &order.Modify{Exchange: ex.Name, OrderID: "1", AssetType: asset.Spot, Pair: cro, Price: 0.0279, Amount: 10})
	require.NoError(t, err, "ModifyOrder must not error for a trigger order the trading methods report")
	expRequests = []testRequest{
		{Method: "private/get-order-detail", Params: `{"order_id":"1"}`},
		{Method: "private/advanced/amend-order", Params: `{"order_id":"1","new_quantity":"10","new_price":"0"}`},
	}
	assert.Equal(t, expRequests, received(), "ModifyOrder should amend a trigger order the trading methods report with the advanced order methods")

	ex, _ = newRoutesServerExchange(t, map[string]testRoute{"private/amend-order": notFound, "private/advanced/amend-order": notFound})
	_, err = ex.ModifyOrder(t.Context(), m)
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr, "ModifyOrder must return Crypto.com's error when neither amend accepts the order")
	assert.Equal(t, int64(212), apiErr.Code, "ModifyOrder should return Crypto.com's code")
	_, err = newUnavailableServerExchange(t).ModifyOrder(t.Context(), m)
	assert.ErrorIs(t, err, request.ErrBadStatus, "ModifyOrder should return a failed request's error without falling back")

	ex, received = newRoutesServerExchange(t, map[string]testRoute{
		"private/amend-order": func(string) (string, *APIError) {
			return "", &APIError{Code: codeTooManyRequests, Message: "TOO_MANY_REQUESTS"}
		},
		"private/advanced/amend-order": notFound,
	})
	_, err = ex.ModifyOrder(t.Context(), m)
	require.ErrorAs(t, err, &apiErr, "ModifyOrder must return Crypto.com's refusal of the request")
	assert.Equal(t, int64(codeTooManyRequests), apiErr.Code, "ModifyOrder should return the rate limit's code")
	assert.Len(t, received(), 1, "ModifyOrder should not retry a request Crypto.com refused as a whole with the advanced order methods")

	// An order ID names an order whatever its asset, and the order manager, which sends the stored order's side and time in
	// force, stores the asset a modification reports; a parallel subtest waits for its parent to return, so these
	// follow the cases above
	for _, tc := range []struct {
		name       string
		detail     string
		tif        order.TimeInForce
		named      asset.Item
		pair       currency.Pair
		amended    bool
		orderType  string
		limitPrice string
		status     string
		advanced   bool
	}{
		{"a spot order named as a spot order", `"instrument_name":"BTC_USD"`, order.GoodTillCancel, asset.Spot, testSpotPair, true, "", "", "", false},
		{"a spot order named as a margin order", `"instrument_name":"BTC_USD"`, order.GoodTillCancel, asset.Margin, testSpotPair, false, "", "", "", false},
		{"a post only margin order named as a margin order", `"instrument_name":"BTC_USD","exec_inst":["POST_ONLY","MARGIN_ORDER"]`, order.GoodTillCancel | order.PostOnly, asset.Margin, testSpotPair, true, "", "", "", false},
		{"a post only margin order named as a spot order", `"instrument_name":"BTC_USD","exec_inst":["POST_ONLY","MARGIN_ORDER"]`, order.GoodTillCancel | order.PostOnly, asset.Spot, testSpotPair, false, "", "", "", false},
		{"a margin order with its instructions in the other order named as a margin order", `"instrument_name":"BTC_USD","exec_inst":["MARGIN_ORDER","POST_ONLY"]`, order.GoodTillCancel | order.PostOnly, asset.Margin, testSpotPair, true, "", "", "", false},
		{"a margin order with its instructions in the other order named as a spot order", `"instrument_name":"BTC_USD","exec_inst":["MARGIN_ORDER","POST_ONLY"]`, order.GoodTillCancel | order.PostOnly, asset.Spot, testSpotPair, false, "", "", "", false},
		{"an isolated perpetual swap order named as a perpetual swap order", `"instrument_name":"BTCUSD-PERP","isolation_id":"7"`, order.GoodTillCancel, asset.PerpetualSwap, testPerpetualPair, true, "", "", "", false},
		{"an isolated perpetual swap order named as a margin order", `"instrument_name":"BTCUSD-PERP","isolation_id":"7"`, order.GoodTillCancel, asset.Margin, testSpotPair, false, "", "", "", false},
		{"a leveraged isolated perpetual swap order with its instruction named as a perpetual swap order", `"instrument_name":"BTCUSD-PERP","isolation_id":"7","exec_inst":["ISOLATED_MARGIN"],"leverage":"10"`, order.GoodTillCancel, asset.PerpetualSwap, testPerpetualPair, true, "", "", "", false},
		{"a leveraged isolated perpetual swap order with its instruction named as a margin order", `"instrument_name":"BTCUSD-PERP","isolation_id":"7","exec_inst":["ISOLATED_MARGIN"],"leverage":"10"`, order.GoodTillCancel, asset.Margin, testSpotPair, false, "", "", "", false},
		{"a smart post only margin order named as a margin order", `"instrument_name":"BTC_USD","exec_inst":["SMART_POST_ONLY","MARGIN_ORDER"]`, order.GoodTillCancel | order.PostOnly, asset.Margin, testSpotPair, true, "", "", "", false},
		{"a smart post only margin order named as a spot order", `"instrument_name":"BTC_USD","exec_inst":["SMART_POST_ONLY","MARGIN_ORDER"]`, order.GoodTillCancel | order.PostOnly, asset.Spot, testSpotPair, false, "", "", "", false},
		{"a reduce only perpetual swap order named as a futures order", `"instrument_name":"BTCUSD-PERP","exec_inst":["REDUCE_ONLY"]`, order.GoodTillCancel, asset.Futures, testFuturesPair, false, "", "", "", false},
		{"a perpetual swap order named as a futures order on its own pair, as the order manager sends it", `"instrument_name":"BTCUSD-PERP"`, order.GoodTillCancel, asset.Futures, testPerpetualPair, false, "", "", "", false},
		{"a futures order named as a perpetual swap order on its own pair, as the order manager sends it", `"instrument_name":"BTCUSD-261030"`, order.GoodTillCancel, asset.PerpetualSwap, testFuturesPair, false, "", "", "", false},
		{"a spot stop loss order named as a margin order", `"instrument_name":"BTC_USD","ref_price":"79000"`, order.GoodTillCancel, asset.Margin, testSpotPair, false, OrderTypeStopLoss, "0", "", false},
		{"a new spot order named as a spot order", `"instrument_name":"BTC_USD"`, order.GoodTillCancel, asset.Spot, testSpotPair, true, "", "", "NEW", false},
		{"a new spot order named as a margin order", `"instrument_name":"BTC_USD"`, order.GoodTillCancel, asset.Margin, testSpotPair, false, "", "", "NEW", false},
		{"a pending spot order named as a spot order", `"instrument_name":"BTC_USD"`, order.GoodTillCancel, asset.Spot, testSpotPair, true, "", "", "PENDING", false},
		{"a pending spot order named as a margin order", `"instrument_name":"BTC_USD"`, order.GoodTillCancel, asset.Margin, testSpotPair, false, "", "", "PENDING", false},
		{"an isolated perpetual swap leg as the advanced order methods report it named as a perpetual swap order", `"instrument_name":"BTCUSD-PERP","isolation_id":"7","isolation_type":"ISOLATED_MARGIN","contingency_type":"DERIV_ATTACH","exec_inst":["ISOLATED_MARGIN"]`, order.GoodTillCancel, asset.PerpetualSwap, testPerpetualPair, true, "", "", "", false},
		{"an isolated perpetual swap leg as the advanced order methods report it named as a margin order", `"instrument_name":"BTCUSD-PERP","isolation_id":"7","isolation_type":"ISOLATED_MARGIN","contingency_type":"DERIV_ATTACH","exec_inst":["ISOLATED_MARGIN"]`, order.GoodTillCancel, asset.Margin, testSpotPair, false, "", "", "", false},
		{"an isolated perpetual swap leg as the advanced order methods report it named as a futures order on its own pair", `"instrument_name":"BTCUSD-PERP","isolation_id":"7","isolation_type":"ISOLATED_MARGIN","contingency_type":"DERIV_ATTACH","exec_inst":["ISOLATED_MARGIN"]`, order.GoodTillCancel, asset.Futures, testPerpetualPair, false, "", "", "", false},
		{"a partly filled spot order named as a spot order", `"instrument_name":"BTC_USD","cumulative_quantity":"0.005"`, order.GoodTillCancel, asset.Spot, testSpotPair, true, "", "", "", false},
		{"a partly filled spot order named as a margin order", `"instrument_name":"BTC_USD","cumulative_quantity":"0.005"`, order.GoodTillCancel, asset.Margin, testSpotPair, false, "", "", "", false},
		{"an isolated perpetual swap leg only the advanced order methods hold named as a perpetual swap order", `"instrument_name":"BTCUSD-PERP","isolation_id":"7","isolation_type":"ISOLATED_MARGIN","contingency_type":"DERIV_ATTACH","exec_inst":["ISOLATED_MARGIN"],"list_id":"9","leg_id":"2","exchange_order_id":"3"`, order.GoodTillCancel, asset.PerpetualSwap, testPerpetualPair, true, "", "", "", true},
		{"an isolated perpetual swap leg only the advanced order methods hold named as a futures order on its own pair", `"instrument_name":"BTCUSD-PERP","isolation_id":"7","isolation_type":"ISOLATED_MARGIN","contingency_type":"DERIV_ATTACH","exec_inst":["ISOLATED_MARGIN"],"list_id":"9","leg_id":"2","exchange_order_id":"3"`, order.GoodTillCancel, asset.Futures, testPerpetualPair, false, "", "", "", true},
		{"an isolated perpetual swap leg only the advanced order methods hold named as a margin order", `"instrument_name":"BTCUSD-PERP","isolation_id":"7","isolation_type":"ISOLATED_MARGIN","contingency_type":"DERIV_ATTACH","exec_inst":["ISOLATED_MARGIN"],"list_id":"9","leg_id":"2","exchange_order_id":"3"`, order.GoodTillCancel, asset.Margin, testSpotPair, false, "", "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			detail := testResult(`{"order_id":"1","order_type":"` + cmp.Or(tc.orderType, OrderTypeLimit) + `","time_in_force":"GOOD_TILL_CANCEL","side":"BUY","quantity":"0.0100","limit_price":"` + cmp.Or(tc.limitPrice, "78000.0") + `","status":"` + cmp.Or(tc.status, "ACTIVE") + `","fee_instrument_name":"USD",` + tc.detail + `}`)
			routes := map[string]testRoute{
				"private/get-order-detail":     detail,
				"private/amend-order":          testResult(`{"order_id":"1"}`),
				"private/advanced/amend-order": testResult(`{"order_id":"1"}`),
			}
			lookups := []testRequest{{Method: "private/get-order-detail", Params: `{"order_id":"1"}`}}
			amendment := testRequest{Method: "private/amend-order", Params: `{"order_id":"1","new_price":"77000","new_quantity":"0.01"}`}
			if tc.advanced {
				routes["private/get-order-detail"] = func(string) (string, *APIError) { return "", &APIError{Code: 40401, Message: "NOT_FOUND"} }
				routes["private/advanced/get-order-detail"] = detail
				lookups = append(lookups, testRequest{Method: "private/advanced/get-order-detail", Params: `{"order_id":"1"}`})
				amendment = testRequest{Method: "private/advanced/amend-order", Params: `{"order_id":"1","new_quantity":"0.01","new_price":"77000"}`}
			}
			assetEx, assetRequests := newRoutesServerExchange(t, routes)
			got, err := assetEx.ModifyOrder(t.Context(), &order.Modify{Exchange: assetEx.Name, OrderID: "1", AssetType: tc.named, Pair: tc.pair, Side: order.Buy, TimeInForce: tc.tif, Price: 77000, Amount: 0.01})
			if !tc.amended {
				assert.ErrorIsf(t, err, errOrderAssetMismatch, "ModifyOrder should refuse %s", tc.name)
				assert.Equalf(t, lookups, assetRequests(), "ModifyOrder should send no amendment for %s", tc.name)
				return
			}
			require.NoErrorf(t, err, "ModifyOrder must not error for %s", tc.name)
			assert.Equalf(t, tc.named, got.AssetType, "ModifyOrder should report the asset of %s", tc.name)
			assert.Equalf(t, append(lookups, amendment), assetRequests(), "ModifyOrder should look up and amend %s", tc.name)
		})
	}
}

func TestWebsocketModifyOrder(t *testing.T) {
	t.Parallel()
	_, err := e.WebsocketModifyOrder(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrModifyOrderIsNil, "WebsocketModifyOrder must refuse a nil modification")
	t.Run("refuses an order of another asset than the one named before sending an amendment", func(t *testing.T) {
		t.Parallel()
		assetVenue := newWebsocketVenue(t)
		assetEx, assetLookups := newRoutesServerExchange(t, map[string]testRoute{
			"private/get-order-detail": testResult(`{"order_id":"1","order_type":"LIMIT","time_in_force":"GOOD_TILL_CANCEL","side":"BUY","quantity":"0.0100","limit_price":"78000.0","status":"ACTIVE","instrument_name":"BTC_USD"}`),
		})
		connectWebsocketVenue(t, assetEx, assetVenue)
		_, err := assetEx.WebsocketModifyOrder(t.Context(), &order.Modify{Exchange: assetEx.Name, OrderID: "1", AssetType: asset.Margin, Pair: testSpotPair, Side: order.Buy, TimeInForce: order.GoodTillCancel, Price: 77000, Amount: 0.01})
		assert.ErrorIs(t, err, errOrderAssetMismatch, "WebsocketModifyOrder should refuse a spot order named as a margin order")
		assert.Equal(t, []testRequest{{Method: "private/get-order-detail", Params: `{"order_id":"1"}`}}, assetLookups(), "WebsocketModifyOrder should look the order up")
		assert.Empty(t, assetVenue.received("private/amend-order"), "WebsocketModifyOrder should send no amendment for an order of another asset")
	})
	t.Run("orders amended", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded orders are not the account's, so Crypto.com would refuse to amend them")
		}
		ex, venue := newWebsocketTestExchange(t)
		m := &order.Modify{Exchange: ex.Name, OrderID: tradingTestOrderID, Type: order.Limit, Side: order.Buy, AssetType: asset.PerpetualSwap, Pair: testPerpetualPair, Price: 50000, Amount: 0.0002}
		got, err := ex.WebsocketModifyOrder(t.Context(), m)
		require.NoError(t, err, "WebsocketModifyOrder must not error")
		exp := &order.ModifyResponse{Exchange: ex.Name, OrderID: tradingTestOrderID, ClientOrderID: tradingTestOrderClientOrderID, Pair: testPerpetualPair, Type: order.Limit, Side: order.Buy, AssetType: asset.PerpetualSwap, Price: 50000, Amount: 0.0002}
		assert.Equal(t, exp, got, "WebsocketModifyOrder should amend the order's price and quantity")
		requests := venue.received("private/amend-order")
		require.Len(t, requests, 1, "WebsocketModifyOrder must send one amendment")
		assert.JSONEq(t, `{"order_id":"6530219466236720401","new_price":"50000","new_quantity":"0.0002"}`, string(requests[0].Params), "WebsocketModifyOrder should send the amendment")

		m.Type, m.OrderID, m.TriggerPrice = order.Stop, "5755600460443882762", 0.0279
		got, err = ex.WebsocketModifyOrder(t.Context(), m)
		require.NoError(t, err, "WebsocketModifyOrder must not error for a trigger order")
		exp = &order.ModifyResponse{Exchange: ex.Name, OrderID: "5755600460443882762", ClientOrderID: tradingTestOrderClientOrderID, Pair: testPerpetualPair, Type: order.StopMarket, Side: order.Buy, AssetType: asset.PerpetualSwap, Amount: 0.0002, TriggerPrice: 0.0279}
		assert.Equal(t, exp, got, "WebsocketModifyOrder should amend a stop market order's quantity and trigger price, keeping it without a limit price")
		requests = venue.received("private/advanced/amend-order")
		require.Len(t, requests, 1, "WebsocketModifyOrder must amend a trigger order with the advanced order methods")
		assert.JSONEq(t, `{"order_id":"5755600460443882762","new_quantity":"0.0002","new_price":"0","new_ref_price":"0.0279"}`, string(requests[0].Params), "WebsocketModifyOrder should amend a stop market order without a limit price, which would make it a stop limit order")

		venue.fail("private/advanced/amend-order", &APIError{Code: 50001, Message: "INTERNAL_SERVER_ERROR"})
		_, err = ex.WebsocketModifyOrder(t.Context(), m)
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "WebsocketModifyOrder must return Crypto.com's refusal")
		assert.Equal(t, int64(50001), apiErr.Code, "WebsocketModifyOrder should return Crypto.com's refusal")
	})
	t.Run("orders Crypto.com does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, venue := newWebsocketTestExchange(t)
		venue.fail("private/amend-order", &APIError{Code: 212, Message: "INVALID_ORDERID"})
		venue.fail("private/advanced/amend-order", &APIError{Code: 40401, Message: "NOT_FOUND"})
		m := &order.Modify{Exchange: ex.Name, OrderID: "1", Type: order.Limit, Side: order.Buy, AssetType: asset.PerpetualSwap, Pair: testPerpetualPair, Price: 50000, Amount: 0.0002}
		_, err := ex.WebsocketModifyOrder(t.Context(), m)
		assertEachRefusedFor(t, err, []int64{212, 40401}, noActiveOrderCodes, "WebsocketModifyOrder")
		m.Type, m.TriggerPrice = order.Stop, 0.0279
		_, err = ex.WebsocketModifyOrder(t.Context(), m)
		assertEachRefusedFor(t, err, []int64{40401}, noActiveOrderCodes, "WebsocketModifyOrder of a trigger order")
		assertVenueRequests(t, venue, "private/amend-order", `{"order_id":"1","new_price":"50000","new_quantity":"0.0002"}`)
		assertVenueRequests(t, venue, "private/advanced/amend-order", `{"order_id":"1","new_quantity":"0.0002","new_price":"50000"}`, `{"order_id":"1","new_quantity":"0.0002","new_price":"0","new_ref_price":"0.0279"}`)
	})
}

func TestAmendOrderWith(t *testing.T) {
	t.Parallel()
	notFound := func(string) (string, *APIError) { return "", &APIError{Code: 212, Message: "INVALID_ORDERID"} }
	legAmended := testResult(`{"order_id":"5755600460443890101","client_oid":"leg"}`)
	leg := func() *orderAmendment {
		return &orderAmendment{order: &AmendOrderRequest{OrderID: "5755600460443890101", OriginalClientOrderID: "leg", NewPrice: 77000, NewQuantity: 0.01}}
	}
	amendment := testRequest{Method: "private/amend-order", Params: `{"order_id":"5755600460443890101","orig_client_oid":"leg","new_price":"77000","new_quantity":"0.01"}`}
	advancedAmendment := testRequest{Method: "private/advanced/amend-order", Params: `{"order_id":"5755600460443890101","client_oid":"leg","new_quantity":"0.01","new_price":"77000"}`}
	// The cases run in order before the later calls of the same function, so each also checks that a call keeps
	// nothing from the last
	for _, tc := range []struct {
		name      string
		amendment *orderAmendment
		routes    map[string]testRoute
		exp       *OrderIDResponse
		requests  []testRequest
	}{
		{
			name:      "a trigger order, which only the advanced order methods amend",
			amendment: &orderAmendment{trigger: &AmendAdvancedOrderRequest{OrderID: "5755600460443882762", NewQuantity: 10, NewPrice: new(types.Number(0.0278)), NewReferencePrice: 0.0279}},
			routes:    map[string]testRoute{"private/amend-order": legAmended, "private/advanced/amend-order": testResult(advancedOrderIDResult)},
			exp:       &OrderIDResponse{OrderID: "5755600460443882762", ClientOrderID: "c5f682ed-7108-4f1c-b755-972fcdca0f02"},
			requests:  []testRequest{{Method: "private/advanced/amend-order", Params: `{"order_id":"5755600460443882762","new_quantity":"10","new_price":"0.0278","new_ref_price":"0.0279"}`}},
		},
		{
			name:      "an order the trading methods amend",
			amendment: leg(),
			routes:    map[string]testRoute{"private/amend-order": legAmended, "private/advanced/amend-order": testResult(advancedOrderIDResult)},
			exp:       &OrderIDResponse{OrderID: "5755600460443890101", ClientOrderID: "leg"},
			requests:  []testRequest{amendment},
		},
		{
			name:      "an order list's leg, which the trading methods refuse",
			amendment: leg(),
			routes:    map[string]testRoute{"private/amend-order": notFound, "private/advanced/amend-order": legAmended},
			exp:       &OrderIDResponse{OrderID: "5755600460443890101", ClientOrderID: "leg"},
			requests:  []testRequest{amendment, advancedAmendment},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex, received := newRoutesServerExchange(t, tc.routes)
			got, err := amendOrderWith(t.Context(), tc.amendment, ex.AmendOrder, ex.AmendAdvancedOrder)
			require.NoErrorf(t, err, "amendOrderWith must not error for %s", tc.name)
			assert.Equalf(t, tc.exp, got, "amendOrderWith should return the amended order's IDs for %s", tc.name)
			assert.Equalf(t, tc.requests, received(), "amendOrderWith should send the amendments expected for %s", tc.name)
		})
	}

	renamed := leg()
	renamed.order.ClientOrderID = "renamed"
	// A parallel subtest waits for its parent to return, so these follow the cases above
	for _, tc := range []struct {
		name      string
		amendment *orderAmendment
		routes    map[string]testRoute
		apiErr    *APIError
		err       error
		requests  []testRequest
	}{
		{
			name:      "an order whose amendment Crypto.com refuses as a whole",
			amendment: leg(),
			routes: map[string]testRoute{
				"private/amend-order": func(string) (string, *APIError) {
					return "", &APIError{Code: codeTooManyRequests, Message: "TOO_MANY_REQUESTS"}
				},
				"private/advanced/amend-order": legAmended,
			},
			apiErr:   &APIError{Code: codeTooManyRequests, Message: "TOO_MANY_REQUESTS"},
			requests: []testRequest{amendment},
		},
		{
			name:      "an order list's leg given a new client order ID",
			amendment: renamed,
			routes:    map[string]testRoute{"private/amend-order": notFound, "private/advanced/amend-order": legAmended},
			apiErr:    &APIError{Code: 212, Message: "INVALID_ORDERID"},
			err:       errClientOrderIDNotAmendable,
			requests:  []testRequest{{Method: "private/amend-order", Params: `{"order_id":"5755600460443890101","orig_client_oid":"leg","client_oid":"renamed","new_price":"77000","new_quantity":"0.01"}`}},
		},
		{
			name:      "an order list's leg the advanced order methods answer without a result",
			amendment: leg(),
			routes:    map[string]testRoute{"private/amend-order": notFound, "private/advanced/amend-order": testResult("")},
			apiErr:    &APIError{Code: 212, Message: "INVALID_ORDERID"},
			err:       common.ErrNoResponse,
			requests:  []testRequest{amendment, advancedAmendment},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, received := newRoutesServerExchange(t, tc.routes)
			got, err := amendOrderWith(t.Context(), tc.amendment, ex.AmendOrder, ex.AmendAdvancedOrder)
			assert.Nilf(t, got, "amendOrderWith should return no IDs for %s", tc.name)
			var apiErr *APIError
			require.ErrorAsf(t, err, &apiErr, "amendOrderWith must return the trading methods' refusal of %s", tc.name)
			assert.Equalf(t, tc.apiErr, apiErr, "amendOrderWith should return Crypto.com's code and message for %s", tc.name)
			if tc.err != nil {
				assert.ErrorIsf(t, err, tc.err, "amendOrderWith should return why it did not amend %s", tc.name)
			}
			assert.Equalf(t, tc.requests, received(), "amendOrderWith should send the amendments expected for %s", tc.name)
		})
	}
}

func TestIsTriggerOrder(t *testing.T) {
	t.Parallel()
	// The cases run in order before the later calls of the same function, so each also checks that a call keeps
	// nothing from the last
	for _, orderType := range []order.Type{order.Stop, order.StopMarket, order.StopLimit, order.TakeProfit, order.TakeProfitMarket, order.TakeProfitLimit} {
		t.Run(orderType.String(), func(t *testing.T) {
			assert.Truef(t, isTriggerOrder(orderType), "isTriggerOrder should report %s a trigger order", orderType)
		})
	}
	// A parallel subtest waits for its parent to return, so these follow the cases above
	for _, orderType := range []order.Type{order.Limit, order.Market, order.UnknownType, order.AnyType, order.TrailingStop} {
		t.Run(orderType.String(), func(t *testing.T) {
			t.Parallel()
			assert.Falsef(t, isTriggerOrder(orderType), "isTriggerOrder should not report %s a trigger order", orderType)
		})
	}
}

func TestCancelOrder(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, e.CancelOrder(t.Context(), nil), order.ErrCancelOrderIsNil, "CancelOrder must refuse a nil cancel")
	require.ErrorIs(t, e.CancelOrder(t.Context(), &order.Cancel{}), order.ErrOrderIDNotSet, "CancelOrder must refuse a cancel without an order ID")
	t.Run("orders cancelled", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded orders are not the account's, so Crypto.com would refuse to cancel them")
		}
		assert.NoError(t, e.CancelOrder(t.Context(), &order.Cancel{OrderID: tradingTestOrderID, Type: order.Limit}), "CancelOrder should cancel an order")
		assert.NoError(t, e.CancelOrder(t.Context(), &order.Cancel{OrderID: "5755600460443882762", Type: order.StopLimit}), "CancelOrder should cancel a trigger order with the advanced order methods")
	})
	t.Run("orders Crypto.com does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex := e
		if mockTests {
			ex, _ = newRoutesServerExchange(t, map[string]testRoute{"private/cancel-order": testRefusal(212, "INVALID_ORDERID"), "private/advanced/cancel-order": testRefusal(40401, "NOT_FOUND")})
		}
		assertEachRefusedFor(t, ex.CancelOrder(t.Context(), &order.Cancel{OrderID: "1", Type: order.Limit}), []int64{212, 40401}, noActiveOrderCodes, "CancelOrder")
		assertEachRefusedFor(t, ex.CancelOrder(t.Context(), &order.Cancel{OrderID: "1", Type: order.StopLimit}), []int64{40401}, noActiveOrderCodes, "CancelOrder of a trigger order")
	})

	notFound := func(string) (string, *APIError) { return "", &APIError{Code: 40401, Message: "NOT_FOUND"} }

	ex, received := newRoutesServerExchange(t, map[string]testRoute{
		"private/cancel-order":          notFound,
		"private/advanced/cancel-order": testResult(`{"order_id":"5755600460443890101"}`),
	})
	require.NoError(t, ex.CancelOrder(t.Context(), &order.Cancel{OrderID: "5755600460443890101", Type: order.Limit}), "CancelOrder must cancel an order list's leg")
	expRequests := []testRequest{
		{Method: "private/cancel-order", Params: `{"order_id":"5755600460443890101"}`},
		{Method: "private/advanced/cancel-order", Params: `{"order_id":"5755600460443890101"}`},
	}
	assert.Equal(t, expRequests, received(), "CancelOrder should cancel an order the trading methods refuse with the advanced order methods")

	ex, _ = newRoutesServerExchange(t, map[string]testRoute{"private/cancel-order": notFound, "private/advanced/cancel-order": notFound})
	err := ex.CancelOrder(t.Context(), &order.Cancel{ClientOrderID: "gone"})
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr, "CancelOrder must return Crypto.com's error when neither cancel finds the order")
	assert.Equal(t, int64(40401), apiErr.Code, "CancelOrder should return Crypto.com's code")
	require.ErrorIs(t, newUnavailableServerExchange(t).CancelOrder(t.Context(), &order.Cancel{OrderID: "1"}), request.ErrBadStatus, "CancelOrder must return a failed request's error without falling back")

	ex, received = newRoutesServerExchange(t, map[string]testRoute{
		"private/cancel-order": func(string) (string, *APIError) {
			return "", &APIError{Code: codeTooManyRequests, Message: "TOO_MANY_REQUESTS"}
		},
	})
	err = ex.CancelOrder(t.Context(), &order.Cancel{OrderID: "1"})
	require.ErrorAs(t, err, &apiErr, "CancelOrder must return Crypto.com's refusal of the request")
	assert.Equal(t, int64(codeTooManyRequests), apiErr.Code, "CancelOrder should return the rate limit's code")
	assert.Len(t, received(), 1, "CancelOrder should not retry a request Crypto.com refused as a whole with the advanced order methods")

	// A trigger order, and an order the trading methods refuse, are named to the advanced order methods by the client order
	// ID the cancel names them by
	ex, received = newRoutesServerExchange(t, map[string]testRoute{
		"private/cancel-order":          notFound,
		"private/advanced/cancel-order": testResult(`{"order_id":"1"}`),
	})
	require.NoError(t, ex.CancelOrder(t.Context(), &order.Cancel{ClientOrderID: "stop", Type: order.Stop}), "CancelOrder must cancel a trigger order named by its client order ID")
	require.NoError(t, ex.CancelOrder(t.Context(), &order.Cancel{ClientOrderID: "leg"}), "CancelOrder must cancel an order list's leg named by its client order ID")
	expRequests = []testRequest{
		{Method: "private/advanced/cancel-order", Params: `{"client_oid":"stop"}`},
		{Method: "private/cancel-order", Params: `{"client_oid":"leg"}`},
		{Method: "private/advanced/cancel-order", Params: `{"client_oid":"leg"}`},
	}
	assert.Equal(t, expRequests, received(), "CancelOrder should name an order to the advanced order methods by its client order ID")
}

func TestRefusedForOrder(t *testing.T) {
	t.Parallel()
	assert.False(t, refusedForOrder(nil), "refusedForOrder should not report no error")
	assert.False(t, refusedForOrder(request.ErrBadStatus), "refusedForOrder should not report a failed request")
	// The cases run in order before the later calls of the same function, so each also checks that a call keeps
	// nothing from the last
	for _, code := range []int64{codeUnauthorised, codeInvalidNonce, codeIPIllegal, codeUserTierInvalid, codeRequestTimeout, codeTooManyRequests, codeInternalError} {
		t.Run(strconv.FormatInt(code, 10), func(t *testing.T) {
			assert.Falsef(t, refusedForOrder(fmt.Errorf("wrapped: %w", &APIError{Code: code})), "refusedForOrder should not report a request refused with code %d", code)
		})
	}
	// A parallel subtest waits for its parent to return, so these follow the cases above
	for _, code := range []int64{40401, 212, 316} {
		t.Run(strconv.FormatInt(code, 10), func(t *testing.T) {
			t.Parallel()
			assert.Truef(t, refusedForOrder(fmt.Errorf("wrapped: %w", &APIError{Code: code})), "refusedForOrder should report an order refused with code %d", code)
		})
	}
}

func TestWebsocketCancelOrder(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, e.WebsocketCancelOrder(t.Context(), nil), order.ErrCancelOrderIsNil, "WebsocketCancelOrder must refuse a nil cancel")
	t.Run("orders cancelled", func(t *testing.T) {
		t.Parallel()
		if !mockTests {
			t.Skip("the recorded orders are not the account's, so Crypto.com would refuse to cancel them")
		}
		ex, venue := newWebsocketTestExchange(t)
		require.NoError(t, ex.WebsocketCancelOrder(t.Context(), &order.Cancel{OrderID: tradingTestOrderID, Type: order.Limit}), "WebsocketCancelOrder must not error")
		assertVenueRequests(t, venue, "private/cancel-order", `{"order_id":"6530219466236720401"}`)
		require.NoError(t, ex.WebsocketCancelOrder(t.Context(), &order.Cancel{OrderID: "5755600460443882762", Type: order.TakeProfit}), "WebsocketCancelOrder must not error for a trigger order")
		assertVenueRequests(t, venue, "private/advanced/cancel-order", `{"order_id":"5755600460443882762"}`)
	})
	t.Run("orders Crypto.com does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex, venue := newWebsocketTestExchange(t)
		venue.fail("private/cancel-order", &APIError{Code: 212, Message: "INVALID_ORDERID"})
		venue.fail("private/advanced/cancel-order", &APIError{Code: 40401, Message: "NOT_FOUND"})
		assertEachRefusedFor(t, ex.WebsocketCancelOrder(t.Context(), &order.Cancel{OrderID: "1", Type: order.Limit}), []int64{212, 40401}, noActiveOrderCodes, "WebsocketCancelOrder")
		assertEachRefusedFor(t, ex.WebsocketCancelOrder(t.Context(), &order.Cancel{OrderID: "1", Type: order.TakeProfit}), []int64{40401}, noActiveOrderCodes, "WebsocketCancelOrder of a trigger order")
		assertVenueRequests(t, venue, "private/cancel-order", `{"order_id":"1"}`)
		assertVenueRequests(t, venue, "private/advanced/cancel-order", `{"order_id":"1"}`, `{"order_id":"1"}`)
	})
}

func TestCancelOrderWith(t *testing.T) {
	t.Parallel()
	notFound := &APIError{Code: 40401, Message: "NOT_FOUND"}
	for _, tc := range []struct {
		name        string
		cancel      *order.Cancel
		cancelErr   error
		advancedErr error
		exp         []string
		err         error
		apiErrs     []*APIError
	}{
		{name: "nil cancel", err: order.ErrCancelOrderIsNil},
		{name: "no order ID", cancel: &order.Cancel{Type: order.Limit}, err: order.ErrOrderIDNotSet},
		{name: "trigger order", cancel: &order.Cancel{OrderID: "1", Type: order.StopLimit}, exp: []string{"advanced 1/"}},
		{name: "trigger order refused", cancel: &order.Cancel{ClientOrderID: "c", Type: order.TakeProfit}, advancedErr: notFound, exp: []string{"advanced /c"}, apiErrs: []*APIError{notFound}},
		{name: "regular order", cancel: &order.Cancel{OrderID: "1", Type: order.Limit}, exp: []string{"regular 1/"}},
		{name: "leg the trading methods refuse", cancel: &order.Cancel{OrderID: "1", ClientOrderID: "c"}, cancelErr: notFound, exp: []string{"regular 1/c", "advanced 1/c"}},
		{name: "refused by both", cancel: &order.Cancel{ClientOrderID: "c"}, cancelErr: notFound, advancedErr: &APIError{Code: 316, Message: "NO_ACTIVE_ORDER"}, exp: []string{"regular /c", "advanced /c"}, apiErrs: []*APIError{notFound, {Code: 316, Message: "NO_ACTIVE_ORDER"}}},
		{name: "request refused as a whole", cancel: &order.Cancel{OrderID: "1"}, cancelErr: &APIError{Code: codeTooManyRequests, Message: "TOO_MANY_REQUESTS"}, exp: []string{"regular 1/"}, apiErrs: []*APIError{{Code: codeTooManyRequests, Message: "TOO_MANY_REQUESTS"}}},
		{name: "request failed", cancel: &order.Cancel{OrderID: "1"}, cancelErr: request.ErrBadStatus, exp: []string{"regular 1/"}, err: request.ErrBadStatus},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var calls []string
			cancel := func(_ context.Context, r *CancelOrderRequest) (*OrderIDResponse, error) {
				calls = append(calls, "regular "+r.OrderID+"/"+r.ClientOrderID)
				return &OrderIDResponse{OrderID: r.OrderID}, tc.cancelErr
			}
			cancelAdvanced := func(_ context.Context, r *AdvancedOrderIDRequest) (*OrderIDResponse, error) {
				calls = append(calls, "advanced "+r.OrderID+"/"+r.ClientOrderID)
				return &OrderIDResponse{OrderID: r.OrderID}, tc.advancedErr
			}
			err := cancelOrderWith(t.Context(), tc.cancel, cancel, cancelAdvanced)
			switch {
			case tc.err != nil:
				require.ErrorIs(t, err, tc.err, "cancelOrderWith must return the expected error")
			case len(tc.apiErrs) > 0:
				for _, exp := range tc.apiErrs {
					assert.ErrorContainsf(t, err, exp.Error(), "cancelOrderWith should return Crypto.com's refusal %s", exp)
				}
			default:
				require.NoError(t, err, "cancelOrderWith must not error")
			}
			assert.Equal(t, tc.exp, calls, "cancelOrderWith should send the cancels expected")
		})
	}
}

func TestCancelBatchOrders(t *testing.T) {
	t.Parallel()
	_, err := e.CancelBatchOrders(t.Context(), nil)
	require.ErrorIs(t, err, errOrderListEmpty, "CancelBatchOrders must refuse no orders")
	_, err = e.CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: "1"}, {}})
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "CancelBatchOrders must refuse an order without an ID")
	cancels := make([]order.Cancel, 0, 12)
	for i := range 11 {
		cancels = append(cancels, order.Cancel{OrderID: strconv.Itoa(i + 1)})
	}
	cancels = append(cancels, order.Cancel{ClientOrderID: "my_sl_order", Type: order.Stop})
	triggers := make([]order.Cancel, 11)
	for i := range triggers {
		triggers[i] = order.Cancel{OrderID: strconv.Itoa(101 + i), Type: order.Stop}
	}
	twoPairs := make([]order.Cancel, 11)
	for i := range twoPairs {
		twoPairs[i] = order.Cancel{OrderID: strconv.Itoa(201 + i), Pair: testSpotPair}
		if i >= 6 {
			twoPairs[i].Pair = currency.NewPairWithDelimiter("CRO", "USD", currency.UnderscoreDelimiter)
		}
	}
	// Each list takes 10, and the orders the trading methods refuse to cancel for the order named join the trigger orders
	// in the advanced order methods' list, so a batch of more than 10 orders is refused before any request, whatever it
	// holds
	for _, tc := range []struct {
		name   string
		orders []order.Cancel
	}{
		{"eleven orders and a trigger order", cancels},
		{"eleven orders", cancels[:11]},
		{"ten orders and a trigger order", append(slices.Clone(cancels[:10]), cancels[11])},
		{"eleven trigger orders", triggers},
		{"ten orders and the first again", append(slices.Clone(cancels[:10]), cancels[0])},
		{"ten orders and the last again", append(slices.Clone(cancels[:10]), cancels[9])},
		{"six orders on one pair and five on another", twoPairs},
		{"ten orders and a trailing stop", append(slices.Clone(cancels[:10]), order.Cancel{OrderID: "12", Type: order.TrailingStop})},
	} {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			t.Parallel()
			ex, received := newRoutesServerExchange(t, nil)
			_, err := ex.CancelBatchOrders(t.Context(), tc.orders)
			require.ErrorIs(t, err, errOrderListTooLong, "CancelBatchOrders must refuse more orders than a list takes")
			assert.Empty(t, received(), "CancelBatchOrders should send no list of a batch it refuses")
		})
	}
	// An order of an asset the exchange does not support, or of a type SubmitOrder does not place other than no type or
	// order.AnyType, is refused before any list is sent, alone or between orders a list would cancel
	type unsupportedCancel struct {
		name   string
		cancel order.Cancel
		err    error
	}
	unsupported := []unsupportedCancel{
		{"a trailing stop", order.Cancel{OrderID: "12", Type: order.TrailingStop}, order.ErrUnsupportedOrderType},
		{"a trailing stop limit", order.Cancel{OrderID: "12", Type: order.TrailingStopLimit}, order.ErrUnsupportedOrderType},
		{"an OCO order", order.Cancel{OrderID: "12", Type: order.OCO}, order.ErrUnsupportedOrderType},
		{"a conditional stop", order.Cancel{OrderID: "12", Type: order.ConditionalStop}, order.ErrUnsupportedOrderType},
		{"a bracket order", order.Cancel{OrderID: "12", Type: order.Bracket}, order.ErrUnsupportedOrderType},
		{"a limit maker order", order.Cancel{OrderID: "12", Type: order.LimitMaker}, order.ErrUnsupportedOrderType},
		{"a trigger order", order.Cancel{OrderID: "12", Type: order.Trigger}, order.ErrUnsupportedOrderType},
		{"a TWAP order", order.Cancel{OrderID: "12", Type: order.TWAP}, order.ErrUnsupportedOrderType},
		{"a chase order", order.Cancel{OrderID: "12", Type: order.Chase}, order.ErrUnsupportedOrderType},
		{"an IOS order", order.Cancel{OrderID: "12", Type: order.IOS}, order.ErrUnsupportedOrderType},
		{"a liquidation", order.Cancel{OrderID: "12", Type: order.Liquidation}, order.ErrUnsupportedOrderType},
		{"an optimal limit order", order.Cancel{OrderID: "12", Type: order.OptimalLimit}, order.ErrUnsupportedOrderType},
		{"a market maker protection order", order.Cancel{OrderID: "12", Type: order.MarketMakerProtection}, order.ErrUnsupportedOrderType},
		{"a spot OCO order", order.Cancel{OrderID: "12", AssetType: asset.Spot, Type: order.OCO}, order.ErrUnsupportedOrderType},
		{"an OCO order by its client order ID", order.Cancel{ClientOrderID: "my_oco_order", Type: order.OCO}, order.ErrUnsupportedOrderType},
		{"an options limit order", order.Cancel{OrderID: "12", AssetType: asset.Options, Type: order.Limit}, asset.ErrNotSupported},
		{"an options stop", order.Cancel{OrderID: "12", AssetType: asset.Options, Type: order.Stop}, asset.ErrNotSupported},
		{"an options order by its client order ID", order.Cancel{ClientOrderID: "my_options_order", AssetType: asset.Options}, asset.ErrNotSupported},
		{"an order of an undefined asset", order.Cancel{OrderID: "12", AssetType: asset.Item(1 << 30)}, asset.ErrNotSupported},
		{"an options order of any type", order.Cancel{OrderID: "12", AssetType: asset.Options, Type: order.AnyType}, asset.ErrNotSupported},
		{"an options limit order on a pair", order.Cancel{OrderID: "12", AssetType: asset.Options, Type: order.Limit, Pair: testSpotPair}, asset.ErrNotSupported},
		{"an OCO order of every asset", order.Cancel{OrderID: "12", AssetType: asset.All, Type: order.OCO}, order.ErrUnsupportedOrderType},
		{"a perpetual swap OCO order", order.Cancel{OrderID: "12", AssetType: asset.PerpetualSwap, Type: order.OCO}, order.ErrUnsupportedOrderType},
	}
	for _, a := range asset.Supported() {
		if !slices.Contains(asset.Items{asset.Spot, asset.Margin, asset.PerpetualSwap, asset.Futures}, a) {
			unsupported = append(unsupported, unsupportedCancel{"an order of " + a.String(), order.Cancel{OrderID: "12", AssetType: a}, asset.ErrNotSupported})
		}
	}
	for _, tc := range unsupported {
		for _, batch := range []struct {
			position string
			orders   []order.Cancel
		}{
			{"alone", []order.Cancel{tc.cancel}},
			{"between orders a list would cancel", []order.Cancel{{OrderID: "1", AssetType: asset.Spot}, tc.cancel, {OrderID: "101", AssetType: asset.Spot, Type: order.Stop}}},
		} {
			t.Run("refuses "+tc.name+" "+batch.position, func(t *testing.T) {
				t.Parallel()
				ex, received := newRoutesServerExchange(t, map[string]testRoute{
					"private/cancel-order-list":          acceptCancelList,
					"private/advanced/cancel-order-list": acceptCancelList,
				})
				_, err := ex.CancelBatchOrders(t.Context(), batch.orders)
				assert.ErrorIs(t, err, tc.err, "CancelBatchOrders should refuse an order it cannot cancel in a list")
				assert.Empty(t, received(), "CancelBatchOrders should send no list of a batch it refuses")
			})
		}
	}
	for _, tc := range []struct {
		name   string
		orders []order.Cancel
		err    string
	}{
		{"an order ID that a later order without one gives as its client order ID", []order.Cancel{{OrderID: "101"}, {ClientOrderID: "101", Type: order.Stop}}, "orders 0 and 1: order ID or client order ID shared: 101"},
		{"the client order ID of an order without an order ID that a later order gives as its order ID", []order.Cancel{{ClientOrderID: "101"}, {OrderID: "1"}, {OrderID: "101"}}, "orders 0 and 2: order ID or client order ID shared: 101"},
		{"an order ID beside a client order ID that an earlier order without an order ID gives as its client order ID", []order.Cancel{{ClientOrderID: "1"}, {OrderID: "2", ClientOrderID: "c"}, {OrderID: "1", ClientOrderID: "d"}}, "orders 0 and 2: order ID or client order ID shared: 1"},
		{"an order twice", []order.Cancel{{OrderID: "1"}, {OrderID: "1"}}, "orders 0 and 1: order ID or client order ID shared: 1"},
		{"an order twice as different types", []order.Cancel{{OrderID: "1", Type: order.Limit}, {OrderID: "1", Type: order.Stop}}, "orders 0 and 1: order ID or client order ID shared: 1"},
		{"an order ID twice beside different client order IDs", []order.Cancel{{OrderID: "1", ClientOrderID: "a"}, {OrderID: "1", ClientOrderID: "b"}}, "orders 0 and 1: order ID or client order ID shared: 1"},
		{"a client order ID twice", []order.Cancel{{ClientOrderID: "c"}, {ClientOrderID: "c", Type: order.Stop}}, "orders 0 and 1: order ID or client order ID shared: c"},
		{"a client order ID twice on different assets", []order.Cancel{{ClientOrderID: "basket", AssetType: asset.Spot}, {ClientOrderID: "basket", AssetType: asset.Margin}}, "orders 0 and 1: order ID or client order ID shared: basket"},
	} {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			t.Parallel()
			ex, received := newRoutesServerExchange(t, map[string]testRoute{
				"private/cancel-order-list":          acceptCancelList,
				"private/advanced/cancel-order-list": acceptCancelList,
			})
			_, err := ex.CancelBatchOrders(t.Context(), tc.orders)
			assert.ErrorIs(t, err, errOrderIDShared, "CancelBatchOrders should refuse orders whose outcomes would share an ID")
			assert.EqualError(t, err, tc.err, "CancelBatchOrders should name the orders and the ID they share")
			assert.Empty(t, received(), "CancelBatchOrders should send no list of a batch it refuses")
		})
	}
	for _, tc := range []struct {
		name, params string
		orders       []order.Cancel
		exp          map[string]string
	}{
		{
			name:   "sends an order whose client order ID is a later order's order ID",
			orders: []order.Cancel{{OrderID: "1", ClientOrderID: "2"}, {OrderID: "2"}},
			params: `{"contingency_type":"LIST","order_list":[{"order_id":"1","client_oid":"2"},{"order_id":"2"}]}`,
			exp:    map[string]string{"1": "PENDING_CANCEL", "2": "42901 TOO_MANY_REQUESTS"},
		},
		{
			name:   "sends an order whose client order ID is an earlier order's order ID",
			orders: []order.Cancel{{OrderID: "2"}, {OrderID: "1", ClientOrderID: "2"}},
			params: `{"contingency_type":"LIST","order_list":[{"order_id":"2"},{"order_id":"1","client_oid":"2"}]}`,
			exp:    map[string]string{"2": "PENDING_CANCEL", "1": "42901 TOO_MANY_REQUESTS"},
		},
		{
			name:   "sends two orders by client order IDs that differ only in case",
			orders: []order.Cancel{{ClientOrderID: "Desk-A"}, {ClientOrderID: "desk-a"}},
			params: `{"contingency_type":"LIST","order_list":[{"client_oid":"Desk-A"},{"client_oid":"desk-a"}]}`,
			exp:    map[string]string{"Desk-A": "PENDING_CANCEL", "desk-a": "42901 TOO_MANY_REQUESTS"},
		},
		{
			name:   "sends two orders by client order IDs that differ only in a leading zero",
			orders: []order.Cancel{{ClientOrderID: "01"}, {ClientOrderID: "1"}},
			params: `{"contingency_type":"LIST","order_list":[{"client_oid":"01"},{"client_oid":"1"}]}`,
			exp:    map[string]string{"01": "PENDING_CANCEL", "1": "42901 TOO_MANY_REQUESTS"},
		},
		{
			name:   "sends two orders by their order IDs beside one client order ID",
			orders: []order.Cancel{{OrderID: "101", ClientOrderID: "basket"}, {OrderID: "202", ClientOrderID: "basket"}},
			params: `{"contingency_type":"LIST","order_list":[{"order_id":"101","client_oid":"basket"},{"order_id":"202","client_oid":"basket"}]}`,
			exp:    map[string]string{"101": "PENDING_CANCEL", "202": "42901 TOO_MANY_REQUESTS"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, received := newRoutesServerExchange(t, map[string]testRoute{
				"private/cancel-order-list": testResult(`[{"code":0,"index":0},{"code":42901,"index":1,"message":"TOO_MANY_REQUESTS"}]`),
			})
			got, err := ex.CancelBatchOrders(t.Context(), tc.orders)
			assert.NoError(t, err, "CancelBatchOrders should not error")
			assert.Equal(t, &order.CancelBatchResponse{Status: tc.exp}, got, "CancelBatchOrders should return each order's outcome by its own ID")
			assertJSONRequests(t, []testRequest{{Method: "private/cancel-order-list", Params: tc.params}}, received())
		})
	}
	for _, tc := range []struct{ name, entry string }{
		{"a null entry", `null`},
		{"an empty entry", `{}`},
		{"an entry missing its code", `{"index":0}`},
		{"an acceptance missing its index", `{"code":0}`},
	} {
		t.Run("takes "+tc.name+" as no order's outcome", func(t *testing.T) {
			t.Parallel()
			ex, received := newRoutesServerExchange(t, map[string]testRoute{
				"private/cancel-order-list":          testResult(`[` + tc.entry + `,{"code":0,"index":1}]`),
				"private/advanced/cancel-order-list": testResult(`[` + tc.entry + `]`),
			})
			got, err := ex.CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: "1"}, {OrderID: "2"}, {OrderID: "101", Type: order.Stop}})
			require.NoErrorf(t, err, "CancelBatchOrders must not error for %s", tc.name)
			exp := &order.CancelBatchResponse{Status: map[string]string{"1": "no result for the order", "2": "PENDING_CANCEL", "101": "no result for the order"}}
			assert.Equalf(t, exp, got, "CancelBatchOrders should report no result for the order whose entry is %s", tc.name)
			assertJSONRequests(t, []testRequest{
				{Method: "private/cancel-order-list", Params: `{"contingency_type":"LIST","order_list":[{"order_id":"1"},{"order_id":"2"}]}`},
				{Method: "private/advanced/cancel-order-list", Params: `{"order_list":[{"order_id":"101"}]}`},
			}, received())
		})
	}
	for _, tc := range []struct{ name, entries string }{
		{"an acceptance, then a refusal", `{"code":0,"index":0},{"code":316,"index":0,"message":"NO_ACTIVE_ORDER"}`},
		{"a refusal, then an acceptance", `{"code":316,"index":0,"message":"NO_ACTIVE_ORDER"},{"code":0,"index":0}`},
	} {
		t.Run("does not retry an order whose entries conflict: "+tc.name, func(t *testing.T) {
			t.Parallel()
			ex, received := newRoutesServerExchange(t, map[string]testRoute{
				"private/cancel-order-list":          testResult(`[` + tc.entries + `,{"code":0,"index":1},{"code":0,"index":1}]`),
				"private/advanced/cancel-order-list": acceptCancelList,
			})
			got, err := ex.CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: "1"}, {OrderID: "2"}})
			require.NoErrorf(t, err, "CancelBatchOrders must not error for %s", tc.name)
			exp := &order.CancelBatchResponse{Status: map[string]string{"1": "conflicting results for the order", "2": "PENDING_CANCEL"}}
			assert.Equalf(t, exp, got, "CancelBatchOrders should report the order's entries conflicting for %s", tc.name)
			assertJSONRequests(t, []testRequest{{Method: "private/cancel-order-list", Params: `{"contingency_type":"LIST","order_list":[{"order_id":"1"},{"order_id":"2"}]}`}}, received())
		})
	}
	for _, entry := range []string{`{"code":"","index":0}`, `{"code":0.5,"index":0}`, `{"code":"NaN","index":0}`, `{"code":0,"index":""}`, `{"code":0,"index":0.5}`} {
		t.Run("refuses an answer whose entry is "+entry, func(t *testing.T) {
			t.Parallel()
			ex, received := newRoutesServerExchange(t, map[string]testRoute{
				"private/cancel-order-list":          testResult(`[` + entry + `,{"code":0,"index":1}]`),
				"private/advanced/cancel-order-list": acceptCancelList,
			})
			_, err := ex.CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: "1"}, {OrderID: "2"}})
			assert.ErrorIsf(t, err, errInvalidInteger, "CancelBatchOrders should refuse an answer whose entry is %s", entry)
			assert.Lenf(t, received(), 1, "CancelBatchOrders should not retry an order of an answer whose entry is %s", entry)
		})
	}
	t.Run("cancels an order of an asset whose pairs are disabled", func(t *testing.T) {
		t.Parallel()
		ex, received := newRoutesServerExchange(t, map[string]testRoute{"private/cancel-order-list": acceptCancelList})
		require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Margin, false), "SetAssetEnabled must not error")
		got, err := ex.CancelBatchOrders(t.Context(), []order.Cancel{
			{OrderID: "1", AssetType: asset.Margin},
			{OrderID: "2", AssetType: asset.Margin, Type: order.Limit},
			{OrderID: "3", AssetType: asset.Margin, Type: order.Limit, Pair: testSpotPair},
		})
		require.NoError(t, err, "CancelBatchOrders must not error for orders of an asset whose pairs are disabled")
		exp := &order.CancelBatchResponse{Status: map[string]string{"1": "PENDING_CANCEL", "2": "PENDING_CANCEL", "3": "PENDING_CANCEL"}}
		assert.Equal(t, exp, got, "CancelBatchOrders should cancel orders of an asset whose pairs are disabled")
		assertJSONRequests(t, []testRequest{{Method: "private/cancel-order-list", Params: `{"contingency_type":"LIST","order_list":[{"order_id":"1"},{"order_id":"2"},{"order_id":"3"}]}`}}, received())
	})
	// Up to as many orders as a list takes go in one list, an order the trading methods refuse to cancel for the order
	// named retried with the advanced order methods after any trigger orders
	orderIDs := func(first, last int) string {
		listed := make([]string, 0, last-first+1)
		for i := first; i <= last; i++ {
			listed = append(listed, `{"order_id":"`+strconv.Itoa(i)+`"}`)
		}
		return strings.Join(listed, ",")
	}
	// The trading methods refuse the second order, an order list's leg, which the advanced order methods cancel
	refusingSecond := `[{"code":0,"index":0},{"code":0,"index":2},{"code":316,"index":1,"message":"NO_ACTIVE_ORDER"},{"code":0,"index":3},{"code":0,"index":4},{"code":0,"index":5},{"code":0,"index":6},{"code":0,"index":7},{"code":0,"index":8}]`
	tenTriggers := make(map[string]string, 10)
	for i := range 10 {
		tenTriggers[strconv.Itoa(101+i)] = "PENDING_CANCEL"
	}
	for _, tc := range []struct {
		name     string
		routes   map[string]testRoute
		orders   []order.Cancel
		exp      map[string]string
		requests []testRequest
	}{
		{
			name:     "one order",
			routes:   map[string]testRoute{"private/cancel-order-list": testResult(`[{"code":0,"index":0}]`)},
			orders:   cancels[:1],
			exp:      map[string]string{"1": "PENDING_CANCEL"},
			requests: []testRequest{{Method: "private/cancel-order-list", Params: `{"contingency_type":"LIST","order_list":[{"order_id":"1"}]}`}},
		},
		{
			name: "ten orders",
			// The answer leaves out the tenth order
			routes: map[string]testRoute{
				"private/cancel-order-list":          testResult(refusingSecond),
				"private/advanced/cancel-order-list": testResult(`[{"code":0,"index":0}]`),
			},
			orders: cancels[:10],
			exp: map[string]string{
				"1": "PENDING_CANCEL", "2": "PENDING_CANCEL", "3": "PENDING_CANCEL", "4": "PENDING_CANCEL", "5": "PENDING_CANCEL", "6": "PENDING_CANCEL",
				"7": "PENDING_CANCEL", "8": "PENDING_CANCEL", "9": "PENDING_CANCEL", "10": "no result for the order",
			},
			requests: []testRequest{
				{Method: "private/cancel-order-list", Params: `{"contingency_type":"LIST","order_list":[` + orderIDs(1, 10) + `]}`},
				{Method: "private/advanced/cancel-order-list", Params: `{"order_list":[{"order_id":"2"}]}`},
			},
		},
		{
			name: "nine orders and a trigger order",
			routes: map[string]testRoute{
				"private/cancel-order-list":          testResult(refusingSecond),
				"private/advanced/cancel-order-list": testResult(`[{"code":0,"index":0},{"code":0,"index":1}]`),
			},
			orders: append(slices.Clone(cancels[:9]), cancels[11]),
			exp: map[string]string{
				"1": "PENDING_CANCEL", "2": "PENDING_CANCEL", "3": "PENDING_CANCEL", "4": "PENDING_CANCEL", "5": "PENDING_CANCEL", "6": "PENDING_CANCEL",
				"7": "PENDING_CANCEL", "8": "PENDING_CANCEL", "9": "PENDING_CANCEL", "my_sl_order": "PENDING_CANCEL",
			},
			requests: []testRequest{
				{Method: "private/cancel-order-list", Params: `{"contingency_type":"LIST","order_list":[` + orderIDs(1, 9) + `]}`},
				{Method: "private/advanced/cancel-order-list", Params: `{"order_list":[{"client_oid":"my_sl_order"},{"order_id":"2"}]}`},
			},
		},
		{
			name: "an order of each asset the exchange supports, one without an asset, one of every asset and trigger orders of two",
			routes: map[string]testRoute{
				"private/cancel-order-list":          acceptCancelList,
				"private/advanced/cancel-order-list": acceptCancelList,
			},
			orders: []order.Cancel{
				{OrderID: "1", AssetType: asset.Spot},
				{OrderID: "101", AssetType: asset.Spot, Type: order.Stop},
				{OrderID: "2", AssetType: asset.Margin},
				{OrderID: "3", AssetType: asset.PerpetualSwap},
				{OrderID: "102", AssetType: asset.PerpetualSwap, Type: order.TakeProfitLimit},
				{OrderID: "4", AssetType: asset.Futures},
				{OrderID: "5"},
				{OrderID: "6", AssetType: asset.All},
			},
			exp: map[string]string{
				"1": "PENDING_CANCEL", "2": "PENDING_CANCEL", "3": "PENDING_CANCEL", "4": "PENDING_CANCEL", "5": "PENDING_CANCEL", "6": "PENDING_CANCEL",
				"101": "PENDING_CANCEL", "102": "PENDING_CANCEL",
			},
			requests: []testRequest{
				{Method: "private/cancel-order-list", Params: `{"contingency_type":"LIST","order_list":[` + orderIDs(1, 6) + `]}`},
				{Method: "private/advanced/cancel-order-list", Params: `{"order_list":[` + orderIDs(101, 102) + `]}`},
			},
		},
		{
			name: "an order of each type SubmitOrder places, one without a type and one of any type",
			routes: map[string]testRoute{
				"private/cancel-order-list":          acceptCancelList,
				"private/advanced/cancel-order-list": acceptCancelList,
			},
			orders: []order.Cancel{
				{OrderID: "101", Type: order.Stop},
				{OrderID: "1", Type: order.Limit},
				{OrderID: "102", Type: order.StopMarket},
				{OrderID: "2", Type: order.Market},
				{OrderID: "103", Type: order.StopLimit},
				{OrderID: "3"},
				{OrderID: "104", Type: order.TakeProfit},
				{OrderID: "4", Type: order.AnyType},
				{OrderID: "105", Type: order.TakeProfitMarket},
				{OrderID: "106", Type: order.TakeProfitLimit},
			},
			exp: map[string]string{
				"1": "PENDING_CANCEL", "2": "PENDING_CANCEL", "3": "PENDING_CANCEL", "4": "PENDING_CANCEL",
				"101": "PENDING_CANCEL", "102": "PENDING_CANCEL", "103": "PENDING_CANCEL", "104": "PENDING_CANCEL", "105": "PENDING_CANCEL", "106": "PENDING_CANCEL",
			},
			requests: []testRequest{
				{Method: "private/cancel-order-list", Params: `{"contingency_type":"LIST","order_list":[` + orderIDs(1, 4) + `]}`},
				{Method: "private/advanced/cancel-order-list", Params: `{"order_list":[` + orderIDs(101, 106) + `]}`},
			},
		},
		{
			name: "orders of every asset or of any type, by order ID or client order ID, and orders on pairs",
			routes: map[string]testRoute{
				"private/cancel-order-list":          acceptCancelList,
				"private/advanced/cancel-order-list": acceptCancelList,
			},
			orders: []order.Cancel{
				{OrderID: "1", AssetType: asset.All, Type: order.Stop},
				{OrderID: "2", AssetType: asset.Spot, Type: order.AnyType},
				{ClientOrderID: "my_order"},
				{ClientOrderID: "my_any_order", Type: order.AnyType},
				{OrderID: "3", AssetType: asset.Margin, Type: order.Stop},
				{OrderID: "4", AssetType: asset.Spot, Pair: testSpotPair},
				{OrderID: "5", AssetType: asset.PerpetualSwap, Pair: testPerpetualPair},
			},
			exp: map[string]string{
				"1": "PENDING_CANCEL", "2": "PENDING_CANCEL", "3": "PENDING_CANCEL", "4": "PENDING_CANCEL", "5": "PENDING_CANCEL",
				"my_order": "PENDING_CANCEL", "my_any_order": "PENDING_CANCEL",
			},
			requests: []testRequest{
				{Method: "private/cancel-order-list", Params: `{"contingency_type":"LIST","order_list":[{"order_id":"2"},{"client_oid":"my_order"},{"client_oid":"my_any_order"},{"order_id":"4"},{"order_id":"5"}]}`},
				{Method: "private/advanced/cancel-order-list", Params: `{"order_list":[{"order_id":"1"},{"order_id":"3"}]}`},
			},
		},
		{
			name:     "ten trigger orders",
			routes:   map[string]testRoute{"private/advanced/cancel-order-list": acceptCancelList},
			orders:   triggers[:10],
			exp:      tenTriggers,
			requests: []testRequest{{Method: "private/advanced/cancel-order-list", Params: `{"order_list":[` + orderIDs(101, 110) + `]}`}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fullEx, fullRequests := newRoutesServerExchange(t, tc.routes)
			outcomes, err := fullEx.CancelBatchOrders(t.Context(), tc.orders)
			require.NoError(t, err, "CancelBatchOrders must not error for as many orders as a list takes")
			assert.Equal(t, &order.CancelBatchResponse{Status: tc.exp}, outcomes, "CancelBatchOrders should return every order's outcome")
			assertJSONRequests(t, tc.requests, fullRequests())
		})
	}

	ex, _ := newRoutesServerExchange(t, map[string]testRoute{
		"private/cancel-order-list":          testResult(`[{"code":316,"index":0,"message":"NO_ACTIVE_ORDER"},{"code":316,"index":1,"message":"NO_ACTIVE_ORDER"}]`),
		"private/advanced/cancel-order-list": testResult(`[{"code":40401,"index":0,"message":"NOT_FOUND"}]`),
	})
	got, err := ex.CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: "1"}, {OrderID: "2"}})
	require.NoError(t, err, "CancelBatchOrders must not error for orders neither method cancels")
	exp := &order.CancelBatchResponse{Status: map[string]string{"1": "316 NO_ACTIVE_ORDER; 40401 NOT_FOUND", "2": "316 NO_ACTIVE_ORDER; no result for the order"}}
	assert.Equal(t, exp, got, "CancelBatchOrders should report both refusals of an order neither method cancels")

	// An entry refused for the request rather than its order, which the advanced order methods would refuse too, is not
	// retried with them
	ex, received := newRoutesServerExchange(t, map[string]testRoute{
		"private/cancel-order-list": testResult(`[{"code":42901,"index":0,"message":"TOO_MANY_REQUESTS"},{"code":0,"index":1}]`),
	})
	got, err = ex.CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: "1"}, {OrderID: "2"}})
	require.NoError(t, err, "CancelBatchOrders must not error for an entry refused for the request")
	exp = &order.CancelBatchResponse{Status: map[string]string{"1": "42901 TOO_MANY_REQUESTS", "2": "PENDING_CANCEL"}}
	assert.Equal(t, exp, got, "CancelBatchOrders should report an entry refused for the request")
	assert.Len(t, received(), 1, "CancelBatchOrders should not retry an entry refused for the request with the advanced order methods")

	// A list whose request fails stops the list after it, and the outcomes of the list sent before it come with the error
	failed := func(string) (string, *APIError) { return "", &APIError{Code: 50001, Message: "INTERNAL_SERVER_ERROR"} }
	batch := []order.Cancel{cancels[0], cancels[1], cancels[11]}
	for _, tc := range []struct {
		name   string
		routes map[string]testRoute
		exp    map[string]string
	}{
		{"the list of orders failing stops the list of trigger orders", map[string]testRoute{"private/cancel-order-list": failed}, map[string]string{}},
		{"the list of trigger orders failing keeps the outcomes of the list of orders", map[string]testRoute{
			"private/cancel-order-list":          testResult(`[{"code":0,"index":0},{"code":316,"index":1,"message":"NO_ACTIVE_ORDER"}]`),
			"private/advanced/cancel-order-list": failed,
		}, map[string]string{"1": "PENDING_CANCEL", "2": "316 NO_ACTIVE_ORDER"}},
		{"the list of trigger orders failing keeps the outcome of each order the list of orders cancelled", map[string]testRoute{
			"private/cancel-order-list":          testResult(`[{"code":0,"index":0},{"code":0,"index":1}]`),
			"private/advanced/cancel-order-list": failed,
		}, map[string]string{"1": "PENDING_CANCEL", "2": "PENDING_CANCEL"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, _ := newRoutesServerExchange(t, tc.routes)
			outcomes, err := ex.CancelBatchOrders(t.Context(), batch)
			var apiErr *APIError
			require.ErrorAs(t, err, &apiErr, "CancelBatchOrders must return the error of a list whose request failed")
			require.NotNil(t, outcomes, "CancelBatchOrders must return the outcomes of the list sent before one failed")
			assert.Equal(t, tc.exp, outcomes.Status, "CancelBatchOrders should report only the outcomes of the list sent before the one that failed")
		})
	}

	t.Run("orders cancelled", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded trigger orders are not the account's, so Crypto.com would refuse to cancel them")
		}
		got, err := e.CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: "289991951579667814", Type: order.Stop}, {ClientOrderID: "my_tp_order", Type: order.TakeProfit}})
		require.NoError(t, err, "CancelBatchOrders must not error")
		exp := &order.CancelBatchResponse{Status: map[string]string{"289991951579667814": "PENDING_CANCEL", "my_tp_order": "PENDING_CANCEL"}}
		assert.Equal(t, exp, got, "CancelBatchOrders should report every order pending cancellation")
	})
	t.Run("orders Crypto.com does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex := e
		if mockTests {
			ex, _ = newRoutesServerExchange(t, map[string]testRoute{"private/cancel-order-list": answerCancelList(212, "INVALID_ORDERID"), "private/advanced/cancel-order-list": answerCancelList(40401, "NOT_FOUND")})
		}
		got, err := ex.CancelBatchOrders(t.Context(), []order.Cancel{{OrderID: "1"}, {OrderID: "2", Type: order.Stop}})
		require.NoError(t, err, "CancelBatchOrders must not error for orders Crypto.com refuses to cancel")
		require.Len(t, got.Status, 2, "CancelBatchOrders must report each order's outcome")
		assertStatusRefusedFor(t, got.Status["1"], []int64{212, 40401}, noActiveOrderCodes, "CancelBatchOrders")
		assertStatusRefusedFor(t, got.Status["2"], []int64{40401}, noActiveOrderCodes, "CancelBatchOrders of a trigger order")
	})
}

func TestCancelAllOrders(t *testing.T) {
	t.Parallel()
	_, err := e.CancelAllOrders(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrCancelOrderIsNil, "CancelAllOrders must refuse a nil cancel")
	_, err = e.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Options})
	require.ErrorIs(t, err, asset.ErrNotSupported, "CancelAllOrders must refuse an unsupported asset")
	ex, received := newRoutesServerExchange(t, map[string]testRoute{
		"private/get-open-orders": testResult(`{"data":[
			{"order_id":"1","order_type":"LIMIT","side":"BUY","status":"ACTIVE","instrument_name":"BTC_USD","exec_inst":[]},
			{"order_id":"2","order_type":"LIMIT","side":"BUY","status":"ACTIVE","instrument_name":"BTC_USD","exec_inst":["MARGIN_ORDER"]},
			{"order_id":"3","order_type":"LIMIT","side":"BUY","status":"ACTIVE","instrument_name":"BTCUSD-PERP"}]}`),
		"private/advanced/get-open-orders": testResult(`{"data":[
			{"order_id":"4","order_type":"LIMIT","side":"BUY","status":"ACTIVE","instrument_name":"BTC_USD","list_id":"9"},
			{"order_id":"5","order_type":"STOP_LOSS","side":"SELL","status":"ACTIVE","instrument_name":"BTC_USD","exec_inst":["MARGIN_ORDER"]}]}`),
		"private/cancel-order-list":          testResult(`[{"code":0,"index":0}]`),
		"private/advanced/cancel-order-list": testResult(`[{"code":0,"index":0}]`),
	})
	got, err := ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot})
	require.NoError(t, err, "CancelAllOrders must not error")
	assert.Equal(t, order.CancelAllResponse{Status: map[string]string{"1": "PENDING_CANCEL", "4": "PENDING_CANCEL"}}, got, "CancelAllOrders should cancel the asset's orders only")
	expRequests := []testRequest{
		{Method: "private/get-open-orders", Params: `{}`},
		{Method: "private/advanced/get-open-orders", Params: `{}`},
		{Method: "private/cancel-order-list", Params: `{"contingency_type":"LIST","order_list":[{"order_id":"1"}]}`},
		{Method: "private/advanced/cancel-order-list", Params: `{"order_list":[{"order_id":"4"}]}`},
	}
	assert.Equal(t, expRequests, received(), "CancelAllOrders should list the open orders and cancel the asset's by their IDs, an order list's leg with the advanced order methods")

	got, err = ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Futures, Pair: testFuturesPair})
	require.NoError(t, err, "CancelAllOrders must not error without orders to cancel")
	assert.Equal(t, order.CancelAllResponse{Status: map[string]string{}}, got, "CancelAllOrders should cancel nothing when the asset has no open orders")
	assert.Equal(t, testRequest{Method: "private/advanced/get-open-orders", Params: `{"instrument_name":"BTCUSD-261030"}`}, received()[5], "CancelAllOrders should list the pair's open orders")

	// A list whose request fails stops the lists after it, and the outcomes of those sent before it come with the error
	ex, _ = newRoutesServerExchange(t, map[string]testRoute{
		"private/get-open-orders":            testResult(`{"data":[{"order_id":"1","order_type":"LIMIT","side":"BUY","status":"ACTIVE","instrument_name":"BTC_USD","exec_inst":[]}]}`),
		"private/advanced/get-open-orders":   testResult(`{"data":[{"order_id":"4","order_type":"LIMIT","side":"BUY","status":"ACTIVE","instrument_name":"BTC_USD","list_id":"9"}]}`),
		"private/cancel-order-list":          testResult(`[{"code":0,"index":0}]`),
		"private/advanced/cancel-order-list": func(string) (string, *APIError) { return "", &APIError{Code: 50001, Message: "INTERNAL_SERVER_ERROR"} },
	})
	got, err = ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot})
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr, "CancelAllOrders must return the error of a list whose request failed")
	assert.Equal(t, order.CancelAllResponse{Status: map[string]string{"1": "PENDING_CANCEL"}}, got, "CancelAllOrders should return the outcomes of the lists sent before one failed")

	t.Run("cancels only the orders of the side, type and margin type given", func(t *testing.T) {
		t.Parallel()
		routes := map[string]testRoute{
			"private/get-open-orders": testResult(`{"data":[
				{"order_id":"1","order_type":"LIMIT","side":"BUY","status":"ACTIVE","instrument_name":"BTC_USD","exec_inst":[]},
				{"order_id":"2","order_type":"LIMIT","side":"SELL","status":"ACTIVE","instrument_name":"BTC_USD","exec_inst":[]},
				{"order_id":"3","order_type":"MARKET","side":"BUY","status":"ACTIVE","instrument_name":"BTC_USD","exec_inst":[]},
				{"order_id":"4","order_type":"MARKET","side":"SELL","status":"ACTIVE","instrument_name":"BTC_USD","exec_inst":[]},
				{"order_id":"5","order_type":"LIMIT","side":"BUY","status":"ACTIVE","instrument_name":"BTC_USD","exec_inst":["MARGIN_ORDER"]},
				{"order_id":"11","order_type":"LIMIT","side":"BUY","status":"ACTIVE","instrument_name":"BTCUSD-PERP","isolation_id":"19848526"},
				{"order_id":"12","order_type":"LIMIT","side":"SELL","status":"ACTIVE","instrument_name":"BTCUSD-PERP"},
				{"order_id":"13","order_type":"LIMIT","side":"BUY","status":"ACTIVE","instrument_name":"BTCUSD-PERP","isolation_id":"0"},
				{"order_id":"16","order_type":"LIMIT","side":"BUY","status":"ACTIVE","instrument_name":"BTCUSD-261030","isolation_id":"19848527"},
				{"order_id":"17","order_type":"LIMIT","side":"BUY","status":"ACTIVE","instrument_name":"BTCUSD-261030"}]}`),
			"private/advanced/get-open-orders": testResult(`{"data":[
				{"order_id":"6","order_type":"STOP_LOSS","side":"SELL","status":"ACTIVE","instrument_name":"BTC_USD"},
				{"order_id":"7","order_type":"STOP_LIMIT","side":"BUY","status":"ACTIVE","instrument_name":"BTC_USD"},
				{"order_id":"8","order_type":"TAKE_PROFIT","side":"SELL","status":"ACTIVE","instrument_name":"BTC_USD"},
				{"order_id":"9","order_type":"TAKE_PROFIT_LIMIT","side":"BUY","status":"ACTIVE","instrument_name":"BTC_USD"},
				{"order_id":"10","order_type":"LIMIT","side":"BUY","status":"ACTIVE","instrument_name":"BTC_USD","list_id":"9"},
				{"order_id":"14","order_type":"STOP_LOSS","side":"SELL","status":"ACTIVE","instrument_name":"BTCUSD-PERP","isolation_id":"19848526"},
				{"order_id":"15","order_type":"STOP_LOSS","side":"SELL","status":"ACTIVE","instrument_name":"BTCUSD-PERP"}]}`),
			"private/cancel-order-list":          acceptCancelList,
			"private/advanced/cancel-order-list": acceptCancelList,
		}
		buys, sells := []string{"1", "3", "7", "9", "10"}, []string{"2", "4", "6", "8"}
		spot := slices.Concat(buys, sells)
		for _, tc := range []struct {
			name   string
			cancel order.Cancel
			exp    []string
		}{
			{"every spot order", order.Cancel{AssetType: asset.Spot}, spot},
			{"spot orders of any side and type", order.Cancel{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType}, spot},
			{"spot orders without margin", order.Cancel{AssetType: asset.Spot, MarginType: margin.NoMargin}, spot},
			{"buys", order.Cancel{AssetType: asset.Spot, Side: order.Buy}, buys},
			{"bids", order.Cancel{AssetType: asset.Spot, Side: order.Bid}, buys},
			{"longs", order.Cancel{AssetType: asset.Spot, Side: order.Long}, buys},
			{"sells", order.Cancel{AssetType: asset.Spot, Side: order.Sell}, sells},
			{"asks", order.Cancel{AssetType: asset.Spot, Side: order.Ask}, sells},
			{"shorts", order.Cancel{AssetType: asset.Spot, Side: order.Short}, sells},
			{"limit orders", order.Cancel{AssetType: asset.Spot, Type: order.Limit}, []string{"1", "2", "10"}},
			{"buy limit orders", order.Cancel{AssetType: asset.Spot, Side: order.Buy, Type: order.Limit}, []string{"1", "10"}},
			{"market orders", order.Cancel{AssetType: asset.Spot, Type: order.Market}, []string{"3", "4"}},
			{"stops", order.Cancel{AssetType: asset.Spot, Type: order.Stop}, []string{"6"}},
			{"stop market orders", order.Cancel{AssetType: asset.Spot, Type: order.StopMarket}, []string{"6"}},
			{"stop limit orders", order.Cancel{AssetType: asset.Spot, Type: order.StopLimit}, []string{"7"}},
			{"take profits", order.Cancel{AssetType: asset.Spot, Type: order.TakeProfit}, []string{"8"}},
			{"take profit market orders", order.Cancel{AssetType: asset.Spot, Type: order.TakeProfitMarket}, []string{"8"}},
			{"take profit limit orders", order.Cancel{AssetType: asset.Spot, Type: order.TakeProfitLimit}, []string{"9"}},
			{"sell take profits", order.Cancel{AssetType: asset.Spot, Side: order.Sell, Type: order.TakeProfit}, []string{"8"}},
			{"buy stops, of which there are none", order.Cancel{AssetType: asset.Spot, Side: order.Buy, Type: order.Stop}, nil},
			{"margin orders on cross margin", order.Cancel{AssetType: asset.Margin, MarginType: margin.Multi}, []string{"5"}},
			{"margin sells, of which there are none", order.Cancel{AssetType: asset.Margin, Side: order.Sell}, nil},
			{"every perpetual order", order.Cancel{AssetType: asset.PerpetualSwap}, []string{"11", "12", "13", "14", "15"}},
			{"perpetual orders on isolated margin", order.Cancel{AssetType: asset.PerpetualSwap, MarginType: margin.Isolated}, []string{"11", "14"}},
			{"perpetual orders on cross margin", order.Cancel{AssetType: asset.PerpetualSwap, MarginType: margin.Multi}, []string{"12", "13", "15"}},
			{"perpetual buys on cross margin", order.Cancel{AssetType: asset.PerpetualSwap, Side: order.Buy, MarginType: margin.Multi}, []string{"13"}},
			{"every futures order", order.Cancel{AssetType: asset.Futures}, []string{"16", "17"}},
			{"futures orders on isolated margin", order.Cancel{AssetType: asset.Futures, MarginType: margin.Isolated}, []string{"16"}},
			{"futures orders on cross margin", order.Cancel{AssetType: asset.Futures, MarginType: margin.Multi}, []string{"17"}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				selectEx, selectRequests := newRoutesServerExchange(t, routes)
				outcomes, err := selectEx.CancelAllOrders(t.Context(), &tc.cancel)
				require.NoErrorf(t, err, "CancelAllOrders must not error cancelling %s", tc.name)
				exp := make(map[string]string, len(tc.exp))
				for _, id := range tc.exp {
					exp[id] = order.PendingCancel.String()
				}
				assert.Equalf(t, order.CancelAllResponse{Status: exp}, outcomes, "CancelAllOrders should cancel %s only", tc.name)
				var sent []string
				for _, r := range selectRequests() {
					if !strings.HasSuffix(r.Method, "cancel-order-list") {
						continue
					}
					var list cancelOrderListParams
					require.NoError(t, json.Unmarshal([]byte(r.Params), &list), "a cancel list's params must decode")
					for _, entry := range list.OrderList {
						sent = append(sent, entry.OrderID)
					}
				}
				assert.ElementsMatchf(t, tc.exp, sent, "CancelAllOrders should send cancellations of %s only", tc.name)
			})
		}
	})

	t.Run("refuses a side, type, margin type or time in force it cannot select orders by, before any request", func(t *testing.T) {
		t.Parallel()
		refuser, refused := newRoutesServerExchange(t, nil)
		selectableSides := []order.Side{order.Buy, order.Bid, order.Long, order.Sell, order.Ask, order.Short, order.AnySide}
		for side := order.Side(1); side != 0; side <<= 1 {
			if slices.Contains(selectableSides, side) {
				continue
			}
			_, err := refuser.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot, Side: side})
			assert.ErrorIsf(t, err, order.ErrSideIsInvalid, "CancelAllOrders should refuse side %s", side)
		}
		_, err := refuser.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot, Side: order.Buy | order.Sell})
		assert.ErrorIs(t, err, order.ErrSideIsInvalid, "CancelAllOrders should refuse sides both buy and sell")
		selectableTypes := []order.Type{order.Limit, order.Market, order.Stop, order.TakeProfit, order.AnyType}
		for orderType := order.Type(1); orderType != 0; orderType <<= 1 {
			if slices.Contains(selectableTypes, orderType) {
				continue
			}
			_, err := refuser.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot, Type: orderType})
			assert.ErrorIsf(t, err, order.ErrUnsupportedOrderType, "CancelAllOrders should refuse order type %s", orderType)
		}
		_, err = refuser.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot, Type: order.TrailingStopLimit})
		assert.ErrorIs(t, err, order.ErrUnsupportedOrderType, "CancelAllOrders should refuse trailing stop limit orders")
		takes := map[asset.Item][]margin.Type{
			asset.Spot:          {margin.Unset, margin.NoMargin},
			asset.Margin:        {margin.Unset, margin.Multi},
			asset.PerpetualSwap: {margin.Unset, margin.Multi, margin.Isolated},
			asset.Futures:       {margin.Unset, margin.Multi, margin.Isolated},
		}
		for a, taken := range takes {
			for mt := margin.Type(0); ; mt++ {
				if !slices.Contains(taken, mt) {
					_, err := refuser.CancelAllOrders(t.Context(), &order.Cancel{AssetType: a, MarginType: mt})
					assert.ErrorIsf(t, err, margin.ErrMarginTypeUnsupported, "CancelAllOrders should refuse %s orders on margin type %d", a, mt)
				}
				if mt == math.MaxUint8 {
					break
				}
			}
		}
		for tif := order.TimeInForce(1); tif != 0; tif <<= 1 {
			_, err := refuser.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot, TimeInForce: tif})
			assert.ErrorIsf(t, err, errTimeInForceNotSelectable, "CancelAllOrders should refuse time in force %s", tif)
		}
		assert.Empty(t, refused(), "CancelAllOrders should send no request for a selection it refuses")
	})

	t.Run("crawls more open orders than a list takes in lists of 10", func(t *testing.T) {
		t.Parallel()
		open := make([]string, 11)
		exp := make(map[string]string, 11)
		for i := range open {
			id := strconv.Itoa(i + 1)
			open[i] = `{"order_id":"` + id + `","order_type":"LIMIT","side":"BUY","status":"ACTIVE","instrument_name":"BTC_USD","exec_inst":[]}`
			exp[id] = "PENDING_CANCEL"
		}
		crawlEx, crawlRequests := newRoutesServerExchange(t, map[string]testRoute{
			"private/get-open-orders":          testResult(`{"data":[` + strings.Join(open, ",") + `]}`),
			"private/advanced/get-open-orders": testResult(`{"data":[]}`),
			"private/cancel-order-list":        acceptCancelList,
		})
		outcomes, err := crawlEx.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot})
		require.NoError(t, err, "CancelAllOrders must not error for more open orders than a list takes")
		assert.Equal(t, order.CancelAllResponse{Status: exp}, outcomes, "CancelAllOrders should cancel every open order")
		listed := make([]string, 10)
		for i := range listed {
			listed[i] = `{"order_id":"` + strconv.Itoa(i+1) + `"}`
		}
		assertJSONRequests(t, []testRequest{
			{Method: "private/get-open-orders", Params: `{}`},
			{Method: "private/advanced/get-open-orders", Params: `{}`},
			{Method: "private/cancel-order-list", Params: `{"contingency_type":"LIST","order_list":[` + strings.Join(listed, ",") + `]}`},
			{Method: "private/cancel-order-list", Params: `{"contingency_type":"LIST","order_list":[{"order_id":"11"}]}`},
		}, crawlRequests())
	})

	t.Run("an order refused in an earlier list is cancelled with the advanced order methods after every list", func(t *testing.T) {
		t.Parallel()
		open := make([]string, 11)
		for i := range open {
			open[i] = `{"order_id":"` + strconv.Itoa(i+1) + `","order_type":"LIMIT","side":"BUY","status":"ACTIVE","instrument_name":"BTC_USD","exec_inst":[]}`
		}
		retryEx, retryRequests := newRoutesServerExchange(t, map[string]testRoute{
			"private/get-open-orders":          testResult(`{"data":[` + strings.Join(open, ",") + `]}`),
			"private/advanced/get-open-orders": testResult(`{"data":[{"order_id":"21","order_type":"STOP_LOSS","side":"SELL","status":"ACTIVE","instrument_name":"BTC_USD"}]}`),
			"private/cancel-order-list": func(params string) (string, *APIError) {
				if strings.Contains(params, `"order_id":"11"`) {
					return acceptCancelList(params)
				}
				// The second order is refused, as an order list's leg is, and the answer leaves out the tenth
				return `[{"code":0,"index":0},{"code":0,"index":2},{"code":316,"index":1,"message":"NO_ACTIVE_ORDER"},{"code":0,"index":3},{"code":0,"index":4},{"code":0,"index":5},{"code":0,"index":6},{"code":0,"index":7},{"code":0,"index":8}]`, nil
			},
			"private/advanced/cancel-order-list": acceptCancelList,
		})
		outcomes, err := retryEx.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot})
		require.NoError(t, err, "CancelAllOrders must not error")
		exp := map[string]string{"10": "no result for the order"}
		for _, id := range []string{"1", "2", "3", "4", "5", "6", "7", "8", "9", "11", "21"} {
			exp[id] = order.PendingCancel.String()
		}
		assert.Equal(t, order.CancelAllResponse{Status: exp}, outcomes, "CancelAllOrders should report each order's outcome, the refused order's from the advanced order methods")
		listed := make([]string, 10)
		for i := range listed {
			listed[i] = `{"order_id":"` + strconv.Itoa(i+1) + `"}`
		}
		assertJSONRequests(t, []testRequest{
			{Method: "private/get-open-orders", Params: `{}`},
			{Method: "private/advanced/get-open-orders", Params: `{}`},
			{Method: "private/cancel-order-list", Params: `{"contingency_type":"LIST","order_list":[` + strings.Join(listed, ",") + `]}`},
			{Method: "private/cancel-order-list", Params: `{"contingency_type":"LIST","order_list":[{"order_id":"11"}]}`},
			{Method: "private/advanced/cancel-order-list", Params: `{"order_list":[{"order_id":"21"},{"order_id":"2"}]}`},
		}, retryRequests())
	})

	t.Run("the advanced order methods' list failing keeps the outcome of each order cancelled before it", func(t *testing.T) {
		t.Parallel()
		failEx, _ := newRoutesServerExchange(t, map[string]testRoute{
			"private/get-open-orders": testResult(`{"data":[
				{"order_id":"1","order_type":"LIMIT","side":"BUY","status":"ACTIVE","instrument_name":"BTC_USD","exec_inst":[]},
				{"order_id":"2","order_type":"LIMIT","side":"SELL","status":"ACTIVE","instrument_name":"BTC_USD","exec_inst":[]}]}`),
			"private/advanced/get-open-orders":   testResult(`{"data":[{"order_id":"4","order_type":"STOP_LOSS","side":"SELL","status":"ACTIVE","instrument_name":"BTC_USD"}]}`),
			"private/cancel-order-list":          acceptCancelList,
			"private/advanced/cancel-order-list": func(string) (string, *APIError) { return "", &APIError{Code: 50001, Message: "INTERNAL_SERVER_ERROR"} },
		})
		outcomes, err := failEx.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.Spot})
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "CancelAllOrders must return the error of the list whose request failed")
		assert.Equal(t, order.CancelAllResponse{Status: map[string]string{"1": "PENDING_CANCEL", "2": "PENDING_CANCEL"}}, outcomes, "CancelAllOrders should return the outcome of each order cancelled before a list failed")
	})

	// An instrument the other tests place no orders on, so that cancelling its orders live leaves theirs
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ex = e
	if mockTests {
		ex, received = newRoutesServerExchange(t, map[string]testRoute{
			"private/get-open-orders":          testResult(`{"data":[{"order_id":"6","order_type":"LIMIT","side":"BUY","status":"ACTIVE","instrument_name":"ETHUSD-PERP","exec_inst":["POST_ONLY"]}]}`),
			"private/advanced/get-open-orders": testResult(`{"data":[]}`),
			"private/cancel-order-list":        testResult(`[{"code":0,"index":0}]`),
		})
	}
	got, err = ex.CancelAllOrders(t.Context(), &order.Cancel{AssetType: asset.PerpetualSwap, Pair: perpETHUSD})
	require.NoError(t, err, "CancelAllOrders must not error for a perpetual's orders")
	if !mockTests {
		for orderID, status := range got.Status {
			assert.Equalf(t, "PENDING_CANCEL", status, "CancelAllOrders should cancel order %s", orderID)
		}
		return
	}
	assert.Equal(t, order.CancelAllResponse{Status: map[string]string{"6": "PENDING_CANCEL"}}, got, "CancelAllOrders should cancel the perpetual's open orders")
	expRequests = []testRequest{
		{Method: "private/get-open-orders", Params: `{"instrument_name":"ETHUSD-PERP"}`},
		{Method: "private/advanced/get-open-orders", Params: `{"instrument_name":"ETHUSD-PERP"}`},
		{Method: "private/cancel-order-list", Params: `{"contingency_type":"LIST","order_list":[{"order_id":"6"}]}`},
	}
	assert.Equal(t, expRequests, received(), "CancelAllOrders should list the perpetual's open orders and cancel them by their IDs")
}

func TestCancelAllSelection(t *testing.T) {
	t.Parallel()
	open := map[string]*OrderResponse{
		"spot buy limit":          {OrderType: OrderTypeLimit, Side: SideBuy, InstrumentName: "BTC_USD"},
		"spot sell stop":          {OrderType: OrderTypeStopLoss, Side: SideSell, InstrumentName: "BTC_USD"},
		"margin buy limit":        {OrderType: OrderTypeLimit, Side: SideBuy, InstrumentName: "BTC_USD", ExecutionInstructions: []string{ExecutionInstructionMarginOrder}},
		"isolated perpetual buy":  {OrderType: OrderTypeLimit, Side: SideBuy, InstrumentName: "BTCUSD-PERP", IsolationID: "19848526"},
		"cross perpetual sell":    {OrderType: OrderTypeLimit, Side: SideSell, InstrumentName: "BTCUSD-PERP", IsolationID: "0"},
		"cross perpetual buy":     {OrderType: OrderTypeLimit, Side: SideBuy, InstrumentName: "BTCUSD-PERP"},
		"isolated perpetual stop": {OrderType: OrderTypeStopLoss, Side: SideSell, InstrumentName: "BTCUSD-PERP", IsolationID: "19848526"},
	}
	for _, tc := range []struct {
		name   string
		cancel order.Cancel
		exp    []string
	}{
		{"every spot order", order.Cancel{AssetType: asset.Spot}, []string{"spot buy limit", "spot sell stop"}},
		{"spot bids", order.Cancel{AssetType: asset.Spot, Side: order.Bid}, []string{"spot buy limit"}},
		{"spot stop market orders", order.Cancel{AssetType: asset.Spot, Type: order.StopMarket}, []string{"spot sell stop"}},
		{"spot sell limit orders, of which there are none", order.Cancel{AssetType: asset.Spot, Side: order.Sell, Type: order.Limit}, nil},
		{"spot stop market orders of any side", order.Cancel{AssetType: asset.Spot, Side: order.AnySide, Type: order.StopMarket}, []string{"spot sell stop"}},
		{"spot buys of any type", order.Cancel{AssetType: asset.Spot, Side: order.Buy, Type: order.AnyType}, []string{"spot buy limit"}},
		{"margin orders on cross margin", order.Cancel{AssetType: asset.Margin, MarginType: margin.Multi}, []string{"margin buy limit"}},
		{"perpetual orders on isolated margin", order.Cancel{AssetType: asset.PerpetualSwap, MarginType: margin.Isolated}, []string{"isolated perpetual buy", "isolated perpetual stop"}},
		{"perpetual stop market orders", order.Cancel{AssetType: asset.PerpetualSwap, Type: order.StopMarket}, []string{"isolated perpetual stop"}},
		{"perpetual orders on cross margin", order.Cancel{AssetType: asset.PerpetualSwap, MarginType: margin.Multi}, []string{"cross perpetual sell", "cross perpetual buy"}},
		{"perpetual shorts on cross margin", order.Cancel{AssetType: asset.PerpetualSwap, Side: order.Short, MarginType: margin.Multi}, []string{"cross perpetual sell"}},
	} {
		t.Run("selects "+tc.name, func(t *testing.T) {
			t.Parallel()
			selected, err := cancelAllSelection(&tc.cancel)
			require.NoErrorf(t, err, "cancelAllSelection must not error selecting %s", tc.name)
			var got []string
			for name, r := range open {
				if selected(r) {
					got = append(got, name)
				}
			}
			assert.ElementsMatchf(t, tc.exp, got, "cancelAllSelection should select %s only", tc.name)
		})
	}
	for _, tc := range []struct {
		name   string
		cancel order.Cancel
		err    error
	}{
		{"a side it cannot name", order.Cancel{AssetType: asset.Spot, Side: order.ClosePosition}, order.ErrSideIsInvalid},
		{"a type it cannot name", order.Cancel{AssetType: asset.Spot, Type: order.TrailingStop}, order.ErrUnsupportedOrderType},
		{"a margin type spot orders cannot trade on", order.Cancel{AssetType: asset.Spot, MarginType: margin.Multi}, margin.ErrMarginTypeUnsupported},
		{"a time in force", order.Cancel{AssetType: asset.Spot, TimeInForce: order.GoodTillCancel}, errTimeInForceNotSelectable},
		{"a combined time in force", order.Cancel{AssetType: asset.Spot, TimeInForce: order.GoodTillCancel | order.PostOnly}, errTimeInForceNotSelectable},
	} {
		t.Run("refuses "+tc.name, func(t *testing.T) {
			t.Parallel()
			selected, err := cancelAllSelection(&tc.cancel)
			assert.ErrorIsf(t, err, tc.err, "cancelAllSelection should refuse %s", tc.name)
			assert.Nilf(t, selected, "cancelAllSelection should return no selection for %s", tc.name)
		})
	}
}

func TestListCancelStatus(t *testing.T) {
	t.Parallel()
	t.Run("an acknowledgement leaves cancellation pending", func(t *testing.T) {
		t.Parallel()
		status := make(map[string]string)
		refused := listCancelStatus([]orderCancel{{OrderID: "1"}}, []OrderListEntryResponse{{Index: 0, Code: 0}}, status)
		assert.Empty(t, refused, "an acknowledged cancellation should not be refused")
		assert.Equal(t, order.PendingCancel.String(), status["1"], "the order should be pending cancellation")
	})
	status := make(map[string]string)
	refused := listCancelStatus([]orderCancel{{OrderID: "1"}, {ClientOrderID: "c"}, {OrderID: "3"}}, []OrderListEntryResponse{{Index: 1}, {Index: -1}, {Index: 3}, {Index: 2, Code: 316, Message: "NO_ACTIVE_ORDER"}}, status)
	assert.Equal(t, map[string]string{"1": "no result for the order", "c": "PENDING_CANCEL", "3": "316 NO_ACTIVE_ORDER"}, status, "listCancelStatus should key an order by its client order ID without an order ID, and leave out entries out of range")
	assert.Equal(t, []int{2}, refused, "listCancelStatus should return the indexes of the orders Crypto.com refused to cancel")

	// Entries refused for the request rather than their orders are reported, and left out of the orders refused
	for _, code := range []int64{codeUnauthorised, codeInvalidNonce, codeIPIllegal, codeUserTierInvalid, codeRequestTimeout, codeTooManyRequests, codeInternalError} {
		t.Run(strconv.FormatInt(code, 10), func(t *testing.T) {
			t.Parallel()
			status := make(map[string]string)
			refused := listCancelStatus([]orderCancel{{OrderID: "1"}, {OrderID: "2"}}, []OrderListEntryResponse{{Index: 0, Code: Integer(code), Message: "REFUSED"}, {Index: 1, Code: 316, Message: "NO_ACTIVE_ORDER"}}, status)
			assert.Equalf(t, map[string]string{"1": strconv.FormatInt(code, 10) + " REFUSED", "2": "316 NO_ACTIVE_ORDER"}, status, "listCancelStatus should report an entry refused with code %d", code)
			assert.Equalf(t, []int{1}, refused, "listCancelStatus should leave out an entry refused with code %d for the request", code)
		})
	}

	accepted := OrderListEntryResponse{Index: 0}
	noActiveOrder := OrderListEntryResponse{Index: 0, Code: 316, Message: "NO_ACTIVE_ORDER"}
	for _, tc := range []struct {
		name    string
		entries []OrderListEntryResponse
	}{
		{"an acceptance, then a refusal", []OrderListEntryResponse{accepted, noActiveOrder}},
		{"a refusal, then an acceptance", []OrderListEntryResponse{noActiveOrder, accepted}},
		{"an acceptance, a refusal and the acceptance again", []OrderListEntryResponse{accepted, noActiveOrder, accepted}},
		{"refusals with different codes", []OrderListEntryResponse{noActiveOrder, {Index: 0, Code: 40401, Message: "NOT_FOUND"}}},
	} {
		t.Run("entries naming an order differently: "+tc.name, func(t *testing.T) {
			t.Parallel()
			status := make(map[string]string)
			entries := append(slices.Clone(tc.entries), OrderListEntryResponse{Index: 1, Code: 316, Message: "NO_ACTIVE_ORDER"}, OrderListEntryResponse{Index: 1, Code: 316, Message: "NO_ACTIVE_ORDER"})
			refused := listCancelStatus([]orderCancel{{OrderID: "1"}, {OrderID: "2"}}, entries, status)
			assert.Equal(t, map[string]string{"1": "conflicting results for the order", "2": "316 NO_ACTIVE_ORDER"}, status, "listCancelStatus should report entries naming an order differently as conflicting, and take identical entries as one")
			assert.Equal(t, []int{1}, refused, "listCancelStatus should not retry an order whose entries conflict")
		})
	}
}

func TestGetOrderInfo(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrderInfo(t.Context(), "", currency.EMPTYPAIR, asset.Spot)
	require.ErrorIs(t, err, order.ErrOrderIDNotSet, "GetOrderInfo must refuse an empty order ID")
	_, err = e.GetOrderInfo(t.Context(), "1", currency.EMPTYPAIR, asset.Options)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetOrderInfo must refuse an unsupported asset")
	t.Run("an order of the trading methods", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		if e.HTTPRecording {
			t.Skip("the recorded order is not the account's, so a recording cannot look it up")
		}
		orderID := "6530219466236720403"
		if !mockTests {
			// liveTestOrderID is the order ID of a BTCUSD-PERP limit order of the account's, other than a leg of an OCO,
			// OTO or OTOCO; please supply your own for live testing
			liveTestOrderID := ""
			if liveTestOrderID == "" {
				t.Skip("liveTestOrderID names no order of the account's to look up")
			}
			orderID = liveTestOrderID
		}
		got, err := e.GetOrderInfo(t.Context(), orderID, testPerpetualPair, asset.PerpetualSwap)
		require.NoError(t, err, "GetOrderInfo must not error")
		if mockTests {
			exp := &order.Detail{
				TimeInForce:        order.GoodTillCancel,
				Price:              50000,
				Amount:             0.01,
				RemainingAmount:    0.01,
				CostAsset:          currency.USD,
				FeeAsset:           currency.USD,
				Exchange:           e.Name,
				OrderID:            "6530219466236720403",
				ClientOrderID:      "1613571154900",
				AccountID:          "52e7c00f-1324-5a6a-bf6e-de445bde21a5",
				Type:               order.Limit,
				Side:               order.Buy,
				Status:             order.Cancelled,
				AssetType:          asset.PerpetualSwap,
				Date:               time.Unix(0, 1613575617173123456),
				CloseTime:          time.UnixMilli(1613575617209),
				LastUpdated:        time.UnixMilli(1613575617209),
				Pair:               testPerpetualPair,
				MarginType:         margin.Multi,
				SettlementCurrency: currency.USD,
			}
			assert.Equal(t, exp, got, "GetOrderInfo should return every field of the order")
		} else {
			exp := &order.Detail{Exchange: e.Name, OrderID: orderID, Type: order.Limit, Pair: testPerpetualPair, AssetType: asset.PerpetualSwap}
			assert.Equal(t, exp, &order.Detail{Exchange: got.Exchange, OrderID: got.OrderID, Type: got.Type, Pair: got.Pair, AssetType: got.AssetType}, "GetOrderInfo should return the limit order asked for")
			assert.NotEqual(t, order.UnknownSide, got.Side, "GetOrderInfo should return the order's side")
			assert.NotEqual(t, order.UnknownStatus, got.Status, "GetOrderInfo should return the order's status")
			assert.Positive(t, got.Price, "GetOrderInfo should return the order's limit price")
			assert.Positive(t, got.Amount, "GetOrderInfo should return the order's amount")
			assert.False(t, got.Date.IsZero(), "GetOrderInfo should return the order's creation time")
		}
		_, err = e.GetOrderInfo(t.Context(), orderID, testSpotPair, asset.Spot)
		assert.ErrorIs(t, err, errOrderAssetMismatch, "GetOrderInfo should refuse an order of another asset")
	})

	ex, _ := newRoutesServerExchange(t, map[string]testRoute{
		"private/get-order-detail":          func(string) (string, *APIError) { return "", &APIError{Code: 40401, Message: "NOT_FOUND"} },
		"private/advanced/get-order-detail": testResult(`{"order_id":"5755600460443890102","order_type":"STOP_LOSS","side":"SELL","quantity":"0.0100","ref_price":"74000.00","status":"ACTIVE","instrument_name":"BTC_USD","exec_inst":["MARGIN_ORDER"]}`),
	})
	got, err := ex.GetOrderInfo(t.Context(), "5755600460443890102", currency.EMPTYPAIR, asset.Margin)
	require.NoError(t, err, "GetOrderInfo must not error for a trigger order")
	exp := &order.Detail{Amount: 0.01, TriggerPrice: 74000, RemainingAmount: 0.01, CostAsset: currency.USD, Exchange: ex.Name, OrderID: "5755600460443890102", Type: order.StopMarket, Side: order.Sell, Status: order.Active, AssetType: asset.Margin, Pair: testSpotPair, MarginType: margin.Multi}
	assert.Equal(t, exp, got, "GetOrderInfo should look an order the trading methods do not know up among the advanced orders")

	_, err = newUnavailableServerExchange(t).GetOrderInfo(t.Context(), "1", currency.EMPTYPAIR, asset.Spot)
	assert.ErrorIs(t, err, request.ErrBadStatus, "GetOrderInfo should return a failed request's error without falling back")
}

// testOpenOrdersRoutes answer the open order requests of the order tests: two BTCUSD-PERP orders, one on an isolated
// position, a margin order, and an OTO list's limit leg and stop loss
var testOpenOrdersRoutes = map[string]testRoute{
	"private/get-open-orders": testResult(`{"data":[
		{"order_id":"6530219466236720401","client_oid":"c5f682ed-7108-4f1c-b755-972fcdca0f02","order_type":"LIMIT","time_in_force":"GOOD_TILL_CANCEL","side":"BUY","exec_inst":["POST_ONLY"],"quantity":"0.0001","limit_price":"50000.5","order_value":"5.000050","avg_price":"0.0","cumulative_quantity":"0.0000","status":"ACTIVE","instrument_name":"BTCUSD-PERP","fee_instrument_name":"USD","create_time":"1792890506012","create_time_ns":"1792890506012345678","update_time":"1792890506012"},
		{"order_id":"6530219466236720402","order_type":"LIMIT","side":"BUY","exec_inst":["ISOLATED_MARGIN"],"quantity":"0.0100","limit_price":"50000.0","status":"ACTIVE","instrument_name":"BTCUSD-PERP","isolation_id":"6530219466236720402","leverage":10,"create_time":"1792890500001","update_time":"1792890500001"},
		{"order_id":"6530219466236720405","order_type":"LIMIT","side":"SELL","exec_inst":["MARGIN_ORDER"],"quantity":"0.0100","limit_price":"95000.0","status":"ACTIVE","instrument_name":"BTC_USD","create_time":"1792890500002","update_time":"1792890500002"}]}`),
	"private/advanced/get-open-orders": testResult(`{"data":[
		{"order_id":"5755600460443890101","order_type":"LIMIT","side":"BUY","quantity":"0.0100","limit_price":"78000.0","status":"ACTIVE","instrument_name":"BTC_USD","list_id":"6498090546073120187","contingency_type":"SPOT_ATTACH","create_time":"1792836351902","update_time":"1792836351902"},
		{"order_id":"5755600460443890102","order_type":"STOP_LOSS","side":"SELL","quantity":"0.0100","ref_price":"74000.00","status":"ACTIVE","instrument_name":"BTC_USD","list_id":"6498090546073120187","contingency_type":"SPOT_ATTACH","create_time":"1792836351902","update_time":"1792836351902"}]}`),
}

func TestGetActiveOrders(t *testing.T) { //nolint:tparallel // the assets share one exchange in order, before its requests are checked
	t.Parallel()
	_, err := e.GetActiveOrders(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrGetOrdersRequestIsNil, "GetActiveOrders must refuse a nil request")
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	ex := e
	var received func() []testRequest
	if mockTests {
		ex, received = newRoutesServerExchange(t, testOpenOrdersRoutes)
	}
	// The assets share ex in order, before the calls below, whose last requests are checked
	for _, a := range ex.GetAssetTypes(false) {
		t.Run(a.String(), func(t *testing.T) {
			_, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: a, Side: order.AnySide, Type: order.AnyType})
			require.NoErrorf(t, err, "GetActiveOrders must not error for %s", a)
		})
	}
	if !mockTests {
		return
	}
	got, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType})
	require.NoError(t, err, "GetActiveOrders must not error for spot")
	exp := order.FilteredOrders{
		{Price: 78000, Amount: 0.01, RemainingAmount: 0.01, CostAsset: currency.USD, Exchange: ex.Name, OrderID: "5755600460443890101", Type: order.Limit, Side: order.Buy, Status: order.Active, AssetType: asset.Spot, Date: time.UnixMilli(1792836351902), LastUpdated: time.UnixMilli(1792836351902), Pair: testSpotPair},
		{TriggerPrice: 74000, Amount: 0.01, RemainingAmount: 0.01, CostAsset: currency.USD, Exchange: ex.Name, OrderID: "5755600460443890102", Type: order.StopMarket, Side: order.Sell, Status: order.Active, AssetType: asset.Spot, Date: time.UnixMilli(1792836351902), LastUpdated: time.UnixMilli(1792836351902), Pair: testSpotPair},
	}
	assert.Equal(t, exp, got, "GetActiveOrders should return the spot orders, those the advanced order methods hold included")
	got, err = ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.Sell, Type: order.AnyType})
	require.NoError(t, err, "GetActiveOrders must not error for a side")
	assert.Equal(t, exp[1:], got, "GetActiveOrders should return only the orders of the side requested")
	for _, orderType := range []order.Type{order.Stop, order.StopMarket} {
		t.Run("by type "+orderType.String(), func(t *testing.T) {
			orders, err := ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: orderType})
			require.NoError(t, err, "GetActiveOrders must not error for a type")
			assert.Equal(t, exp[1:], orders, "GetActiveOrders should return only the orders of the type requested")
		})
	}
	got, err = ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{spotETHUSD, currency.NewPairWithDelimiter("CRO", "USD", currency.UnderscoreDelimiter)}, Side: order.AnySide, Type: order.AnyType})
	require.NoError(t, err, "GetActiveOrders must not error for pairs")
	assert.Empty(t, got, "GetActiveOrders should return only the orders of the pairs requested")

	got, err = ex.GetActiveOrders(t.Context(), &order.MultiOrderRequest{AssetType: asset.PerpetualSwap, Pairs: currency.Pairs{testPerpetualPair}, Side: order.Buy, Type: order.Limit})
	require.NoError(t, err, "GetActiveOrders must not error for a pair")
	exp = order.FilteredOrders{
		{TimeInForce: order.GoodTillCancel | order.PostOnly, Price: 50000.5, Amount: 0.0001, RemainingAmount: 0.0001, CostAsset: currency.USD, FeeAsset: currency.USD, Exchange: ex.Name, OrderID: "6530219466236720401", ClientOrderID: tradingTestOrderClientOrderID, Type: order.Limit, Side: order.Buy, Status: order.Active, AssetType: asset.PerpetualSwap, Date: time.Unix(0, 1792890506012345678), LastUpdated: time.UnixMilli(1792890506012), Pair: testPerpetualPair, MarginType: margin.Multi, SettlementCurrency: currency.USD},
		{Leverage: 10, Price: 50000, Amount: 0.01, RemainingAmount: 0.01, CostAsset: currency.USD, Exchange: ex.Name, OrderID: "6530219466236720402", Type: order.Limit, Side: order.Buy, Status: order.Active, AssetType: asset.PerpetualSwap, Date: time.UnixMilli(1792890500001), LastUpdated: time.UnixMilli(1792890500001), Pair: testPerpetualPair, MarginType: margin.Isolated, SettlementCurrency: currency.USD},
	}
	assert.Equal(t, exp, got, "GetActiveOrders should return the pair's orders")
	requests := received()
	assert.Equal(t, []testRequest{
		{Method: "private/get-open-orders", Params: `{"instrument_name":"BTCUSD-PERP"}`},
		{Method: "private/advanced/get-open-orders", Params: `{"instrument_name":"BTCUSD-PERP"}`},
	}, requests[len(requests)-2:], "GetActiveOrders should request the one pair's orders")
}

func TestGetOrderHistory(t *testing.T) {
	t.Parallel()
	_, err := e.GetOrderHistory(t.Context(), nil)
	require.ErrorIs(t, err, order.ErrGetOrdersRequestIsNil, "GetOrderHistory must refuse a nil request")
	_, err = e.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType, StartTime: testWindowStart, EndTime: testWindowStart.Add(-time.Hour)})
	require.ErrorIs(t, err, common.ErrStartAfterEnd, "GetOrderHistory must refuse a start after the end")
	ns := func(t time.Time) string { return `"` + strconv.FormatInt(t.UnixNano(), 10) + `"` }
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex := e
		var received func() []testRequest
		if mockTests {
			ex, received = newRoutesServerExchange(t, map[string]testRoute{
				"private/get-order-history": testResult(`{"data":[
					{"order_id":"18342500","client_oid":"1613571154800","order_type":"LIMIT","side":"BUY","quantity":"0.0500","limit_price":"51283.0","avg_price":"51278.5","cumulative_quantity":"0.0500","cumulative_value":"2563.925","cumulative_fee":"1.0256","status":"FILLED","instrument_name":"BTC_USD","exec_inst":["MARGIN_ORDER"],"fee_instrument_name":"USD","create_time":"1792634400000","update_time":"1792634400100"},
					{"order_id":"18342311","order_type":"MARKET","side":"BUY","order_value":"25","quantity":"0","cumulative_quantity":"0.0003","cumulative_value":"24.99","status":"FILLED","instrument_name":"BTC_USD","create_time":"1792630800000","update_time":"1792630800001"}]}`),
				"private/advanced/get-order-history": testResult(`{"data":[]}`),
			})
		}
		start := testWindowStart.Add(-2 * privateHistoryWindow)
		end := start.Add(36 * time.Hour)
		got, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType, StartTime: start, EndTime: end})
		require.NoError(t, err, "GetOrderHistory must not error")
		if !mockTests {
			return
		}
		exp := order.FilteredOrders{{
			Amount:          0,
			QuoteAmount:     25,
			ExecutedAmount:  0.0003,
			Cost:            24.99,
			CostAsset:       currency.USD,
			Exchange:        ex.Name,
			OrderID:         "18342311",
			Type:            order.Market,
			Side:            order.Buy,
			Status:          order.Filled,
			AssetType:       asset.Spot,
			Date:            time.UnixMilli(1792630800000),
			CloseTime:       time.UnixMilli(1792630800001),
			LastUpdated:     time.UnixMilli(1792630800001),
			Pair:            testSpotPair,
			RemainingAmount: 0,
		}}
		assert.Equal(t, exp, got, "GetOrderHistory should return the asset's past orders, a market buy by notional with its notional as the quote amount")
		day := end.Add(-privateHistoryWindow)
		expRequests := []testRequest{
			{Method: "private/get-order-history", Params: `{"start_time":` + ns(day) + `,"end_time":` + ns(end) + `,"limit":100}`},
			{Method: "private/get-order-history", Params: `{"start_time":` + ns(start) + `,"end_time":` + ns(day) + `,"limit":100}`},
			{Method: "private/advanced/get-order-history", Params: `{"start_time":` + ns(day) + `,"end_time":` + ns(end) + `,"limit":"100"}`},
			{Method: "private/advanced/get-order-history", Params: `{"start_time":` + ns(start) + `,"end_time":` + ns(day) + `,"limit":"100"}`},
		}
		requests := received()
		require.Len(t, requests, len(expRequests), "GetOrderHistory must request each history a day at a time")
		for i := range expRequests {
			assert.Equalf(t, expRequests[i].Method, requests[i].Method, "GetOrderHistory request %d should be for its method", i)
			assert.JSONEqf(t, expRequests[i].Params, requests[i].Params, "GetOrderHistory request %d should request its day", i)
		}
	})

	// Without a start time each history is requested for the day before the end, the advanced order methods' trigger
	// orders with the trading methods' orders, which the request's filters choose from
	ex, received := newRoutesServerExchange(t, map[string]testRoute{
		"private/get-order-history":          testResult(`{"data":[{"order_id":"1","order_type":"LIMIT","side":"BUY","quantity":"1","limit_price":"80000","cumulative_quantity":"1","status":"FILLED","instrument_name":"BTC_USD","create_time":"1792634400000","update_time":"1792634400100"}]}`),
		"private/advanced/get-order-history": testResult(`{"data":[{"order_id":"2","order_type":"STOP_LOSS","side":"SELL","quantity":"1","ref_price":"79000","status":"CANCELED","instrument_name":"BTC_USD","create_time":"1792634400200","update_time":"1792634400300"}]}`),
	})
	end := time.UnixMilli(1792634400000).Add(time.Hour)
	got, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType, EndTime: end})
	require.NoError(t, err, "GetOrderHistory must not error without a start time")
	orderIDs := make([]string, len(got))
	for i := range got {
		orderIDs[i] = got[i].OrderID
	}
	assert.Equal(t, []string{"1", "2"}, orderIDs, "GetOrderHistory should return the trading methods' orders and the advanced order methods' trigger orders")
	day := end.Add(-privateHistoryWindow)
	expRequests := []testRequest{
		{Method: "private/get-order-history", Params: `{"start_time":` + ns(day) + `,"end_time":` + ns(end) + `,"limit":100}`},
		{Method: "private/advanced/get-order-history", Params: `{"start_time":` + ns(day) + `,"end_time":` + ns(end) + `,"limit":"100"}`},
	}
	requests := received()
	require.Len(t, requests, len(expRequests), "GetOrderHistory must request each history's day before the end without a start time")
	for i := range expRequests {
		assert.Equalf(t, expRequests[i].Method, requests[i].Method, "GetOrderHistory request %d should be for its method without a start time", i)
		assert.JSONEqf(t, expRequests[i].Params, requests[i].Params, "GetOrderHistory request %d should request the day before the end without a start time", i)
	}
	got, err = ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.Sell, Type: order.AnyType, EndTime: end})
	require.NoError(t, err, "GetOrderHistory must not error for a side")
	require.Len(t, got, 1, "GetOrderHistory must return only the orders of the side requested")
	assert.Equal(t, "2", got[0].OrderID, "GetOrderHistory should return the sell of the side requested")
	for _, orderType := range []order.Type{order.Stop, order.StopMarket} {
		t.Run("by type "+orderType.String(), func(t *testing.T) {
			t.Parallel()
			orders, err := ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: orderType, EndTime: end})
			require.NoError(t, err, "GetOrderHistory must not error for a type")
			require.Len(t, orders, 1, "GetOrderHistory must return only the orders of the type requested")
			assert.Equal(t, "2", orders[0].OrderID, "GetOrderHistory should return the stop loss of the type requested")
		})
	}
	got, err = ex.GetOrderHistory(t.Context(), &order.MultiOrderRequest{AssetType: asset.Spot, Pairs: currency.Pairs{spotETHUSD, currency.NewPairWithDelimiter("CRO", "USD", currency.UnderscoreDelimiter)}, Side: order.AnySide, Type: order.AnyType, EndTime: end})
	require.NoError(t, err, "GetOrderHistory must not error for pairs")
	assert.Empty(t, got, "GetOrderHistory should return only the orders of the pairs requested")
}

func TestOrderRecord(t *testing.T) {
	t.Parallel()
	id, at := orderRecord(&OrderResponse{OrderID: "1", CreateTime: types.Time(time.UnixMilli(1792803600000)), CreateTimeNano: types.Time(time.Unix(0, 1792803600000123456))})
	assert.Equal(t, testPagedRecord{"1", time.Unix(0, 1792803600000123456)}, testPagedRecord{id, at}, "orderRecord should time an order by its nanosecond creation time")
	id, at = orderRecord(&OrderResponse{OrderID: "2", CreateTime: types.Time(time.UnixMilli(1792803600000))})
	assert.Equal(t, testPagedRecord{"2", time.UnixMilli(1792803600000)}, testPagedRecord{id, at}, "orderRecord should time an order by its millisecond creation time without a nanosecond one")
}

func TestOrderSideString(t *testing.T) {
	t.Parallel()
	// The cases run in order before the later calls of the same function, so each also checks that a call keeps
	// nothing from the last
	for side, exp := range map[order.Side]string{
		order.Buy: SideBuy, order.Bid: SideBuy, order.Long: SideBuy,
		order.Sell: SideSell, order.Ask: SideSell, order.Short: SideSell,
	} {
		t.Run(side.String(), func(t *testing.T) {
			got, err := orderSideString(side)
			require.NoErrorf(t, err, "orderSideString must not error for %s", side)
			assert.Equalf(t, exp, got, "orderSideString should map %s", side)
		})
	}
	// A parallel subtest waits for its parent to return, so these follow the cases above
	for _, side := range []order.Side{order.UnknownSide, order.AnySide, order.ClosePosition} {
		t.Run(side.String(), func(t *testing.T) {
			t.Parallel()
			_, err := orderSideString(side)
			assert.ErrorIsf(t, err, order.ErrSideIsInvalid, "orderSideString should refuse %s", side)
		})
	}
}

func TestOrderSideFromString(t *testing.T) { //nolint:tparallel // the cases run in order before the later calls of the same function
	t.Parallel()
	// The cases run in order before the later calls of the same function, so each also checks that a call keeps
	// nothing from the last
	for s, exp := range map[string]order.Side{"BUY": order.Buy, "buy": order.Buy, "SELL": order.Sell, "sell": order.Sell} {
		t.Run(s, func(t *testing.T) {
			got, err := orderSideFromString(s)
			require.NoErrorf(t, err, "orderSideFromString must not error for %s", s)
			assert.Equalf(t, exp, got, "orderSideFromString should map %s", s)
		})
	}
	_, err := orderSideFromString("HOLD")
	assert.ErrorIs(t, err, order.ErrSideIsInvalid, "orderSideFromString should refuse an unknown side")
}

func TestOrderTypeString(t *testing.T) {
	t.Parallel()
	// The cases run in order before the later calls of the same function, so each also checks that a call keeps
	// nothing from the last
	for _, tc := range []struct {
		orderType order.Type
		exp       string
		trigger   bool
	}{
		{orderType: order.Limit, exp: OrderTypeLimit},
		{orderType: order.Market, exp: OrderTypeMarket},
		{orderType: order.Stop, exp: OrderTypeStopLoss, trigger: true},
		{orderType: order.StopMarket, exp: OrderTypeStopLoss, trigger: true},
		{orderType: order.StopLimit, exp: OrderTypeStopLimit, trigger: true},
		{orderType: order.TakeProfit, exp: OrderTypeTakeProfit, trigger: true},
		{orderType: order.TakeProfitMarket, exp: OrderTypeTakeProfit, trigger: true},
		{orderType: order.TakeProfitLimit, exp: OrderTypeTakeProfitLimit, trigger: true},
	} {
		t.Run(tc.orderType.String(), func(t *testing.T) {
			got, trigger, err := orderTypeString(tc.orderType)
			require.NoErrorf(t, err, "orderTypeString must not error for %s", tc.orderType)
			assert.Equalf(t, tc.exp, got, "orderTypeString should map %s", tc.orderType)
			assert.Equalf(t, tc.trigger, trigger, "orderTypeString should tell whether %s is a trigger order", tc.orderType)
		})
	}
	// A parallel subtest waits for its parent to return, so these follow the cases above
	for _, orderType := range []order.Type{order.UnknownType, order.TrailingStop, order.OCO, order.AnyType} {
		t.Run(orderType.String(), func(t *testing.T) {
			t.Parallel()
			_, _, err := orderTypeString(orderType)
			assert.ErrorIsf(t, err, order.ErrUnsupportedOrderType, "orderTypeString should refuse %s", orderType)
		})
	}
}

func TestOrderTypeFromString(t *testing.T) { //nolint:tparallel // the cases run in order before the later calls of the same function
	t.Parallel()
	// The cases run in order before the later calls of the same function, so each also checks that a call keeps
	// nothing from the last
	for s, exp := range map[string]order.Type{
		OrderTypeLimit:           order.Limit,
		OrderTypeMarket:          order.Market,
		OrderTypeStopLoss:        order.StopMarket,
		OrderTypeStopLimit:       order.StopLimit,
		OrderTypeTakeProfit:      order.TakeProfitMarket,
		OrderTypeTakeProfitLimit: order.TakeProfitLimit,
	} {
		t.Run(s, func(t *testing.T) {
			got, err := orderTypeFromString(s)
			require.NoErrorf(t, err, "orderTypeFromString must not error for %s", s)
			assert.Equalf(t, exp, got, "orderTypeFromString should map %s", s)
			back, _, err := orderTypeString(got)
			require.NoErrorf(t, err, "orderTypeString must not error for %s", got)
			assert.Equalf(t, s, back, "orderTypeString should map %s back to %s", got, s)
		})
	}
	_, err := orderTypeFromString("TRAILING_STOP")
	assert.ErrorIs(t, err, order.ErrUnrecognisedOrderType, "orderTypeFromString should refuse an unknown type")
}

func TestTimeInForceParams(t *testing.T) {
	t.Parallel()
	// The cases run in order before the later calls of the same function, so each also checks that a call keeps
	// nothing from the last
	for _, tc := range []struct {
		tif         order.TimeInForce
		timeInForce string
		postOnly    bool
	}{
		{tif: order.UnknownTIF},
		{tif: order.GoodTillCancel, timeInForce: TimeInForceGoodTillCancel},
		{tif: order.ImmediateOrCancel, timeInForce: TimeInForceImmediateOrCancel},
		{tif: order.FillOrKill, timeInForce: TimeInForceFillOrKill},
		{tif: order.PostOnly, timeInForce: TimeInForceGoodTillCancel, postOnly: true},
		{tif: order.GoodTillCancel | order.PostOnly, timeInForce: TimeInForceGoodTillCancel, postOnly: true},
	} {
		t.Run(subtestName(tc.tif.String()), func(t *testing.T) {
			timeInForce, postOnly, err := timeInForceParams(tc.tif)
			require.NoErrorf(t, err, "timeInForceParams must not error for %s", tc.tif)
			assert.Equalf(t, tc.timeInForce, timeInForce, "timeInForceParams should map %s", tc.tif)
			assert.Equalf(t, tc.postOnly, postOnly, "timeInForceParams should tell whether %s is post only", tc.tif)
		})
	}
	// The cases run in order before the later calls of the same function, so each also checks that a call keeps
	// nothing from the last
	for _, tif := range []order.TimeInForce{order.GoodTillDay, order.GoodTillTime, order.GoodTillCrossing, order.GoodTillDay | order.PostOnly} {
		t.Run(tif.String(), func(t *testing.T) {
			_, _, err := timeInForceParams(tif)
			assert.ErrorIsf(t, err, order.ErrUnsupportedTimeInForce, "timeInForceParams should refuse %s", tif)
		})
	}
	// A parallel subtest waits for its parent to return, so these follow the cases above
	for _, tif := range []order.TimeInForce{order.TimeInForce(1 << 15), order.ImmediateOrCancel | order.PostOnly, order.FillOrKill | order.PostOnly, order.GoodTillCancel | order.FillOrKill} {
		t.Run(tif.String(), func(t *testing.T) {
			t.Parallel()
			_, _, err := timeInForceParams(tif)
			assert.ErrorIsf(t, err, order.ErrInvalidTimeInForce, "timeInForceParams should refuse %s", tif)
		})
	}
}

func TestTimeInForceFromResponse(t *testing.T) { //nolint:tparallel // the cases run in order before the later calls of the same function
	t.Parallel()
	// The cases run in order before the later calls of the same function, so each also checks that a call keeps
	// nothing from the last
	for _, tc := range []struct {
		name        string
		timeInForce string
		execInst    []string
		exp         order.TimeInForce
	}{
		{name: "empty"},
		{name: "good till cancel", timeInForce: TimeInForceGoodTillCancel, exp: order.GoodTillCancel},
		{name: "immediate or cancel", timeInForce: TimeInForceImmediateOrCancel, exp: order.ImmediateOrCancel},
		{name: "fill or kill", timeInForce: TimeInForceFillOrKill, exp: order.FillOrKill},
		{name: "post only", timeInForce: TimeInForceGoodTillCancel, execInst: []string{ExecutionInstructionPostOnly}, exp: order.GoodTillCancel | order.PostOnly},
		{name: "smart post only", timeInForce: TimeInForceGoodTillCancel, execInst: []string{ExecutionInstructionReduceOnly, ExecutionInstructionSmartPostOnly}, exp: order.GoodTillCancel | order.PostOnly},
		{name: "reduce only", timeInForce: TimeInForceGoodTillCancel, execInst: []string{ExecutionInstructionReduceOnly}, exp: order.GoodTillCancel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := timeInForceFromResponse(tc.timeInForce, tc.execInst)
			require.NoErrorf(t, err, "timeInForceFromResponse must not error for %s %v", tc.timeInForce, tc.execInst)
			assert.Equalf(t, tc.exp, got, "timeInForceFromResponse should map %s %v", tc.timeInForce, tc.execInst)
		})
	}
	_, err := timeInForceFromResponse("GOOD_TILL_DATE", nil)
	assert.ErrorIs(t, err, order.ErrInvalidTimeInForce, "timeInForceFromResponse should refuse an unknown time in force")
}

func TestEffectiveTimeInForce(t *testing.T) {
	t.Parallel()
	for tif, exp := range map[order.TimeInForce]order.TimeInForce{
		order.UnknownTIF:                      order.GoodTillCancel,
		order.PostOnly:                        order.GoodTillCancel | order.PostOnly,
		order.GoodTillCancel:                  order.GoodTillCancel,
		order.GoodTillCancel | order.PostOnly: order.GoodTillCancel | order.PostOnly,
		order.ImmediateOrCancel:               order.ImmediateOrCancel,
		order.FillOrKill:                      order.FillOrKill,
	} {
		t.Run(subtestName(tif.String()), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, effectiveTimeInForce(tif), "effectiveTimeInForce should give the time in force Crypto.com places an order with %s", tif)
		})
	}
}

func TestOrderStatus(t *testing.T) { //nolint:tparallel // the cases run in order before the later calls of the same function
	t.Parallel()
	// The cases run in order before the later calls of the same function, so each also checks that a call keeps
	// nothing from the last
	for _, tc := range []struct {
		name     string
		status   string
		executed types.PreciseNumber
		exp      order.Status
	}{
		{name: "pending", status: OrderStatusPending, exp: order.Pending},
		{name: "new", status: OrderStatusNew, exp: order.New},
		{name: "active", status: OrderStatusActive, exp: order.Active},
		{name: "partially filled", status: OrderStatusActive, executed: preciseNumber("0.5"), exp: order.PartiallyFilled},
		{name: "filled", status: OrderStatusFilled, executed: preciseNumber("1"), exp: order.Filled},
		{name: "cancelled", status: OrderStatusCanceled, exp: order.Cancelled},
		{name: "partially cancelled", status: OrderStatusCanceled, executed: preciseNumber("0.5"), exp: order.PartiallyCancelled},
		{name: "rejected", status: OrderStatusRejected, exp: order.Rejected},
		{name: "expired", status: OrderStatusExpired, exp: order.Expired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := orderStatus(&OrderResponse{Status: tc.status, CumulativeQuantity: tc.executed})
			require.NoErrorf(t, err, "orderStatus must not error for %s", tc.status)
			assert.Equalf(t, tc.exp, got, "orderStatus should map %s with %v executed", tc.status, tc.executed)
		})
	}
	_, err := orderStatus(&OrderResponse{Status: "SUSPENDED"})
	assert.ErrorIs(t, err, order.ErrUnsupportedStatusType, "orderStatus should refuse an unknown status")
}

func TestOrderDetail(t *testing.T) { //nolint:tparallel // the cases run in order on e
	t.Parallel()
	o := &OrderResponse{
		AccountID:             "52e7c00f-1324-5a6z-bfgt-de445bde21a5",
		OrderID:               "19848525",
		ClientOrderID:         "1613571154900",
		OrderType:             OrderTypeStopLimit,
		TimeInForce:           TimeInForceGoodTillCancel,
		Side:                  SideSell,
		ExecutionInstructions: []string{ExecutionInstructionReduceOnly, ExecutionInstructionPostOnly},
		Quantity:              preciseNumber("0.01"),
		LimitPrice:            preciseNumber("50000"),
		OrderValue:            preciseNumber("500"),
		AveragePrice:          preciseNumber("50001"),
		CumulativeQuantity:    preciseNumber("0.004"),
		CumulativeValue:       preciseNumber("200.004"),
		CumulativeFee:         preciseNumber("0.05"),
		Status:                OrderStatusActive,
		FeeInstrumentName:     currency.USD,
		CreateTime:            types.Time(time.UnixMilli(1613575617173)),
		CreateTimeNano:        types.Time(time.Unix(0, 1613575617173123456)),
		UpdateTime:            types.Time(time.UnixMilli(1613575618173)),
		ReferencePrice:        preciseNumber("49000"),
		Leverage:              10,
		IsolationID:           "19848526",
	}
	got, err := e.orderDetail(o, asset.PerpetualSwap, testPerpetualPair)
	require.NoError(t, err, "orderDetail must not error")
	exp := &order.Detail{
		Exchange:             e.Name,
		OrderID:              "19848525",
		ClientOrderID:        "1613571154900",
		AccountID:            "52e7c00f-1324-5a6z-bfgt-de445bde21a5",
		Pair:                 testPerpetualPair,
		AssetType:            asset.PerpetualSwap,
		Side:                 order.Sell,
		Type:                 order.StopLimit,
		Status:               order.PartiallyFilled,
		TimeInForce:          order.GoodTillCancel | order.PostOnly,
		ReduceOnly:           true,
		Price:                50000,
		Amount:               0.01,
		TriggerPrice:         49000,
		AverageExecutedPrice: 50001,
		ExecutedAmount:       0.004,
		RemainingAmount:      0.006,
		Cost:                 200.004,
		CostAsset:            currency.USD,
		Fee:                  0.05,
		FeeAsset:             currency.USD,
		Leverage:             10,
		Date:                 time.Unix(0, 1613575617173123456),
		LastUpdated:          time.UnixMilli(1613575618173),
		MarginType:           margin.Isolated,
		SettlementCurrency:   currency.USD,
	}
	assert.Equal(t, exp, got, "orderDetail should map every field of an open order on an isolated position")

	closed := *o
	closed.Status = OrderStatusFilled
	closed.CumulativeQuantity = preciseNumber("0.01")
	closed.CreateTimeNano = types.Time{}
	closed.IsolationID = "0"
	got, err = e.orderDetail(&closed, asset.PerpetualSwap, testPerpetualPair)
	require.NoError(t, err, "orderDetail must not error for a filled order")
	exp.Status = order.Filled
	exp.ExecutedAmount = 0.01
	exp.RemainingAmount = 0
	exp.Date = time.UnixMilli(1613575617173)
	exp.CloseTime = time.UnixMilli(1613575618173)
	exp.MarginType = margin.Multi
	assert.Equal(t, exp, got, "orderDetail should close a filled cross margin order at its last update, dated by its millisecond creation time without a nanosecond one")

	notional := &OrderResponse{OrderID: "1", OrderType: OrderTypeMarket, Side: SideBuy, Status: OrderStatusFilled, OrderValue: preciseNumber("100"), CumulativeQuantity: preciseNumber("0.002"), CumulativeValue: preciseNumber("100")}
	got, err = e.orderDetail(notional, asset.Spot, testSpotPair)
	require.NoError(t, err, "orderDetail must not error for a market buy by notional")
	exp = &order.Detail{Exchange: e.Name, OrderID: "1", Pair: testSpotPair, AssetType: asset.Spot, Side: order.Buy, Type: order.Market, Status: order.Filled, ExecutedAmount: 0.002, QuoteAmount: 100, Cost: 100, CostAsset: currency.USD}
	assert.Equal(t, exp, got, "orderDetail should give a market buy by notional its notional as the quote amount, its quantity unset")
	// A stop loss or take profit buy is a market buy once triggered, which can spend a notional too; the cases run in
	// order on e, as orderDetail is called on it again below
	for orderType, typ := range map[string]order.Type{OrderTypeStopLoss: order.StopMarket, OrderTypeTakeProfit: order.TakeProfitMarket} {
		t.Run(orderType, func(t *testing.T) {
			trigger := &OrderResponse{OrderID: "2", OrderType: orderType, Side: SideBuy, Status: OrderStatusPending, Quantity: preciseNumber("0"), OrderValue: preciseNumber("7600"), ReferencePrice: preciseNumber("76000")}
			got, err := e.orderDetail(trigger, asset.Spot, testSpotPair)
			require.NoErrorf(t, err, "orderDetail must not error for a %s buy by notional", orderType)
			expTrigger := &order.Detail{Exchange: e.Name, OrderID: "2", Pair: testSpotPair, AssetType: asset.Spot, Side: order.Buy, Type: typ, Status: order.Pending, TriggerPrice: 76000, QuoteAmount: 7600, CostAsset: currency.USD}
			assert.Equalf(t, expTrigger, got, "orderDetail should give a %s buy by notional its notional as the quote amount", orderType)
		})
		t.Run(orderType+" sell", func(t *testing.T) {
			got, err := e.orderDetail(&OrderResponse{OrderID: "2", OrderType: orderType, Side: SideSell, Status: OrderStatusPending, OrderValue: preciseNumber("7600"), ReferencePrice: preciseNumber("76000")}, asset.Spot, testSpotPair)
			require.NoErrorf(t, err, "orderDetail must not error for a %s sell", orderType)
			assert.Zerof(t, got.QuoteAmount, "orderDetail should give a %s sell no quote amount", orderType)
		})
	}
	// A trigger buy placed by its quantity keeps its quantity, and its order value is no quote amount
	byQuantity := &OrderResponse{OrderID: "3", OrderType: OrderTypeStopLoss, Side: SideBuy, Status: OrderStatusPending, Quantity: preciseNumber("0.1"), OrderValue: preciseNumber("7600"), ReferencePrice: preciseNumber("76000")}
	quantityDetail, quantityErr := e.orderDetail(byQuantity, asset.Spot, testSpotPair)
	require.NoError(t, quantityErr, "orderDetail must not error for a stop loss buy by quantity")
	assert.Equal(t, 0.1, quantityDetail.Amount, "orderDetail should give a stop loss buy by quantity its quantity")
	assert.Zero(t, quantityDetail.QuoteAmount, "orderDetail should give a stop loss buy by quantity no quote amount")

	t.Run("executed beyond its quantity", func(t *testing.T) {
		overfilled := closed
		overfilled.CumulativeQuantity = preciseNumber("0.02")
		got, err := e.orderDetail(&overfilled, asset.PerpetualSwap, testPerpetualPair)
		require.NoError(t, err, "orderDetail must not error for an order executed beyond its quantity")
		assert.Zero(t, got.RemainingAmount, "orderDetail should leave nothing remaining of an order executed beyond its quantity")
	})

	// The refusals run in order on e, after the calls above, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		name string
		o    OrderResponse
		err  error
	}{
		{"an unknown side", OrderResponse{Side: "HOLD", OrderType: OrderTypeLimit, Status: OrderStatusNew}, order.ErrSideIsInvalid},
		{"an unknown type", OrderResponse{Side: SideBuy, OrderType: "TRAILING", Status: OrderStatusNew}, order.ErrUnrecognisedOrderType},
		{"an unknown status", OrderResponse{Side: SideBuy, OrderType: OrderTypeLimit, Status: "SUSPENDED"}, order.ErrUnsupportedStatusType},
		{"an unknown time in force", OrderResponse{Side: SideBuy, OrderType: OrderTypeLimit, Status: OrderStatusNew, TimeInForce: "GOOD_TILL_DATE"}, order.ErrInvalidTimeInForce},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.orderDetail(&tc.o, asset.Spot, testSpotPair)
			assert.ErrorIsf(t, err, tc.err, "orderDetail should refuse %+v", tc.o)
		})
	}
}

func TestGetCurrencyTradeURL(t *testing.T) { //nolint:tparallel // the cases run in order on e
	t.Parallel()
	_, err := e.GetCurrencyTradeURL(t.Context(), asset.Options, testSpotPair)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetCurrencyTradeURL must refuse an unsupported asset")
	_, err = e.GetCurrencyTradeURL(t.Context(), asset.Spot, currency.EMPTYPAIR)
	require.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetCurrencyTradeURL must refuse an empty pair")
	// The cases run in order on e, after the refusals above, so each also checks that a call keeps nothing from the last
	for a, exp := range map[asset.Item]string{
		asset.Spot:          "https://crypto.com/exchange/trade/BTC_USD",
		asset.Margin:        "https://crypto.com/exchange/trade/BTC_USD",
		asset.PerpetualSwap: "https://crypto.com/exchange/trade/BTCUSD-PERP",
		asset.Futures:       "https://crypto.com/exchange/trade/BTCUSD-261030",
	} {
		t.Run(a.String(), func(t *testing.T) {
			got, err := e.GetCurrencyTradeURL(t.Context(), a, testInstrumentPairs[a][0])
			require.NoErrorf(t, err, "GetCurrencyTradeURL must not error for %s", a)
			assert.Equalf(t, exp, got, "GetCurrencyTradeURL should return the %s pair's trading page", a)
		})
	}
}

func TestGetFuturesContractDetails(t *testing.T) { //nolint:tparallel // the assets request the instruments through e in order
	t.Parallel()
	_, err := e.GetFuturesContractDetails(t.Context(), asset.Spot)
	require.ErrorIs(t, err, futures.ErrNotFuturesAsset, "GetFuturesContractDetails must refuse a spot asset")
	_, err = e.GetFuturesContractDetails(t.Context(), asset.CoinMarginedFutures)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetFuturesContractDetails must refuse an unsupported futures asset")
	// The assets request the instruments through e in order, so each also checks that a call keeps nothing from the last
	for _, a := range []asset.Item{asset.PerpetualSwap, asset.Futures} {
		t.Run(a.String(), func(t *testing.T) {
			got, err := e.GetFuturesContractDetails(t.Context(), a)
			require.NoErrorf(t, err, "GetFuturesContractDetails must not error for %s", a)
			if !mockTests {
				assert.NotEmptyf(t, got, "GetFuturesContractDetails should return %s contracts", a)
				return
			}
			exp := []futures.Contract{{
				Exchange:           e.Name,
				Name:               testPerpetualPair,
				Underlying:         currency.NewBTCUSD(),
				Asset:              asset.PerpetualSwap,
				IsActive:           true,
				Type:               futures.Perpetual,
				SettlementType:     futures.Linear,
				SettlementCurrency: currency.USD,
				MarginCurrency:     currency.USD,
				Multiplier:         1,
				MaxLeverage:        100,
			}}
			if a == asset.Futures {
				exp[0].Name, exp[0].Asset, exp[0].Type, exp[0].EndDate = testFuturesPair, asset.Futures, futures.LongDated, time.UnixMilli(1793347200000)
			}
			assert.Equalf(t, exp, got, "GetFuturesContractDetails should return every field of the %s contract", a)
		})
	}
}

func TestIsPerpetualFutureCurrency(t *testing.T) { //nolint:tparallel // the cases run in order on e
	t.Parallel()
	// The cases run in order on e, so each also checks that a call keeps nothing from the last
	for a, exp := range map[asset.Item]bool{asset.PerpetualSwap: true, asset.Futures: false, asset.Spot: false} {
		t.Run(a.String(), func(t *testing.T) {
			got, err := e.IsPerpetualFutureCurrency(a, testInstrumentPairs[asset.PerpetualSwap][0])
			require.NoErrorf(t, err, "IsPerpetualFutureCurrency must not error for %s", a)
			assert.Equalf(t, exp, got, "IsPerpetualFutureCurrency should tell whether %s is perpetual", a)
		})
	}
}

func TestGetCollateralCurrencyForContract(t *testing.T) {
	t.Parallel()
	_, _, err := e.GetCollateralCurrencyForContract(asset.Spot, testSpotPair)
	require.ErrorIs(t, err, futures.ErrNotFuturesAsset, "GetCollateralCurrencyForContract must refuse a spot asset")
	c, a, err := e.GetCollateralCurrencyForContract(asset.Futures, testFuturesPair)
	require.NoError(t, err, "GetCollateralCurrencyForContract must not error")
	assert.Equal(t, currency.USD, c, "GetCollateralCurrencyForContract should margin a contract in USD")
	assert.Equal(t, asset.Futures, a, "GetCollateralCurrencyForContract should return the contract's asset")
}

func TestGetCollateralMode(t *testing.T) { //nolint:tparallel // the cases run in order on e
	t.Parallel()
	_, err := e.GetCollateralMode(t.Context(), asset.Spot)
	require.ErrorIs(t, err, asset.ErrNotSupported, "GetCollateralMode must refuse spot")
	// The cases run in order on e, after the refusal above, so each also checks that a call keeps nothing from the last
	for _, a := range []asset.Item{asset.Margin, asset.PerpetualSwap, asset.Futures} {
		t.Run(a.String(), func(t *testing.T) {
			got, err := e.GetCollateralMode(t.Context(), a)
			require.NoErrorf(t, err, "GetCollateralMode must not error for %s", a)
			assert.Equalf(t, collateral.MultiMode, got, "GetCollateralMode should margin %s with every collateral eligible currency", a)
		})
	}
}

func TestGetLatestFundingRates(t *testing.T) {
	t.Parallel()
	_, err := e.GetLatestFundingRates(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetLatestFundingRates must refuse a nil request")
	_, err = e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.Futures})
	require.ErrorIs(t, err, futures.ErrNotPerpetualFuture, "GetLatestFundingRates must refuse a dated futures asset")
	got, err := e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.PerpetualSwap, Pair: testPerpetualPair, IncludePredictedRate: true})
	require.NoError(t, err, "GetLatestFundingRates must not error")
	require.Len(t, got, 1, "GetLatestFundingRates must return the pair's rate")
	assert.NotZero(t, got[0].TimeChecked, "GetLatestFundingRates should time when the rate was checked")
	if !mockTests {
		return
	}
	if !e.HTTPRecording {
		got[0].TimeChecked = time.Time{}
		exp := []fundingrate.LatestRateResponse{{
			Exchange:              e.Name,
			Asset:                 asset.PerpetualSwap,
			Pair:                  testPerpetualPair,
			LatestRate:            fundingrate.Rate{Time: time.UnixMilli(1792899065000), Rate: numberDecimal(0.000009839)},
			PredictedUpcomingRate: fundingrate.Rate{Time: time.UnixMilli(1792899059000), Rate: numberDecimal(0.000006556)},
			TimeOfNextRate:        time.UnixMilli(1792899065000).Truncate(time.Hour).Add(time.Hour),
		}}
		assert.Equal(t, exp, got, "GetLatestFundingRates should return the current rate, settling at the end of the hour, and the estimated next rate")
	}

	all, err := e.GetLatestFundingRates(t.Context(), &fundingrate.LatestRateRequest{Asset: asset.PerpetualSwap})
	require.NoError(t, err, "GetLatestFundingRates must not error without a pair")
	enabled, err := e.GetEnabledPairs(asset.PerpetualSwap)
	require.NoError(t, err, "GetEnabledPairs must not error")
	assert.Len(t, all, len(enabled), "GetLatestFundingRates should return every enabled perpetual swap's rate without a pair")
}

func TestGetHistoricalFundingRates(t *testing.T) {
	t.Parallel()
	_, err := e.GetHistoricalFundingRates(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetHistoricalFundingRates must refuse a nil request")
	_, err = e.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.Spot})
	require.ErrorIs(t, err, futures.ErrNotPerpetualFuture, "GetHistoricalFundingRates must refuse an asset other than perpetual swaps")
	_, err = e.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.PerpetualSwap, Pair: testPerpetualPair, StartDate: testWindowStart})
	require.ErrorIs(t, err, common.ErrDateUnset, "GetHistoricalFundingRates must refuse a window without an end")
	end := testWindowStart.Add(3 * time.Hour)
	got, err := e.GetHistoricalFundingRates(mockRequestContext(t), &fundingrate.HistoricalRatesRequest{Asset: asset.PerpetualSwap, Pair: testPerpetualPair, StartDate: testWindowStart, EndDate: end})
	require.NoError(t, err, "GetHistoricalFundingRates must not error")
	if !mockTests {
		assert.NotEmpty(t, got.FundingRates, "GetHistoricalFundingRates should return rates")
		return
	}
	rates := []fundingrate.Rate{
		{Time: testWindowStart, Rate: numberDecimal(0.000007063)},
		{Time: testWindowStart.Add(time.Hour), Rate: numberDecimal(0.000008003)},
		{Time: testWindowStart.Add(2 * time.Hour), Rate: numberDecimal(0.000008003)},
	}
	exp := &fundingrate.HistoricalRates{
		Exchange:       e.Name,
		Asset:          asset.PerpetualSwap,
		Pair:           testPerpetualPair,
		StartDate:      testWindowStart,
		EndDate:        end,
		LatestRate:     rates[2],
		FundingRates:   rates,
		TimeOfNextRate: testWindowStart.Add(3 * time.Hour),
	}
	assert.Equal(t, exp, got, "GetHistoricalFundingRates should return the window's settled rates, oldest first")

	ex, received := newRoutesServerExchange(t, map[string]testRoute{
		"public/get-valuations": func(params string) (string, *APIError) {
			if strings.Contains(params, "estimated_funding_rate") {
				return `{"instrument_name":"BTCUSD-PERP","data":[{"v":"0.0000045","t":1792890479000}]}`, nil
			}
			return `{"instrument_name":"BTCUSD-PERP","data":[{"v":"0.00001","t":1791504000000}]}`, nil
		},
		"private/get-transactions": testResult(`{"data":[
			{"journal_id":"1","journal_type":"FUNDING","transaction_qty":"-0.0805","instrument_name":"BTCUSD-PERP","event_timestamp_ms":"1791504000123","event_timestamp_ns":"1791504000123456789"},
			{"journal_id":"2","journal_type":"FUNDING","transaction_qty":"0.012","instrument_name":"BTCUSD-PERP","event_timestamp_ms":"1791504300000"}]}`),
	})
	// A window of 15 days, past by the time of the recordings
	windowStart := testWindowStart.Add(-15 * 24 * time.Hour)
	got, err = ex.GetHistoricalFundingRates(t.Context(), &fundingrate.HistoricalRatesRequest{Asset: asset.PerpetualSwap, Pair: testPerpetualPair, StartDate: windowStart, EndDate: testWindowStart, IncludePredictedRate: true, IncludePayments: true})
	require.NoError(t, err, "GetHistoricalFundingRates must not error with payments")
	// Both payments are made in the hour the window's one rate settles, so are that rate's payment
	payment := decimal.Decimal{}.Add(preciseNumber("-0.0805").Decimal()).Add(preciseNumber("0.012").Decimal())
	rate := fundingrate.Rate{Time: windowStart, Rate: numberDecimal(0.00001), Payment: payment}
	exp = &fundingrate.HistoricalRates{
		Exchange:              ex.Name,
		Asset:                 asset.PerpetualSwap,
		Pair:                  testPerpetualPair,
		StartDate:             windowStart,
		EndDate:               testWindowStart,
		LatestRate:            rate,
		PredictedUpcomingRate: fundingrate.Rate{Time: time.UnixMilli(1792890479000), Rate: numberDecimal(0.0000045)},
		FundingRates:          []fundingrate.Rate{rate},
		PaymentSum:            payment,
		PaymentCurrency:       currency.USD,
		TimeOfNextRate:        windowStart.Add(time.Hour),
	}
	assert.Equal(t, exp, got, "GetHistoricalFundingRates should sum the window's funding payments and pay each to the rate of its hour")
	var windows []string
	for _, r := range received() {
		if r.Method == "public/get-valuations" && strings.Contains(r.Params, "funding_hist") {
			windows = append(windows, r.Params)
		}
	}
	assert.Equal(t, []string{
		"count=1000&end_ts=1792800000000&instrument_name=BTCUSD-PERP&start_ts=1791590400000&valuation_type=funding_hist",
		"count=1000&end_ts=1791590400000&instrument_name=BTCUSD-PERP&start_ts=1791504000000&valuation_type=funding_hist",
	}, windows, "GetHistoricalFundingRates should request the window 14 days at a time from its end")
}

func TestFundingPayments(t *testing.T) {
	t.Parallel()
	ex, received := newRoutesServerExchange(t, map[string]testRoute{
		"private/get-transactions": testResult(`{"data":[
			{"journal_id":"3","journal_type":"FUNDING","transaction_qty":"0.004","instrument_name":"BTCUSD-PERP","event_timestamp_ms":"1792803900000"},
			{"journal_id":"2","journal_type":"FUNDING","transaction_qty":"0.012","instrument_name":"BTCUSD-PERP","event_timestamp_ms":"1792800300000"},
			{"journal_id":"1","journal_type":"FUNDING","transaction_qty":"-0.0805","instrument_name":"BTCUSD-PERP","event_timestamp_ms":"1792800000123","event_timestamp_ns":"1792800000123456789"}]}`),
	})
	end := testWindowStart.Add(2 * time.Hour)
	history := func() *fundingrate.HistoricalRates {
		return &fundingrate.HistoricalRates{
			Exchange:     ex.Name,
			Asset:        asset.PerpetualSwap,
			Pair:         testPerpetualPair,
			StartDate:    testWindowStart,
			EndDate:      end,
			FundingRates: []fundingrate.Rate{{Time: testWindowStart, Rate: numberDecimal(0.00001)}},
		}
	}
	got := history()
	require.NoError(t, ex.fundingPayments(t.Context(), "BTCUSD-PERP", got), "fundingPayments must not error")
	exp := history()
	exp.FundingRates[0].Payment = decimal.Decimal{}.Add(preciseNumber("0.012").Decimal()).Add(preciseNumber("-0.0805").Decimal())
	// The payment of 0.004 is made in an hour whose rate the history does not hold, so it is summed but paid to no rate
	exp.PaymentSum = decimal.Decimal{}.Add(preciseNumber("0.004").Decimal()).Add(preciseNumber("0.012").Decimal()).Add(preciseNumber("-0.0805").Decimal())
	exp.PaymentCurrency = currency.USD
	assert.Equal(t, exp, got, "fundingPayments should sum the window's funding payments and pay each to the rate of its hour")
	expRequests := []testRequest{{Method: "private/get-transactions", Params: `{"instrument_name":"BTCUSD-PERP","journal_type":"FUNDING","start_time":"1792800000000000000","end_time":"1792807200000000000","limit":100}`}}
	assert.Equal(t, expRequests, received(), "fundingPayments should request the instrument's funding transactions over the window")

	// Crypto.com sends a journal ID bare or quoted, and above 2^53, so a payment is known by every digit of its ID: one ID
	// in both forms is one payment, and the ID after it another
	ex, _ = newRoutesServerExchange(t, map[string]testRoute{
		"private/get-transactions": testResult(`{"data":[
			{"journal_id":9007199254740992,"journal_type":"FUNDING","transaction_qty":"1","instrument_name":"BTCUSD-PERP","event_timestamp_ms":"1792800060000"},
			{"journal_id":"9007199254740992","journal_type":"FUNDING","transaction_qty":"1","instrument_name":"BTCUSD-PERP","event_timestamp_ms":"1792800060000"},
			{"journal_id":9007199254740993,"journal_type":"FUNDING","transaction_qty":"2","instrument_name":"BTCUSD-PERP","event_timestamp_ms":"1792800060000"}]}`),
	})
	got = history()
	require.NoError(t, ex.fundingPayments(t.Context(), "BTCUSD-PERP", got), "fundingPayments must not error for journal IDs in both forms")
	exp = history()
	exp.FundingRates[0].Payment = decimal.Decimal{}.Add(preciseNumber("1").Decimal()).Add(preciseNumber("2").Decimal())
	exp.PaymentSum = exp.FundingRates[0].Payment
	exp.PaymentCurrency = currency.USD
	assert.Equal(t, exp, got, "fundingPayments should count a payment once whichever form its journal ID takes, and tell apart IDs above 2^53")

	ex, _ = newRoutesServerExchange(t, map[string]testRoute{"private/get-transactions": testResult(`{"data":[]}`)})
	got = history()
	require.NoError(t, ex.fundingPayments(t.Context(), "BTCUSD-PERP", got), "fundingPayments must not error for a window without payments")
	exp = history()
	exp.PaymentCurrency = currency.USD
	assert.Equal(t, exp, got, "fundingPayments should report a window without payments in USD")

	got = history()
	err := newRefusingServerExchange(t).fundingPayments(t.Context(), "BTCUSD-PERP", got)
	assert.ErrorIs(t, err, request.ErrBadStatus, "fundingPayments should return the error requesting the funding transactions")
	assert.Equal(t, history(), got, "fundingPayments should leave the history unchanged when it cannot request the funding transactions")

	// A span failing after one that returned a payment to the history's rate fails the window, which then keeps none of
	// its payments; later requests get an empty list, so a pager retrying the failure returns rather than hangs the test
	var requests atomic.Int64
	ex, _ = newRoutesServerExchange(t, map[string]testRoute{
		"private/get-transactions": func(string) (string, *APIError) {
			switch requests.Add(1) {
			case 1:
				return `{"data":[{"journal_id":"1","journal_type":"FUNDING","transaction_qty":"3","instrument_name":"BTCUSD-PERP","event_timestamp_ms":"1792800060000"}]}`, nil
			case 2:
				return "", &APIError{Code: 50001, Message: "INTERNAL_SERVER_ERROR"}
			default:
				return `{"data":[]}`, nil
			}
		},
	})
	got = history()
	got.StartDate = end.Add(-2 * privateHistoryWindow)
	exp = history()
	exp.StartDate = got.StartDate
	err = ex.fundingPayments(t.Context(), "BTCUSD-PERP", got)
	var apiErr *APIError
	assert.ErrorAs(t, err, &apiErr, "fundingPayments should return the error requesting a later span of the window")
	assert.Equal(t, exp, got, "fundingPayments should leave the history unchanged when a later span of the window fails")
}

func TestGetOpenInterest(t *testing.T) {
	t.Parallel()
	_, err := e.GetOpenInterest(t.Context(), key.PairAsset{Base: currency.BTC.Item, Quote: currency.USD.Item, Asset: asset.Spot})
	require.ErrorIs(t, err, futures.ErrNotFuturesAsset, "GetOpenInterest must refuse a spot pair")
	shazPerpetual := currency.NewPairWithDelimiter("SHAZUSD", "PERP", currency.DashDelimiter)
	k := key.PairAsset{Base: shazPerpetual.Base.Item, Quote: shazPerpetual.Quote.Item, Asset: asset.PerpetualSwap}
	if !mockTests || e.HTTPRecording {
		p := testPair(t, asset.PerpetualSwap)
		k = key.PairAsset{Base: p.Base.Item, Quote: p.Quote.Item, Asset: asset.PerpetualSwap}
	}
	got, err := e.GetOpenInterest(t.Context(), k)
	require.NoError(t, err, "GetOpenInterest must not error")
	require.Len(t, got, 1, "GetOpenInterest must return the pair's open interest")
	if mockTests && !e.HTTPRecording {
		exp := []futures.OpenInterest{{Key: key.ExchangeAssetPair{Exchange: e.Name, Base: k.Base, Quote: k.Quote, Asset: asset.PerpetualSwap}, OpenInterest: 5.6}}
		assert.Equal(t, exp, got, "GetOpenInterest should return the pair's open interest from its ticker")
	}
	_, err = e.GetOpenInterest(t.Context())
	assert.NoError(t, err, "GetOpenInterest should not error for every enabled derivative")
}

// testPositionRoutes answer the requests of the position tests as REST does, without the margins, prices and leverage
// only the websocket's position channels carry: a cross margin and an isolated BTCUSD-PERP position, the account's
// balance holding another isolated position's and then the isolated position's, its settings and the instrument's mark
// price
var testPositionRoutes = map[string]testRoute{
	"private/get-positions": testResult(`{"data":[
		{"account_id":"858dbc8b-22fd-49fa-bff4-d342d98a8acb","quantity":"-0.1984","cost":"-10159.573500","open_position_pnl":"-497.743736","open_pos_cost":"-10159.352200","session_pnl":"2.236145","update_timestamp_ms":"1613552240770","instrument_name":"BTCUSD-PERP","type":"PERPETUAL_SWAP"},
		{"account_id":"858dbc8b-22fd-49fa-bff4-d342d98a8acb","quantity":"0.0002","cost":"10.959000","open_position_pnl":"-0.003000","open_pos_cost":"10.959000","session_pnl":"-0.043000","update_timestamp_ms":"1613552240771","instrument_name":"BTCUSD-PERP","type":"PERPETUAL_SWAP","isolation_id":"19848526","isolation_type":"ISOLATED_MARGIN"}]}`),
	"private/user-balance": testResult(`{"data":[{"instrument_name":"USD","total_available_balance":"4721.05898582","total_margin_balance":"7595.42571782","total_cash_balance":"7890.00320721","total_collateral_value":"7651.18811483","total_effective_leverage":"1.90401230",
		"position_balances":[{"instrument_name":"USD","quantity":"3113.50747209","reserved_qty":"12.5"}],
		"isolated_positions":[
			{"instrument_name":"USD","isolation_id":"19848527","isolation_type":"ISOLATED_MARGIN","leverage":"5","total_available_balance":"1.1","total_margin_balance":"3.2","total_initial_margin":"0.64","total_maintenance_margin":"0.32","total_cash_balance":"3.2","total_collateral_value":"3.2","total_effective_leverage":"0.2"},
			{"instrument_name":"USD","isolation_id":"19848526","isolation_type":"ISOLATED_MARGIN","leverage":"2","total_available_balance":"0.4","total_margin_balance":"5.397","total_initial_margin":"2.7","total_maintenance_margin":"1.35","total_cash_balance":"5.4","total_collateral_value":"5.4","total_effective_leverage":"0.4"}]}]}`),
	"private/get-account-settings": testResult(`[{"leverage":"20","stp_id":"100","stp_scope":"S","stp_inst":"M"}]`),
	"public/get-valuations":        testResult(`{"instrument_name":"BTCUSD-PERP","data":[{"v":"80819.5","t":1792899065000}]}`),
	"public/get-instruments":       testResult(`{"data":[{"symbol":"BTCUSD-PERP","inst_type":"PERPETUAL_SWAP","max_leverage":"10","tradable":true}]}`),
}

func TestGetFuturesPositionSummary(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesPositionSummary(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFuturesPositionSummary must refuse a nil request")
	_, err = e.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.Spot, Pair: testSpotPair})
	require.ErrorIs(t, err, futures.ErrNotFuturesAsset, "GetFuturesPositionSummary must refuse a spot pair")
	if !mockTests {
		t.Run("live", func(t *testing.T) {
			t.Parallel()
			sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
			_, err := e.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.PerpetualSwap, Pair: testPair(t, asset.PerpetualSwap)})
			if err != nil {
				assert.ErrorIs(t, err, futures.ErrNoPositionsFound, "GetFuturesPositionSummary should only error for a pair without a position")
			}
		})
	}

	// The isolated position is listed first, so that only the preference for the cross margin position finds that
	cross := maps.Clone(testPositionRoutes)
	cross["private/get-positions"] = testResult(`{"data":[
		{"account_id":"858dbc8b-22fd-49fa-bff4-d342d98a8acb","quantity":"0.0002","cost":"10.959000","open_position_pnl":"-0.003000","open_pos_cost":"10.959000","session_pnl":"-0.043000","update_timestamp_ms":"1613552240771","instrument_name":"BTCUSD-PERP","type":"PERPETUAL_SWAP","isolation_id":"19848526","isolation_type":"ISOLATED_MARGIN"},
		{"account_id":"858dbc8b-22fd-49fa-bff4-d342d98a8acb","quantity":"-0.1984","cost":"-10159.573500","open_position_pnl":"-497.743736","open_pos_cost":"-10159.352200","session_pnl":"2.236145","update_timestamp_ms":"1613552240770","instrument_name":"BTCUSD-PERP","type":"PERPETUAL_SWAP"}]}`)
	ex, _ := newRoutesServerExchange(t, cross)
	got, err := ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.PerpetualSwap, Pair: testPerpetualPair})
	require.NoError(t, err, "GetFuturesPositionSummary must not error")
	exp := &futures.PositionSummary{
		Pair:                   testPerpetualPair,
		Asset:                  asset.PerpetualSwap,
		MarginType:             margin.Multi,
		CollateralMode:         collateral.MultiMode,
		Currency:               currency.USD,
		AvailableEquity:        decimal.MustFromString("4721.05898582"),
		CashBalance:            decimal.MustFromString("7890.00320721"),
		NotionalLeverage:       numberDecimal(1.9040123),
		MarginBalance:          decimal.MustFromString("7595.42571782"),
		NotionalSize:           decimal.MustFromString("-0.1984").Abs().Mul(numberDecimal(80819.5)),
		Leverage:               numberDecimal(10),
		MarkPrice:              numberDecimal(80819.5),
		CurrentSize:            decimal.MustFromString("-0.1984"),
		ContractSettlementType: futures.Linear,
		AverageOpenPrice:       decimal.MustFromString("-10159.352200").Div(decimal.MustFromString("-0.1984")).Abs(),
		UnrealisedPNL:          decimal.MustFromString("-497.743736"),
		FreeCollateral:         decimal.MustFromString("4721.05898582"),
		TotalCollateral:        decimal.MustFromString("7651.18811483"),
	}
	assert.Equal(t, exp, got, "GetFuturesPositionSummary should summarise the cross margin position with the account's margin, the lower of the account's and the instrument's maximum leverage, valued at the mark price")

	crossSummary := *exp
	withoutAccountMargin := crossSummary
	withoutAccountMargin.AvailableEquity, withoutAccountMargin.CashBalance, withoutAccountMargin.MarginBalance = decimal.Decimal{}, decimal.Decimal{}, decimal.Decimal{}
	withoutAccountMargin.NotionalLeverage, withoutAccountMargin.TotalCollateral, withoutAccountMargin.FreeCollateral = decimal.Decimal{}, decimal.Decimal{}, decimal.Decimal{}
	nothingAvailable := crossSummary
	nothingAvailable.AvailableEquity, nothingAvailable.FreeCollateral = decimal.MustFromString("0"), decimal.MustFromString("0")
	// The USD balance's collateral is other currencies', so the row is found by its own instrument alone
	usdBalance := func(instrument, available string) string {
		return `{"instrument_name":"` + instrument + `","total_available_balance":"` + available + `","total_margin_balance":"7595.42571782","total_cash_balance":"7890.00320721","total_collateral_value":"7651.18811483","total_effective_leverage":"1.90401230","position_balances":[{"instrument_name":"CRO","quantity":"100"},{"instrument_name":"BTC","quantity":"0.1"}]}`
	}
	otherBalance := func(instrument string) string {
		return `{"instrument_name":"` + instrument + `","total_available_balance":"3","total_margin_balance":"11","total_cash_balance":"12","total_collateral_value":"10","total_effective_leverage":"0.5",` +
			`"position_balances":[{"instrument_name":"USD","quantity":"12","collateral_amount":"12","collateral_eligible":true}],` +
			`"isolated_positions":[{"instrument_name":"USD","isolation_id":"19848530","isolation_type":"ISOLATED_MARGIN","leverage":"2","total_available_balance":"0.4","total_margin_balance":"5.397","total_cash_balance":"5.4","total_collateral_value":"5.4","total_effective_leverage":"0.4"}]}`
	}
	// Stablecoins named after USD, a fiat currency and rows holding USD collateral or an isolated USD position are other
	// instruments' balances too
	others := []string{otherBalance("BTC"), otherBalance("USDT"), otherBalance("USDC"), otherBalance("FDUSD"), otherBalance("EUR")}
	usd := usdBalance("USD", "4721.05898582")
	for _, tc := range []struct {
		name     string
		balances []string
		exp      futures.PositionSummary
	}{
		{name: "the USD balance listed before other instruments'", balances: slices.Concat([]string{usd}, others), exp: crossSummary},
		{name: "the USD balance listed among other instruments'", balances: slices.Concat(others[:2], []string{usd}, others[2:]), exp: crossSummary},
		{name: "the USD balance listed after other instruments'", balances: slices.Concat(others, []string{usd}), exp: crossSummary},
		{name: "a lower case USD balance listed before other instruments'", balances: slices.Concat([]string{usdBalance("usd", "4721.05898582")}, others), exp: crossSummary},
		{name: "a lower case USD balance listed after other instruments'", balances: slices.Concat(others, []string{usdBalance("usd", "4721.05898582")}), exp: crossSummary},
		{name: "a USD balance with nothing available", balances: []string{usdBalance("USD", "0")}, exp: nothingAvailable},
		{name: "only other instruments' balances", balances: others, exp: withoutAccountMargin},
		{name: "another instrument's balance alone", balances: []string{`{"instrument_name":"BTC","total_available_balance":"3","total_margin_balance":"11","total_cash_balance":"12","total_collateral_value":"10","total_effective_leverage":"0.5"}`}, exp: withoutAccountMargin},
		{name: "no balance", exp: withoutAccountMargin},
	} {
		t.Run("a cross margin position with "+tc.name, func(t *testing.T) {
			t.Parallel()
			routes := maps.Clone(cross)
			routes["private/user-balance"] = testResult(`{"data":[` + strings.Join(tc.balances, ",") + `]}`)
			balanceEx, _ := newRoutesServerExchange(t, routes)
			summary, err := balanceEx.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.PerpetualSwap, Pair: testPerpetualPair})
			require.NoError(t, err, "GetFuturesPositionSummary must not error")
			assert.Equal(t, &tc.exp, summary, "GetFuturesPositionSummary should take the account's margin from its USD balance alone")
		})
	}
	for _, tc := range []struct {
		leverage string
		err      error
	}{
		{"NaN", types.ErrNonFiniteNumber},
		{"-5", errInvalidAccountLeverage},
		{"0.5", errInvalidAccountLeverage},
		{"101", errInvalidAccountLeverage},
	} {
		t.Run("a cross margin position refused for an account leverage of "+tc.leverage, func(t *testing.T) {
			t.Parallel()
			routes := maps.Clone(cross)
			routes["private/get-account-settings"] = testResult(`[{"leverage":"` + tc.leverage + `"}]`)
			leverageEx, _ := newRoutesServerExchange(t, routes)
			var summary *futures.PositionSummary
			var err error
			require.NotPanicsf(t, func() {
				summary, err = leverageEx.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.PerpetualSwap, Pair: testPerpetualPair})
			}, "GetFuturesPositionSummary must not panic for an account leverage of %s", tc.leverage)
			assert.ErrorIsf(t, err, tc.err, "GetFuturesPositionSummary should refuse an account leverage of %s", tc.leverage)
			assert.Nilf(t, summary, "GetFuturesPositionSummary should return no summary for an account leverage of %s", tc.leverage)
		})
	}

	isolated := maps.Clone(testPositionRoutes)
	isolated["private/get-positions"] = testResult(`{"data":[{"quantity":"0.0002","open_pos_cost":"10.959000","open_position_pnl":"-0.003000","instrument_name":"BTCUSD-PERP","isolation_id":"19848526","isolation_type":"ISOLATED_MARGIN"}]}`)
	ex, _ = newRoutesServerExchange(t, isolated)
	got, err = ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.PerpetualSwap, Pair: testPerpetualPair})
	require.NoError(t, err, "GetFuturesPositionSummary must not error for an isolated position")
	exp = &futures.PositionSummary{
		Pair:                         testPerpetualPair,
		Asset:                        asset.PerpetualSwap,
		MarginType:                   margin.Isolated,
		CollateralMode:               collateral.MultiMode,
		Currency:                     currency.USD,
		AvailableEquity:              decimal.MustFromString("0.4"),
		CashBalance:                  decimal.MustFromString("5.4"),
		NotionalLeverage:             numberDecimal(0.4),
		MarginBalance:                decimal.MustFromString("5.397"),
		IsolatedMargin:               decimal.MustFromString("5.397"),
		NotionalSize:                 decimal.MustFromString("0.0002").Abs().Mul(numberDecimal(80819.5)),
		Leverage:                     numberDecimal(2),
		MaintenanceMarginRequirement: decimal.MustFromString("1.35"),
		InitialMarginRequirement:     decimal.MustFromString("2.7"),
		MarkPrice:                    numberDecimal(80819.5),
		CurrentSize:                  decimal.MustFromString("0.0002"),
		ContractSettlementType:       futures.Linear,
		AverageOpenPrice:             decimal.MustFromString("10.959000").Div(decimal.MustFromString("0.0002")).Abs(),
		UnrealisedPNL:                decimal.MustFromString("-0.003000"),
		FreeCollateral:               decimal.MustFromString("0.4"),
		TotalCollateral:              decimal.MustFromString("5.4"),
	}
	assert.Equal(t, exp, got, "GetFuturesPositionSummary should summarise an isolated position with its own margin, margin requirements and leverage")

	orphan := maps.Clone(isolated)
	orphan["private/user-balance"] = testResult(`{"data":[{"instrument_name":"USD","isolated_positions":[]}]}`)
	ex, _ = newRoutesServerExchange(t, orphan)
	_, err = ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.PerpetualSwap, Pair: testPerpetualPair})
	assert.ErrorIs(t, err, errNoIsolatedPosition, "GetFuturesPositionSummary should error for an isolated position the balance does not hold")

	ex = newResponseServerExchange(t, `{"id":1,"method":"private/get-positions","code":0,"result":{"data":[]}}`)
	_, err = ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.PerpetualSwap, Pair: testPerpetualPair})
	assert.ErrorIs(t, err, futures.ErrNoPositionsFound, "GetFuturesPositionSummary should error without a position")
}

func TestGetFuturesPositionOrders(t *testing.T) {
	t.Parallel()
	_, err := e.GetFuturesPositionOrders(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "GetFuturesPositionOrders must refuse a nil request")
	_, err = e.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.PerpetualSwap})
	require.ErrorIs(t, err, currency.ErrCurrencyPairsEmpty, "GetFuturesPositionOrders must refuse a request without pairs")
	t.Run("a window starting before the order history Crypto.com keeps", func(t *testing.T) {
		t.Parallel()
		const day = 24 * time.Hour
		refuser, refused := newRoutesServerExchange(t, nil)
		for _, a := range []asset.Item{asset.PerpetualSwap, asset.Futures} {
			_, err := refuser.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: a, Pairs: currency.Pairs{testPair(t, a)}, StartDate: time.Now().Add(-210 * day), EndDate: time.Now().Add(-200 * day)})
			assert.ErrorIsf(t, err, futures.ErrOrderHistoryTooLarge, "GetFuturesPositionOrders should refuse a %s start date before the order history kept", a)
		}
		r := &futures.PositionsRequest{Asset: asset.PerpetualSwap, Pairs: currency.Pairs{testPerpetualPair, perpETHUSD}, StartDate: time.Now().Add(-210 * day), EndDate: time.Now().Add(-200 * day), RespectOrderHistoryLimits: true}
		got, err := refuser.GetFuturesPositionOrders(t.Context(), r)
		require.NoError(t, err, "GetFuturesPositionOrders must not error for a window before the order history kept when the request respects the limits")
		exp := []futures.PositionResponse{
			{Pair: testPerpetualPair, Asset: asset.PerpetualSwap, ContractSettlementType: futures.Linear},
			{Pair: perpETHUSD, Asset: asset.PerpetualSwap, ContractSettlementType: futures.Linear},
		}
		assert.Equal(t, exp, got, "GetFuturesPositionOrders should return each pair with no orders for a window before the order history kept")
		old := time.Now().Add(-200 * day)
		for _, window := range []struct {
			start, end time.Time
			err        error
		}{
			{old, old.Add(-10 * day), common.ErrStartAfterEnd},
			{old, old, common.ErrStartEqualsEnd},
		} {
			r = &futures.PositionsRequest{Asset: asset.PerpetualSwap, Pairs: currency.Pairs{testPerpetualPair}, StartDate: window.start, EndDate: window.end, RespectOrderHistoryLimits: true}
			_, err = refuser.GetFuturesPositionOrders(t.Context(), r)
			assert.ErrorIs(t, err, window.err, "GetFuturesPositionOrders should refuse a window before the order history kept that ends before it starts, or as it starts")
		}
		defaultWindow := &futures.PositionsRequest{Asset: asset.PerpetualSwap, Pairs: currency.Pairs{testPerpetualPair}, EndDate: time.Now().Add(-200 * day)}
		_, err = refuser.GetFuturesPositionOrders(t.Context(), defaultWindow)
		assert.ErrorIs(t, err, futures.ErrOrderHistoryTooLarge, "GetFuturesPositionOrders should refuse a default window before the order history kept")
		defaultWindow.RespectOrderHistoryLimits = true
		got, err = refuser.GetFuturesPositionOrders(t.Context(), defaultWindow)
		require.NoError(t, err, "GetFuturesPositionOrders must not error for a default window before the order history kept when the request respects the limits")
		assert.Equal(t, exp[:1], got, "GetFuturesPositionOrders should return the pair with no orders for a default window before the order history kept")
		for _, respect := range []bool{false, true} {
			_, err = refuser.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.PerpetualSwap, Pairs: currency.Pairs{testPerpetualPair}, StartDate: time.Unix(0, 0), RespectOrderHistoryLimits: respect})
			assert.ErrorIsf(t, err, common.ErrDateUnset, "GetFuturesPositionOrders should refuse a start date at the Unix epoch whether or not the request respects the limits, here %t", respect)
		}
		assert.Empty(t, refused(), "GetFuturesPositionOrders should send no request for a window it refuses or that holds no order kept")

		requestStarts := func(requests []testRequest) map[string]time.Time {
			starts := make(map[string]time.Time)
			for i := range requests {
				var params map[string]any
				require.NoError(t, json.Unmarshal([]byte(requests[i].Params), &params), "a history request's params must decode")
				nanos, err := strconv.ParseInt(fmt.Sprint(params["start_time"]), 10, 64)
				require.NoError(t, err, "a history request's start time must parse")
				if first, ok := starts[requests[i].Method]; !ok || time.Unix(0, nanos).Before(first) {
					starts[requests[i].Method] = time.Unix(0, nanos)
				}
			}
			return starts
		}
		historyRoutes := map[string]testRoute{
			"private/get-order-history":          testResult(`{"data":[]}`),
			"private/advanced/get-order-history": testResult(`{"data":[]}`),
		}
		historyEx, history := newRoutesServerExchange(t, historyRoutes)
		start := time.Now().Add(-200 * day)
		earliest := time.Now().Add(-180 * day)
		r = &futures.PositionsRequest{Asset: asset.PerpetualSwap, Pairs: currency.Pairs{testPerpetualPair}, StartDate: start, EndDate: time.Now().Add(-179 * day), RespectOrderHistoryLimits: true}
		_, err = historyEx.GetFuturesPositionOrders(t.Context(), r)
		latest := time.Now().Add(-180 * day)
		require.NoError(t, err, "GetFuturesPositionOrders must not error for a window starting before the order history kept when the request respects the limits")
		assert.Equal(t, start, r.StartDate, "GetFuturesPositionOrders should leave the request's start date as given")
		starts := requestStarts(history())
		for _, method := range []string{"private/get-order-history", "private/advanced/get-order-history"} {
			require.Containsf(t, starts, method, "GetFuturesPositionOrders must request the part of the window the order history keeps from %s", method)
			assert.WithinRangef(t, starts[method], earliest, latest, "GetFuturesPositionOrders should request %s from the start of the order history kept", method)
		}

		// Two days of order history kept, so a window moved up, then ended at the time it was moved up from, takes two
		// requests on each order history
		for _, to := range []struct {
			name string
			end  time.Time
		}{{"now", time.Time{}}, {"past now", time.Now().Add(time.Hour)}} {
			spanEx, spans := newRoutesServerExchange(t, historyRoutes)
			spanEx.Features.Supports.MaximumOrderHistory = 2 * day
			_, err = spanEx.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.PerpetualSwap, Pairs: currency.Pairs{testPerpetualPair}, StartDate: time.Now().Add(-10 * day), EndDate: to.end, RespectOrderHistoryLimits: true})
			require.NoErrorf(t, err, "GetFuturesPositionOrders must not error for a window to %s starting before the order history kept when the request respects the limits", to.name)
			perHistory := make(map[string]int)
			for _, request := range spans() {
				perHistory[request.Method]++
			}
			assert.Equalf(t, map[string]int{"private/get-order-history": 2, "private/advanced/get-order-history": 2}, perHistory, "GetFuturesPositionOrders should request each day of the order history kept once on each order history, for a window to %s", to.name)
		}

		defaultEx, defaults := newRoutesServerExchange(t, historyRoutes)
		end := time.Now()
		_, err = defaultEx.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.PerpetualSwap, Pairs: currency.Pairs{testPerpetualPair}, EndDate: end, RespectOrderHistoryLimits: true})
		require.NoError(t, err, "GetFuturesPositionOrders must not error without a start date")
		defaultStarts := requestStarts(defaults())
		require.Len(t, defaultStarts, 2, "GetFuturesPositionOrders must request both order histories without a start date")
		for method, first := range defaultStarts {
			assert.Truef(t, first.Equal(end.Add(-24*time.Hour)), "GetFuturesPositionOrders should request %s for the day before the end date without a start date, not from %s", method, first)
		}
	})
	// A bubble's clock stands still, so the dates a case takes from it are the time GetFuturesPositionOrders reads, and
	// each window is checked exactly. The clock is moved off the midnight it starts at, so a window rounded to the day or
	// to the second is not the one asked for
	const day = 24 * time.Hour
	const kept = 180 * day
	for _, tc := range []struct {
		name    string
		request func(now time.Time) *futures.PositionsRequest
		kept    time.Duration
		err     error
		windows [][2]time.Duration
	}{
		{
			name:    "no dates, requested for the day before now",
			request: func(time.Time) *futures.PositionsRequest { return &futures.PositionsRequest{} },
			windows: [][2]time.Duration{{-day, 0}},
		},
		{
			name: "an end date alone, requested for the day before it",
			request: func(now time.Time) *futures.PositionsRequest {
				return &futures.PositionsRequest{EndDate: now.Add(-3 * time.Hour)}
			},
			windows: [][2]time.Duration{{-day - 3*time.Hour, -3 * time.Hour}},
		},
		{
			name: "a future end date, requested to now",
			request: func(now time.Time) *futures.PositionsRequest {
				return &futures.PositionsRequest{StartDate: now.Add(-2 * time.Hour), EndDate: now.Add(time.Hour)}
			},
			windows: [][2]time.Duration{{-2 * time.Hour, 0}},
		},
		{
			name: "an end date alone whose day starts before the order history kept, refused",
			request: func(now time.Time) *futures.PositionsRequest {
				return &futures.PositionsRequest{EndDate: now.Add(-kept + 6*time.Hour)}
			},
			err: futures.ErrOrderHistoryTooLarge,
		},
		{
			name: "an end date alone whose day starts before the order history kept, moved up",
			request: func(now time.Time) *futures.PositionsRequest {
				return &futures.PositionsRequest{EndDate: now.Add(-kept + 6*time.Hour), RespectOrderHistoryLimits: true}
			},
			windows: [][2]time.Duration{{-kept, -kept + 6*time.Hour}},
		},
		{
			name: "a start before the order history kept, moved up and requested a day at a time to now",
			request: func(now time.Time) *futures.PositionsRequest {
				return &futures.PositionsRequest{StartDate: now.Add(-10 * day), RespectOrderHistoryLimits: true}
			},
			kept:    2 * day,
			windows: [][2]time.Duration{{-day, 0}, {-2 * day, -day}},
		},
		{
			name: "a start before the order history kept and a future end date, moved up and requested a day at a time to now",
			request: func(now time.Time) *futures.PositionsRequest {
				return &futures.PositionsRequest{StartDate: now.Add(-10 * day), EndDate: now.Add(time.Hour), RespectOrderHistoryLimits: true}
			},
			kept:    2 * day,
			windows: [][2]time.Duration{{-day, 0}, {-2 * day, -day}},
		},
		{
			name: "a dated futures start before the order history kept, moved up",
			request: func(now time.Time) *futures.PositionsRequest {
				return &futures.PositionsRequest{Asset: asset.Futures, Pairs: currency.Pairs{testFuturesPair}, StartDate: now.Add(-10 * day), RespectOrderHistoryLimits: true}
			},
			kept:    2 * day,
			windows: [][2]time.Duration{{-day, 0}, {-2 * day, -day}},
		},
		{
			name: "a start at the limit of the order history kept",
			request: func(now time.Time) *futures.PositionsRequest {
				return &futures.PositionsRequest{StartDate: now.Add(-kept), EndDate: now.Add(-kept + time.Hour)}
			},
			windows: [][2]time.Duration{{-kept, -kept + time.Hour}},
		},
		{
			name: "a start a nanosecond before the limit of the order history kept, refused",
			request: func(now time.Time) *futures.PositionsRequest {
				return &futures.PositionsRequest{StartDate: now.Add(-kept - 1), EndDate: now.Add(-kept + time.Hour)}
			},
			err: futures.ErrOrderHistoryTooLarge,
		},
		{
			name: "a start a nanosecond before the limit of the order history kept, moved up",
			request: func(now time.Time) *futures.PositionsRequest {
				return &futures.PositionsRequest{StartDate: now.Add(-kept - 1), EndDate: now.Add(-kept + time.Hour), RespectOrderHistoryLimits: true}
			},
			windows: [][2]time.Duration{{-kept, -kept + time.Hour}},
		},
		{
			name: "a window of 500 nanoseconds to now",
			request: func(now time.Time) *futures.PositionsRequest {
				return &futures.PositionsRequest{StartDate: now.Add(-500)}
			},
			windows: [][2]time.Duration{{-500, 0}},
		},
		{
			name: "two pairs, each requested for its own instrument",
			request: func(time.Time) *futures.PositionsRequest {
				return &futures.PositionsRequest{Asset: asset.PerpetualSwap, Pairs: currency.Pairs{testPerpetualPair, perpETHUSD}}
			},
			windows: [][2]time.Duration{{-day, 0}},
		},
		{
			name: "a start in the future, refused",
			request: func(now time.Time) *futures.PositionsRequest {
				return &futures.PositionsRequest{StartDate: now.Add(time.Hour), EndDate: now.Add(2 * day)}
			},
			err: common.ErrStartAfterTimeNow,
		},
		{
			name: "a window starting now, which holds no order",
			request: func(now time.Time) *futures.PositionsRequest {
				return &futures.PositionsRequest{StartDate: now, EndDate: now.Add(time.Hour)}
			},
		},
		{
			name: "a window ending at the limit of the order history kept, which holds no order",
			request: func(now time.Time) *futures.PositionsRequest {
				return &futures.PositionsRequest{StartDate: now.Add(-kept - time.Hour), EndDate: now.Add(-kept), RespectOrderHistoryLimits: true}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				time.Sleep(13*time.Hour + 17*time.Minute + 19*time.Second + 123456789)
				now := time.Now()
				ex, received := newRoutesServerExchange(t, map[string]testRoute{
					"private/get-order-history":          testResult(`{"data":[]}`),
					"private/advanced/get-order-history": testResult(`{"data":[]}`),
				})
				if tc.kept != 0 {
					ex.Features.Supports.MaximumOrderHistory = tc.kept
				}
				r := tc.request(now)
				if r.Asset == asset.Empty {
					r.Asset, r.Pairs = asset.PerpetualSwap, currency.Pairs{testPerpetualPair}
				}
				given := *r
				given.Pairs = slices.Clone(r.Pairs)
				got, err := ex.GetFuturesPositionOrders(t.Context(), r)
				assert.Equal(t, &given, r, "GetFuturesPositionOrders should leave the request as given")
				if tc.err != nil {
					assert.ErrorIs(t, err, tc.err, "GetFuturesPositionOrders should refuse the window")
					assert.Empty(t, received(), "GetFuturesPositionOrders should send no request for a window it refuses")
					return
				}
				require.NoError(t, err, "GetFuturesPositionOrders must not error")
				require.Len(t, got, len(r.Pairs), "GetFuturesPositionOrders must return each pair asked for")
				exp := make(map[string][][2]int64)
				for i, p := range r.Pairs {
					assert.Equal(t, futures.PositionResponse{Pair: p, Asset: r.Asset, ContractSettlementType: futures.Linear, Orders: got[i].Orders}, got[i], "GetFuturesPositionOrders should return each pair asked for in order")
					assert.Empty(t, got[i].Orders, "GetFuturesPositionOrders should return no orders from empty order histories")
					for _, window := range tc.windows {
						for _, method := range []string{"private/get-order-history", "private/advanced/get-order-history"} {
							exp[method+" "+p.String()] = append(exp[method+" "+p.String()], [2]int64{now.Add(window[0]).UnixNano(), now.Add(window[1]).UnixNano()})
						}
					}
				}
				windows := make(map[string][][2]int64)
				for _, request := range received() {
					var params map[string]any
					require.NoError(t, json.Unmarshal([]byte(request.Params), &params), "an order history request's params must decode")
					var window [2]int64
					for i, field := range []string{"start_time", "end_time"} {
						window[i], err = strconv.ParseInt(fmt.Sprint(params[field]), 10, 64)
						require.NoErrorf(t, err, "an order history request's %s must parse", field)
					}
					history := request.Method + " " + fmt.Sprint(params["instrument_name"])
					windows[history] = append(windows[history], window)
				}
				assert.Equal(t, exp, windows, "GetFuturesPositionOrders should request each order history of each instrument for the window expected, newest day first")
			})
		})
	}
	t.Run("a window starting at the current time is answered, or refused as starting after it, and never as reversed", func(t *testing.T) {
		t.Parallel()
		routes := map[string]testRoute{
			"private/get-order-history":          testResult(`{"data":[]}`),
			"private/advanced/get-order-history": testResult(`{"data":[]}`),
		}
		ctx := t.Context()
		r := &futures.PositionsRequest{Asset: asset.PerpetualSwap, Pairs: currency.Pairs{testPerpetualPair}, EndDate: time.Now().Add(time.Hour)}
		var ex *Exchange
		// A start up to 3 microseconds after the clock reading just before the call, in steps of 10 nanoseconds, which
		// GetFuturesPositionOrders' own readings may or may not have reached; each exchange answers 40 calls, within its
		// test server's request limit
		for i := range 600 {
			if i%40 == 0 {
				ex, _ = newRoutesServerExchange(t, routes)
			}
			after := time.Duration(i%300) * 10 * time.Nanosecond
			r.StartDate = time.Now().Add(after)
			_, err := ex.GetFuturesPositionOrders(ctx, r)
			if err != nil {
				require.ErrorIsf(t, err, common.ErrStartAfterTimeNow, "GetFuturesPositionOrders must answer a window starting %v after the clock reading before the call, or refuse it as starting after the current time", after)
			}
		}
	})
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
	// A window, and an order created in it, within the six months of order history Crypto.com keeps, which a fixed date
	// would leave
	end := time.Now()
	created := end.Add(-6 * time.Hour).UnixMilli()
	ex := e
	if mockTests {
		ex, _ = newRoutesServerExchange(t, map[string]testRoute{
			"private/get-order-history":          testResult(`{"data":[{"order_id":"18342500","order_type":"LIMIT","side":"BUY","quantity":"0.0500","limit_price":"51283.0","avg_price":"51278.5","cumulative_quantity":"0.0500","cumulative_value":"2563.925","status":"FILLED","instrument_name":"BTCUSD-PERP","create_time":"` + strconv.FormatInt(created, 10) + `","update_time":"` + strconv.FormatInt(created+100, 10) + `"}]}`),
			"private/advanced/get-order-history": testResult(`{"data":[]}`),
		})
	}
	got, err := ex.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: asset.PerpetualSwap, Pairs: currency.Pairs{testPair(t, asset.PerpetualSwap)}, StartDate: end.Add(-12 * time.Hour), EndDate: end})
	require.NoError(t, err, "GetFuturesPositionOrders must not error")
	if !mockTests {
		return
	}
	exp := []futures.PositionResponse{{
		Pair:                   testPerpetualPair,
		Asset:                  asset.PerpetualSwap,
		ContractSettlementType: futures.Linear,
		Orders: []order.Detail{{
			Price:                51283,
			Amount:               0.05,
			AverageExecutedPrice: 51278.5,
			ExecutedAmount:       0.05,
			Cost:                 2563.925,
			CostAsset:            currency.USD,
			Exchange:             ex.Name,
			OrderID:              "18342500",
			Type:                 order.Limit,
			Side:                 order.Buy,
			Status:               order.Filled,
			AssetType:            asset.PerpetualSwap,
			Date:                 time.UnixMilli(created),
			CloseTime:            time.UnixMilli(created + 100),
			LastUpdated:          time.UnixMilli(created + 100),
			Pair:                 testPerpetualPair,
			MarginType:           margin.Multi,
			SettlementCurrency:   currency.USD,
		}},
	}}
	assert.Equal(t, exp, got, "GetFuturesPositionOrders should return the pair's orders")
}

func TestIsIsolated(t *testing.T) {
	t.Parallel()
	for id, exp := range map[string]bool{"": false, "0": false, "19848526": true} {
		t.Run(subtestName(id), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, isIsolated(id), "isIsolated should tell whether isolation ID %q names an isolated position", id)
		})
	}
}

func TestIsolatedPositionID(t *testing.T) { //nolint:tparallel // the cases run in order, before the failed request
	t.Parallel()
	const (
		isolated      = `{"quantity":"0.0002","instrument_name":"BTCUSD-PERP","type":"PERPETUAL_SWAP","isolation_id":"19848526","isolation_type":"ISOLATED_MARGIN"}`
		otherIsolated = `{"quantity":"0.01","instrument_name":"ETHUSD-PERP","type":"PERPETUAL_SWAP","isolation_id":"19848530","isolation_type":"ISOLATED_MARGIN"}`
	)
	// The cases run in order, before isolatedPositionID's failed request below
	for _, tc := range []struct {
		name      string
		positions testRoute
		exp       string
	}{
		{"an isolated position listed after the cross margin position", testPositionRoutes["private/get-positions"], "19848526"},
		{"an isolated position listed first", testResult(`{"data":[` + isolated + `,{"quantity":"-0.1984","instrument_name":"BTCUSD-PERP","type":"PERPETUAL_SWAP"}]}`), "19848526"},
		{"an isolated position listed after another instrument's", testResult(`{"data":[` + otherIsolated + `,` + isolated + `]}`), "19848526"},
		{"a cross margin position of isolation ID 0", testResult(`{"data":[{"quantity":"-0.1984","instrument_name":"BTCUSD-PERP","type":"PERPETUAL_SWAP","isolation_id":"0"}]}`), ""},
		{"a cross margin position without an isolation ID", testResult(`{"data":[{"quantity":"-0.1984","instrument_name":"BTCUSD-PERP","type":"PERPETUAL_SWAP"}]}`), ""},
		{"another instrument's isolated position", testResult(`{"data":[` + otherIsolated + `]}`), ""},
		{"no position", testResult(`{"data":[]}`), ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ex, received := newRoutesServerExchange(t, map[string]testRoute{"private/get-positions": tc.positions})
			got, err := ex.isolatedPositionID(t.Context(), "BTCUSD-PERP")
			require.NoErrorf(t, err, "isolatedPositionID must not error for %s", tc.name)
			assert.Equalf(t, tc.exp, got, "isolatedPositionID should return the isolation ID of the instrument's isolated position, if any, for %s", tc.name)
			assert.Equalf(t, []testRequest{{Method: "private/get-positions", Params: `{"instrument_name":"BTCUSD-PERP"}`}}, received(), "isolatedPositionID should request the instrument's positions for %s", tc.name)
		})
	}
	_, err := newUnavailableServerExchange(t).isolatedPositionID(t.Context(), "BTCUSD-PERP")
	assert.ErrorIs(t, err, request.ErrBadStatus, "isolatedPositionID should return the error requesting the positions")
}

func TestIsolatedPosition(t *testing.T) {
	t.Parallel()
	ex, received := newRoutesServerExchange(t, testPositionRoutes)
	got, err := ex.isolatedPosition(t.Context(), "BTCUSD-PERP")
	require.NoError(t, err, "isolatedPosition must not error")
	exp := &IsolatedPositionBalance{
		InstrumentName:         "USD",
		TotalAvailableBalance:  preciseNumber("0.4"),
		TotalMarginBalance:     preciseNumber("5.397"),
		TotalInitialMargin:     preciseNumber("2.7"),
		TotalMaintenanceMargin: preciseNumber("1.35"),
		TotalCashBalance:       preciseNumber("5.4"),
		TotalCollateralValue:   preciseNumber("5.4"),
		TotalEffectiveLeverage: 0.4,
		IsolationID:            "19848526",
		Leverage:               2,
		IsolationType:          "ISOLATED_MARGIN",
	}
	assert.Equal(t, exp, got, "isolatedPosition should return the balance of the instrument's isolated position, found by its isolation ID")
	lookups := []testRequest{
		{Method: "private/get-positions", Params: `{"instrument_name":"BTCUSD-PERP"}`},
		{Method: "private/user-balance", Params: `{}`},
	}
	assert.Equal(t, lookups, received(), "isolatedPosition should look up the instrument's positions, then the account's balance")

	_, err = newUnavailableServerExchange(t).isolatedPosition(t.Context(), "BTCUSD-PERP")
	assert.ErrorIs(t, err, request.ErrBadStatus, "isolatedPosition should return the error requesting the positions")

	cross := maps.Clone(testPositionRoutes)
	cross["private/get-positions"] = testResult(`{"data":[{"quantity":"-0.1984","instrument_name":"BTCUSD-PERP","type":"PERPETUAL_SWAP","isolation_id":"0"}]}`)
	ex, received = newRoutesServerExchange(t, cross)
	_, err = ex.isolatedPosition(t.Context(), "BTCUSD-PERP")
	assert.ErrorIs(t, err, errNoIsolatedPosition, "isolatedPosition should error without an isolated position")
	assert.Equal(t, lookups[:1], received(), "isolatedPosition should not request the balance without an isolated position")

	balanceFails := maps.Clone(testPositionRoutes)
	balanceFails["private/user-balance"] = func(string) (string, *APIError) { return "", &APIError{Code: 50001, Message: "INTERNAL_SERVER_ERROR"} }
	ex, _ = newRoutesServerExchange(t, balanceFails)
	_, err = ex.isolatedPosition(t.Context(), "BTCUSD-PERP")
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr, "isolatedPosition must return the error requesting the balance")
	assert.Equal(t, &APIError{Code: 50001, Message: "INTERNAL_SERVER_ERROR"}, apiErr, "isolatedPosition should return Crypto.com's error requesting the balance")

	orphan := maps.Clone(testPositionRoutes)
	orphan["private/user-balance"] = testResult(`{"data":[{"instrument_name":"USD","isolated_positions":[{"instrument_name":"USD","isolation_id":"19848527","isolation_type":"ISOLATED_MARGIN","leverage":"5"}]}]}`)
	ex, received = newRoutesServerExchange(t, orphan)
	_, err = ex.isolatedPosition(t.Context(), "BTCUSD-PERP")
	assert.ErrorIs(t, err, errNoIsolatedPosition, "isolatedPosition should error for an isolated position the balance does not hold")
	assert.ErrorContains(t, err, "19848526", "isolatedPosition should name the isolated position the balance does not hold")
	assert.Equal(t, lookups, received(), "isolatedPosition should look the isolated position up in the account's balance")
}

// leverageSides are the seven sides the RPC takes by name, ClosePosition, which a Go caller can give, and none
var leverageSides = []order.Side{order.UnknownSide, order.Buy, order.Sell, order.Bid, order.Ask, order.AnySide, order.Long, order.Short, order.ClosePosition}

func TestGetLeverage(t *testing.T) {
	t.Parallel()
	_, err := e.GetLeverage(t.Context(), asset.Spot, testSpotPair, margin.Multi, order.UnknownSide)
	require.ErrorIs(t, err, futures.ErrNotFuturesAsset, "GetLeverage must refuse a spot pair")
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		got, err := e.GetLeverage(t.Context(), asset.PerpetualSwap, testPair(t, asset.PerpetualSwap), margin.Multi, order.UnknownSide)
		require.NoError(t, err, "GetLeverage must not error")
		if !mockTests {
			assert.Positive(t, got, "GetLeverage should return the account's leverage")
			return
		}
		assert.Equal(t, 20.0, got, "GetLeverage should return the account's leverage for a cross margin position")
	})

	ex, _ := newRoutesServerExchange(t, testPositionRoutes)
	got, err := ex.GetLeverage(t.Context(), asset.PerpetualSwap, testPerpetualPair, margin.Isolated, order.UnknownSide)
	require.NoError(t, err, "GetLeverage must not error for an isolated position")
	assert.Equal(t, 2.0, got, "GetLeverage should return an isolated position's leverage")
	_, err = ex.GetLeverage(t.Context(), asset.PerpetualSwap, currency.NewPairWithDelimiter("ETHUSD", "PERP", currency.DashDelimiter), margin.Isolated, order.UnknownSide)
	assert.ErrorIs(t, err, errNoIsolatedPosition, "GetLeverage should error without an isolated position")

	t.Run("the contract cap limits cross margin leverage", func(t *testing.T) {
		t.Parallel()
		exch, received := newRoutesServerExchange(t, map[string]testRoute{
			"private/get-account-settings": testResult(`[{"leverage":"50"}]`),
			"public/get-instruments":       testResult(`{"data":[{"symbol":"BTCUSD-PERP","inst_type":"PERPETUAL_SWAP","max_leverage":"20","tradable":true},{"symbol":"ETHUSD-PERP","inst_type":"PERPETUAL_SWAP","max_leverage":"10","tradable":true}]}`),
		})
		got, err := exch.GetLeverage(t.Context(), asset.PerpetualSwap, testPerpetualPair, margin.Multi, order.UnknownSide)
		require.NoError(t, err, "GetLeverage must return the effective contract limit")
		assert.Equal(t, 20.0, got, "leverage should be capped by the instrument")
		assert.Equal(t, []testRequest{{Method: "private/get-account-settings", Params: `{}`}, {Method: "public/get-instruments"}}, received(), "GetLeverage should read the account's leverage and the instrument's maximum")
	})
	t.Run("the account's leverage under the contract cap", func(t *testing.T) {
		t.Parallel()
		exch, _ := newRoutesServerExchange(t, map[string]testRoute{
			"private/get-account-settings": testResult(`[{"leverage":"5"}]`),
			"public/get-instruments":       testResult(`{"data":[{"symbol":"BTCUSD-PERP","inst_type":"PERPETUAL_SWAP","max_leverage":"20","tradable":true}]}`),
		})
		got, err := exch.GetLeverage(t.Context(), asset.PerpetualSwap, testPerpetualPair, margin.Multi, order.UnknownSide)
		require.NoError(t, err, "GetLeverage must not error under the contract cap")
		assert.Equal(t, 5.0, got, "the account's lower leverage should apply")
	})
	for name, mt := range map[string]margin.Type{"an unset": margin.Unset, "a cross": margin.Multi} {
		for a, p := range map[asset.Item]currency.Pair{asset.PerpetualSwap: testPerpetualPair, asset.Futures: testFuturesPair} {
			// The least and the most account leverage Crypto.com takes, one between and one above 50, each no higher than the cap
			for _, leverage := range []uint64{1, 5, 75, 100} {
				t.Run(fmt.Sprintf("%s reads an account leverage of %d no higher than its contract cap on %s margin type", a, leverage, name), func(t *testing.T) {
					t.Parallel()
					// Instruments with lower caps than the one read are listed before and after it, a spot pair and another expiry
					// among them
					exch, _ := newRoutesServerExchange(t, map[string]testRoute{
						"private/get-account-settings": testResult(`[{"leverage":"` + strconv.FormatUint(leverage, 10) + `"}]`),
						"public/get-instruments":       testResult(`{"data":[{"symbol":"ETHUSD-PERP","inst_type":"PERPETUAL_SWAP","max_leverage":"2","tradable":true},{"symbol":"BTC_USD","inst_type":"CCY_PAIR","max_leverage":"3","tradable":true},{"symbol":"BTCUSD-PERP","inst_type":"PERPETUAL_SWAP","max_leverage":"100","tradable":true},{"symbol":"BTCUSD-260925","inst_type":"FUTURE","max_leverage":"20","tradable":true,"underlying_symbol":"BTCUSD-INDEX"},{"symbol":"BTCUSD-261030","inst_type":"FUTURE","max_leverage":"100","tradable":true,"underlying_symbol":"BTCUSD-INDEX"},{"symbol":"SOLUSD-PERP","inst_type":"PERPETUAL_SWAP","max_leverage":"4","tradable":true}]}`),
					})
					got, err := exch.GetLeverage(t.Context(), a, p, mt, order.UnknownSide)
					require.NoErrorf(t, err, "GetLeverage must not error for a %s pair on %s margin type", a, name)
					assert.Equalf(t, float64(leverage), got, "GetLeverage should return the account's leverage for a %s pair on %s margin type", a, name)
				})
			}
		}
	}
	for _, tc := range []struct {
		name        string
		instruments string
		err         error
	}{
		{"an instrument missing from the catalogue", `{"data":[{"symbol":"ETHUSD-PERP","max_leverage":"20"}]}`, errInstrumentNotFound},
		{"an instrument without a maximum leverage", `{"data":[{"symbol":"BTCUSD-PERP"}]}`, errNoMaximumLeverage},
		{"an instrument whose maximum leverage is not a number", `{"data":[{"symbol":"BTCUSD-PERP","max_leverage":"NaN"}]}`, types.ErrNonFiniteNumber},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			exch, _ := newRoutesServerExchange(t, map[string]testRoute{
				"private/get-account-settings": testResult(`[{"leverage":"50"}]`),
				"public/get-instruments":       testResult(tc.instruments),
			})
			_, err := exch.GetLeverage(t.Context(), asset.PerpetualSwap, testPerpetualPair, margin.Multi, order.UnknownSide)
			assert.ErrorIs(t, err, tc.err, "GetLeverage should refuse an instrument it cannot cap")
		})
	}
	t.Run("the instrument catalogue's failure", func(t *testing.T) {
		t.Parallel()
		exch, _ := newRoutesServerExchange(t, map[string]testRoute{
			"private/get-account-settings": testResult(`[{"leverage":"50"}]`),
			"public/get-instruments":       func(string) (string, *APIError) { return "", &APIError{Code: 50001, Message: "INTERNAL_SERVER_ERROR"} },
		})
		_, err := exch.GetLeverage(t.Context(), asset.PerpetualSwap, testPerpetualPair, margin.Multi, order.UnknownSide)
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "GetLeverage must return the catalogue's failure")
		assert.Equal(t, &APIError{Code: 50001, Message: "INTERNAL_SERVER_ERROR"}, apiErr, "GetLeverage should return the catalogue's error")
	})
	for _, tc := range []struct {
		leverage string
		err      error
	}{
		{"NaN", types.ErrNonFiniteNumber},
		{"-5", errInvalidAccountLeverage},
		{"0.5", errInvalidAccountLeverage},
		{"101", errInvalidAccountLeverage},
	} {
		t.Run("refuses an account leverage of "+tc.leverage, func(t *testing.T) {
			t.Parallel()
			exch, received := newRoutesServerExchange(t, map[string]testRoute{
				"private/get-account-settings": testResult(`[{"leverage":"` + tc.leverage + `"}]`),
				"public/get-instruments":       testResult(`{"data":[{"symbol":"BTCUSD-PERP","inst_type":"PERPETUAL_SWAP","max_leverage":"20","tradable":true}]}`),
			})
			got, err := exch.GetLeverage(t.Context(), asset.PerpetualSwap, testPerpetualPair, margin.Multi, order.UnknownSide)
			assert.ErrorIsf(t, err, tc.err, "GetLeverage should refuse an account leverage of %s", tc.leverage)
			assert.Zerof(t, got, "GetLeverage should return no leverage for an account leverage of %s", tc.leverage)
			assert.Lenf(t, received(), 1, "GetLeverage should not read the instruments after an account leverage of %s", tc.leverage)
		})
	}
	for name, mt := range map[string]margin.Type{"an unset": margin.Unset, "a cross": margin.Multi, "an isolated": margin.Isolated} {
		t.Run("refuses an empty pair on "+name+" margin type before any request", func(t *testing.T) {
			t.Parallel()
			refuser, refused := newRoutesServerExchange(t, nil)
			got, err := refuser.GetLeverage(t.Context(), asset.PerpetualSwap, currency.EMPTYPAIR, mt, order.UnknownSide)
			assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "GetLeverage should refuse an empty pair")
			assert.Zero(t, got, "GetLeverage should return no leverage for an empty pair")
			assert.Empty(t, refused(), "GetLeverage should send no request for an empty pair")
		})
	}

	derivatives := map[asset.Item]currency.Pair{asset.PerpetualSwap: testPerpetualPair, asset.Futures: testFuturesPair}
	for a, p := range derivatives {
		t.Run(a.String()+" refuses the margin types it does not trade on before any request", func(t *testing.T) {
			t.Parallel()
			refuser, refused := newRoutesServerExchange(t, nil)
			// The margin types share one exchange, whose requests each case counts, so they run in turn
			for mt := margin.Type(0); ; mt++ {
				if mt != margin.Unset && mt != margin.Multi && mt != margin.Isolated {
					t.Run(fmt.Sprintf("margin type %d", mt), func(t *testing.T) {
						for _, side := range leverageSides {
							for _, pair := range []currency.Pair{p, currency.EMPTYPAIR} {
								sent := len(refused())
								got, err := refuser.GetLeverage(t.Context(), a, pair, mt, side)
								assert.ErrorIsf(t, err, margin.ErrMarginTypeUnsupported, "GetLeverage should refuse %q on margin type %d for side %s", pair, mt, side)
								assert.Zerof(t, got, "GetLeverage should return no leverage for %q on margin type %d for side %s", pair, mt, side)
								assert.Lenf(t, refused(), sent, "GetLeverage should send no request for %q on margin type %d for side %s", pair, mt, side)
							}
						}
					})
				}
				if mt == math.MaxUint8 {
					break
				}
			}
		})
		for name, mt := range map[string]margin.Type{"an unset": margin.Unset, "a cross": margin.Multi} {
			t.Run(a.String()+" reads the cross margin leverage on "+name+" margin type", func(t *testing.T) {
				t.Parallel()
				exch, received := newRoutesServerExchange(t, map[string]testRoute{
					"private/get-account-settings": testResult(`[{"leverage":"50"}]`),
					"public/get-instruments":       testResult(`{"data":[{"symbol":"BTCUSD-PERP","inst_type":"PERPETUAL_SWAP","max_leverage":"20","tradable":true},{"symbol":"BTCUSD-261030","inst_type":"FUTURE","max_leverage":"6","tradable":true}]}`),
				})
				// The account's leverage is above both instruments' maximums, so each is capped by its own
				capped := map[asset.Item]float64{asset.PerpetualSwap: 20, asset.Futures: 6}[a]
				for _, side := range leverageSides {
					sent := len(received())
					got, err := exch.GetLeverage(t.Context(), a, p, mt, side)
					require.NoErrorf(t, err, "GetLeverage must not error for a %s pair on %s margin type for side %s", a, name, side)
					assert.Equalf(t, capped, got, "GetLeverage should return the cross margin leverage for a %s pair on %s margin type for side %s", a, name, side)
					assert.Equalf(t, []testRequest{{Method: "private/get-account-settings", Params: `{}`}, {Method: "public/get-instruments"}}, received()[sent:], "GetLeverage should read the account's leverage for a %s pair on %s margin type for side %s", a, name, side)
				}
			})
		}
	}
	t.Run("a dated future's isolated position", func(t *testing.T) {
		t.Parallel()
		exch, received := newRoutesServerExchange(t, map[string]testRoute{
			"private/get-positions": testResult(`{"data":[{"instrument_name":"BTCUSD-261030","type":"FUTURE","quantity":"0.0002","isolation_id":"19848526","isolation_type":"ISOLATED_MARGIN"}]}`),
			"private/user-balance":  testPositionRoutes["private/user-balance"],
		})
		for _, side := range leverageSides {
			sent := len(received())
			got, err := exch.GetLeverage(t.Context(), asset.Futures, testFuturesPair, margin.Isolated, side)
			require.NoErrorf(t, err, "GetLeverage must not error for a dated future's isolated position for side %s", side)
			assert.Equalf(t, 2.0, got, "GetLeverage should return a dated future's isolated position's leverage for side %s", side)
			assert.Equalf(t, []testRequest{{Method: "private/get-positions", Params: `{"instrument_name":"BTCUSD-261030"}`}, {Method: "private/user-balance", Params: `{}`}}, received()[sent:], "GetLeverage should read a dated future's isolated position for side %s", side)
		}
	})
}

func TestSetLeverage(t *testing.T) {
	t.Parallel()
	require.ErrorIs(t, e.SetLeverage(t.Context(), asset.Spot, testSpotPair, margin.Multi, 2, order.UnknownSide), futures.ErrNotFuturesAsset, "SetLeverage must refuse a spot pair")
	require.ErrorIs(t, e.SetLeverage(t.Context(), asset.PerpetualSwap, testPerpetualPair, margin.Multi, 2.5, order.UnknownSide), errLeverageNotWhole, "SetLeverage must refuse an account leverage that is not a whole number")
	t.Run("refuses an isolated position's leverage without its pair before any request", func(t *testing.T) {
		t.Parallel()
		refuser, refused := newRoutesServerExchange(t, nil)
		for _, a := range []asset.Item{asset.PerpetualSwap, asset.Futures} {
			for _, side := range leverageSides {
				assert.ErrorIsf(t, refuser.SetLeverage(t.Context(), a, currency.EMPTYPAIR, margin.Isolated, 7, side), currency.ErrCurrencyPairEmpty, "SetLeverage should refuse a %s isolated position's leverage without its pair for side %s", a, side)
			}
		}
		assert.Empty(t, refused(), "SetLeverage should send no request for an isolated position without its pair")
	})
	derivatives := map[asset.Item]currency.Pair{asset.PerpetualSwap: testPerpetualPair, asset.Futures: testFuturesPair}
	for a, p := range derivatives {
		t.Run(a.String()+" refuses the margin types it does not trade on before any request", func(t *testing.T) {
			t.Parallel()
			refuser, refused := newRoutesServerExchange(t, nil)
			// The margin types share one exchange, whose requests each case counts, so they run in turn
			for mt := margin.Type(0); ; mt++ {
				if mt != margin.Unset && mt != margin.Multi && mt != margin.Isolated {
					t.Run(fmt.Sprintf("margin type %d", mt), func(t *testing.T) {
						for _, side := range leverageSides {
							for _, pair := range []currency.Pair{p, currency.EMPTYPAIR} {
								for _, leverage := range []float64{0, 1, 7} {
									sent := len(refused())
									err := refuser.SetLeverage(t.Context(), a, pair, mt, leverage, side)
									assert.ErrorIsf(t, err, margin.ErrMarginTypeUnsupported, "SetLeverage should refuse leverage %v for %q on margin type %d for side %s", leverage, pair, mt, side)
									assert.Lenf(t, refused(), sent, "SetLeverage should send no request for leverage %v for %q on margin type %d for side %s", leverage, pair, mt, side)
								}
							}
						}
					})
				}
				if mt == math.MaxUint8 {
					break
				}
			}
		})
		for name, mt := range map[string]margin.Type{"an unset": margin.Unset, "a cross": margin.Multi} {
			t.Run(a.String()+" sets the account's leverage on "+name+" margin type", func(t *testing.T) {
				t.Parallel()
				exch, received := newRoutesServerExchange(t, map[string]testRoute{
					"private/get-accounts":            testResult(`{"this_account":{"uuid":"52e7c00f-1324-5a6a-bf6e-de445bde21a5"}}`),
					"private/change-account-leverage": testResult(""),
				})
				// The account's leverage names no pair, so a request without one sets it too
				for _, side := range leverageSides {
					for _, pair := range []currency.Pair{p, currency.EMPTYPAIR} {
						for _, leverage := range []uint64{1, 7} {
							sent := len(received())
							require.NoErrorf(t, exch.SetLeverage(t.Context(), a, pair, mt, float64(leverage), side), "SetLeverage must not error for leverage %d for %q on %s margin type for side %s", leverage, pair, name, side)
							exp := []testRequest{{Method: "private/get-accounts", Params: `{}`}, {Method: "private/change-account-leverage", Params: `{"account_id":"52e7c00f-1324-5a6a-bf6e-de445bde21a5","leverage":` + strconv.FormatUint(leverage, 10) + `}`}}
							assert.Equalf(t, exp, received()[sent:], "SetLeverage should set the account's leverage to %d for %q on %s margin type for side %s", leverage, pair, name, side)
						}
					}
				}
				sent := len(received())
				require.NoErrorf(t, exch.SetLeverage(t.Context(), a, p, mt, maxAccountLeverage, order.UnknownSide), "SetLeverage must not error for the account's maximum leverage on %s margin type", name)
				exp := []testRequest{{Method: "private/get-accounts", Params: `{}`}, {Method: "private/change-account-leverage", Params: `{"account_id":"52e7c00f-1324-5a6a-bf6e-de445bde21a5","leverage":100}`}}
				assert.Equalf(t, exp, received()[sent:], "SetLeverage should set the account's leverage to its maximum on %s margin type", name)
				assert.ErrorIsf(t, exch.SetLeverage(t.Context(), a, p, mt, maxAccountLeverage+1, order.UnknownSide), errInvalidLeverage, "SetLeverage should refuse an account leverage above its maximum on %s margin type", name)
			})
		}
	}
	t.Run("a dated future's isolated position", func(t *testing.T) {
		t.Parallel()
		exch, received := newRoutesServerExchange(t, map[string]testRoute{
			"private/get-positions":                   testResult(`{"data":[{"instrument_name":"BTCUSD-261030","type":"FUTURE","quantity":"0.0002","isolation_id":"19848526","isolation_type":"ISOLATED_MARGIN"}]}`),
			"private/user-balance":                    testPositionRoutes["private/user-balance"],
			"private/change-isolated-margin-leverage": testResult(""),
		})
		for _, side := range leverageSides {
			sent := len(received())
			require.NoErrorf(t, exch.SetLeverage(t.Context(), asset.Futures, testFuturesPair, margin.Isolated, 3, side), "SetLeverage must not error for a dated future's isolated position for side %s", side)
			assert.Equalf(t, []testRequest{
				{Method: "private/get-positions", Params: `{"instrument_name":"BTCUSD-261030"}`},
				{Method: "private/user-balance", Params: `{}`},
				{Method: "private/change-isolated-margin-leverage", Params: `{"isolation_id":"19848526","leverage":"3"}`},
			}, received()[sent:], "SetLeverage should set a dated future's isolated position's leverage for side %s", side)
		}
	})
	routes := maps.Clone(testPositionRoutes)
	routes["private/get-accounts"] = testResult(`{"this_account":{"uuid":"52e7c00f-1324-5a6a-bf6e-de445bde21a5"}}`)
	routes["private/change-account-leverage"] = testResult("")
	routes["private/change-isolated-margin-leverage"] = testResult("")
	ex := e
	var received func() []testRequest
	if mockTests {
		ex, received = newRoutesServerExchange(t, routes)
	}
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	leverage := 10.0
	if !mockTests {
		// Setting the leverage the account has leaves its settings as they were
		settings, err := e.GetAccountSettings(t.Context())
		require.NoError(t, err, "GetAccountSettings must not error")
		require.NotEmpty(t, settings, "GetAccountSettings must return the account's settings")
		leverage = settings[0].Leverage.Float64()
	}
	require.NoError(t, ex.SetLeverage(t.Context(), asset.PerpetualSwap, testPerpetualPair, margin.Multi, leverage, order.UnknownSide), "SetLeverage must not error")
	// The isolated case needs an isolated position, which the live tests do not open
	if !mockTests {
		return
	}
	require.NoError(t, ex.SetLeverage(t.Context(), asset.PerpetualSwap, testPerpetualPair, margin.Isolated, 3.5, order.UnknownSide), "SetLeverage must not error for an isolated position")
	exp := []testRequest{
		{Method: "private/get-accounts", Params: `{}`},
		{Method: "private/change-account-leverage", Params: `{"account_id":"52e7c00f-1324-5a6a-bf6e-de445bde21a5","leverage":10}`},
		{Method: "private/get-positions", Params: `{"instrument_name":"BTCUSD-PERP"}`},
		{Method: "private/user-balance", Params: `{}`},
		{Method: "private/change-isolated-margin-leverage", Params: `{"isolation_id":"19848526","leverage":"3.5"}`},
	}
	assert.Equal(t, exp, received(), "SetLeverage should set the account's leverage for cross margin positions and an isolated position's own")
}

func TestChangePositionMargin(t *testing.T) { //nolint:tparallel // the cases share e and the test's exchanges in order
	t.Parallel()
	_, err := e.ChangePositionMargin(t.Context(), nil)
	require.ErrorIs(t, err, common.ErrNilPointer, "ChangePositionMargin must refuse a nil request")
	// The refusals run in order on e, before ChangePositionMargin is called again below
	for _, tc := range []struct {
		name string
		req  *margin.PositionChangeRequest
		err  error
	}{
		{"a spot pair", &margin.PositionChangeRequest{Asset: asset.Spot}, futures.ErrNotFuturesAsset},
		{"cross margin", &margin.PositionChangeRequest{Asset: asset.PerpetualSwap, MarginType: margin.Multi}, margin.ErrMarginTypeUnsupported},
		{"no new margin", &margin.PositionChangeRequest{Asset: asset.PerpetualSwap, MarginType: margin.Isolated}, margin.ErrNewAllocatedMarginRequired},
		{"no original margin", &margin.PositionChangeRequest{Asset: asset.PerpetualSwap, MarginType: margin.Isolated, NewAllocatedMargin: 1}, margin.ErrOriginalPositionMarginRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.ChangePositionMargin(t.Context(), tc.req)
			require.ErrorIsf(t, err, tc.err, "ChangePositionMargin must refuse %s", tc.name)
		})
	}
	// gctcli's float flags parse NaN and infinities, which are refused before any request; the cases share refuser in
	// order, whose requests are checked after them
	refuser, refused := newRoutesServerExchange(t, nil)
	for _, tc := range []struct {
		name                            string
		originalMargin, allocatedMargin float64
	}{
		{"a new margin of NaN", 5.4, math.NaN()},
		{"a new margin of +Inf", 5.4, math.Inf(1)},
		{"an original margin of NaN", math.NaN(), 8},
		{"an original margin of +Inf", math.Inf(1), 8},
		{"a new margin of -Inf", 5.4, math.Inf(-1)},
		{"an original margin of -Inf", math.Inf(-1), 8},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := refuser.ChangePositionMargin(t.Context(), &margin.PositionChangeRequest{Asset: asset.PerpetualSwap, Pair: testPerpetualPair, MarginType: margin.Isolated, OriginalAllocatedMargin: tc.originalMargin, NewAllocatedMargin: tc.allocatedMargin})
			assert.ErrorIsf(t, err, errMarginNotFinite, "ChangePositionMargin should refuse %s", tc.name)
		})
	}
	assert.Empty(t, refused(), "ChangePositionMargin should send no request for a margin that is not a finite number")
	_, err = refuser.ChangePositionMargin(t.Context(), &margin.PositionChangeRequest{Asset: asset.PerpetualSwap, MarginType: margin.Isolated, OriginalAllocatedMargin: 5.4, NewAllocatedMargin: 8})
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "ChangePositionMargin should refuse a request without a pair")
	assert.Empty(t, refused(), "ChangePositionMargin should send no request without a pair")
	routes := maps.Clone(testPositionRoutes)
	routes["private/create-isolated-margin-transfer"] = testResult("")
	ex, received := newRoutesServerExchange(t, routes)
	// The margins share ex in order, whose transfers are checked after them
	for _, newMargin := range []float64{8, 3.4} {
		t.Run(strconv.FormatFloat(newMargin, 'f', -1, 64), func(t *testing.T) {
			got, err := ex.ChangePositionMargin(t.Context(), &margin.PositionChangeRequest{Asset: asset.PerpetualSwap, Pair: testPerpetualPair, MarginType: margin.Isolated, OriginalAllocatedMargin: 5.4, NewAllocatedMargin: newMargin})
			require.NoErrorf(t, err, "ChangePositionMargin must not error for a new margin of %v", newMargin)
			exp := &margin.PositionChangeResponse{Exchange: ex.Name, Pair: testPerpetualPair, Asset: asset.PerpetualSwap, AllocatedMargin: newMargin, MarginType: margin.Isolated}
			assert.Equalf(t, exp, got, "ChangePositionMargin should return the new margin of %v", newMargin)
		})
	}
	var transfers []string
	for _, r := range received() {
		if r.Method == "private/create-isolated-margin-transfer" {
			transfers = append(transfers, r.Params)
		}
	}
	assert.Equal(t, []string{
		`{"isolation_id":"19848526","direction":"CREDIT","amount":"2.6"}`,
		`{"isolation_id":"19848526","direction":"DEBIT","amount":"2"}`,
	}, transfers, "ChangePositionMargin should credit or debit the position the margin's difference")

	noIsolated := maps.Clone(routes)
	noIsolated["private/get-positions"] = testResult(`{"data":[{"quantity":"-0.1984","instrument_name":"BTCUSD-PERP","type":"PERPETUAL_SWAP","isolation_id":"0"}]}`)
	ex, received = newRoutesServerExchange(t, noIsolated)
	got, err := ex.ChangePositionMargin(t.Context(), &margin.PositionChangeRequest{Asset: asset.PerpetualSwap, Pair: testPerpetualPair, MarginType: margin.Isolated, OriginalAllocatedMargin: 5.4, NewAllocatedMargin: 8})
	assert.ErrorIs(t, err, errNoIsolatedPosition, "ChangePositionMargin should refuse a pair without an isolated position")
	assert.Nil(t, got, "ChangePositionMargin should return no response for a pair without an isolated position")
	assert.Equal(t, []testRequest{{Method: "private/get-positions", Params: `{"instrument_name":"BTCUSD-PERP"}`}}, received(), "ChangePositionMargin should transfer no margin without an isolated position")

	transferRefused := maps.Clone(routes)
	transferRefused["private/create-isolated-margin-transfer"] = func(string) (string, *APIError) {
		return "", &APIError{Code: 306, Message: "INSUFFICIENT_AVAILABLE_BALANCE"}
	}
	ex, _ = newRoutesServerExchange(t, transferRefused)
	got, err = ex.ChangePositionMargin(t.Context(), &margin.PositionChangeRequest{Asset: asset.PerpetualSwap, Pair: testPerpetualPair, MarginType: margin.Isolated, OriginalAllocatedMargin: 5.4, NewAllocatedMargin: 8})
	var apiErr *APIError
	require.ErrorAs(t, err, &apiErr, "ChangePositionMargin must return Crypto.com's refusal of the transfer")
	assert.Equal(t, &APIError{Code: 306, Message: "INSUFFICIENT_AVAILABLE_BALANCE"}, apiErr, "ChangePositionMargin should return Crypto.com's code and message")
	assert.Nil(t, got, "ChangePositionMargin should return no response for a transfer Crypto.com refuses")

	// Live, margin moves to the account's isolated position on the pair and back, leaving the position as it was
	sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
	ex = e
	if mockTests {
		ex, received = newRoutesServerExchange(t, routes)
	}
	got, err = ex.ChangePositionMargin(t.Context(), &margin.PositionChangeRequest{Asset: asset.PerpetualSwap, Pair: testPerpetualPair, MarginType: margin.Isolated, OriginalAllocatedMargin: 5.4, NewAllocatedMargin: 8})
	if !mockTests && errors.Is(err, errNoIsolatedPosition) {
		t.Skip("ChangePositionMargin needs an isolated position, which the account does not hold on the pair and the live tests do not open")
	}
	require.NoError(t, err, "ChangePositionMargin must not error")
	restore := &margin.PositionChangeRequest{Asset: asset.PerpetualSwap, Pair: testPerpetualPair, MarginType: margin.Isolated, OriginalAllocatedMargin: 8, NewAllocatedMargin: 5.4}
	// The cleanup moves the margin back only when the test stops first or Crypto.com refuses the move, as a move whose
	// answer is lost may have happened
	unrestored := true
	t.Cleanup(func() {
		if unrestored {
			_, err := ex.ChangePositionMargin(context.WithoutCancel(t.Context()), restore)
			assert.NoError(t, err, "ChangePositionMargin should move the margin the test added back")
		}
	})
	assert.Equal(t, &margin.PositionChangeResponse{Exchange: ex.Name, Pair: testPerpetualPair, Asset: asset.PerpetualSwap, AllocatedMargin: 8, MarginType: margin.Isolated}, got, "ChangePositionMargin should return the new margin")
	got, err = ex.ChangePositionMargin(t.Context(), restore)
	var restoreRefused *APIError
	unrestored = errors.As(err, &restoreRefused)
	require.NoError(t, err, "ChangePositionMargin must not error moving the margin back")
	assert.Equal(t, &margin.PositionChangeResponse{Exchange: ex.Name, Pair: testPerpetualPair, Asset: asset.PerpetualSwap, AllocatedMargin: 5.4, MarginType: margin.Isolated}, got, "ChangePositionMargin should return the original margin")
	if !mockTests {
		return
	}
	positions := testRequest{Method: "private/get-positions", Params: `{"instrument_name":"BTCUSD-PERP"}`}
	balance := testRequest{Method: "private/user-balance", Params: `{}`}
	exp := []testRequest{
		positions,
		balance,
		{Method: "private/create-isolated-margin-transfer", Params: `{"isolation_id":"19848526","direction":"CREDIT","amount":"2.6"}`},
		positions,
		balance,
		{Method: "private/create-isolated-margin-transfer", Params: `{"isolation_id":"19848526","direction":"DEBIT","amount":"2.6"}`},
	}
	assert.Equal(t, exp, received(), "ChangePositionMargin should look the position up before each transfer, crediting it the margin's difference and debiting it back")
}

// TestOrderAndAccountRequestFailures holds order and account paths to the failure of a request they make. Each row
// answers the other requests and refuses the one it names, once, so a path retrying the refusal fails its row rather than
// hangs the test
func TestOrderAndAccountRequestFailures(t *testing.T) {
	t.Parallel()
	listing := func() *order.MultiOrderRequest {
		return &order.MultiOrderRequest{AssetType: asset.Spot, Side: order.AnySide, Type: order.AnyType}
	}
	activeOrders := func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetActiveOrders(ctx, listing())
	}
	cancelAll := func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.CancelAllOrders(ctx, &order.Cancel{AssetType: asset.Spot})
	}
	orderHistory := func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetOrderHistory(ctx, listing())
	}
	positionOrders := func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetFuturesPositionOrders(ctx, &futures.PositionsRequest{Asset: asset.PerpetualSwap, Pairs: currency.Pairs{testPerpetualPair}})
	}
	positionSummary := func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetFuturesPositionSummary(ctx, &futures.PositionSummaryRequest{Asset: asset.PerpetualSwap, Pair: testPerpetualPair})
	}
	leverage := func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetLeverage(ctx, asset.PerpetualSwap, testPerpetualPair, margin.Multi, order.UnknownSide)
	}
	setLeverage := func(marginType margin.Type) func(context.Context, *Exchange) (any, error) {
		return func(ctx context.Context, ex *Exchange) (any, error) {
			return nil, ex.SetLeverage(ctx, asset.PerpetualSwap, testPerpetualPair, marginType, 2, order.UnknownSide)
		}
	}
	depositAddress := func(ctx context.Context, ex *Exchange) (any, error) {
		return ex.GetDepositAddress(ctx, currency.BTC, "", "")
	}
	// The listings answered before a refusal hold an order, so a path returning what it has despite the refusal fails its
	// row; an hour ago lies within the window a history request defaults to
	listed := testResult(`{"data":[{"order_id":"1","order_type":"LIMIT","side":"BUY","status":"ACTIVE","instrument_name":"BTC_USD","create_time":` + strconv.FormatInt(time.Now().Add(-time.Hour).UnixMilli(), 10) + `}]}`)
	open := map[string]testRoute{"private/get-open-orders": listed, "private/advanced/get-open-orders": listed}
	history := map[string]testRoute{"private/get-order-history": listed, "private/advanced/get-order-history": listed}
	for name, tc := range map[string]struct {
		routes  map[string]testRoute
		refused string
		call    func(context.Context, *Exchange) (any, error)
	}{
		"GetActiveOrders' open orders":               {open, "private/get-open-orders", activeOrders},
		"GetActiveOrders' open trigger orders":       {open, "private/advanced/get-open-orders", activeOrders},
		"CancelAllOrders' open orders":               {open, "private/get-open-orders", cancelAll},
		"GetOrderHistory's orders":                   {history, "private/get-order-history", orderHistory},
		"GetOrderHistory's trigger orders":           {history, "private/advanced/get-order-history", orderHistory},
		"GetFuturesPositionOrders' orders":           {history, "private/get-order-history", positionOrders},
		"GetFuturesPositionSummary's positions":      {testPositionRoutes, "private/get-positions", positionSummary},
		"GetFuturesPositionSummary's balances":       {testPositionRoutes, "private/user-balance", positionSummary},
		"GetFuturesPositionSummary's mark price":     {testPositionRoutes, "public/get-valuations", positionSummary},
		"GetFuturesPositionSummary's settings":       {testPositionRoutes, "private/get-account-settings", positionSummary},
		"GetLeverage's settings":                     {testPositionRoutes, "private/get-account-settings", leverage},
		"SetLeverage's accounts":                     {testPositionRoutes, "private/get-accounts", setLeverage(margin.Multi)},
		"SetLeverage's isolated position's balances": {testPositionRoutes, "private/user-balance", setLeverage(margin.Isolated)},
		"GetDepositAddress' addresses":               {map[string]testRoute{}, "private/get-deposit-address", depositAddress},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			routes := maps.Clone(tc.routes)
			routes[tc.refused] = testRefusedOnce(`{"data":[]}`)
			ex, received := newRoutesServerExchange(t, routes)
			got, err := tc.call(t.Context(), ex)
			var apiErr *APIError
			require.ErrorAsf(t, err, &apiErr, "%s must return the request's failure", name)
			assert.Equalf(t, int64(50001), apiErr.Code, "%s should return Crypto.com's refusal", name)
			assert.Zerof(t, got, "%s should return nothing beside the request's failure", name)
			var sent int
			for _, r := range received() {
				if r.Method == tc.refused {
					sent++
				}
			}
			assert.Equalf(t, 1, sent, "%s should send the refused request once, not retry it", name)
		})
	}

	// An order neither the trading methods nor the advanced order methods know reports both refusals
	ex, _ := newRoutesServerExchange(t, map[string]testRoute{
		"private/get-order-detail":          func(string) (string, *APIError) { return "", &APIError{Code: 212, Message: "INVALID_ORDERID"} },
		"private/advanced/get-order-detail": testRefusedOnce(`{}`),
	})
	got, err := ex.GetOrderInfo(t.Context(), "1", currency.EMPTYPAIR, asset.Spot)
	assert.ErrorContains(t, err, "INVALID_ORDERID", "GetOrderInfo should report the trading methods' refusal")
	assert.ErrorContains(t, err, "INTERNAL_SERVER_ERROR", "GetOrderInfo should report the advanced order methods' refusal")
	assert.Nil(t, got, "GetOrderInfo should return no order beside its refusals")
}

// TestWrapperRefusals holds the wrapper to the sentinel errors of what it cannot use: an asset, a pair or a reply
func TestWrapperRefusals(t *testing.T) {
	t.Parallel()
	listing := func(a asset.Item, pairs ...currency.Pair) *order.MultiOrderRequest {
		return &order.MultiOrderRequest{AssetType: a, Pairs: pairs, Side: order.AnySide, Type: order.AnyType}
	}
	activeOrders := func(req *order.MultiOrderRequest) func(*Exchange) error {
		return func(ex *Exchange) error {
			_, err := ex.GetActiveOrders(t.Context(), req)
			return err
		}
	}
	orderHistory := func(req *order.MultiOrderRequest) func(*Exchange) error {
		return func(ex *Exchange) error {
			_, err := ex.GetOrderHistory(t.Context(), req)
			return err
		}
	}
	positionOrders := func(a asset.Item, p currency.Pair) func(*Exchange) error {
		return func(ex *Exchange) error {
			_, err := ex.GetFuturesPositionOrders(t.Context(), &futures.PositionsRequest{Asset: a, Pairs: currency.Pairs{p}})
			return err
		}
	}
	positionSummary := func(p currency.Pair) func(*Exchange) error {
		return func(ex *Exchange) error {
			_, err := ex.GetFuturesPositionSummary(t.Context(), &futures.PositionSummaryRequest{Asset: asset.PerpetualSwap, Pair: p})
			return err
		}
	}
	leverage := func(p currency.Pair, marginType margin.Type) func(*Exchange) error {
		return func(ex *Exchange) error {
			_, err := ex.GetLeverage(t.Context(), asset.PerpetualSwap, p, marginType, order.UnknownSide)
			return err
		}
	}
	orderInfo := func(ex *Exchange) error {
		_, err := ex.GetOrderInfo(t.Context(), "1", currency.EMPTYPAIR, asset.Spot)
		return err
	}
	// An hour ago lies within the window a history request defaults to
	created := strconv.FormatInt(time.Now().Add(-time.Hour).UnixMilli(), 10)
	orders := func(instrument, side string) testRoute {
		return testResult(`{"data":[{"order_id":"1","order_type":"LIMIT","side":"` + side + `","status":"ACTIVE","instrument_name":"` + instrument + `","create_time":` + created + `}]}`)
	}
	empty := testResult(`{"data":[]}`)
	withOrders := func(method string, route testRoute) map[string]testRoute {
		routes := map[string]testRoute{"private/get-open-orders": empty, "private/advanced/get-open-orders": empty, "private/get-order-history": empty, "private/advanced/get-order-history": empty}
		routes[method] = route
		return routes
	}
	noValuation := maps.Clone(testPositionRoutes)
	noValuation["public/get-valuations"] = empty
	noSettings := maps.Clone(testPositionRoutes)
	noSettings["private/get-account-settings"] = testResult(`[]`)
	for name, tc := range map[string]struct {
		routes map[string]testRoute
		call   func(*Exchange) error
		exp    error
	}{
		"GetActiveOrders an unsupported asset":            {nil, activeOrders(listing(asset.Options)), asset.ErrNotSupported},
		"GetOrderHistory an unsupported asset":            {nil, orderHistory(listing(asset.Options)), asset.ErrNotSupported},
		"GetActiveOrders an empty pair":                   {nil, activeOrders(listing(asset.Spot, currency.EMPTYPAIR)), currency.ErrCurrencyPairEmpty},
		"GetOrderHistory an empty pair":                   {nil, orderHistory(listing(asset.Spot, currency.EMPTYPAIR)), currency.ErrCurrencyPairEmpty},
		"GetActiveOrders a malformed instrument":          {withOrders("private/get-open-orders", orders("_USD", "BUY")), activeOrders(listing(asset.Spot)), errMalformedInstrumentName},
		"GetActiveOrders an unknown side":                 {withOrders("private/get-open-orders", orders("BTC_USD", "SIDEWAYS")), activeOrders(listing(asset.Spot)), order.ErrSideIsInvalid},
		"GetOrderHistory a malformed instrument":          {withOrders("private/get-order-history", orders("_USD", "BUY")), orderHistory(listing(asset.Spot)), errMalformedInstrumentName},
		"GetOrderHistory an unknown side":                 {withOrders("private/get-order-history", orders("BTC_USD", "SIDEWAYS")), orderHistory(listing(asset.Spot)), order.ErrSideIsInvalid},
		"GetFuturesPositionOrders a spot asset":           {nil, positionOrders(asset.Spot, testSpotPair), futures.ErrNotFuturesAsset},
		"GetFuturesPositionOrders an empty pair":          {nil, positionOrders(asset.PerpetualSwap, currency.EMPTYPAIR), currency.ErrCurrencyPairEmpty},
		"GetFuturesPositionOrders a malformed instrument": {withOrders("private/get-order-history", orders("-PERP", "BUY")), positionOrders(asset.PerpetualSwap, testPerpetualPair), errMalformedInstrumentName},
		"GetOrderInfo a malformed instrument":             {map[string]testRoute{"private/get-order-detail": testResult(`{"order_id":"1","order_type":"LIMIT","side":"BUY","status":"ACTIVE","instrument_name":"_USD"}`)}, orderInfo, errMalformedInstrumentName},
		"GetFuturesPositionSummary an empty pair":         {nil, positionSummary(currency.EMPTYPAIR), currency.ErrCurrencyPairEmpty},
		"GetFuturesPositionSummary no mark price":         {noValuation, positionSummary(testPerpetualPair), common.ErrNoResponse},
		"GetLeverage an isolated position's empty pair":   {nil, leverage(currency.EMPTYPAIR, margin.Isolated), currency.ErrCurrencyPairEmpty},
		"GetLeverage no settings":                         {noSettings, leverage(testPerpetualPair, margin.Multi), common.ErrNoResponse},
		"SetLeverage an isolated position's empty pair": {nil, func(ex *Exchange) error {
			return ex.SetLeverage(t.Context(), asset.PerpetualSwap, currency.EMPTYPAIR, margin.Isolated, 2, order.UnknownSide)
		}, currency.ErrCurrencyPairEmpty},
		"UpdateTicker a reply without the instrument": {map[string]testRoute{"public/get-tickers": testResult(`{"data":[{"i":"ETH_USD","a":"1"}]}`)}, func(ex *Exchange) error {
			_, err := ex.UpdateTicker(t.Context(), testSpotPair, asset.Spot)
			return err
		}, ticker.ErrTickerNotFound},
		"GetDepositAddress a reply without an address": {map[string]testRoute{"private/get-deposit-address": testResult(`{"deposit_address_list":[]}`)}, func(ex *Exchange) error {
			_, err := ex.GetDepositAddress(t.Context(), currency.BTC, "", "")
			return err
		}, errNoDepositAddress},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex, _ := newRoutesServerExchange(t, tc.routes)
			assert.ErrorIsf(t, tc.call(ex), tc.exp, "%s should be refused", name)
		})
	}
}

func TestSetDefaults(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	ex.SetDefaults()
	assert.Equal(t, "Cryptodotcom", ex.Name, "SetDefaults should name the exchange")
	assert.True(t, ex.Enabled, "SetDefaults should enable the exchange")
	assert.False(t, ex.Verbose, "SetDefaults should leave verbose output off")
	assert.Equal(t, config.APICredentialsValidatorConfig{RequiresKey: true, RequiresSecret: true}, ex.API.CredentialsValidator, "SetDefaults should require an API key and secret")
	underscore := &currency.PairFormat{Uppercase: true, Delimiter: currency.UnderscoreDelimiter}
	dash := &currency.PairFormat{Uppercase: true, Delimiter: currency.DashDelimiter}
	expPairs := currency.FullStore{
		asset.Spot:          {AssetEnabled: true, RequestFormat: underscore, ConfigFormat: underscore},
		asset.Margin:        {AssetEnabled: true, RequestFormat: underscore, ConfigFormat: underscore},
		asset.PerpetualSwap: {AssetEnabled: true, RequestFormat: dash, ConfigFormat: dash},
		asset.Futures:       {AssetEnabled: true, RequestFormat: dash, ConfigFormat: dash},
	}
	assert.Equal(t, expPairs, ex.CurrencyPairs.Pairs, "SetDefaults should enable each asset, naming spot and margin pairs with an underscore and derivatives with a dash")
	expFeatures := exchange.Features{
		Supports: exchange.FeaturesSupported{
			REST:                true,
			Websocket:           true,
			MaximumOrderHistory: kline.OneDay.Duration() * 180,
			RESTCapabilities: protocol.Features{
				TickerBatching:                    true,
				TickerFetching:                    true,
				KlineFetching:                     true,
				TradeFetching:                     true,
				OrderbookFetching:                 true,
				AutoPairUpdates:                   true,
				AccountInfo:                       true,
				CryptoDeposit:                     true,
				CryptoWithdrawal:                  true,
				GetOrder:                          true,
				GetOrders:                         true,
				CancelOrders:                      true,
				CancelOrder:                       true,
				SubmitOrder:                       true,
				ModifyOrder:                       true,
				DepositHistory:                    true,
				WithdrawalHistory:                 true,
				TradeFee:                          true,
				CryptoWithdrawalFee:               true,
				FundingRateFetching:               true,
				PredictedFundingRate:              true,
				MultiChainDeposits:                true,
				MultiChainWithdrawals:             true,
				MultiChainDepositRequiresChainSet: true,
			},
			WebsocketCapabilities: protocol.Features{
				AccountBalance:         true,
				GetOrders:              true,
				TickerFetching:         true,
				KlineFetching:          true,
				TradeFetching:          true,
				OrderbookFetching:      true,
				FundingRateFetching:    true,
				PredictedFundingRate:   true,
				SubmitOrder:            true,
				SubmitOrders:           true,
				ModifyOrder:            true,
				CancelOrder:            true,
				DeadMansSwitch:         true,
				Subscribe:              true,
				Unsubscribe:            true,
				AuthenticatedEndpoints: true,
				MessageCorrelation:     true,
				MessageSequenceNumbers: true,
			},
			WithdrawPermissions: exchange.AutoWithdrawCryptoWithAPIPermission | exchange.AutoWithdrawCryptoWithSetup,
			Kline:               kline.ExchangeCapabilitiesSupported{Intervals: true, DateRanges: true},
			FuturesCapabilities: exchange.FuturesCapabilities{
				FundingRates:                    true,
				SupportedFundingRateFrequencies: map[kline.Interval]bool{kline.OneHour: true},
				Positions:                       true,
				CollateralMode:                  true,
				Leverage:                        true,
				OpenInterest:                    exchange.OpenInterestSupport{Supported: true, SupportedViaTicker: true, SupportsRestBatch: true},
			},
		},
		Enabled: exchange.FeaturesEnabled{
			AutoPairUpdates: true,
			Kline: kline.ExchangeCapabilitiesEnabled{
				// No two-week interval, as two-week candles are built from 7D ones
				Intervals: kline.DeployExchangeIntervals(
					kline.IntervalCapacity{Interval: kline.OneMin},
					kline.IntervalCapacity{Interval: kline.FiveMin},
					kline.IntervalCapacity{Interval: kline.FifteenMin},
					kline.IntervalCapacity{Interval: kline.ThirtyMin},
					kline.IntervalCapacity{Interval: kline.OneHour},
					kline.IntervalCapacity{Interval: kline.TwoHour},
					kline.IntervalCapacity{Interval: kline.FourHour},
					kline.IntervalCapacity{Interval: kline.TwelveHour},
					kline.IntervalCapacity{Interval: kline.OneDay},
					kline.IntervalCapacity{Interval: kline.SevenDay},
					kline.IntervalCapacity{Interval: kline.OneMonth},
				),
				GlobalResultLimit: 300,
			},
		},
		Subscriptions: defaultSubscriptions.Clone(),
	}
	assert.Equal(t, expFeatures, ex.Features, "SetDefaults should set the features Crypto.com supports and those enabled by default")
	require.Len(t, ex.Features.Subscriptions, len(defaultSubscriptions), "SetDefaults must subscribe the default channels")
	for i := range defaultSubscriptions {
		assert.NotSamef(t, defaultSubscriptions[i], ex.Features.Subscriptions[i], "SetDefaults should copy default subscription %d, so changing an exchange's subscriptions leaves the defaults", i)
	}
	expURLs := map[string]string{
		exchange.RestSpot.String():         apiURL,
		exchange.WebsocketSpot.String():    websocketMarketDataURL,
		exchange.WebsocketPrivate.String(): websocketUserURL,
		exchange.WebsocketTrade.String():   websocketUserURL,
	}
	assert.Equal(t, expURLs, ex.API.Endpoints.GetURLMap(), "SetDefaults should point REST and the websocket's connections at Crypto.com")
	require.NotNil(t, ex.Requester, "SetDefaults must set the requester up")
	assert.Equal(t, rateLimits, ex.Requester.GetRateLimiterDefinitions(), "SetDefaults should hold requests to Crypto.com's rate limits")
	require.NotNil(t, ex.Websocket, "SetDefaults must make the websocket manager")
	assert.False(t, ex.Websocket.IsInitialised(), "SetDefaults should leave the websocket for Setup to set up")
	assert.Equal(t, defaultWebsocketConnectDelay, ex.websocketConnectDelay, "SetDefaults should have a websocket connection wait before it sends anything")
	assert.Equal(t, defaultBookResubscribeDelay, ex.bookResubscribeDelay, "SetDefaults should set the delay before a book channel is subscribed again")
	require.NotNil(t, ex.marginOrders, "SetDefaults must make the margin order cache")
	assert.Zero(t, ex.marginOrders.Len(), "SetDefaults should track no margin orders")
	assert.Equal(t, exchange.DefaultWebsocketResponseMaxLimit, ex.WebsocketResponseMaxLimit, "SetDefaults should set the default websocket response limit")
	assert.Equal(t, exchange.DefaultWebsocketResponseCheckTimeout, ex.WebsocketResponseCheckTimeout, "SetDefaults should set the default websocket response check timeout")
}

func TestSetup(t *testing.T) {
	t.Parallel()
	raw, err := testExchangeConfig()
	require.NoError(t, err, "testExchangeConfig must load Crypto.com's test configuration")
	// Each case decodes its own copy of the configuration, as Setup changes the configuration it is given
	setUp := func(t *testing.T) (*Exchange, *config.Exchange) {
		t.Helper()
		ex := new(Exchange)
		ex.SetDefaults()
		ex.Name = t.Name()
		cfg := new(config.Exchange)
		require.NoError(t, json.Unmarshal(raw, cfg), "the test configuration must decode")
		return ex, cfg
	}
	t.Run("a nil configuration", func(t *testing.T) {
		t.Parallel()
		ex, _ := setUp(t)
		refusal := (*config.Exchange)(nil).Validate()
		require.Error(t, refusal, "Validate must refuse a nil configuration")
		assert.ErrorIs(t, ex.Setup(nil), refusal, "Setup should return the configuration's refusal")
		assert.False(t, ex.LoadedByConfig, "Setup should load nothing from a nil configuration")
	})
	t.Run("a disabled exchange", func(t *testing.T) {
		t.Parallel()
		ex, cfg := setUp(t)
		cfg.Enabled = false
		require.NoError(t, ex.Setup(cfg), "Setup must not error for a disabled exchange")
		assert.False(t, ex.IsEnabled(), "Setup should disable an exchange its configuration disables")
		assert.False(t, ex.LoadedByConfig, "Setup should not load a disabled exchange's configuration")
		assert.False(t, ex.Websocket.IsInitialised(), "Setup should not set a disabled exchange's websocket up")
	})
	t.Run("an enabled exchange", func(t *testing.T) {
		t.Parallel()
		ex, cfg := setUp(t)
		require.NoError(t, ex.Setup(cfg), "Setup must not error")
		assert.True(t, ex.IsEnabled(), "Setup should enable an exchange its configuration enables")
		assert.True(t, ex.LoadedByConfig, "Setup should load the exchange's configuration")
		assert.Same(t, cfg, ex.Config, "Setup should keep the configuration it loaded")
		assert.True(t, ex.Websocket.IsInitialised(), "Setup should set the websocket up")
		assert.True(t, ex.Websocket.IsEnabled(), "Setup should enable the websocket the configuration enables")
		urls, err := ex.Websocket.GetConfiguredWebsocketURLs()
		require.NoError(t, err, "GetConfiguredWebsocketURLs must not error")
		assert.Equal(t, []string{websocketMarketDataURL, websocketUserURL}, urls, "Setup should set the market data connection up, and the user and trade connections, which share Crypto.com's user URL")
	})
	t.Run("the configuration's endpoints", func(t *testing.T) {
		t.Parallel()
		ex, cfg := setUp(t)
		cfg.API.Endpoints = map[string]string{
			exchange.RestSpot.String():         uatAPIURL,
			exchange.WebsocketSpot.String():    uatWebsocketMarketDataURL,
			exchange.WebsocketPrivate.String(): uatWebsocketUserURL,
			exchange.WebsocketTrade.String():   uatWebsocketUserURL,
		}
		require.NoError(t, ex.Setup(cfg), "Setup must not error for Crypto.com's UAT sandbox")
		restURL, err := ex.API.Endpoints.GetURL(exchange.RestSpot)
		require.NoError(t, err, "GetURL must not error")
		assert.Equal(t, uatAPIURL, restURL, "Setup should send REST requests to the configured URL")
		urls, err := ex.Websocket.GetConfiguredWebsocketURLs()
		require.NoError(t, err, "GetConfiguredWebsocketURLs must not error")
		assert.Equal(t, []string{uatWebsocketMarketDataURL, uatWebsocketUserURL}, urls, "Setup should connect the websocket to the configured URLs")
	})
	t.Run("a configuration it cannot apply", func(t *testing.T) {
		t.Parallel()
		ex, cfg := setUp(t)
		cfg.ProxyAddress = "://no-scheme"
		assert.ErrorIs(t, ex.Setup(cfg), exchange.ErrSettingProxyAddress, "Setup should return the error applying its configuration")
		assert.False(t, ex.Websocket.IsInitialised(), "Setup should not set the websocket up once applying its configuration fails")
	})
	t.Run("a websocket it cannot set up", func(t *testing.T) {
		t.Parallel()
		ex, cfg := setUp(t)
		ex.Websocket = nil
		assert.ErrorIs(t, ex.Setup(cfg), common.ErrNilPointer, "Setup should return the error setting the websocket up")
	})
}

func TestSetupTestExchange(t *testing.T) {
	t.Parallel()
	t.Run("does not retain the exchange", func(t *testing.T) {
		t.Parallel()
		ref := func() weak.Pointer[Exchange] {
			ex := new(Exchange)
			require.NoError(t, setupTestExchange(ex), "setupTestExchange must not error")
			return weak.Make(ex)
		}()
		assert.Eventually(t, func() bool {
			runtime.GC()
			return ref.Value() == nil
		}, 10*time.Second, 10*time.Millisecond, "setupTestExchange should not keep the exchange reachable once the caller drops it")
	})
}

func TestInstrumentIsAsset(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		inst   InstrumentResponse
		assets asset.Items
	}{
		{name: "a pair margin trading is disabled for", inst: InstrumentResponse{InstrumentType: InstrumentTypeCurrencyPair}, assets: asset.Items{asset.Spot}},
		{name: "a pair enabled for margin buys", inst: InstrumentResponse{InstrumentType: InstrumentTypeCurrencyPair, MarginBuyEnabled: true}, assets: asset.Items{asset.Spot, asset.Margin}},
		{name: "a pair enabled for margin sells", inst: InstrumentResponse{InstrumentType: InstrumentTypeCurrencyPair, MarginSellEnabled: true}, assets: asset.Items{asset.Spot, asset.Margin}},
		{name: "a perpetual swap whose margin flags are set", inst: InstrumentResponse{InstrumentType: InstrumentTypePerpetualSwap, MarginBuyEnabled: true, MarginSellEnabled: true}, assets: asset.Items{asset.PerpetualSwap}},
		{name: "a future", inst: InstrumentResponse{InstrumentType: InstrumentTypeFuture}, assets: asset.Items{asset.Futures}},
		{name: "a deposit currency", inst: InstrumentResponse{InstrumentType: InstrumentTypeCurrency}},
		{name: "an instrument without a type", inst: InstrumentResponse{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, a := range []asset.Item{asset.Spot, asset.Margin, asset.PerpetualSwap, asset.Futures, asset.Options} {
				assert.Equalf(t, slices.Contains(tc.assets, a), instrumentIsAsset(&tc.inst, a), "instrumentIsAsset should tell whether %s trades as %s", tc.name, a)
			}
		})
	}
}

func TestInstrumentPair(t *testing.T) {
	t.Parallel()
	btcUSD := InstrumentResponse{Symbol: "BTC_USD", BaseCurrency: currency.BTC, QuoteCurrency: currency.USD}
	shibBTC := InstrumentResponse{Symbol: "SHIB_BTC@OEX_HK", BaseCurrency: currency.SHIB, QuoteCurrency: currency.BTC}
	for _, tc := range []struct {
		name string
		inst InstrumentResponse
		a    asset.Item
		exp  currency.Pair
		ok   bool
	}{
		{name: "a spot pair", inst: btcUSD, a: asset.Spot, exp: testSpotPair, ok: true},
		{name: "a margin pair", inst: btcUSD, a: asset.Margin, exp: testSpotPair, ok: true},
		{name: "a spot instrument whose name does not end in its quote", inst: shibBTC, a: asset.Spot, exp: currency.EMPTYPAIR},
		{name: "a margin instrument whose name does not end in its quote", inst: shibBTC, a: asset.Margin, exp: currency.EMPTYPAIR},
		{name: "a spot instrument whose name does not start with its base", inst: InstrumentResponse{Symbol: "WBTC_USD", BaseCurrency: currency.BTC, QuoteCurrency: currency.USD}, a: asset.Spot, exp: currency.EMPTYPAIR},
		{name: "a perpetual swap, named by its underlying", inst: InstrumentResponse{Symbol: "BTCUSD-PERP", BaseCurrency: currency.BTC, QuoteCurrency: currency.USD}, a: asset.PerpetualSwap, exp: testPerpetualPair, ok: true},
		{name: "a future, named by its underlying and expiry", inst: InstrumentResponse{Symbol: "BTCUSD-261030", BaseCurrency: currency.BTC, QuoteCurrency: currency.USD}, a: asset.Futures, exp: testFuturesPair, ok: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, ok, err := instrumentPair(&tc.inst, tc.a)
			require.NoErrorf(t, err, "instrumentPair must not error for %s", tc.name)
			assert.Equalf(t, tc.exp, p, "instrumentPair should return the pair of %s", tc.name)
			assert.Equalf(t, tc.ok, ok, "instrumentPair should tell whether a pair names %s", tc.name)
		})
	}
	for _, tc := range []struct {
		name string
		inst InstrumentResponse
		a    asset.Item
		err  error
	}{
		{name: "a derivative named without a dash", inst: InstrumentResponse{Symbol: "BTCUSDPERP"}, a: asset.PerpetualSwap, err: errMalformedInstrumentName},
		{name: "a spot instrument named without an underscore", inst: InstrumentResponse{Symbol: "BTCUSD", BaseCurrency: currency.BTC, QuoteCurrency: currency.USD}, a: asset.Spot, err: errMalformedInstrumentName},
		{name: "an unsupported asset", inst: btcUSD, a: asset.Options, err: asset.ErrNotSupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p, ok, err := instrumentPair(&tc.inst, tc.a)
			assert.ErrorIsf(t, err, tc.err, "instrumentPair should refuse %s", tc.name)
			assert.Equalf(t, currency.EMPTYPAIR, p, "instrumentPair should return no pair for %s", tc.name)
			assert.Falsef(t, ok, "instrumentPair should report no pair for %s", tc.name)
		})
	}
}

func TestInstrumentName(t *testing.T) { //nolint:tparallel // the cases run in order on e
	t.Parallel()
	for _, tc := range []struct {
		name string
		a    asset.Item
		p    currency.Pair
		exp  string
	}{
		{name: "a spot pair", a: asset.Spot, p: testSpotPair, exp: "BTC_USD"},
		{name: "a margin pair", a: asset.Margin, p: testSpotPair, exp: "BTC_USD"},
		{name: "a perpetual swap", a: asset.PerpetualSwap, p: testPerpetualPair, exp: "BTCUSD-PERP"},
		{name: "a future", a: asset.Futures, p: testFuturesPair, exp: "BTCUSD-261030"},
		{name: "a spot pair without a delimiter", a: asset.Spot, p: currency.NewBTCUSD(), exp: "BTC_USD"},
		{name: "a perpetual swap in lower case with another delimiter", a: asset.PerpetualSwap, p: currency.NewPairWithDelimiter("btcusd", "perp", currency.ForwardSlashDelimiter), exp: "BTCUSD-PERP"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := e.instrumentName(tc.a, tc.p)
			require.NoErrorf(t, err, "instrumentName must not error for %s", tc.name)
			assert.Equalf(t, tc.exp, got, "instrumentName should name %s as Crypto.com does", tc.name)
		})
	}
	for _, tc := range []struct {
		name string
		a    asset.Item
		p    currency.Pair
		err  error
	}{
		{name: "an empty pair", a: asset.Spot, p: currency.EMPTYPAIR, err: currency.ErrCurrencyPairEmpty},
		{name: "a pair of an unsupported asset", a: asset.Options, p: testSpotPair, err: asset.ErrNotSupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.instrumentName(tc.a, tc.p)
			assert.ErrorIsf(t, err, tc.err, "instrumentName should refuse %s", tc.name)
		})
	}
}

func TestOrderbookLevels(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		levels []OrderbookLevel
		exp    orderbook.Levels
	}{
		{name: "no levels", exp: orderbook.Levels{}},
		{
			name:   "levels in the order given",
			levels: []OrderbookLevel{{Price: 80848.56, Quantity: 0.24979, OrderCount: 8}, {Price: 80847.76, Quantity: 0.15236, OrderCount: 2}},
			exp:    orderbook.Levels{{Price: 80848.56, Amount: 0.24979, OrderCount: 8}, {Price: 80847.76, Amount: 0.15236, OrderCount: 2}},
		},
		{name: "a level without orders", levels: []OrderbookLevel{{Price: 80848.56}}, exp: orderbook.Levels{{Price: 80848.56}}},
		{name: "an order count of the largest int64", levels: []OrderbookLevel{{Price: 1, Quantity: 2, OrderCount: math.MaxInt64}}, exp: orderbook.Levels{{Price: 1, Amount: 2, OrderCount: math.MaxInt64}}},
		{name: "an order count above the largest int64", levels: []OrderbookLevel{{Price: 1, Quantity: 2, OrderCount: math.MaxInt64 + 1}}, exp: orderbook.Levels{{Price: 1, Amount: 2, OrderCount: math.MaxInt64}}},
		{name: "the largest order count", levels: []OrderbookLevel{{Price: 1, Quantity: 2, OrderCount: math.MaxUint64}}, exp: orderbook.Levels{{Price: 1, Amount: 2, OrderCount: math.MaxInt64}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, orderbookLevels(tc.levels), "orderbookLevels should return each level, its order count capped at the largest int64")
		})
	}
}

func TestCountWalletSave(t *testing.T) {
	t.Parallel()
	account := accounts.Credentials{Key: testAPIKey, Secret: testAPISecret}
	subAccount := accounts.Credentials{Key: testAPIKey, Secret: testAPISecret, SubAccount: "sub-42"}
	for _, tc := range []struct {
		name   string
		counts map[accounts.Credentials]uint64
		creds  accounts.Credentials
		exp    map[accounts.Credentials]uint64
	}{
		{name: "the first save of any credentials' wallet", creds: account, exp: map[accounts.Credentials]uint64{account: 1}},
		{name: "another save of a wallet", counts: map[accounts.Credentials]uint64{account: 4}, creds: account, exp: map[accounts.Credentials]uint64{account: 5}},
		{name: "a save of another sub account's wallet", counts: map[accounts.Credentials]uint64{account: 4}, creds: subAccount, exp: map[accounts.Credentials]uint64{account: 4, subAccount: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := &Exchange{walletSaves: tc.counts}
			ex.walletMu.Lock()
			ex.countWalletSave(&tc.creds)
			ex.walletMu.Unlock()
			assert.Equal(t, tc.exp, ex.walletSaves, "countWalletSave should count each credentials' wallet saves apart")
		})
	}
}

// testCachedWallet returns the wallet the cached balance tests save under spot, as UpdateAccountBalances and the balance
// pushes save it
func testCachedWallet() *accounts.SubAccount {
	wallet := accounts.NewSubAccount(asset.Spot, "")
	wallet.Balances.Set(currency.BTC, accounts.Balance{Total: 2, Hold: 0.5, Free: 1.5, UpdatedAt: time.UnixMilli(1792894000000)})
	wallet.Balances.Set(currency.USD, accounts.Balance{Total: 3113.5, Hold: 12.5, Free: 3101, UpdatedAt: time.UnixMilli(1792894000000)})
	return wallet
}

// newWalletServerExchange returns a test server exchange, which must send no request, holding the sub accounts given
func newWalletServerExchange(t *testing.T, subAccts ...*accounts.SubAccount) *Exchange {
	t.Helper()
	ex, _ := newRoutesServerExchange(t, nil)
	if len(subAccts) != 0 {
		require.NoError(t, ex.Accounts.Save(t.Context(), subAccts, true), "Save must save the sub accounts")
	}
	return ex
}

func TestGetCachedSubAccounts(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		a     asset.Item
		label asset.Item
	}{
		{a: asset.Spot, label: asset.Spot},
		{a: asset.Margin, label: asset.Margin},
		{a: asset.PerpetualSwap, label: asset.PerpetualSwap},
		{a: asset.Futures, label: asset.Futures},
		{a: asset.All, label: asset.Spot},
	} {
		t.Run(tc.a.String(), func(t *testing.T) {
			t.Parallel()
			ex := newWalletServerExchange(t, testCachedWallet())
			got, err := ex.GetCachedSubAccounts(t.Context(), tc.a)
			require.NoErrorf(t, err, "GetCachedSubAccounts must not error for %s", tc.a)
			assert.Equalf(t, accounts.SubAccounts{{AssetType: tc.label, Balances: testCachedWallet().Balances}}, got, "GetCachedSubAccounts should return the wallet saved under spot, labelled %s, for %s", tc.label, tc.a)
			stored, err := ex.Accounts.SubAccounts(nil, asset.All)
			require.NoError(t, err, "SubAccounts must not error")
			assert.Equalf(t, accounts.SubAccounts{{AssetType: asset.Spot, Balances: testCachedWallet().Balances}}, stored, "GetCachedSubAccounts should label a copy for %s, leaving the wallet saved under spot", tc.a)
		})
	}
	t.Run("every sub account saved under spot", func(t *testing.T) {
		t.Parallel()
		sub := accounts.NewSubAccount(asset.Spot, "sub-42")
		sub.Balances.Set(currency.ETH, accounts.Balance{Total: 3, Free: 3, UpdatedAt: time.UnixMilli(1792894000000)})
		ex := newWalletServerExchange(t, testCachedWallet(), sub)
		got, err := ex.GetCachedSubAccounts(t.Context(), asset.Futures)
		require.NoError(t, err, "GetCachedSubAccounts must not error")
		exp := accounts.SubAccounts{
			{AssetType: asset.Futures, Balances: testCachedWallet().Balances},
			{ID: "sub-42", AssetType: asset.Futures, Balances: sub.Balances},
		}
		assert.ElementsMatch(t, exp, got, "GetCachedSubAccounts should label every sub account saved under spot")
	})
	t.Run("a sub account saved under another asset", func(t *testing.T) {
		t.Parallel()
		marginWallet := accounts.NewSubAccount(asset.Margin, "")
		marginWallet.Balances.Set(currency.ETH, accounts.Balance{Total: 3, Free: 3, UpdatedAt: time.UnixMilli(1792894000000)})
		ex := newWalletServerExchange(t, testCachedWallet(), marginWallet)
		got, err := ex.GetCachedSubAccounts(t.Context(), asset.Margin)
		require.NoError(t, err, "GetCachedSubAccounts must not error")
		assert.Equal(t, accounts.SubAccounts{{AssetType: asset.Margin, Balances: testCachedWallet().Balances}}, got, "GetCachedSubAccounts should read margin's wallet from spot, not from a sub account saved under margin")
	})
	t.Run("an unsupported asset", func(t *testing.T) {
		t.Parallel()
		_, err := newWalletServerExchange(t, testCachedWallet()).GetCachedSubAccounts(t.Context(), asset.Options)
		assert.ErrorIs(t, err, asset.ErrNotSupported, "GetCachedSubAccounts should refuse an unsupported asset")
	})
	t.Run("no wallet saved", func(t *testing.T) {
		t.Parallel()
		ex := newWalletServerExchange(t)
		for _, a := range []asset.Item{asset.Margin, asset.All} {
			_, err := ex.GetCachedSubAccounts(t.Context(), a)
			assert.ErrorIsf(t, err, accounts.ErrNoSubAccounts, "GetCachedSubAccounts should find no wallet for %s before one is saved", a)
		}
	})
	t.Run("credentials it cannot use", func(t *testing.T) {
		t.Parallel()
		ex := newWalletServerExchange(t, testCachedWallet())
		sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{})
		ex.SkipAuthCheck = false
		_, err := ex.GetCachedSubAccounts(t.Context(), asset.Spot)
		assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "GetCachedSubAccounts should refuse empty credentials")
	})
	t.Run("the wallet UpdateAccountBalances saved", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
		saved, err := ex.UpdateAccountBalances(t.Context(), asset.Spot)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		require.Len(t, saved, 1, "UpdateAccountBalances must save the one wallet")
		for _, a := range append(ex.GetAssetTypes(false), asset.All) {
			got, err := ex.GetCachedSubAccounts(t.Context(), a)
			require.NoErrorf(t, err, "GetCachedSubAccounts must not error for %s", a)
			label := a
			if a == asset.All {
				label = asset.Spot
			}
			assert.Equalf(t, accounts.SubAccounts{{ID: saved[0].ID, AssetType: label, Balances: saved[0].Balances}}, got, "GetCachedSubAccounts should return the saved wallet for %s", a)
		}
	})
}

func TestGetCachedCurrencyBalances(t *testing.T) {
	t.Parallel()
	for _, a := range []asset.Item{asset.Spot, asset.Margin, asset.PerpetualSwap, asset.Futures, asset.All} {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			got, err := newWalletServerExchange(t, testCachedWallet()).GetCachedCurrencyBalances(t.Context(), a)
			require.NoErrorf(t, err, "GetCachedCurrencyBalances must not error for %s", a)
			assert.Equalf(t, testCachedWallet().Balances, got, "GetCachedCurrencyBalances should return the balances of the wallet saved under spot for %s", a)
		})
	}
	t.Run("every sub account saved under spot", func(t *testing.T) {
		t.Parallel()
		sub := accounts.NewSubAccount(asset.Spot, "sub-42")
		sub.Balances.Set(currency.ETH, accounts.Balance{Total: 3, Free: 3, UpdatedAt: time.UnixMilli(1792894000000)})
		got, err := newWalletServerExchange(t, testCachedWallet(), sub).GetCachedCurrencyBalances(t.Context(), asset.PerpetualSwap)
		require.NoError(t, err, "GetCachedCurrencyBalances must not error")
		exp := testCachedWallet().Balances
		exp.Set(currency.ETH, accounts.Balance{Total: 3, Free: 3, UpdatedAt: time.UnixMilli(1792894000000)})
		assert.Equal(t, exp, got, "GetCachedCurrencyBalances should return the balances of every sub account saved under spot")
	})
	t.Run("balances saved under another asset", func(t *testing.T) {
		t.Parallel()
		marginWallet := accounts.NewSubAccount(asset.Margin, "")
		marginWallet.Balances.Set(currency.ETH, accounts.Balance{Total: 3, Free: 3, UpdatedAt: time.UnixMilli(1792894000000)})
		ex := newWalletServerExchange(t, testCachedWallet(), marginWallet)
		for _, a := range []asset.Item{asset.Margin, asset.All} {
			got, err := ex.GetCachedCurrencyBalances(t.Context(), a)
			require.NoErrorf(t, err, "GetCachedCurrencyBalances must not error for %s", a)
			assert.Equalf(t, testCachedWallet().Balances, got, "GetCachedCurrencyBalances should read %s's balances from spot only", a)
		}
	})
	t.Run("an unsupported asset", func(t *testing.T) {
		t.Parallel()
		_, err := newWalletServerExchange(t, testCachedWallet()).GetCachedCurrencyBalances(t.Context(), asset.Options)
		assert.ErrorIs(t, err, asset.ErrNotSupported, "GetCachedCurrencyBalances should refuse an unsupported asset")
	})
	t.Run("no balances saved", func(t *testing.T) {
		t.Parallel()
		for name, ex := range map[string]*Exchange{
			"no wallet":       newWalletServerExchange(t),
			"an empty wallet": newWalletServerExchange(t, accounts.NewSubAccount(asset.Spot, "")),
		} {
			_, err := ex.GetCachedCurrencyBalances(t.Context(), asset.Margin)
			assert.ErrorIsf(t, err, accounts.ErrNoBalances, "GetCachedCurrencyBalances should find no balances in %s", name)
		}
	})
	t.Run("credentials it cannot use", func(t *testing.T) {
		t.Parallel()
		ex := newWalletServerExchange(t, testCachedWallet())
		sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{})
		ex.SkipAuthCheck = false
		_, err := ex.GetCachedCurrencyBalances(t.Context(), asset.Spot)
		assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "GetCachedCurrencyBalances should refuse empty credentials")
	})
	t.Run("the wallet UpdateAccountBalances saved", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, ex, mockTests)
		saved, err := ex.UpdateAccountBalances(t.Context(), asset.Margin)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		require.Len(t, saved, 1, "UpdateAccountBalances must save the one wallet")
		for _, a := range append(ex.GetAssetTypes(false), asset.All) {
			got, err := ex.GetCachedCurrencyBalances(t.Context(), a)
			if len(saved[0].Balances) == 0 {
				assert.ErrorIsf(t, err, accounts.ErrNoBalances, "GetCachedCurrencyBalances should find no balances in an empty wallet for %s", a)
				continue
			}
			require.NoErrorf(t, err, "GetCachedCurrencyBalances must not error for %s", a)
			assert.Equalf(t, saved[0].Balances, got, "GetCachedCurrencyBalances should return the saved wallet's balances for %s", a)
		}
	})
}

func TestWithdrawalCurrency(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		w    WithdrawalResponse
		exp  currency.Code
	}{
		{name: "a withdrawal naming its currency", w: WithdrawalResponse{Currency: currency.XRP}, exp: currency.XRP},
		{name: "a withdrawal naming its currency beside a symbol", w: WithdrawalResponse{Currency: currency.XRP, Symbol: currency.BTC}, exp: currency.XRP},
		{name: "a withdrawal naming its symbol, as create-withdrawal's example does", w: WithdrawalResponse{Symbol: currency.BTC}, exp: currency.BTC},
		{name: "a withdrawal naming neither", exp: currency.EMPTYCODE},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, withdrawalCurrency(&tc.w), "withdrawalCurrency should return the currency of %s", tc.name)
		})
	}
}

func TestDepositStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, status, exp string
	}{
		{name: "not arrived", status: DepositStatusNotArrived, exp: "not arrived"},
		{name: "arrived", status: DepositStatusArrived, exp: "arrived"},
		{name: "failed", status: DepositStatusFailed, exp: "failed"},
		{name: "pending", status: DepositStatusPending, exp: "pending"},
		{name: "an unknown status", status: "9", exp: "9"},
		{name: "no status", exp: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, depositStatus(tc.status), "depositStatus should describe status %q", tc.status)
		})
	}
}

func TestWithdrawalStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, status, exp string
	}{
		{name: "pending", status: WithdrawalStatusPending, exp: "pending"},
		{name: "processing", status: WithdrawalStatusProcessing, exp: "processing"},
		{name: "rejected", status: WithdrawalStatusRejected, exp: "rejected"},
		{name: "payment in progress", status: WithdrawalStatusPaymentInProgress, exp: "payment in progress"},
		{name: "payment failed", status: WithdrawalStatusPaymentFailed, exp: "payment failed"},
		{name: "completed", status: WithdrawalStatusCompleted, exp: "completed"},
		{name: "cancelled", status: WithdrawalStatusCancelled, exp: "cancelled"},
		{name: "an unknown status", status: "9", exp: "9"},
		{name: "no status", exp: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, withdrawalStatus(tc.status), "withdrawalStatus should describe status %q", tc.status)
		})
	}
}

func TestTradeTime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		record TradeResponse
		exp    time.Time
	}{
		{
			name:   "a trade timed to the nanosecond",
			record: TradeResponse{TradeTime: types.Time(time.UnixMilli(1792899071637)), TradeTimeNano: types.Time(time.Unix(0, 1792899071637623911))},
			exp:    time.Unix(0, 1792899071637623911),
		},
		{name: "a trade timed to the millisecond", record: TradeResponse{TradeTime: types.Time(time.UnixMilli(1792899071637))}, exp: time.UnixMilli(1792899071637)},
		{name: "a trade without a time", exp: time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, tradeTime(&tc.record), "tradeTime should time %s", tc.name)
		})
	}
}

func TestTradeData(t *testing.T) { //nolint:tparallel // the cases run in order on e
	t.Parallel()
	for _, tc := range []struct {
		name   string
		trades []TradeResponse
		a      asset.Item
		p      currency.Pair
		exp    []trade.Data
	}{
		{name: "no trades", a: asset.Spot, p: testSpotPair, exp: []trade.Data{}},
		{
			name: "trades of either side, sent in either case",
			trades: []TradeResponse{
				{TradeID: "1792899071637623911", TradeTime: types.Time(time.UnixMilli(1792899071637)), TradeTimeNano: types.Time(time.Unix(0, 1792899071637623911)), Quantity: 0.00002, Price: 80849.37, Side: "sell", InstrumentName: "BTC_USD"},
				{TradeID: "1792899071550749165", TradeTime: types.Time(time.UnixMilli(1792899071550)), Quantity: 0.03092, Price: 80850.58, Side: "BUY", InstrumentName: "BTC_USD"},
			},
			a: asset.Spot,
			p: testSpotPair,
			exp: []trade.Data{
				{TID: "1792899071637623911", Exchange: e.Name, CurrencyPair: testSpotPair, AssetType: asset.Spot, Side: order.Sell, Price: 80849.37, Amount: 0.00002, Timestamp: time.Unix(0, 1792899071637623911)},
				{TID: "1792899071550749165", Exchange: e.Name, CurrencyPair: testSpotPair, AssetType: asset.Spot, Side: order.Buy, Price: 80850.58, Amount: 0.03092, Timestamp: time.UnixMilli(1792899071550)},
			},
		},
		{
			name:   "a trade of the asset and pair asked for",
			trades: []TradeResponse{{TradeID: "1", TradeTimeNano: types.Time(time.Unix(0, 1792899071637623912)), Quantity: 0.0001, Price: 80816.4, Side: "Buy", InstrumentName: "BTCUSD-PERP"}},
			a:      asset.PerpetualSwap,
			p:      testPerpetualPair,
			exp:    []trade.Data{{TID: "1", Exchange: e.Name, CurrencyPair: testPerpetualPair, AssetType: asset.PerpetualSwap, Side: order.Buy, Price: 80816.4, Amount: 0.0001, Timestamp: time.Unix(0, 1792899071637623912)}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := e.tradeData(tc.trades, tc.a, tc.p)
			require.NoErrorf(t, err, "tradeData must not error for %s", tc.name)
			assert.Equalf(t, tc.exp, got, "tradeData should return %s as GoCryptoTrader holds them", tc.name)
		})
	}
	t.Run("a trade of an unknown side after a valid one", func(t *testing.T) {
		got, err := e.tradeData([]TradeResponse{{TradeID: "1", Side: "buy"}, {TradeID: "2", Side: "hold"}}, asset.Spot, testSpotPair)
		assert.ErrorIs(t, err, order.ErrSideIsInvalid, "tradeData should refuse a trade of an unknown side")
		assert.Nil(t, got, "tradeData should return none of the trades when it refuses one")
	})
}

func TestWalletCurrency(t *testing.T) {
	t.Parallel()
	networks := testResult(`{"update_time":1641151604000,"currency_map":{
		"USDC":{"full_name":"USD Coin","default_network":"ETH","network_list":[
			{"network_id":"ETH","withdrawal_fee":"1.5","withdraw_enabled":true,"min_withdrawal_amount":"3","deposit_enabled":true,"confirmation_required":"12"},
			{"network_id":"SOL","withdrawal_fee":"0.5","withdraw_enabled":false,"min_withdrawal_amount":"1","deposit_enabled":true,"confirmation_required":"1"}]},
		"BTC":{"full_name":"Bitcoin","default_network":null,"network_list":[{"network_id":"BTC","withdrawal_fee":"0.0004","withdraw_enabled":true,"min_withdrawal_amount":"0.001","deposit_enabled":true,"confirmation_required":"2"}]}}}`)
	usdc := &WalletCurrency{FullName: "USD Coin", DefaultNetwork: "ETH", Networks: []CurrencyNetwork{
		{NetworkID: "ETH", WithdrawalFee: preciseNumber("1.5"), WithdrawalEnabled: true, MinimumWithdrawalAmount: preciseNumber("3"), DepositEnabled: true, ConfirmationsRequired: 12},
		{NetworkID: "SOL", WithdrawalFee: preciseNumber("0.5"), MinimumWithdrawalAmount: preciseNumber("1"), DepositEnabled: true, ConfirmationsRequired: 1},
	}}
	for _, tc := range []struct {
		name string
		c    currency.Code
	}{
		{name: "a currency among several", c: currency.USDC},
		{name: "a currency named in lower case", c: currency.NewCode("usdc")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, received := newRoutesServerExchange(t, map[string]testRoute{"private/get-currency-networks": networks})
			got, err := ex.walletCurrency(t.Context(), tc.c)
			require.NoErrorf(t, err, "walletCurrency must not error for %s", tc.name)
			assert.Equalf(t, usdc, got, "walletCurrency should return the networks of %s", tc.name)
			assert.Equalf(t, []testRequest{{Method: "private/get-currency-networks", Params: `{}`}}, received(), "walletCurrency should request every currency's networks for %s", tc.name)
		})
	}
	for _, tc := range []struct {
		name     string
		networks testRoute
		c        currency.Code
	}{
		{name: "a currency without networks", networks: networks, c: currency.NewCode("NOPE")},
		{name: "an empty currency", networks: networks, c: currency.EMPTYCODE},
		{name: "a reply holding no currencies", networks: testResult(`{"currency_map":{}}`), c: currency.USDC},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, _ := newRoutesServerExchange(t, map[string]testRoute{"private/get-currency-networks": tc.networks})
			got, err := ex.walletCurrency(t.Context(), tc.c)
			assert.ErrorIsf(t, err, currency.ErrCurrencyNotFound, "walletCurrency should refuse %s", tc.name)
			assert.Nilf(t, got, "walletCurrency should return no networks for %s", tc.name)
		})
	}
	t.Run("the networks request's failure", func(t *testing.T) {
		t.Parallel()
		ex, _ := newRoutesServerExchange(t, map[string]testRoute{"private/get-currency-networks": func(string) (string, *APIError) {
			return "", &APIError{Code: 40101, Message: "UNAUTHORIZED"}
		}})
		_, err := ex.walletCurrency(t.Context(), currency.USDC)
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "walletCurrency must return Crypto.com's refusal")
		assert.Equal(t, &APIError{Code: 40101, Message: "UNAUTHORIZED"}, apiErr, "walletCurrency should return Crypto.com's code and message")
	})
	t.Run("the account's currency networks", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		c := currency.NewCode("MATIC")
		if !mockTests {
			c = currency.BTC
		}
		got, err := e.walletCurrency(t.Context(), c)
		require.NoErrorf(t, err, "walletCurrency must not error for %s", c)
		if mockTests {
			exp := &WalletCurrency{FullName: "Polygon", DefaultNetwork: "ETH", Networks: []CurrencyNetwork{
				{NetworkID: "BNB", WithdrawalFee: preciseNumber("0.80000000"), WithdrawalEnabled: true, MinimumWithdrawalAmount: preciseNumber("1.6"), DepositEnabled: true},
				{NetworkID: "ETH", WithdrawalFee: preciseNumber("20.00000000"), WithdrawalEnabled: true, MinimumWithdrawalAmount: preciseNumber("40.0"), DepositEnabled: true},
				{NetworkID: "MATIC", WithdrawalFee: preciseNumber("0.08000000"), MinimumWithdrawalAmount: preciseNumber("0.16"), DepositEnabled: true},
			}}
			assert.Equal(t, exp, got, "walletCurrency should return the recorded MATIC networks")
		} else {
			assert.NotEmptyf(t, got.Networks, "walletCurrency should return %s's networks", c)
		}
	})
}

func TestWithdrawFiatFundsToInternationalBank(t *testing.T) { //nolint:tparallel // the cases run in order on e
	t.Parallel()
	// It sends nothing, so the call through e runs live without credentials, and can move no funds
	for _, tc := range []struct {
		name string
		req  *withdraw.Request
	}{
		{name: "no request"},
		{name: "a withdrawal to an international bank", req: &withdraw.Request{Exchange: e.Name, Currency: currency.EUR, Amount: 100, Type: withdraw.Fiat, Fiat: withdraw.FiatRequest{IsExpressWire: true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := e.WithdrawFiatFundsToInternationalBank(t.Context(), tc.req)
			assert.ErrorIsf(t, err, common.ErrFunctionNotSupported, "WithdrawFiatFundsToInternationalBank should not be supported for %s", tc.name)
			assert.Nilf(t, got, "WithdrawFiatFundsToInternationalBank should return no withdrawal for %s", tc.name)
		})
	}
}

func TestSubmitResponse(t *testing.T) {
	t.Parallel()
	withoutClientOrderID := testSubmit()
	withoutClientOrderID.ClientOrderID = ""
	placed := func(clientOrderID string) order.SubmitResponse {
		return order.SubmitResponse{
			Exchange:      e.Name,
			Type:          order.Limit,
			Side:          order.Buy,
			Pair:          testPerpetualPair,
			AssetType:     asset.PerpetualSwap,
			TimeInForce:   order.GoodTillCancel | order.PostOnly,
			Price:         50000.5,
			Amount:        0.0001,
			ClientOrderID: clientOrderID,
			Status:        order.New,
			OrderID:       tradingTestOrderID,
		}
	}
	for _, tc := range []struct {
		name          string
		submit        *order.Submit
		clientOrderID string
		resp          OrderIDResponse
		exp           order.SubmitResponse
	}{
		{
			name:          "an order placed with a client order ID",
			submit:        testSubmit(),
			clientOrderID: tradingTestOrderClientOrderID,
			resp:          OrderIDResponse{OrderID: tradingTestOrderID, ClientOrderID: tradingTestOrderClientOrderID},
			exp:           placed(tradingTestOrderClientOrderID),
		},
		{
			name:          "an order keeping its client order ID over another its answer names",
			submit:        testSubmit(),
			clientOrderID: tradingTestOrderClientOrderID,
			resp:          OrderIDResponse{OrderID: tradingTestOrderID, ClientOrderID: "1792890506012"},
			exp:           placed(tradingTestOrderClientOrderID),
		},
		{
			name:          "an order keeping its client order ID its answer omits",
			submit:        testSubmit(),
			clientOrderID: tradingTestOrderClientOrderID,
			resp:          OrderIDResponse{OrderID: tradingTestOrderID},
			exp:           placed(tradingTestOrderClientOrderID),
		},
		{
			name:          "an order sent with a client order ID generated for it, which its answer omits",
			submit:        withoutClientOrderID,
			clientOrderID: "generated",
			resp:          OrderIDResponse{OrderID: tradingTestOrderID},
			exp:           placed("generated"),
		},
		{
			name:          "an order sent with a client order ID generated for it, keeping it over another its answer names",
			submit:        withoutClientOrderID,
			clientOrderID: "generated",
			resp:          OrderIDResponse{OrderID: tradingTestOrderID, ClientOrderID: "1792890506012"},
			exp:           placed("generated"),
		},
		{
			name:   "an order placed without a client order ID, given Crypto.com's",
			submit: withoutClientOrderID,
			resp:   OrderIDResponse{OrderID: tradingTestOrderID, ClientOrderID: "1792890506012"},
			exp:    placed("1792890506012"),
		},
		{
			name:   "an order placed without a client order ID, its answer naming none",
			submit: withoutClientOrderID,
			resp:   OrderIDResponse{OrderID: tradingTestOrderID},
			exp:    placed(""),
		},
		{
			name:          "a market order, new until Crypto.com matches it",
			submit:        &order.Submit{Exchange: e.Name, Type: order.Market, Side: order.Sell, Pair: testSpotPair, AssetType: asset.Spot, Amount: 0.001, ClientOrderID: "market"},
			clientOrderID: "market",
			resp:          OrderIDResponse{OrderID: "1", ClientOrderID: "market"},
			exp:           order.SubmitResponse{Exchange: e.Name, Type: order.Market, Side: order.Sell, Pair: testSpotPair, AssetType: asset.Spot, Amount: 0.001, ClientOrderID: "market", Status: order.New, OrderID: "1"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := submitResponse(tc.submit, tc.clientOrderID, &tc.resp)
			require.NoErrorf(t, err, "submitResponse must not error for %s", tc.name)
			clearSubmitTimes(t, got)
			assert.Equalf(t, &tc.exp, got, "submitResponse should return the submit response of %s", tc.name)
		})
	}
	t.Run("an answer without an order ID", func(t *testing.T) {
		t.Parallel()
		got, err := submitResponse(testSubmit(), tradingTestOrderClientOrderID, &OrderIDResponse{ClientOrderID: tradingTestOrderClientOrderID})
		assert.ErrorIs(t, err, order.ErrOrderIDNotSet, "submitResponse should refuse an answer without an order ID")
		assert.Nil(t, got, "submitResponse should return no response for an answer without an order ID")
	})
}

func TestTrackListSent(t *testing.T) {
	t.Parallel()
	t.Run("the list's spot and margin orders", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		orders := []*order.Submit{{AssetType: asset.Margin}, {AssetType: asset.Spot}, {AssetType: asset.Margin}, {AssetType: asset.PerpetualSwap}}
		requests := []*orderRequest{{clientOrderID: "margin"}, {clientOrderID: "spot"}, {clientOrderID: "unsent"}, {clientOrderID: "perpetual"}}
		ex.trackListSent(orders, requests, []int{0, 1, 3})
		assert.NotZero(t, requests[0].sent, "trackListSent should keep the margin order it tracks for the list's answer")
		assert.True(t, ex.isMarginOrder("", "margin", "", ""), "trackListSent should track the list's margin order by its client order ID")
		assert.False(t, ex.isMarginOrder("", "spot", "", ""), "trackListSent should not track the list's spot order")
		assert.False(t, ex.isMarginOrder("", "perpetual", "", ""), "trackListSent should not track the list's derivative order")
		assert.False(t, ex.isMarginOrder("", "unsent", "", ""), "trackListSent should not track a margin order outside the list")
		assert.Equal(t, uint64(1), ex.marginOrders.Len(), "trackListSent should track the list's margin order alone")
	})
	t.Run("a spot order reusing a margin order's client order ID", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		ex.trackClientOrderID(asset.Margin, "shared", "", "")
		requests := []*orderRequest{{clientOrderID: "shared"}}
		ex.trackListSent([]*order.Submit{{AssetType: asset.Spot}}, requests, []int{0})
		assert.NotZero(t, requests[0].sent, "trackListSent should keep the spot order it tracks for the list's answer")
		assert.False(t, ex.isMarginOrder("", "shared", "", ""), "trackListSent should track a spot order of the list reusing a margin order's client order ID as no margin order, as its trades can arrive first")
	})
	t.Run("an empty list", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		ex.trackClientOrderID(asset.Margin, "tracked", "", "")
		ex.trackListSent([]*order.Submit{{AssetType: asset.Spot}}, []*orderRequest{{clientOrderID: "tracked"}}, nil)
		assert.True(t, ex.isMarginOrder("", "tracked", "", ""), "trackListSent should change nothing for an empty list")
		assert.Equal(t, uint64(1), ex.marginOrders.Len(), "trackListSent should track nothing for an empty list")
	})
	t.Run("the list's orders on their instruments and sides", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		orders := []*order.Submit{{AssetType: asset.Margin}, {AssetType: asset.Spot}}
		requests := []*orderRequest{{clientOrderID: "shared", instrument: "ETH_USD", side: "BUY"}, {clientOrderID: "shared", instrument: "BTC_USD", side: "SELL"}}
		ex.trackListSent(orders, requests, []int{0, 1})
		assert.Equal(t, clientOrderSend{clientOrderID: "shared", instrument: "ETH_USD", side: "BUY", seq: requests[0].sent.seq, margin: true}, requests[0].sent, "trackListSent should track the list's margin order on its request's instrument and side")
		assert.Equal(t, clientOrderSend{clientOrderID: "shared", instrument: "BTC_USD", side: "SELL", seq: requests[1].sent.seq}, requests[1].sent, "trackListSent should track the list's spot order on its request's instrument and side")
		assert.True(t, ex.isMarginOrder("", "shared", "ETH_USD", "BUY"), "trackListSent should track the list's margin order by its client order ID, instrument and side")
		assert.False(t, ex.isMarginOrder("", "shared", "BTC_USD", "SELL"), "trackListSent should track the list's spot order by its client order ID, instrument and side as no margin order")
	})
	t.Run("a spot trigger order of the list sent behind a margin order on its instrument and side", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		ex.trackClientOrderID(asset.Margin, "shared", "BTC_USD", "BUY")
		requests := []*orderRequest{{trigger: &CreateAdvancedOrderRequest{}, clientOrderID: "shared", instrument: "BTC_USD", side: "BUY"}}
		ex.trackListSent([]*order.Submit{{AssetType: asset.Spot}}, requests, []int{0})
		assert.Equal(t, clientOrderSend{clientOrderID: "shared", instrument: "BTC_USD", side: "BUY", seq: requests[0].sent.seq}, requests[0].sent, "trackListSent should track the list's spot trigger order on its request's instrument and side")
		assert.False(t, ex.isMarginOrder("", "shared", "BTC_USD", "BUY"), "trackListSent should track the list's spot trigger order as the latest order on its instrument and side")
	})
	t.Run("the list's orders submitted on a pair without a delimiter as bids", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			a       asset.Item
			trigger bool
		}{
			{name: "a margin trigger order", a: asset.Margin, trigger: true},
			{name: "a margin order", a: asset.Margin},
			{name: "a spot trigger order sent behind a margin order on its instrument and side", a: asset.Spot, trigger: true},
			{name: "a spot order sent behind a margin order on its instrument and side", a: asset.Spot},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newTestExchange(t)
				if tc.a == asset.Spot {
					ex.trackClientOrderID(asset.Margin, "shared", "BTC_USD", "BUY")
				}
				s := &order.Submit{Exchange: ex.Name, Type: order.Limit, Side: order.Bid, Pair: currency.NewBTCUSD(), AssetType: tc.a, Price: 50000, Amount: 0.001, ClientOrderID: "shared"}
				if tc.trigger {
					s.Type, s.TriggerPrice = order.StopLimit, 49500
				}
				r, err := ex.newOrderRequest(s)
				require.NoError(t, err, "newOrderRequest must not error")
				ex.trackListSent([]*order.Submit{s}, []*orderRequest{r}, []int{0})
				assert.Equalf(t, tc.a == asset.Margin, ex.isMarginOrder("", "shared", "BTC_USD", "BUY"), "trackListSent should track the list's %s order by the instrument and side its request sends", tc.a)
			})
		}
	})
}

func TestTrackListRefused(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		a       asset.Item
		err     error
		tracked bool
	}{
		{name: "a list Crypto.com refused", a: asset.Margin, err: &APIError{Code: 40001, Message: "BAD_REQUEST"}},
		{name: "a list Crypto.com refused, its refusal wrapped", a: asset.Margin, err: fmt.Errorf("sending order list: %w", &APIError{Code: 40001, Message: "BAD_REQUEST"})},
		{name: "a list of spot orders Crypto.com refused, sharing margin orders' client order IDs", a: asset.Spot, err: &APIError{Code: 40001, Message: "BAD_REQUEST"}, tracked: true},
		{name: "a list whose request was cancelled", a: asset.Margin, err: context.Canceled, tracked: true},
		{name: "a list whose request failed without Crypto.com's answer", a: asset.Margin, err: request.ErrBadStatus, tracked: true},
		{name: "no error", a: asset.Margin, tracked: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			ex.SetDefaults()
			orders := []*order.Submit{{AssetType: tc.a}, {AssetType: tc.a}, {AssetType: asset.Margin}}
			requests := []*orderRequest{{clientOrderID: "first"}, {clientOrderID: "second"}, {clientOrderID: "unsent"}}
			// Other margin orders awaiting their outcomes share the spot orders' client order IDs
			if tc.a == asset.Spot {
				for _, r := range requests[:2] {
					ex.trackClientOrderID(asset.Margin, r.clientOrderID, "", "")
				}
			}
			ex.trackClientOrderID(asset.Margin, "unsent", "", "")
			ex.trackListSent(orders, requests, []int{0, 1})
			ex.trackListRefused(requests, []int{0, 1}, tc.err)
			for _, clientOrderID := range []string{"first", "second"} {
				assert.Equalf(t, tc.tracked, ex.isMarginOrder("", clientOrderID, "", ""), "trackListRefused should leave %s tracked unless Crypto.com refused the margin order sent with it, for %s", clientOrderID, tc.name)
			}
			assert.Truef(t, ex.isMarginOrder("", "unsent", "", ""), "trackListRefused should leave an order outside the list tracked, for %s", tc.name)
		})
	}
	t.Run("a refused list of margin orders sharing a client order ID", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		orders := []*order.Submit{{AssetType: asset.Margin}, {AssetType: asset.Margin}}
		requests := []*orderRequest{{clientOrderID: "shared"}, {clientOrderID: "shared"}}
		ex.trackListSent(orders, requests, []int{0, 1})
		ex.trackListRefused(requests, []int{0, 1}, &APIError{Code: 40001, Message: "BAD_REQUEST"})
		assert.False(t, ex.isMarginOrder("", "shared", "", ""), "trackListRefused should stop tracking every margin order of the refused list sent with the shared client order ID")
	})
	for _, tc := range []struct {
		name     string
		orders   []*order.Submit
		requests []*orderRequest
	}{
		{name: "spot first", orders: []*order.Submit{{AssetType: asset.Spot}, {AssetType: asset.Margin}}, requests: []*orderRequest{{clientOrderID: "spot"}, {clientOrderID: "margin"}}},
		{name: "margin first", orders: []*order.Submit{{AssetType: asset.Margin}, {AssetType: asset.Spot}}, requests: []*orderRequest{{clientOrderID: "margin"}, {clientOrderID: "spot"}}},
	} {
		t.Run("a refused list of a spot and a margin order, "+tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			ex.SetDefaults()
			ex.trackListSent(tc.orders, tc.requests, []int{0, 1})
			// Another margin order, awaiting its order ID, shares the spot order's client order ID
			ex.trackClientOrderID(asset.Margin, "spot", "", "")
			ex.trackListRefused(tc.requests, []int{0, 1}, &APIError{Code: 40001, Message: "BAD_REQUEST"})
			assert.False(t, ex.isMarginOrder("", "margin", "", ""), "trackListRefused should stop tracking the refused margin order")
			assert.True(t, ex.isMarginOrder("", "spot", "", ""), "trackListRefused should leave the refused spot order's client order ID tracked for the margin order awaiting its order ID")
		})
	}
}

func TestTrackListAnswered(t *testing.T) {
	t.Parallel()
	rejected := OrderListEntryResponse{Index: 0, Code: 318, Message: "EXCEEDS_MAX_ALLOWED_ORDERS"}
	for _, tc := range []struct {
		name           string
		a              asset.Item
		entries        []OrderListEntryResponse
		clientTracked  bool
		orderIsMargin  bool
		trackedOrderID string
	}{
		{name: "a margin order placed", a: asset.Margin, entries: []OrderListEntryResponse{{Index: 0, OrderID: "11"}}, orderIsMargin: true, trackedOrderID: "11"},
		{name: "a spot order placed", a: asset.Spot, entries: []OrderListEntryResponse{{Index: 0, OrderID: "13"}}, clientTracked: true, trackedOrderID: "13"},
		{name: "a margin order Crypto.com rejected", a: asset.Margin, entries: []OrderListEntryResponse{rejected}},
		{name: "a spot order Crypto.com rejected", a: asset.Spot, entries: []OrderListEntryResponse{rejected}, clientTracked: true},
		{name: "a margin order whose outcome is unknown", a: asset.Margin, clientTracked: true},
		{name: "a margin order accepted without an order ID", a: asset.Margin, entries: []OrderListEntryResponse{{Index: 0}}, clientTracked: true},
		{name: "a margin order accepted with its client order ID but no order ID", a: asset.Margin, entries: []OrderListEntryResponse{{Index: 0, ClientOrderID: "answered"}}, clientTracked: true},
		{name: "a margin order Crypto.com rejected without a message", a: asset.Margin, entries: []OrderListEntryResponse{{Index: 0, Code: 306}}},
		{name: "a margin order whose entries differ", a: asset.Margin, entries: []OrderListEntryResponse{{Index: 0, OrderID: "11"}, rejected}, clientTracked: true, trackedOrderID: "11"},
		{name: "a margin order whose entry names no order", a: asset.Margin, entries: []OrderListEntryResponse{{Index: -1, OrderID: "11"}}, clientTracked: true, trackedOrderID: "11"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			ex.SetDefaults()
			orders := []*order.Submit{{AssetType: tc.a}, {AssetType: asset.Margin}}
			requests := []*orderRequest{{clientOrderID: "answered"}, {clientOrderID: "unsent"}}
			// Another margin order awaiting its outcome shares the spot order's client order ID
			if tc.a == asset.Spot {
				ex.trackClientOrderID(asset.Margin, "answered", "", "")
			}
			ex.trackClientOrderID(asset.Margin, "unsent", "", "")
			ex.trackListSent(orders, requests, []int{0})
			ex.trackListAnswered(orders, requests, []int{0}, tc.entries)
			assert.Equalf(t, tc.clientTracked, ex.isMarginOrder("", "answered", "", ""), "trackListAnswered should leave the client order ID tracked only while a margin order sent with it has no known outcome, for %s", tc.name)
			if tc.trackedOrderID != "" {
				assert.Equalf(t, tc.orderIsMargin, ex.isMarginOrder(tc.trackedOrderID, "", "", ""), "trackListAnswered should track an order ID only for an order it places, as the asset it trades as, for %s", tc.name)
				if tc.a == asset.Spot {
					assert.Falsef(t, ex.isMarginOrder(tc.trackedOrderID, "answered", "", ""), "trackListAnswered should track the placed spot order by its order ID, telling it apart from the margin order sharing its client order ID, for %s", tc.name)
				}
			}
			assert.Truef(t, ex.isMarginOrder("", "unsent", "", ""), "trackListAnswered should leave an order outside the list tracked, for %s", tc.name)
		})
	}
	// The list holds the second order submitted, so its entry's index in the list is not the order's
	for _, tc := range []struct {
		name   string
		orders []*order.Submit
		margin bool
	}{
		{name: "a margin order placed from a list leaving out the spot order submitted before it", orders: []*order.Submit{{AssetType: asset.Spot}, {AssetType: asset.Margin}}, margin: true},
		{name: "a spot order placed from a list leaving out the margin order submitted before it", orders: []*order.Submit{{AssetType: asset.Margin}, {AssetType: asset.Spot}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			ex.SetDefaults()
			requests := []*orderRequest{{clientOrderID: "unlisted"}, {clientOrderID: "listed"}}
			ex.trackListSent(tc.orders, requests, []int{1})
			ex.trackListAnswered(tc.orders, requests, []int{1}, []OrderListEntryResponse{{Index: 0, OrderID: "42"}})
			assert.Equalf(t, tc.margin, ex.isMarginOrder("42", "", "", ""), "trackListAnswered should track the placed order by its order ID as the asset of the submitted order at its entry's place in the list, for %s", tc.name)
		})
	}
	// Two margin orders of a list share a client order ID, and the first is placed
	for _, tc := range []struct {
		name    string
		second  []OrderListEntryResponse
		tracked bool
	}{
		{name: "the second rejected", second: []OrderListEntryResponse{{Index: 1, Code: 318, Message: "EXCEEDS_MAX_ALLOWED_ORDERS"}}},
		{name: "the second's outcome unknown", tracked: true},
		{name: "the second accepted without an order ID", second: []OrderListEntryResponse{{Index: 1}}, tracked: true},
	} {
		t.Run("margin orders sharing a client order ID, "+tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			ex.SetDefaults()
			orders := []*order.Submit{{AssetType: asset.Margin}, {AssetType: asset.Margin}}
			requests := []*orderRequest{{clientOrderID: "shared"}, {clientOrderID: "shared"}}
			ex.trackListSent(orders, requests, []int{0, 1})
			ex.trackListAnswered(orders, requests, []int{0, 1}, append([]OrderListEntryResponse{{Index: 0, OrderID: "21"}}, tc.second...))
			assert.Equalf(t, tc.tracked, ex.isMarginOrder("", "shared", "", ""), "trackListAnswered should track the shared client order ID only while a margin order sent with it has no known outcome, with %s", tc.name)
			assert.True(t, ex.isMarginOrder("21", "", "", ""), "trackListAnswered should track the placed margin order by its order ID")
		})
	}
	t.Run("a margin order read while its answer replaces its client order ID", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		ex.SetDefaults()
		orders := []*order.Submit{{AssetType: asset.Margin}}
		entries := []OrderListEntryResponse{{Index: 0, OrderID: "m1"}}
		for range 200 {
			ex.marginOrders.Clear()
			requests := []*orderRequest{{clientOrderID: "c1"}}
			ex.trackListSent(orders, requests, []int{0})
			stop := readMarginOrder(t, ex, "m1", "c1", "", "")
			ex.trackListAnswered(orders, requests, []int{0}, entries)
			stop()
		}
	})
}

func TestModifyResponse(t *testing.T) {
	t.Parallel()
	cro := currency.NewPairWithDelimiter("CRO", "USD", currency.UnderscoreDelimiter)
	limit := order.Modify{Exchange: e.Name, OrderID: "1", ClientOrderID: "c", Type: order.Limit, Side: order.Buy, AssetType: asset.Spot, Pair: testSpotPair, Price: 77000}
	for _, tc := range []struct {
		name string
		m    order.Modify
		a    orderAmendment
		resp OrderIDResponse
		exp  *order.ModifyResponse
	}{
		{
			name: "an amendment restating the order's quantity and time in force",
			m:    limit,
			a:    orderAmendment{price: 77000, amount: 0.01, timeInForce: order.GoodTillCancel | order.PostOnly},
			resp: OrderIDResponse{OrderID: "1", ClientOrderID: "c"},
			exp:  &order.ModifyResponse{Exchange: e.Name, OrderID: "1", ClientOrderID: "c", Pair: testSpotPair, Type: order.Limit, Side: order.Buy, AssetType: asset.Spot, TimeInForce: order.GoodTillCancel | order.PostOnly, Price: 77000, Amount: 0.01},
		},
		{
			name: "a modification naming no type, given the order's, whose amended price is no limit price",
			m:    order.Modify{Exchange: e.Name, OrderID: "1", Side: order.Sell, AssetType: asset.Spot, Pair: cro, Price: 0.0279, Amount: 10, TriggerPrice: 0.028},
			a:    orderAmendment{amount: 10, orderType: order.StopMarket},
			resp: OrderIDResponse{OrderID: "1"},
			exp:  &order.ModifyResponse{Exchange: e.Name, OrderID: "1", Pair: cro, Type: order.StopMarket, Side: order.Sell, AssetType: asset.Spot, Amount: 10, TriggerPrice: 0.028},
		},
		{
			name: "a take profit named by its limit type",
			m:    order.Modify{Exchange: e.Name, OrderID: "1", Type: order.TakeProfitLimit, AssetType: asset.Spot, Pair: cro, Price: 0.0279, Amount: 10},
			a:    orderAmendment{price: 0.0279, amount: 10},
			resp: OrderIDResponse{OrderID: "1"},
			exp:  &order.ModifyResponse{Exchange: e.Name, OrderID: "1", Pair: cro, Type: order.TakeProfitLimit, AssetType: asset.Spot, Price: 0.0279, Amount: 10},
		},
		{
			name: "an order given a new client order ID",
			m:    order.Modify{Exchange: e.Name, OrderID: "1", ClientOrderID: "original", NewClientOrderID: "renamed", Type: order.Limit, AssetType: asset.Spot, Pair: testSpotPair, Price: 77000, Amount: 0.01},
			a:    orderAmendment{price: 77000, amount: 0.01},
			resp: OrderIDResponse{OrderID: "1", ClientOrderID: "renamed"},
			exp:  &order.ModifyResponse{Exchange: e.Name, OrderID: "1", ClientOrderID: "renamed", Pair: testSpotPair, Type: order.Limit, AssetType: asset.Spot, Price: 77000, Amount: 0.01},
		},
		{
			name: "an order named by its client order ID, the answer giving its order ID",
			m:    order.Modify{Exchange: e.Name, ClientOrderID: "c", Type: order.Limit, AssetType: asset.Spot, Pair: testSpotPair, Price: 77000, Amount: 0.01},
			a:    orderAmendment{price: 77000, amount: 0.01},
			resp: OrderIDResponse{OrderID: "1", ClientOrderID: "c"},
			exp:  &order.ModifyResponse{Exchange: e.Name, OrderID: "1", ClientOrderID: "c", Pair: testSpotPair, Type: order.Limit, AssetType: asset.Spot, Price: 77000, Amount: 0.01},
		},
		{
			name: "an answer naming neither ID",
			m:    limit,
			a:    orderAmendment{price: 77000, amount: 0.01},
			exp:  &order.ModifyResponse{Exchange: e.Name, OrderID: "1", ClientOrderID: "c", Pair: testSpotPair, Type: order.Limit, Side: order.Buy, AssetType: asset.Spot, Price: 77000, Amount: 0.01},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := modifyResponse(&tc.m, &tc.a, &tc.resp)
			require.NoErrorf(t, err, "modifyResponse must not error for %s", tc.name)
			assert.Equalf(t, tc.exp, got, "modifyResponse should return the modify response of %s", tc.name)
		})
	}
	for bare, market := range map[order.Type]order.Type{order.Stop: order.StopMarket, order.TakeProfit: order.TakeProfitMarket} {
		for _, price := range []float64{0, 0.0279} {
			t.Run(fmt.Sprintf("a bare %s with a price of %v", bare, price), func(t *testing.T) {
				t.Parallel()
				m := &order.Modify{Exchange: e.Name, OrderID: "1", Type: bare, AssetType: asset.Spot, Pair: cro, Price: price, Amount: 10}
				got, err := modifyResponse(m, &orderAmendment{amount: 10}, &OrderIDResponse{OrderID: "1"})
				require.NoError(t, err, "modifyResponse must not error for a bare type")
				exp := &order.ModifyResponse{Exchange: e.Name, OrderID: "1", Pair: cro, Type: market, AssetType: asset.Spot, Amount: 10}
				assert.Equal(t, exp, got, "modifyResponse should give the market type, and no price as none was sent")
			})
		}
	}
	t.Run("no modification", func(t *testing.T) {
		t.Parallel()
		_, refusal := (*order.Modify)(nil).DeriveModifyResponse()
		require.Error(t, refusal, "DeriveModifyResponse must refuse no modification")
		got, err := modifyResponse(nil, &orderAmendment{}, &OrderIDResponse{OrderID: "1"})
		assert.ErrorIs(t, err, refusal, "modifyResponse should return DeriveModifyResponse's refusal")
		assert.Nil(t, got, "modifyResponse should return no response without a modification")
	})
}

// acceptCancelList answers a cancel list request accepting each of its orders
func acceptCancelList(params string) (string, *APIError) {
	return answerCancelList(0, "")(params)
}

// answerCancelList returns a route answering each order of a cancel list request with code and message, code 0 for an
// order it cancels
func answerCancelList(code int64, message string) testRoute {
	return func(params string) (string, *APIError) {
		var list struct {
			Orders []json.RawMessage `json:"order_list"`
		}
		if err := json.Unmarshal([]byte(params), &list); err != nil {
			return "", &APIError{Code: 40001, Message: "BAD_REQUEST"}
		}
		entries := make([]string, len(list.Orders))
		for i := range entries {
			entries[i] = `{"code":` + strconv.FormatInt(code, 10) + `,"index":` + strconv.Itoa(i)
			if message != "" {
				entries[i] += `,"message":"` + message + `"`
			}
			entries[i] += "}"
		}
		return "[" + strings.Join(entries, ",") + "]", nil
	}
}

// assertJSONRequests checks a test server received the POST requests expected, in order, comparing their params as JSON
func assertJSONRequests(t *testing.T, exp, got []testRequest) {
	t.Helper()
	require.Len(t, got, len(exp), "the test server must receive the requests expected")
	for i := range exp {
		assert.Equalf(t, exp[i].Method, got[i].Method, "request %d should be for its method", i)
		assert.JSONEqf(t, exp[i].Params, got[i].Params, "request %d should send its params", i)
	}
}

func TestCancelOrders(t *testing.T) {
	t.Parallel()
	t.Run("lists of up to 10, the trading methods' before the advanced order methods'", func(t *testing.T) {
		t.Parallel()
		ex, received := newRoutesServerExchange(t, map[string]testRoute{"private/cancel-order-list": acceptCancelList, "private/advanced/cancel-order-list": acceptCancelList})
		// 11 orders of each kind fill a list of 10 and start another, and the advanced order sent first is still cancelled
		// after the trading methods' lists
		cancels := make([]orderCancel, 1, 22)
		cancels[0] = orderCancel{OrderID: "101", Advanced: true}
		exp := map[string]string{"101": "PENDING_CANCEL", "c11": "PENDING_CANCEL", "c111": "PENDING_CANCEL"}
		regularIDs := make([]string, 0, 10)
		advancedIDs := make([]string, 1, 10)
		advancedIDs[0] = `{"order_id":"101"}`
		for i := range 10 {
			id := strconv.Itoa(i + 1)
			cancels = append(cancels, orderCancel{OrderID: id})
			exp[id] = "PENDING_CANCEL"
			regularIDs = append(regularIDs, `{"order_id":"`+id+`"}`)
		}
		cancels = append(cancels, orderCancel{ClientOrderID: "c11"})
		for i := range 9 {
			id := strconv.Itoa(102 + i)
			cancels = append(cancels, orderCancel{OrderID: id, Advanced: true})
			exp[id] = "PENDING_CANCEL"
			advancedIDs = append(advancedIDs, `{"order_id":"`+id+`"}`)
		}
		cancels = append(cancels, orderCancel{ClientOrderID: "c111", Advanced: true})
		got, err := ex.cancelOrders(t.Context(), cancels)
		require.NoError(t, err, "cancelOrders must not error")
		assert.Equal(t, exp, got, "cancelOrders should report every order pending cancellation, keyed by its order ID or else its client order ID")
		assertJSONRequests(t, []testRequest{
			{Method: "private/cancel-order-list", Params: `{"contingency_type":"LIST","order_list":[` + strings.Join(regularIDs, ",") + `]}`},
			{Method: "private/cancel-order-list", Params: `{"contingency_type":"LIST","order_list":[{"client_oid":"c11"}]}`},
			{Method: "private/advanced/cancel-order-list", Params: `{"order_list":[` + strings.Join(advancedIDs, ",") + `]}`},
			{Method: "private/advanced/cancel-order-list", Params: `{"order_list":[{"client_oid":"c111"}]}`},
		}, received())
	})
	for _, tc := range []struct {
		name     string
		cancels  []orderCancel
		regular  testRoute
		advanced testRoute
		exp      map[string]string
		requests []testRequest
	}{
		{
			name:     "an order the trading methods refuse, which the advanced order methods cancel",
			cancels:  []orderCancel{{OrderID: "1"}, {OrderID: "2"}, {OrderID: "3", Advanced: true}},
			regular:  testResult(`[{"code":0,"index":0},{"code":316,"index":1,"message":"NO_ACTIVE_ORDER"}]`),
			advanced: acceptCancelList,
			exp:      map[string]string{"1": "PENDING_CANCEL", "2": "PENDING_CANCEL", "3": "PENDING_CANCEL"},
			requests: []testRequest{
				{Method: "private/cancel-order-list", Params: `{"contingency_type":"LIST","order_list":[{"order_id":"1"},{"order_id":"2"}]}`},
				{Method: "private/advanced/cancel-order-list", Params: `{"order_list":[{"order_id":"3"},{"order_id":"2"}]}`},
			},
		},
		{
			name:     "an order both methods refuse",
			cancels:  []orderCancel{{ClientOrderID: "c"}},
			regular:  testResult(`[{"code":316,"index":0,"message":"NO_ACTIVE_ORDER"}]`),
			advanced: testResult(`[{"code":40401,"index":0,"message":"NOT_FOUND"}]`),
			exp:      map[string]string{"c": "316 NO_ACTIVE_ORDER; 40401 NOT_FOUND"},
			requests: []testRequest{
				{Method: "private/cancel-order-list", Params: `{"contingency_type":"LIST","order_list":[{"client_oid":"c"}]}`},
				{Method: "private/advanced/cancel-order-list", Params: `{"order_list":[{"client_oid":"c"}]}`},
			},
		},
		{
			name:     "an order the trading methods refuse and the advanced order methods' answer leaves out",
			cancels:  []orderCancel{{OrderID: "1"}},
			regular:  testResult(`[{"code":316,"index":0,"message":"NO_ACTIVE_ORDER"}]`),
			advanced: testResult(`[]`),
			exp:      map[string]string{"1": "316 NO_ACTIVE_ORDER; no result for the order"},
			requests: []testRequest{
				{Method: "private/cancel-order-list", Params: `{"contingency_type":"LIST","order_list":[{"order_id":"1"}]}`},
				{Method: "private/advanced/cancel-order-list", Params: `{"order_list":[{"order_id":"1"}]}`},
			},
		},
		{
			name:     "an order refused for the request, which the advanced order methods would refuse too",
			cancels:  []orderCancel{{OrderID: "1"}},
			regular:  testResult(`[{"code":42901,"index":0,"message":"TOO_MANY_REQUESTS"}]`),
			exp:      map[string]string{"1": "42901 TOO_MANY_REQUESTS"},
			requests: []testRequest{{Method: "private/cancel-order-list", Params: `{"contingency_type":"LIST","order_list":[{"order_id":"1"}]}`}},
		},
		{
			name:     "a trigger order the advanced order methods refuse",
			cancels:  []orderCancel{{OrderID: "3", Advanced: true}},
			advanced: testResult(`[{"code":40401,"index":0,"message":"NOT_FOUND"}]`),
			exp:      map[string]string{"3": "40401 NOT_FOUND"},
			requests: []testRequest{{Method: "private/advanced/cancel-order-list", Params: `{"order_list":[{"order_id":"3"}]}`}},
		},
		{name: "no orders", exp: map[string]string{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			routes := make(map[string]testRoute)
			if tc.regular != nil {
				routes["private/cancel-order-list"] = tc.regular
			}
			if tc.advanced != nil {
				routes["private/advanced/cancel-order-list"] = tc.advanced
			}
			ex, received := newRoutesServerExchange(t, routes)
			got, err := ex.cancelOrders(t.Context(), tc.cancels)
			require.NoErrorf(t, err, "cancelOrders must not error for %s", tc.name)
			assert.Equalf(t, tc.exp, got, "cancelOrders should report the outcome of %s", tc.name)
			assertJSONRequests(t, tc.requests, received())
		})
	}
	t.Run("a list whose request fails, stopping the lists after it", func(t *testing.T) {
		t.Parallel()
		var lists atomic.Int64
		ex, received := newRoutesServerExchange(t, map[string]testRoute{"private/cancel-order-list": func(params string) (string, *APIError) {
			if lists.Add(1) == 1 {
				return acceptCancelList(params)
			}
			return "", &APIError{Code: 50001, Message: "INTERNAL_SERVER_ERROR"}
		}})
		cancels := make([]orderCancel, 1, 12)
		cancels[0] = orderCancel{OrderID: "101", Advanced: true}
		exp := make(map[string]string, 10)
		for i := range 11 {
			id := strconv.Itoa(i + 1)
			cancels = append(cancels, orderCancel{OrderID: id})
			if i < 10 {
				exp[id] = "PENDING_CANCEL"
			}
		}
		got, err := ex.cancelOrders(t.Context(), cancels)
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "cancelOrders must return the error of the list whose request failed")
		assert.Equal(t, &APIError{Code: 50001, Message: "INTERNAL_SERVER_ERROR"}, apiErr, "cancelOrders should return Crypto.com's refusal")
		assert.Equal(t, exp, got, "cancelOrders should return the outcomes of the list sent before the one that failed")
		requests := received()
		require.Len(t, requests, 2, "cancelOrders must send no list after the one that failed")
		assert.Equal(t, "private/cancel-order-list", requests[1].Method, "cancelOrders should send the trading methods' second list last")
	})
	t.Run("an advanced order list whose request fails", func(t *testing.T) {
		t.Parallel()
		ex, received := newRoutesServerExchange(t, map[string]testRoute{
			"private/cancel-order-list": acceptCancelList,
			"private/advanced/cancel-order-list": func(string) (string, *APIError) {
				return "", &APIError{Code: 50001, Message: "INTERNAL_SERVER_ERROR"}
			},
		})
		got, err := ex.cancelOrders(t.Context(), []orderCancel{{OrderID: "1"}, {OrderID: "2", Advanced: true}})
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "cancelOrders must return the error of the advanced order list whose request failed")
		assert.Equal(t, &APIError{Code: 50001, Message: "INTERNAL_SERVER_ERROR"}, apiErr, "cancelOrders should return Crypto.com's refusal")
		assert.Equal(t, map[string]string{"1": "PENDING_CANCEL"}, got, "cancelOrders should return the outcomes of the lists sent before the one that failed")
		assert.Len(t, received(), 2, "cancelOrders should send both lists")
	})
	for _, tc := range []struct {
		name    string
		cancels []orderCancel
	}{
		{name: "an order named by neither ID", cancels: []orderCancel{{OrderID: "1"}, {}}},
		{name: "a trigger order named by neither ID", cancels: []orderCancel{{Advanced: true}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, received := newRoutesServerExchange(t, nil)
			got, err := ex.cancelOrders(t.Context(), tc.cancels)
			assert.ErrorIsf(t, err, errOrderIDRequired, "cancelOrders should refuse %s", tc.name)
			assert.Emptyf(t, got, "cancelOrders should report no outcome for %s", tc.name)
			assert.Emptyf(t, received(), "cancelOrders should send no list for %s", tc.name)
		})
	}
	t.Run("orders cancelled", func(t *testing.T) {
		t.Parallel()
		if !mockTests || e.HTTPRecording {
			t.Skip("the recorded trigger orders are not the account's, so Crypto.com would refuse to cancel them")
		}
		got, err := e.cancelOrders(t.Context(), []orderCancel{{OrderID: "289991951579667814", Advanced: true}, {ClientOrderID: "my_tp_order", Advanced: true}})
		require.NoError(t, err, "cancelOrders must not error")
		assert.Equal(t, map[string]string{"289991951579667814": "PENDING_CANCEL", "my_tp_order": "PENDING_CANCEL"}, got, "cancelOrders should report each order pending cancellation")
	})
	t.Run("orders Crypto.com does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests, canManipulateRealOrders)
		ex := e
		if mockTests {
			ex, _ = newRoutesServerExchange(t, map[string]testRoute{"private/cancel-order-list": answerCancelList(212, "INVALID_ORDERID"), "private/advanced/cancel-order-list": answerCancelList(40401, "NOT_FOUND")})
		}
		got, err := ex.cancelOrders(t.Context(), []orderCancel{{OrderID: "1"}, {OrderID: "2", Advanced: true}})
		require.NoError(t, err, "cancelOrders must not error")
		require.Len(t, got, 2, "cancelOrders must report the outcome of each order")
		assertStatusRefusedFor(t, got["1"], []int64{212, 40401}, noActiveOrderCodes, "cancelOrders")
		assertStatusRefusedFor(t, got["2"], []int64{40401}, noActiveOrderCodes, "cancelOrders of a trigger order")
	})
}

func TestOrderCancelCancelID(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		c    orderCancel
		exp  string
	}{
		{name: "an order ID", c: orderCancel{OrderID: "1"}, exp: "1"},
		{name: "an order ID beside a client order ID", c: orderCancel{OrderID: "1", ClientOrderID: "c"}, exp: "1"},
		{name: "a client order ID", c: orderCancel{ClientOrderID: "c"}, exp: "c"},
		{name: "a trigger order's client order ID", c: orderCancel{ClientOrderID: "c", Advanced: true}, exp: "c"},
		{name: "neither ID", c: orderCancel{}, exp: ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, tc.c.cancelID(), "cancelID should key an order named by %s", tc.name)
		})
	}
}

func TestOrderByID(t *testing.T) {
	t.Parallel()
	held := testResult(`{"order_id":"1","client_oid":"c","order_type":"LIMIT","side":"BUY","status":"ACTIVE","instrument_name":"BTC_USD"}`)
	exp := &OrderResponse{OrderID: "1", ClientOrderID: "c", OrderType: OrderTypeLimit, Side: SideBuy, Status: OrderStatusActive, InstrumentName: "BTC_USD"}
	for _, tc := range []struct {
		name                   string
		orderID, clientOrderID string
		routes                 map[string]testRoute
		advanced               bool
		requests               []testRequest
	}{
		{
			name:     "an order the trading methods hold",
			orderID:  "1",
			routes:   map[string]testRoute{"private/get-order-detail": held},
			requests: []testRequest{{Method: "private/get-order-detail", Params: `{"order_id":"1"}`}},
		},
		{
			name:          "an order named by its client order ID",
			clientOrderID: "c",
			routes:        map[string]testRoute{"private/get-order-detail": held},
			requests:      []testRequest{{Method: "private/get-order-detail", Params: `{"client_oid":"c"}`}},
		},
		{
			name:     "an order the advanced order methods hold",
			orderID:  "1",
			routes:   map[string]testRoute{"private/get-order-detail": testRefusal(40401, "NOT_FOUND"), "private/advanced/get-order-detail": held},
			advanced: true,
			requests: []testRequest{
				{Method: "private/get-order-detail", Params: `{"order_id":"1"}`},
				{Method: "private/advanced/get-order-detail", Params: `{"order_id":"1"}`},
			},
		},
		{
			name:          "an order the advanced order methods hold, named by both IDs",
			orderID:       "1",
			clientOrderID: "c",
			routes:        map[string]testRoute{"private/get-order-detail": testRefusal(212, "INVALID_ORDERID"), "private/advanced/get-order-detail": held},
			advanced:      true,
			requests: []testRequest{
				{Method: "private/get-order-detail", Params: `{"order_id":"1","client_oid":"c"}`},
				{Method: "private/advanced/get-order-detail", Params: `{"order_id":"1","client_oid":"c"}`},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, received := newRoutesServerExchange(t, tc.routes)
			got, advanced, err := ex.orderByID(t.Context(), tc.orderID, tc.clientOrderID)
			require.NoErrorf(t, err, "orderByID must not error for %s", tc.name)
			assert.Equalf(t, exp, got, "orderByID should return %s", tc.name)
			assert.Equalf(t, tc.advanced, advanced, "orderByID should tell whether the advanced order methods hold %s", tc.name)
			assertJSONRequests(t, tc.requests, received())
		})
	}
	t.Run("an order neither method holds", func(t *testing.T) {
		t.Parallel()
		ex, received := newRoutesServerExchange(t, map[string]testRoute{"private/get-order-detail": testRefusal(40401, "NOT_FOUND"), "private/advanced/get-order-detail": testRefusal(316, "NO_ACTIVE_ORDER")})
		got, advanced, err := ex.orderByID(t.Context(), "1", "")
		assert.ErrorContains(t, err, "40401 NOT_FOUND", "orderByID should report the trading methods' refusal")
		assert.ErrorContains(t, err, "316 NO_ACTIVE_ORDER", "orderByID should report the advanced order methods' refusal")
		assert.Nil(t, got, "orderByID should return no order")
		assert.False(t, advanced, "orderByID should report no advanced order")
		assert.Len(t, received(), 2, "orderByID should look the order up with both methods")
	})
	t.Run("a lookup refused for the request", func(t *testing.T) {
		t.Parallel()
		ex, received := newRoutesServerExchange(t, map[string]testRoute{"private/get-order-detail": testRefusal(codeTooManyRequests, "TOO_MANY_REQUESTS")})
		got, _, err := ex.orderByID(t.Context(), "1", "")
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "orderByID must return Crypto.com's refusal")
		assert.Equal(t, &APIError{Code: codeTooManyRequests, Message: "TOO_MANY_REQUESTS"}, apiErr, "orderByID should return the refusal of the request")
		assert.Nil(t, got, "orderByID should return no order")
		assert.Len(t, received(), 1, "orderByID should not look up with the advanced order methods an order whose request was refused, which they would refuse too")
	})
	t.Run("a lookup that fails", func(t *testing.T) {
		t.Parallel()
		got, _, err := newUnavailableServerExchange(t).orderByID(t.Context(), "1", "")
		assert.ErrorIs(t, err, request.ErrBadStatus, "orderByID should return the request's failure")
		assert.Nil(t, got, "orderByID should return no order")
	})
	t.Run("an order named by neither ID", func(t *testing.T) {
		t.Parallel()
		ex, received := newRoutesServerExchange(t, nil)
		_, _, err := ex.orderByID(t.Context(), "", "")
		assert.ErrorIs(t, err, errOrderIDRequired, "orderByID should refuse an order named by neither ID")
		assert.Empty(t, received(), "orderByID should send no lookup for an order named by neither ID")
	})
	t.Run("an order the account holds", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		if e.HTTPRecording {
			t.Skip("the recorded order is not the account's, so a recording cannot look it up")
		}
		orderID := "6530219466236720403"
		if !mockTests {
			// liveTestOrderID is the order ID of a BTCUSD-PERP limit order of the account's, other than a leg of an OCO,
			// OTO or OTOCO; please supply your own for live testing
			liveTestOrderID := ""
			if liveTestOrderID == "" {
				t.Skip("liveTestOrderID names no order of the account's to look up")
			}
			orderID = liveTestOrderID
		}
		got, advanced, err := e.orderByID(t.Context(), orderID, "")
		require.NoError(t, err, "orderByID must not error")
		if mockTests {
			assert.Equal(t, tradingTestOrderDetail(), got, "orderByID should return every field of the order")
		} else {
			assert.Equal(t, orderID, got.OrderID, "orderByID should return the order asked for")
			assert.Equal(t, "BTCUSD-PERP", got.InstrumentName, "orderByID should return the order's instrument")
			assert.Equal(t, OrderTypeLimit, got.OrderType, "orderByID should return the limit order's type")
			assert.Positive(t, got.LimitPrice.Float64(), "orderByID should return the order's limit price")
		}
		assert.False(t, advanced, "orderByID should find the order with the trading methods")
	})
	t.Run("an order Crypto.com does not know", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex := e
		if mockTests {
			ex, _ = newRoutesServerExchange(t, map[string]testRoute{"private/get-order-detail": testRefusal(212, "INVALID_ORDERID"), "private/advanced/get-order-detail": testRefusal(40401, "NOT_FOUND")})
		}
		got, advanced, err := ex.orderByID(t.Context(), "1", "")
		assertEachRefusedFor(t, err, []int64{212, 40401}, unknownOrderCodes, "orderByID")
		assert.Nil(t, got, "orderByID should return no order")
		assert.False(t, advanced, "orderByID should report no advanced order")
	})
}

func TestRequestInstrument(t *testing.T) { //nolint:tparallel // the cases run in order on e
	t.Parallel()
	for _, tc := range []struct {
		name  string
		a     asset.Item
		pairs currency.Pairs
		exp   string
	}{
		{name: "no pairs, every instrument", a: asset.Spot},
		{name: "a spot pair", a: asset.Spot, pairs: currency.Pairs{testSpotPair}, exp: "BTC_USD"},
		{name: "a perpetual swap", a: asset.PerpetualSwap, pairs: currency.Pairs{testPerpetualPair}, exp: "BTCUSD-PERP"},
		{name: "several pairs, every instrument", a: asset.Spot, pairs: currency.Pairs{testSpotPair, spotETHUSD}},
		{name: "several pairs, one of them empty", a: asset.Spot, pairs: currency.Pairs{testSpotPair, currency.EMPTYPAIR}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := e.requestInstrument(tc.a, tc.pairs)
			require.NoErrorf(t, err, "requestInstrument must not error for %s", tc.name)
			assert.Equalf(t, tc.exp, got, "requestInstrument should name the instrument of %s", tc.name)
		})
	}
	for _, tc := range []struct {
		name  string
		a     asset.Item
		pairs currency.Pairs
		err   error
	}{
		{name: "an empty pair", a: asset.Spot, pairs: currency.Pairs{currency.EMPTYPAIR}, err: currency.ErrCurrencyPairEmpty},
		{name: "a pair of an unsupported asset", a: asset.Options, pairs: currency.Pairs{testSpotPair}, err: asset.ErrNotSupported},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := e.requestInstrument(tc.a, tc.pairs)
			assert.ErrorIsf(t, err, tc.err, "requestInstrument should refuse %s", tc.name)
		})
	}
}

func TestOpenOrders(t *testing.T) {
	t.Parallel()
	routes := map[string]testRoute{
		"private/get-open-orders":          testResult(`{"data":[{"order_id":"1","order_type":"LIMIT","side":"BUY","status":"ACTIVE","instrument_name":"BTCUSD-PERP"}]}`),
		"private/advanced/get-open-orders": testResult(`{"data":[{"order_id":"2","order_type":"STOP_LOSS","side":"SELL","status":"ACTIVE","instrument_name":"BTCUSD-PERP","ref_price":"74000"}]}`),
	}
	expOpen := []OrderResponse{{OrderID: "1", OrderType: OrderTypeLimit, Side: SideBuy, Status: OrderStatusActive, InstrumentName: "BTCUSD-PERP"}}
	expAdvanced := []OrderResponse{{OrderID: "2", OrderType: OrderTypeStopLoss, Side: SideSell, Status: OrderStatusActive, InstrumentName: "BTCUSD-PERP", ReferencePrice: preciseNumber("74000")}}
	for _, tc := range []struct {
		name   string
		pairs  currency.Pairs
		params string
	}{
		{name: "a pair's orders", pairs: currency.Pairs{testPerpetualPair}, params: `{"instrument_name":"BTCUSD-PERP"}`},
		{name: "every instrument's orders", params: `{}`},
		{name: "several pairs' orders, from every instrument's", pairs: currency.Pairs{testPerpetualPair, currency.NewPairWithDelimiter("ETHUSD", "PERP", currency.DashDelimiter)}, params: `{}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, received := newRoutesServerExchange(t, routes)
			open, advanced, err := ex.openOrders(t.Context(), asset.PerpetualSwap, tc.pairs)
			require.NoErrorf(t, err, "openOrders must not error for %s", tc.name)
			assert.Equalf(t, expOpen, open, "openOrders should return the trading methods' open orders for %s", tc.name)
			assert.Equalf(t, expAdvanced, advanced, "openOrders should return the advanced order methods' open orders for %s", tc.name)
			assertJSONRequests(t, []testRequest{{Method: "private/get-open-orders", Params: tc.params}, {Method: "private/advanced/get-open-orders", Params: tc.params}}, received())
		})
	}
	t.Run("an empty pair", func(t *testing.T) {
		t.Parallel()
		ex, received := newRoutesServerExchange(t, nil)
		_, _, err := ex.openOrders(t.Context(), asset.PerpetualSwap, currency.Pairs{currency.EMPTYPAIR})
		assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "openOrders should refuse an empty pair")
		assert.Empty(t, received(), "openOrders should send no request for an empty pair")
	})
	for _, tc := range []struct {
		name, refused string
		requests      int
	}{
		{name: "the open orders' failure", refused: "private/get-open-orders", requests: 1},
		{name: "the open trigger orders' failure", refused: "private/advanced/get-open-orders", requests: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			failing := maps.Clone(routes)
			failing[tc.refused] = func(string) (string, *APIError) { return "", &APIError{Code: 50001, Message: "INTERNAL_SERVER_ERROR"} }
			ex, received := newRoutesServerExchange(t, failing)
			open, advanced, err := ex.openOrders(t.Context(), asset.PerpetualSwap, nil)
			var apiErr *APIError
			require.ErrorAsf(t, err, &apiErr, "openOrders must return %s", tc.name)
			assert.Equalf(t, &APIError{Code: 50001, Message: "INTERNAL_SERVER_ERROR"}, apiErr, "openOrders should return Crypto.com's refusal for %s", tc.name)
			assert.Nilf(t, open, "openOrders should return no open orders for %s", tc.name)
			assert.Nilf(t, advanced, "openOrders should return no open trigger orders for %s", tc.name)
			assert.Lenf(t, received(), tc.requests, "openOrders should send no request after %s", tc.name)
		})
	}
	t.Run("the account's open orders", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		ex := e
		if mockTests {
			ex, _ = newRoutesServerExchange(t, routes)
		}
		p := testPair(t, asset.PerpetualSwap)
		name, err := ex.instrumentName(asset.PerpetualSwap, p)
		require.NoError(t, err, "instrumentName must not error")
		open, advanced, err := ex.openOrders(t.Context(), asset.PerpetualSwap, currency.Pairs{p})
		require.NoError(t, err, "openOrders must not error")
		for _, o := range slices.Concat(open, advanced) {
			assert.Equalf(t, name, o.InstrumentName, "openOrders should return only %s's orders", name)
		}
	})
}

func TestOrderDetails(t *testing.T) { //nolint:tparallel // the cases run in order on e before the later calls of orderDetails
	t.Parallel()
	orders := []OrderResponse{
		{OrderID: "1", OrderType: OrderTypeLimit, Side: SideBuy, Status: OrderStatusActive, InstrumentName: "BTC_USD", Quantity: preciseNumber("0.01"), LimitPrice: preciseNumber("78000")},
		{OrderID: "2", OrderType: OrderTypeLimit, Side: SideBuy, Status: OrderStatusActive, InstrumentName: "BTC_USD", ExecutionInstructions: []string{ExecutionInstructionMarginOrder}, Quantity: preciseNumber("0.01"), LimitPrice: preciseNumber("78000")},
		{OrderID: "3", OrderType: OrderTypeLimit, Side: SideBuy, Status: OrderStatusActive, InstrumentName: "BTCUSD-PERP", Quantity: preciseNumber("0.01"), LimitPrice: preciseNumber("78000")},
		{OrderID: "4", OrderType: OrderTypeLimit, Side: SideBuy, Status: OrderStatusActive, InstrumentName: "BTCUSD-261030", Quantity: preciseNumber("0.01"), LimitPrice: preciseNumber("78000")},
		{OrderID: "5", OrderType: OrderTypeMarket, Side: SideSell, Status: OrderStatusFilled, InstrumentName: "BTC_USD", Quantity: preciseNumber("0.02"), CumulativeQuantity: preciseNumber("0.02"), UpdateTime: types.Time(time.UnixMilli(1792890500000))},
	}
	active := order.Detail{Exchange: e.Name, Side: order.Buy, Type: order.Limit, Status: order.Active, Price: 78000, Amount: 0.01, RemainingAmount: 0.01, CostAsset: currency.USD}
	detail := func(orderID string, a asset.Item, p currency.Pair) order.Detail {
		d := active
		d.OrderID, d.AssetType, d.Pair = orderID, a, p
		switch {
		case a.IsFutures():
			d.MarginType, d.SettlementCurrency = margin.Multi, currency.USD
		case a == asset.Margin:
			d.MarginType = margin.Multi
		}
		return d
	}
	for _, tc := range []struct {
		a   asset.Item
		exp []order.Detail
	}{
		{a: asset.Spot, exp: []order.Detail{
			detail("1", asset.Spot, testSpotPair),
			{Exchange: e.Name, OrderID: "5", Pair: testSpotPair, AssetType: asset.Spot, Side: order.Sell, Type: order.Market, Status: order.Filled, Amount: 0.02, ExecutedAmount: 0.02, CostAsset: currency.USD, LastUpdated: time.UnixMilli(1792890500000), CloseTime: time.UnixMilli(1792890500000)},
		}},
		{a: asset.Margin, exp: []order.Detail{detail("2", asset.Margin, testSpotPair)}},
		{a: asset.PerpetualSwap, exp: []order.Detail{detail("3", asset.PerpetualSwap, testPerpetualPair)}},
		{a: asset.Futures, exp: []order.Detail{detail("4", asset.Futures, testFuturesPair)}},
		{a: asset.Options, exp: []order.Detail{}},
	} {
		t.Run(tc.a.String(), func(t *testing.T) {
			got, err := e.orderDetails(orders, tc.a)
			require.NoErrorf(t, err, "orderDetails must not error for %s", tc.a)
			assert.Equalf(t, tc.exp, got, "orderDetails should return only the %s orders, in order", tc.a)
		})
	}
	t.Run("no orders", func(t *testing.T) {
		got, err := e.orderDetails(nil, asset.Spot)
		require.NoError(t, err, "orderDetails must not error without orders")
		assert.Empty(t, got, "orderDetails should return no details without orders")
	})
	for _, tc := range []struct {
		name    string
		invalid OrderResponse
		err     error
	}{
		{name: "a malformed instrument", invalid: OrderResponse{OrderID: "6", OrderType: OrderTypeLimit, Side: SideBuy, Status: OrderStatusActive, InstrumentName: "_USD"}, err: errMalformedInstrumentName},
		{name: "an order of an unknown side", invalid: OrderResponse{OrderID: "6", OrderType: OrderTypeLimit, Side: "HOLD", Status: OrderStatusActive, InstrumentName: "BTC_USD"}, err: order.ErrSideIsInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := e.orderDetails([]OrderResponse{orders[0], tc.invalid}, asset.Spot)
			assert.ErrorIsf(t, err, tc.err, "orderDetails should refuse %s", tc.name)
			assert.Nilf(t, got, "orderDetails should return none of the orders when it refuses %s", tc.name)
		})
	}
}

func TestOrderHistory(t *testing.T) {
	t.Parallel()
	ns := func(at time.Time) string { return strconv.FormatInt(at.UnixNano(), 10) }
	ms := func(at time.Time) string { return strconv.FormatInt(at.UnixMilli(), 10) }
	end := testWindowStart
	start := end.Add(-12 * time.Hour)
	day := end.Add(-privateHistoryWindow)
	window := func(method, instrument string, from, to time.Time) testRequest {
		limit := `100`
		if strings.HasPrefix(method, "private/advanced/") {
			limit = `"100"`
		}
		params := `"start_time":"` + ns(from) + `","end_time":"` + ns(to) + `","limit":` + limit
		if instrument != "" {
			params = `"instrument_name":"` + instrument + `",` + params
		}
		return testRequest{Method: method, Params: "{" + params + "}"}
	}
	// Order 0 was created before every window the cases request, which is left out
	orders := testResult(`{"data":[{"order_id":"1","create_time":"` + ms(end.Add(-time.Hour)) + `"},{"order_id":"0","create_time":"` + ms(end.Add(-25*time.Hour)) + `"}]}`)
	triggers := testResult(`{"data":[{"order_id":"2","order_type":"STOP_LOSS","create_time":"` + ms(end.Add(-2*time.Hour)) + `"}]}`)
	exp := []OrderResponse{
		{OrderID: "1", CreateTime: types.Time(end.Add(-time.Hour))},
		{OrderID: "2", OrderType: OrderTypeStopLoss, CreateTime: types.Time(end.Add(-2 * time.Hour))},
	}
	for _, tc := range []struct {
		name       string
		instrument string
		start      time.Time
		requests   []testRequest
	}{
		{
			name:     "every instrument's orders over a window of a day or less",
			start:    start,
			requests: []testRequest{window("private/get-order-history", "", start, end), window("private/advanced/get-order-history", "", start, end)},
		},
		{
			name:       "an instrument's orders",
			instrument: "BTCUSD-PERP",
			start:      start,
			requests:   []testRequest{window("private/get-order-history", "BTCUSD-PERP", start, end), window("private/advanced/get-order-history", "BTCUSD-PERP", start, end)},
		},
		{
			name:     "no start time, the day before the end",
			requests: []testRequest{window("private/get-order-history", "", day, end), window("private/advanced/get-order-history", "", day, end)},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, received := newRoutesServerExchange(t, map[string]testRoute{"private/get-order-history": orders, "private/advanced/get-order-history": triggers})
			got, err := ex.orderHistory(t.Context(), tc.instrument, tc.start, end)
			require.NoErrorf(t, err, "orderHistory must not error for %s", tc.name)
			assert.Equalf(t, exp, got, "orderHistory should return the window's orders, then its trigger orders, for %s", tc.name)
			assertJSONRequests(t, tc.requests, received())
		})
	}
	t.Run("a window longer than a day, a day at a time from its end", func(t *testing.T) {
		t.Parallel()
		from := end.Add(-36 * time.Hour)
		ex, received := newRoutesServerExchange(t, map[string]testRoute{
			"private/get-order-history":          testResult(`{"data":[{"order_id":"1","create_time":"` + ms(end.Add(-time.Hour)) + `"},{"order_id":"3","create_time":"` + ms(end.Add(-30*time.Hour)) + `"}]}`),
			"private/advanced/get-order-history": testResult(`{"data":[]}`),
		})
		got, err := ex.orderHistory(t.Context(), "", from, end)
		require.NoError(t, err, "orderHistory must not error")
		expOrders := []OrderResponse{{OrderID: "1", CreateTime: types.Time(end.Add(-time.Hour))}, {OrderID: "3", CreateTime: types.Time(end.Add(-30 * time.Hour))}}
		assert.Equal(t, expOrders, got, "orderHistory should return each day's orders, the latest day's first")
		assertJSONRequests(t, []testRequest{
			window("private/get-order-history", "", day, end),
			window("private/get-order-history", "", from, day),
			window("private/advanced/get-order-history", "", day, end),
			window("private/advanced/get-order-history", "", from, day),
		}, received())
	})
	t.Run("no end time, the current time", func(t *testing.T) {
		t.Parallel()
		ex, received := newRoutesServerExchange(t, map[string]testRoute{"private/get-order-history": testResult(`{"data":[]}`), "private/advanced/get-order-history": testResult(`{"data":[]}`)})
		before := time.Now()
		_, err := ex.orderHistory(t.Context(), "", time.Time{}, time.Time{})
		after := time.Now()
		require.NoError(t, err, "orderHistory must not error without a window")
		requests := received()
		require.Len(t, requests, 2, "orderHistory must request each history once")
		for _, r := range requests {
			var sent struct {
				StartTime int64 `json:"start_time,string"`
				EndTime   int64 `json:"end_time,string"`
			}
			require.NoErrorf(t, json.Unmarshal([]byte(r.Params), &sent), "%s's params must decode", r.Method)
			assert.GreaterOrEqualf(t, sent.EndTime, before.UnixNano(), "orderHistory should end %s's window at the current time", r.Method)
			assert.LessOrEqualf(t, sent.EndTime, after.UnixNano(), "orderHistory should end %s's window at the current time", r.Method)
			assert.Equalf(t, privateHistoryWindow.Nanoseconds(), sent.EndTime-sent.StartTime, "orderHistory should start %s's window the day before its end", r.Method)
		}
	})
	for _, tc := range []struct {
		name       string
		start, end time.Time
		err        error
	}{
		{name: "a start after the end", start: end, end: start, err: common.ErrStartAfterEnd},
		{name: "a start at the end", start: end, end: end, err: common.ErrStartEqualsEnd},
		{name: "a start after the current time", start: time.Now().Add(time.Hour), end: time.Now().Add(2 * time.Hour), err: common.ErrStartAfterTimeNow},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, received := newRoutesServerExchange(t, nil)
			_, err := ex.orderHistory(t.Context(), "", tc.start, tc.end)
			assert.ErrorIsf(t, err, tc.err, "orderHistory should refuse %s", tc.name)
			assert.Emptyf(t, received(), "orderHistory should send no request for %s", tc.name)
		})
	}
	for _, tc := range []struct {
		name, refused string
		requests      int
	}{
		{name: "the orders' failure", refused: "private/get-order-history", requests: 1},
		{name: "the trigger orders' failure", refused: "private/advanced/get-order-history", requests: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			routes := map[string]testRoute{"private/get-order-history": orders, "private/advanced/get-order-history": triggers}
			routes[tc.refused] = func(string) (string, *APIError) { return "", &APIError{Code: 50001, Message: "INTERNAL_SERVER_ERROR"} }
			ex, received := newRoutesServerExchange(t, routes)
			got, err := ex.orderHistory(t.Context(), "", start, end)
			var apiErr *APIError
			require.ErrorAsf(t, err, &apiErr, "orderHistory must return %s", tc.name)
			assert.Equalf(t, &APIError{Code: 50001, Message: "INTERNAL_SERVER_ERROR"}, apiErr, "orderHistory should return Crypto.com's refusal for %s", tc.name)
			assert.Nilf(t, got, "orderHistory should return no orders for %s", tc.name)
			assert.Lenf(t, received(), tc.requests, "orderHistory should send no request after %s", tc.name)
		})
	}
	t.Run("the account's order history", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		to := time.Now()
		from := to.Add(-time.Hour)
		ex := e
		if mockTests {
			ex, _ = newRoutesServerExchange(t, map[string]testRoute{
				"private/get-order-history":          testResult(`{"data":[{"order_id":"1","create_time":"` + ms(to.Add(-time.Minute)) + `"}]}`),
				"private/advanced/get-order-history": testResult(`{"data":[{"order_id":"2","create_time":"` + ms(from.Add(-time.Minute)) + `"}]}`),
			})
		}
		got, err := ex.orderHistory(mockRequestContext(t), "", from, to)
		require.NoError(t, err, "orderHistory must not error")
		for i := range got {
			_, at := orderRecord(&got[i])
			assert.Falsef(t, at.Before(from) || !at.Before(to), "orderHistory should return only orders created in the window, not order %s at %s", got[i].OrderID, at)
		}
	})
}

func TestLatestValuation(t *testing.T) {
	t.Parallel()
	t.Run("the latest value", func(t *testing.T) {
		t.Parallel()
		ex, received := newRoutesServerExchange(t, map[string]testRoute{"public/get-valuations": testResult(`{"instrument_name":"BTCUSD-PERP","data":[{"v":"80819.5","t":1792899065000}]}`)})
		got, err := ex.latestValuation(t.Context(), "BTCUSD-PERP", ValuationTypeMarkPrice)
		require.NoError(t, err, "latestValuation must not error")
		assert.Equal(t, &Valuation{Value: 80819.5, Timestamp: types.Time(time.UnixMilli(1792899065000))}, got, "latestValuation should return the value")
		assert.Equal(t, []testRequest{{Method: "public/get-valuations", Params: "count=1&instrument_name=BTCUSD-PERP&valuation_type=mark_price"}}, received(), "latestValuation should request the instrument's one latest value of the type")
	})
	t.Run("the first of several values, the latest", func(t *testing.T) {
		t.Parallel()
		ex, _ := newRoutesServerExchange(t, map[string]testRoute{"public/get-valuations": testResult(`{"instrument_name":"BTCUSD-PERP","data":[{"v":"80819.5","t":1792899065000},{"v":"80810","t":1792899064000}]}`)})
		got, err := ex.latestValuation(t.Context(), "BTCUSD-PERP", ValuationTypeMarkPrice)
		require.NoError(t, err, "latestValuation must not error")
		assert.Equal(t, &Valuation{Value: 80819.5, Timestamp: types.Time(time.UnixMilli(1792899065000))}, got, "latestValuation should return the first value, Crypto.com's latest")
	})
	t.Run("no value", func(t *testing.T) {
		t.Parallel()
		ex, _ := newRoutesServerExchange(t, map[string]testRoute{"public/get-valuations": testResult(`{"instrument_name":"BTCUSD-PERP","data":[]}`)})
		got, err := ex.latestValuation(t.Context(), "BTCUSD-PERP", ValuationTypeMarkPrice)
		assert.ErrorIs(t, err, common.ErrNoResponse, "latestValuation should refuse a reply without a value")
		assert.Nil(t, got, "latestValuation should return no value")
	})
	t.Run("the request's failure", func(t *testing.T) {
		t.Parallel()
		ex, _ := newRoutesServerExchange(t, map[string]testRoute{"public/get-valuations": func(string) (string, *APIError) {
			return "", &APIError{Code: 40004, Message: "Invalid instrument_name"}
		}})
		_, err := ex.latestValuation(t.Context(), "BTCUSD-PERP", ValuationTypeMarkPrice)
		var apiErr *APIError
		require.ErrorAs(t, err, &apiErr, "latestValuation must return Crypto.com's refusal")
		assert.Equal(t, &APIError{Code: 40004, Message: "Invalid instrument_name"}, apiErr, "latestValuation should return Crypto.com's code and message")
	})
	for _, tc := range []struct {
		name, instrument, valuationType string
		err                             error
	}{
		{name: "no instrument", valuationType: ValuationTypeMarkPrice, err: errInstrumentNameRequired},
		{name: "no valuation type", instrument: "BTCUSD-PERP", err: errValuationTypeRequired},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, received := newRoutesServerExchange(t, nil)
			_, err := ex.latestValuation(t.Context(), tc.instrument, tc.valuationType)
			assert.ErrorIsf(t, err, tc.err, "latestValuation should refuse %s", tc.name)
			assert.Emptyf(t, received(), "latestValuation should send no request for %s", tc.name)
		})
	}
	t.Run("a perpetual swap's funding rate", func(t *testing.T) {
		t.Parallel()
		name, err := e.instrumentName(asset.PerpetualSwap, testPair(t, asset.PerpetualSwap))
		require.NoError(t, err, "instrumentName must not error")
		got, err := e.latestValuation(t.Context(), name, ValuationTypeFundingRate)
		require.NoErrorf(t, err, "latestValuation must not error for %s", name)
		if mockTests {
			assert.Equal(t, &Valuation{Value: 0.000009839, Timestamp: types.Time(time.UnixMilli(1792899065000))}, got, "latestValuation should return the recorded funding rate")
		} else {
			assert.NotZerof(t, got.Timestamp.Time(), "latestValuation should time %s's funding rate", name)
		}
	})
}

func TestTransactionTime(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		record TransactionResponse
		exp    time.Time
	}{
		{
			name:   "a transaction timed to the nanosecond",
			record: TransactionResponse{EventTime: types.Time(time.UnixMilli(1792800000123)), EventTimeNano: types.Time(time.Unix(0, 1792800000123456789))},
			exp:    time.Unix(0, 1792800000123456789),
		},
		{name: "a transaction timed to the millisecond", record: TransactionResponse{EventTime: types.Time(time.UnixMilli(1792800300000))}, exp: time.UnixMilli(1792800300000)},
		{name: "a transaction without a time", exp: time.Time{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, transactionTime(&tc.record), "transactionTime should time %s", tc.name)
		})
	}
}

func TestFindIsolatedPosition(t *testing.T) {
	t.Parallel()
	// Each case searches balances of its own, so that the position found can be told apart by its address
	balances := func() []UserBalanceResponse {
		return []UserBalanceResponse{
			{PositionBalances: []CollateralBalance{{InstrumentName: "USD", Quantity: preciseNumber("100")}}},
			{IsolatedPositions: []IsolatedPositionBalance{{IsolationID: "19848526", Leverage: 2}, {IsolationID: "19848527", Leverage: 5}}},
			{IsolatedPositions: []IsolatedPositionBalance{{IsolationID: "19848528", Leverage: 3}, {IsolationID: "19848527", Leverage: 10}}},
		}
	}
	for _, tc := range []struct {
		name            string
		isolationID     string
		entry, position int
	}{
		{name: "a position of the first entry holding isolated positions", isolationID: "19848526", entry: 1, position: 0},
		{name: "the first of two matching positions", isolationID: "19848527", entry: 1, position: 1},
		{name: "a position of a later entry", isolationID: "19848528", entry: 2, position: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			b := balances()
			got := findIsolatedPosition(b, func(p *IsolatedPositionBalance) bool { return p.IsolationID == tc.isolationID })
			assert.Samef(t, &b[tc.entry].IsolatedPositions[tc.position], got, "findIsolatedPosition should return %s", tc.name)
		})
	}
	t.Run("no matching position", func(t *testing.T) {
		t.Parallel()
		var searched []string
		got := findIsolatedPosition(balances(), func(p *IsolatedPositionBalance) bool {
			searched = append(searched, p.IsolationID)
			return false
		})
		assert.Nil(t, got, "findIsolatedPosition should return no position when none matches")
		assert.Equal(t, []string{"19848526", "19848527", "19848528", "19848527"}, searched, "findIsolatedPosition should search every isolated position, in order")
	})
	t.Run("no balances", func(t *testing.T) {
		t.Parallel()
		got := findIsolatedPosition(nil, func(*IsolatedPositionBalance) bool { return true })
		assert.Nil(t, got, "findIsolatedPosition should return no position without balances")
	})
}

func TestCrossMarginLeverage(t *testing.T) {
	t.Parallel()
	refused := func(string) (string, *APIError) { return "", &APIError{Code: 50001, Message: "INTERNAL_SERVER_ERROR"} }
	btcPerpetual := func(maximum string) testRoute {
		return testResult(`{"data":[{"symbol":"BTCUSD-PERP","inst_type":"PERPETUAL_SWAP","max_leverage":"` + maximum + `","tradable":true}]}`)
	}
	for _, tc := range []struct {
		name        string
		settings    string
		instruments testRoute
		exp         types.Number
	}{
		{name: "the account's leverage below the instrument's maximum", settings: `[{"leverage":"5"}]`, instruments: btcPerpetual("20"), exp: 5},
		{name: "the account's leverage at the instrument's maximum", settings: `[{"leverage":"20"}]`, instruments: btcPerpetual("20"), exp: 20},
		{name: "the account's leverage above the instrument's maximum", settings: `[{"leverage":"50"}]`, instruments: btcPerpetual("20"), exp: 20},
		{name: "the first of several settings", settings: `[{"leverage":"10"},{"leverage":"30"}]`, instruments: btcPerpetual("20"), exp: 10},
		{name: "the first of several settings beside a later one without a leverage", settings: `[{"leverage":"10"},{}]`, instruments: btcPerpetual("20"), exp: 10},
		{name: "the lowest account leverage", settings: `[{"leverage":"1"}]`, instruments: btcPerpetual("20"), exp: 1},
		{name: "the highest account leverage", settings: `[{"leverage":"100"}]`, instruments: btcPerpetual("100"), exp: 100},
		{name: "a whole account leverage given with a fraction of zero", settings: `[{"leverage":"10.0"}]`, instruments: btcPerpetual("20"), exp: 10},
		{
			name:        "the instrument among others",
			settings:    `[{"leverage":"50"}]`,
			instruments: testResult(`{"data":[{"symbol":"ETHUSD-PERP","max_leverage":"10"},{"symbol":"BTCUSD-PERP","max_leverage":"25"},{"symbol":"BTCUSD-261030","max_leverage":"5"}]}`),
			exp:         25,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, received := newRoutesServerExchange(t, map[string]testRoute{"private/get-account-settings": testResult(tc.settings), "public/get-instruments": tc.instruments})
			got, err := ex.crossMarginLeverage(t.Context(), "BTCUSD-PERP")
			assert.NoErrorf(t, err, "crossMarginLeverage should not error for %s", tc.name)
			assert.Equalf(t, tc.exp, got, "crossMarginLeverage should return the lower of the account's leverage and the instrument's maximum for %s", tc.name)
			assert.Equalf(t, []testRequest{{Method: "private/get-account-settings", Params: `{}`}, {Method: "public/get-instruments"}}, received(), "crossMarginLeverage should read the account's settings and the instruments for %s", tc.name)
		})
	}
	for _, tc := range []struct {
		name        string
		instruments testRoute
		err         error
	}{
		{name: "an instrument missing from the instruments", instruments: testResult(`{"data":[{"symbol":"ETHUSD-PERP","max_leverage":"20"}]}`), err: errInstrumentNotFound},
		{name: "an instrument without a maximum leverage", instruments: testResult(`{"data":[{"symbol":"BTCUSD-PERP"}]}`), err: errNoMaximumLeverage},
		{name: "a negative maximum leverage", instruments: btcPerpetual("-1"), err: errNoMaximumLeverage},
		{name: "a maximum leverage that is not a number", instruments: btcPerpetual("NaN"), err: types.ErrNonFiniteNumber},
		{name: "an infinite maximum leverage", instruments: btcPerpetual("Infinity"), err: types.ErrNonFiniteNumber},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, _ := newRoutesServerExchange(t, map[string]testRoute{"private/get-account-settings": testResult(`[{"leverage":"50"}]`), "public/get-instruments": tc.instruments})
			got, err := ex.crossMarginLeverage(t.Context(), "BTCUSD-PERP")
			assert.ErrorIsf(t, err, tc.err, "crossMarginLeverage should refuse %s", tc.name)
			assert.Zerof(t, got, "crossMarginLeverage should return no leverage for %s", tc.name)
		})
	}
	t.Run("no settings", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct{ name, settings string }{
			{name: "an empty list", settings: `[]`},
			{name: "a null list", settings: `null`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, received := newRoutesServerExchange(t, map[string]testRoute{"private/get-account-settings": testResult(tc.settings)})
				_, err := ex.crossMarginLeverage(t.Context(), "BTCUSD-PERP")
				assert.ErrorIsf(t, err, common.ErrNoResponse, "crossMarginLeverage should refuse %s of settings", tc.name)
				assert.EqualErrorf(t, err, common.ErrNoResponse.Error()+": private/get-account-settings", "crossMarginLeverage should name the method that returned %s", tc.name)
				assert.Lenf(t, received(), 1, "crossMarginLeverage should not read the instruments after %s of settings", tc.name)
			})
		}
	})
	t.Run("an account leverage other than a whole number from 1 to 100", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct{ name, settings, leverage string }{
			{name: "missing", settings: `[{}]`, leverage: "0"},
			{name: "null", settings: `[{"leverage":null}]`, leverage: "0"},
			{name: "zero", settings: `[{"leverage":"0"}]`, leverage: "0"},
			{name: "negative", settings: `[{"leverage":"-5"}]`, leverage: "-5"},
			{name: "a fraction below 1", settings: `[{"leverage":"0.5"}]`, leverage: "0.5"},
			{name: "a fraction above 1", settings: `[{"leverage":"1.5"}]`, leverage: "1.5"},
			{name: "a fraction below 100", settings: `[{"leverage":"99.9"}]`, leverage: "99.9"},
			{name: "above 100", settings: `[{"leverage":"101"}]`, leverage: "101"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex, received := newRoutesServerExchange(t, map[string]testRoute{"private/get-account-settings": testResult(tc.settings), "public/get-instruments": btcPerpetual("100")})
				got, err := ex.crossMarginLeverage(t.Context(), "BTCUSD-PERP")
				assert.ErrorIsf(t, err, errInvalidAccountLeverage, "crossMarginLeverage should refuse an account leverage %s", tc.name)
				assert.EqualErrorf(t, err, "invalid account leverage: "+tc.leverage+", not a whole number from 1 to 100", "crossMarginLeverage should name the account leverage %s", tc.name)
				assert.Zerof(t, got, "crossMarginLeverage should return no leverage for an account leverage %s", tc.name)
				assert.Lenf(t, received(), 1, "crossMarginLeverage should not read the instruments after an account leverage %s", tc.name)
			})
		}
	})
	t.Run("an account leverage that is not a finite number", func(t *testing.T) {
		t.Parallel()
		for _, leverage := range []string{"NaN", "Infinity", "-Inf"} {
			t.Run(leverage, func(t *testing.T) {
				t.Parallel()
				ex, received := newRoutesServerExchange(t, map[string]testRoute{"private/get-account-settings": testResult(`[{"leverage":"` + leverage + `"}]`), "public/get-instruments": btcPerpetual("100")})
				got, err := ex.crossMarginLeverage(t.Context(), "BTCUSD-PERP")
				assert.ErrorIsf(t, err, types.ErrNonFiniteNumber, "crossMarginLeverage should refuse an account leverage of %s", leverage)
				assert.Zerof(t, got, "crossMarginLeverage should return no leverage for an account leverage of %s", leverage)
				assert.Lenf(t, received(), 1, "crossMarginLeverage should not read the instruments after an account leverage of %s", leverage)
			})
		}
	})
	for _, tc := range []struct {
		name   string
		routes map[string]testRoute
		sent   int
	}{
		{name: "the settings' failure", routes: map[string]testRoute{"private/get-account-settings": refused}, sent: 1},
		{name: "the instruments' failure", routes: map[string]testRoute{"private/get-account-settings": testResult(`[{"leverage":"50"}]`), "public/get-instruments": refused}, sent: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, received := newRoutesServerExchange(t, tc.routes)
			_, err := ex.crossMarginLeverage(t.Context(), "BTCUSD-PERP")
			var apiErr *APIError
			require.ErrorAsf(t, err, &apiErr, "crossMarginLeverage must return %s", tc.name)
			assert.Equalf(t, &APIError{Code: 50001, Message: "INTERNAL_SERVER_ERROR"}, apiErr, "crossMarginLeverage should return Crypto.com's refusal for %s", tc.name)
			assert.Lenf(t, received(), tc.sent, "crossMarginLeverage should send no request after %s", tc.name)
		})
	}
	t.Run("the account's leverage on a perpetual swap", func(t *testing.T) {
		t.Parallel()
		sharedtestvalues.SkipLiveTestIfCredentialsUnset(t, e, mockTests)
		name, err := e.instrumentName(asset.PerpetualSwap, testPair(t, asset.PerpetualSwap))
		require.NoError(t, err, "instrumentName must not error")
		got, err := e.crossMarginLeverage(t.Context(), name)
		require.NoErrorf(t, err, "crossMarginLeverage must not error for %s", name)
		if mockTests {
			assert.Equal(t, types.Number(20), got, "crossMarginLeverage should return the recorded account's leverage, below the instrument's maximum of 100")
		} else {
			assert.Positivef(t, got.Float64(), "crossMarginLeverage should return %s's leverage", name)
		}
	})
}
