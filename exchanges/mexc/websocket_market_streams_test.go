package mexc

import (
	"errors"
	"fmt"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/stream"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/mexc/mexc_proto_types"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
)

func TestWebsocketHandleAggregatedDeals(t *testing.T) {
	t.Parallel()
	frame := wsPushFrame(t, "spot@"+channelAggregatedDealsV3+"@100ms@BTCUSDT", 1736409765052,
		&mexc_proto_types.PublicAggreDealsV3Api{
			Deals: []*mexc_proto_types.PublicAggreDealsV3ApiItem{
				{Price: "93220.00", Quantity: "0.04438243", TradeType: 1, Time: 1736409765051, TradeId: "731579883561406466X0_731579883561406467X0"},
				{Price: "93221.50", Quantity: "1.5", TradeType: 2, Time: 1736409765099},
			},
		})
	for _, tc := range []struct {
		name       string
		tradeFeeds []bool
	}{
		{name: "relays each deal while the trade feed is on", tradeFeeds: []bool{true}},
		{name: "relays nothing while both trade settings are off", tradeFeeds: []bool{false}},
		{name: "relays the next frame once the trade feed is switched on", tradeFeeds: []bool{false, true}},
		{name: "relays nothing once the trade feed is switched off", tradeFeeds: []bool{true, false}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newSpotWebsocketTestExchange(t)
			ex.SetSaveTradeDataStatus(false)
			for i, tradeFeed := range tc.tradeFeeds {
				ex.SetTradeFeedStatus(tradeFeed)
				require.NoError(t, ex.WebsocketHandleData(t.Context(), nil, frame), "WebsocketHandleData must not error")
				var exp []any
				if tradeFeed {
					// MEXC sends tradeType 1 for a buy and anything else for a sell
					exp = []any{[]trade.Data{
						{TID: "731579883561406466X0_731579883561406467X0", Exchange: ex.Name, CurrencyPair: spotTradablePair, AssetType: asset.Spot, Side: order.Buy, Price: 93220, Amount: 0.04438243, Timestamp: time.UnixMilli(1736409765051)},
						{Exchange: ex.Name, CurrencyPair: spotTradablePair, AssetType: asset.Spot, Side: order.Sell, Price: 93221.5, Amount: 1.5, Timestamp: time.UnixMilli(1736409765099)},
					}}
				}
				assert.Equalf(t, exp, drainData(t, ex), "frame %d's deals should be relayed with their trade IDs, sides and times only while the trade feed is on", i+1)
			}
		})
	}

	t.Run("returns a full relay's refusal", func(t *testing.T) {
		t.Parallel()
		ex := newSpotWebsocketTestExchange(t)
		ex.SetTradeFeedStatus(true)
		ex.Websocket.DataHandler = stream.NewRelay(1)
		require.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), "filler"), "filling the relay must not error")
		// The relay's error is unexported, so it is taken from a refusal of its own
		refusal := errors.Unwrap(ex.Websocket.DataHandler.Send(t.Context(), "filler"))
		require.Error(t, refusal, "the full relay must refuse a payload")
		assert.ErrorIs(t, ex.WebsocketHandleData(t.Context(), nil, frame), refusal, "WebsocketHandleData should return the relay's refusal")
		assert.Equal(t, []any{"filler"}, drainData(t, ex), "the relay should hold only the filler")
	})

	valid := &mexc_proto_types.PublicAggreDealsV3ApiItem{Price: "93220.00", Quantity: "0.04438243", TradeType: 1, Time: 1736409765051}
	malformed := &mexc_proto_types.PublicAggreDealsV3ApiItem{Price: "93220,00", Quantity: "0.04438243", TradeType: 1, Time: 1736409765051}
	malformedQuantity := &mexc_proto_types.PublicAggreDealsV3ApiItem{Price: "93220.00", Quantity: "0,04438243", TradeType: 1, Time: 1736409765051}
	for _, tc := range []struct {
		name  string
		deals []*mexc_proto_types.PublicAggreDealsV3ApiItem
	}{
		{name: "refuses a malformed deal after a valid one while only saving is on", deals: []*mexc_proto_types.PublicAggreDealsV3ApiItem{valid, malformed}},
		{name: "refuses a malformed deal before a valid one while only saving is on", deals: []*mexc_proto_types.PublicAggreDealsV3ApiItem{malformed, valid}},
		{name: "refuses a malformed quantity while only saving is on", deals: []*mexc_proto_types.PublicAggreDealsV3ApiItem{malformedQuantity}},
		{name: "refuses a malformed quantity between valid deals while only saving is on", deals: []*mexc_proto_types.PublicAggreDealsV3ApiItem{valid, malformedQuantity, valid}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newSpotWebsocketTestExchange(t)
			ex.SetSaveTradeDataStatus(true)
			ex.SetTradeFeedStatus(false)
			pushed := wsPushFrame(t, "spot@"+channelAggregatedDealsV3+"@100ms@BTCUSDT", 1736409765052, &mexc_proto_types.PublicAggreDealsV3Api{Deals: tc.deals})
			assert.ErrorIs(t, ex.WebsocketHandleData(t.Context(), nil, pushed), strconv.ErrSyntax, "a malformed deal should be refused while only saving is on")
			assert.Empty(t, drainData(t, ex), "nothing should be relayed while the trade feed is off")

			ex.SetSaveTradeDataStatus(false)
			assert.NoError(t, ex.WebsocketHandleData(t.Context(), nil, pushed), "a malformed deal should go unread while neither setting wants it")
		})
	}

	for _, tc := range []struct {
		name              string
		saveOn, tradeFeed bool
	}{
		{name: "hands the deals over to be saved while only saving is on", saveOn: true},
		{name: "relays the deals and hands them over while both settings are on", saveOn: true, tradeFeed: true},
		{name: "relays the deals alone while only the trade feed is on", tradeFeed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newSpotWebsocketTestExchange(t)
			ex.SetSaveTradeDataStatus(tc.saveOn)
			ex.SetTradeFeedStatus(tc.tradeFeed)
			// AddTradesToBuffer refuses a trade whose amount is 0. Its error gives the deal handed over to be saved, and the
			// buffer, which the package's tests share, stays as it was
			pushed := wsPushFrame(t, "spot@"+channelAggregatedDealsV3+"@100ms@BTCUSDT", 1736409765052,
				&mexc_proto_types.PublicAggreDealsV3Api{Deals: []*mexc_proto_types.PublicAggreDealsV3ApiItem{{Price: "93220.00", Quantity: "0", TradeType: 1, Time: 1736409765051}}})
			deal := trade.Data{Exchange: ex.Name, CurrencyPair: spotTradablePair, AssetType: asset.Spot, Side: order.Buy, Price: 93220, Timestamp: time.UnixMilli(1736409765051)}
			err := ex.WebsocketHandleData(t.Context(), nil, pushed)
			if tc.saveOn {
				assert.ErrorContains(t, err, fmt.Sprintf("received invalid trade data: %+v", deal), "the deal should be handed over to be saved")
			} else {
				assert.NoError(t, err, "the deal should not be handed over to be saved")
			}
			var exp []any
			if tc.tradeFeed {
				exp = []any{[]trade.Data{deal}}
			}
			assert.Equal(t, exp, drainData(t, ex), "the deal should be relayed once, and only while the trade feed is on")
		})
	}
}

