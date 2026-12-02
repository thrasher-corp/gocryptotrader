package mexc

import (
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/stream"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/mexc/mexc_proto_types"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
)

// TestWsHandleAggreDeals asserts public trades are decoded with the side derived from tradeType, MEXC
// using 1 for a buy and anything else for a sell, and with the trade id the venue sends.
func TestWsHandleAggreDeals(t *testing.T) {
	// Serial, as it drains the shared exchange's data handler, which other tests use
	t.Run("relays each deal", func(t *testing.T) {
		drainData(t)
		raw := wsPushFrame(t, "spot@"+channelAggreDealsV3+"@100ms@BTCUSDT", 1736409765052,
			&mexc_proto_types.PublicAggreDealsV3Api{
				Deals: []*mexc_proto_types.PublicAggreDealsV3ApiItem{
					{Price: "93220.00", Quantity: "0.04438243", TradeType: 1, Time: 1736409765051, TradeId: "731579883561406466X0_731579883561406467X0"},
					{Price: "93221.50", Quantity: "1.5", TradeType: 2, Time: 1736409765099},
				},
			})
		require.NoError(t, e.WsHandleData(t.Context(), nil, raw), "WsHandleData must not error")

		trades := requireOneOf[[]trade.Data](t)
		require.Len(t, trades, 2, "both deals must be relayed")
		assert.Equal(t, "731579883561406466X0_731579883561406467X0", trades[0].TID, "TID should be the deal's trade id")
		assert.Equal(t, 93220.00, trades[0].Price, "Price should be correct")
		assert.Equal(t, 0.04438243, trades[0].Amount, "Amount should be correct")
		assert.Equal(t, order.Buy, trades[0].Side, "tradeType 1 should map to Buy")
		assert.Equal(t, int64(1736409765051), trades[0].Timestamp.UnixMilli(), "Timestamp should come from the deal time")
		assert.Equal(t, asset.Spot, trades[0].AssetType, "AssetType should be correct")
		assert.Equal(t, e.Name, trades[0].Exchange, "Exchange should be correct")
		assert.True(t, trades[0].CurrencyPair.Equal(currency.NewBTCUSDT()), "CurrencyPair should be the frame's pair")
		assert.Equal(t, order.Sell, trades[1].Side, "any other tradeType should map to Sell")
		assert.Equal(t, 1.5, trades[1].Amount, "Amount should be correct")
	})

	// Serial, as it switches the shared exchange's trade settings and drains its data handler, which other tests use
	t.Run("honours trade settings", func(t *testing.T) {
		saveWas, feedWas := e.IsSaveTradeDataEnabled(), e.IsTradeFeedEnabled()
		t.Cleanup(func() { e.SetSaveTradeDataStatus(saveWas); e.SetTradeFeedStatus(feedWas) })
		frame := wsPushFrame(t, "spot@"+channelAggreDealsV3+"@100ms@BTCUSDT", 1736409765052,
			&mexc_proto_types.PublicAggreDealsV3Api{Deals: []*mexc_proto_types.PublicAggreDealsV3ApiItem{
				{Price: "1", Quantity: "1", TradeType: 1, Time: 1736409765051},
			}})

		e.SetSaveTradeDataStatus(false)
		e.SetTradeFeedStatus(false)
		drainData(t)
		require.NoError(t, e.WsHandleData(t.Context(), nil, frame), "WsHandleData must not error")
		assert.Empty(t, drainData(t), "no trades should be relayed when both trade settings are off")

		e.SetTradeFeedStatus(true)
		drainData(t)
		require.NoError(t, e.WsHandleData(t.Context(), nil, frame), "WsHandleData must not error")
		assert.Len(t, drainData(t), 1, "the trade feed should relay trades once enabled")
	})
}

