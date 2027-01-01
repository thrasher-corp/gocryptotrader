package bitfinex

import (
	"bytes"
	"context"
	"hash/crc32"
	"math"
	"slices"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/buger/jsonparser"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/common/key"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/stream"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	"github.com/thrasher-corp/gocryptotrader/types"
)

func TestWebsocketHandleChannelEvent(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	ex, conn := newChannelTestExchange(t)
	register := func(channelID uint64, s *subscription.Subscription) {
		t.Helper()
		subID := "channel " + strconv.FormatUint(channelID, 10)
		ex.wsChannels.addPending(subID, conn, s)
		_, err := ex.wsChannels.confirm(subID, conn, channelID)
		require.NoErrorf(t, err, "confirm must not error for channel %d", channelID)
	}
	register(1, fixtureSubscription(t, "ticker:tBTCUSD"))
	register(2, fixtureSubscription(t, "trades:tBTCUSD"))
	register(3, fixtureSubscription(t, "book:tBTCUSD:R0"))
	register(4, fixtureSubscription(t, "candles:trade:1m:tBTCUSD"))
	register(5, fixtureSubscription(t, "status:deriv:tBTCF0:USTF0"))
	register(6, &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSD(), testETHUSD}})
	register(7, &subscription.Subscription{Channel: "novel", Asset: asset.Spot, Pairs: currency.Pairs{currency.NewBTCUSD()}})
	register(9, fixtureSubscription(t, "trades:fUSD"))
	draining := fixtureSubscription(t, "ticker:fUSD")
	ex.wsChannels.addPending("draining", conn, draining)
	ex.wsChannels.dropPending(conn, draining)
	_, err := ex.wsChannels.confirm("draining", conn, 8)
	require.NoError(t, err, "confirm must not error for a channel unsubscribed before Bitfinex confirmed it")

	// The cases share ex and conn in order, and wsHandleChannelEvent is called again after them
	for _, tc := range []struct {
		name      string
		channelID uint64
		frame     string
		err       error
		cause     error
	}{
		{name: "a frame without data", channelID: 1, frame: `[1]`, err: errWebsocketMalformedFrame},
		{name: "an event on an unknown channel", channelID: 404, frame: `[404,[1],1792128955839]`, err: errWebsocketChannelUnknown},
		{name: "an event on a subscription to two pairs", channelID: 6, frame: `[6,[1],1792128955839]`, err: errSubscriptionNotSinglePair},
		{name: "an event type left unterminated", channelID: 1, frame: `[1,"cs`, err: errWebsocketMalformedFrame, cause: jsonparser.MalformedStringError},
		{name: "an unknown event type", channelID: 1, frame: `[1,"zz",1792128955839]`, err: errWebsocketMalformedFrame},
		{name: "a checksum on a ticker channel", channelID: 1, frame: `[1,"cs",1,1792128955839]`, err: errWebsocketMalformedFrame},
		{name: "an event on a channel of an unknown kind", channelID: 7, frame: `[7,[1],1792128955839]`, err: errWebsocketChannelUnknown},
		{name: "a ticker that is not an array", channelID: 1, frame: `[1,{},1792128955839]`, err: json.ErrTupleNotArray},
		{name: "trades that are not a snapshot", channelID: 2, frame: `[2,[1994606751,1792128966407,0.00022,82200],1792128966409]`, err: errWebsocketMalformedFrame},
		{name: "a book's order that is not an array", channelID: 3, frame: `[3,{},1792128955839]`, err: json.ErrTupleNotArray},
		{name: "a candle that is not an array", channelID: 4, frame: `[4,{},1792128955839]`, err: json.ErrTupleNotArray},
		{name: "a derivative status that is not an array", channelID: 5, frame: `[5,{},1792128955839]`, err: json.ErrTupleNotArray},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := ex.wsHandleChannelEvent(t.Context(), conn, tc.channelID, []byte(tc.frame))
			assert.ErrorIsf(t, err, tc.err, "wsHandleChannelEvent should refuse %s", tc.name)
			if tc.cause != nil {
				assert.ErrorIsf(t, err, tc.cause, "wsHandleChannelEvent should report why it cannot read %s", tc.name)
			}
		})
	}
	// The cases share ex and conn in order, and wsHandleChannelEvent is called again after them
	for _, tc := range []struct {
		name      string
		channelID uint64
		frame     string
	}{
		{name: "a heartbeat before Bitfinex confirms its channel", channelID: 404, frame: `[404,"hb",1792128965585]`},
		{name: "an event on a draining channel", channelID: 8, frame: `[8,[1],1792128955839]`},
		{name: "a trade's execution update", channelID: 2, frame: `[2,"tu",[1994606752,1792128966407,0.00081636,82200],1792128966478]`},
		{name: "a funding trade's execution update", channelID: 9, frame: `[9,"ftu",[434121334,1792129281000,169.74,0.00012194,2],1792129281509]`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.NoErrorf(t, ex.wsHandleChannelEvent(t.Context(), conn, tc.channelID, []byte(tc.frame)), "wsHandleChannelEvent should handle %s", tc.name)
		})
	}
	assert.Empty(t, relayedPayloads(ex), "wsHandleChannelEvent should relay nothing it refuses or skips")

	frames := mustPublicFixture(t).frames
	// The cases share ex and its relay in order
	for _, tc := range []struct {
		name      string
		channelID uint64
		frame     []byte
		exp       []any
		bids      orderbook.Levels
	}{
		{name: "a ticker", channelID: 1, frame: frames["ticker:tBTCUSD"][0], exp: []any{&ticker.Price{}}},
		{name: "a trades snapshot", channelID: 2, frame: frames["trades:tBTCUSD"][0], exp: []any{[]trade.Data{}}},
		{name: "a trade executed", channelID: 2, frame: frames["trades:tBTCUSD"][1], exp: []any{[]trade.Data{}}},
		{name: "a book snapshot", channelID: 3, frame: []byte(`[3,[[1,100,0.5],[2,101,-0.25]],1792128962861]`), bids: orderbook.Levels{{ID: 1, Price: 100, Amount: 0.5}}},
		{name: "a candle", channelID: 4, frame: []byte(`[4,[1792128960000,82200,82202,82202,82200,0.00170513],1792128968974]`), exp: []any{kline.Item{}}},
		{name: "a derivative status", channelID: 5, frame: frames["status:deriv:tBTCF0:USTF0"][0], exp: []any{websocket.FundingData{}, &WebsocketDerivativeStatus{}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoErrorf(t, ex.wsHandleChannelEvent(t.Context(), conn, tc.channelID, tc.frame), "wsHandleChannelEvent must not error for %s", tc.name)
			relayed := relayedPayloads(ex)
			require.Lenf(t, relayed, len(tc.exp), "wsHandleChannelEvent must relay %s by its channel", tc.name)
			for i := range tc.exp {
				assert.IsTypef(t, tc.exp[i], relayed[i], "wsHandleChannelEvent should relay %s as its channel's data", tc.name)
			}
			if tc.bids != nil {
				book, err := ex.Websocket.Orderbook.GetOrderbook(currency.NewBTCUSD(), asset.Spot)
				require.NoError(t, err, "GetOrderbook must not error")
				assert.Equal(t, tc.bids, book.Bids, "wsHandleChannelEvent should load a book's snapshot")
			}
		})
	}

	t.Run("an update its book cannot take", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		scripted := &scriptedConnection{Connection: test}
		conn := &stateConnection{Connection: scripted}
		confirmChannel(t, ex.wsChannels, conn, 3, fixtureSubscription(t, "book:tBTCUSD:R0"))
		loadTestBook(t, ex, asset.Spot, false)
		require.NoError(t, ex.Websocket.Orderbook.InvalidateOrderbook(currency.NewBTCUSD(), asset.Spot), "InvalidateOrderbook must not error")
		assert.ErrorIs(t, ex.wsHandleChannelEvent(t.Context(), conn, 3, []byte(`[3,[1,100,0.25],1792128962862]`)), orderbook.ErrOrderbookInvalid, "wsHandleChannelEvent should report an update its book cannot take")
		waitForRenewals(t, ex)
		assert.Equal(t, []string{`{"event":"unsubscribe","chanId":3}`}, scripted.sent, "wsHandleChannelEvent should renew a book's channel over the connection its event came from")
	})

	for a, p := range map[asset.Item]currency.Pair{asset.USDTMarginedFutures: testDerivativePair, asset.CoinMarginedFutures: testCoinMarginedPair} {
		t.Run("each channel of a "+a.String()+" pair", func(t *testing.T) {
			t.Parallel()
			ex, conn := newChannelTestExchange(t)
			type market struct {
				a asset.Item
				p currency.Pair
			}
			// Tickers and books name their pair as the configuration does
			named := p
			named.Delimiter = currency.DashDelimiter
			var channelID uint64
			// How many tickers, trades, candle events and statuses each channel's recorded events hold, a status relaying its
			// funding too. A book's are stored rather than relayed
			for k, records := range map[string]int{"ticker:tBTCUSD": 2, "trades:tBTCUSD": 9, "candles:trade:1m:tBTCUSD": 4, "book:tBTCUSD:R0": 0, "status:deriv:tBTCF0:USTF0": 4} {
				channelID++
				s := fixtureSubscription(t, k)
				s.Asset, s.Pairs = a, currency.Pairs{p}
				confirmChannel(t, ex.wsChannels, conn, channelID, s)
				got := make([]market, 0, records)
				for _, frame := range frames[k] {
					require.NoErrorf(t, ex.wsHandleChannelEvent(t.Context(), conn, channelID, frame), "wsHandleChannelEvent must not error for %s", frame)
					for _, relayed := range relayedPayloads(ex) {
						switch v := relayed.(type) {
						case *ticker.Price:
							got = append(got, market{v.AssetType, v.Pair})
						case []trade.Data:
							for i := range v {
								got = append(got, market{v[i].AssetType, v[i].CurrencyPair})
							}
						case kline.Item:
							got = append(got, market{v.Asset, v.Pair})
						case websocket.FundingData:
							got = append(got, market{v.AssetType, v.CurrencyPair})
						case *WebsocketDerivativeStatus:
							got = append(got, market{v.AssetType, v.Pair})
						default:
							assert.Failf(t, "wsHandleChannelEvent should relay only the channel's data", "%s relayed %T", k, relayed)
						}
					}
				}
				exp := market{a, p}
				if s.Channel == subscription.TickerChannel {
					exp.p = named
				}
				assert.Equalf(t, slices.Repeat([]market{exp}, records), got, "wsHandleChannelEvent should relay everything %s holds as the pair's, under its own asset", k)
			}
			_, err := ticker.GetTicker(ex.Name, p, a)
			assert.NoError(t, err, "wsHandleChannelEvent should store the pair's ticker under its own asset")
			book, err := ex.Websocket.Orderbook.GetOrderbook(p, a)
			require.NoError(t, err, "wsHandleChannelEvent must load the pair's book under its own asset, and match its checksums")
			assert.Equal(t, named, book.Pair, "wsHandleChannelEvent should load the pair's book under its configured pair")
		})
	}
}

func TestWebsocketHandleSharedChannels(t *testing.T) {
	t.Parallel()
	ex, conn := newChannelTestExchange(t)
	keys := []string{"ticker:tBTCUSD", "trades:tBTCUSD", "candles:trade:1m:tBTCUSD", "book:tBTCUSD:R0", "book:tETHUSD:P0"}
	shared := make(map[string]*subscription.Subscription)
	for _, k := range keys {
		s := subscribeFixtureChannel(t, ex, conn, k)
		s.QualifiedChannel = k
		shared[k] = s
	}
	ex.wsSharedChannels.set(shared)
	var relayed []any
	for _, k := range keys {
		for _, frame := range mustPublicFixture(t).frames[k] {
			// A book's recording ends with a checksum, which spot's and margin's must both match
			require.NoErrorf(t, ex.wsHandleData(t.Context(), conn, frame), "wsHandleData must not error for channel %s's frame %s", k, frame)
			relayed = append(relayed, relayedPayloads(ex)...)
		}
	}
	spotTicker, err := ticker.GetTicker(ex.Name, currency.NewBTCUSD(), asset.Spot)
	require.NoError(t, err, "GetTicker must not error for spot")
	marginTicker, err := ticker.GetTicker(ex.Name, currency.NewBTCUSD(), asset.Margin)
	require.NoError(t, err, "GetTicker must not error for margin")
	assert.Equal(t, "BTC-USD", spotTicker.Pair.String(), "a channel spot and margin share should store spot's ticker under spot's configured pair")
	assert.Equal(t, "BTC:USD", marginTicker.Pair.String(), "a channel spot and margin share should store margin's ticker under margin's configured pair")
	spotTicker.AssetType, spotTicker.Pair = asset.Margin, marginTicker.Pair
	assert.Equal(t, spotTicker, marginTicker, "a channel spot and margin share should store the rest of margin's ticker as spot's")

	for _, p := range []currency.Pair{currency.NewBTCUSD(), testETHUSD} {
		spotBook, err := ex.Websocket.Orderbook.GetOrderbook(p, asset.Spot)
		require.NoErrorf(t, err, "GetOrderbook must not error for spot's %s book", p)
		marginBook, err := ex.Websocket.Orderbook.GetOrderbook(p, asset.Margin)
		require.NoErrorf(t, err, "GetOrderbook must not error for margin's %s book", p)
		assert.Equal(t, p.Base.String()+"-"+p.Quote.String(), spotBook.Pair.String(), "a channel spot and margin share should load spot's book under spot's configured pair")
		assert.Equal(t, p.Base.String()+":"+p.Quote.String(), marginBook.Pair.String(), "a channel spot and margin share should load margin's book under margin's configured pair")
		assert.Equalf(t, spotBook.Bids, marginBook.Bids, "a channel spot and margin share should keep margin's %s bids as spot's", p)
		assert.Equalf(t, spotBook.Asks, marginBook.Asks, "a channel spot and margin share should keep margin's %s asks as spot's", p)
	}

	trades := map[asset.Item]int{}
	candles := map[asset.Item]int{}
	for _, p := range relayed {
		switch v := p.(type) {
		case []trade.Data:
			for i := range v {
				trades[v[i].AssetType]++
			}
		case kline.Item:
			candles[v.Asset] += len(v.Candles)
		}
	}
	assert.NotZero(t, trades[asset.Spot], "the shared channel's trades should be relayed for spot")
	assert.Equal(t, trades[asset.Spot], trades[asset.Margin], "the shared channel's trades should be relayed for margin as well as spot")
	assert.NotZero(t, candles[asset.Spot], "the shared channel's candles should be relayed for spot")
	assert.Equal(t, candles[asset.Spot], candles[asset.Margin], "the shared channel's candles should be relayed for margin as well as spot")

	for _, k := range []string{"ticker:tBTCUSD", "candles:trade:1m:tBTCUSD"} {
		t.Run(k+", spot's changed by its receiver", func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ex, conn := newChannelTestExchange(t)
				s := subscribeFixtureChannel(t, ex, conn, k)
				s.QualifiedChannel = k
				ex.wsSharedChannels.set(map[string]*subscription.Subscription{k: s})
				frame := mustPublicFixture(t).frames[k][0]
				assertRelaysUnshared(t, ex, func() error { return ex.wsHandleData(t.Context(), conn, frame) })
			})
		})
	}
}

func TestWebsocketHandleSharedChannelMarginJoins(t *testing.T) {
	// Not parallel, as other tests sharing the CPU could push it past its time limits
	ex, conn := newChannelTestExchange(t)
	s := subscribeFixtureChannel(t, ex, conn, "book:tBTCUSD:R0")
	channelID, ok := ex.wsChannels.idOf(conn, s)
	require.True(t, ok, "the book's channel must be confirmed")
	frame := func(data string) []byte { return []byte("[" + strconv.FormatUint(channelID, 10) + "," + data + "]") }
	require.NoError(t, ex.wsHandleData(t.Context(), conn, frame(`[[1,100,1],[2,101,-1]],1792128962861`)), "a snapshot must load")
	// Margin enables the pair once the channel has sent its snapshot
	s.QualifiedChannel = "book:tBTCUSD:R0"
	ex.wsSharedChannels.set(map[string]*subscription.Subscription{s.QualifiedChannel: s})
	err := ex.wsHandleData(t.Context(), conn, frame(`[3,99,1],1792128962862`))
	require.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "an update for a margin book without a snapshot must call for one")
	assert.ErrorIs(t, err, orderbook.ErrDepthNotFound, "an update for a margin book without a snapshot should report it missing")
	_, err = ex.Websocket.Orderbook.GetOrderbook(currency.NewBTCUSD(), asset.Spot)
	assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the spot book should await the snapshot margin's book needs")
	waitForRenewals(t, ex)

	require.NoError(t, ex.wsHandleData(t.Context(), conn, frame(`[[1,100,1],[2,101,-1]],1792128962863`)), "a fresh snapshot must load")
	err = ex.wsHandleData(t.Context(), conn, frame(`"cs",12345,1792128962864`))
	assert.ErrorIs(t, err, errChecksumMismatch, "a checksum neither book matches should error")
	_, err = ex.Websocket.Orderbook.GetOrderbook(currency.NewBTCUSD(), asset.Margin)
	assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "a checksum mismatch should invalidate margin's book too")
}