func TestWebsocketHandleKline(t *testing.T) {
	t.Parallel()
	// The window is sent in whole seconds, so read as milliseconds it would stamp the candle near the Unix epoch, and
	// volume is the base asset's where amount is the quote turnover
	t.Run("relays the forming candle", func(t *testing.T) {
		t.Parallel()
		ex := newSpotWebsocketTestExchange(t)
		raw := wsPushFrame(t, "spot@"+channelKlineV3+"@BTCUSDT@Min15", 1736410707571,
			&mexc_proto_types.PublicSpotKlineV3Api{
				Interval: "Min15", WindowStart: 1736410500, WindowEnd: 1736411400,
				OpeningPrice: "92925", ClosingPrice: "93158.47",
				HighestPrice: "93158.47", LowestPrice: "92800",
				Volume: "36.83803224", Amount: "3424811.05",
			})
		require.NoError(t, ex.WebsocketHandleData(t.Context(), nil, raw), "WebsocketHandleData must not error")
		exp := []any{kline.Item{
			Exchange: ex.Name,
			Pair:     spotTradablePair,
			Asset:    asset.Spot,
			Interval: kline.FifteenMin,
			Candles: []kline.Candle{{
				Time:             time.Unix(1736410500, 0),
				Open:             92925,
				High:             93158.47,
				Low:              92800,
				Close:            93158.47,
				Volume:           36.83803224,
				ValidationIssues: kline.PartialCandle,
			}},
		}}
		assert.Equal(t, exp, drainData(t, ex), "the candle should be relayed as forming, from its window start and base volume")
	})

	t.Run("an unknown interval is reported", func(t *testing.T) {
		t.Parallel()
		ex := newSpotWebsocketTestExchange(t)
		raw := wsPushFrame(t, "spot@"+channelKlineV3+"@BTCUSDT@Min7", 1736410707571,
			&mexc_proto_types.PublicSpotKlineV3Api{
				Interval: "Min7", OpeningPrice: "1", ClosingPrice: "1",
				HighestPrice: "1", LowestPrice: "1", Volume: "1", Amount: "1",
			})
		assert.ErrorIs(t, ex.WebsocketHandleData(t.Context(), nil, raw), kline.ErrInvalidInterval, "an interval the venue doesn't document should be reported")
		assert.Empty(t, drainData(t, ex), "no candle should be relayed for an unknown interval")
	})
}