// TestWsHandleKline asserts the candle is decoded, including that the candle time is the window
// start read as seconds and the volume is the base-asset `volume` field. MEXC sends windowStart/
// windowEnd in whole seconds (measured live: windowStart=1788890580 => 2026-09-08 18:03:00Z), so
// reading windowEnd as milliseconds stamped every candle near the Unix epoch, and `amount` is the quote
// turnover rather than the base volume.
func TestWsHandleKline(t *testing.T) {
	drainData(t)
	raw := wsPushFrame(t, "spot@"+channelKlineV3+"@BTCUSDT@Min15", 1736410707571,
		&mexc_proto_types.PublicSpotKlineV3Api{
			Interval: "Min15", WindowStart: 1736410500, WindowEnd: 1736411400,
			OpeningPrice: "92925", ClosingPrice: "93158.47",
			HighestPrice: "93158.47", LowestPrice: "92800",
			Volume: "36.83803224", Amount: "3424811.05",
		})
	require.NoError(t, e.WsHandleData(t.Context(), nil, raw), "WsHandleData must not error")

	item := requireOneOf[kline.Item](t)
	assert.Equal(t, kline.FifteenMin, item.Interval, "Interval should be decoded from the exchange string")
	assert.Equal(t, asset.Spot, item.Asset, "Asset should be correct")
	assert.Equal(t, e.Name, item.Exchange, "Exchange should be correct")
	require.Len(t, item.Candles, 1, "exactly one candle must be relayed")
	c := item.Candles[0]
	assert.Equal(t, kline.PartialCandle, c.ValidationIssues, "a websocket candle is still forming and should be marked partial")
	assert.Equal(t, 92925.0, c.Open, "Open should be correct")
	assert.Equal(t, 93158.47, c.Close, "Close should be correct")
	assert.Equal(t, 93158.47, c.High, "High should be correct")
	assert.Equal(t, 92800.0, c.Low, "Low should be correct")
	assert.Equal(t, 36.83803224, c.Volume, "Volume should come from the base-asset volume field")
	assert.Equal(t, time.Unix(1736410500, 0), c.Time, "Time should be the window start read as seconds")
	assert.Equal(t, 2025, c.Time.UTC().Year(), "the candle should not land in 1970 from a millisecond misread")
}

// TestWsHandleKlineUnknownInterval asserts an interval the exchange has not documented is reported
// rather than silently producing a zero-interval candle.
func TestWsHandleKlineUnknownInterval(t *testing.T) {
	drainData(t)
	raw := wsPushFrame(t, "spot@"+channelKlineV3+"@BTCUSDT@Min7", 1736410707571,
		&mexc_proto_types.PublicSpotKlineV3Api{
			Interval: "Min7", OpeningPrice: "1", ClosingPrice: "1",
			HighestPrice: "1", LowestPrice: "1", Volume: "1", Amount: "1",
		})
	assert.Error(t, e.WsHandleData(t.Context(), nil, raw), "an unknown interval should be reported")
}

// TestWsHandleLimitDepth asserts the limit depth channel loads a full orderbook snapshot with the
// bids and asks on the correct sides.
func TestWsHandleLimitDepth(t *testing.T) {
	drainData(t)
	raw := wsPushFrame(t, "spot@"+channelLimitDepthV3+"@BTCUSDT@5", 1736411838730,
		&mexc_proto_types.PublicLimitDepthsV3Api{
			Asks:    []*mexc_proto_types.PublicLimitDepthV3ApiItem{{Price: "93180.18", Quantity: "0.21976424"}},
			Bids:    []*mexc_proto_types.PublicLimitDepthV3ApiItem{{Price: "93179.98", Quantity: "2.82651000"}},
			Version: "36913293511",
		})
	require.NoError(t, e.WsHandleData(t.Context(), nil, raw), "WsHandleData must not error")

	book, err := orderbook.Get(e.Name, spotTradablePair, asset.Spot)
	require.NoError(t, err, "the snapshot must be retrievable")
	assert.Equal(t, int64(36913293511), book.LastUpdateID, "LastUpdateID should be the pushed version")
	require.Len(t, book.Asks, 1, "the ask side must hold the pushed level")
	require.Len(t, book.Bids, 1, "the bid side must hold the pushed level")
	assert.Equal(t, 93180.18, book.Asks[0].Price, "ask price should be correct")
	assert.Equal(t, 0.21976424, book.Asks[0].Amount, "ask amount should be correct")
	assert.Equal(t, 93179.98, book.Bids[0].Price, "bid price should be correct")
	assert.Equal(t, 2.82651, book.Bids[0].Amount, "bid amount should be correct")
}