func TestWebsocketSharedBookToggle(t *testing.T) {
	// Not parallel, as other tests sharing the CPU could push it past its time limits
	ex, conn := newChannelTestExchange(t)
	s := subscribeFixtureChannel(t, ex, conn, "book:tBTCUSD:R0")
	// The request the test config's book subscription generates for the pair
	s.QualifiedChannel = `{"channel":"book","len":"100","prec":"R0","symbol":"tBTCUSD"}`
	channelID, ok := ex.wsChannels.idOf(conn, s)
	require.True(t, ok, "the book's channel must be confirmed")
	frame := func(data string) []byte { return []byte("[" + strconv.FormatUint(channelID, 10) + "," + data + "]") }
	share := func(shared bool) {
		t.Helper()
		if shared {
			require.NoError(t, ex.CurrencyPairs.EnablePair(asset.Margin, currency.NewBTCUSD()), "EnablePair must not error")
		} else {
			require.NoError(t, ex.CurrencyPairs.DisablePair(asset.Margin, currency.NewBTCUSD()), "DisablePair must not error")
		}
		_, err := ex.generateSubscriptions(t.Context())
		require.NoError(t, err, "generateSubscriptions must not error")
		require.Equal(t, shared, ex.wsSharedChannels.carriesMargin(s), "the book's channel must carry margin's data only while margin enables its pair")
	}

	share(true)
	require.NoError(t, ex.wsHandleData(t.Context(), conn, frame(`[[1,100,1],[2,101,-1]],1792128962861`)), "a snapshot must load both books")
	share(false)
	require.NoError(t, ex.wsHandleData(t.Context(), conn, frame(`[3,99,1],1792128962862`)), "an update must apply to spot's book while margin's is unshared")
	_, err := ex.Websocket.Orderbook.GetOrderbook(currency.NewBTCUSD(), asset.Margin)
	assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "a margin book its spot channel no longer updates should be invalidated")

	share(true)
	err = ex.wsHandleData(t.Context(), conn, frame(`[4,98,1],1792128962863`))
	assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "an update for a margin book left stale while unshared should call for a snapshot")
	_, err = ex.Websocket.Orderbook.GetOrderbook(currency.NewBTCUSD(), asset.Spot)
	assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the spot book should await the snapshot margin's stale book needs")
	// The test connection is not connected, so the renewal gives up
	waitForRenewals(t, ex)
	require.NoError(t, ex.wsHandleData(t.Context(), conn, frame(`[[1,100,1],[2,101,-1],[3,99,1],[4,98,1]],1792128962864`)), "a fresh snapshot must load both books")
	spotBook, err := ex.Websocket.Orderbook.GetOrderbook(currency.NewBTCUSD(), asset.Spot)
	require.NoError(t, err, "GetOrderbook must not error for spot")
	marginBook, err := ex.Websocket.Orderbook.GetOrderbook(currency.NewBTCUSD(), asset.Margin)
	require.NoError(t, err, "GetOrderbook must not error for margin")
	assert.Len(t, marginBook.Bids, 3, "a fresh snapshot should restore margin's book in full")
	assert.Equal(t, spotBook.Bids, marginBook.Bids, "a fresh snapshot should leave margin's book as spot's")
}

func TestWebsocketHandleSharedTickerRelayFull(t *testing.T) {
	t.Parallel()
	ex, conn := newChannelTestExchange(t)
	s := subscribeFixtureChannel(t, ex, conn, "ticker:tBTCUSD")
	s.QualifiedChannel = "ticker:tBTCUSD"
	ex.wsSharedChannels.set(map[string]*subscription.Subscription{s.QualifiedChannel: s})
	ex.Websocket.DataHandler = stream.NewRelay(1)
	require.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), "full"), "the relay must fill")
	assert.Error(t, ex.wsHandleData(t.Context(), conn, mustPublicFixture(t).frames["ticker:tBTCUSD"][0]), "a ticker the relay cannot take should error")
	_, err := ticker.GetTicker(ex.Name, currency.NewBTCUSD(), asset.Margin)
	assert.NoError(t, err, "margin's ticker should be stored though spot's relay failed")
}

func TestWebsocketHandleDerivativeStatus(t *testing.T) {
	t.Parallel()
	ex, conn := newChannelTestExchange(t)
	require.Empty(t, replayFixtureChannel(t, ex, conn, "status:deriv:tBTCF0:USTF0"), "the derivative status channel's frames must be handled without error")
	relayed := relayedPayloads(ex)
	require.Len(t, relayed, 4, "each status update must be relayed as funding data and as the pair's status")
	status := DerivativeStatusResponse{
		Time: types.Time(time.UnixMilli(1792362497000)), DerivativePrice: 81640.14553928, SpotPrice: 81592.5, InsuranceFundBalance: 61230742.63264047,
		NextFundingTime: types.Time(time.UnixMilli(1792368000000)), NextFundingAccrued: 0.0004144, NextFundingStep: 7436, CurrentFunding: 0.00003859,
		MarkPrice: 81589.7751, OpenInterest: 9268.67851682, ClampMinimum: 0.0005, ClampMaximum: 0.0025,
	}
	assert.Equal(t, websocket.FundingData{
		Timestamp: time.UnixMilli(1792362497000), CurrencyPair: testDerivativePair, AssetType: asset.USDTMarginedFutures, Exchange: ex.Name, Rate: 0.00003859,
	}, relayed[0], "a status update should relay the pair's current funding rate")
	assert.Equal(t, &WebsocketDerivativeStatus{Pair: testDerivativePair, AssetType: asset.USDTMarginedFutures, Status: status}, relayed[1], "a status update should relay the pair's status")

	s := fixtureSubscription(t, "status:deriv:tBTCF0:USTF0")
	frame := mustPublicFixture(t).frames["status:deriv:tBTCF0:USTF0"][0]
	require.NoError(t, ex.wsHandleDerivativeStatus(t.Context(), s, frame), "wsHandleDerivativeStatus must not error")
	assert.Equal(t, []any{
		websocket.FundingData{Timestamp: time.UnixMilli(1792362497000), CurrencyPair: testDerivativePair, AssetType: asset.USDTMarginedFutures, Exchange: ex.Name, Rate: 0.00003859},
		&WebsocketDerivativeStatus{Pair: testDerivativePair, AssetType: asset.USDTMarginedFutures, Status: status},
	}, relayedPayloads(ex), "wsHandleDerivativeStatus should relay the pair's funding rate, then its status")

	t.Run("a negative funding rate", func(t *testing.T) {
		t.Parallel()
		ex, _ := newChannelTestExchange(t)
		negative := bytes.Replace(frame, []byte(",0.00003859,"), []byte(",-0.00003859,"), 1)
		require.NoError(t, ex.wsHandleDerivativeStatus(t.Context(), s, negative), "wsHandleDerivativeStatus must not error for a negative funding rate")
		paid := status
		paid.CurrentFunding = -0.00003859
		assert.Equal(t, []any{
			websocket.FundingData{Timestamp: time.UnixMilli(1792362497000), CurrencyPair: testDerivativePair, AssetType: asset.USDTMarginedFutures, Exchange: ex.Name, Rate: -0.00003859},
			&WebsocketDerivativeStatus{Pair: testDerivativePair, AssetType: asset.USDTMarginedFutures, Status: paid},
		}, relayedPayloads(ex), "wsHandleDerivativeStatus should relay a negative funding rate as one, then its status")
	})
	t.Run("a status that is not an array", func(t *testing.T) {
		t.Parallel()
		ex, _ := newChannelTestExchange(t)
		assert.ErrorIs(t, ex.wsHandleDerivativeStatus(t.Context(), s, []byte(`[133706,{},1792362499497]`)), json.ErrTupleNotArray, "wsHandleDerivativeStatus should refuse a status that is not an array")
		assert.Empty(t, relayedPayloads(ex), "wsHandleDerivativeStatus should relay nothing of a status it refuses")
	})
	t.Run("a relay that fills", func(t *testing.T) {
		t.Parallel()
		ex, _ := newChannelTestExchange(t)
		errFull := fillRelay(t, ex)
		err := ex.wsHandleDerivativeStatus(t.Context(), s, frame)
		require.ErrorIs(t, err, errFull, "wsHandleDerivativeStatus must report a funding rate it cannot relay")
		assert.ErrorContains(t, err, "websocket.FundingData", "wsHandleDerivativeStatus should report which it cannot relay")
		assert.NotContains(t, err.Error(), "bitfinex.WebsocketDerivativeStatus", "wsHandleDerivativeStatus should report only the funding rate it cannot relay")
		assert.Equal(t, []any{"full"}, relayedPayloads(ex), "wsHandleDerivativeStatus should relay nothing to a full relay")
		err = ex.wsHandleDerivativeStatus(t.Context(), s, frame)
		assert.ErrorIs(t, err, errFull, "wsHandleDerivativeStatus should report a status it cannot relay")
		assert.ErrorContains(t, err, "bitfinex.WebsocketDerivativeStatus", "wsHandleDerivativeStatus should relay the funding rate before a status it cannot relay")
	})
}

func TestWebsocketFrameData(t *testing.T) {
	t.Parallel()
	for frame, exp := range map[string]string{
		`[1,[2,3],4]`:     `[2,3],4]`,
		`[1, "hb",4]`:     `"hb",4]`,
		"[1,\t\r\n[2]]":   `[2]]`,
		`[1]`:             ``,
		`[17082,[[1]],1]`: `[[1]],1]`,
	} {
		t.Run(frame, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, string(wsFrameData([]byte(frame))), "wsFrameData should return %s from its data on", frame)
		})
	}
}

func TestIsSnapshot(t *testing.T) {
	t.Parallel()
	for data, exp := range map[string]bool{`[[1,2]]`: true, `[ ]`: true, `[ [1]]`: true, "[\t\r\n[1]]": true, `[1,2]`: false, `"hb"`: false, `"[]"`: false, ``: false, `[`: false} {
		t.Run(subtestName(data), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, isSnapshot([]byte(data)), "isSnapshot should report %s correctly", data)
		})
	}
}

func TestWebsocketHandleTicker(t *testing.T) {
	t.Parallel()
	ex, conn := newChannelTestExchange(t)
	require.Empty(t, replayFixtureChannel(t, ex, conn, "ticker:tBTCUSD"), "the trading pair ticker's frames must be handled without error")
	got, err := ticker.GetTicker(ex.Name, currency.NewBTCUSD(), asset.Spot)
	require.NoError(t, err, "GetTicker must not error")
	assert.Equal(t, ticker.Price{
		Last: 82187, High: 82641, Low: 79821, Bid: 82191, BidSize: 2.40768183, Ask: 82200, AskSize: 1.29977942, BaseVolume: 530.82146983,
		Open24Hour: 82187 - 1103, PercentChange24Hour: 1.360318, Pair: currency.NewPairWithDelimiter("BTC", "USD", "-"), ExchangeName: ex.Name, AssetType: asset.Spot,
		LastUpdated: time.UnixMilli(1792128960280),
	}, *got, "the stored ticker should be the last update, as of the time Bitfinex sent it")
	relayed := relayedPayloads(ex)
	require.Len(t, relayed, 2, "each ticker update must be relayed")
	assert.IsType(t, &ticker.Price{}, relayed[1], "a ticker update should be relayed as a ticker price")

	require.Empty(t, replayFixtureChannel(t, ex, conn, "ticker:fUSD"), "the funding currency ticker's frames must be handled without error")
	got, err = ticker.GetTicker(ex.Name, testFundingUSD, asset.MarginFunding)
	require.NoError(t, err, "GetTicker must not error for the funding currency")
	funding := func(name string) *ticker.Price {
		return &ticker.Price{
			Last: 0.00013466, High: 0.0002, Low: 0.000001, Bid: 0.0001712, BidSize: 17680416.90222361, Ask: 0.0001292255, AskSize: 73981.58877564,
			BaseVolume: 96352522.29982284, Pair: currency.NewPairWithDelimiter("USD", "", "-"), ExchangeName: name, AssetType: asset.MarginFunding, LastUpdated: time.UnixMilli(1792128955839),
			FlashReturnRate: 0.0003007013698630137, BidPeriod: 120, AskPeriod: 2, FlashReturnRateAmount: 220889680.31768298,
			Open24Hour: 0.00019999999999999998, PercentChange24Hour: -32.67,
		}
	}
	assert.Equal(t, funding(ex.Name), got, "the stored funding ticker should hold its flash return rate and periods, its best bid rate above its best offer's")

	// first is the ticker the first event recorded for the trading pair holds, its pair written with the asset's delimiter
	first := func(name string, a asset.Item, delimiter string) *ticker.Price {
		return &ticker.Price{
			Last: 82192, High: 82641, Low: 79821, Bid: 82191, BidSize: 2.9326838, Ask: 82200, AskSize: 1.3811192, BaseVolume: 530.82146983,
			Open24Hour: 82192 - 1108, PercentChange24Hour: 1.366484, Pair: currency.NewPairWithDelimiter("BTC", "USD", delimiter), ExchangeName: name, AssetType: a,
			LastUpdated: time.UnixMilli(1792128955839),
		}
	}
	t.Run("wsHandleTicker", func(t *testing.T) {
		t.Parallel()
		ex, _ := newChannelTestExchange(t)
		frames := mustPublicFixture(t).frames
		require.NoError(t, ex.wsHandleTicker(t.Context(), fixtureSubscription(t, "ticker:tBTCUSD"), frames["ticker:tBTCUSD"][0]), "wsHandleTicker must not error for a trading pair's ticker")
		got, err := ticker.GetTicker(ex.Name, currency.NewBTCUSD(), asset.Spot)
		require.NoError(t, err, "GetTicker must not error")
		assert.Equal(t, first(ex.Name, asset.Spot, "-"), got, "wsHandleTicker should store the trading pair's ticker as of the time Bitfinex sent it")
		require.NoError(t, ex.wsHandleTicker(t.Context(), fixtureSubscription(t, "ticker:fUSD"), frames["ticker:fUSD"][0]), "wsHandleTicker must not error for a funding currency's ticker")
		got, err = ticker.GetTicker(ex.Name, testFundingUSD, asset.MarginFunding)
		require.NoError(t, err, "GetTicker must not error for the funding currency")
		assert.Equal(t, funding(ex.Name), got, "wsHandleTicker should store the funding currency's ticker as of the time Bitfinex sent it")
		assert.Len(t, relayedPayloads(ex), 2, "wsHandleTicker should relay each ticker it stores")
		// The cases share ex, so each also checks that a call keeps nothing from the other
		for key, frame := range map[string]string{"ticker:tBTCUSD": `[27793,{},1792128955839]`, "ticker:fUSD": `[47414,{},1792128955839]`} {
			t.Run(key, func(t *testing.T) {
				assert.ErrorIsf(t, ex.wsHandleTicker(t.Context(), fixtureSubscription(t, key), []byte(frame)), json.ErrTupleNotArray, "wsHandleTicker should refuse channel %s's ticker that is not an array", key)
			})
		}
		t.Run("another funding currency's ticker", func(t *testing.T) {
			t.Parallel()
			other, _ := newChannelTestExchange(t)
			s, exp := fixtureSubscription(t, "ticker:fUSD"), funding(other.Name)
			s.Pairs, exp.Pair = currency.Pairs{testFundingBTC}, currency.NewPairWithDelimiter("BTC", "", "-")
			require.NoError(t, other.wsHandleTicker(t.Context(), s, frames["ticker:fUSD"][0]), "wsHandleTicker must not error for another funding currency's ticker")
			assert.Equal(t, []any{exp}, relayedPayloads(other), "wsHandleTicker should relay a funding currency's ticker under its own pair")
		})
		t.Run("a ticker it cannot relay", func(t *testing.T) {
			t.Parallel()
			errFull := fillRelay(t, ex)
			assert.ErrorIs(t, ex.wsHandleTicker(t.Context(), fixtureSubscription(t, "ticker:fUSD"), frames["ticker:fUSD"][0]), errFull, "wsHandleTicker should report a ticker it cannot relay")
		})
	})
	t.Run("a ticker margin shares", func(t *testing.T) {
		t.Parallel()
		ex, _ := newChannelTestExchange(t)
		s := fixtureSubscription(t, "ticker:tBTCUSD")
		s.QualifiedChannel = "ticker:tBTCUSD"
		ex.wsSharedChannels.set(map[string]*subscription.Subscription{s.QualifiedChannel: s})
		frame := mustPublicFixture(t).frames["ticker:tBTCUSD"][0]
		require.NoError(t, ex.wsHandleTicker(t.Context(), s, frame), "wsHandleTicker must not error for a ticker margin shares")
		spot, margin := first(ex.Name, asset.Spot, "-"), first(ex.Name, asset.Margin, ":")
		for _, exp := range []*ticker.Price{spot, margin} {
			got, err := ticker.GetTicker(ex.Name, currency.NewBTCUSD(), exp.AssetType)
			require.NoErrorf(t, err, "GetTicker must not error for %s", exp.AssetType)
			assert.Equalf(t, exp, got, "wsHandleTicker should store the ticker for %s when margin shares the channel", exp.AssetType)
		}
		assert.Equal(t, []any{spot, margin}, relayedPayloads(ex), "wsHandleTicker should relay the ticker for spot and for margin")
		// Serial, as the next case replaces the relay this one reads
		t.Run("without its time", func(t *testing.T) {
			require.NoError(t, ex.wsHandleTicker(t.Context(), s, bytes.Replace(frame, []byte(",1792128955839]"), []byte("]"), 1)), "wsHandleTicker must not error for a ticker without its time")
			got, err := ticker.GetTicker(ex.Name, currency.NewBTCUSD(), asset.Spot)
			require.NoError(t, err, "GetTicker must not error for spot")
			spot.LastUpdated, margin.LastUpdated = got.LastUpdated, got.LastUpdated
			assert.Equal(t, []any{spot, margin}, relayedPayloads(ex), "wsHandleTicker should give spot's and margin's tickers one time when Bitfinex sends none")
		})
		t.Run("and it cannot relay", func(t *testing.T) {
			t.Parallel()
			testSharedUnrelayed(t, ex, func(ctx context.Context) error { return ex.wsHandleTicker(ctx, s, frame) })
		})
	})
}

// testSharedUnrelayed checks that handling a frame that spot and margin share reports each of their payloads the exchange
// cannot relay
func testSharedUnrelayed(t *testing.T, ex *Exchange, handle func(ctx context.Context) error) {
	t.Helper()
	errFull := fillRelay(t, ex)
	full := ex.Websocket.DataHandler
	// The cases share the exchange's relay, so they run serially
	for _, tc := range []struct {
		name         string
		spot, margin *stream.Relay
		unrelayed    int
	}{
		{name: "either", spot: full, margin: full, unrelayed: 2},
		{name: "margin's", spot: stream.NewRelay(1), margin: full, unrelayed: 1},
		{name: "spot's", spot: full, margin: stream.NewRelay(1), unrelayed: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// Relaying spot's reads a value from the context, whose hook then puts margin's relay in place of spot's. The
			// exchange's pointer to its relay stays the same, as Go may read that for both before it relays either
			relay := *tc.spot
			ex.Websocket.DataHandler = &relay
			err := handle(&hookedContext{Context: t.Context(), hook: func() { relay = *tc.margin }})
			require.ErrorIs(t, err, errFull, "the handler must report what it cannot relay")
			assert.Equal(t, tc.unrelayed, strings.Count(err.Error(), errFull.Error()), "the handler should report each payload it cannot relay")
			assert.Len(t, tc.spot.C, 1, "spot's relay should hold only what it had room for")
			assert.Len(t, tc.margin.C, 1, "margin's relay should hold only what it had room for")
		})
	}
}