func TestWebsocketHandleLimitDepth(t *testing.T) {
	t.Parallel()
	// The send time is years before any test run, so a book stamped with the local time fails the comparisons
	const sendTime = 1736411838730
	newDepth := func(asks, bids int, version string) *mexc_proto_types.PublicLimitDepthsV3Api {
		return &mexc_proto_types.PublicLimitDepthsV3Api{
			Asks:    []*mexc_proto_types.PublicLimitDepthV3ApiItem{{Price: "93180.18", Quantity: "0.21976424"}, {Price: "93180.19", Quantity: "0.5"}}[:asks],
			Bids:    []*mexc_proto_types.PublicLimitDepthV3ApiItem{{Price: "93179.98", Quantity: "2.82651000"}, {Price: "93179.97", Quantity: "0.4"}}[:bids],
			Version: version,
		}
	}
	// loadedBook requires the push to have stored one book under the exchange's name and relayed it, and returns it
	loadedBook := func(t *testing.T, ex *Exchange, loadStart time.Time) *orderbook.Book {
		t.Helper()
		depth, err := orderbook.GetDepth(ex.Name, spotTradablePair, asset.Spot)
		require.NoError(t, err, "the book must be stored under the exchange's name")
		require.Len(t, ex.Websocket.DataHandler.C, 1, "the stored book must be relayed once")
		assert.Same(t, depth, (<-ex.Websocket.DataHandler.C).Data, "the book relayed should be the one stored")
		book, err := depth.Retrieve()
		require.NoError(t, err, "Retrieve must not error")
		assert.WithinRange(t, book.InsertedAt, loadStart, time.Now(), "the book should be stamped with the time it was loaded")
		return book
	}
	for _, tc := range []struct {
		name         string
		asks, bids   int
		version      string
		lastUpdateID int64
	}{
		{name: "loads the snapshot with its version", asks: 1, bids: 1, version: "36913293511", lastUpdateID: 36913293511},
		{name: "loads a snapshot without a version", asks: 1, bids: 1},
		{name: "loads every level", asks: 2, bids: 2},
		{name: "loads more bids than asks", asks: 1, bids: 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newSpotWebsocketTestExchange(t)
			raw := wsPushFrame(t, "spot@"+channelLimitDepthV3+"@BTCUSDT@5", sendTime, newDepth(tc.asks, tc.bids, tc.version))
			loadStart := time.Now()
			require.NoError(t, ex.WebsocketHandleData(t.Context(), nil, raw), "WebsocketHandleData must not error")
			book := loadedBook(t, ex, loadStart)
			exp := &orderbook.Book{
				Bids:              orderbook.Levels{{Price: 93179.98, Amount: 2.82651}, {Price: 93179.97, Amount: 0.4}}[:tc.bids],
				Asks:              orderbook.Levels{{Price: 93180.18, Amount: 0.21976424}, {Price: 93180.19, Amount: 0.5}}[:tc.asks],
				Exchange:          ex.Name,
				Pair:              spotTradablePair,
				Asset:             asset.Spot,
				LastUpdated:       time.UnixMilli(sendTime),
				InsertedAt:        book.InsertedAt,
				LastUpdateID:      tc.lastUpdateID,
				ValidateOrderbook: true,
			}
			assert.Equal(t, exp, book, "the book should hold the pushed levels on their sides, the version and the send time")
		})
	}

	for name, tc := range map[string]struct {
		minDepth int
		malform  func(*mexc_proto_types.PublicLimitDepthsV3Api)
	}{
		"an ask price":          {1, func(d *mexc_proto_types.PublicLimitDepthsV3Api) { d.Asks[0].Price = "93180,18" }},
		"a second ask price":    {2, func(d *mexc_proto_types.PublicLimitDepthsV3Api) { d.Asks[1].Price = "93180,19" }},
		"an ask quantity":       {1, func(d *mexc_proto_types.PublicLimitDepthsV3Api) { d.Asks[0].Quantity = "0,21976424" }},
		"a second ask quantity": {2, func(d *mexc_proto_types.PublicLimitDepthsV3Api) { d.Asks[1].Quantity = "0,5" }},
		"a bid price":           {1, func(d *mexc_proto_types.PublicLimitDepthsV3Api) { d.Bids[0].Price = "93179,98" }},
		"a second bid price":    {2, func(d *mexc_proto_types.PublicLimitDepthsV3Api) { d.Bids[1].Price = "93179,97" }},
		"a bid quantity":        {1, func(d *mexc_proto_types.PublicLimitDepthsV3Api) { d.Bids[0].Quantity = "2,82651000" }},
		"a second bid quantity": {2, func(d *mexc_proto_types.PublicLimitDepthsV3Api) { d.Bids[1].Quantity = "0,4" }},
		"a version":             {1, func(d *mexc_proto_types.PublicLimitDepthsV3Api) { d.Version = "v1" }},
	} {
		for depth := tc.minDepth; depth <= 2; depth++ {
			t.Run(name+" that is not a number is refused in a book of depth "+strconv.Itoa(depth), func(t *testing.T) {
				t.Parallel()
				ex := newSpotWebsocketTestExchange(t)
				body := newDepth(depth, depth, "36913293511")
				tc.malform(body)
				raw := wsPushFrame(t, "spot@"+channelLimitDepthV3+"@BTCUSDT@5", sendTime, body)
				assert.ErrorIs(t, ex.WebsocketHandleData(t.Context(), nil, raw), strconv.ErrSyntax, "WebsocketHandleData should refuse a figure that is not a number")
				_, err := orderbook.Get(ex.Name, spotTradablePair, asset.Spot)
				assert.ErrorIs(t, err, orderbook.ErrOrderbookNotFound, "no book should be stored with a made-up figure")
				assert.Empty(t, drainData(t, ex), "no book should be relayed")
			})
		}
	}

	// The configured verification applies to the push as it does to the REST snapshot
	for name, validate := range map[string]bool{"a zero-priced level is refused when verified": true, "a zero-priced level is stored when bypassed": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := newSpotWebsocketTestExchange(t)
			ex.ValidateOrderbook = validate
			raw := wsPushFrame(t, "spot@"+channelLimitDepthV3+"@BTCUSDT@5", sendTime,
				&mexc_proto_types.PublicLimitDepthsV3Api{
					Asks: []*mexc_proto_types.PublicLimitDepthV3ApiItem{{Price: "93180.18", Quantity: "0.21976424"}},
					Bids: []*mexc_proto_types.PublicLimitDepthV3ApiItem{{Price: "0", Quantity: "2.82651000"}},
				})
			loadStart := time.Now()
			err := ex.WebsocketHandleData(t.Context(), nil, raw)
			if validate {
				assert.ErrorIs(t, err, orderbook.ErrPriceZero, "a zero-priced level should be refused")
				_, err = orderbook.Get(ex.Name, spotTradablePair, asset.Spot)
				assert.ErrorIs(t, err, orderbook.ErrOrderbookNotFound, "the refused book should not be stored")
				assert.Empty(t, drainData(t, ex), "the refused book should not be relayed")
				return
			}
			require.NoError(t, err, "WebsocketHandleData must not error with the verification bypassed")
			book := loadedBook(t, ex, loadStart)
			exp := &orderbook.Book{
				Bids:        orderbook.Levels{{Amount: 2.82651}},
				Asks:        orderbook.Levels{{Price: 93180.18, Amount: 0.21976424}},
				Exchange:    ex.Name,
				Pair:        spotTradablePair,
				Asset:       asset.Spot,
				LastUpdated: time.UnixMilli(sendTime),
				InsertedAt:  book.InsertedAt,
			}
			assert.Equal(t, exp, book, "the book should be stored as pushed with the verification bypassed")
		})
	}
}