// TestWsHandleLimitDepthRejectsBadVersion errors on a limit depth push whose version is not a number rather
// than loading the book with a made-up update id.
func TestWsHandleLimitDepthRejectsBadVersion(t *testing.T) {
	drainData(t)
	raw := wsPushFrame(t, "spot@"+channelLimitDepthV3+"@BTCUSDT@5", 1736411838730,
		&mexc_proto_types.PublicLimitDepthsV3Api{
			Asks:    []*mexc_proto_types.PublicLimitDepthV3ApiItem{{Price: "93180.18", Quantity: "0.21976424"}},
			Bids:    []*mexc_proto_types.PublicLimitDepthV3ApiItem{{Price: "93179.98", Quantity: "2.82651000"}},
			Version: "v1",
		})
	assert.ErrorIs(t, e.WsHandleData(t.Context(), nil, raw), strconv.ErrSyntax, "WsHandleData should error on a version that is not a number")
}

// TestWsHandleLimitDepthUsesExchangeTime asserts the orderbook snapshot is stamped with the frame's
// exchange send time, not the local clock. The send time (1736411838730 => 2025-01-09) is years away
// from any test run, so a book stamped with time.Now() would fail this.
func TestWsHandleLimitDepthUsesExchangeTime(t *testing.T) {
	drainData(t)
	const sendTime = int64(1736411838730)
	raw := wsPushFrame(t, "spot@"+channelLimitDepthV3+"@BTCUSDT@5", sendTime,
		&mexc_proto_types.PublicLimitDepthsV3Api{
			Asks: []*mexc_proto_types.PublicLimitDepthV3ApiItem{{Price: "93180.18", Quantity: "0.21976424"}},
			Bids: []*mexc_proto_types.PublicLimitDepthV3ApiItem{{Price: "93179.98", Quantity: "2.82651000"}},
		})
	require.NoError(t, e.WsHandleData(t.Context(), nil, raw), "WsHandleData must not error")

	book, err := orderbook.Get(e.Name, spotTradablePair, asset.Spot)
	require.NoError(t, err, "the snapshot must be retrievable")
	assert.Equal(t, time.UnixMilli(sendTime), book.LastUpdated, "the book should be stamped with the exchange send time, not time.Now()")
}

// TestWsHandleBookTickerBatch asserts a batched book ticker frame merges each item onto the cached
// ticker rather than replacing it, so it does not blank the fields the miniTicker channel maintains.
func TestWsHandleBookTickerBatch(t *testing.T) {
	drainTickers(t)
	miniRaw := wsPushFrame(t, "spot@"+channelMiniTickerV3+"@BTCUSDT@"+miniTickerTimezone, 1739503249000,
		&mexc_proto_types.PublicMiniTickerV3Api{
			Symbol: "BTCUSDT", Price: "96500.5", High: "97000", Low: "96000",
			Volume: "965000", Quantity: "10",
		})
	require.NoError(t, e.WsHandleData(t.Context(), nil, miniRaw), "the miniTicker frame must not error")

	raw := wsPushFrame(t, "spot@"+channelBookTickerBatch+"@BTCUSDT", 1739503249114,
		&mexc_proto_types.PublicBookTickerBatchV3Api{
			Items: []*mexc_proto_types.PublicBookTickerV3Api{
				{BidPrice: "96567.37", BidQuantity: "3.362925", AskPrice: "96567.38", AskQuantity: "1.545255"},
			},
		})
	require.NoError(t, e.WsHandleData(t.Context(), nil, raw), "WsHandleData must not error")

	ticks := drainTickers(t)
	require.Len(t, ticks, 2, "both channels must publish a ticker")
	got := ticks[1]
	assert.Equal(t, 96567.37, got.Bid, "the batch frame should update Bid")
	assert.Equal(t, 3.362925, got.BidSize, "the batch frame should update BidSize")
	assert.Equal(t, 96567.38, got.Ask, "the batch frame should update Ask")
	assert.Equal(t, 1.545255, got.AskSize, "the batch frame should update AskSize")
	assert.Equal(t, 96500.5, got.Last, "the miniTicker's last price should survive the batch update, not be blanked")
	assert.Equal(t, 97000.0, got.High, "the miniTicker's high should survive the batch update")
	assert.Equal(t, 96000.0, got.Low, "the miniTicker's low should survive the batch update")
	assert.Equal(t, int64(1739503249114), got.LastUpdated.UnixMilli(), "LastUpdated should come from the batch frame's send time")
}