func TestWebsocketStoreTicker(t *testing.T) {
	t.Parallel()
	ex, _ := newChannelTestExchange(t)
	price := &ticker.Price{Last: 100, Bid: 99, Ask: 101, Pair: currency.NewBTCUSD(), ExchangeName: ex.Name, AssetType: asset.Spot, LastUpdated: time.UnixMilli(1792128955839)}
	first, exp := *price, *price
	exp.Pair = currency.NewPairWithDelimiter("BTC", "USD", "-")
	require.NoError(t, ex.wsStoreTicker(t.Context(), &first), "wsStoreTicker must not error")
	assert.Equal(t, []any{&exp}, relayedPayloads(ex), "wsStoreTicker should relay the ticker as it was but for its pair, as configured")
	got, err := ticker.GetTicker(ex.Name, currency.NewBTCUSD(), asset.Spot)
	require.NoError(t, err, "GetTicker must not error")
	assert.Equal(t, &exp, got, "wsStoreTicker should store the ticker as it was but for its pair, as configured")

	locked := *price
	locked.Bid, locked.Ask = 100, 100
	assert.ErrorIs(t, ex.wsStoreTicker(t.Context(), &locked), ticker.ErrBidEqualsAsk, "wsStoreTicker should refuse a ticker the store refuses")
	assert.Empty(t, relayedPayloads(ex), "wsStoreTicker should not relay a ticker it could not store")

	errFull := fillRelay(t, ex)
	later := *price
	later.Last = 100.5
	assert.ErrorIs(t, ex.wsStoreTicker(t.Context(), &later), errFull, "wsStoreTicker should report a ticker it cannot relay")
	got, err = ticker.GetTicker(ex.Name, currency.NewBTCUSD(), asset.Spot)
	require.NoError(t, err, "GetTicker must not error")
	assert.Equal(t, 100.5, got.Last, "wsStoreTicker should store a ticker before relaying it")

	for a, tc := range testConfiguredPairs {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			ex, _ := newChannelTestExchange(t)
			require.NoError(t, ex.CurrencyPairs.StoreFormat(asset.Spot, &currency.PairFormat{Delimiter: "/"}, true), "StoreFormat must set the spot format")
			stored := *price
			stored.Pair, stored.ExchangeName, stored.AssetType = tc.p, ex.Name, a
			exp := stored
			exp.Pair = tc.exp
			require.NoError(t, ex.wsStoreTicker(t.Context(), &stored), "wsStoreTicker must not error")
			assert.Equal(t, []any{&exp}, relayedPayloads(ex), "wsStoreTicker should relay the ticker as it was but for its pair, as configured")
			got, err := ticker.GetTicker(ex.Name, tc.p, a)
			require.NoError(t, err, "GetTicker must not error")
			assert.Equal(t, &exp, got, "wsStoreTicker should store the ticker as it was but for its pair, as configured")
		})
	}
	t.Run("a missing pair store", func(t *testing.T) {
		t.Parallel()
		ex, _ := newChannelTestExchange(t)
		ex.CurrencyPairs.Delete(asset.Spot)
		unnamed := *price
		unnamed.ExchangeName = ex.Name
		exp := unnamed
		assert.ErrorIs(t, ex.wsStoreTicker(t.Context(), &unnamed), currency.ErrAssetNotFound, "wsStoreTicker should report a missing pair store")
		assert.Empty(t, relayedPayloads(ex), "wsStoreTicker should not relay a ticker whose pair it cannot write")
		_, err := ticker.GetTicker(ex.Name, currency.NewBTCUSD(), asset.Spot)
		assert.ErrorIs(t, err, ticker.ErrTickerNotFound, "wsStoreTicker should not store a ticker whose pair it cannot write")
		assert.Equal(t, exp, unnamed, "wsStoreTicker should leave a ticker whose pair it cannot write as it was")
	})
}

func TestWebsocketHandleTrades(t *testing.T) {
	t.Parallel()
	ex, conn := newChannelTestExchange(t)
	require.Empty(t, replayFixtureChannel(t, ex, conn, "trades:tBTCUSD"), "the trading pair trades' frames must be handled without error")
	relayed := relayedPayloads(ex)
	require.Len(t, relayed, 5, "the snapshot and each trade executed must be relayed, and execution updates not")
	snapshot, ok := relayed[0].([]trade.Data)
	require.True(t, ok, "the snapshot must be relayed as trades")
	require.Len(t, snapshot, 5, "every trade of the snapshot must be relayed")
	assert.Equal(t, trade.Data{
		Exchange: ex.Name, TID: "1994606740", CurrencyPair: currency.NewBTCUSD(), AssetType: asset.Spot, Side: order.Buy, Price: 82200, Amount: 0.00014877,
		Timestamp: time.UnixMilli(1792128951519),
	}, snapshot[3], "a snapshot trade with a positive amount should be a buy")
	executed, ok := relayed[2].([]trade.Data)
	require.True(t, ok, "a trade executed must be relayed as trades")
	assert.Equal(t, []trade.Data{{
		Exchange: ex.Name, TID: "1994606752", CurrencyPair: currency.NewBTCUSD(), AssetType: asset.Spot, Side: order.Buy, Price: 82200, Amount: 0.00081636,
		Timestamp: time.UnixMilli(1792128966407),
	}}, executed, "a trade executed should be relayed as it executed")

	require.Empty(t, replayFixtureChannel(t, ex, conn, "trades:fUSD"), "the funding currency trades' frames must be handled without error")
	relayed = relayedPayloads(ex)
	require.Len(t, relayed, 2, "the funding snapshot and its trade executed must be relayed")
	snapshot, ok = relayed[0].([]trade.Data)
	require.True(t, ok, "the funding snapshot must be relayed as trades")
	require.Len(t, snapshot, 5, "every funding trade of the snapshot must be relayed")
	assert.Equal(t, trade.Data{
		Exchange: ex.Name, TID: "434121307", CurrencyPair: testFundingUSD, AssetType: asset.MarginFunding, Side: order.Buy, Price: 0.00013466, Amount: 500,
		Timestamp: time.UnixMilli(1792128672000),
	}, snapshot[1], "a funding trade should be priced at its rate, funding taken, a negative amount, buying")
	assert.Equal(t, []trade.Data{{
		Exchange: ex.Name, TID: "434121334", CurrencyPair: testFundingUSD, AssetType: asset.MarginFunding, Side: order.Sell, Price: 0.00012194, Amount: 169.74,
		Timestamp: time.UnixMilli(1792129281000),
	}}, relayed[1], "a funding trade executed should be relayed as it executed, funding provided selling")

	quiet, quietConn := newChannelTestExchange(t)
	quiet.Features.Enabled.TradeFeed = false
	require.Empty(t, replayFixtureChannel(t, quiet, quietConn, "trades:tBTCUSD"), "trades must be handled without error with the trade feed off")
	assert.Empty(t, relayedPayloads(quiet), "trades should not be relayed with the trade feed off")
}

func TestWebsocketHandleTradesSnapshot(t *testing.T) {
	t.Parallel()
	ex, _ := newChannelTestExchange(t)
	frames := mustPublicFixture(t).frames
	spot, funding := fixtureSubscription(t, "trades:tBTCUSD"), fixtureSubscription(t, "trades:fUSD")
	snapshot := frames["trades:tBTCUSD"][0]
	require.NoError(t, ex.wsHandleTradesSnapshot(spot, wsFrameData(snapshot), snapshot), "wsHandleTradesSnapshot must not error for a trading pair's snapshot")
	relayed := relayedPayloads(ex)
	require.Len(t, relayed, 1, "wsHandleTradesSnapshot must relay the snapshot")
	trades, ok := relayed[0].([]trade.Data)
	require.True(t, ok, "wsHandleTradesSnapshot must relay the snapshot as trades")
	require.Len(t, trades, 5, "wsHandleTradesSnapshot must relay every trade of the snapshot")
	assert.Equal(t, trade.Data{
		Exchange: ex.Name, TID: "1994606745", CurrencyPair: currency.NewBTCUSD(), AssetType: asset.Spot, Side: order.Sell, Price: 82187, Amount: 0.00042782,
		Timestamp: time.UnixMilli(1792128952874),
	}, trades[0], "wsHandleTradesSnapshot should relay a trade with a negative amount as a sell")
	assert.Equal(t, trade.Data{
		Exchange: ex.Name, TID: "1994606739", CurrencyPair: currency.NewBTCUSD(), AssetType: asset.Spot, Side: order.Buy, Price: 82200, Amount: 0.00141739,
		Timestamp: time.UnixMilli(1792128951352),
	}, trades[4], "wsHandleTradesSnapshot should relay a trade with a positive amount as a buy")

	fundingSnapshot := frames["trades:fUSD"][0]
	// The cases share ex and funding in order, so each also checks that a call keeps nothing from the last
	for _, p := range []currency.Pair{testFundingBTC, testFundingUSD} {
		t.Run("funding in "+p.Base.String(), func(t *testing.T) {
			funding.Pairs = currency.Pairs{p}
			require.NoError(t, ex.wsHandleTradesSnapshot(funding, wsFrameData(fundingSnapshot), fundingSnapshot), "wsHandleTradesSnapshot must not error for a funding currency's snapshot")
			relayed := relayedPayloads(ex)
			require.Len(t, relayed, 1, "wsHandleTradesSnapshot must relay the funding snapshot")
			trades, ok := relayed[0].([]trade.Data)
			require.True(t, ok, "wsHandleTradesSnapshot must relay the funding snapshot as trades")
			require.Len(t, trades, 5, "wsHandleTradesSnapshot must relay every funding trade of the snapshot")
			assert.Equal(t, trade.Data{
				Exchange: ex.Name, TID: "434121332", CurrencyPair: p, AssetType: asset.MarginFunding, Side: order.Sell, Price: 0.000125, Amount: 664.77,
				Timestamp: time.UnixMilli(1792129001000),
			}, trades[0], "wsHandleTradesSnapshot should relay funding provided, a positive amount, as a sell at its rate")
			assert.Equal(t, trade.Data{
				Exchange: ex.Name, TID: "434121309", CurrencyPair: p, AssetType: asset.MarginFunding, Side: order.Buy, Price: 0.00013698, Amount: 225.9368793,
				Timestamp: time.UnixMilli(1792128672000),
			}, trades[4], "wsHandleTradesSnapshot should relay funding taken, a negative amount, as a buy at its rate")
		})
	}

	// The cases share ex in order, and wsHandleTradesSnapshot is called again after them
	for _, tc := range []struct {
		name  string
		s     *subscription.Subscription
		frame string
		err   error
	}{
		{name: "a trade rather than a snapshot", s: spot, frame: `[20,[1994606751,1792128966407,0.00022,82200],1792128966409]`, err: errWebsocketMalformedFrame},
		{name: "a trading pair's trade whose amount is not a number", s: spot, frame: `[20,[[1994606745,1792128952874,"x",82187]],1792128966409]`, err: json.ErrTupleElementType},
		{name: "a funding trade whose amount is not a number", s: funding, frame: `[73873,[[434121332,1792129001000,"x",0.000125,2]],1792129172479]`, err: json.ErrTupleElementType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.ErrorIsf(t, ex.wsHandleTradesSnapshot(tc.s, wsFrameData([]byte(tc.frame)), []byte(tc.frame)), tc.err, "wsHandleTradesSnapshot should refuse %s", tc.name)
		})
	}

	testTradesUnrelayed(t, ex, func(funded bool) error {
		if funded {
			return ex.wsHandleTradesSnapshot(funding, wsFrameData(fundingSnapshot), fundingSnapshot)
		}
		return ex.wsHandleTradesSnapshot(spot, wsFrameData(snapshot), snapshot)
	})

	ex.Features.Enabled.TradeFeed = false
	require.NoError(t, ex.wsHandleTradesSnapshot(spot, wsFrameData(snapshot), snapshot), "wsHandleTradesSnapshot must not error with the trade feed off")
	assert.Empty(t, relayedPayloads(ex), "wsHandleTradesSnapshot should relay nothing with the trade feed off")
	t.Run("trades to save with the trade feed off", func(t *testing.T) {
		t.Parallel()
		ex.SetSaveTradeDataStatus(true)
		single := []byte(`[20,[1994606751,1792128966407,0.00022,82200],1792128966409]`)
		assert.ErrorIs(t, ex.wsHandleTradesSnapshot(spot, wsFrameData(single), single), errWebsocketMalformedFrame, "wsHandleTradesSnapshot should read trades to save with the trade feed off")
	})
	testTradesUnsaved(t, `[20,[[1,1678987199446,0,82200]],1678987199446]`, `[73873,[[2,1678987199446,0,0.0002,30]],1678987199446]`, func(ex *Exchange, s *subscription.Subscription, frame []byte) error {
		return ex.wsHandleTradesSnapshot(s, wsFrameData(frame), frame)
	})
}

// testTradesUnrelayed checks that handling trades, a trading pair's and a funding currency's, reports a trade feed that
// cannot take them, leaving the feed as it was
func testTradesUnrelayed(t *testing.T, ex *Exchange, handle func(funded bool) error) {
	t.Helper()
	full := stream.NewRelay(1)
	require.NoError(t, full.Send(t.Context(), "full"), "the trade feed's relay must fill")
	ex.Websocket.Trade.Setup(true, full)
	// The cases share the feed, so they run serially
	for name, funded := range map[string]bool{"a trading pair's trades": false, "a funding currency's trades": true} {
		t.Run(name+" the feed cannot take", func(t *testing.T) {
			assert.ErrorContainsf(t, handle(funded), "[]trade.Data", "%s the feed cannot take should be reported", name)
		})
	}
	ex.Websocket.Trade.Setup(true, ex.Websocket.DataHandler)
}

// testTradesUnsaved checks that handling a frame of a trade with an amount of 0, a trading pair's and a funding
// currency's, reports the save buffer's refusal while trades are saved, relayed or not, and nothing while they are only
// relayed
func testTradesUnsaved(t *testing.T, spot, funding string, handle func(ex *Exchange, s *subscription.Subscription, frame []byte) error) {
	t.Helper()
	for name, tc := range map[string]struct {
		save, relay bool
	}{
		"saving":              {save: true},
		"saving and relaying": {save: true, relay: true},
		"relaying":            {relay: true},
	} {
		for channel, frame := range map[string]string{"trades:tBTCUSD": spot, "trades:fUSD": funding} {
			t.Run(name+", a trade on "+channel+" that cannot be saved", func(t *testing.T) {
				t.Parallel()
				ex, _ := newChannelTestExchange(t)
				ex.SetSaveTradeDataStatus(tc.save)
				ex.SetTradeFeedStatus(tc.relay)
				err := handle(ex, fixtureSubscription(t, channel), []byte(frame))
				if !tc.save {
					assert.NoError(t, err, "a trade should be left out of the save buffer while trades are not saved")
					return
				}
				assert.ErrorContains(t, err, "received invalid trade data", "a trade the save buffer refuses should be reported")
			})
		}
	}
}

func TestWebsocketHandleTradeExecuted(t *testing.T) {
	t.Parallel()
	ex, _ := newChannelTestExchange(t)
	spot, funding := fixtureSubscription(t, "trades:tBTCUSD"), fixtureSubscription(t, "trades:fUSD")
	executed := mustPublicFixture(t).frames["trades:tBTCUSD"][1]
	notArray := bytes.Replace(executed, []byte(`[1994606751,1792128966407,0.00022,82200]`), []byte(`{}`), 1)
	require.NoError(t, ex.wsHandleTradeExecuted(spot, executed), "wsHandleTradeExecuted must not error for a trading pair's trade")
	assert.Equal(t, []any{[]trade.Data{{
		Exchange: ex.Name, TID: "1994606751", CurrencyPair: currency.NewBTCUSD(), AssetType: asset.Spot, Side: order.Buy, Price: 82200, Amount: 0.00022,
		Timestamp: time.UnixMilli(1792128966407),
	}}}, relayedPayloads(ex), "wsHandleTradeExecuted should relay a trade with a positive amount as a buy")
	// The cases share ex and funding in order, so each also checks that a call keeps nothing from the last
	for _, p := range []currency.Pair{testFundingBTC, testFundingUSD} {
		t.Run("funding in "+p.Base.String(), func(t *testing.T) {
			funding.Pairs = currency.Pairs{p}
			require.NoError(t, ex.wsHandleTradeExecuted(funding, []byte(`[73873,"fte",[434121334,1792129281000,169.74,0.00012194,2],1792129281509]`)), "wsHandleTradeExecuted must not error for a funding trade")
			assert.Equal(t, []any{[]trade.Data{{
				Exchange: ex.Name, TID: "434121334", CurrencyPair: p, AssetType: asset.MarginFunding, Side: order.Sell, Price: 0.00012194, Amount: 169.74,
				Timestamp: time.UnixMilli(1792129281000),
			}}}, relayedPayloads(ex), "wsHandleTradeExecuted should relay funding provided, a positive amount, as a sell at its rate")
		})
	}

	// The cases share ex in order, and wsHandleTradeExecuted is called again after them
	for _, tc := range []struct {
		name  string
		s     *subscription.Subscription
		frame string
		err   error
	}{
		{name: "a trade on a ticker channel", s: fixtureSubscription(t, "ticker:tBTCUSD"), frame: string(executed), err: errWebsocketMalformedFrame},
		{name: "a trading pair's trade that is not an array", s: spot, frame: string(notArray), err: json.ErrTupleNotArray},
		{name: "a funding trade that is not an array", s: funding, frame: `[73873,"fte",{},1792129281509]`, err: json.ErrTupleNotArray},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.ErrorIsf(t, ex.wsHandleTradeExecuted(tc.s, []byte(tc.frame)), tc.err, "wsHandleTradeExecuted should refuse %s", tc.name)
		})
	}

	testTradesUnrelayed(t, ex, func(funded bool) error {
		if funded {
			return ex.wsHandleTradeExecuted(funding, []byte(`[73873,"fte",[434121334,1792129281000,169.74,0.00012194,2],1792129281509]`))
		}
		return ex.wsHandleTradeExecuted(spot, executed)
	})

	ex.Features.Enabled.TradeFeed = false
	require.NoError(t, ex.wsHandleTradeExecuted(spot, executed), "wsHandleTradeExecuted must not error with the trade feed off")
	assert.Empty(t, relayedPayloads(ex), "wsHandleTradeExecuted should relay nothing with the trade feed off")
	t.Run("a trade to save with the trade feed off", func(t *testing.T) {
		t.Parallel()
		ex.SetSaveTradeDataStatus(true)
		assert.ErrorIs(t, ex.wsHandleTradeExecuted(spot, notArray), json.ErrTupleNotArray, "wsHandleTradeExecuted should read trades to save with the trade feed off")
	})
	testTradesUnsaved(t, string(bytes.Replace(executed, []byte(`0.00022`), []byte(`0`), 1)), `[73873,"fte",[2,1678987199446,0,0.0002,30],1678987199446]`, (*Exchange).wsHandleTradeExecuted)
}