func TestWebsocketHandleBookTickerBatch(t *testing.T) {
	t.Parallel()
	// Each item merges onto the cached ticker rather than replacing it, so the batch keeps the fields the mini ticker
	// maintains
	type quote struct{ bid, bidSize, ask, askSize float64 }
	for name, tc := range map[string]struct {
		items  []*mexc_proto_types.PublicBookTickerV3Api
		quotes []quote
	}{
		"merges onto the mini ticker's fields": {
			items:  []*mexc_proto_types.PublicBookTickerV3Api{{BidPrice: "96567.37", BidQuantity: "3.362925", AskPrice: "96567.38", AskQuantity: "1.545255"}},
			quotes: []quote{{96567.37, 3.362925, 96567.38, 1.545255}},
		},
		"merges each of two items onto the mini ticker's fields": {
			items: []*mexc_proto_types.PublicBookTickerV3Api{
				{BidPrice: "96567.36", BidQuantity: "1.5", AskPrice: "96567.39", AskQuantity: "2.5"},
				{BidPrice: "96567.35", BidQuantity: "1", AskPrice: "96567.4", AskQuantity: "2"},
			},
			quotes: []quote{{96567.36, 1.5, 96567.39, 2.5}, {96567.35, 1, 96567.4, 2}},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := newSpotWebsocketTestExchange(t)
			miniRaw := wsPushFrame(t, "spot@"+channelMiniTickerV3+"@BTCUSDT@"+miniTickerTimezone, 1739503249000,
				&mexc_proto_types.PublicMiniTickerV3Api{
					Symbol: "BTCUSDT", Price: "96500.5", High: "97000", Low: "96000",
					Volume: "965000", Quantity: "10",
				})
			require.NoError(t, ex.WebsocketHandleData(t.Context(), nil, miniRaw), "the mini ticker push must not error")
			raw := wsPushFrame(t, "spot@"+channelBookTickerBatch+"@BTCUSDT", 1739503249114, &mexc_proto_types.PublicBookTickerBatchV3Api{Items: tc.items})
			require.NoError(t, ex.WebsocketHandleData(t.Context(), nil, raw), "WebsocketHandleData must not error")
			mini := &ticker.Price{
				Last:         96500.5,
				High:         97000,
				Low:          96000,
				BaseVolume:   10,
				QuoteVolume:  965000,
				Pair:         spotTradablePair,
				ExchangeName: ex.Name,
				AssetType:    asset.Spot,
				LastUpdated:  time.UnixMilli(1739503249000),
			}
			exp := []any{mini}
			for _, q := range tc.quotes {
				merged := *mini
				merged.Bid, merged.BidSize, merged.Ask, merged.AskSize = q.bid, q.bidSize, q.ask, q.askSize
				merged.LastUpdated = time.UnixMilli(1739503249114)
				exp = append(exp, &merged)
			}
			assert.Equal(t, exp, drainData(t, ex), "each item should be relayed in turn, its best bid and offer merged onto the mini ticker's fields")
			stored, err := ex.GetCachedTicker(spotTradablePair, asset.Spot)
			require.NoError(t, err, "GetCachedTicker must not error")
			assert.Equal(t, exp[len(exp)-1], stored, "the ticker merged last should be stored")
		})
	}

	for _, tc := range []struct {
		name string
		item *mexc_proto_types.PublicBookTickerV3Api
		err  error
	}{
		{name: "a bid price that is not a number", item: &mexc_proto_types.PublicBookTickerV3Api{BidPrice: "1,5", BidQuantity: "1", AskPrice: "2", AskQuantity: "1"}, err: strconv.ErrSyntax},
		{name: "an ask price that is not a number", item: &mexc_proto_types.PublicBookTickerV3Api{BidPrice: "1", BidQuantity: "1", AskPrice: "2,5", AskQuantity: "1"}, err: strconv.ErrSyntax},
		{name: "a bid quantity that is not a number", item: &mexc_proto_types.PublicBookTickerV3Api{BidPrice: "1", BidQuantity: "1,5", AskPrice: "2", AskQuantity: "1"}, err: strconv.ErrSyntax},
		{name: "an ask quantity that is not a number", item: &mexc_proto_types.PublicBookTickerV3Api{BidPrice: "1", BidQuantity: "1", AskPrice: "2", AskQuantity: "1,5"}, err: strconv.ErrSyntax},
		{name: "a locked market", item: &mexc_proto_types.PublicBookTickerV3Api{BidPrice: "2", BidQuantity: "1", AskPrice: "2", AskQuantity: "1"}, err: ticker.ErrBidEqualsAsk},
	} {
		t.Run(tc.name+" is refused", func(t *testing.T) {
			t.Parallel()
			ex := newSpotWebsocketTestExchange(t)
			raw := wsPushFrame(t, "spot@"+channelBookTickerBatch+"@BTCUSDT", 1739503249114, &mexc_proto_types.PublicBookTickerBatchV3Api{Items: []*mexc_proto_types.PublicBookTickerV3Api{tc.item}})
			assert.ErrorIs(t, ex.WebsocketHandleData(t.Context(), nil, raw), tc.err, "WebsocketHandleData should refuse the item")
			assert.Empty(t, drainData(t, ex), "no ticker should be relayed")
		})
	}

	// MEXC lists symbols whose base carries punctuation, such as GOLD(PAXG), GOLD(XAUT), OIL(USOON) and SPACEX(PRE)
	t.Run("a symbol with punctuation", func(t *testing.T) {
		t.Parallel()
		ex := newSpotWebsocketTestExchange(t)
		gold := currency.NewPair(currency.NewCode("GOLD(PAXG)"), currency.USDT)
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{gold}, false), "storing available pairs must not error")
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{gold}, true), "storing enabled pairs must not error")
		raw := wsPushFrameForSymbol(t, "GOLD(PAXG)USDT", "spot@"+channelBookTickerBatch+"@GOLD(PAXG)USDT", 1739503249114,
			&mexc_proto_types.PublicBookTickerBatchV3Api{Items: []*mexc_proto_types.PublicBookTickerV3Api{
				{BidPrice: "4180.5", BidQuantity: "2", AskPrice: "4181", AskQuantity: "3"},
			}})
		require.NoError(t, ex.WebsocketHandleData(t.Context(), nil, raw), "WebsocketHandleData must not error")
		exp := &ticker.Price{
			Bid:          4180.5,
			BidSize:      2,
			Ask:          4181,
			AskSize:      3,
			Pair:         gold,
			ExchangeName: ex.Name,
			AssetType:    asset.Spot,
			LastUpdated:  time.UnixMilli(1739503249114),
		}
		assert.Equal(t, []any{exp}, drainData(t, ex), "the batch should be relayed for the symbol's pair")
		stored, err := ex.GetCachedTicker(gold, asset.Spot)
		require.NoError(t, err, "GetCachedTicker must not error")
		assert.Equal(t, exp, stored, "the batch should be stored for the symbol's pair")
	})
}