// TestWsBookTickerBatchPunctuatedSymbol resolves a batch book ticker for a symbol whose base carries
// punctuation, as MEXC's GOLD(PAXG), GOLD(XAUT), OIL(USOON) and SPACEX(PRE) listings do.
func TestWsBookTickerBatchPunctuatedSymbol(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.Name = t.Name()
	gold := currency.NewPair(currency.NewCode("GOLD(PAXG)"), currency.USDT)
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{gold}, false), "storing available pairs must not error")
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{gold}, true), "storing enabled pairs must not error")
	ex.Websocket.DataHandler = stream.NewRelay(10)
	raw := wsPushFrameForSymbol(t, "GOLD(PAXG)USDT", "spot@"+channelBookTickerBatch+"@GOLD(PAXG)USDT", 1739503249114,
		&mexc_proto_types.PublicBookTickerBatchV3Api{Items: []*mexc_proto_types.PublicBookTickerV3Api{
			{BidPrice: "4180.5", BidQuantity: "2", AskPrice: "4181", AskQuantity: "3"},
		}})
	require.NoError(t, ex.WsHandleData(t.Context(), nil, raw), "WsHandleData must not error")
	got, err := ex.GetCachedTicker(gold, asset.Spot)
	require.NoError(t, err, "GetCachedTicker must not error")
	assert.Equal(t, 4180.5, got.Bid, "Bid should come from the batch frame")
	assert.Equal(t, 4181.0, got.Ask, "Ask should come from the batch frame")
}