func TestWebsocketSharedTrades(t *testing.T) {
	t.Parallel()
	ex, _ := newChannelTestExchange(t)
	s := fixtureSubscription(t, "trades:tBTCUSD")
	s.QualifiedChannel = "trades:tBTCUSD"
	newTrades := func(a asset.Item) []trade.Data {
		return []trade.Data{
			{Exchange: ex.Name, TID: "1", CurrencyPair: currency.NewBTCUSD(), AssetType: a, Side: order.Buy, Price: 100, Amount: 0.5, Timestamp: time.UnixMilli(1792128951519)},
			{Exchange: ex.Name, TID: "2", CurrencyPair: currency.NewBTCUSD(), AssetType: a, Side: order.Sell, Price: 101, Amount: 0.25, Timestamp: time.UnixMilli(1792128951520)},
		}
	}
	assert.Equal(t, newTrades(asset.Spot), ex.wsSharedTrades(s, newTrades(asset.Spot)), "wsSharedTrades should return only the channel's trades when it does not carry margin's data")
	ex.wsSharedChannels.set(map[string]*subscription.Subscription{s.QualifiedChannel: s})
	assert.Equal(t, slices.Concat(newTrades(asset.Spot), newTrades(asset.Margin)), ex.wsSharedTrades(s, newTrades(asset.Spot)), "wsSharedTrades should repeat the trades for margin when the channel carries its data too")
}

func TestTradeData(t *testing.T) { //nolint:tparallel // The cases share e, so they run serially
	t.Parallel()
	// The cases share e, so each also checks that a call keeps nothing from the other
	for amount, side := range map[float64]order.Side{0.00022: order.Buy, -0.00042782: order.Sell} {
		t.Run(strconv.FormatFloat(amount, 'f', -1, 64), func(t *testing.T) {
			got := e.tradeData(currency.NewBTCUSD(), asset.Spot, &PublicTradeResponse{ID: 1, Time: types.Time(time.UnixMilli(1792128966407)), Amount: amount, Price: 82200})
			assert.Equalf(t, trade.Data{
				Exchange: e.Name, TID: "1", CurrencyPair: currency.NewBTCUSD(), AssetType: asset.Spot, Side: side, Price: 82200, Amount: math.Abs(amount),
				Timestamp: time.UnixMilli(1792128966407),
			}, got, "tradeData should record trade %v by its sign, buying positive and selling negative", amount)
		})
	}
}

func TestFundingTradeData(t *testing.T) { //nolint:tparallel // The cases share e, so they run serially
	t.Parallel()
	// The cases share e, so each also checks that a call keeps nothing from the other
	for amount, side := range map[float64]order.Side{-500: order.Buy, 169.74: order.Sell} {
		t.Run(strconv.FormatFloat(amount, 'f', -1, 64), func(t *testing.T) {
			got := e.fundingTradeData(testFundingUSD, asset.MarginFunding, &PublicFundingTradeResponse{ID: 1, Time: types.Time(time.UnixMilli(1792128672000)), Amount: amount, Rate: 0.00013466, Period: 2})
			assert.Equalf(t, trade.Data{
				Exchange: e.Name, TID: "1", CurrencyPair: testFundingUSD, AssetType: asset.MarginFunding, Side: side, Price: 0.00013466, Amount: math.Abs(amount),
				Timestamp: time.UnixMilli(1792128672000),
			}, got, "fundingTradeData should price funding trade %v at its rate, funding taken buying the book's offers and funding provided selling", amount)
		})
	}
}

func TestWebsocketHandleCandles(t *testing.T) {
	t.Parallel()
	ex, conn := newChannelTestExchange(t)
	snapshotCandles := []kline.Candle{
		{Time: time.UnixMilli(1792128780000), Open: 82267, Close: 82220, High: 82271, Low: 82203, Volume: 0.03861858},
		{Time: time.UnixMilli(1792128840000), Open: 82212, Close: 82217, High: 82217, Low: 82190, Volume: 0.02480366},
		{Time: time.UnixMilli(1792128900000), Open: 82206, Close: 82187, High: 82210, Low: 82186, Volume: 0.01000381},
	}
	updateCandles := []kline.Candle{{Time: time.UnixMilli(1792128960000), Open: 82200, Close: 82202, High: 82202, Low: 82200, Volume: 0.00170513}}
	spotItem := func(candles []kline.Candle) kline.Item {
		return kline.Item{Exchange: ex.Name, Pair: currency.NewBTCUSD(), Asset: asset.Spot, Interval: kline.OneMin, Candles: candles}
	}
	require.Empty(t, replayFixtureChannel(t, ex, conn, "candles:trade:1m:tBTCUSD"), "the candles' frames must be handled without error")
	relayed := relayedPayloads(ex)
	require.Len(t, relayed, 4, "the snapshot and each candle update must be relayed")
	assert.Equal(t, spotItem(snapshotCandles), relayed[0], "a snapshot should be relayed oldest candle first")
	assert.Equal(t, spotItem(updateCandles), relayed[2], "a candle update should be relayed as one candle")

	require.Empty(t, replayFixtureChannel(t, ex, conn, "candles:trade:1m:fUSD:p30"), "the funding candles' frames must be handled without error")
	assert.Equal(t, []any{kline.Item{
		Exchange: ex.Name, Pair: testFundingUSD, Asset: asset.MarginFunding, Interval: kline.OneMin,
		Candles: []kline.Candle{
			{Time: time.UnixMilli(1792110600000), Open: 0.00016, Close: 0.00016, High: 0.00016, Low: 0.00016, Volume: 606.01},
			{Time: time.UnixMilli(1792121640000), Open: 0.0001511, Close: 0.0001511, High: 0.0001511, Low: 0.0001511, Volume: 5750.78981827},
			{Time: time.UnixMilli(1792121700000), Open: 0.000136, Close: 0.000132, High: 0.000136, Low: 0.00013, Volume: 12696},
		},
	}}, relayedPayloads(ex), "a funding snapshot should be relayed for the funding asset, oldest candle first")

	s := fixtureSubscription(t, "candles:trade:1m:tBTCUSD")
	snapshot := mustPublicFixture(t).frames["candles:trade:1m:tBTCUSD"][0]
	require.NoError(t, ex.wsHandleCandles(t.Context(), s, wsFrameData(snapshot), snapshot), "wsHandleCandles must not error for a snapshot")
	assert.Equal(t, []any{spotItem(snapshotCandles)}, relayedPayloads(ex), "wsHandleCandles should relay a snapshot oldest candle first")
	update := []byte(`[47158,[1792128960000,82200,82202,82202,82200,0.00170513],1792128968974]`)
	require.NoError(t, ex.wsHandleCandles(t.Context(), s, wsFrameData(update), update), "wsHandleCandles must not error for a candle update")
	assert.Equal(t, []any{spotItem(updateCandles)}, relayedPayloads(ex), "wsHandleCandles should relay a candle update as one candle")
	empty := []byte(`[47158,[],1792128955850]`)
	require.NoError(t, ex.wsHandleCandles(t.Context(), s, wsFrameData(empty), empty), "wsHandleCandles must not error for an empty snapshot")
	assert.Empty(t, relayedPayloads(ex), "wsHandleCandles should relay nothing for an empty snapshot")
	// The cases share ex in order, so each also checks that a call keeps nothing from the last
	for _, tc := range []struct {
		name, frame string
		err         error
	}{
		{name: "a snapshot's candle whose open is not a number", frame: `[47158,[[1792128900000,"x",82187,82210,82186,0.01000381]],1792128955850]`, err: json.ErrTupleElementType},
		{name: "a candle update that is not an array", frame: `[47158,{},1792128968974]`, err: json.ErrTupleNotArray},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.ErrorIsf(t, ex.wsHandleCandles(t.Context(), s, wsFrameData([]byte(tc.frame)), []byte(tc.frame)), tc.err, "wsHandleCandles should refuse %s", tc.name)
		})
	}
	t.Run("candles it cannot relay", func(t *testing.T) {
		t.Parallel()
		errFull := fillRelay(t, ex)
		assert.ErrorIs(t, ex.wsHandleCandles(t.Context(), s, wsFrameData(update), update), errFull, "wsHandleCandles should report candles it cannot relay")
	})

	for _, tc := range []struct {
		name     string
		interval kline.Interval
		frame    []byte
		candles  []kline.Candle
	}{
		{name: "a snapshot margin shares", interval: kline.OneMin, frame: snapshot, candles: snapshotCandles},
		{name: "a candle update margin shares", interval: kline.OneMin, frame: update, candles: updateCandles},
		{
			name: "an hourly candle update margin shares", interval: kline.OneHour, frame: []byte(`[47158,[1792126800000,82200,82202,82202,82200,0.00170513],1792128968974]`),
			candles: []kline.Candle{{Time: time.UnixMilli(1792126800000), Open: 82200, Close: 82202, High: 82202, Low: 82200, Volume: 0.00170513}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, _ := newChannelTestExchange(t)
			s := fixtureSubscription(t, "candles:trade:1m:tBTCUSD")
			s.Interval, s.QualifiedChannel = tc.interval, "candles:trade:"+candleTimeFrames[tc.interval]+":tBTCUSD"
			ex.wsSharedChannels.set(map[string]*subscription.Subscription{s.QualifiedChannel: s})
			require.NoErrorf(t, ex.wsHandleCandles(t.Context(), s, wsFrameData(tc.frame), tc.frame), "wsHandleCandles must not error for %s", tc.name)
			item := func(a asset.Item) kline.Item {
				return kline.Item{Exchange: ex.Name, Pair: currency.NewBTCUSD(), Asset: a, Interval: tc.interval, Candles: tc.candles}
			}
			relayed := relayedPayloads(ex)
			require.Equalf(t, []any{item(asset.Spot), item(asset.Margin)}, relayed, "wsHandleCandles must relay %s for spot and for margin", tc.name)
			spot, _ := relayed[0].(kline.Item)
			spot.Candles[0].Close = 0
			assert.Equalf(t, item(asset.Margin), relayed[1], "wsHandleCandles should relay margin candles that a change to spot's leaves alone for %s", tc.name)
			t.Run("and it cannot relay", func(t *testing.T) {
				t.Parallel()
				testSharedUnrelayed(t, ex, func(ctx context.Context) error {
					return ex.wsHandleCandles(ctx, s, wsFrameData(tc.frame), tc.frame)
				})
			})
		})
	}
}

func TestIsRawBook(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		params map[string]any
		exp    bool
	}{
		{name: "a book of orders", params: map[string]any{"prec": "R0"}, exp: true},
		{name: "a book of orders in lower case", params: map[string]any{"prec": "r0"}, exp: true},
		{name: "a book of aggregated levels", params: map[string]any{"prec": "P0"}},
		{name: "a precision Bitfinex does not have", params: map[string]any{"prec": "R1"}},
		{name: "a precision that is not text", params: map[string]any{"prec": 0}},
		{name: "no precision"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, isRawBook(&subscription.Subscription{Params: tc.params}), "isRawBook should report %s by its precision", tc.name)
		})
	}
}

// bookLevelCase is a book entry Bitfinex sends, of type T, and the level, side and removal it should be read as
type bookLevelCase[T any] struct {
	name        string
	b           T
	exp         orderbook.Level
	bid, remove bool
}

func TestRawBookLevelResponseLevel(t *testing.T) {
	t.Parallel()
	for _, tc := range []bookLevelCase[RawBookLevelResponse]{
		{name: "bid", b: RawBookLevelResponse{OrderID: 1, Price: 100, Amount: 0.5}, exp: orderbook.Level{ID: 1, Price: 100, Amount: 0.5}, bid: true},
		{name: "ask", b: RawBookLevelResponse{OrderID: 2, Price: 101, Amount: -0.25}, exp: orderbook.Level{ID: 2, Price: 101, Amount: 0.25}},
		{name: "a bid of one at a low price", b: RawBookLevelResponse{OrderID: 5, Price: 0.00001234, Amount: 1}, exp: orderbook.Level{ID: 5, Price: 0.00001234, Amount: 1}, bid: true},
		{name: "an ask of one", b: RawBookLevelResponse{OrderID: 6, Price: 101, Amount: -1}, exp: orderbook.Level{ID: 6, Price: 101, Amount: 1}},
		{name: "a bid's removal", b: RawBookLevelResponse{OrderID: 4, Amount: 1}, exp: orderbook.Level{ID: 4, Amount: 1}, bid: true, remove: true},
		{name: "an ask's removal", b: RawBookLevelResponse{OrderID: 3, Amount: -1}, exp: orderbook.Level{ID: 3, Amount: 1}, remove: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l, bid, remove := tc.b.level()
			assert.Equalf(t, tc.exp, l, "level should give order %d's level", tc.b.OrderID)
			assert.Equalf(t, [2]bool{tc.bid, tc.remove}, [2]bool{bid, remove}, "level should give order %d's side by its amount, and remove it once priced zero", tc.b.OrderID)
		})
	}
}

func TestBookLevelResponseLevel(t *testing.T) {
	t.Parallel()
	for _, tc := range []bookLevelCase[BookLevelResponse]{
		{name: "bid", b: BookLevelResponse{Price: 100, Count: 2, Amount: 0.5}, exp: orderbook.Level{Price: 100, Amount: 0.5, OrderCount: 2}, bid: true},
		{name: "ask", b: BookLevelResponse{Price: 101, Count: 1, Amount: -0.25}, exp: orderbook.Level{Price: 101, Amount: 0.25, OrderCount: 1}},
		{name: "a bid of one", b: BookLevelResponse{Price: 100, Count: 1, Amount: 1}, exp: orderbook.Level{Price: 100, Amount: 1, OrderCount: 1}, bid: true},
		{name: "an ask of one", b: BookLevelResponse{Price: 101, Count: 1, Amount: -1}, exp: orderbook.Level{Price: 101, Amount: 1, OrderCount: 1}},
		{name: "a bid's removal", b: BookLevelResponse{Price: 99, Amount: 1}, exp: orderbook.Level{Price: 99, Amount: 1}, bid: true, remove: true},
		{name: "an ask's removal", b: BookLevelResponse{Price: 102, Amount: -1}, exp: orderbook.Level{Price: 102, Amount: 1}, remove: true},
		{name: "a bid at a low price", b: BookLevelResponse{Price: 0.00001, Count: 1, Amount: 0.5}, exp: orderbook.Level{Price: 0.00001, Amount: 0.5, OrderCount: 1}, bid: true},
		{name: "a bid at a price of 0", b: BookLevelResponse{Count: 1, Amount: 0.5}, exp: orderbook.Level{Amount: 0.5, OrderCount: 1}, bid: true, remove: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l, bid, remove := tc.b.level()
			assert.Equalf(t, tc.exp, l, "level should give price %v's level", tc.b.Price)
			assert.Equalf(t, [2]bool{tc.bid, tc.remove}, [2]bool{bid, remove}, "level should give price %v's side by its amount, and remove it once it counts no orders or is priced 0", tc.b.Price)
		})
	}
}

func TestRawFundingBookLevelResponseLevel(t *testing.T) {
	t.Parallel()
	for _, tc := range []bookLevelCase[RawFundingBookLevelResponse]{
		{name: "bid", b: RawFundingBookLevelResponse{OfferID: 9, Period: 30, Rate: 0.0002, Amount: -10}, exp: orderbook.Level{ID: 9, Price: 0.0002, Period: 30, Amount: 10}, bid: true},
		{name: "ask", b: RawFundingBookLevelResponse{OfferID: 8, Period: 2, Rate: 0.0001, Amount: 5}, exp: orderbook.Level{ID: 8, Price: 0.0001, Period: 2, Amount: 5}},
		{name: "a bid below one", b: RawFundingBookLevelResponse{OfferID: 5, Period: 30, Rate: 0.0002, Amount: -0.3}, exp: orderbook.Level{ID: 5, Price: 0.0002, Period: 30, Amount: 0.3}, bid: true},
		{name: "a bid of one", b: RawFundingBookLevelResponse{OfferID: 4, Period: 30, Rate: 0.0002, Amount: -1}, exp: orderbook.Level{ID: 4, Price: 0.0002, Period: 30, Amount: 1}, bid: true},
		{name: "an ask of one", b: RawFundingBookLevelResponse{OfferID: 3, Period: 2, Rate: 0.0001, Amount: 1}, exp: orderbook.Level{ID: 3, Price: 0.0001, Period: 2, Amount: 1}},
		{name: "a bid's removal", b: RawFundingBookLevelResponse{OfferID: 6, Period: 2, Amount: -1}, exp: orderbook.Level{ID: 6, Period: 2, Amount: 1}, bid: true, remove: true},
		{name: "an ask's removal", b: RawFundingBookLevelResponse{OfferID: 7, Period: 2, Amount: 1}, exp: orderbook.Level{ID: 7, Period: 2, Amount: 1}, remove: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l, bid, remove := tc.b.level()
			assert.Equalf(t, tc.exp, l, "level should give offer %d's level, its rate as the price", tc.b.OfferID)
			assert.Equalf(t, [2]bool{tc.bid, tc.remove}, [2]bool{bid, remove}, "level should give offer %d's side, a negative amount bidding, and remove it once rated zero", tc.b.OfferID)
		})
	}
}