func TestWebsocketUpdateSpotTicker(t *testing.T) {
	t.Parallel()
	// bookTicker and miniTicker merge into one cached ticker from different connections, and a merge that reads the
	// ticker while another writes it back loses one of them
	t.Run("concurrent merges are each kept", func(t *testing.T) {
		t.Parallel()
		ex := newSpotWebsocketTestExchange(t)
		const writers, merges = 8, 250
		ex.Websocket.DataHandler = stream.NewRelay(writers * merges)
		updated := time.UnixMilli(1736412092433)
		ctx := t.Context()
		merged := make(chan error, writers)
		for range writers {
			go func() {
				var errs error
				for range merges {
					errs = common.AppendError(errs, ex.wsUpdateSpotTicker(ctx, spotTradablePair, updated, func(p *ticker.Price) { p.Last++ }))
				}
				merged <- errs
			}()
		}
		timeout := time.After(time.Minute)
		for range writers {
			select {
			case err := <-merged:
				assert.NoError(t, err, "wsUpdateSpotTicker should not error")
			case <-timeout:
				require.FailNow(t, "every concurrent merge must return")
			}
		}
		relayed := drainData(t, ex)
		require.Equal(t, writers*merges, len(relayed), "every merge must relay a ticker")
		// One at a time, as the diff of them all can outlast go test's timeout when they differ
		for i := range relayed {
			if !assert.Equal(t, &ticker.Price{Last: float64(i + 1), Pair: spotTradablePair, ExchangeName: ex.Name, AssetType: asset.Spot, LastUpdated: updated}, relayed[i], "each merge should relay the ticker it stored, one merge after another") {
				break
			}
		}
		stored, err := ex.GetCachedTicker(spotTradablePair, asset.Spot)
		require.NoError(t, err, "GetCachedTicker must not error")
		assert.Equal(t, &ticker.Price{Last: writers * merges, Pair: spotTradablePair, ExchangeName: ex.Name, AssetType: asset.Spot, LastUpdated: updated}, stored, "every merge should be kept")
	})
}