// TestWsBookTickerFeedsTickerNotOrderbook asserts the book ticker updates each pair's ticker and
// leaves the orderbook alone. The channel is subscribed as subscription.TickerChannel, and the book
// belongs to subscription.OrderbookChannel (public.limit.depth): a one-level update applied to that
// multi-level snapshot would insert a level the exchange never sent.
func TestWsBookTickerFeedsTickerNotOrderbook(t *testing.T) {
	drainData(t)
	second := currency.NewPair(currency.ETH, currency.USDT)
	// Add to the pair sets rather than replacing them, and restore exactly what was there. Replacing
	// available pairs with just these two wiped the live catalogue out from under the tests running
	// in parallel, which is why they failed only in a full run and passed on their own.
	origAvailable, err := e.GetAvailablePairs(asset.Spot)
	require.NoError(t, err, "GetAvailablePairs must not error")
	origEnabled, err := e.GetEnabledPairs(asset.Spot)
	require.NoError(t, err, "GetEnabledPairs must not error")
	t.Cleanup(func() {
		require.NoError(t, e.CurrencyPairs.StorePairs(asset.Spot, origAvailable, false), "restoring the available pairs must not error")
		require.NoError(t, e.CurrencyPairs.StorePairs(asset.Spot, origEnabled, true), "restoring the enabled pairs must not error")
	})
	for _, pairs := range []struct {
		list    currency.Pairs
		enabled bool
	}{{origAvailable, false}, {origEnabled, true}} {
		list := pairs.list
		for _, want := range []currency.Pair{spotTradablePair, second} {
			if !list.Contains(want, true) {
				list = append(list, want)
			}
		}
		require.NoError(t, e.CurrencyPairs.StorePairs(asset.Spot, list, pairs.enabled), "StorePairs must not error")
	}

	pairs := []currency.Pair{spotTradablePair, second}
	// Earlier tests in this package populate the shared orderbook store, so "no book exists" is not
	// a claim this test can make. What it can claim is that the book ticker leaves it untouched.
	booksBefore := make(map[currency.Pair]*orderbook.Book, len(pairs))
	for _, pair := range pairs {
		if book, err := orderbook.Get(e.Name, pair, asset.Spot); err == nil {
			booksBefore[pair] = book
		}
	}

	for _, symbol := range []string{wsTestSymbol, "ETHUSDT"} {
		raw := wsPushFrameForSymbol(t, symbol, "spot@"+channelBookTiker+"@100ms@"+symbol, 1736409765052,
			&mexc_proto_types.PublicAggreBookTickerV3Api{BidPrice: "1", BidQuantity: "2", AskPrice: "3", AskQuantity: "4"})
		require.NoErrorf(t, e.WsHandleData(t.Context(), nil, raw), "WsHandleData must not error for %s", symbol)
	}

	for _, pair := range pairs {
		tick, err := ticker.GetTicker(e.Name, pair, asset.Spot)
		require.NoErrorf(t, err, "each pair must have its own ticker, %s does not", pair)
		assert.Equalf(t, 1.0, tick.Bid, "%s bid price should be correct", pair)
		assert.Equalf(t, 3.0, tick.Ask, "%s ask price should be correct", pair)

		book, err := orderbook.Get(e.Name, pair, asset.Spot)
		if before, existed := booksBefore[pair]; existed {
			require.NoErrorf(t, err, "%s orderbook must still be retrievable", pair)
			assert.Equalf(t, before.LastUpdated, book.LastUpdated, "the book ticker should not touch the %s orderbook", pair)
			assert.Equalf(t, before.Bids, book.Bids, "the book ticker should not touch the %s bids", pair)
		} else {
			assert.Errorf(t, err, "the book ticker should not create an orderbook for %s", pair)
		}
	}
}

// TestWsSpotTickerMergesAreSerialised merges into one cached ticker from several goroutines at once, as
// bookTicker and miniTicker do from different connections. Each merge reads the cached ticker and writes
// it back, so a merge is lost whenever two of them overlap unless the read-merge-write is serialised.
func TestWsSpotTickerMergesAreSerialised(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.Name = t.Name()
	cp := currency.NewBTCUSDT()
	require.NoError(t, ticker.ProcessTicker(&ticker.Price{Pair: cp, ExchangeName: ex.Name, AssetType: asset.Spot}), "seeding the ticker must not error")
	const writers, merges = 8, 250
	ex.Websocket.DataHandler = stream.NewRelay(writers * merges)
	var wg sync.WaitGroup
	for range writers {
		wg.Go(func() {
			for range merges {
				assert.NoError(t, ex.wsUpdateSpotTicker(t.Context(), cp, time.Now(), func(p *ticker.Price) { p.Last++ }), "wsUpdateSpotTicker should not error")
			}
		})
	}
	wg.Wait()
	got, err := ticker.GetTicker(ex.Name, cp, asset.Spot)
	require.NoError(t, err, "GetTicker must not error")
	assert.Equal(t, float64(writers*merges), got.Last, "every merge should be kept")
}