func TestFundingBookLevelResponseLevel(t *testing.T) {
	t.Parallel()
	for _, tc := range []bookLevelCase[FundingBookLevelResponse]{
		{name: "bid", b: FundingBookLevelResponse{Rate: 0.0002, Period: 30, Count: 1, Amount: -10}, exp: orderbook.Level{Price: 0.0002, Period: 30, Amount: 10, OrderCount: 1}, bid: true},
		{name: "ask", b: FundingBookLevelResponse{Rate: 0.0001, Period: 2, Count: 2, Amount: 5}, exp: orderbook.Level{Price: 0.0001, Period: 2, Amount: 5, OrderCount: 2}},
		{name: "a bid below one", b: FundingBookLevelResponse{Rate: 0.0002, Period: 30, Count: 1, Amount: -0.3}, exp: orderbook.Level{Price: 0.0002, Period: 30, Amount: 0.3, OrderCount: 1}, bid: true},
		{name: "a bid of one", b: FundingBookLevelResponse{Rate: 0.0002, Period: 30, Count: 1, Amount: -1}, exp: orderbook.Level{Price: 0.0002, Period: 30, Amount: 1, OrderCount: 1}, bid: true},
		{name: "an ask of one", b: FundingBookLevelResponse{Rate: 0.0001, Period: 2, Count: 1, Amount: 1}, exp: orderbook.Level{Price: 0.0001, Period: 2, Amount: 1, OrderCount: 1}},
		{name: "an ask below one", b: FundingBookLevelResponse{Rate: 0.0001, Period: 2, Count: 1, Amount: 0.5}, exp: orderbook.Level{Price: 0.0001, Period: 2, Amount: 0.5, OrderCount: 1}},
		{name: "a bid's removal", b: FundingBookLevelResponse{Rate: 0.0004, Period: 2, Amount: -1}, exp: orderbook.Level{Price: 0.0004, Period: 2, Amount: 1}, bid: true, remove: true},
		{name: "an ask's removal", b: FundingBookLevelResponse{Rate: 0.0003, Period: 2, Amount: 1}, exp: orderbook.Level{Price: 0.0003, Period: 2, Amount: 1}, remove: true},
		{name: "a bid at a rate of 0", b: FundingBookLevelResponse{Period: 2, Count: 1, Amount: -0.5}, exp: orderbook.Level{Period: 2, Amount: 0.5, OrderCount: 1}, bid: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			l, bid, remove := tc.b.level()
			assert.Equalf(t, tc.exp, l, "level should give rate %v and period %d's level", tc.b.Rate, tc.b.Period)
			assert.Equalf(t, [2]bool{tc.bid, tc.remove}, [2]bool{bid, remove}, "level should give rate %v and period %d's side, a negative amount bidding, and remove it once it counts no offers", tc.b.Rate, tc.b.Period)
		})
	}
}

func TestWebsocketHandleBook(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	for _, tc := range []struct {
		key      string
		pair     currency.Pair
		a        asset.Item
		bestBid  orderbook.Level
		bestAsk  orderbook.Level
		lastSent int64
	}{
		{
			// The book keeps orders sharing a price in the order they arrived, which its checksum takes by ID instead
			key: "book:tBTCUSD:R0", pair: currency.NewBTCUSD(), a: asset.Spot, lastSent: 1792128969756,
			bestBid: orderbook.Level{ID: 246641142863, Price: 82191, Amount: 0.0002},
			bestAsk: orderbook.Level{ID: 246646408161, Price: 82201, Amount: 0.07017366},
		},
		{
			key: "book:tETHUSD:P0", pair: testETHUSD, a: asset.Spot, lastSent: 1792128959234,
			bestBid: orderbook.Level{Price: 2447.4, Amount: 0.0011, OrderCount: 1},
			bestAsk: orderbook.Level{Price: 2447.7, Amount: 0.001, OrderCount: 1},
		},
		{
			key: "book:fUSD:P0", pair: testFundingUSD, a: asset.MarginFunding, lastSent: 1792128962860,
			bestBid: orderbook.Level{Price: 0.0001712, Period: 120, Amount: 20000, OrderCount: 1},
			bestAsk: orderbook.Level{Price: 0.0001292255, Period: 2, Amount: 2065.35, OrderCount: 2},
		},
		{
			key: "book:fUSD:R0", pair: testFundingUSD, a: asset.MarginFunding, lastSent: 1792128962860,
			bestBid: orderbook.Level{ID: 5038297953, Price: 0.0001712, Period: 120, Amount: 20000},
			bestAsk: orderbook.Level{ID: 5148998794, Price: 0.0001292255, Period: 2, Amount: 227.38},
		},
		{
			key: "book:fUSD:P2", pair: testFundingUSD, a: asset.MarginFunding, lastSent: 1792129180984,
			bestBid: orderbook.Level{Price: 0.000171, Period: 120, Amount: 2020000, OrderCount: 2},
			bestAsk: orderbook.Level{Price: 0.000129, Period: 2, Amount: 1593.85647, OrderCount: 4},
		},
	} {
		t.Run(tc.key, func(t *testing.T) {
			t.Parallel()
			ex, conn := newChannelTestExchange(t)
			raw := isRawBook(subscribeFixtureChannel(t, ex, conn, tc.key))
			var checked bool
			for _, frame := range mustPublicFixture(t).frames[tc.key] {
				require.NoError(t, ex.wsHandleData(t.Context(), conn, frame), "the book's frames must be handled without error")
				if checked = bytes.Contains(frame, []byte(`"cs"`)); !checked {
					continue
				}
				// Compared here too, as wsCheckBook passes some aggregated funding books whatever was sent
				var sent wsTypedFrame[int64]
				require.NoError(t, sent.UnmarshalJSON(frame), "UnmarshalJSON must not error for a checksum")
				book, err := ex.Websocket.Orderbook.GetOrderbook(tc.pair, tc.a)
				require.NoError(t, err, "GetOrderbook must not error")
				assert.Equal(t, uint32(sent.Data), bookChecksum(book, raw), "the book should give each checksum Bitfinex sent of it") //nolint:gosec // The checksum's bits are kept, whatever its sign
			}
			require.True(t, checked, "the recording must end with a checksum of the book its frames leave")
			book, err := ex.Websocket.Orderbook.GetOrderbook(tc.pair, tc.a)
			require.NoError(t, err, "GetOrderbook must not error")
			require.Len(t, book.Bids, 25, "the book must hold 25 bids")
			require.Len(t, book.Asks, 25, "the book must hold 25 asks")
			assert.Equal(t, tc.bestBid, book.Bids[0], "the best bid should be Bitfinex's")
			assert.Equal(t, tc.bestAsk, book.Asks[0], "the best ask should be Bitfinex's")
			assert.Equal(t, tc.a == asset.MarginFunding, book.IsFundingRate, "a funding book should be marked as one")
			assert.Equal(t, currency.Pair{Base: tc.pair.Base, Quote: tc.pair.Quote, Delimiter: currency.DashDelimiter}, book.Pair, "the book should name its pair as the configuration does")
			assert.Equal(t, time.UnixMilli(tc.lastSent), book.LastUpdated, "the book should be updated as of the time Bitfinex sent its last update")
		})
	}

	// Each book a subscription asks for, decoded by the entries Bitfinex sends it
	for _, tc := range []struct {
		key        string
		pair       currency.Pair
		a          asset.Item
		snapshot   string
		bids, asks orderbook.Levels
		// update changes the first bid's amount to updated
		update  string
		updated float64
	}{
		{
			key: "book:tBTCUSD:R0", pair: currency.NewBTCUSD(), a: asset.Spot, snapshot: `[[1,100,0.5],[2,101,-0.25]]`,
			bids: orderbook.Levels{{ID: 1, Price: 100, Amount: 0.5}}, asks: orderbook.Levels{{ID: 2, Price: 101, Amount: 0.25}},
			update: `[1,100,0.75]`, updated: 0.75,
		},
		{
			key: "book:tBTCUSD:R0", pair: currency.NewBTCUSD(), a: asset.Margin, snapshot: `[[1,100,0.5],[2,101,-0.25]]`,
			bids: orderbook.Levels{{ID: 1, Price: 100, Amount: 0.5}}, asks: orderbook.Levels{{ID: 2, Price: 101, Amount: 0.25}},
			update: `[1,100,0.75]`, updated: 0.75,
		},
		{
			key: "book:tETHUSD:P0", pair: testETHUSD, a: asset.Spot, snapshot: `[[100,2,0.5],[101,1,-0.25]]`,
			bids: orderbook.Levels{{Price: 100, Amount: 0.5, OrderCount: 2}}, asks: orderbook.Levels{{Price: 101, Amount: 0.25, OrderCount: 1}},
			update: `[100,2,0.75]`, updated: 0.75,
		},
		{
			key: "book:fUSD:R0", pair: testFundingUSD, a: asset.MarginFunding, snapshot: `[[9,30,0.0002,-10],[8,2,0.0001,5]]`,
			bids: orderbook.Levels{{ID: 9, Price: 0.0002, Period: 30, Amount: 10}}, asks: orderbook.Levels{{ID: 8, Price: 0.0001, Period: 2, Amount: 5}},
			update: `[9,30,0.0002,-7]`, updated: 7,
		},
		{
			key: "book:fUSD:P0", pair: testFundingUSD, a: asset.MarginFunding, snapshot: `[[0.0002,30,1,-10],[0.0001,2,2,5]]`,
			bids: orderbook.Levels{{Price: 0.0002, Period: 30, Amount: 10, OrderCount: 1}}, asks: orderbook.Levels{{Price: 0.0001, Period: 2, Amount: 5, OrderCount: 2}},
			update: `[0.0002,30,1,-7]`, updated: 7,
		},
	} {
		t.Run("wsHandleBook "+tc.a.String()+" "+tc.key, func(t *testing.T) {
			t.Parallel()
			ex, test := newChannelTestExchange(t)
			scripted := &scriptedConnection{Connection: test}
			conn := &stateConnection{Connection: scripted}
			s := fixtureSubscription(t, tc.key)
			s.Asset = tc.a
			confirmChannel(t, ex.wsChannels, conn, 1, s)
			handle := func(data string) error {
				frame := []byte(`[1,` + data + `,1792128962861]`)
				return ex.wsHandleBook(t.Context(), conn, s, wsFrameData(frame), frame)
			}
			require.NoError(t, handle(tc.snapshot), "wsHandleBook must not error for a snapshot")
			book, err := ex.Websocket.Orderbook.GetOrderbook(tc.pair, tc.a)
			require.NoError(t, err, "GetOrderbook must not error")
			assert.Equal(t, tc.bids, book.Bids, "wsHandleBook should load the snapshot's bids")
			assert.Equal(t, tc.asks, book.Asks, "wsHandleBook should load the snapshot's asks")
			require.NoError(t, handle(tc.update), "wsHandleBook must not error for an update")
			book, err = ex.Websocket.Orderbook.GetOrderbook(tc.pair, tc.a)
			require.NoError(t, err, "GetOrderbook must not error")
			tc.bids[0].Amount = tc.updated
			assert.Equal(t, tc.bids, book.Bids, "wsHandleBook should apply the update")
			t.Run("an entry that is not an array", func(t *testing.T) {
				t.Parallel()
				assert.ErrorIs(t, handle(`{}`), json.ErrTupleNotArray, "wsHandleBook should refuse an entry that is not an array")
			})
			t.Run("an update its book cannot take", func(t *testing.T) {
				t.Parallel()
				require.NoError(t, ex.Websocket.Orderbook.InvalidateOrderbook(tc.pair, tc.a), "InvalidateOrderbook must not error")
				assert.ErrorIs(t, handle(tc.update), orderbook.ErrOrderbookInvalid, "wsHandleBook should report an update its book cannot take")
				waitForRenewals(t, ex)
				assert.Equal(t, []string{`{"event":"unsubscribe","chanId":1}`}, scripted.sent, "wsHandleBook should renew the channel of a book that cannot take an update, over its connection")
			})
		})
	}

	best, ask := orderbook.Levels{{Price: 100, Amount: 1, OrderCount: 1}}, orderbook.Levels{{Price: 101, Amount: 1, OrderCount: 1}}
	for _, tc := range []struct {
		name string
		s    *subscription.Subscription
		// frames are a snapshot and the updates after it, bids what the book holds after each, and asks what it holds throughout
		frames []string
		bids   []orderbook.Levels
		asks   orderbook.Levels
	}{
		{name: "a trading pair's bids at a price of 0", s: expandedBook(t, asset.Spot, testETHUSD, 250, "P4"), frames: []string{`[[100,1,1],[0,1,0.5],[101,1,-1]]`, `[0,1,0.75]`, `[0,0,1]`}, bids: []orderbook.Levels{best, best, best}, asks: ask},
		{name: "a contract's bids at a price of 0", s: expandedBook(t, asset.USDTMarginedFutures, testDerivativePair, 250, "P4"), frames: []string{`[[100,1,1],[0,1,0.5],[101,1,-1]]`, `[0,1,0.75]`, `[0,0,1]`}, bids: []orderbook.Levels{best, best, best}, asks: ask},
		{name: "funding bids at a rate of 0", s: expandedBook(t, asset.MarginFunding, testFundingUSD, 250, "P4"), frames: []string{`[[0,2,1,-0.5],[0.0001,2,1,1]]`, `[0,2,2,-0.75]`}, bids: []orderbook.Levels{{{Period: 2, Amount: 0.5, OrderCount: 1}}, {{Period: 2, Amount: 0.75, OrderCount: 2}}}, asks: orderbook.Levels{{Price: 0.0001, Period: 2, Amount: 1, OrderCount: 1}}},
		{name: "a snapshot's level that counts no orders", s: expandedBook(t, asset.Spot, testETHUSD, 250, "P4"), frames: []string{`[[100,1,1],[99,0,1],[101,1,-1]]`}, bids: []orderbook.Levels{best}, asks: ask},
		{name: "a funding snapshot's level that counts no orders", s: expandedBook(t, asset.MarginFunding, testFundingUSD, 250, "P4"), frames: []string{`[[0.0002,2,1,-1],[0.0001,2,0,-1],[0.0003,2,1,1]]`}, bids: []orderbook.Levels{{{Price: 0.0002, Period: 2, Amount: 1, OrderCount: 1}}}, asks: orderbook.Levels{{Price: 0.0003, Period: 2, Amount: 1, OrderCount: 1}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, conn := newChannelTestExchange(t)
			// Validation takes a funding rate of 0 only from an exchange named Bitfinex
			ex.ValidateOrderbook = tc.s.Asset != asset.MarginFunding
			for i, data := range tc.frames {
				sent := 1792128962861 + int64(i)
				frame := []byte(`[1,` + data + `,` + strconv.FormatInt(sent, 10) + `]`)
				require.NoErrorf(t, ex.wsHandleBook(t.Context(), conn, tc.s, wsFrameData(frame), frame), "wsHandleBook must not error for %s", data)
				book, err := ex.Websocket.Orderbook.GetOrderbook(tc.s.Pairs[0], tc.s.Asset)
				require.NoError(t, err, "GetOrderbook must not error")
				assert.Equalf(t, tc.bids[i], book.Bids, "wsHandleBook should keep the book's bids, but none at 0 in a trading pair's and none that counts no orders, after %s", data)
				assert.Equalf(t, time.UnixMilli(sent), book.LastUpdated, "the book should be updated as of the time Bitfinex sent %s", data)
				assert.Equalf(t, tc.asks, book.Asks, "wsHandleBook should keep the asks after %s", data)
			}
		})
	}
	t.Run("a raw order at a price of 0", func(t *testing.T) {
		t.Parallel()
		ex, conn := newChannelTestExchange(t)
		ex.ValidateOrderbook = true
		frame := []byte(`[1,[[1,0,1],[2,101,-1]],1792128962861]`)
		assert.ErrorIs(t, ex.wsHandleBook(t.Context(), conn, fixtureSubscription(t, "book:tBTCUSD:R0"), wsFrameData(frame), frame), orderbook.ErrPriceZero, "wsHandleBook should leave an order at 0 for the book's validation to refuse")
	})
}

// hookedContext calls hook whenever a value is read from it
type hookedContext struct {
	context.Context //nolint:containedctx // It is a context itself
	hook            func()
}

func (c *hookedContext) Value(k any) any {
	c.hook()
	return c.Context.Value(k)
}