func TestWebsocketHandleBookTicker(t *testing.T) {
	t.Parallel()
	t.Run("relays the best bid and offer as a ticker", func(t *testing.T) {
		t.Parallel()
		ex := newSpotWebsocketTestExchange(t)
		raw := wsPushFrame(t, "spot@"+channelBookTicker+"@100ms@BTCUSDT", 1736412092433,
			&mexc_proto_types.PublicAggreBookTickerV3Api{
				BidPrice: "93387.28", BidQuantity: "3.73485",
				AskPrice: "93387.29", AskQuantity: "7.669875",
			})
		require.NoError(t, ex.WebsocketHandleData(t.Context(), nil, raw), "WebsocketHandleData must not error")
		exp := &ticker.Price{
			Bid:          93387.28,
			BidSize:      3.73485,
			Ask:          93387.29,
			AskSize:      7.669875,
			Pair:         spotTradablePair,
			ExchangeName: ex.Name,
			AssetType:    asset.Spot,
			LastUpdated:  time.UnixMilli(1736412092433),
		}
		assert.Equal(t, []any{exp}, drainData(t, ex), "the best bid and offer should be relayed as a ticker stamped with the send time")
		stored, err := ex.GetCachedTicker(spotTradablePair, asset.Spot)
		require.NoError(t, err, "GetCachedTicker must not error")
		assert.Equal(t, exp, stored, "the ticker should be stored")
	})

	// The book belongs to the depth channel, where a one-level update applied to its snapshot would insert a level the
	// venue never sent
	t.Run("feeds each pair's ticker, not the orderbook", func(t *testing.T) {
		t.Parallel()
		ex := newSpotWebsocketTestExchange(t)
		eth := currency.NewPair(currency.ETH, currency.USDT)
		pairs := currency.Pairs{spotTradablePair, eth}
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, pairs, false), "storing available pairs must not error")
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, pairs, true), "storing enabled pairs must not error")
		require.NoError(t, ex.WebsocketHandleData(t.Context(), nil, wsPushFrame(t, "spot@"+channelLimitDepthV3+"@BTCUSDT@5", 1736411838730,
			&mexc_proto_types.PublicLimitDepthsV3Api{
				Asks:    []*mexc_proto_types.PublicLimitDepthV3ApiItem{{Price: "93180.18", Quantity: "0.21976424"}},
				Bids:    []*mexc_proto_types.PublicLimitDepthV3ApiItem{{Price: "93179.98", Quantity: "2.82651000"}},
				Version: "36913293511",
			})), "loading the BTCUSDT book must not error")
		bookBefore, err := orderbook.Get(ex.Name, spotTradablePair, asset.Spot)
		require.NoError(t, err, "the BTCUSDT book must be stored")
		drainData(t, ex)

		for _, symbol := range []string{wsTestSymbol, "ETHUSDT"} {
			raw := wsPushFrameForSymbol(t, symbol, "spot@"+channelBookTicker+"@100ms@"+symbol, 1736409765052,
				&mexc_proto_types.PublicAggreBookTickerV3Api{BidPrice: "1", BidQuantity: "2", AskPrice: "3", AskQuantity: "4"})
			require.NoErrorf(t, ex.WebsocketHandleData(t.Context(), nil, raw), "WebsocketHandleData must not error for %s", symbol)
		}
		exp := make([]any, 0, len(pairs))
		stored := make([]any, 0, len(pairs))
		for _, p := range pairs {
			exp = append(exp, &ticker.Price{Bid: 1, BidSize: 2, Ask: 3, AskSize: 4, Pair: p, ExchangeName: ex.Name, AssetType: asset.Spot, LastUpdated: time.UnixMilli(1736409765052)})
			tick, err := ex.GetCachedTicker(p, asset.Spot)
			require.NoErrorf(t, err, "GetCachedTicker must not error for %s", p)
			stored = append(stored, tick)
		}
		assert.Equal(t, exp, drainData(t, ex), "each pair's ticker should be relayed, and no book")
		assert.Equal(t, exp, stored, "each pair should have its own ticker stored")
		bookAfter, err := orderbook.Get(ex.Name, spotTradablePair, asset.Spot)
		require.NoError(t, err, "the BTCUSDT book must still be stored")
		assert.Equal(t, bookBefore, bookAfter, "the book ticker should leave the BTCUSDT book alone")
		_, err = orderbook.Get(ex.Name, eth, asset.Spot)
		assert.ErrorIs(t, err, orderbook.ErrOrderbookNotFound, "the book ticker should not make an ETHUSDT book")
	})
}