// TestWsMiniTickersPublishesEnabledPairsOnly pins that the all-symbols miniTickers push publishes only
// the enabled pairs: the engine's sync manager rejects a ticker for any pair it does not track.
func TestWsMiniTickersPublishesEnabledPairsOnly(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.Name = t.Name()
	btc, ada := currency.NewBTCUSDT(), currency.NewPair(currency.ADA, currency.USDT)
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{btc, ada}, false), "storing available pairs must not error")
	require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{btc}, true), "storing enabled pairs must not error")
	ex.Websocket.DataHandler = stream.NewRelay(10)
	raw := wsPushFrameForSymbol(t, "", "spot@"+channelMiniTickersV3+"@"+miniTickerTimezone, 1736412093000,
		&mexc_proto_types.PublicMiniTickersV3Api{Items: []*mexc_proto_types.PublicMiniTickerV3Api{
			{Symbol: "ADAUSDT", Price: "0.5", High: "0.6", Low: "0.4", Volume: "1", Quantity: "2"},
			{Symbol: "BTCUSDT", Price: "93391.5", High: "94001", Low: "92001", Volume: "1", Quantity: "2"},
		}})
	require.NoError(t, ex.WsHandleData(t.Context(), nil, raw), "WsHandleData must not error")
	require.Len(t, ex.Websocket.DataHandler.C, 1, "only the enabled pair must publish a ticker")
	got, ok := (<-ex.Websocket.DataHandler.C).Data.(*ticker.Price)
	require.True(t, ok, "the relayed data must be a ticker")
	assert.Equal(t, btc, got.Pair, "the ticker should be for the enabled pair")
}

// TestWsHandleLimitDepthValidatesTheBook applies the configured orderbook verification to the limit depth push, as
// the REST snapshot already does: a zero-priced level is refused rather than stored.
func TestWsHandleLimitDepthValidatesTheBook(t *testing.T) {
	t.Parallel()
	for name, validate := range map[string]bool{"verified": true, "bypassed": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			ex.Name = t.Name()
			ex.ValidateOrderbook = validate
			btc := currency.NewBTCUSDT()
			require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{btc}, false), "storing available pairs must not error")
			require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{btc}, true), "storing enabled pairs must not error")
			raw := wsPushFrame(t, "spot@"+channelLimitDepthV3+"@BTCUSDT@5", 1736411838730,
				&mexc_proto_types.PublicLimitDepthsV3Api{
					Asks: []*mexc_proto_types.PublicLimitDepthV3ApiItem{{Price: "93180.18", Quantity: "0.21976424"}},
					Bids: []*mexc_proto_types.PublicLimitDepthV3ApiItem{{Price: "0", Quantity: "2.82651000"}},
				})
			err := ex.WsHandleData(t.Context(), nil, raw)
			_, getErr := orderbook.Get(ex.Name, btc, asset.Spot)
			if !validate {
				require.NoError(t, err, "WsHandleData must not error with the verification bypassed")
				assert.NoError(t, getErr, "the book should be stored with the verification bypassed")
				return
			}
			require.ErrorIs(t, err, orderbook.ErrPriceZero, "a zero-priced level must be refused")
			assert.Error(t, getErr, "the refused book should not be stored")
		})
	}
}

// TestWsMiniTickersStoresEveryEntry stores every enabled symbol of an all-symbols miniTickers push when another symbol in
// it fails: a malformed figure or a full relay used to end the frame, leaving the symbols after it out of the ticker store.
func TestWsMiniTickersStoresEveryEntry(t *testing.T) {
	t.Parallel()
	btc, eth, ada := currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT), currency.NewPair(currency.ADA, currency.USDT)
	for _, tc := range []struct {
		name     string
		relay    uint
		btcPrice string
		want     map[currency.Pair]float64
	}{
		{"the relay is full", 1, "93391.5", map[currency.Pair]float64{btc: 93391.5, eth: 2500.5, ada: 0.5}},
		{"one price is malformed", 10, "9339x", map[currency.Pair]float64{eth: 2500.5, ada: 0.5}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			ex.Name = t.Name()
			pairs := currency.Pairs{btc, eth, ada}
			require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, pairs, false), "storing available pairs must not error")
			require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, pairs, true), "storing enabled pairs must not error")
			// Seeded, so a ticker left in the shared store by an earlier run cannot stand in for this push
			for _, p := range pairs {
				require.NoError(t, ticker.ProcessTicker(&ticker.Price{Pair: p, ExchangeName: ex.Name, AssetType: asset.Spot, Last: 1}), "seeding the ticker must not error")
			}
			ex.Websocket.DataHandler = stream.NewRelay(tc.relay)
			raw := wsPushFrameForSymbol(t, "", "spot@"+channelMiniTickersV3+"@"+miniTickerTimezone, 1736412093000,
				&mexc_proto_types.PublicMiniTickersV3Api{Items: []*mexc_proto_types.PublicMiniTickerV3Api{
					{Symbol: "BTCUSDT", Price: tc.btcPrice, High: "94001", Low: "92001", Volume: "1", Quantity: "2"},
					{Symbol: "ETHUSDT", Price: "2500.5", High: "2600", Low: "2400", Volume: "1", Quantity: "2"},
					{Symbol: "ADAUSDT", Price: "0.5", High: "0.6", Low: "0.4", Volume: "1", Quantity: "2"},
				}})
			assert.Error(t, ex.WsHandleData(t.Context(), nil, raw), "the symbol that failed should be reported")
			for p, want := range tc.want {
				got, err := ticker.GetTicker(ex.Name, p, asset.Spot)
				require.NoErrorf(t, err, "GetTicker must not error for %s", p)
				assert.Equalf(t, want, got.Last, "%s should be stored from the push", p)
			}
		})
	}
}