func TestWebsocketProcessBook(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	ex, conn := newChannelTestExchange(t)
	s := subscribeFixtureChannel(t, ex, conn, "book:fUSD:P0")
	process := func(data string) error {
		frame := []byte("[1," + data + "]")
		return wsProcessBook[FundingBookLevelResponse](t.Context(), ex, conn, s, wsFrameData(frame), frame)
	}
	err := process(`[0.0001,2,1,10],1792128962861`)
	assert.ErrorIs(t, err, orderbook.ErrDepthNotFound, "an update before the book's snapshot should error")
	require.NoError(t, process(`[[0.0002,30,1,-10],[0.0001,2,1,10]],1792128962861`), "a snapshot must load")
	book, err := ex.Websocket.Orderbook.GetOrderbook(testFundingUSD, asset.MarginFunding)
	require.NoError(t, err, "GetOrderbook must not error")
	assert.Equal(t, [2]time.Time{time.UnixMilli(1792128962861), time.UnixMilli(1792128962861)}, [2]time.Time{book.LastUpdated, book.LastPushed}, "a snapshot should be updated and pushed when Bitfinex sent it")
	level := func(amount float64) orderbook.Levels {
		return orderbook.Levels{{Price: 0.0001, Period: 2, Amount: amount, OrderCount: 1}}
	}
	require.NoError(t, process(`[0.0003,2,0,1],1792128962862`), "removing a rate and period level the book does not hold must not error")
	require.NoError(t, process(`[0.0002,2,1,-5],1792128962863`), "a level sharing a rate with another must be added")
	book, err = ex.Websocket.Orderbook.GetOrderbook(testFundingUSD, asset.MarginFunding)
	require.NoError(t, err, "GetOrderbook must not error")
	assert.Equal(t, [2]time.Time{time.UnixMilli(1792128962863), time.UnixMilli(1792128962863)}, [2]time.Time{book.LastUpdated, book.LastPushed}, "an update should be updated and pushed when Bitfinex sent it")
	assert.Equal(t, orderbook.Levels{{Price: 0.0002, Period: 30, Amount: 10, OrderCount: 1}, {Price: 0.0002, Period: 2, Amount: 5, OrderCount: 1}}, book.Bids, "a level sharing a rate should follow the levels at it, matched by period")
	assert.Equal(t, level(10), book.Asks, "removing a level the book does not hold should leave the one it does")
	require.NoError(t, process(`[0.0002,30,0,-1],1792128962864`), "a level must be removed by rate and period")
	book, err = ex.Websocket.Orderbook.GetOrderbook(testFundingUSD, asset.MarginFunding)
	require.NoError(t, err, "GetOrderbook must not error")
	assert.Equal(t, orderbook.Levels{{Price: 0.0002, Period: 2, Amount: 5, OrderCount: 1}}, book.Bids, "removing a level should leave the one sharing its rate")

	// The cases share the book in order, as each starts from what the last left
	for _, tc := range []struct {
		name, data string
		bids, asks orderbook.Levels
	}{
		{name: "in a snapshot", data: `[[0.0001,2,1,-7],[0.0001,2,1,10]]`, bids: level(7), asks: level(10)},
		{name: "and the bid changes", data: `[0.0001,2,1,-5]`, bids: level(5), asks: level(10)},
		{name: "and the bid goes", data: `[0.0001,2,0,-1]`, bids: orderbook.Levels{}, asks: level(10)},
		{name: "and the ask changes once the bid is gone", data: `[0.0001,2,1,4]`, bids: orderbook.Levels{}, asks: level(4)},
		{name: "and a bid already gone is removed", data: `[0.0001,2,0,-1]`, bids: orderbook.Levels{}, asks: level(4)},
		{name: "and the bid returns", data: `[0.0001,2,1,-3]`, bids: level(3), asks: level(4)},
		{name: "and the ask goes", data: `[0.0001,2,0,1]`, bids: level(3), asks: orderbook.Levels{}},
		{name: "and the bid changes once the ask is gone", data: `[0.0001,2,1,-2]`, bids: level(2), asks: orderbook.Levels{}},
		{name: "and a bid for another period is added", data: `[0.0001,30,1,-6]`, bids: append(level(2), orderbook.Level{Price: 0.0001, Period: 30, Amount: 6, OrderCount: 1}), asks: orderbook.Levels{}},
		{name: "and the added bid goes", data: `[0.0001,30,0,-1]`, bids: level(2), asks: orderbook.Levels{}},
		{name: "and an empty snapshot follows", data: `[]`, bids: orderbook.Levels{}, asks: orderbook.Levels{}},
		{name: "and the bid comes first", data: `[0.0001,2,1,-1]`, bids: level(1), asks: orderbook.Levels{}},
		{name: "and the ask comes after it", data: `[0.0001,2,1,1]`, bids: level(1), asks: level(1)},
		{name: "and an empty snapshot follows them both", data: `[]`, bids: orderbook.Levels{}, asks: orderbook.Levels{}},
	} {
		t.Run("a bid and an ask at one rate and period "+tc.name, func(t *testing.T) {
			require.NoError(t, process(tc.data+`,1792128962865`), "wsProcessBook must not error")
			book, err := ex.Websocket.Orderbook.GetOrderbook(testFundingUSD, asset.MarginFunding)
			require.NoError(t, err, "GetOrderbook must not error")
			assert.Equal(t, tc.bids, book.Bids, "wsProcessBook should keep the bid apart from the ask at its rate and period")
			assert.Equal(t, tc.asks, book.Asks, "wsProcessBook should keep the ask apart from the bid at its rate and period")
		})
	}

	for name, earlier := range map[string]int{"a raw book whose renewal fails": 0, "a raw book whose renewal fails after an earlier resync": 1} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			ex, conn := newChannelTestExchange(t)
			s := subscribeFixtureChannel(t, ex, conn, "book:tBTCUSD:R0")
			process := func(data string) error {
				frame := []byte("[1," + data + "]")
				return wsProcessBook[RawBookLevelResponse](t.Context(), ex, conn, s, wsFrameData(frame), frame)
			}
			require.NoError(t, process(`[[1,100,1],[2,101,-1]],1792128962861`), "a raw snapshot must load")
			for range earlier {
				startBookResync(t, ex.wsBookResync, testBitcoinBookKey)
				ex.wsBookResync.finish(testBitcoinBookKey)
			}
			err := process(`[3,0,1],1792128962862`)
			require.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "removing an order the book does not hold must invalidate it")
			waitForRenewals(t, ex)
			_, started := ex.wsBookResync.start(testBitcoinBookKey)
			require.True(t, started, "start must mark the book as resubscribing, its resubscription having failed")
			assert.NoError(t, process(`[1,0,1],1792128962863`), "updates awaiting the resubscribed book's snapshot should be dropped")
		})
	}

	for name, data := range map[string]string{"a snapshot": `[[1,"x",1]]`, "an update": `[1,"x",1]`} {
		t.Run(name+" whose price is not a number", func(t *testing.T) {
			t.Parallel()
			ex, conn := newChannelTestExchange(t)
			frame := []byte("[1," + data + ",1792128962861]")
			assert.ErrorIsf(t, wsProcessBook[RawBookLevelResponse](t.Context(), ex, conn, fixtureSubscription(t, "book:tBTCUSD:R0"), wsFrameData(frame), frame), json.ErrTupleElementType, "wsProcessBook should refuse %s whose price is not a number", name)
		})
	}

	for _, tc := range []struct {
		name      string
		raw       bool
		unchecked bool
		refused   bool
	}{
		{name: "orders sharing a price", raw: true},
		{name: "aggregated levels sharing a price", refused: true},
		{name: "aggregated levels sharing a price with the exchange's book checks off", unchecked: true},
	} {
		t.Run("a snapshot with "+tc.name, func(t *testing.T) {
			t.Parallel()
			ex, conn := newChannelTestExchange(t)
			ex.ValidateOrderbook = !tc.unchecked
			var err error
			if tc.raw {
				frame := []byte(`[1,[[1,100,1],[2,100,1],[3,101,-1]],1792128962861]`)
				err = wsProcessBook[RawBookLevelResponse](t.Context(), ex, conn, fixtureSubscription(t, "book:tBTCUSD:R0"), wsFrameData(frame), frame)
			} else {
				frame := []byte(`[1,[[100,1,1],[100,1,1],[101,1,-1]],1792128962861]`)
				err = wsProcessBook[BookLevelResponse](t.Context(), ex, conn, fixtureSubscription(t, "book:tETHUSD:P0"), wsFrameData(frame), frame)
			}
			assert.Equalf(t, tc.refused, err != nil, "wsProcessBook should refuse only aggregated levels sharing a price, and only while the exchange checks its books, not %s", tc.name)
		})
	}

	t.Run("books it cannot relay", func(t *testing.T) {
		t.Parallel()
		ex, conn := newChannelTestExchange(t)
		full := stream.NewRelay(1)
		require.NoError(t, full.Send(t.Context(), "full"), "the books' relay must fill")
		require.NoError(t, ex.Websocket.Orderbook.Setup(ex.Name, full, false), "Setup must not error")
		s := subscribeFixtureChannel(t, ex, conn, "book:tBTCUSD:R0")
		ex.wsSharedChannels.set(map[string]*subscription.Subscription{s.QualifiedChannel: s})
		for _, tc := range []struct {
			data string
			exp  float64
		}{{data: `[[1,100,1],[2,101,-1]]`, exp: 1}, {data: `[1,100,0.5]`, exp: 0.5}} {
			frame := []byte(`[1,` + tc.data + `,1792128962861]`)
			err := wsProcessBook[RawBookLevelResponse](t.Context(), ex, conn, s, wsFrameData(frame), frame)
			require.Errorf(t, err, "wsProcessBook must report books it cannot relay for %s", tc.data)
			assert.Equalf(t, 2, strings.Count(err.Error(), "failed to relay <*orderbook.Depth>"), "wsProcessBook should report both spot's book and margin's that it cannot relay for %s", tc.data)
			for _, a := range []asset.Item{asset.Spot, asset.Margin} {
				book, err := ex.Websocket.Orderbook.GetOrderbook(currency.NewBTCUSD(), a)
				require.NoErrorf(t, err, "a %s book it could not relay must stay valid", a)
				assert.Equalf(t, orderbook.Levels{{ID: 1, Price: 100, Amount: tc.exp}}, book.Bids, "wsProcessBook should keep the %s book current though it cannot relay it", a)
			}
		}
		assert.False(t, ex.wsBookResync.pending(testBitcoinBookKey), "wsProcessBook should not renew the channel of books it only could not relay")
	})

	for _, tc := range []struct {
		name, data, err string
		// full is whether the books' relay has no room
		full bool
	}{
		{name: "it cannot load", data: `[[100,1,1],[100,1,1],[101,1,-1]]`, err: "price duplication"},
		{name: "it cannot relay", data: `[[100,1,1],[101,1,-1]]`, err: "failed to relay", full: true},
	} {
		t.Run("a renewed channel's snapshot "+tc.name, func(t *testing.T) {
			t.Parallel()
			ex, conn := newChannelTestExchange(t)
			if tc.full {
				full := stream.NewRelay(1)
				require.NoError(t, full.Send(t.Context(), "full"), "the books' relay must fill")
				require.NoError(t, ex.Websocket.Orderbook.Setup(ex.Name, full, false), "Setup must not error")
			}
			bookKey := key.PairAsset{Base: testETHUSD.Base.Item, Quote: testETHUSD.Quote.Item, Asset: asset.Spot}
			startBookResync(t, ex.wsBookResync, bookKey)
			frame := []byte(`[1,` + tc.data + `,1792128962861]`)
			assert.ErrorContains(t, wsProcessBook[BookLevelResponse](t.Context(), ex, conn, fixtureSubscription(t, "book:tETHUSD:P0"), wsFrameData(frame), frame), tc.err, "wsProcessBook should return the snapshot's error")
			assert.False(t, ex.wsBookResync.pending(bookKey), "wsProcessBook should end a book's renewal with its snapshot, even one that errors")
		})
	}

	for name, shared := range map[string]bool{"a margin book sharing the channel": true, "a margin book of another channel": false} {
		t.Run("an update spot's book cannot take beside "+name, func(t *testing.T) {
			t.Parallel()
			ex, conn := newChannelTestExchange(t)
			s := subscribeFixtureChannel(t, ex, conn, "book:tBTCUSD:R0")
			var exp error
			if shared {
				ex.wsSharedChannels.set(map[string]*subscription.Subscription{s.QualifiedChannel: s})
				exp = orderbook.ErrOrderbookInvalid
			}
			for _, a := range []asset.Item{asset.Spot, asset.Margin} {
				loadTestBook(t, ex, a, false)
			}
			require.NoError(t, ex.Websocket.Orderbook.InvalidateOrderbook(currency.NewBTCUSD(), asset.Spot), "InvalidateOrderbook must not error")
			relayed := len(ex.Websocket.DataHandler.C)
			frame := []byte(`[1,[1,100,1],1792128962862]`)
			assert.ErrorIs(t, wsProcessBook[RawBookLevelResponse](t.Context(), ex, conn, s, wsFrameData(frame), frame), orderbook.ErrOrderbookInvalid, "wsProcessBook should report an update spot's book cannot take")
			waitForRenewals(t, ex)
			_, err := ex.Websocket.Orderbook.GetOrderbook(currency.NewBTCUSD(), asset.Margin)
			assert.ErrorIs(t, err, exp, "wsProcessBook should invalidate margin's book with spot's only while they share the channel, whose fresh snapshot both await")
			assert.Len(t, ex.Websocket.DataHandler.C, relayed, "wsProcessBook should not apply to margin's book an update spot's cannot take")
		})
	}

	t.Run("margin stops sharing the channel as its snapshot loads", func(t *testing.T) {
		t.Parallel()
		ex, conn := newChannelTestExchange(t)
		s := subscribeFixtureChannel(t, ex, conn, "book:tBTCUSD:R0")
		ex.wsSharedChannels.set(map[string]*subscription.Subscription{s.QualifiedChannel: s})
		// Relaying spot's book reads the context, before margin's loads
		ctx := &hookedContext{Context: t.Context(), hook: func() { ex.wsSharedChannels.set(nil) }}
		frame := []byte(`[1,[[1,100,1],[2,101,-1]],1792128962861]`)
		require.NoError(t, wsProcessBook[RawBookLevelResponse](ctx, ex, conn, s, wsFrameData(frame), frame), "wsProcessBook must not error")
		_, err := orderbook.Get(ex.Name, currency.NewBTCUSD(), asset.Spot)
		assert.NoError(t, err, "wsProcessBook should load spot's book")
		_, err = orderbook.Get(ex.Name, currency.NewBTCUSD(), asset.Margin)
		assert.ErrorIs(t, err, errWebsocketBookNotUpdated, "wsProcessBook should invalidate the margin book the channel no longer updates")
	})

	t.Run("margin stops sharing the channel before it has a book", func(t *testing.T) {
		t.Parallel()
		ex, conn := newChannelTestExchange(t)
		s := subscribeFixtureChannel(t, ex, conn, "book:tBTCUSD:R0")
		loadTestBook(t, ex, asset.Spot, false)
		ex.wsSharedChannels.set(map[string]*subscription.Subscription{s.QualifiedChannel: s})
		ctx := &hookedContext{Context: t.Context(), hook: func() { ex.wsSharedChannels.set(nil) }}
		frame := []byte(`[1,[4,99,1],1792128962861]`)
		assert.ErrorIs(t, wsProcessBook[RawBookLevelResponse](ctx, ex, conn, s, wsFrameData(frame), frame), orderbook.ErrDepthNotFound, "wsProcessBook should report an update of a margin book not loaded yet")
		waitForRenewals(t, ex)
		assert.False(t, ex.wsSharedChannels.carriesMargin(s), "margin should have stopped sharing the channel as its update was handled")
		_, err := orderbook.Get(ex.Name, currency.NewBTCUSD(), asset.Margin)
		assert.ErrorIs(t, err, orderbook.ErrOrderbookNotFound, "wsProcessBook should leave margin without a book")
	})

	t.Run("margin's subscriptions are generated again as a snapshot loads", func(t *testing.T) {
		t.Parallel()
		ex, conn := newChannelTestExchange(t)
		s := subscribeFixtureChannel(t, ex, conn, "book:tBTCUSD:R0")
		// A subscription generated again equals the one whose channel margin shares, but need not be the same one
		share := func() {
			ex.wsSharedChannels.set(map[string]*subscription.Subscription{s.QualifiedChannel: s.Clone()})
		}
		share()
		frame := []byte(`[1,[[1,100,1],[2,101,-1]],1792128962861]`)
		require.NoError(t, wsProcessBook[RawBookLevelResponse](&hookedContext{Context: t.Context(), hook: share}, ex, conn, s, wsFrameData(frame), frame), "wsProcessBook must not error")
		_, err := orderbook.Get(ex.Name, currency.NewBTCUSD(), asset.Margin)
		assert.NoError(t, err, "wsProcessBook should keep the margin book the channel still updates")
	})

	for _, tc := range []struct {
		name string
		// levels is whether the channels carry an aggregated book, whose frames hold levels rather than orders
		levels   bool
		event    string
		spotBids []float64
		// unloaded is whether margin has no book as the event begins, full whether nothing more can be relayed, and
		// cancelled whether the event's context ends as margin stops sharing the channel
		unloaded, full, cancelled bool
		// followed is what comes between the event's change to margin's book and the end of its handling
		followed func(t *testing.T, ex *Exchange, conn websocket.Connection)
		valid    bool
	}{
		{name: "snapshot", event: `[[1,100,1],[6,97,1],[2,101,-1]]`, spotBids: []float64{100, 97}},
		{name: "update", event: `[4,99,1]`, spotBids: []float64{100, 99, 98}},
		{name: "removal", event: `[1,0,1]`, spotBids: []float64{98}},
		{name: "aggregated snapshot", levels: true, event: `[[100,1,1],[97,1,1],[101,1,-1]]`, spotBids: []float64{100, 97}},
		{name: "aggregated update", levels: true, event: `[99,1,1]`, spotBids: []float64{100, 99, 98}},
		{name: "aggregated removal", levels: true, event: `[100,0,1]`, spotBids: []float64{98}},
		{name: "update of a book margin has yet to load", event: `[4,99,1]`, spotBids: []float64{100, 99, 98}, unloaded: true},
		{name: "update it cannot relay", event: `[4,99,1]`, spotBids: []float64{100, 99, 98}, full: true},
		{name: "update whose context ends", event: `[4,99,1]`, spotBids: []float64{100, 99, 98}, cancelled: true},
		{name: "update its own channel follows with another", event: `[4,99,1]`, spotBids: []float64{100, 99, 98}, followed: func(t *testing.T, ex *Exchange, conn websocket.Connection) {
			t.Helper()
			require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`[2,[6,97,1],1792128962863]`)), "margin's own channel must update its book")
		}},
		{name: "update a REST snapshot follows", event: `[4,99,1]`, spotBids: []float64{100, 99, 98}, followed: func(t *testing.T, ex *Exchange, _ websocket.Connection) {
			t.Helper()
			loadTestBook(t, ex, asset.Margin, true)
		}, valid: true},
	} {
		t.Run("margin's own channel loads its book as the shared channel's "+tc.name+" is handled", func(t *testing.T) {
			t.Parallel()
			ex, test := newChannelTestExchange(t)
			conn := &stateConnection{Connection: test, connected: true}
			s, shared, deeper := fixtureSubscription(t, "book:tBTCUSD:R0"), `[1,100,1],[5,98,1],[2,101,-1]`, `,[3,102,-1]`
			if tc.levels {
				s, shared, deeper = fixtureSubscription(t, "book:tETHUSD:P0"), `[100,1,1],[98,1,1],[101,1,-1]`, `,[102,1,-1]`
			}
			confirmChannel(t, ex.wsChannels, conn, 1, s)
			sharing := map[string]*subscription.Subscription{s.QualifiedChannel: s}
			if !tc.unloaded {
				ex.wsSharedChannels.set(sharing)
			}
			require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`[1,[`+shared+`],1792128962860]`)), "the shared channel's snapshot must load")
			ex.wsSharedChannels.set(sharing)
			relay := ex.Websocket.DataHandler
			for tc.full && len(relay.C) < cap(relay.C) {
				require.NoError(t, relay.Send(t.Context(), "full"), "the relay must fill")
			}

			checkRelay := func(err error, books int) {
				if !tc.full {
					assert.NoError(t, err, "an event should not error while its books can be relayed")
					return
				}
				if assert.Error(t, err, "an event should report the books it cannot relay") {
					assert.Equal(t, books, strings.Count(err.Error(), "failed to relay <*orderbook.Depth>"), "an event should report each book it cannot relay")
				}
			}
			own := s.Clone()
			own.Asset = asset.Margin
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			var relayed int
			followed := tc.followed == nil
			hooked := &hookedContext{Context: ctx, hook: func() {
				switch {
				case ex.wsSharedChannels.carriesMargin(s):
					// Spot's book is relayed before the event reaches margin's
					ex.wsSharedChannels.set(nil)
					confirmChannel(t, ex.wsChannels, conn, 2, own)
					checkRelay(ex.wsHandleData(t.Context(), conn, []byte(`[2,[`+shared+deeper+`],1792128962862]`)), 1)
					relayed = len(relay.C)
					if tc.cancelled {
						cancel()
					}
				case !followed && len(relay.C) > relayed:
					// Margin's is relayed after the event has changed it
					followed = true
					tc.followed(t, ex, conn)
				}
			}}
			checkRelay(ex.wsHandleData(hooked, conn, []byte(`[1,`+tc.event+`,1792128962861]`)), 2)
			require.Samef(t, own, ex.wsChannels.get(conn, 2), "margin's own channel must be mapped as the shared channel's %s is handled", tc.name)
			require.Truef(t, followed, "what follows the shared channel's %s must come before it is handled", tc.name)
			_, err := orderbook.Get(ex.Name, s.Pairs[0], asset.Margin)
			if tc.valid {
				assert.NoErrorf(t, err, "a margin book REST has loaded since the shared channel's %s should stay valid", tc.name)
			} else {
				assert.ErrorIsf(t, err, errWebsocketBookNotUpdated, "a margin book its own channel loaded, changed by the shared channel's older %s, should be invalidated", tc.name)
			}
			book, err := orderbook.Get(ex.Name, s.Pairs[0], asset.Spot)
			require.NoErrorf(t, err, "spot's book must stay valid once its channel's %s is handled", tc.name)
			bids := make([]float64, len(book.Bids))
			for i := range book.Bids {
				bids[i] = book.Bids[i].Price
			}
			assert.Equalf(t, tc.spotBids, bids, "spot's book should hold its channel's bids once its %s is handled", tc.name)
		})
	}
}