func TestWebsocketHandleMiniTicker(t *testing.T) {
	t.Parallel()
	// The two spot ticker channels merge into one ticker rather than blank each other's fields
	t.Run("merges onto the book ticker's fields", func(t *testing.T) {
		t.Parallel()
		ex := newSpotWebsocketTestExchange(t)
		bookRaw := wsPushFrame(t, "spot@"+channelBookTicker+"@100ms@BTCUSDT", 1736412092433,
			&mexc_proto_types.PublicAggreBookTickerV3Api{
				BidPrice: "93387.28", BidQuantity: "3.73485",
				AskPrice: "93387.29", AskQuantity: "7.669875",
			})
		require.NoError(t, ex.WebsocketHandleData(t.Context(), nil, bookRaw), "the book ticker push must not error")
		miniRaw := wsPushFrame(t, "spot@"+channelMiniTickerV3+"@BTCUSDT@"+miniTickerTimezone, 1736412092500,
			&mexc_proto_types.PublicMiniTickerV3Api{
				Symbol: "BTCUSDT", Price: "93390.11", High: "94000.5", Low: "92000.25",
				Volume: "323169.867864", Quantity: "12058672.07",
			})
		require.NoError(t, ex.WebsocketHandleData(t.Context(), nil, miniRaw), "WebsocketHandleData must not error")
		book := &ticker.Price{
			Bid:          93387.28,
			BidSize:      3.73485,
			Ask:          93387.29,
			AskSize:      7.669875,
			Pair:         spotTradablePair,
			ExchangeName: ex.Name,
			AssetType:    asset.Spot,
			LastUpdated:  time.UnixMilli(1736412092433),
		}
		// quantity is the base volume and volume the quote volume, the opposite of the REST ticker's naming
		mini := &ticker.Price{
			Last:         93390.11,
			High:         94000.5,
			Low:          92000.25,
			Bid:          93387.28,
			BidSize:      3.73485,
			Ask:          93387.29,
			AskSize:      7.669875,
			BaseVolume:   12058672.07,
			QuoteVolume:  323169.867864,
			Pair:         spotTradablePair,
			ExchangeName: ex.Name,
			AssetType:    asset.Spot,
			LastUpdated:  time.UnixMilli(1736412092500),
		}
		assert.Equal(t, []any{book, mini}, drainData(t, ex), "the mini ticker should merge its last, range and volumes onto the best bid and offer")
	})

	t.Run("an omitted price, high and low keep the last known ones", func(t *testing.T) {
		t.Parallel()
		ex := newSpotWebsocketTestExchange(t)
		body := &mexc_proto_types.PublicMiniTickerV3Api{Symbol: "BTCUSDT", Price: "93390.11", High: "94000.5", Low: "92000.25", Volume: "777", Quantity: "888"}
		for sendTime := int64(1736412092500); sendTime < 1736412092502; sendTime++ {
			raw := wsPushFrame(t, "spot@"+channelMiniTickerV3+"@BTCUSDT@"+miniTickerTimezone, sendTime, body)
			require.NoError(t, ex.WebsocketHandleData(t.Context(), nil, raw), "WebsocketHandleData must not error")
			exp := &ticker.Price{
				Last:         93390.11,
				High:         94000.5,
				Low:          92000.25,
				BaseVolume:   888,
				QuoteVolume:  777,
				Pair:         spotTradablePair,
				ExchangeName: ex.Name,
				AssetType:    asset.Spot,
				LastUpdated:  time.UnixMilli(sendTime),
			}
			assert.Equal(t, []any{exp}, drainData(t, ex), "a push without a price, high or low should relay the last known ones")
			body.Price, body.High, body.Low = "", "", ""
		}
	})

	// An idle symbol reports a volume of "0", which is applied, where an omitted volume keeps the last known figure
	t.Run("an explicit zero volume is applied and an omitted one kept", func(t *testing.T) {
		t.Parallel()
		ex := newSpotWebsocketTestExchange(t)
		for i, tc := range []struct {
			volume, quantity string
			quote, base      float64
		}{
			{"323169.867864", "12058672.07", 323169.867864, 12058672.07},
			{"0", "0", 0, 0},
			{"777", "888", 777, 888},
			{"", "", 777, 888},
			{"", "999", 777, 999},
			{"555", "", 555, 999},
		} {
			sendTime := 1736412092500 + int64(i)
			raw := wsPushFrame(t, "spot@"+channelMiniTickerV3+"@BTCUSDT@"+miniTickerTimezone, sendTime,
				&mexc_proto_types.PublicMiniTickerV3Api{Symbol: "BTCUSDT", Price: "93390.11", High: "94000.5", Low: "92000.25", Volume: tc.volume, Quantity: tc.quantity})
			require.NoErrorf(t, ex.WebsocketHandleData(t.Context(), nil, raw), "WebsocketHandleData must not error for frame %d", i)
			exp := &ticker.Price{
				Last:         93390.11,
				High:         94000.5,
				Low:          92000.25,
				BaseVolume:   tc.base,
				QuoteVolume:  tc.quote,
				Pair:         spotTradablePair,
				ExchangeName: ex.Name,
				AssetType:    asset.Spot,
				LastUpdated:  time.UnixMilli(sendTime),
			}
			assert.Equalf(t, []any{exp}, drainData(t, ex), "frame %d should relay its volumes, or the last known ones where it omits them", i)
		}
	})
}