// TestWebsocketHandleBookTicker asserts the spot best bid/offer reaches the ticker and not only
// the orderbook: the websocket ticker used to be silently empty (zero SPOT TICKER lines in 15 min).
func TestWebsocketHandleBookTicker(t *testing.T) {
	drainTickers(t)
	raw := wsPushFrame(t, "spot@"+channelBookTiker+"@100ms@BTCUSDT", 1736412092433,
		&mexc_proto_types.PublicAggreBookTickerV3Api{
			BidPrice: "93387.28", BidQuantity: "3.73485",
			AskPrice: "93387.29", AskQuantity: "7.669875",
		})
	require.NoError(t, e.WsHandleData(t.Context(), nil, raw), "WsHandleData must not error")

	ticks := drainTickers(t)
	require.Len(t, ticks, 1, "exactly one ticker must be published")
	got := ticks[0]
	assert.Equal(t, 93387.28, got.Bid, "Bid should be correct")
	assert.Equal(t, 3.73485, got.BidSize, "BidSize should be correct")
	assert.Equal(t, 93387.29, got.Ask, "Ask should be correct")
	assert.Equal(t, 7.669875, got.AskSize, "AskSize should be correct")
	assert.Equal(t, asset.Spot, got.AssetType, "AssetType should be correct")
	assert.Equal(t, e.Name, got.ExchangeName, "ExchangeName should be correct")
	assert.Equal(t, int64(1736412092433), got.LastUpdated.UnixMilli(), "LastUpdated should come from the exchange send time")
}

// TestWebsocketHandleMiniTicker asserts last/high/low/volume arrive over the websocket and that the
// two spot ticker channels merge instead of blanking each other's fields.
func TestWebsocketHandleMiniTicker(t *testing.T) {
	drainTickers(t)
	bookRaw := wsPushFrame(t, "spot@"+channelBookTiker+"@100ms@BTCUSDT", 1736412092433,
		&mexc_proto_types.PublicAggreBookTickerV3Api{
			BidPrice: "93387.28", BidQuantity: "3.73485",
			AskPrice: "93387.29", AskQuantity: "7.669875",
		})
	require.NoError(t, e.WsHandleData(t.Context(), nil, bookRaw), "WsHandleData must not error")

	miniRaw := wsPushFrame(t, "spot@"+channelMiniTickerV3+"@BTCUSDT@"+miniTickerTimezone, 1736412092500,
		&mexc_proto_types.PublicMiniTickerV3Api{
			Symbol: "BTCUSDT", Price: "93390.11", High: "94000.5", Low: "92000.25",
			Volume: "323169.867864", Quantity: "12058672.07",
		})
	require.NoError(t, e.WsHandleData(t.Context(), nil, miniRaw), "WsHandleData must not error")

	ticks := drainTickers(t)
	require.Len(t, ticks, 2, "both channels must publish a ticker")
	got := ticks[1]
	assert.Equal(t, 93390.11, got.Last, "Last should be correct")
	assert.Equal(t, 94000.5, got.High, "High should be correct")
	assert.Equal(t, 92000.25, got.Low, "Low should be correct")
	assert.Equal(t, 12058672.07, got.BaseVolume, "BaseVolume should be the base asset volume (miniTicker quantity)")
	assert.Equal(t, 323169.867864, got.QuoteVolume, "QuoteVolume should be the quote volume (miniTicker volume)")
	assert.Equal(t, 93387.28, got.Bid, "Bid from the bookTicker channel should survive a miniTicker update")
	assert.Equal(t, 93387.29, got.Ask, "Ask from the bookTicker channel should survive a miniTicker update")
	assert.Equal(t, int64(1736412092500), got.LastUpdated.UnixMilli(), "LastUpdated should come from the exchange send time")
}