func TestWebsocketLoadBook(t *testing.T) {
	t.Parallel()
	for a, tc := range testConfiguredPairs {
		t.Run(a.String(), func(t *testing.T) {
			t.Parallel()
			ex, _ := newChannelTestExchange(t)
			require.NoError(t, ex.CurrencyPairs.StoreFormat(asset.Spot, &currency.PairFormat{Delimiter: "/"}, true), "StoreFormat must set the spot format")
			book := &orderbook.Book{
				Exchange: ex.Name, Pair: tc.p, Asset: a, LastUpdated: time.UnixMilli(1792128962861),
				Bids: orderbook.Levels{{Price: 100, Amount: 1}}, Asks: orderbook.Levels{{Price: 101, Amount: 1}},
			}
			require.NoError(t, ex.wsLoadBook(t.Context(), book), "wsLoadBook must not error")
			got, err := ex.Websocket.Orderbook.GetOrderbook(tc.p, a)
			require.NoError(t, err, "GetOrderbook must not error")
			assert.Equal(t, tc.exp, got.Pair, "wsLoadBook should load the book under its configured pair")
			assert.Equal(t, orderbook.Levels{{Price: 100, Amount: 1}}, got.Bids, "wsLoadBook should load the book's bids")
			assert.Equal(t, orderbook.Levels{{Price: 101, Amount: 1}}, got.Asks, "wsLoadBook should load the book's asks")
		})
	}
	t.Run("a missing pair store", func(t *testing.T) {
		t.Parallel()
		ex, _ := newChannelTestExchange(t)
		ex.CurrencyPairs.Delete(asset.Spot)
		book := &orderbook.Book{Exchange: ex.Name, Pair: currency.NewBTCUSD(), Asset: asset.Spot, LastUpdated: time.UnixMilli(1792128962861)}
		assert.ErrorIs(t, ex.wsLoadBook(t.Context(), book), currency.ErrAssetNotFound, "wsLoadBook should report a missing pair store")
		_, err := ex.Websocket.Orderbook.GetOrderbook(currency.NewBTCUSD(), asset.Spot)
		assert.ErrorIs(t, err, orderbook.ErrDepthNotFound, "wsLoadBook should not load a book whose pair it cannot write")
		assert.Equal(t, currency.NewBTCUSD(), book.Pair, "wsLoadBook should leave a pair it cannot write as it was, for margin's to copy")
	})
}

func TestWebsocketEventTime(t *testing.T) {
	t.Parallel()
	sent := time.UnixMilli(1792128962861)
	assert.Equal(t, sent, wsEventTime(types.Time(sent)), "wsEventTime should return when Bitfinex sent the event")
	before := time.Now()
	assert.WithinRange(t, wsEventTime(types.Time{}), before, time.Now(), "wsEventTime should return the time now for an event without its time")
}

func TestWebsocketHandleChecksum(t *testing.T) { //nolint:tparallel // Other tests sharing the CPU could push this one past its time limits, so only its cases run in parallel
	ex, test := newChannelTestExchange(t)
	scripted := &scriptedConnection{Connection: test}
	conn := &stateConnection{Connection: scripted}
	require.Empty(t, replayFixtureChannel(t, ex, conn, "book:fUSD:R0"), "the book's frames must be handled without error")
	var confirmed wsEvent
	require.NoError(t, json.Unmarshal(mustPublicFixture(t).subscribed["book:fUSD:R0"], &confirmed), "the fixture's channel ID must be read")
	frame := func(data string) []byte {
		return []byte("[" + strconv.FormatUint(confirmed.ChannelID, 10) + "," + data + "]")
	}
	s := ex.wsChannels.get(conn, confirmed.ChannelID)
	require.NotNil(t, s, "the book's channel must be confirmed")

	bookKey := key.PairAsset{Base: currency.USD.Item, Asset: asset.MarginFunding}

	err := ex.wsHandleChecksum(t.Context(), conn, s, frame(`"cs",12345,1792128962861`))
	require.ErrorIs(t, err, errChecksumMismatch, "a checksum the book cannot match must error")
	_, err = ex.Websocket.Orderbook.GetOrderbook(testFundingUSD, asset.MarginFunding)
	assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "a book failing its checksum should be invalidated")
	// The connection is closed and has no reply to the unsubscribe request, so resubscribing fails, and lets the book's next
	// failure try again
	waitForRenewals(t, ex)
	assert.Len(t, scripted.sent, 1, "a book failing its checksum should have its channel resubscribed")
	assert.False(t, ex.wsBookResync.pending(bookKey), "a failed resubscription should not leave the book awaiting a snapshot")
	err = ex.wsHandleChecksum(t.Context(), conn, s, frame(`"cs",0,1792128962862`))
	assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "a checksum of a book left invalid should report it, whatever the checksum")
	waitForRenewals(t, ex)
	assert.Len(t, scripted.sent, 2, "a checksum of a book left invalid should resubscribe it again, whatever the checksum")

	_, started := ex.wsBookResync.start(bookKey)
	require.True(t, started, "start must mark the book as resubscribing")
	assert.NoError(t, ex.wsHandleChecksum(t.Context(), conn, s, frame(`"cs",12345,1792128962863`)), "a checksum awaiting the book's fresh snapshot should be skipped")
	assert.Len(t, scripted.sent, 2, "a checksum awaiting the book's fresh snapshot should not resubscribe the book again")
	assert.NoError(t, ex.wsHandleData(t.Context(), conn, frame(`[5148998794,2,0,1],1792128962864`)), "an update awaiting the book's fresh snapshot should be dropped")
	_, started = ex.wsBookResync.start(bookKey)
	assert.False(t, started, "a book awaiting its snapshot should not be resubscribed twice")

	for _, f := range mustPublicFixture(t).frames["book:fUSD:R0"] {
		require.NoError(t, ex.wsHandleData(t.Context(), conn, f), "the book's frames must be handled without error once resubscribed")
	}
	_, err = ex.Websocket.Orderbook.GetOrderbook(testFundingUSD, asset.MarginFunding)
	assert.NoError(t, err, "a fresh snapshot should restore the book")

	t.Run("a checksum that is not a number", func(t *testing.T) {
		t.Parallel()
		ex, conn := newChannelTestExchange(t)
		assert.ErrorIs(t, ex.wsHandleChecksum(t.Context(), conn, fixtureSubscription(t, "book:tBTCUSD:R0"), []byte(`[1,"cs","x",1792128962861]`)), json.ErrTupleElementType, "wsHandleChecksum should refuse a checksum that is not a number")
	})
	t.Run("a checksum before the book's snapshot", func(t *testing.T) {
		t.Parallel()
		ex, test := newChannelTestExchange(t)
		scripted := &scriptedConnection{Connection: test}
		conn := &stateConnection{Connection: scripted}
		s := fixtureSubscription(t, "book:tBTCUSD:R0")
		confirmChannel(t, ex.wsChannels, conn, 1, s)
		assert.ErrorIs(t, ex.wsHandleChecksum(t.Context(), conn, s, []byte(`[1,"cs",1,1792128962861]`)), orderbook.ErrDepthNotFound, "wsHandleChecksum should report a book without a snapshot")
		waitForRenewals(t, ex)
		assert.Empty(t, scripted.sent, "wsHandleChecksum should not renew the channel of a book whose snapshot is still to come")
	})
	renewed := []string{`{"event":"unsubscribe","chanId":1}`}
	for _, tc := range []struct {
		key, snapshot string
		err, invalid  error
		sent          []string
	}{
		{key: "book:tBTCUSD:R0", snapshot: `[[1,100,1],[2,101,-1]]`, err: errChecksumMismatch, invalid: orderbook.ErrOrderbookInvalid, sent: renewed},
		{key: "book:fUSD:R0", snapshot: `[[9,30,0.0002,-10],[8,2,0.0001,5]]`, err: errChecksumMismatch, invalid: orderbook.ErrOrderbookInvalid, sent: renewed},
		// Its bids share a rate, so the order the checksum takes them in is unknown
		{key: "book:fUSD:P0", snapshot: `[[0.0002,30,1,-10],[0.0002,2,1,-5],[0.0003,2,1,5]]`},
	} {
		t.Run("a negative checksum differing from "+tc.key, func(t *testing.T) {
			t.Parallel()
			ex, test := newChannelTestExchange(t)
			scripted := &scriptedConnection{Connection: test}
			conn := &stateConnection{Connection: scripted}
			s := fixtureSubscription(t, tc.key)
			confirmChannel(t, ex.wsChannels, conn, 1, s)
			frame := []byte(`[1,` + tc.snapshot + `,1792128962861]`)
			require.NoError(t, ex.wsHandleBook(t.Context(), conn, s, wsFrameData(frame), frame), "wsHandleBook must not error for a snapshot")
			assert.ErrorIs(t, ex.wsHandleChecksum(t.Context(), conn, s, []byte(`[1,"cs",-12345,1792128962863]`)), tc.err, "wsHandleChecksum should refuse a negative checksum only of a book it can check")
			waitForRenewals(t, ex)
			_, err := ex.Websocket.Orderbook.GetOrderbook(s.Pairs[0], s.Asset)
			assert.ErrorIs(t, err, tc.invalid, "wsHandleChecksum should invalidate only a book that does not give its checksum")
			assert.Equal(t, tc.sent, scripted.sent, "wsHandleChecksum should renew only the channel of a book that does not give its checksum")
		})
	}
	t.Run("a checksum awaiting a trading pair's fresh snapshot", func(t *testing.T) {
		t.Parallel()
		ex, conn := newChannelTestExchange(t)
		loadTestBook(t, ex, asset.Spot, false)
		startBookResync(t, ex.wsBookResync, testBitcoinBookKey)
		assert.NoError(t, ex.wsHandleChecksum(t.Context(), conn, fixtureSubscription(t, "book:tBTCUSD:R0"), []byte(`[1,"cs",0,1792128962863]`)), "wsHandleChecksum should skip a checksum awaiting the book's fresh snapshot")
		_, err := ex.Websocket.Orderbook.GetOrderbook(currency.NewBTCUSD(), asset.Spot)
		assert.NoError(t, err, "wsHandleChecksum should leave a book awaiting its fresh snapshot alone")
	})
	for _, tc := range []struct {
		name     string
		key      string
		snapshot string
		checked  string
		// levels is the length the channel asks for, if not the fixture's
		levels int
		// shared is whether margin's book shares spot's channel, stale the asset whose book differs from it, and lost the
		// one whose book is left invalid
		shared  bool
		stale   asset.Item
		lost    asset.Item
		err     error
		invalid []asset.Item
	}{
		{name: "orders both books hold", key: "book:tBTCUSD:R0", snapshot: `[[1,100,1],[2,101,-1]]`, checked: "1:1:2:-1", shared: true},
		{name: "aggregated levels both books hold", key: "book:tETHUSD:P0", snapshot: `[[100,1,1],[101,1,-1]]`, checked: "100:1:101:-1", shared: true},
		{name: "levels neither book of one level holds", key: "book:tETHUSD:P0", snapshot: `[[100,1,1],[101,1,-1]]`, checked: "100:1:101:-1:99:1:102:-1", levels: 1, shared: true},
		{name: "one level of a margin book left invalid", key: "book:tETHUSD:P0", snapshot: `[[100,1,1],[101,1,-1]]`, checked: "100:1:101:-1", levels: 1, shared: true, lost: asset.Margin, err: orderbook.ErrOrderbookInvalid, invalid: []asset.Item{asset.Spot, asset.Margin}},
		{name: "a spot book that differs", key: "book:tBTCUSD:R0", snapshot: `[[1,100,1],[2,101,-1]]`, checked: "1:1:2:-1", shared: true, stale: asset.Spot, err: errChecksumMismatch, invalid: []asset.Item{asset.Spot, asset.Margin}},
		{name: "an aggregated spot book that differs", key: "book:tETHUSD:P0", snapshot: `[[100,1,1],[101,1,-1]]`, checked: "100:1:101:-1", shared: true, stale: asset.Spot, err: errChecksumMismatch, invalid: []asset.Item{asset.Spot, asset.Margin}},
		{name: "a margin book that differs", key: "book:tBTCUSD:R0", snapshot: `[[1,100,1],[2,101,-1]]`, checked: "1:1:2:-1", shared: true, stale: asset.Margin, err: errChecksumMismatch, invalid: []asset.Item{asset.Spot, asset.Margin}},
		{name: "a spot book that differs beside a margin book of another channel", key: "book:tBTCUSD:R0", snapshot: `[[1,100,1],[2,101,-1]]`, checked: "1:1:2:-1", stale: asset.Spot, err: errChecksumMismatch, invalid: []asset.Item{asset.Spot}},
	} {
		t.Run("a checksum of "+tc.name, func(t *testing.T) {
			t.Parallel()
			ex, conn := newChannelTestExchange(t)
			s := subscribeFixtureChannel(t, ex, conn, tc.key)
			if tc.levels != 0 {
				s.Levels = tc.levels
			}
			shared := map[string]*subscription.Subscription{s.QualifiedChannel: s}
			ex.wsSharedChannels.set(shared)
			frame := []byte(`[1,` + tc.snapshot + `,1792128962861]`)
			require.NoError(t, ex.wsHandleBook(t.Context(), conn, s, wsFrameData(frame), frame), "wsHandleBook must not error for a snapshot")
			if !tc.shared {
				ex.wsSharedChannels.set(nil)
			}
			if tc.stale != asset.Empty {
				require.NoError(t, ex.Websocket.Orderbook.Update(t.Context(), &orderbook.Update{
					Pair: s.Pairs[0], Asset: tc.stale, UpdateTime: time.UnixMilli(1792128962862), Action: orderbook.UpdateOrInsertAction, Bids: orderbook.Levels{{ID: 3, Price: 99, Amount: 1}},
				}), "Update must not error")
			}
			if tc.lost != asset.Empty {
				require.NoError(t, ex.Websocket.Orderbook.InvalidateOrderbook(s.Pairs[0], tc.lost), "InvalidateOrderbook must not error")
			}
			err := ex.wsHandleChecksum(t.Context(), conn, s, []byte(`[1,"cs",`+strconv.FormatUint(uint64(crc32.ChecksumIEEE([]byte(tc.checked))), 10)+`,1792128962863]`))
			require.ErrorIs(t, err, tc.err, "wsHandleChecksum must return the expected error")
			waitForRenewals(t, ex)
			var invalid []asset.Item
			for _, a := range []asset.Item{asset.Spot, asset.Margin} {
				if _, err := ex.Websocket.Orderbook.GetOrderbook(s.Pairs[0], a); err != nil {
					invalid = append(invalid, a)
				}
			}
			assert.Equal(t, tc.invalid, invalid, "wsHandleChecksum should invalidate the books sharing a channel together, and no other")
		})
	}
}

func TestWebsocketChecksumMarginBookMissing(t *testing.T) {
	// Not parallel, as other tests sharing the CPU could push it past its time limits
	ex, test := newChannelTestExchange(t)
	scripted := &scriptedConnection{Connection: test}
	conn := &stateConnection{Connection: scripted}
	s := subscribeFixtureChannel(t, ex, conn, "book:tBTCUSD:R0")
	channelID, ok := ex.wsChannels.idOf(conn, s)
	require.True(t, ok, "the book's channel must be confirmed")
	id := strconv.FormatUint(channelID, 10)
	frame := func(data string) []byte { return []byte("[" + id + "," + data + "]") }
	require.NoError(t, ex.wsHandleData(t.Context(), conn, frame(`[[1,100,1],[2,101,-1]],1792128962861`)), "a snapshot must load")
	book, err := ex.Websocket.Orderbook.GetOrderbook(currency.NewBTCUSD(), asset.Spot)
	require.NoError(t, err, "GetOrderbook must not error")
	// Margin enables the pair once the channel has sent its snapshot
	s.QualifiedChannel = "book:tBTCUSD:R0"
	ex.wsSharedChannels.set(map[string]*subscription.Subscription{s.QualifiedChannel: s})
	checksum := strconv.FormatUint(uint64(bookChecksum(book, true)), 10)
	err = ex.wsHandleData(t.Context(), conn, frame(`"cs",`+checksum+`,1792128962862`))
	require.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "a checksum for a margin book without a snapshot must call for one")
	assert.ErrorIs(t, err, orderbook.ErrDepthNotFound, "a checksum for a margin book without a snapshot should report it missing")
	_, err = ex.Websocket.Orderbook.GetOrderbook(currency.NewBTCUSD(), asset.Spot)
	assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the spot book should await the snapshot margin's missing book needs")
	waitForRenewals(t, ex)
	assert.Equal(t, []string{`{"event":"unsubscribe","chanId":` + id + `}`}, scripted.sent, "a request to unsubscribe the books' channel should start its renewal for that snapshot")
}