func TestWebsocketHandleMiniTickers(t *testing.T) {
	t.Parallel()
	// The push covers every symbol whose price moved, and one the exchange doesn't hold must not fail the frame
	for name, tickers := range map[string]int{"an untracked symbol before a tracked one": 2, "untracked symbols either side of a tracked one": 3} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex := newSpotWebsocketTestExchange(t)
			raw := wsPushFrameForSymbol(t, "", "spot@"+channelMiniTickersV3+"@"+miniTickerTimezone, 1736412093000,
				&mexc_proto_types.PublicMiniTickersV3Api{Items: []*mexc_proto_types.PublicMiniTickerV3Api{
					{Symbol: "NOTTRACKEDUSDT", Price: "1", High: "1", Low: "1", Volume: "1", Quantity: "1"},
					{Symbol: wsTestSymbol, Price: "93391.5", High: "94001", Low: "92001", Volume: "0", Quantity: "0"},
					{Symbol: "UNTRACKEDUSDT", Price: "1", High: "1", Low: "1", Volume: "1", Quantity: "1"},
				}[:tickers]})
			require.NoError(t, ex.WebsocketHandleData(t.Context(), nil, raw), "WebsocketHandleData must not error on an untracked symbol")
			exp := &ticker.Price{
				Last:         93391.5,
				High:         94001,
				Low:          92001,
				Pair:         spotTradablePair,
				ExchangeName: ex.Name,
				AssetType:    asset.Spot,
				LastUpdated:  time.UnixMilli(1736412093000),
			}
			assert.Equal(t, []any{exp}, drainData(t, ex), "only the tracked symbol should be relayed, with its explicit zero volumes")
		})
	}

	// The engine's sync manager refuses a ticker for a pair it does not track
	t.Run("only enabled pairs are published", func(t *testing.T) {
		t.Parallel()
		ex := newSpotWebsocketTestExchange(t)
		ada := currency.NewPair(currency.ADA, currency.USDT)
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{spotTradablePair, ada}, false), "storing available pairs must not error")
		raw := wsPushFrameForSymbol(t, "", "spot@"+channelMiniTickersV3+"@"+miniTickerTimezone, 1736412093000,
			&mexc_proto_types.PublicMiniTickersV3Api{Items: []*mexc_proto_types.PublicMiniTickerV3Api{
				{Symbol: "ADAUSDT", Price: "0.5", High: "0.6", Low: "0.4", Volume: "1", Quantity: "2"},
				{Symbol: "BTCUSDT", Price: "93391.5", High: "94001", Low: "92001", Volume: "1", Quantity: "2"},
			}})
		require.NoError(t, ex.WebsocketHandleData(t.Context(), nil, raw), "WebsocketHandleData must not error")
		exp := &ticker.Price{
			Last:         93391.5,
			High:         94001,
			Low:          92001,
			BaseVolume:   2,
			QuoteVolume:  1,
			Pair:         spotTradablePair,
			ExchangeName: ex.Name,
			AssetType:    asset.Spot,
			LastUpdated:  time.UnixMilli(1736412093000),
		}
		assert.Equal(t, []any{exp}, drainData(t, ex), "only the enabled pair's ticker should be relayed")
		_, err := ex.GetCachedTicker(ada, asset.Spot)
		assert.ErrorIs(t, err, ticker.ErrTickerNotFound, "the pair which is not enabled should have no ticker stored")
	})

	// A malformed figure or a full relay for one symbol must not keep the symbols after it out of the ticker store
	t.Run("every entry is stored when another fails", func(t *testing.T) {
		t.Parallel()
		btc, eth, ada := spotTradablePair, currency.NewPair(currency.ETH, currency.USDT), currency.NewPair(currency.ADA, currency.USDT)
		pairs := currency.Pairs{btc, eth, ada}
		seeded, sendTime := time.UnixMilli(1736412000000), time.UnixMilli(1736412093000)
		for _, tc := range []struct {
			name     string
			relay    uint
			btcPrice string
			// err is the cause the error should wrap, where the failure has an exported one
			err error
			// failed are the starts of the failures the error should report
			failed []string
			// relayed are the pairs whose tickers should be relayed
			relayed currency.Pairs
			// kept is the pair whose seeded ticker the push should leave stored, if any
			kept currency.Pair
		}{
			{
				name:     "the relay is full",
				relay:    1,
				btcPrice: "93391.5",
				failed:   []string{"ETHUSDT: channel buffer is full", "ADAUSDT: channel buffer is full"},
				relayed:  currency.Pairs{btc},
			},
			{
				name:     "one price is malformed",
				relay:    10,
				btcPrice: "9339x",
				err:      strconv.ErrSyntax,
				failed:   []string{"BTCUSDT: "},
				relayed:  currency.Pairs{eth, ada},
				kept:     btc,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newSpotWebsocketTestExchange(t)
				require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, pairs, false), "storing available pairs must not error")
				require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, pairs, true), "storing enabled pairs must not error")
				seed := func(p currency.Pair) *ticker.Price {
					return &ticker.Price{Last: 1, Pair: p, ExchangeName: ex.Name, AssetType: asset.Spot, LastUpdated: seeded}
				}
				for _, p := range pairs {
					require.NoError(t, ticker.ProcessTicker(seed(p)), "seeding the ticker must not error")
				}
				ex.Websocket.DataHandler = stream.NewRelay(tc.relay)
				raw := wsPushFrameForSymbol(t, "", "spot@"+channelMiniTickersV3+"@"+miniTickerTimezone, sendTime.UnixMilli(),
					&mexc_proto_types.PublicMiniTickersV3Api{Items: []*mexc_proto_types.PublicMiniTickerV3Api{
						{Symbol: "BTCUSDT", Price: tc.btcPrice, High: "94001", Low: "92001", Volume: "1", Quantity: "2"},
						{Symbol: "ETHUSDT", Price: "2500.5", High: "2600", Low: "2400", Volume: "1", Quantity: "2"},
						{Symbol: "ADAUSDT", Price: "0.5", High: "0.6", Low: "0.4", Volume: "1", Quantity: "2"},
					}})
				err := ex.WebsocketHandleData(t.Context(), nil, raw)
				require.Error(t, err, "WebsocketHandleData must report the entries which failed")
				if tc.err != nil {
					assert.ErrorIs(t, err, tc.err, "the error should wrap the failure's cause")
				}
				for _, failure := range tc.failed {
					assert.ErrorContainsf(t, err, failure, "the error should report %q", failure)
				}
				pushed := map[currency.Pair]*ticker.Price{
					btc: {Last: 93391.5, High: 94001, Low: 92001},
					eth: {Last: 2500.5, High: 2600, Low: 2400},
					ada: {Last: 0.5, High: 0.6, Low: 0.4},
				}
				for p, tick := range pushed {
					tick.BaseVolume, tick.QuoteVolume = 2, 1
					tick.Pair, tick.ExchangeName, tick.AssetType, tick.LastUpdated = p, ex.Name, asset.Spot, sendTime
				}
				expRelayed := make([]any, 0, len(tc.relayed))
				for _, p := range tc.relayed {
					expRelayed = append(expRelayed, pushed[p])
				}
				expStored, stored := make([]any, 0, len(pairs)), make([]any, 0, len(pairs))
				for _, p := range pairs {
					if p.Equal(tc.kept) {
						expStored = append(expStored, seed(p))
					} else {
						expStored = append(expStored, pushed[p])
					}
					tick, err := ex.GetCachedTicker(p, asset.Spot)
					require.NoErrorf(t, err, "GetCachedTicker must not error for %s", p)
					stored = append(stored, tick)
				}
				assert.Equal(t, expRelayed, drainData(t, ex), "the tickers the relay took should be relayed")
				assert.Equal(t, expStored, stored, "every entry but a malformed one should be stored from the push")
			})
		}
	})
}