// TestWsMiniTickerVolumePresence pins that an explicit zero volume is applied and an omitted one keeps
// the last known figure: idle symbols report "0", which setIfNonZero would discard.
func TestWsMiniTickerVolumePresence(t *testing.T) {
	drainTickers(t)
	for i, tc := range []struct {
		volume, quantity    string
		wantQuote, wantBase float64
	}{
		{"323169.867864", "12058672.07", 323169.867864, 12058672.07},
		{"0", "0", 0, 0},
		{"777", "888", 777, 888},
		{"", "", 777, 888},
	} {
		raw := wsPushFrame(t, "spot@"+channelMiniTickerV3+"@BTCUSDT@"+miniTickerTimezone, 1736412092500+int64(i),
			&mexc_proto_types.PublicMiniTickerV3Api{Symbol: "BTCUSDT", Price: "93390.11", High: "94000.5", Low: "92000.25", Volume: tc.volume, Quantity: tc.quantity})
		require.NoError(t, e.WsHandleData(t.Context(), nil, raw), "WsHandleData must not error")
		ticks := drainTickers(t)
		require.Len(t, ticks, 1, "exactly one ticker must be published")
		assert.Equalf(t, tc.wantBase, ticks[0].BaseVolume, "frame %d base volume should match", i)
		assert.Equalf(t, tc.wantQuote, ticks[0].QuoteVolume, "frame %d quote volume should match", i)
	}
}

// TestWebsocketHandleMiniTickers applies each item of the all-symbols miniTickers push the way the
// per-symbol miniTicker is applied, and skips a symbol that is not tracked instead of failing the frame.
func TestWebsocketHandleMiniTickers(t *testing.T) {
	drainTickers(t)
	raw := wsPushFrameForSymbol(t, "", "spot@"+channelMiniTickersV3+"@"+miniTickerTimezone, 1736412093000,
		&mexc_proto_types.PublicMiniTickersV3Api{Items: []*mexc_proto_types.PublicMiniTickerV3Api{
			{Symbol: "NOTTRACKEDUSDT", Price: "1", High: "1", Low: "1", Volume: "1", Quantity: "1"},
			{Symbol: wsTestSymbol, Price: "93391.5", High: "94001", Low: "92001", Volume: "0", Quantity: "0"},
		}})
	require.NoError(t, e.WsHandleData(t.Context(), nil, raw), "WsHandleData must not error on an untracked symbol")

	ticks := drainTickers(t)
	require.Len(t, ticks, 1, "only the tracked symbol must publish a ticker")
	got := ticks[0]
	assert.Equal(t, 93391.5, got.Last, "Last should be correct")
	assert.Equal(t, 94001.0, got.High, "High should be correct")
	assert.Equal(t, 92001.0, got.Low, "Low should be correct")
	assert.Zero(t, got.BaseVolume, "an explicit zero base volume should be kept")
	assert.Zero(t, got.QuoteVolume, "an explicit zero quote volume should be kept")
	assert.Equal(t, int64(1736412093000), got.LastUpdated.UnixMilli(), "LastUpdated should come from the exchange send time")
}