func TestWebsocketCheckBook(t *testing.T) {
	t.Parallel()
	ex, _ := newChannelTestExchange(t)
	p := currency.NewBTCUSD()
	orders, levels := crc32.ChecksumIEEE([]byte("1:0.5:2:-0.25")), crc32.ChecksumIEEE([]byte("100:0.5:101:-0.25"))
	assert.ErrorIs(t, ex.wsCheckBook(p, asset.Spot, true, 25, orders), orderbook.ErrDepthNotFound, "wsCheckBook should report a book that is not loaded")
	require.NoError(t, ex.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
		Exchange: ex.Name, Pair: p, Asset: asset.Spot, PriceDuplication: true, LastUpdated: time.UnixMilli(1792128962861),
		Bids: orderbook.Levels{{ID: 1, Price: 100, Amount: 0.5}}, Asks: orderbook.Levels{{ID: 2, Price: 101, Amount: 0.25}},
	}), "LoadSnapshot must not error")
	assert.NoError(t, ex.wsCheckBook(p, asset.Spot, true, 25, orders), "wsCheckBook should accept the checksum of a book's orders")
	assert.NoError(t, ex.wsCheckBook(p, asset.Spot, false, 25, levels), "wsCheckBook should accept the checksum of a book's levels")
	err := ex.wsCheckBook(p, asset.Spot, true, 25, levels)
	assert.ErrorIs(t, err, errChecksumMismatch, "wsCheckBook should refuse a checksum the book does not give")
	assert.ErrorContains(t, err, "Bitfinex sent "+strconv.FormatUint(uint64(levels), 10)+", the book gives "+strconv.FormatUint(uint64(orders), 10), "wsCheckBook should report both checksums")
	assert.ErrorIs(t, ex.wsCheckBook(p, asset.Spot, true, 25, 0), errChecksumMismatch, "wsCheckBook should refuse a checksum of zero the book does not give")
	require.NoError(t, ex.Websocket.Orderbook.InvalidateOrderbook(p, asset.Spot), "InvalidateOrderbook must not error")
	for _, length := range []int{25, 1} {
		t.Run("a book left invalid on a channel of length "+strconv.Itoa(length), func(t *testing.T) {
			t.Parallel()
			assert.ErrorIs(t, ex.wsCheckBook(p, asset.Spot, true, length, orders), orderbook.ErrOrderbookInvalid, "wsCheckBook should report a book left invalid")
		})
	}

	bids := orderbook.Levels{{ID: 1, Price: 0.0002, Period: 2, Amount: 10}, {ID: 2, Price: 0.0001, Period: 2, Amount: 5}}
	asks := orderbook.Levels{{ID: 3, Price: 0.0003, Period: 2, Amount: 10}, {ID: 4, Price: 0.0004, Period: 2, Amount: 5}}
	// A bid can share an ask's rate, and rates as close as these bids' are levels of their own
	closeBids := orderbook.Levels{{ID: 1, Price: 0.00015110000000000001, Period: 2, Amount: 10}, {ID: 2, Price: 0.0001511, Period: 2, Amount: 5}}
	closeAsks := orderbook.Levels{{ID: 3, Price: 0.0001511, Period: 2, Amount: 10}, {ID: 4, Price: 0.0004, Period: 2, Amount: 5}}
	sharedBids := orderbook.Levels{{ID: 1, Price: 0.0002, Period: 2, Amount: 10}, {ID: 2, Price: 0.0002, Period: 30, Amount: 5}}
	sharedAsks := orderbook.Levels{{ID: 3, Price: 0.0003, Period: 2, Amount: 10}, {ID: 4, Price: 0.0003, Period: 30, Amount: 5}}
	for _, tc := range []struct {
		name       string
		p          currency.Pair
		a          asset.Item
		bids, asks orderbook.Levels
		raw        bool
		// levels is the length the channel asks for, or 0 for Bitfinex's own
		levels int
		// rest is whether REST loads the book, with raw offers even on an aggregated channel
		rest bool
		// sum is the text whose checksum the book gives, and err what any other checksum returns
		sum string
		err error
	}{
		{name: "funding bids sharing a rate without asks", p: testFundingUSD, a: asset.MarginFunding, bids: sharedBids, sum: "0.0002:-10:0.0002:-5"},
		{name: "funding asks sharing a rate without bids", p: testFundingUSD, a: asset.MarginFunding, asks: sharedAsks, sum: "0.0003:10:0.0003:5"},
		{name: "funding bids sharing a rate beside asks that do not", p: testFundingUSD, a: asset.MarginFunding, bids: sharedBids, asks: asks, sum: "0.0002:-10:0.0003:10:0.0002:-5:0.0004:5"},
		{name: "funding asks sharing a rate beside bids that do not", p: testFundingUSD, a: asset.MarginFunding, bids: bids, asks: sharedAsks, sum: "0.0002:-10:0.0003:10:0.0001:-5:0.0003:5"},
		{name: "funding bids and asks sharing rates", p: testFundingUSD, a: asset.MarginFunding, bids: sharedBids, asks: sharedAsks, sum: "0.0002:-10:0.0003:10:0.0002:-5:0.0003:5"},
		{name: "a funding book without levels", p: testFundingUSD, a: asset.MarginFunding, err: errChecksumMismatch},
		{name: "funding levels at rates of their own", p: testFundingUSD, a: asset.MarginFunding, bids: bids, asks: asks, sum: "0.0002:-10:0.0003:10:0.0001:-5:0.0004:5", err: errChecksumMismatch},
		{name: "funding levels at rates of their own on each side", p: testFundingUSD, a: asset.MarginFunding, bids: closeBids, asks: closeAsks, sum: "0.00015110000000000001:-10:0.0001511:10:0.0001511:-5:0.0004:5", err: errChecksumMismatch},
		{name: "funding offers sharing rates", p: testFundingUSD, a: asset.MarginFunding, bids: sharedBids, asks: sharedAsks, raw: true, sum: "1:-10:3:10:2:-5:4:5", err: errChecksumMismatch},
		{name: "funding offers sharing rates that REST loaded", p: testFundingUSD, a: asset.MarginFunding, bids: sharedBids, asks: sharedAsks, rest: true, sum: "0.0002:-10:0.0003:10:0.0002:-5:0.0003:5", err: errChecksumMismatch},
		{name: "a trading pair's bids sharing a price without asks", p: p, a: asset.Spot, bids: sharedBids, sum: "0.0002:10:0.0002:5", err: errChecksumMismatch},
		{name: "a trading pair's levels sharing prices", p: p, a: asset.Spot, bids: sharedBids, asks: sharedAsks, sum: "0.0002:10:0.0003:-10:0.0002:5:0.0003:-5", err: errChecksumMismatch},
		{name: "a trading pair's order a side of a book of one level", p: p, a: asset.Spot, bids: bids[:1], asks: asks[:1], raw: true, levels: 1, sum: "1:10:3:-10"},
		{name: "a funding offer a side of a book of one level", p: testFundingUSD, a: asset.MarginFunding, bids: bids[:1], asks: asks[:1], raw: true, levels: 1, sum: "1:-10:3:10"},
		{name: "a funding level a side of a book of one level", p: testFundingUSD, a: asset.MarginFunding, bids: bids[:1], asks: asks[:1], levels: 1, sum: "0.0002:-10:0.0003:10"},
		{name: "a funding offer a side that REST loaded", p: testFundingUSD, a: asset.MarginFunding, bids: bids[:1], asks: asks[:1], raw: true, levels: 1, rest: true, sum: "1:-10:3:10", err: errChecksumMismatch},
		{name: "a trading pair's order a side of a longer book", p: p, a: asset.Spot, bids: bids[:1], asks: asks[:1], raw: true, levels: 100, sum: "1:10:3:-10", err: errChecksumMismatch},
		{name: "a trading pair's margin levels sharing prices", p: p, a: asset.Margin, bids: sharedBids, asks: sharedAsks, sum: "0.0002:10:0.0003:-10:0.0002:5:0.0003:-5", err: errChecksumMismatch},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex, _ := newChannelTestExchange(t)
			book := &orderbook.Book{
				Exchange: ex.Name, Pair: tc.p, Asset: tc.a, PriceDuplication: true, IsFundingRate: tc.a == asset.MarginFunding,
				LastUpdated: time.UnixMilli(1792128962861), Bids: tc.bids, Asks: tc.asks,
			}
			require.NoError(t, ex.Websocket.Orderbook.LoadSnapshot(t.Context(), book), "LoadSnapshot must not error")
			if tc.rest {
				require.NoError(t, book.Process(), "Process must not error")
			}
			assert.NoError(t, ex.wsCheckBook(tc.p, tc.a, tc.raw, tc.levels, crc32.ChecksumIEEE([]byte(tc.sum))), "wsCheckBook should accept the checksum the book gives")
			assert.ErrorIs(t, ex.wsCheckBook(tc.p, tc.a, tc.raw, tc.levels, 1), tc.err, "wsCheckBook should refuse another checksum of a book it can check")
		})
	}
}

func TestSharesRate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		size int
		// same is the index of the level at the rate of the one before it, if not 0
		same int
		exp  bool
	}{
		{name: "no levels"},
		{name: "a single level", size: 1},
		{name: "levels at rates of their own", size: 30},
		{name: "the top two levels at one rate", size: 30, same: 1, exp: true},
		{name: "the last two levels of a short side at one rate", size: 3, same: 2, exp: true},
		{name: "the last level a checksum covers and the next at one rate", size: 30, same: 25, exp: true},
		{name: "two levels past a checksum's at one rate", size: 30, same: 26},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			levels := make(orderbook.Levels, tc.size)
			for i := range levels {
				levels[i].Price = float64(i + 1)
			}
			if tc.same != 0 {
				levels[tc.same].Price = levels[tc.same-1].Price
			}
			assert.Equal(t, tc.exp, sharesRate(levels), "sharesRate should find levels at one rate only where a checksum covers one of them")
		})
	}
}

func TestBookChecksum(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		book *orderbook.Book
		raw  bool
		exp  string
	}{
		{
			name: "raw trading book",
			book: &orderbook.Book{
				Bids: orderbook.Levels{{ID: 9, Price: 100, Amount: 1}, {ID: 2, Price: 100, Amount: 2}, {ID: 5, Price: 99, Amount: 0.5}},
				Asks: orderbook.Levels{{ID: 7, Price: 101, Amount: 0.0000001}},
			},
			raw: true,
			exp: "2:2:7:-1e-7:9:1:5:0.5",
		},
		{
			name: "raw trading book with orders sharing prices out of order",
			book: &orderbook.Book{
				Bids: orderbook.Levels{{ID: 5, Price: 100, Amount: 1}, {ID: 9, Price: 100, Amount: 2}, {ID: 2, Price: 100, Amount: 3}},
				Asks: orderbook.Levels{{ID: 6, Price: 101, Amount: 4}, {ID: 8, Price: 101, Amount: 5}, {ID: 3, Price: 101, Amount: 6}, {ID: 1, Price: 102, Amount: 7}},
			},
			raw: true,
			exp: "2:3:3:-6:5:1:6:-4:9:2:8:-5:1:-7",
		},
		{
			name: "aggregated trading book",
			book: &orderbook.Book{
				Bids: orderbook.Levels{{Price: 2447.4, Amount: 0.0011}},
				Asks: orderbook.Levels{{Price: 2447.7, Amount: 1e21}, {Price: 2447.8, Amount: 0.000001}},
			},
			exp: "2447.4:0.0011:2447.7:-1e+21:2447.8:-0.000001",
		},
		{
			name: "raw funding book",
			book: &orderbook.Book{
				IsFundingRate: true,
				Bids:          orderbook.Levels{{ID: 8, Price: 0.0002, Period: 30, Amount: 10}, {ID: 4, Price: 0.0002, Period: 2, Amount: 5}},
				Asks:          orderbook.Levels{{ID: 6, Price: 0.0001, Period: 2, Amount: 1.5e-7}},
			},
			raw: true,
			exp: "4:-5:6:1.5e-7:8:-10",
		},
		{
			name: "aggregated funding book",
			book: &orderbook.Book{
				IsFundingRate: true,
				Bids:          orderbook.Levels{{ID: 2, Price: 0.0002, Period: 30, Amount: 10}, {ID: 1, Price: 0.0002, Period: 2, Amount: 5}},
				Asks:          orderbook.Levels{{ID: 3, Price: 0.00000012, Period: 2, Amount: 1}},
			},
			exp: "0.0002:-10:1.2e-7:1:0.0002:-5",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, crc32.ChecksumIEEE([]byte(tc.exp)), bookChecksum(tc.book, tc.raw), "bookChecksum should checksum the top levels as Bitfinex does")
		})
	}

	deep := &orderbook.Book{}
	for i := range 30 {
		deep.Bids = append(deep.Bids, orderbook.Level{ID: int64(100 - i), Price: 100, Amount: 1})
		deep.Asks = append(deep.Asks, orderbook.Level{ID: int64(200 + i), Price: float64(101 + i), Amount: 1})
	}
	exp := make([]byte, 0, 25*24)
	for i := range 25 {
		exp = append(exp, []byte(strconv.Itoa(71+i)+":1:"+strconv.Itoa(200+i)+":-1:")...)
	}
	assert.Equal(t, crc32.ChecksumIEEE(exp[:len(exp)-1]), bookChecksum(deep, true), "bookChecksum should take the 25 lowest IDs of the orders sharing a price, from beyond the top 25 too")
}

func TestAppendJavaScriptNumber(t *testing.T) {
	t.Parallel()
	for f, exp := range map[float64]string{
		0: "0", 82191: "82191", -0.0002: "-0.0002", 0.000001: "0.000001", 1e-7: "1e-7", 1.5e-7: "1.5e-7", -9.99e-7: "-9.99e-7",
		1e20: "100000000000000000000", 1e21: "1e+21", 1.5e22: "1.5e+22", 0.00013122534246575346: "0.00013122534246575346", 1e-100: "1e-100",
	} {
		t.Run(strconv.FormatFloat(f, 'g', -1, 64), func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, exp, string(appendJavaScriptNumber(nil, f)), "appendJavaScriptNumber should write %v as JavaScript does", f)
		})
	}
	for f, exp := range map[float64]string{0: "0", 82191: "82191", 1e-7: "1e-7"} {
		for _, held := range []string{"x:", "2e-7:"} {
			t.Run(held+exp, func(t *testing.T) {
				t.Parallel()
				assert.Equalf(t, held+exp, string(appendJavaScriptNumber([]byte(held), f)), "appendJavaScriptNumber should append %v to what the buffer holds, leaving an exponent there alone", f)
			})
		}
	}
}

var (
	testBitcoinBookKey = key.PairAsset{Base: currency.BTC.Item, Quote: currency.USD.Item, Asset: asset.Spot}
	// testOtherBookKeys are the keys of books differing from testBitcoinBookKey's in one respect each
	testOtherBookKeys = map[string]key.PairAsset{
		"another base":  {Base: currency.ETH.Item, Quote: currency.USD.Item, Asset: asset.Spot},
		"another quote": {Base: currency.BTC.Item, Quote: currency.EUR.Item, Asset: asset.Spot},
		"another asset": {Base: currency.BTC.Item, Quote: currency.USD.Item, Asset: asset.Margin},
	}
)

func startBookResync(t *testing.T, r *wsBookResync, bookKey key.PairAsset) uint64 {
	t.Helper()
	n, ok := r.start(bookKey)
	require.True(t, ok, "start must start a resync of a book without one pending")
	return n
}

func startOtherBookResyncs(t *testing.T, r *wsBookResync) {
	t.Helper()
	for _, other := range testOtherBookKeys {
		startBookResync(t, r, other)
	}
}

func TestNewWebsocketBookResync(t *testing.T) {
	t.Parallel()
	r := newWebsocketBookResync()
	require.NotNil(t, r, "newWebsocketBookResync must return resyncs")
	assert.NotNil(t, r.books, "newWebsocketBookResync should return resyncs ready to hold a book")
	assert.Empty(t, r.books, "newWebsocketBookResync should hold no book")
	assert.Zero(t, r.last, "newWebsocketBookResync should have numbered no resync")
}

func TestWebsocketBookResyncStart(t *testing.T) {
	t.Parallel()
	r := newWebsocketBookResync()
	assert.Equal(t, uint64(1), startBookResync(t, r, testBitcoinBookKey), "start should number the first resync 1")
	n, ok := r.start(testBitcoinBookKey)
	assert.False(t, ok, "start should not start a second resync of a book awaiting its snapshot")
	assert.Zero(t, n, "start should not number a resync it does not start")
	r.finish(testBitcoinBookKey)
	assert.Equal(t, uint64(2), startBookResync(t, r, testBitcoinBookKey), "start should number a later resync of the book anew")
	for name, other := range testOtherBookKeys {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newWebsocketBookResync()
			startBookResync(t, r, testBitcoinBookKey)
			assert.Equalf(t, uint64(2), startBookResync(t, r, other), "start should number the resync of a book of %s apart", name)
		})
	}
	t.Run("every book at once", func(t *testing.T) {
		t.Parallel()
		r := newWebsocketBookResync()
		n := startBookResync(t, r, testBitcoinBookKey)
		for name, other := range testOtherBookKeys {
			n++
			assert.Equalf(t, n, startBookResync(t, r, other), "start should number the resync of a book of %s after those pending", name)
		}
	})
}

func TestWebsocketBookResyncAbandon(t *testing.T) {
	t.Parallel()
	r := newWebsocketBookResync()
	first := startBookResync(t, r, testBitcoinBookKey)
	r.abandon(testBitcoinBookKey, first)
	assert.False(t, r.pending(testBitcoinBookKey), "abandon should end the book's resync")
	later := startBookResync(t, r, testBitcoinBookKey)
	r.abandon(testBitcoinBookKey, first)
	assert.True(t, r.pending(testBitcoinBookKey), "abandon should leave a later resync of the book alone")
	r.abandon(testBitcoinBookKey, later)
	assert.False(t, r.pending(testBitcoinBookKey), "abandon should end the later resync by its own number")
	for name, other := range testOtherBookKeys {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newWebsocketBookResync()
			n := startBookResync(t, r, testBitcoinBookKey)
			startOtherBookResyncs(t, r)
			r.abandon(testBitcoinBookKey, n)
			assert.Truef(t, r.pending(other), "abandon should leave the resync of a book of %s alone", name)
		})
	}
}

func TestWebsocketBookResyncPending(t *testing.T) {
	t.Parallel()
	r := newWebsocketBookResync()
	assert.False(t, r.pending(testBitcoinBookKey), "pending should not report a book without a resync")
	startBookResync(t, r, testBitcoinBookKey)
	assert.True(t, r.pending(testBitcoinBookKey), "pending should report a book awaiting its fresh snapshot")
	for name, other := range testOtherBookKeys {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			assert.Falsef(t, r.pending(other), "pending should not report a book of %s", name)
		})
	}
}

func TestWebsocketBookResyncFinish(t *testing.T) {
	t.Parallel()
	r := newWebsocketBookResync()
	startBookResync(t, r, testBitcoinBookKey)
	r.finish(testBitcoinBookKey)
	assert.False(t, r.pending(testBitcoinBookKey), "finish should forget the book's resync")
	r.finish(testBitcoinBookKey)
	assert.False(t, r.pending(testBitcoinBookKey), "finish should allow for a book without a resync")
	for name, other := range testOtherBookKeys {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newWebsocketBookResync()
			startBookResync(t, r, testBitcoinBookKey)
			startOtherBookResyncs(t, r)
			r.finish(testBitcoinBookKey)
			assert.Truef(t, r.pending(other), "finish should leave the resync of a book of %s alone", name)
		})
	}
}
