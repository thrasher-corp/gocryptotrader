package okx

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"hash/crc32"
	"maps"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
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
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	gctlog "github.com/thrasher-corp/gocryptotrader/log"
	"github.com/thrasher-corp/gocryptotrader/types"
)

var (
	websocketFuturesPair         = currency.NewPairWithDelimiter("BTC", "USD-261127", currency.DashDelimiter)
	websocketOptionPair          = currency.NewPairWithDelimiter("BTC", "USD-261127-71000-P", currency.DashDelimiter)
	incrementalOrderBookChannels = []string{channelOrderBooks, channelOrderBooksTBT, channelOrderBooks50TBT, channelOrderBooksRPI}
)

// newWebsocketHandlerExchange returns an exchange with the instruments the
// websocket fixtures push enabled, so pushes map to their assets
func newWebsocketHandlerExchange(t *testing.T) *Exchange {
	t.Helper()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	enableWebsocketTestPair(t, ex, asset.PerpetualSwap, perpetualSwapPair)
	enableWebsocketTestPair(t, ex, asset.Futures, websocketFuturesPair)
	enableWebsocketTestPair(t, ex, asset.Options, websocketOptionPair)
	return ex
}

// enableWebsocketTestPair makes a pair available and enabled for an asset
func enableWebsocketTestPair(t *testing.T, ex *Exchange, a asset.Item, p currency.Pair) {
	t.Helper()
	available, err := ex.CurrencyPairs.GetPairs(a, false)
	require.NoError(t, err, "GetPairs must not error")
	require.NoError(t, ex.CurrencyPairs.StorePairs(a, available.Add(p), false), "StorePairs must not error")
	require.NoError(t, ex.CurrencyPairs.EnablePair(a, p), "EnablePair must not error")
}

// setWebsocketTestPairEnabled enables or disables mainPair for an asset, or the
// whole asset
func setWebsocketTestPairEnabled(t *testing.T, ex *Exchange, a asset.Item, wholeAsset, enabled bool) {
	t.Helper()
	switch {
	case wholeAsset:
		require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(a, enabled), "SetAssetEnabled must not error")
	case enabled:
		require.NoError(t, ex.CurrencyPairs.EnablePair(a, mainPair), "EnablePair must not error")
	default:
		require.NoError(t, ex.CurrencyPairs.DisablePair(a, mainPair), "DisablePair must not error")
	}
}

// shallowOrderBookPush returns a snapshot of mainPair's book on an order book
// channel, as a channel pushing updates sends one with an action and a
// snapshot-only channel without
func shallowOrderBookPush(channel string) []byte {
	if channel == channelOrderBooks5 || channel == channelBBOTBT {
		return []byte(`{"arg":{"channel":"` + channel + `","instId":"BTC-USDT"},"data":[{"asks":[["101","1","0","1"]],"bids":[["100","1","0","1"]],"ts":"1659792392590","seqId":10}]}`)
	}
	return []byte(`{"arg":{"channel":"` + channel + `","instId":"BTC-USDT"},"action":"snapshot","data":[{"asks":[["101","1","0","1"]],"bids":[["100","1","0","1"]],"ts":"1659792392590","prevSeqId":-1,"seqId":10}]}`)
}

// relayed drains and returns what the exchange relayed to its data handler
func relayed(ex *Exchange) []any {
	var got []any
	for len(ex.Websocket.DataHandler.C) > 0 {
		got = append(got, (<-ex.Websocket.DataHandler.C).Data)
	}
	return got
}

// relayPauseContext holds up the first read of its values once ready reports
// true, until it is resumed or ends: a relay reads its context's values as it
// sends, so a push's handling stops at its relay once its books are loaded
type relayPauseContext struct {
	context.Context //nolint:containedctx // relayPauseContext implements context.Context
	ready           func() bool
	paused          chan struct{}
	release         chan struct{}
	pause           sync.Once
	resumed         sync.Once
}

func (c *relayPauseContext) Value(key any) any {
	if c.ready() {
		c.pause.Do(func() {
			close(c.paused)
			select {
			case <-c.release:
			case <-c.Done():
			}
		})
	}
	return c.Context.Value(key)
}

// resume releases the read held up
func (c *relayPauseContext) resume() {
	c.resumed.Do(func() { close(c.release) })
}

// handleFixture feeds a fixture's frames through the frame router
func handleFixture(t *testing.T, ex *Exchange, fixture string) {
	t.Helper()
	testexch.FixtureToDataHandler(t, "testdata/websocket/"+fixture+".jsonl", func(ctx context.Context, b []byte) error {
		return ex.wsHandleData(ctx, nil, b)
	})
}

func TestPushAssets(t *testing.T) {
	t.Parallel()
	ex := newWebsocketHandlerExchange(t)
	for _, tc := range []struct {
		name   string
		arg    SubscriptionArgument
		exp    []asset.Item
		expErr error
	}{
		{name: "instrument type", arg: SubscriptionArgument{InstrumentType: instTypeSwap, InstrumentID: mainPair}, exp: []asset.Item{asset.PerpetualSwap}},
		{name: "instrument enabled on spot and margin", arg: SubscriptionArgument{InstrumentID: mainPair}, exp: []asset.Item{asset.Spot, asset.Margin}},
		{name: "unknown instrument type", arg: SubscriptionArgument{InstrumentType: "EVENTS"}, expErr: asset.ErrNotSupported},
		{name: "instrument not enabled", arg: SubscriptionArgument{InstrumentID: currency.NewPairWithDelimiter("XRP", "USDT", currency.DashDelimiter)}, expErr: asset.ErrNotEnabled},
		{name: "no instrument", arg: SubscriptionArgument{}, expErr: errMissingInstrumentID},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, err := ex.pushAssets(&tc.arg)
			require.ErrorIs(t, err, tc.expErr, "pushAssets must return the expected error")
			assert.Equal(t, tc.exp, got, "pushAssets should return the push's assets")
		})
	}
}

func TestWebsocketProcessTickers(t *testing.T) {
	t.Parallel()

	t.Run("live captures", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketHandlerExchange(t)
		handleFixture(t, ex, "tickers")
		spot := ticker.Price{
			Last: 61507.1, High: 61964.8, Low: 58768.1, Bid: 61507.7, BidSize: 0.75724859, Ask: 61507.8, AskSize: 0.30454134,
			BaseVolume: 8856.83260534, QuoteVolume: 536582858.8106283, Open: 59218.4, Pair: mainPair, ExchangeName: ex.Name,
			AssetType: asset.Spot, LastUpdated: time.UnixMilli(1795405194074),
		}
		margin := spot
		margin.AssetType = asset.Margin
		exp := []any{
			[]ticker.Price{spot, margin},
			[]ticker.Price{{
				Last: 61479.8, High: 61943, Low: 58731, Bid: 61479.8, BidSize: 753.95, Ask: 61479.9, AskSize: 385.53, BaseVolume: 123998.2135,
				Open: 59187.4, Pair: perpetualSwapPair, ExchangeName: ex.Name, AssetType: asset.PerpetualSwap, LastUpdated: time.UnixMilli(1795405194074),
			}},
			[]ticker.Price{{
				Last: 61380.1, High: 61840.6, Low: 58603.8, Bid: 61383.6, BidSize: 383.7, Ask: 61383.7, AskSize: 2.9, BaseVolume: 7434.4158,
				Open: 59045.2, Pair: currency.NewPairWithDelimiter("BTC", "USD-SWAP", currency.DashDelimiter), ExchangeName: ex.Name,
				AssetType: asset.PerpetualSwap, LastUpdated: time.UnixMilli(1795405194070),
			}},
			[]ticker.Price{{
				Last: 61516.1, High: 61837.1, Low: 58673.9, Bid: 61417.1, BidSize: 5.5, Ask: 61444.3, AskSize: 0.2, BaseVolume: 29.2631,
				Open: 59139.7, Pair: websocketFuturesPair, ExchangeName: ex.Name, AssetType: asset.Futures, LastUpdated: time.UnixMilli(1795405194072),
			}},
		}
		assert.Equal(t, exp, relayed(ex), "each ticker push should relay its processed tickers")
	})

	t.Run("instrument type on the argument", func(t *testing.T) {
		t.Parallel()
		// The fixture's third frame is constructed: OKX does not send instType on
		// this argument, and it selects the asset without the instrument lookup.
		// The swap's vol24h of 1170000 contracts is 1500 BTC at ctVal 100 USD, so
		// it carries a base volume and no quote volume, where spot and margin
		// carry both.
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		testexch.FixtureToDataHandler(t, "testdata/wsTickers.jsonl", func(ctx context.Context, b []byte) error { return ex.wsProcessTickers(ctx, b) })
		spot := ticker.Price{
			Last: 78000, High: 79000, Low: 76000, Bid: 77999, BidSize: 2, Ask: 78001, AskSize: 1, Open: 77000, BaseVolume: 5000,
			QuoteVolume: 400000000, Pair: mainPair, ExchangeName: ex.Name, AssetType: asset.Spot, LastUpdated: time.UnixMilli(1740394561685),
		}
		margin := spot
		margin.AssetType = asset.Margin
		constructed := spot
		constructed.LastUpdated = time.UnixMilli(1740394561687)
		exp := []any{
			[]ticker.Price{spot, margin},
			[]ticker.Price{{
				Last: 78000, High: 79000, Low: 76000, Bid: 77999, BidSize: 2, Ask: 78001, AskSize: 1, Open: 77000, BaseVolume: 1500,
				Pair: currency.NewPairWithDelimiter("BTC", "USD-SWAP", currency.DashDelimiter), ExchangeName: ex.Name,
				AssetType: asset.PerpetualSwap, LastUpdated: time.UnixMilli(1740394561686),
			}},
			[]ticker.Price{constructed},
		}
		assert.Equal(t, exp, relayed(ex), "each ticker should map its volumes and 24 hour prices for its assets")
	})

	t.Run("empty data relays nothing", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		for _, data := range []string{`[]`, `null`} {
			require.NoError(t, ex.wsProcessTickers(t.Context(), []byte(`{"arg":{"channel":"tickers","instType":"SPOT"},"data":`+data+`}`)), "empty ticker data must not error")
			assert.Empty(t, ex.Websocket.DataHandler.C, "empty ticker data should not be relayed")
		}
	})

	t.Run("relays the tickers of a batch which processed", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		err := ex.wsProcessTickers(t.Context(), []byte(`{"arg":{"channel":"tickers","instType":"SPOT"},"data":[{"instId":"BTC-USDT","askPx":"2","bidPx":"1"},{"instId":"ETH-USDT","askPx":"1","bidPx":"2"}]}`))
		require.Error(t, err, "a batch with a crossed ticker must error")
		got := relayed(ex)
		require.Len(t, got, 1, "the batch must be relayed once")
		prices, ok := got[0].([]ticker.Price)
		require.True(t, ok, "the batch must be relayed as processed tickers")
		require.Len(t, prices, 1, "only the ticker which processed must be relayed")
		// A ticker without a time is stamped when it is processed
		assert.WithinDuration(t, time.Now(), prices[0].LastUpdated, time.Minute, "the ticker should be stamped when processed")
		prices[0].LastUpdated = time.Time{}
		assert.Equal(t, ticker.Price{Bid: 1, Ask: 2, Pair: mainPair, ExchangeName: ex.Name, AssetType: asset.Spot}, prices[0], "only the ticker which processed should be relayed")
	})

	t.Run("unknown instrument type", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		err := ex.wsProcessTickers(t.Context(), []byte(`{"arg":{"channel":"tickers","instType":"EVENTS"},"data":[{"instId":"BTC-USDT"}]}`))
		require.ErrorIs(t, err, asset.ErrNotSupported, "an unknown instrument type must error")
		assert.Empty(t, ex.Websocket.DataHandler.C, "nothing should be relayed")
	})

	t.Run("pre-open instrument", func(t *testing.T) {
		t.Parallel()
		instrumentsPush := func(state string) string {
			return `{"arg":{"channel":"instruments","instType":"SPOT"},"data":[{"instType":"SPOT","instId":"BTC-USDT","instIdCode":31,"state":"` + state + `"}]}`
		}
		for _, tc := range []struct {
			name     string
			states   []string
			bid, ask float64
			expErr   error
		}{
			{name: "a crossed ticker is stored and relayed", states: []string{"preopen"}, bid: 101, ask: 99},
			{name: "a locked ticker is stored and relayed", states: []string{"preopen"}, bid: 100, ask: 100},
			{name: "a live instrument's locked ticker is refused", states: []string{"live"}, bid: 100, ask: 100, expErr: ticker.ErrBidEqualsAsk},
			{name: "an instrument which went live is refused a locked ticker", states: []string{"preopen", "live"}, bid: 100, ask: 100, expErr: ticker.ErrBidEqualsAsk},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				ex.Name = t.Name()
				for _, state := range tc.states {
					require.NoError(t, ex.wsHandleData(t.Context(), nil, []byte(instrumentsPush(state))), "the instruments push must not error")
				}
				relayed(ex)
				err := ex.wsProcessTickers(t.Context(), fmt.Appendf(nil, `{"arg":{"channel":"tickers","instId":"BTC-USDT"},"data":[{"instId":"BTC-USDT","bidPx":"%v","askPx":"%v","ts":"1700000001000"}]}`, tc.bid, tc.ask))
				require.ErrorIs(t, err, tc.expErr, "wsProcessTickers must return the expected error")
				if tc.expErr != nil {
					assert.Empty(t, relayed(ex), "a refused ticker should not be relayed")
					return
				}
				spot := ticker.Price{Bid: tc.bid, Ask: tc.ask, Pair: mainPair, ExchangeName: ex.Name, AssetType: asset.Spot, LastUpdated: time.UnixMilli(1700000001000), PreOpen: true}
				margin := spot
				margin.AssetType = asset.Margin
				assert.Equal(t, []any{[]ticker.Price{spot, margin}}, relayed(ex), "the pre-open ticker should be relayed for each asset")
				stored, err := ticker.GetTicker(ex.Name, mainPair, asset.Spot)
				require.NoError(t, err, "GetTicker must not error")
				assert.Equal(t, &spot, stored, "the pre-open ticker should be stored")
			})
		}
	})

	t.Run("pre-open at the ticker's time", func(t *testing.T) {
		t.Parallel()
		const switchTime int64 = 1700000001000
		instrumentsPush := func(state string) string {
			return fmt.Sprintf(`{"arg":{"channel":"instruments","instType":"SPOT"},"data":[{"instType":"SPOT","instId":"BTC-USDT","instIdCode":31,"state":%q,"openType":"call_auction","listTime":"1700000000000","contTdSwTime":"%d"}]}`, state, switchTime)
		}
		for _, tc := range []struct {
			name       string
			states     []string
			at         int64
			bid, ask   float64
			expPreOpen bool
			expErr     error
		}{
			{name: "an auction quote arriving after the live push is pre-open", states: []string{"preopen", "live"}, at: switchTime - 1, bid: 101, ask: 99, expPreOpen: true},
			{name: "a quote after the switch is live while the last push is pre-open", states: []string{"preopen"}, at: switchTime + 1, bid: 100, ask: 101},
			{name: "a locked quote after the switch is refused while the last push is pre-open", states: []string{"preopen"}, at: switchTime + 1, bid: 100, ask: 100, expErr: ticker.ErrBidEqualsAsk},
			{name: "a locked quote at the switch is refused", states: []string{"preopen"}, at: switchTime, bid: 100, ask: 100, expErr: ticker.ErrBidEqualsAsk},
			{name: "a locked quote before the switch is pre-open", states: []string{"preopen"}, at: switchTime - 1, bid: 100, ask: 100, expPreOpen: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				ex.Name = t.Name()
				for _, state := range tc.states {
					require.NoError(t, ex.wsHandleData(t.Context(), nil, []byte(instrumentsPush(state))), "the instruments push must not error")
				}
				relayed(ex)
				err := ex.wsProcessTickers(t.Context(), fmt.Appendf(nil, `{"arg":{"channel":"tickers","instId":"BTC-USDT"},"data":[{"instId":"BTC-USDT","bidPx":"%v","askPx":"%v","ts":"%d"}]}`, tc.bid, tc.ask, tc.at))
				require.ErrorIs(t, err, tc.expErr, "wsProcessTickers must return the expected error")
				if tc.expErr != nil {
					assert.Empty(t, relayed(ex), "a refused ticker should not be relayed")
					return
				}
				spot := ticker.Price{Bid: tc.bid, Ask: tc.ask, Pair: mainPair, ExchangeName: ex.Name, AssetType: asset.Spot, LastUpdated: time.UnixMilli(tc.at), PreOpen: tc.expPreOpen}
				margin := spot
				margin.AssetType = asset.Margin
				assert.Equal(t, []any{[]ticker.Price{spot, margin}}, relayed(ex), "the ticker should be relayed for each asset with the state at its time")
			})
		}
	})

	t.Run("pre-open until the listing time of an instrument without a continuous trading switch", func(t *testing.T) {
		t.Parallel()
		const listTime int64 = 1700000001000
		for _, tc := range []struct {
			name       string
			instType   string
			pair       currency.Pair
			assets     []asset.Item
			states     []string
			unlisted   bool
			at         int64
			bid, ask   float64
			expPreOpen bool
			expErr     error
		}{
			{name: "a crossed futures quote is pre-open while the last listing is, without a listing time", instType: instTypeFutures, pair: websocketFuturesPair, assets: []asset.Item{asset.Futures}, states: []string{"preopen"}, unlisted: true, at: listTime + 1, bid: 101, ask: 99, expPreOpen: true},
			{name: "a futures quote at its listing time is live while the last listing is pre-open", instType: instTypeFutures, pair: websocketFuturesPair, assets: []asset.Item{asset.Futures}, states: []string{"preopen"}, at: listTime, bid: 99, ask: 101},
			{name: "a locked futures quote after its listing time is refused while the last listing is pre-open", instType: instTypeFutures, pair: websocketFuturesPair, assets: []asset.Item{asset.Futures}, states: []string{"preopen"}, at: listTime + 1, bid: 100, ask: 100, expErr: ticker.ErrBidEqualsAsk},
			{name: "a crossed futures quote before its listing time arriving after the live push is pre-open", instType: instTypeFutures, pair: websocketFuturesPair, assets: []asset.Item{asset.Futures}, states: []string{"preopen", "live"}, at: listTime - 1, bid: 101, ask: 99, expPreOpen: true},
			{name: "a crossed swap quote before its listing time is pre-open", instType: instTypeSwap, pair: perpetualSwapPair, assets: []asset.Item{asset.PerpetualSwap}, states: []string{"live"}, at: listTime - 1, bid: 101, ask: 99, expPreOpen: true},
			{name: "a crossed spot quote before its listing time is pre-open", instType: instTypeSpot, pair: mainPair, assets: []asset.Item{asset.Spot, asset.Margin}, states: []string{"live"}, at: listTime - 1, bid: 101, ask: 99, expPreOpen: true},
			{name: "a crossed option quote after its listing time is pre-open while the last listing is", instType: instTypeOption, pair: websocketOptionPair, assets: []asset.Item{asset.Options}, states: []string{"preopen"}, at: listTime + 1, bid: 101, ask: 99, expPreOpen: true},
			{name: "a locked option quote before its listing time is refused once the option is live", instType: instTypeOption, pair: websocketOptionPair, assets: []asset.Item{asset.Options}, states: []string{"preopen", "live"}, at: listTime - 1, bid: 100, ask: 100, expErr: ticker.ErrBidEqualsAsk},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newWebsocketHandlerExchange(t)
				ex.Name = t.Name()
				listed := listTime
				if tc.unlisted {
					listed = 0
				}
				for _, state := range tc.states {
					push := fmt.Appendf(nil, `{"arg":{"channel":"instruments","instType":%q},"data":[{"instType":%q,"instId":%q,"instIdCode":31,"state":%q,"listTime":"%d","contTdSwTime":""}]}`, tc.instType, tc.instType, tc.pair, state, listed)
					require.NoError(t, ex.wsHandleData(t.Context(), nil, push), "the instruments push must not error")
				}
				relayed(ex)
				err := ex.wsProcessTickers(t.Context(), fmt.Appendf(nil, `{"arg":{"channel":"tickers","instId":%q},"data":[{"instId":%q,"instType":%q,"bidPx":"%v","askPx":"%v","ts":"%d"}]}`, tc.pair, tc.pair, tc.instType, tc.bid, tc.ask, tc.at))
				require.ErrorIs(t, err, tc.expErr, "wsProcessTickers must return the expected error")
				if tc.expErr != nil {
					assert.Empty(t, relayed(ex), "a refused ticker should not be relayed")
					return
				}
				exp := make([]ticker.Price, 0, len(tc.assets))
				for _, a := range tc.assets {
					exp = append(exp, ticker.Price{Bid: tc.bid, Ask: tc.ask, Pair: tc.pair, ExchangeName: ex.Name, AssetType: a, LastUpdated: time.UnixMilli(tc.at), PreOpen: tc.expPreOpen})
				}
				assert.Equal(t, []any{exp}, relayed(ex), "the ticker should be relayed with the state at its time")
			})
		}
	})

	t.Run("malformed push returns an error", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		assert.Error(t, ex.wsProcessTickers(t.Context(), []byte(`{"data":`)), "wsProcessTickers should report a malformed push")
	})
}

func TestWebsocketProcessCandles(t *testing.T) {
	t.Parallel()

	t.Run("live captures", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			fixture  string
			interval kline.Interval
			candles  []kline.Candle
		}{
			{"candle1m", kline.OneMin, []kline.Candle{
				{Time: time.UnixMilli(1795405200000), Open: 61502.4, High: 61502.4, Low: 61489.3, Close: 61491.4, Volume: 0.00161768},
				{Time: time.UnixMilli(1795405200000), Open: 61502.4, High: 61502.4, Low: 61400.1, Close: 61400.1, Volume: 9.40866285},
			}},
			{"candle1D", kline.OneDay, []kline.Candle{{Time: time.UnixMilli(1795363200000), Open: 60890.5, High: 61964.8, Low: 60380.8, Close: 61491.4, Volume: 3649.08289809}}},
			{"candle1s", kline.ThousandMilliseconds, []kline.Candle{{Time: time.UnixMilli(1795405496000), Open: 61294.1, High: 61294.1, Low: 61289.6, Close: 61289.7, Volume: 0.02483911}}},
		} {
			t.Run(tc.fixture, func(t *testing.T) {
				t.Parallel()
				ex := newWebsocketHandlerExchange(t)
				handleFixture(t, ex, tc.fixture)
				var exp []any
				for _, c := range tc.candles {
					for _, a := range []asset.Item{asset.Spot, asset.Margin} {
						exp = append(exp, kline.Item{Exchange: ex.Name, Pair: mainPair, Asset: a, Interval: tc.interval, Candles: []kline.Candle{c}})
					}
				}
				assert.Equal(t, exp, relayed(ex), "each candlestick should be relayed for every asset its instrument is enabled for")
			})
		}
	})

	t.Run("instrument type on the argument", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		require.NoError(t, ex.wsProcessCandles(t.Context(), []byte(`{"arg":{"channel":"candle1D","instType":"SPOT","instId":"BTC-USDT"},"data":[["1597026383085","8533.02","8553.74","8527.17","8548.26","45247","529.5858061"]]}`)), "wsProcessCandles must not error")
		exp := []any{kline.Item{
			Pair:     mainPair,
			Asset:    asset.Spot,
			Exchange: ex.Name,
			Interval: kline.OneDay,
			Candles:  []kline.Candle{{Time: time.UnixMilli(1597026383085), Open: 8533.02, Close: 8548.26, High: 8553.74, Low: 8527.17, Volume: 45247}},
		}}
		assert.Equal(t, exp, relayed(ex), "the candlestick should be relayed for the argument's instrument type")
	})

	t.Run("a derivative candlestick reports its base currency volume", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		require.NoError(t, ex.wsProcessCandles(t.Context(), []byte(`{"arg":{"channel":"candle1H","instType":"SWAP","instId":"BTC-USD-SWAP"},"data":[["1795410000000","61126.5","61717.8","60989","61563.7","172262.8","280.4185","17226280","1"]]}`)), "wsProcessCandles must not error")
		exp := []any{kline.Item{
			Pair:     btcUSDSwapPair,
			Asset:    asset.PerpetualSwap,
			Exchange: ex.Name,
			Interval: kline.OneHour,
			Candles:  []kline.Candle{{Time: time.UnixMilli(1795410000000), Open: 61126.5, High: 61717.8, Low: 60989, Close: 61563.7, Volume: 280.4185}},
		}}
		assert.Equal(t, exp, relayed(ex), "the candlestick should report volCcy, the base currency volume, rather than its contract count")
	})

	for _, tc := range []struct {
		name   string
		frame  string
		expErr error
	}{
		{"empty data", `{"arg":{"channel":"candle1D","instId":"BTC-USDT"},"data":[]}`, kline.ErrNoTimeSeriesDataToConvert},
		{"undocumented interval", `{"arg":{"channel":"candle1Y","instId":"BTC-USDT"},"data":[["1597026383085","1","1","1","1","1","1","1","0"]]}`, kline.ErrInvalidInterval},
		{"instrument not enabled", `{"arg":{"channel":"candle1D","instId":"XRP-USDT"},"data":[["1597026383085","1","1","1","1","1","1","1","0"]]}`, asset.ErrNotEnabled},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			require.ErrorIs(t, ex.wsProcessCandles(t.Context(), []byte(tc.frame)), tc.expErr, "wsProcessCandles must return the expected error")
			assert.Empty(t, ex.Websocket.DataHandler.C, "nothing should be relayed")
		})
	}

	t.Run("malformed push returns an error", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		assert.Error(t, ex.wsProcessCandles(t.Context(), []byte(`{"data":`)), "wsProcessCandles should report a malformed push")
	})
}

func TestRelayTrades(t *testing.T) {
	t.Parallel()
	trades := []trade.Data{{TID: "1", Exchange: "Okx", CurrencyPair: mainPair, AssetType: asset.Spot, Side: order.Buy, Price: 1, Amount: 1, Timestamp: time.UnixMilli(1795405194320)}}
	// The zero amount trade is rejected by the trade buffer, which shows the buffer was reached
	unsaveable := []trade.Data{{TID: "2", Exchange: "Okx", CurrencyPair: mainPair, AssetType: asset.Spot, Side: order.Buy, Price: 1, Timestamp: time.UnixMilli(1795405194320)}}
	// The trade buffer normalises a bid to a buy and gives the trade an ID in place
	unnormalised := []trade.Data{{TID: "3", Exchange: "Okx", CurrencyPair: mainPair, AssetType: asset.Spot, Side: order.Bid, Price: 1, Amount: 1, Timestamp: time.UnixMilli(1795405194320)}}
	for _, tc := range []struct {
		name           string
		feed, save     bool
		fullRelay      bool
		relayRoom      uint
		trades         []trade.Data
		expRelayed     []any
		expErrContains []string
		expBuffered    []bool
	}{
		{name: "trade feed", feed: true, trades: trades, expRelayed: []any{trades[0]}, expBuffered: []bool{false}},
		{name: "neither feed nor saving", trades: trades, expBuffered: []bool{false}},
		{name: "saving", save: true, trades: unsaveable, expErrContains: []string{"received invalid trade data"}, expBuffered: []bool{false}},
		{name: "trade feed and saving relay the trades as received", feed: true, save: true, trades: unnormalised, expRelayed: []any{unnormalised[0]}, expBuffered: []bool{true}},
		{
			name: "a relay filling during the trades still saves them all", feed: true, save: true, relayRoom: 1,
			trades:         []trade.Data{{TID: "5", Exchange: "Okx", CurrencyPair: mainPair, AssetType: asset.Spot, Side: order.Buy, Price: 1, Amount: 1, Timestamp: time.UnixMilli(1795405194320)}, {TID: "6", Exchange: "Okx", CurrencyPair: mainPair, AssetType: asset.Spot, Side: order.Sell, Price: 2, Amount: 1, Timestamp: time.UnixMilli(1795405194321)}},
			expRelayed:     []any{trade.Data{TID: "5", Exchange: "Okx", CurrencyPair: mainPair, AssetType: asset.Spot, Side: order.Buy, Price: 1, Amount: 1, Timestamp: time.UnixMilli(1795405194320)}},
			expErrContains: []string{"channel buffer is full"},
			expBuffered:    []bool{true, true},
		},
		{
			name: "a full relay still saves", feed: true, save: true, fullRelay: true,
			trades:         []trade.Data{{TID: "4", Exchange: "Okx", CurrencyPair: mainPair, AssetType: asset.Spot, Side: order.Buy, Price: 1, Amount: 1, Timestamp: time.UnixMilli(1795405194320)}, unsaveable[0]},
			expRelayed:     []any{struct{}{}},
			expErrContains: []string{"channel buffer is full", "received invalid trade data"},
			expBuffered:    []bool{true, false},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			ex.SetTradeFeedStatus(tc.feed)
			ex.SetSaveTradeDataStatus(tc.save)
			if tc.fullRelay {
				ex.Websocket.DataHandler = stream.NewRelay(1)
				require.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), struct{}{}), "filling the relay must not error")
			}
			if tc.relayRoom != 0 {
				ex.Websocket.DataHandler = stream.NewRelay(tc.relayRoom)
			}
			err := ex.relayTrades(t.Context(), tc.trades)
			if len(tc.expErrContains) == 0 {
				require.NoError(t, err, "relayTrades must not error")
			}
			for _, s := range tc.expErrContains {
				assert.ErrorContains(t, err, s, "relayTrades should report the failure of both relaying and saving")
			}
			assert.Equal(t, tc.expRelayed, relayed(ex), "relayTrades should relay trades only to an enabled trade feed")
			saved := trade.BufferedTrades()
			buffered := make([]bool, len(tc.trades))
			for i := range tc.trades {
				buffered[i] = slices.Contains(saved, tc.trades[i])
			}
			assert.Equal(t, tc.expBuffered, buffered, "relayTrades should buffer each valid trade when saving")
		})
	}
}

func TestWebsocketProcessTrades(t *testing.T) {
	t.Parallel()

	t.Run("live captures", func(t *testing.T) {
		t.Parallel()
		for fixture, rows := range map[string][]trade.Data{
			"trades": {
				{TID: "1089297792", Side: order.Buy, Price: 61512.6, Amount: 0.00105628, Timestamp: time.UnixMilli(1795405194320).UTC()},
				{TID: "1089297793", Side: order.Sell, Price: 61513, Amount: 0.00001, Timestamp: time.UnixMilli(1795405195366).UTC()},
			},
			"trades-all": {
				{TID: "1089297835", Side: order.Sell, Price: 61492.6, Amount: 0.00001, Timestamp: time.UnixMilli(1795405202317).UTC()},
				{TID: "1089297836", Side: order.Sell, Price: 61486.3, Amount: 0.00001, Timestamp: time.UnixMilli(1795405203520).UTC()},
			},
		} {
			t.Run(fixture, func(t *testing.T) {
				t.Parallel()
				ex := newWebsocketHandlerExchange(t)
				ex.SetTradeFeedStatus(true)
				handleFixture(t, ex, fixture)
				var exp []any
				for _, row := range rows {
					for _, a := range []asset.Item{asset.Spot, asset.Margin} {
						row.Exchange, row.CurrencyPair, row.AssetType = ex.Name, mainPair, a
						exp = append(exp, row)
					}
				}
				assert.Equal(t, exp, relayed(ex), "each trade should be relayed for every asset its instrument is enabled for")
			})
		}
	})

	t.Run("trades for spot and margin", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Test instance Setup must not error")
		ex.SetTradeFeedStatus(true)
		testexch.FixtureToDataHandler(t, "testdata/wsAllTrades.jsonl", func(ctx context.Context, b []byte) error { return ex.wsHandleData(ctx, nil, b) })
		exp := make([]any, 0, 4)
		for _, row := range []trade.Data{
			{Timestamp: time.UnixMilli(1740394561685).UTC(), Price: 95634.9, Amount: 0.00011186, Side: order.Buy, TID: "674510826"},
			{Timestamp: time.UnixMilli(1740394561686).UTC(), Price: 95635.3, Amount: 0.00011194, Side: order.Sell, TID: "674510827"},
		} {
			for _, a := range []asset.Item{asset.Spot, asset.Margin} {
				row.Exchange, row.CurrencyPair, row.AssetType = ex.Name, mainPair, a
				exp = append(exp, row)
			}
		}
		assert.Equal(t, exp, relayed(ex), "every trade should be relayed for spot and margin")
	})

	t.Run("feeds off", func(t *testing.T) {
		t.Parallel()
		ex := newWebsocketHandlerExchange(t)
		ex.SetTradeFeedStatus(false)
		ex.SetSaveTradeDataStatus(false)
		handleFixture(t, ex, "trades")
		assert.Empty(t, ex.Websocket.DataHandler.C, "no trade should be relayed with the trade feed off")
	})

	t.Run("instrument not enabled", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.SetTradeFeedStatus(true)
		err := ex.wsProcessTrades(t.Context(), []byte(`{"arg":{"channel":"trades","instId":"XRP-USDT"},"data":[{"instId":"XRP-USDT","tradeId":"1","px":"1","sz":"1","side":"buy","ts":"1795405194320"}]}`))
		require.ErrorIs(t, err, asset.ErrNotEnabled, "a trade for an instrument which is not enabled must error")
	})

	t.Run("malformed push returns an error", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.SetTradeFeedStatus(true)
		assert.Error(t, ex.wsProcessTrades(t.Context(), []byte(`{"data":`)), "wsProcessTrades should report a malformed push")
	})
}

func TestWebsocketProcessOptionTrades(t *testing.T) {
	t.Parallel()
	ex := newWebsocketHandlerExchange(t)
	ex.SetTradeFeedStatus(true)
	handleFixture(t, ex, "option-trades")
	exp := []any{trade.Data{
		TID: "116", Exchange: ex.Name, CurrencyPair: currency.NewPairWithDelimiter("BTC", "USD-261225-60000-C", currency.DashDelimiter),
		AssetType: asset.Options, Side: order.Sell, Price: 0.072, Amount: 220, Timestamp: time.UnixMilli(1795405205844),
	}}
	assert.Equal(t, exp, relayed(ex), "the option trade should be relayed")

	ex.SetTradeFeedStatus(false)
	handleFixture(t, ex, "option-trades")
	assert.Empty(t, ex.Websocket.DataHandler.C, "no trade should be relayed with the trade feed off")

	t.Run("malformed push returns an error", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.SetTradeFeedStatus(true)
		assert.Error(t, ex.wsProcessOptionTrades(t.Context(), []byte(`{"data":`)), "wsProcessOptionTrades should report a malformed push")
	})
}

func TestWebsocketProcessPublicBlockTrades(t *testing.T) {
	t.Parallel()
	ex := newWebsocketHandlerExchange(t)
	ex.SetTradeFeedStatus(true)
	handleFixture(t, ex, "public-block-trades")
	exp := []any{trade.Data{
		TID: "4113940107896115203", Exchange: ex.Name, CurrencyPair: websocketOptionPair, AssetType: asset.Options,
		Side: order.Sell, Price: 0.1281, Amount: 20, Timestamp: time.UnixMilli(1795107369390),
	}}
	assert.Equal(t, exp, relayed(ex), "the block trade leg should be relayed as its instrument's trade")

	err := ex.wsProcessPublicBlockTrades(t.Context(), []byte(`{"arg":{"channel":"public-block-trades","instId":"XRP-USDT"},"data":[]}`))
	require.ErrorIs(t, err, asset.ErrNotEnabled, "a push for an instrument which is not enabled must error")

	ex.SetTradeFeedStatus(false)
	handleFixture(t, ex, "public-block-trades")
	assert.Empty(t, ex.Websocket.DataHandler.C, "no trade should be relayed with the trade feed off")

	t.Run("malformed push returns an error", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.SetTradeFeedStatus(true)
		assert.Error(t, ex.wsProcessPublicBlockTrades(t.Context(), []byte(`{"data":`)), "wsProcessPublicBlockTrades should report a malformed push")
	})
}

func TestOrderBookLevels(t *testing.T) {
	t.Parallel()
	assert.Equal(t, orderbook.Levels{{Price: 61506.2, Amount: 0.30039379, OrderCount: 5}}, orderBookLevels([][4]types.Number{{61506.2, 0.30039379, 0, 5}}), "a level should take price, size and order count")
	assert.Empty(t, orderBookLevels(nil), "no levels should convert to none")
}

func TestSpreadOrderBookLevels(t *testing.T) {
	t.Parallel()
	var levels [][3]types.PreciseNumber
	require.NoError(t, json.Unmarshal([]byte(`[["-8.7","2.7299","1"],["0.50","1.000","2"]]`), &levels), "the levels must decode")
	exp := orderbook.Levels{
		{Price: -8.7, StrPrice: "-8.7", Amount: 2.7299, StrAmount: "2.7299", OrderCount: 1},
		{Price: 0.5, StrPrice: "0.50", Amount: 1, StrAmount: "1.000", OrderCount: 2},
	}
	assert.Equal(t, exp, spreadOrderBookLevels(levels), "a level should take price, size and order count, keeping the price and size as sent")
	assert.Empty(t, spreadOrderBookLevels(nil), "no levels should convert to none")
}

// bookTop returns a book's sequence, time and best levels
func bookTop(t *testing.T, ex *Exchange, pair currency.Pair, a asset.Item, levels int) *orderbook.Book {
	t.Helper()
	book, err := ex.Websocket.Orderbook.GetOrderbook(pair, a)
	require.NoErrorf(t, err, "GetOrderbook must not error for %s", a)
	return &orderbook.Book{
		LastUpdateID: book.LastUpdateID,
		LastUpdated:  book.LastUpdated,
		Asks:         book.Asks[:min(levels, len(book.Asks))],
		Bids:         book.Bids[:min(levels, len(book.Bids))],
	}
}

// signedCRC32 returns the CRC32 of a checksum string as the signed integer OKX
// sends
func signedCRC32(s string) int64 {
	c := int64(crc32.ChecksumIEEE([]byte(s)))
	if c > math.MaxInt32 {
		c -= 1 << 32
	}
	return c
}

func TestOrderBookChecksum(t *testing.T) {
	t.Parallel()
	sides := func(n int) (bids, asks orderbook.Levels, pairs [][2]string) {
		for i := range n {
			bid := orderbook.Level{StrPrice: fmt.Sprintf("-%d.10", i), StrAmount: strconv.Itoa(i + 1)}
			ask := orderbook.Level{StrPrice: fmt.Sprintf("%d.20", i), StrAmount: fmt.Sprintf("%d.0", i+2)}
			bids, asks = append(bids, bid), append(asks, ask)
			pairs = append(pairs, [2]string{bid.StrPrice + ":" + bid.StrAmount, ask.StrPrice + ":" + ask.StrAmount})
		}
		return bids, asks, pairs
	}
	twentySixBids, twentySixAsks, twentySix := sides(26)
	firstTwentyFive := make([]string, 0, 50)
	for _, p := range twentySix[:25] {
		firstTwentyFive = append(firstTwentyFive, p[0], p[1])
	}
	for _, tc := range []struct {
		name string
		book *orderbook.Book
		exp  string
	}{
		{name: "no levels", book: &orderbook.Book{}},
		{name: "one level a side", book: &orderbook.Book{Bids: orderbook.Levels{{StrPrice: "-2", StrAmount: "3"}}, Asks: orderbook.Levels{{StrPrice: "0", StrAmount: "1"}}}, exp: "-2:3:0:1"},
		{
			name: "more bids than asks",
			book: &orderbook.Book{Bids: orderbook.Levels{{StrPrice: "3", StrAmount: "1"}, {StrPrice: "2", StrAmount: "2"}, {StrPrice: "1", StrAmount: "3"}}, Asks: orderbook.Levels{{StrPrice: "4", StrAmount: "4"}}},
			exp:  "3:1:4:4:2:2:1:3",
		},
		{name: "asks alone", book: &orderbook.Book{Asks: orderbook.Levels{{StrPrice: "4", StrAmount: "4"}, {StrPrice: "5.0", StrAmount: "0.10"}}}, exp: "4:4:5.0:0.10"},
		{name: "25 levels a side", book: &orderbook.Book{Bids: twentySixBids[:25], Asks: twentySixAsks[:25]}, exp: strings.Join(firstTwentyFive, ":")},
		{name: "the levels past 25 a side are left out", book: &orderbook.Book{Bids: twentySixBids, Asks: twentySixAsks}, exp: strings.Join(firstTwentyFive, ":")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, crc32.ChecksumIEEE([]byte(tc.exp)), orderBookChecksum(tc.book), "orderBookChecksum should checksum the levels' prices and sizes as sent, alternating from the best bid")
		})
	}
}

func TestOrderBookPushHeldBy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name                   string
		previous, sequence, at int64
		exp                    bool
	}{
		{name: "stale update", previous: 9, sequence: 10, at: 10, exp: true},
		{name: "keep-alive", previous: 10, sequence: 10, at: 10, exp: true},
		{name: "contiguous update", previous: 10, sequence: 11, at: 10},
		{name: "sequence reset", previous: 10, sequence: 3, at: 10},
		{name: "keep-alive after a missed update", previous: 11, sequence: 11, at: 10},
		{name: "older update", previous: 8, sequence: 9, at: 10},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			push := &orderBookPush{previousSequenceID: tc.previous, sequenceID: tc.sequence}
			assert.Equal(t, tc.exp, push.heldBy(tc.at), "heldBy should report whether the book already holds the push")
		})
	}
}

func TestOrderBookPushKeepAlive(t *testing.T) {
	t.Parallel()
	level := orderbook.Levels{{Price: 1, Amount: 2}}
	for _, tc := range []struct {
		name string
		push *orderBookPush
		exp  bool
	}{
		{name: "keep-alive", push: &orderBookPush{previousSequenceID: 10, sequenceID: 10}, exp: true},
		{name: "contiguous update", push: &orderBookPush{bids: level, previousSequenceID: 10, sequenceID: 11}},
		{name: "contiguous update without levels", push: &orderBookPush{previousSequenceID: 10, sequenceID: 11}},
		{name: "sequence reset without levels", push: &orderBookPush{previousSequenceID: 10, sequenceID: 3}},
		{name: "repeated sequence ID with bids", push: &orderBookPush{bids: level, previousSequenceID: 10, sequenceID: 10}},
		{name: "repeated sequence ID with asks", push: &orderBookPush{asks: level, previousSequenceID: 10, sequenceID: 10}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, tc.push.keepAlive(), "keepAlive should report whether the update repeats its sequence ID without levels")
		})
	}
}

func TestNewOrderBookPush(t *testing.T) {
	t.Parallel()
	data := &WebsocketOrderBook{
		Asks:               [][4]types.Number{{101, 2, 0, 3}},
		Bids:               [][4]types.Number{{100, 4, 0, 5}},
		Timestamp:          types.Time(time.UnixMilli(1659792392540)),
		PreviousSequenceID: 9,
		SequenceID:         10,
	}
	assert.Equal(t, &orderBookPush{
		asks:               orderbook.Levels{{Price: 101, Amount: 2, OrderCount: 3}},
		bids:               orderbook.Levels{{Price: 100, Amount: 4, OrderCount: 5}},
		updated:            time.UnixMilli(1659792392540),
		previousSequenceID: 9,
		sequenceID:         10,
	}, newOrderBookPush(data), "a push should keep its levels' order counts")
}

func TestQualifiedChannelKey(t *testing.T) {
	t.Parallel()
	argument := `{"channel":"books","instId":"BTC-USDT"}`
	key := qualifiedChannelKey(argument)
	assert.Equal(t, argument, key.String(), "String should return the argument")
	assert.Equal(t, argument, key.GetQualifiedChannel(), "GetQualifiedChannel should return the argument")
	assert.Equal(t, &subscription.Subscription{QualifiedChannel: argument}, key.GetSubscription(), "GetSubscription should hold the argument")
	books := &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: argument}
	bbo := &subscription.Subscription{Channel: channelBBOTBT, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"bbo-tbt","instId":"BTC-USDT"}`}
	assert.True(t, key.Match(subscription.ExactKey{Subscription: books}), "Match should accept a subscription to the argument")
	assert.False(t, key.Match(subscription.ExactKey{Subscription: bbo}), "Match should refuse a subscription to another argument")
	assert.False(t, key.Match(subscription.ExactKey{}), "Match should refuse a key without a subscription")
	store, err := subscription.NewStoreFromList(subscription.List{bbo, books})
	require.NoError(t, err, "NewStoreFromList must not error")
	assert.Same(t, books, store.Get(key), "a store should find the subscription to the argument")
	assert.Nil(t, store.Get(qualifiedChannelKey(`{"channel":"books5","instId":"BTC-USDT"}`)), "a store should find no subscription to an argument nobody subscribed")
}

// releasingKey keys a subscription which never matches a lookup: the first
// lookup reading it releases the request for its argument, as a subscription
// tracked and released between a lookup of the store and of its request
type releasingKey struct {
	once     sync.Once
	requests *subscriptionRequests
	argument string
}

// Match implements subscription.MatchableKey
func (k *releasingKey) Match(subscription.MatchableKey) bool {
	return false
}

// GetSubscription implements subscription.MatchableKey, releasing the request for the key's argument
func (k *releasingKey) GetSubscription() *subscription.Subscription {
	k.once.Do(func() { k.requests.release([]string{k.argument}) })
	return nil
}

// String implements subscription.MatchableKey
func (k *releasingKey) String() string {
	return k.argument
}

// newReleasingSubscription returns a subscription to an argument keyed by a releasingKey
func newReleasingSubscription(requests *subscriptionRequests, argument string) *subscription.Subscription {
	return &subscription.Subscription{Channel: channelOrderBooks, Asset: asset.Spot, QualifiedChannel: argument, Key: &releasingKey{requests: requests, argument: argument}}
}

func TestKeepsOrderBook(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		a             asset.Item
		id, otherID   currency.Pair
		idField       string
		depthChannels []string
		ranked        []string
	}{
		{
			name: "instrument", a: asset.Spot, id: mainPair, otherID: currency.NewPairWithDelimiter("ETH", "USDT", currency.DashDelimiter), idField: "instId", depthChannels: orderBookDepthChannels,
			ranked: []string{channelOrderBooksTBT, channelOrderBooks, channelOrderBooksRPI, channelOrderBooks50TBT, channelOrderBooks5, channelBBOTBT},
		},
		{
			name: "spread", a: asset.Spread, id: spreadPair, otherID: currency.NewPairWithDelimiter("ETH", "USDT_ETH-USDT-SWAP", currency.DashDelimiter), idField: "sprdId", depthChannels: spreadOrderBookDepthChannels,
			ranked: []string{channelSpreadOrderBooksTBT, channelSpreadOrderBooks5, channelSpreadBBOTBT},
		},
	} {
		for i, subscribed := range tc.ranked {
			t.Run(tc.name+" subscribed to "+subscribed, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
				require.NoError(t, ex.Websocket.TrackTestConnection(channelConnection(subscribed), conn), "TrackTestConnection must not error")
				// The subscription carries the argument channelArgument generates, which keepsOrderBook must match
				qualified, err := ex.channelArgument(&subscription.Subscription{Channel: subscribed}, subscribed, tc.a, tc.id)
				require.NoError(t, err, "channelArgument must not error")
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, &subscription.Subscription{Channel: subscribed, Asset: tc.a, Pairs: currency.Pairs{tc.id}, QualifiedChannel: qualified}), "AddSuccessfulSubscriptions must not error")
				for j, channel := range tc.ranked {
					assert.Equalf(t, j <= i, ex.keepsOrderBook(channel, tc.depthChannels, tc.idField, tc.id), "%s should keep the book only if it is %s or deeper", channel, subscribed)
					assert.Truef(t, ex.keepsOrderBook(channel, tc.depthChannels, tc.idField, tc.otherID), "%s should keep the book of another instrument", channel)
				}
			})
			t.Run(tc.name+" being subscribed to "+subscribed, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				qualified, err := ex.channelArgument(&subscription.Subscription{Channel: subscribed}, subscribed, tc.a, tc.id)
				require.NoError(t, err, "channelArgument must not error")
				ex.subscriptionRequests.request([]string{qualified})
				for j, channel := range tc.ranked {
					assert.Equalf(t, j <= i, ex.keepsOrderBook(channel, tc.depthChannels, tc.idField, tc.id), "%s should keep the book only if it is %s or deeper", channel, subscribed)
					assert.Truef(t, ex.keepsOrderBook(channel, tc.depthChannels, tc.idField, tc.otherID), "%s should keep the book of another instrument", channel)
				}
				ex.subscriptionRequests.release([]string{qualified})
				for _, channel := range tc.ranked {
					assert.Truef(t, ex.keepsOrderBook(channel, tc.depthChannels, tc.idField, tc.id), "%s should keep the book once %s is no longer being subscribed", channel, subscribed)
				}
			})
		}
	}

	for name, argument := range map[string]string{
		"spelt differently":                  `{ "instId": "BTC-USDT", "channel": "books" }`,
		"carrying other members":             `{"channel":"books","instId":"BTC-USDT","extraParams":"{\"updateInterval\":\"0\"}"}`,
		"naming its members in another case": `{"Channel":"books","InstId":"BTC-USDT"}`,
	} {
		t.Run("a deeper subscription "+name+" keeps the book while it is subscribed", func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			var keptWhileSubscribing atomic.Bool
			conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore(), reply: func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
				keptWhileSubscribing.Store(ex.keepsOrderBook(channelOrderBooks5, orderBookDepthChannels, "instId", mainPair))
				return acknowledgeArguments(req)
			}}
			require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
			sub := &subscription.Subscription{Channel: channelOrderBooks, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: argument}
			require.NoError(t, ex.Subscribe(t.Context(), conn, subscription.List{sub}), "Subscribe must not error")
			require.Len(t, conn.Requests(), 1, "Subscribe must send the subscription")
			assert.False(t, keptWhileSubscribing.Load(), "books5 should not keep a book books is being subscribed for")
		})
	}

	t.Run("a deeper subscription tracked while it is looked up keeps the book", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		deeper := orderBookArgument(channelOrderBooks, mainPair)
		ex.subscriptionRequests.request([]string{deeper})
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, newReleasingSubscription(&ex.subscriptionRequests, deeper)), "AddSuccessfulSubscriptions must not error")
		assert.False(t, ex.keepsOrderBook(channelOrderBooks5, orderBookDepthChannels, "instId", mainPair), "books5 should not keep a book books is being subscribed for")
	})
}

func TestKeepingOrderBook(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		a             asset.Item
		id, otherID   currency.Pair
		idField       string
		depthChannels []string
		ranked        []string
	}{
		{
			name: "instrument", a: asset.Spot, id: mainPair, otherID: currency.NewPairWithDelimiter("ETH", "USDT", currency.DashDelimiter), idField: "instId", depthChannels: orderBookDepthChannels,
			ranked: []string{channelOrderBooksTBT, channelOrderBooks, channelOrderBooksRPI, channelOrderBooks50TBT, channelOrderBooks5, channelBBOTBT},
		},
		{
			name: "spread", a: asset.Spread, id: spreadPair, otherID: currency.NewPairWithDelimiter("ETH", "USDT_ETH-USDT-SWAP", currency.DashDelimiter), idField: "sprdId", depthChannels: spreadOrderBookDepthChannels,
			ranked: []string{channelSpreadOrderBooksTBT, channelSpreadOrderBooks5, channelSpreadBBOTBT},
		},
	} {
		for i, subscribed := range tc.ranked {
			for _, state := range []struct {
				name               string
				tracked, requested bool
			}{
				{name: "subscribed to ", tracked: true},
				{name: "being subscribed to ", requested: true},
				{name: "subscribed to and being subscribed again to ", tracked: true, requested: true},
			} {
				t.Run(tc.name+" "+state.name+subscribed, func(t *testing.T) {
					t.Parallel()
					ex := new(Exchange)
					require.NoError(t, testexch.Setup(ex), "Setup must not error")
					qualified, err := ex.channelArgument(&subscription.Subscription{Channel: subscribed}, subscribed, tc.a, tc.id)
					require.NoError(t, err, "channelArgument must not error")
					if state.tracked {
						conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
						require.NoError(t, ex.Websocket.TrackTestConnection(channelConnection(subscribed), conn), "TrackTestConnection must not error")
						require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, &subscription.Subscription{Channel: subscribed, Asset: tc.a, Pairs: currency.Pairs{tc.id}, QualifiedChannel: qualified}), "AddSuccessfulSubscriptions must not error")
					}
					if state.requested {
						ex.subscriptionRequests.request([]string{qualified})
					}
					for j, channel := range tc.ranked {
						exp, expSubscribed := channel, channel
						if j > i {
							exp = subscribed
							if state.tracked {
								expSubscribed = subscribed
							}
						}
						assert.Equalf(t, exp, ex.keepingOrderBook(channel, tc.depthChannels, tc.idField, tc.id, true), "the book %s pushes should be kept by %s", channel, exp)
						assert.Equalf(t, expSubscribed, ex.keepingOrderBook(channel, tc.depthChannels, tc.idField, tc.id, false), "of the channels subscribed, the book %s pushes should be kept by %s", channel, expSubscribed)
						for _, requested := range []bool{true, false} {
							assert.Equalf(t, channel, ex.keepingOrderBook(channel, tc.depthChannels, tc.idField, tc.otherID, requested), "%s should keep the book of another instrument", channel)
						}
					}
				})
			}
		}
	}

	t.Run("the deepest channel subscribed, or being subscribed when asked for, keeps the book", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, &subscription.Subscription{Channel: channelOrderBooksRPI, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: orderBookArgument(channelOrderBooksRPI, mainPair)}), "AddSuccessfulSubscriptions must not error")
		ex.subscriptionRequests.request([]string{orderBookArgument(channelOrderBooks, mainPair)})
		for _, channel := range []string{channelOrderBooks, channelOrderBooksRPI, channelOrderBooks50TBT, channelOrderBooks5, channelBBOTBT} {
			assert.Equalf(t, channelOrderBooks, ex.keepingOrderBook(channel, orderBookDepthChannels, "instId", mainPair, true), "books should keep the book %s pushes", channel)
		}
		for _, channel := range []string{channelOrderBooksRPI, channelOrderBooks50TBT, channelOrderBooks5, channelBBOTBT} {
			assert.Equalf(t, channelOrderBooksRPI, ex.keepingOrderBook(channel, orderBookDepthChannels, "instId", mainPair, false), "of the channels subscribed, books-rpi should keep the book %s pushes", channel)
		}
		assert.Equal(t, channelOrderBooks, ex.keepingOrderBook(channelOrderBooks, orderBookDepthChannels, "instId", mainPair, false), "of the channels subscribed, books should keep the book it pushes")
		for _, requested := range []bool{true, false} {
			assert.Equalf(t, channelOrderBooksTBT, ex.keepingOrderBook(channelOrderBooksTBT, orderBookDepthChannels, "instId", mainPair, requested), "books-l2-tbt should keep the book it pushes when requested is %t", requested)
		}
	})
}

func TestOrderBookArgument(t *testing.T) {
	t.Parallel()
	assert.JSONEq(t, `{"channel":"books","instId":"BTC-USDT"}`, orderBookArgument(channelOrderBooks, mainPair), "an instrument's order book argument should name its instrument")
	assert.JSONEq(t, `{"channel":"sprd-books-l2-tbt","sprdId":"BTC-USDT_BTC-USDT-SWAP"}`, orderBookArgument(channelSpreadOrderBooksTBT, spreadPair), "a spread's order book argument should name its spread")
	for _, sub := range []*subscription.Subscription{
		{Channel: channelOrderBooksRPI, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}},
		{Channel: channelSpreadOrderBooks5, Asset: asset.Spread, Pairs: currency.Pairs{spreadPair}},
	} {
		qualified, err := e.channelArgument(sub, sub.Channel, sub.Asset, sub.Pairs[0])
		require.NoError(t, err, "channelArgument must not error")
		assert.Equalf(t, qualified, orderBookArgument(sub.Channel, sub.Pairs[0]), "the %s argument should be built as channelArgument marshals it", sub.Channel)
	}
}

func TestOrderBookSubscription(t *testing.T) {
	t.Parallel()
	const books, spreadBooks = `{"channel":"books","instId":"BTC-USDT"}`, `{"channel":"sprd-books5","sprdId":"BTC-USDT_BTC-USDT-SWAP"}`
	for _, tc := range []struct {
		name, argument, exp string
	}{
		{name: "an instrument's book as channelArgument marshals it", argument: books, exp: books},
		{name: "a spread's book as channelArgument marshals it", argument: spreadBooks, exp: spreadBooks},
		{name: "members in another order and spaced", argument: `{ "instId": "BTC-USDT", "channel": "books" }`, exp: books},
		{name: "member names in another case", argument: `{"Channel":"books","InstId":"BTC-USDT"}`, exp: books},
		{name: "a repeated member", argument: `{"channel":"books","instId":"ETH-USDT","instId":"BTC-USDT"}`, exp: books},
		{name: "other members", argument: `{"channel":"books","instId":"BTC-USDT","extraParams":"{\"updateInterval\":\"0\"}"}`, exp: books},
		{name: "a channel which is not an order book", argument: `{"channel":"tickers","instId":"BTC-USDT"}`},
		{name: "an instrument's book channel naming a spread", argument: `{"channel":"books","sprdId":"BTC-USDT_BTC-USDT-SWAP"}`},
		{name: "a spread's book channel naming an instrument", argument: `{"channel":"sprd-books5","instId":"BTC-USDT"}`},
		{name: "no ID", argument: `{"channel":"books"}`},
		{name: "an argument which does not decode", argument: `{"channel":`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, orderBookSubscription(tc.argument), "orderBookSubscription should return the book the requests subscribe to")
		})
	}
}

func TestOrderBookStatesLock(t *testing.T) {
	t.Parallel()
	var s orderBookStates
	btc := s.lock("BTC-USDT")
	eth := s.lock("ETH-USDT")
	assert.NotSame(t, btc, eth, "each ID should have a lock of its own")
	assert.False(t, btc.TryLock(), "lock should return the ID's lock held")
	eth.Unlock()
	btc.Unlock()
	requireWaitsForLock(t, btc, func() { s.lock("BTC-USDT").Unlock() })
}

func TestOrderBookStatesUnlock(t *testing.T) {
	t.Parallel()

	t.Run("forgets the idle lock of an ID without a book", func(t *testing.T) {
		t.Parallel()
		var s orderBookStates
		s.unlock("BTC-USDT", s.lock("BTC-USDT"))
		assert.Empty(t, s.locks, "unlock should forget the lock no push holds or awaits")
	})

	t.Run("keeps the lock of a loaded book", func(t *testing.T) {
		t.Parallel()
		var s orderBookStates
		s.load("BTC-USDT", channelOrderBooks, `{"channel":"books","instId":"BTC-USDT"}`, false)
		l := s.lock("BTC-USDT")
		s.unlock("BTC-USDT", l)
		assert.Same(t, l, s.locks["BTC-USDT"], "unlock should keep the lock of a loaded book")
		assert.True(t, l.TryLock(), "unlock should unlock the lock")
	})

	t.Run("keeps a lock another push awaits", func(t *testing.T) {
		t.Parallel()
		var s orderBookStates
		held := s.lock("BTC-USDT")
		acquired := make(chan *orderBookLock, 1)
		go func() { acquired <- s.lock("BTC-USDT") }()
		require.Eventually(t, func() bool {
			s.mu.Lock()
			defer s.mu.Unlock()
			return held.users == 2
		}, 5*time.Second, time.Millisecond, "the second push must await the lock")
		s.unlock("BTC-USDT", held)
		select {
		case l := <-acquired:
			assert.Same(t, held, l, "the awaiting push should take the same lock")
			s.mu.Lock()
			kept := s.locks["BTC-USDT"]
			s.mu.Unlock()
			assert.Same(t, held, kept, "unlock should keep the lock the awaiting push holds, so the next push waits on it")
			s.unlock("BTC-USDT", l)
		case <-time.After(5 * time.Second):
			require.FailNow(t, "the awaiting push must take the lock once it is free")
		}
		assert.Empty(t, s.locks, "the last push to unlock should forget the lock")
	})
}

func TestOrderBookStatesIDs(t *testing.T) {
	t.Parallel()
	var s orderBookStates
	assert.Empty(t, s.ids(), "an empty tracker should have no IDs")
	s.load("BTC-USDT", channelOrderBooks, "", false)
	s.deferRecovery("BTC-USDT", `{"channel":"books5","instId":"BTC-USDT"}`)
	s.deferRecovery("BTC-USDT_BTC-USDT-SWAP", `{"channel":"sprd-books5","sprdId":"BTC-USDT_BTC-USDT-SWAP"}`)
	s.unlock("ETH-USDT", s.lock("ETH-USDT"))
	s.reload("SOL-USDT", asset.Spot, asset.Margin, false, true)
	assert.ElementsMatch(t, []string{"BTC-USDT", "BTC-USDT_BTC-USDT-SWAP", "SOL-USDT"}, s.ids(), "ids should list each ID with a book loaded or recorded, or a recovery deferred, once")
}

func TestOrderBookStatesForget(t *testing.T) {
	t.Parallel()
	const (
		books    = `{"channel":"books","instId":"BTC-USDT"}`
		booksRPI = `{"channel":"books-rpi","instId":"BTC-USDT"}`
		books5   = `{"channel":"books5","instId":"BTC-USDT"}`
		bboTBT   = `{"channel":"bbo-tbt","instId":"BTC-USDT"}`
	)
	pushed := time.UnixMilli(1700000000000)
	ethRecords := map[asset.Item]orderBookRecord{asset.Spot: {channel: channelOrderBooks, push: 4, updated: pushed}}
	ethChain := orderBookChain{pushed: pushed, next: map[int64]int64{20: 21}, previous: map[int64]int64{21: 20}}
	keptSources := map[string]string{"BTC-USDT": channelOrderBooks, "ETH-USDT": channelOrderBooks}
	keptRecords := map[string]map[asset.Item]orderBookRecord{"BTC-USDT": {asset.Spot: {channel: channelOrderBooks, push: 3, updated: pushed, unrelayed: true}, asset.Margin: {channel: channelOrderBooks, push: 1}}, "ETH-USDT": ethRecords}
	keptChains := map[string]orderBookChain{"BTC-USDT": {pushed: pushed, next: map[int64]int64{10: 11}, previous: map[int64]int64{11: 10}}, "ETH-USDT": ethChain}
	for _, tc := range []struct {
		name         string
		kept         bool
		failed       []asset.Item
		rest         bool
		unsubscribed []string
		keeping      string
		expSources   map[string]string
		expDeferred  map[string]string
		expRecords   map[string]map[asset.Item]orderBookRecord
		expChains    map[string]orderBookChain
	}{
		{
			name: "a book no subscription keeps", unsubscribed: []string{books, books5},
			expSources: map[string]string{"ETH-USDT": channelOrderBooks}, expDeferred: map[string]string{},
			expRecords: map[string]map[asset.Item]orderBookRecord{"ETH-USDT": ethRecords},
			expChains:  map[string]orderBookChain{"ETH-USDT": ethChain},
		},
		{
			name: "a book no subscription keeps whose latest state failed to relay", failed: []asset.Item{asset.Spot}, unsubscribed: []string{books, books5},
			expSources: map[string]string{"ETH-USDT": channelOrderBooks}, expDeferred: map[string]string{},
			expRecords: map[string]map[asset.Item]orderBookRecord{"BTC-USDT": {asset.Spot: {unrelayed: true}}, "ETH-USDT": ethRecords},
			expChains:  map[string]orderBookChain{"ETH-USDT": ethChain},
		},
		{
			name: "a book no subscription keeps which holds a copy of a REST snapshot", rest: true, unsubscribed: []string{books, books5},
			expSources: map[string]string{"ETH-USDT": channelOrderBooks}, expDeferred: map[string]string{},
			expRecords: map[string]map[asset.Item]orderBookRecord{"BTC-USDT": {asset.Margin: {rest: true}}, "ETH-USDT": ethRecords},
			expChains:  map[string]orderBookChain{"ETH-USDT": ethChain},
		},
		{
			name: "a book a subscription keeps", kept: true, failed: []asset.Item{asset.Spot}, unsubscribed: []string{books5},
			expSources: keptSources, expDeferred: map[string]string{books: "BTC-USDT"}, expRecords: keptRecords, expChains: keptChains,
		},
		{
			name: "a book a subscription keeps, handing the deferred recovery of an argument no longer subscribed to the deepest channel subscribed", kept: true, failed: []asset.Item{asset.Spot}, unsubscribed: []string{books}, keeping: booksRPI,
			expSources: keptSources, expDeferred: map[string]string{booksRPI: "BTC-USDT", books5: "BTC-USDT"}, expRecords: keptRecords, expChains: keptChains,
		},
		{
			name: "a book a subscription keeps, handing nothing when no recovery of an argument no longer subscribed was deferred", kept: true, failed: []asset.Item{asset.Spot}, unsubscribed: []string{bboTBT}, keeping: booksRPI,
			expSources: keptSources, expDeferred: map[string]string{books: "BTC-USDT", books5: "BTC-USDT"}, expRecords: keptRecords, expChains: keptChains,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var s orderBookStates
			s.load("BTC-USDT", channelOrderBooks, "", false)
			s.load("ETH-USDT", channelOrderBooks, "", false)
			s.loadBooks("BTC-USDT", channelOrderBooks, time.Time{}, []asset.Item{asset.Spot, asset.Margin}, nil)
			s.loadBooks("ETH-USDT", channelOrderBooks, time.Time{}, []asset.Item{asset.Spot}, nil)
			s.applyUpdate("BTC-USDT", &orderBookPush{updated: pushed, previousSequenceID: 10, sequenceID: 11}, []asset.Item{asset.Spot}, tc.failed)
			s.applyUpdate("ETH-USDT", &orderBookPush{updated: pushed, previousSequenceID: 20, sequenceID: 21}, []asset.Item{asset.Spot}, nil)
			if tc.rest {
				s.reload("BTC-USDT", asset.Margin, asset.Margin, true, false)
			}
			s.deferRecovery("BTC-USDT", books)
			s.deferRecovery("BTC-USDT", books5)
			s.forget("BTC-USDT", tc.kept, tc.unsubscribed, tc.keeping)
			assert.Equal(t, tc.expSources, s.sources, "forget should drop the source of a book no subscription keeps alone")
			assert.Equal(t, tc.expDeferred, s.deferred, "forget should hand the deferred recoveries of the arguments no longer subscribed to the deepest channel subscribed, or drop them when none is")
			assert.Equal(t, tc.expRecords, s.records, "forget should drop the records of the books no subscription keeps alone, apart from their failed relays and REST snapshots")
			assert.Equal(t, tc.expChains, s.chains, "forget should drop the updates recorded for the books no subscription keeps alone")
		})
	}
}

func TestOrderBookStatesTryLock(t *testing.T) {
	t.Parallel()
	heldLock := &orderBookLock{users: 1}
	heldLock.Lock()
	for _, tc := range []struct {
		name   string
		lock   *orderBookLock
		locked bool
	}{
		{name: "an ID without a lock", locked: true},
		{name: "an ID whose lock no push holds or awaits", lock: new(orderBookLock), locked: true},
		{name: "an ID whose lock a push awaits", lock: &orderBookLock{users: 1}},
		{name: "an ID whose lock a push holds", lock: heldLock},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var s orderBookStates
			if tc.lock != nil {
				s.locks = map[string]*orderBookLock{"BTC-USDT": tc.lock}
			}
			locked := make(chan *orderBookLock, 1)
			go func() { locked <- s.tryLock("BTC-USDT") }()
			var l *orderBookLock
			select {
			case l = <-locked:
			case <-time.After(5 * time.Second):
				require.FailNow(t, "tryLock must not wait for a lock a push holds or awaits")
			}
			if !tc.locked {
				assert.Nil(t, l, "tryLock should not lock an ID a push holds or awaits")
				return
			}
			require.NotNil(t, l, "tryLock must lock an ID no push holds or awaits")
			assert.Same(t, s.locks["BTC-USDT"], l, "tryLock should return the ID's lock")
			assert.Equal(t, 1, l.users, "tryLock should count its hold")
			assert.False(t, l.TryLock(), "the ID's lock should be held")
			s.unlock("BTC-USDT", l)
			assert.Empty(t, s.locks, "the lock should be forgotten once released with no book loaded")
		})
	}
}

func TestRetireOrderBooks(t *testing.T) {
	t.Parallel()
	const (
		btcBooks    = `{"channel":"books","instId":"BTC-USDT"}`
		btcBooks5   = `{"channel":"books5","instId":"BTC-USDT"}`
		ethBooks    = `{"channel":"books","instId":"ETH-USDT"}`
		spreadBooks = `{"channel":"sprd-books5","sprdId":"BTC-USDT_BTC-USDT-SWAP"}`
		solBooks    = `{"channel":"books","instId":"SOL-USDT"}`
	)
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
	require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
	require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn,
		&subscription.Subscription{Channel: channelOrderBooks, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: btcBooks},
		&subscription.Subscription{Channel: channelSpreadOrderBooks5, Asset: asset.Spread, Pairs: currency.Pairs{spreadPair}, QualifiedChannel: spreadBooks},
	), "AddSuccessfulSubscriptions must not error")
	ex.subscriptionRequests.request([]string{solBooks})
	for id, channel := range map[string]string{"BTC-USDT": channelOrderBooks, "ETH-USDT": channelOrderBooks, "BTC-USDT_BTC-USDT-SWAP": channelSpreadOrderBooks5, "SOL-USDT": channelOrderBooks} {
		ex.orderBookStates.load(id, channel, "", false)
	}
	ex.orderBookStates.deferRecovery("BTC-USDT", btcBooks)
	ex.orderBookStates.deferRecovery("BTC-USDT", btcBooks5)
	ex.orderBookStates.deferRecovery("ETH-USDT", ethBooks)
	ex.retireOrderBooks(true)
	assert.Equal(t, map[string]string{"BTC-USDT": channelOrderBooks, "BTC-USDT_BTC-USDT-SWAP": channelSpreadOrderBooks5, "SOL-USDT": channelOrderBooks}, ex.orderBookStates.sources, "retireOrderBooks should forget the books no subscription keeps, tracked or being subscribed")
	assert.Equal(t, map[string]string{btcBooks: "BTC-USDT"}, ex.orderBookStates.deferred, "retireOrderBooks should hand the deferred recoveries of the arguments no longer subscribed to the deepest channel subscribed, and forget those of the books no subscription keeps")
	assert.ElementsMatch(t, []string{"BTC-USDT", "BTC-USDT_BTC-USDT-SWAP", "SOL-USDT"}, slices.Collect(maps.Keys(ex.orderBookStates.locks)), "retireOrderBooks should keep the locks of the books it keeps alone")
	ex.subscriptionRequests.release([]string{solBooks})
	ex.retireOrderBooks(true)
	assert.NotContains(t, ex.orderBookStates.sources, "SOL-USDT", "a book should be forgotten once its subscription is no longer being subscribed")

	t.Run("hands a deferred recovery of an argument no longer subscribed to the deepest channel subscribed, leaving out one being subscribed", func(t *testing.T) {
		t.Parallel()
		const (
			btcBooksTBT    = `{"channel":"books-l2-tbt","instId":"BTC-USDT"}`
			btcBooksRPI    = `{"channel":"books-rpi","instId":"BTC-USDT"}`
			ethBooksTBT    = `{"channel":"books-l2-tbt","instId":"ETH-USDT"}`
			spreadBooksTBT = `{"channel":"sprd-books-l2-tbt","sprdId":"BTC-USDT_BTC-USDT-SWAP"}`
		)
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn,
			&subscription.Subscription{Channel: channelOrderBooksRPI, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: btcBooksRPI},
			&subscription.Subscription{Channel: channelOrderBooks5, Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, QualifiedChannel: btcBooks5},
			&subscription.Subscription{Channel: channelSpreadOrderBooks5, Asset: asset.Spread, Pairs: currency.Pairs{spreadPair}, QualifiedChannel: spreadBooks},
		), "AddSuccessfulSubscriptions must not error")
		ex.subscriptionRequests.request([]string{btcBooks, ethBooks})
		ex.orderBookStates.deferRecovery("BTC-USDT", btcBooksTBT)
		ex.orderBookStates.deferRecovery("ETH-USDT", ethBooksTBT)
		ex.orderBookStates.deferRecovery("BTC-USDT_BTC-USDT-SWAP", spreadBooksTBT)
		ex.retireOrderBooks(true)
		assert.Equal(t, map[string]string{btcBooksRPI: "BTC-USDT", spreadBooks: "BTC-USDT_BTC-USDT-SWAP"}, ex.orderBookStates.deferred, "retireOrderBooks should hand each deferred recovery of an argument no longer subscribed to the deepest channel subscribed for its instrument or spread, and drop one whose instrument only a channel being subscribed keeps")
	})

	t.Run("leaves out a book a push holds unless it waits and reports it", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		for _, id := range []string{"BTC-USDT", "ETH-USDT"} {
			ex.orderBookStates.load(id, channelOrderBooks, "", false)
		}
		held := ex.orderBookStates.lock("BTC-USDT")
		retired := make(chan bool, 1)
		go func() { retired <- ex.retireOrderBooks(false) }()
		select {
		case r := <-retired:
			assert.False(t, r, "retireOrderBooks should report the book it left out")
		case <-time.After(5 * time.Second):
			require.FailNow(t, "retireOrderBooks must not wait for a book a push holds unless told to")
		}
		assert.Equal(t, map[string]string{"BTC-USDT": channelOrderBooks}, ex.orderBookStates.sources, "retireOrderBooks should forget the book no push holds and leave the held one")
		ex.orderBookStates.unlock("BTC-USDT", held)
		assert.True(t, ex.retireOrderBooks(false), "retireOrderBooks should report every book retired")
		assert.Empty(t, ex.orderBookStates.sources, "retireOrderBooks should forget the book once no push holds it")
		assert.Empty(t, ex.orderBookStates.locks, "retireOrderBooks should drop the locks of the books it forgets")
	})

	t.Run("keeps the books of tracked subscriptions whatever their key or argument spelling", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		spelt := &subscription.Subscription{Channel: channelOrderBooks, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{ "instId": "BTC-USDT", "channel": "books" }`}
		keyed := &subscription.Subscription{Channel: channelSpreadOrderBooks5, Asset: asset.Spread, Pairs: currency.Pairs{spreadPair}, QualifiedChannel: orderBookArgument(channelSpreadOrderBooks5, spreadPair)}
		keyed.SetKey("custom-book-key")
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, spelt, keyed), "AddSuccessfulSubscriptions must not error")
		ex.orderBookStates.load(mainPair.String(), channelOrderBooks, "", false)
		ex.orderBookStates.load(spreadPair.String(), channelSpreadOrderBooks5, "", false)
		ex.retireOrderBooks(true)
		assert.Equal(t, map[string]string{mainPair.String(): channelOrderBooks, spreadPair.String(): channelSpreadOrderBooks5}, ex.orderBookStates.sources, "retireOrderBooks should keep the books of the subscriptions its argument lookups miss")
	})

	t.Run("keeps the book of a subscription carrying other members while it is subscribed and once it is tracked", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		var keptWhileSubscribing atomic.Bool
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore(), reply: func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
			ex.retireOrderBooks(true)
			ex.orderBookStates.mu.Lock()
			_, kept := ex.orderBookStates.sources[mainPair.String()]
			ex.orderBookStates.mu.Unlock()
			keptWhileSubscribing.Store(kept)
			return acknowledgeArguments(req)
		}}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		ex.orderBookStates.load(mainPair.String(), channelOrderBooks, "", false)
		sub := &subscription.Subscription{Channel: channelOrderBooks, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"books","instId":"BTC-USDT","extraParams":"{\"updateInterval\":\"0\"}"}`}
		require.NoError(t, ex.Subscribe(t.Context(), conn, subscription.List{sub}), "Subscribe must not error")
		require.Len(t, conn.Requests(), 1, "Subscribe must send the subscription")
		assert.True(t, keptWhileSubscribing.Load(), "retireOrderBooks should keep the book while its subscription is being subscribed")
		ex.retireOrderBooks(true)
		assert.Equal(t, map[string]string{mainPair.String(): channelOrderBooks}, ex.orderBookStates.sources, "retireOrderBooks should keep the book once its subscription is tracked")
	})

	t.Run("keeps a book whose subscription is tracked and released after the tracked books are read", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		held := make(map[string]*orderBookLock, 2)
		for _, id := range []string{"BTC-USDT", "ETH-USDT"} {
			ex.orderBookStates.load(id, channelOrderBooks, "", false)
			held[id] = ex.orderBookStates.lock(id)
		}
		awaited := func() string {
			ex.orderBookStates.mu.Lock()
			defer ex.orderBookStates.mu.Unlock()
			for id, l := range ex.orderBookStates.locks {
				if l.users == 2 {
					return id
				}
			}
			return ""
		}
		retired := make(chan struct{})
		go func() {
			defer close(retired)
			ex.retireOrderBooks(true)
		}()
		var first string
		require.Eventually(t, func() bool {
			first = awaited()
			return first != ""
		}, 5*time.Second, time.Millisecond, "retireOrderBooks must await the first book's lock")
		second := "BTC-USDT"
		if first == second {
			second = "ETH-USDT"
		}
		ex.orderBookStates.unlock(first, held[first])
		require.Eventually(t, func() bool { return awaited() == second }, 5*time.Second, time.Millisecond, "retireOrderBooks must await the second book's lock once it has read the tracked books for the first")
		argument := `{"channel":"books","instId":"` + second + `"}`
		ex.subscriptionRequests.request([]string{argument})
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, &subscription.Subscription{Channel: channelOrderBooks, Asset: asset.Spot, QualifiedChannel: argument}), "AddSuccessfulSubscriptions must not error")
		ex.subscriptionRequests.release([]string{argument})
		ex.orderBookStates.unlock(second, held[second])
		select {
		case <-retired:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "retireOrderBooks must return once it has taken each book's lock")
		}
		assert.Equal(t, map[string]string{second: channelOrderBooks}, ex.orderBookStates.sources, "retireOrderBooks should keep the book whose subscription was tracked after it read the tracked books, and forget the other")
	})

	t.Run("leaves a book examined across a release to a later retirement and reads the tracked books again", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		held := make(map[string]*orderBookLock, 2)
		for _, id := range []string{"BTC-USDT", "ETH-USDT"} {
			ex.orderBookStates.load(id, channelOrderBooks, "", false)
			held[id] = ex.orderBookStates.lock(id)
		}
		awaited := func() string {
			ex.orderBookStates.mu.Lock()
			defer ex.orderBookStates.mu.Unlock()
			for id, l := range ex.orderBookStates.locks {
				if l.users == 2 {
					return id
				}
			}
			return ""
		}
		retired := make(chan struct{})
		go func() {
			defer close(retired)
			ex.retireOrderBooks(true)
		}()
		var first string
		require.Eventually(t, func() bool {
			first = awaited()
			return first != ""
		}, 5*time.Second, time.Millisecond, "retireOrderBooks must await the first book's lock")
		second := "BTC-USDT"
		if first == second {
			second = "ETH-USDT"
		}
		argument := `{"channel":"books","instId":"` + second + `"}`
		ex.subscriptionRequests.request([]string{argument})
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, &subscription.Subscription{Channel: channelOrderBooks, Asset: asset.Spot, QualifiedChannel: argument}), "AddSuccessfulSubscriptions must not error")
		ex.subscriptionRequests.release([]string{argument})
		ex.orderBookStates.unlock(first, held[first])
		require.Eventually(t, func() bool { return awaited() == second }, 5*time.Second, time.Millisecond, "retireOrderBooks must await the second book's lock")
		ex.orderBookStates.unlock(second, held[second])
		select {
		case <-retired:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "retireOrderBooks must return once it has taken each book's lock")
		}
		assert.Equal(t, map[string]string{"BTC-USDT": channelOrderBooks, "ETH-USDT": channelOrderBooks}, ex.orderBookStates.sources, "retireOrderBooks should leave the book it examined across a release, and keep the book whose subscription it read once the release was counted")
		ex.retireOrderBooks(true)
		assert.Equal(t, map[string]string{second: channelOrderBooks}, ex.orderBookStates.sources, "a later retirement should forget the book no subscription keeps")
	})
}

func TestTrackedOrderBooks(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
	require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
	assert.Empty(t, ex.trackedOrderBooks(), "trackedOrderBooks should hold no book without subscriptions")
	spelt := &subscription.Subscription{Channel: channelOrderBooks, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{ "instId": "BTC-USDT", "channel": "books" }`}
	extra := &subscription.Subscription{Channel: channelOrderBooks5, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"books5","instId":"BTC-USDT","extraParams":"{\"updateInterval\":\"0\"}"}`}
	keyed := &subscription.Subscription{Channel: channelSpreadOrderBooks5, Asset: asset.Spread, Pairs: currency.Pairs{spreadPair}, QualifiedChannel: orderBookArgument(channelSpreadOrderBooks5, spreadPair)}
	keyed.SetKey("custom-book-key")
	tickers := &subscription.Subscription{Channel: channelTickers, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT"}`}
	require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, spelt, extra, keyed, tickers), "AddSuccessfulSubscriptions must not error")
	exp := map[string]bool{
		`{"channel":"books","instId":"BTC-USDT"}`:                     true,
		`{"channel":"books5","instId":"BTC-USDT"}`:                    true,
		`{"channel":"sprd-books5","sprdId":"BTC-USDT_BTC-USDT-SWAP"}`: true,
	}
	assert.Equal(t, exp, ex.trackedOrderBooks(), "trackedOrderBooks should hold the order book each tracked subscription subscribes to, whatever its key, spelling or other members")
}

func TestOrderBookStatesLoad(t *testing.T) {
	t.Parallel()

	t.Run("a loaded book needs no deferred recovery", func(t *testing.T) {
		t.Parallel()
		var s orderBookStates
		s.deferRecovery("BTC-USDT", `{"channel":"books","instId":"BTC-USDT"}`)
		s.deferRecovery("ETH-USDT", `{"channel":"books","instId":"ETH-USDT"}`)
		s.load("BTC-USDT", channelOrderBooks, `{"channel":"books","instId":"BTC-USDT"}`, false)
		s.load("BTC-USDT", channelOrderBooksRPI, `{"channel":"books-rpi","instId":"BTC-USDT"}`, false)
		assert.Equal(t, map[string]string{"BTC-USDT": channelOrderBooksRPI}, s.sources, "load should record the channel whose snapshot the book holds")
		assert.Equal(t, map[string]string{`{"channel":"books","instId":"ETH-USDT"}`: "ETH-USDT"}, s.deferred, "load should drop the loaded argument's deferred recovery alone")
	})

	t.Run("a snapshot which missed a book awaiting it keeps its argument's recovery deferred", func(t *testing.T) {
		t.Parallel()
		var s orderBookStates
		s.load("BTC-USDT", channelOrderBooks, `{"channel":"books","instId":"BTC-USDT"}`, true)
		assert.Equal(t, map[string]string{"BTC-USDT": channelOrderBooks}, s.sources, "load should record the channel whose snapshot the book holds")
		assert.Equal(t, map[string]string{`{"channel":"books","instId":"BTC-USDT"}`: "BTC-USDT"}, s.deferred, "load should defer a recovery of the argument none awaited")
		s.deferRecovery("ETH-USDT", `{"channel":"books","instId":"ETH-USDT"}`)
		s.load("ETH-USDT", channelOrderBooks, `{"channel":"books","instId":"ETH-USDT"}`, true)
		assert.Equal(t, map[string]string{`{"channel":"books","instId":"BTC-USDT"}`: "BTC-USDT", `{"channel":"books","instId":"ETH-USDT"}`: "ETH-USDT"}, s.deferred, "load should keep the argument's deferred recovery")
	})
}

func TestOrderBookStatesHandOver(t *testing.T) {
	t.Parallel()

	t.Run("a book loaded from no channel has no source", func(t *testing.T) {
		t.Parallel()
		var s orderBookStates
		source, changed := s.handOver("BTC-USDT", channelOrderBooks)
		assert.False(t, changed, "a book loaded from no channel should not be handed over")
		assert.Empty(t, source, "a book loaded from no channel should have no source")
		assert.Empty(t, s.sources, "a book loaded from no channel should not take the updating channel as its source")
	})

	t.Run("an update from the book's own channel reports it", func(t *testing.T) {
		t.Parallel()
		var s orderBookStates
		s.load("BTC-USDT", channelOrderBooks, "", false)
		source, changed := s.handOver("BTC-USDT", channelOrderBooks)
		assert.False(t, changed, "an update from the channel the book was loaded from should not hand it over")
		assert.Equal(t, channelOrderBooks, source, "an update from the book's own channel should report the channel the book was loaded from")
	})

	t.Run("an update from another channel hands the book over", func(t *testing.T) {
		t.Parallel()
		var s orderBookStates
		s.load("BTC-USDT", channelOrderBooks, "", false)
		source, changed := s.handOver("BTC-USDT", channelOrderBooksRPI)
		assert.True(t, changed, "an update from another channel should hand the book over")
		assert.Equal(t, channelOrderBooks, source, "the handover should report the channel the book was loaded from")
		assert.Equal(t, map[string]string{"BTC-USDT": channelOrderBooksRPI}, s.sources, "the handover should record the updating channel as the book's")
	})
}

func TestOrderBookStatesRecord(t *testing.T) {
	t.Parallel()
	var s orderBookStates
	books := s.record("BTC-USDT")
	require.NotNil(t, books, "record must make the records of an ID without any")
	books[asset.Spot] = orderBookRecord{channel: channelOrderBooks}
	assert.Equal(t, map[asset.Item]orderBookRecord{asset.Spot: {channel: channelOrderBooks}}, s.record("BTC-USDT"), "record should return the records it made for the ID")
	assert.Empty(t, s.record("ETH-USDT"), "record should make another ID's records apart")
	assert.Len(t, s.records, 2, "record should keep the records it made by ID")
}

func TestOrderBookStatesLoadBooks(t *testing.T) {
	t.Parallel()
	pushed := time.UnixMilli(1700000000000)
	var s orderBookStates
	s.loadBooks("BTC-USDT", channelOrderBooks5, pushed, []asset.Item{asset.Spot, asset.Margin}, nil)
	s.loadBooks("BTC-USDT", channelOrderBooks, pushed.Add(time.Second), []asset.Item{asset.Spot}, []asset.Item{asset.Spot})
	s.loadBooks("ETH-USDT", channelOrderBooks, pushed, []asset.Item{asset.Spot, asset.Margin}, []asset.Item{asset.Margin})
	exp := map[string]map[asset.Item]orderBookRecord{
		"BTC-USDT": {asset.Spot: {channel: channelOrderBooks, push: 2, updated: pushed.Add(time.Second), unrelayed: true}, asset.Margin: {channel: channelOrderBooks5, push: 1, updated: pushed}},
		"ETH-USDT": {asset.Spot: {channel: channelOrderBooks, push: 3, updated: pushed}, asset.Margin: {channel: channelOrderBooks, push: 3, updated: pushed, unrelayed: true}},
	}
	assert.Equal(t, exp, s.records, "loadBooks should record the channel, push and push time each book was loaded from and whether it failed to relay")
	s.records["BTC-USDT"][asset.Spot] = orderBookRecord{channel: channelOrderBooks, push: 2, rest: true, unrelayed: true}
	s.loadBooks("BTC-USDT", channelOrderBooks, pushed, []asset.Item{asset.Spot}, nil)
	assert.Equal(t, orderBookRecord{channel: channelOrderBooks, push: 4, updated: pushed}, s.records["BTC-USDT"][asset.Spot], "a snapshot which relays should replace its book's record, failed relay and REST copy alike")
	assert.Nil(t, s.chains, "loadBooks should record no update")
}

func TestOrderBookStatesApplyUpdate(t *testing.T) {
	t.Parallel()
	pushed := time.UnixMilli(1700000000000)

	t.Run("records each book's push and relay, and the updates at the latest push time", func(t *testing.T) {
		t.Parallel()
		var s orderBookStates
		s.applyUpdate("BTC-USDT", &orderBookPush{updated: pushed, previousSequenceID: 10, sequenceID: 11}, []asset.Item{}, nil)
		assert.Nil(t, s.records, "an update applied to no book should record nothing")
		assert.Nil(t, s.chains, "an update applied to no book should continue no updates")
		assert.Zero(t, s.pushes, "an update applied to no book should count no push")
		s.loadBooks("BTC-USDT", channelOrderBooks, time.Time{}, []asset.Item{asset.Spot, asset.Margin}, []asset.Item{asset.Spot})
		s.records["BTC-USDT"][asset.Margin] = orderBookRecord{channel: channelOrderBooks, push: 1, rest: true}
		s.applyUpdate("BTC-USDT", &orderBookPush{updated: pushed, previousSequenceID: 10, sequenceID: 11}, []asset.Item{asset.Spot, asset.Margin}, []asset.Item{asset.Margin})
		assert.Equal(t, map[asset.Item]orderBookRecord{asset.Spot: {channel: channelOrderBooks, push: 2, updated: pushed}, asset.Margin: {channel: channelOrderBooks, push: 2, updated: pushed, unrelayed: true}}, s.records["BTC-USDT"], "an update should record its push and push time for each book it changed and whether that book alone failed to relay, keeping its channel and no REST copy")
		s.applyUpdate("BTC-USDT", &orderBookPush{updated: pushed, previousSequenceID: 11, sequenceID: 2}, []asset.Item{asset.Spot}, nil)
		s.applyUpdate("ETH-USDT", &orderBookPush{updated: pushed.Add(time.Second), previousSequenceID: 20, sequenceID: 21}, []asset.Item{asset.Spot}, nil)
		assert.Equal(t, map[string]map[asset.Item]orderBookRecord{
			"BTC-USDT": {asset.Spot: {channel: channelOrderBooks, push: 3, updated: pushed}, asset.Margin: {channel: channelOrderBooks, push: 2, updated: pushed, unrelayed: true}},
			"ETH-USDT": {asset.Spot: {push: 4, updated: pushed.Add(time.Second)}},
		}, s.records, "applyUpdate should record the push of each book it changed alone")
		assert.Equal(t, map[string]orderBookChain{
			"BTC-USDT": {pushed: pushed, next: map[int64]int64{10: 11, 11: 2}, previous: map[int64]int64{11: 10, 2: 11}},
			"ETH-USDT": {pushed: pushed.Add(time.Second), next: map[int64]int64{20: 21}, previous: map[int64]int64{21: 20}},
		}, s.chains, "applyUpdate should record each update by the sequence IDs it continued from and to at its push time")
		s.applyUpdate("BTC-USDT", &orderBookPush{updated: pushed.Add(-time.Millisecond), previousSequenceID: 9, sequenceID: 10}, []asset.Item{asset.Margin}, nil)
		assert.Equal(t, orderBookChain{pushed: pushed, next: map[int64]int64{10: 11, 11: 2}, previous: map[int64]int64{11: 10, 2: 11}}, s.chains["BTC-USDT"], "an update pushed at an earlier time should continue none")
		assert.Equal(t, orderBookRecord{channel: channelOrderBooks, push: 5, updated: pushed.Add(-time.Millisecond)}, s.records["BTC-USDT"][asset.Margin], "an update which relays should record its push and push time and clear its book's failed relay whatever its push time")
		s.applyUpdate("BTC-USDT", &orderBookPush{updated: pushed.Add(time.Millisecond), previousSequenceID: 2, sequenceID: 3}, []asset.Item{asset.Spot}, nil)
		assert.Equal(t, orderBookChain{pushed: pushed.Add(time.Millisecond), next: map[int64]int64{2: 3}, previous: map[int64]int64{3: 2}}, s.chains["BTC-USDT"], "an update pushed at a later time should start the updates afresh")
	})

	t.Run("updates naming a sequence ID for more than one state no longer order the books", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			updates [][2]int64
			exp     orderBookChain
		}{
			{name: "the same update again", updates: [][2]int64{{2, 3}, {2, 3}}, exp: orderBookChain{next: map[int64]int64{2: 3}, previous: map[int64]int64{3: 2}}},
			{name: "updates continuing from a sequence ID to others", updates: [][2]int64{{2, 3}, {2, 4}}, exp: orderBookChain{next: map[int64]int64{2: 3}, previous: map[int64]int64{3: 2}, ambiguous: true}},
			{name: "updates continuing to a sequence ID from others", updates: [][2]int64{{2, 3}, {5, 3}}, exp: orderBookChain{next: map[int64]int64{2: 3}, previous: map[int64]int64{3: 2}, ambiguous: true}},
			{name: "an update returning to the sequence ID before it", updates: [][2]int64{{2, 3}, {3, 2}}, exp: orderBookChain{next: map[int64]int64{2: 3}, previous: map[int64]int64{3: 2}, ambiguous: true}},
			{name: "updates returning to a sequence ID they passed", updates: [][2]int64{{2, 3}, {3, 4}, {4, 2}}, exp: orderBookChain{next: map[int64]int64{2: 3, 3: 4}, previous: map[int64]int64{3: 2, 4: 3}, ambiguous: true}},
			{name: "an update after the updates no longer order the books", updates: [][2]int64{{2, 3}, {2, 4}, {7, 8}}, exp: orderBookChain{next: map[int64]int64{2: 3}, previous: map[int64]int64{3: 2}, ambiguous: true}},
			{name: "an update to a sequence ID the updates continued from", updates: [][2]int64{{2, 3}, {1, 2}}, exp: orderBookChain{next: map[int64]int64{2: 3, 1: 2}, previous: map[int64]int64{3: 2, 2: 1}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var s orderBookStates
				for _, u := range tc.updates {
					s.applyUpdate("BTC-USDT", &orderBookPush{updated: pushed, previousSequenceID: u[0], sequenceID: u[1]}, []asset.Item{asset.Spot}, nil)
				}
				tc.exp.pushed = pushed
				assert.Equal(t, tc.exp, s.chains["BTC-USDT"], "applyUpdate should record the updates until one names a sequence ID for another state")
			})
		}
	})
}

func TestOrderBookStatesCurrent(t *testing.T) {
	t.Parallel()
	pushed := time.UnixMilli(1700000000000)
	type book struct {
		id      int64
		updated time.Time
		rest    bool
	}
	for _, tc := range []struct {
		name                     string
		own, other               book
		identical                bool
		ownRecord, otherRecord   orderBookRecord
		chain                    orderBookChain
		ownInserted, inserted    time.Time
		expCurrent, expUnrelayed bool
	}{
		{name: "a REST snapshot of a later push time beside a pushed book", own: book{0, pushed.Add(time.Second), true}, other: book{11, pushed, false}, ownRecord: orderBookRecord{channel: channelOrderBooks, push: 3}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 2}},
		{name: "a pushed book beside a REST snapshot of a later push time", own: book{11, pushed, false}, other: book{0, pushed.Add(time.Second), true}, ownRecord: orderBookRecord{channel: channelOrderBooks, push: 2}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 3}, expCurrent: true},
		{name: "a copy of a REST snapshot of a later push time beside a pushed book", own: book{0, pushed.Add(time.Second), false}, other: book{11, pushed, false}, ownRecord: orderBookRecord{channel: channelOrderBooks, push: 3, rest: true}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 2}},
		{name: "a pushed book beside a copy of a REST snapshot of a later push time", own: book{11, pushed, false}, other: book{0, pushed.Add(time.Second), false}, ownRecord: orderBookRecord{channel: channelOrderBooks, push: 2}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 3, rest: true}, expCurrent: true},
		{name: "REST snapshots ordered by push time", own: book{0, pushed.Add(time.Second), true}, other: book{0, pushed, true}, ownRecord: orderBookRecord{channel: channelOrderBooks, push: 2}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 3}, expCurrent: true},
		{name: "REST snapshots of an earlier push time recorded by a later push", own: book{0, pushed, true}, other: book{0, pushed.Add(time.Second), true}, ownRecord: orderBookRecord{channel: channelOrderBooks, push: 3}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 2}},
		{name: "a copy of a REST snapshot of a later push time beside a REST snapshot recorded by a later push", own: book{0, pushed.Add(time.Second), false}, other: book{0, pushed, true}, ownRecord: orderBookRecord{channel: channelOrderBooks, push: 2, rest: true}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 3}, expCurrent: true},
		{name: "REST snapshots of one push time, the own inserted later", own: book{0, pushed, true}, other: book{0, pushed, true}, ownRecord: orderBookRecord{channel: channelOrderBooks, push: 2}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 3}, ownInserted: pushed.Add(time.Second), inserted: pushed, expCurrent: true},
		{name: "REST snapshots of one push time, the other inserted later", own: book{0, pushed, true}, other: book{0, pushed, true}, ownRecord: orderBookRecord{channel: channelOrderBooks, push: 3}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 2}, ownInserted: pushed, inserted: pushed.Add(time.Second)},
		{name: "a book recorded by no push of a later push time beside a recorded book", own: book{11, pushed.Add(time.Second), false}, other: book{10, pushed, false}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 1}},
		{name: "a recorded book beside one recorded by no push of a later push time", own: book{10, pushed, false}, other: book{11, pushed.Add(time.Second), false}, ownRecord: orderBookRecord{channel: channelOrderBooks5, push: 1}, expCurrent: true},
		{name: "a book whose failed relay alone was kept beside a recorded book", own: book{11, pushed.Add(time.Second), false}, other: book{10, pushed, false}, ownRecord: orderBookRecord{unrelayed: true}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 1}, expUnrelayed: true},
		{name: "books the same push left, as a copy does", own: book{11, pushed, false}, other: book{11, pushed, false}, ownRecord: orderBookRecord{channel: channelOrderBooks5, push: 2}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 2}, expCurrent: true},
		{name: "an identical book loaded from another channel than the books' beside one loaded from it, whose record the updates continue", own: book{11, pushed, false}, other: book{11, pushed, false}, identical: true, ownRecord: orderBookRecord{channel: channelBBOTBT, push: 1}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 2}},
		{name: "identical books loaded from the books' channel by different pushes", own: book{11, pushed, false}, other: book{11, pushed, false}, identical: true, ownRecord: orderBookRecord{channel: channelOrderBooks, push: 1}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 2}, expCurrent: true},
		{name: "a book loaded from the books' channel at the sequence ID and push time of one applied later from it, as a sequence ID can return within a push time", own: book{11, pushed, false}, other: book{11, pushed, false}, ownRecord: orderBookRecord{channel: channelOrderBooks, push: 1}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 2}},
		{name: "a book loaded from the books' channel at the sequence ID and push time of one applied earlier from it", own: book{11, pushed, false}, other: book{11, pushed, false}, ownRecord: orderBookRecord{channel: channelOrderBooks, push: 2}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 1}, expCurrent: true},
		{name: "a later push time", own: book{5, pushed.Add(time.Second), false}, other: book{9, pushed, false}, ownRecord: orderBookRecord{channel: channelOrderBooks5, push: 1}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 2}, expCurrent: true},
		{name: "an earlier push time", own: book{9, pushed, false}, other: book{5, pushed.Add(time.Second), false}, ownRecord: orderBookRecord{channel: channelOrderBooks, push: 2}, otherRecord: orderBookRecord{channel: channelOrderBooks5, push: 1}},
		{name: "books recorded by no push at the same push time and inserted together", own: book{2, pushed, false}, other: book{105, pushed, false}, expCurrent: true},
		{name: "a book recorded by no push inserted after the other at the same push time", own: book{2, pushed, false}, other: book{105, pushed, false}, ownInserted: pushed.Add(time.Second), inserted: pushed, expCurrent: true},
		{name: "a book recorded by no push inserted before the other at the same push time", own: book{105, pushed, false}, other: book{2, pushed, false}, ownInserted: pushed, inserted: pushed.Add(time.Second)},
		{name: "books recorded by no push ordered by push time", own: book{105, pushed, false}, other: book{2, pushed.Add(time.Millisecond), false}},
		{name: "a book the updates at its push time lead to from the other's", own: book{106, pushed, false}, other: book{105, pushed, false}, ownRecord: orderBookRecord{channel: channelOrderBooks, push: 1}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 2}, chain: orderBookChain{pushed: pushed, next: map[int64]int64{105: 106}}, expCurrent: true},
		{name: "a book the updates at its push time lead from to the other's", own: book{105, pushed, false}, other: book{107, pushed, false}, ownRecord: orderBookRecord{channel: channelOrderBooks, push: 2}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 1}, chain: orderBookChain{pushed: pushed, next: map[int64]int64{105: 106, 106: 107}}},
		{name: "a book a reset at its push time leads to from the other's", own: book{2, pushed, false}, other: book{105, pushed, false}, ownRecord: orderBookRecord{channel: channelOrderBooks, push: 1}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 2}, chain: orderBookChain{pushed: pushed, next: map[int64]int64{105: 2}}, expCurrent: true},
		{name: "a book a reset at its push time leads from to the other's", own: book{105, pushed, false}, other: book{2, pushed, false}, ownRecord: orderBookRecord{channel: channelOrderBooks, push: 2}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 1}, chain: orderBookChain{pushed: pushed, next: map[int64]int64{105: 2}}},
		{name: "a book applied later beside one the updates at their push time lead to after returning to a sequence ID", own: book{10, pushed, false}, other: book{2, pushed, false}, ownRecord: orderBookRecord{channel: channelOrderBooks, push: 3}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 2}, chain: orderBookChain{pushed: pushed, next: map[int64]int64{10: 2}, ambiguous: true}, expCurrent: true},
		{name: "a book applied earlier beside one the updates at their push time lead from after returning to a sequence ID", own: book{10, pushed, false}, other: book{2, pushed, false}, ownRecord: orderBookRecord{channel: channelOrderBooks, push: 2}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 3}, chain: orderBookChain{pushed: pushed, next: map[int64]int64{2: 10}, ambiguous: true}},
		{name: "a book applied later behind the other's by updates at another push time", own: book{105, pushed, false}, other: book{106, pushed, false}, ownRecord: orderBookRecord{channel: channelOrderBooks, push: 2}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 1}, chain: orderBookChain{pushed: pushed.Add(time.Second), next: map[int64]int64{105: 106}}, expCurrent: true},
		{name: "a book applied later which the updates at its push time order neither way with the other's", own: book{100, pushed, false}, other: book{99, pushed, false}, ownRecord: orderBookRecord{channel: channelOrderBooks, push: 2}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 1}, expCurrent: true},
		{name: "a book applied earlier which the updates at its push time order neither way with the other's", own: book{100, pushed, false}, other: book{99, pushed, false}, ownRecord: orderBookRecord{channel: channelOrderBooks, push: 1}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 2}},
		{name: "the same state loaded from the books' channel beside one loaded from another", own: book{11, pushed, false}, other: book{11, pushed, false}, ownRecord: orderBookRecord{channel: channelOrderBooks, push: 1}, otherRecord: orderBookRecord{channel: channelOrderBooks5, push: 2}, expCurrent: true},
		{name: "the same state loaded from another channel beside one loaded from the books'", own: book{11, pushed, false}, other: book{11, pushed, false}, ownRecord: orderBookRecord{channel: channelOrderBooks5, push: 2}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 1}},
		{name: "the sequence ID and push time of a book applied later, both loaded from other channels than the books'", own: book{11, pushed, false}, other: book{11, pushed, false}, ownRecord: orderBookRecord{channel: channelOrderBooks5, push: 1}, otherRecord: orderBookRecord{channel: channelBBOTBT, push: 2}},
		{name: "the sequence ID and push time of a book applied earlier, both loaded from other channels than the books'", own: book{11, pushed, false}, other: book{11, pushed, false}, ownRecord: orderBookRecord{channel: channelOrderBooks5, push: 2}, otherRecord: orderBookRecord{channel: channelBBOTBT, push: 1}, expCurrent: true},
		{name: "a book of a later push time loaded from another channel than the books' at the sequence ID of one loaded from it", own: book{11, pushed.Add(time.Second), false}, other: book{11, pushed, false}, ownRecord: orderBookRecord{channel: channelOrderBooks5, push: 1}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 2}, expCurrent: true},
		{name: "a book applied later loaded from another channel than the books' at another sequence ID of the push time of one loaded from it", own: book{12, pushed, false}, other: book{11, pushed, false}, ownRecord: orderBookRecord{channel: channelOrderBooks5, push: 2}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 1}, expCurrent: true},
		{name: "a book whose latest state failed to relay", own: book{11, pushed, false}, other: book{11, pushed, false}, ownRecord: orderBookRecord{channel: channelOrderBooks, push: 2, unrelayed: true}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 2}, expCurrent: true, expUnrelayed: true},
		{name: "a REST snapshot whose latest state failed to relay", own: book{0, pushed, true}, other: book{11, pushed, false}, ownRecord: orderBookRecord{unrelayed: true}, otherRecord: orderBookRecord{channel: channelOrderBooks, push: 1}, expUnrelayed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var s orderBookStates
			// Another instrument's records, source and updates order the books the other way, so they must not be consulted
			s.sources = map[string]string{"BTC-USDT": channelOrderBooks, "ETH-USDT": channelOrderBooks5}
			decoyOwn, decoyOther := tc.otherRecord, tc.ownRecord
			decoyOwn.unrelayed = !tc.expUnrelayed
			s.records = map[string]map[asset.Item]orderBookRecord{"ETH-USDT": {asset.Margin: decoyOwn, asset.Spot: decoyOther}, "BTC-USDT": {}}
			s.chains = map[string]orderBookChain{"ETH-USDT": {pushed: pushed, next: map[int64]int64{tc.own.id: tc.other.id, tc.other.id: tc.own.id}}}
			if tc.ownRecord != (orderBookRecord{}) {
				s.records["BTC-USDT"][asset.Margin] = tc.ownRecord
			}
			if tc.otherRecord != (orderBookRecord{}) {
				s.records["BTC-USDT"][asset.Spot] = tc.otherRecord
			}
			if tc.chain.next != nil {
				s.chains["BTC-USDT"] = tc.chain
			}
			own := &orderbook.Book{LastUpdateID: tc.own.id, LastUpdated: tc.own.updated, InsertedAt: tc.ownInserted, RestSnapshot: tc.own.rest, Bids: orderbook.Levels{{Price: 100, Amount: 1}}}
			other := &orderbook.Book{LastUpdateID: tc.other.id, LastUpdated: tc.other.updated, InsertedAt: tc.inserted, RestSnapshot: tc.other.rest, Bids: orderbook.Levels{{Price: 100, Amount: 2}}}
			if tc.identical {
				other.Bids = own.Bids
			}
			current, unrelayed := s.current("BTC-USDT", asset.Margin, asset.Spot, own, other)
			assert.Equal(t, tc.expCurrent, current, "current should report whether the margin book is as current as the spot book")
			assert.Equal(t, tc.expUnrelayed, unrelayed, "current should report whether the margin book's latest state failed to relay")
		})
	}
}

func TestSameBook(t *testing.T) {
	t.Parallel()
	pushed := time.UnixMilli(1700000000000)
	newBook := func() *orderbook.Book {
		return &orderbook.Book{LastUpdateID: 11, LastUpdated: pushed, Bids: orderbook.Levels{{Price: 100, Amount: 1}}, Asks: orderbook.Levels{{Price: 101, Amount: 1}}}
	}
	for _, tc := range []struct {
		name   string
		change func(*orderbook.Book)
		exp    bool
	}{
		{name: "the same sequence ID, push time and levels", change: func(*orderbook.Book) {}, exp: true},
		{name: "the same push time in another location", change: func(b *orderbook.Book) { b.LastUpdated = b.LastUpdated.In(time.FixedZone("AEDT", 11*60*60)) }, exp: true},
		{name: "another asset and channel's fields", change: func(b *orderbook.Book) { b.Asset, b.RestSnapshot = asset.Margin, true }, exp: true},
		{name: "another sequence ID", change: func(b *orderbook.Book) { b.LastUpdateID = 12 }},
		{name: "another push time", change: func(b *orderbook.Book) { b.LastUpdated = b.LastUpdated.Add(time.Millisecond) }},
		{name: "another bid", change: func(b *orderbook.Book) { b.Bids = orderbook.Levels{{Price: 100, Amount: 2}} }},
		{name: "another ask", change: func(b *orderbook.Book) { b.Asks = orderbook.Levels{{Price: 102, Amount: 1}} }},
		{name: "more levels", change: func(b *orderbook.Book) { b.Bids = append(b.Bids, orderbook.Level{Price: 99, Amount: 1}) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			other := newBook()
			tc.change(other)
			assert.Equal(t, tc.exp, sameBook(newBook(), other), "sameBook should report whether the books hold the same sequence ID, push time and levels")
			assert.Equal(t, tc.exp, sameBook(other, newBook()), "sameBook should not depend on the order of its books")
		})
	}
}

func TestOrderBookChainLeads(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		next     map[int64]int64
		from, to int64
		exp      bool
	}{
		{name: "no updates", from: 10, to: 11},
		{name: "an update from its previous sequence ID to its own", next: map[int64]int64{10: 11}, from: 10, to: 11, exp: true},
		{name: "updates through a reset", next: map[int64]int64{10: 2, 2: 3}, from: 10, to: 3, exp: true},
		{name: "three updates through a reset", next: map[int64]int64{100: 101, 101: 2, 2: 3}, from: 100, to: 3, exp: true},
		{name: "a sequence ID no update continued from", next: map[int64]int64{10: 2, 2: 3}, from: 9, to: 3},
		{name: "a sequence ID beyond the updates applied", next: map[int64]int64{10: 2, 2: 3}, from: 10, to: 4},
		{name: "updates returning to a sequence ID they continued from", next: map[int64]int64{10: 2, 2: 10}, from: 10, to: 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			chain := orderBookChain{next: tc.next}
			assert.Equal(t, tc.exp, chain.leads(tc.from, tc.to), "leads should report whether the updates lead from one sequence ID to the other")
		})
	}
}

func TestOrderBookStatesReload(t *testing.T) {
	t.Parallel()
	var s orderBookStates
	s.loadBooks("BTC-USDT", channelOrderBooks, time.Time{}, []asset.Item{asset.Spot}, nil)
	s.reload("BTC-USDT", asset.Spot, asset.Margin, false, true)
	assert.Equal(t, orderBookRecord{channel: channelOrderBooks, push: 1, unrelayed: true}, s.records["BTC-USDT"][asset.Margin], "a copy whose relay fails should be recorded as loaded from the copied book's channel and push, and unrelayed")
	s.reload("BTC-USDT", asset.Margin, asset.Margin, false, true)
	assert.Equal(t, orderBookRecord{channel: channelOrderBooks, push: 1, unrelayed: true}, s.records["BTC-USDT"][asset.Margin], "a book whose relay fails again should stay unrelayed")
	s.reload("BTC-USDT", asset.Margin, asset.Margin, false, false)
	assert.Equal(t, orderBookRecord{channel: channelOrderBooks, push: 1}, s.records["BTC-USDT"][asset.Margin], "a book relayed again should keep its channel and push and be recorded as relayed")
	s.reload("BTC-USDT", asset.Spot, asset.Margin, true, false)
	assert.Equal(t, orderBookRecord{channel: channelOrderBooks, push: 1, rest: true}, s.records["BTC-USDT"][asset.Margin], "a copy of a REST snapshot should be recorded as one")
	s.reload("BTC-USDT", asset.Margin, asset.Margin, false, false)
	assert.True(t, s.records["BTC-USDT"][asset.Margin].rest, "a copy of a REST snapshot relayed again should stay recorded as one")
	s.reload("ETH-USDT", asset.Spot, asset.Margin, false, true)
	assert.Equal(t, orderBookRecord{unrelayed: true}, s.records["ETH-USDT"][asset.Margin], "a copy of a book with no record whose relay fails should be recorded as unrelayed alone")
	s.reload("ETH-USDT", asset.Spot, asset.Margin, false, false)
	assert.NotContains(t, s.records, "ETH-USDT", "a copy of a book with no record which relays should leave no record")
}

func TestOrderBookStatesHolds(t *testing.T) {
	t.Parallel()
	pushed := time.UnixMilli(1700000000000)
	reset := orderBookChain{pushed: pushed, next: map[int64]int64{105: 2}, previous: map[int64]int64{2: 105}}
	for _, tc := range []struct {
		name               string
		previous, sequence int64
		lastUpdateID       int64
		chain              orderBookChain
		bookPushed         time.Time // when the book took its state at another time than the push's
		bookChannel        string
		bookREST           bool
		unrecorded         bool
		exp                bool
	}{
		{name: "a keep-alive at the book's sequence ID", previous: 11, sequence: 11, lastUpdateID: 11, exp: true},
		{name: "a stale update", previous: 10, sequence: 11, lastUpdateID: 11, exp: true},
		{name: "an update continuing the book", previous: 11, sequence: 12, lastUpdateID: 11},
		{name: "a reset the updates at its push time applied", previous: 105, sequence: 2, lastUpdateID: 2, chain: reset, exp: true},
		{name: "a reset to another sequence ID than the book's", previous: 105, sequence: 2, lastUpdateID: 3, chain: reset},
		{name: "a reset the updates at its push time did not apply", previous: 105, sequence: 2, lastUpdateID: 2, chain: orderBookChain{pushed: pushed, next: map[int64]int64{105: 3}, previous: map[int64]int64{3: 105}}},
		{name: "a reset applied at another push time", previous: 105, sequence: 2, lastUpdateID: 2, chain: orderBookChain{pushed: pushed.Add(time.Millisecond), next: reset.next, previous: reset.previous}},
		{name: "a reset to a sequence ID the updates no longer order", previous: 105, sequence: 2, lastUpdateID: 2, chain: orderBookChain{pushed: pushed, next: reset.next, previous: reset.previous, ambiguous: true}},
		{name: "a reset with no updates recorded", previous: 105, sequence: 2, lastUpdateID: 2},
		{name: "a reset the updates at its push time applied, to the sequence ID the book took at an earlier time", previous: 105, sequence: 2, lastUpdateID: 2, chain: reset, bookPushed: pushed.Add(-time.Second)},
		{name: "a reset the updates at its push time applied, to the sequence ID the book took at a later time", previous: 105, sequence: 2, lastUpdateID: 2, chain: reset, bookPushed: pushed.Add(time.Second), exp: true},
		{name: "a reset the updates at its push time applied, to the sequence ID of a book with no record", previous: 105, sequence: 2, lastUpdateID: 2, chain: reset, unrecorded: true},
		{name: "a keep-alive at the sequence ID of a book with no record", previous: 11, sequence: 11, lastUpdateID: 11, unrecorded: true, exp: true},
		// A connection can deliver its updates after another connection's newer ones
		{name: "an update pushed before the book's latest push of its channel", previous: 10, sequence: 11, lastUpdateID: 13, bookPushed: pushed.Add(time.Second), exp: true},
		{name: "an update continuing the sequence ID a book pushed later holds, as a reset returned it there", previous: 10, sequence: 25, lastUpdateID: 10, bookPushed: pushed.Add(time.Second), exp: true},
		{name: "a reset pushed before the book's latest push of its channel", previous: 25, sequence: 10, lastUpdateID: 13, bookPushed: pushed.Add(time.Second), exp: true},
		{name: "an update pushed before the book's latest push of another channel", previous: 10, sequence: 11, lastUpdateID: 13, bookPushed: pushed.Add(time.Second), bookChannel: channelOrderBooks5},
		{name: "an update pushed before the push time of a copied REST snapshot", previous: 10, sequence: 11, lastUpdateID: 13, bookPushed: pushed.Add(time.Second), bookREST: true},
		{name: "an update pushed at the book's latest push time", previous: 10, sequence: 11, lastUpdateID: 13},
		{name: "an update pushed after the book's latest push", previous: 10, sequence: 11, lastUpdateID: 13, bookPushed: pushed.Add(-time.Second)},
		{name: "an update behind a book with no record", previous: 10, sequence: 11, lastUpdateID: 13, unrecorded: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, channel := range incrementalOrderBookChannels {
				t.Run(channel, func(t *testing.T) {
					t.Parallel()
					var s orderBookStates
					// Another instrument's updates hold every reset, so they must not be consulted
					s.chains = map[string]orderBookChain{"ETH-USDT": reset}
					if tc.chain.next != nil {
						s.chains["BTC-USDT"] = tc.chain
					}
					// Another asset's book took its state after the push, so it must not be consulted
					s.records = map[string]map[asset.Item]orderBookRecord{"BTC-USDT": {asset.Spot: {channel: channel, push: 1, updated: pushed.Add(time.Hour)}}}
					if !tc.unrecorded {
						s.records["BTC-USDT"][asset.Margin] = orderBookRecord{channel: cmp.Or(tc.bookChannel, channel), push: 2, updated: cmp.Or(tc.bookPushed, pushed), rest: tc.bookREST}
					}
					push := &orderBookPush{updated: pushed, previousSequenceID: tc.previous, sequenceID: tc.sequence}
					assert.Equal(t, tc.exp, s.holds("BTC-USDT", channel, asset.Margin, push, tc.lastUpdateID), "holds should report whether the book already holds the push")
				})
			}
		})
	}
}

func TestOrderBookStatesLineage(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name          string
		records       map[asset.Item]orderBookRecord
		expAsset      asset.Item
		expLoadedFrom string
		expOther      bool
	}{
		{name: "books loaded from the channel", records: map[asset.Item]orderBookRecord{asset.Spot: {channel: channelOrderBooks, push: 1}, asset.Margin: {channel: channelOrderBooks, push: 2}}},
		{name: "a book loaded from another channel", records: map[asset.Item]orderBookRecord{asset.Spot: {channel: channelOrderBooks, push: 1}, asset.Margin: {channel: channelOrderBooks5, push: 2}}, expAsset: asset.Margin, expLoadedFrom: channelOrderBooks5, expOther: true},
		{name: "a book with no record", records: map[asset.Item]orderBookRecord{asset.Spot: {channel: channelOrderBooks, push: 1}}, expAsset: asset.Margin, expOther: true},
		{name: "a book whose failed relay alone was kept", records: map[asset.Item]orderBookRecord{asset.Spot: {channel: channelOrderBooks, push: 1}, asset.Margin: {unrelayed: true}}, expAsset: asset.Margin, expOther: true},
		{name: "books loaded from other channels", records: map[asset.Item]orderBookRecord{asset.Spot: {channel: channelBBOTBT, push: 1}, asset.Margin: {channel: channelOrderBooks5, push: 2}}, expAsset: asset.Spot, expLoadedFrom: channelBBOTBT, expOther: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var s orderBookStates
			// Another instrument's books are loaded from other channels, so they must not be consulted
			s.records = map[string]map[asset.Item]orderBookRecord{"BTC-USDT": tc.records, "ETH-USDT": {asset.Spot: {channel: channelOrderBooks5, push: 3}, asset.Margin: {channel: channelBBOTBT, push: 3}}}
			a, loadedFrom, other := s.lineage("BTC-USDT", channelOrderBooks, []asset.Item{asset.Spot, asset.Margin})
			assert.Equal(t, tc.expAsset, a, "lineage should return the first asset whose book was loaded from another channel")
			assert.Equal(t, tc.expLoadedFrom, loadedFrom, "lineage should return the channel that book was loaded from")
			assert.Equal(t, tc.expOther, other, "lineage should report whether a book was loaded from another channel")
		})
	}
}

func TestOrderBookStatesMiss(t *testing.T) {
	t.Parallel()
	loaded, later := time.UnixMilli(1659792392540), time.UnixMilli(1659792392740)
	for _, tc := range []struct {
		name       string
		assets     []asset.Item
		pushed     time.Time
		expMissed  []asset.Item
		expRecords map[asset.Item]orderBookRecord
	}{
		{
			name:       "a book of the channel whose asset the push reaches",
			assets:     []asset.Item{asset.Spot, asset.Margin},
			pushed:     time.UnixMilli(1659792392640),
			expRecords: map[asset.Item]orderBookRecord{asset.Spot: {channel: channelOrderBooks, push: 1, updated: loaded}, asset.Margin: {channel: channelOrderBooks, push: 1, updated: loaded}, asset.Futures: {channel: channelOrderBooks5, push: 2, updated: loaded}, asset.Options: {channel: channelOrderBooks, push: 4, updated: later}},
		},
		{
			name:       "a book of the channel whose asset the push does not reach",
			assets:     []asset.Item{asset.Spot},
			pushed:     time.UnixMilli(1659792392640),
			expMissed:  []asset.Item{asset.Margin},
			expRecords: map[asset.Item]orderBookRecord{asset.Spot: {channel: channelOrderBooks, push: 1, updated: loaded}, asset.Margin: {channel: channelOrderBooks, push: 1, updated: loaded, missed: true}, asset.Futures: {channel: channelOrderBooks5, push: 2, updated: loaded}, asset.Options: {channel: channelOrderBooks, push: 4, updated: later}},
		},
		{
			name:       "the books of the channel of a push reaching no asset",
			pushed:     time.UnixMilli(1659792392640),
			expMissed:  []asset.Item{asset.Margin, asset.Spot},
			expRecords: map[asset.Item]orderBookRecord{asset.Spot: {channel: channelOrderBooks, push: 1, updated: loaded, missed: true}, asset.Margin: {channel: channelOrderBooks, push: 1, updated: loaded, missed: true}, asset.Futures: {channel: channelOrderBooks5, push: 2, updated: loaded}, asset.Options: {channel: channelOrderBooks, push: 4, updated: later}},
		},
		{
			name:       "a book of the channel holding a state pushed at the push's time",
			assets:     []asset.Item{asset.Spot, asset.Margin},
			pushed:     later,
			expMissed:  []asset.Item{asset.Options},
			expRecords: map[asset.Item]orderBookRecord{asset.Spot: {channel: channelOrderBooks, push: 1, updated: loaded}, asset.Margin: {channel: channelOrderBooks, push: 1, updated: loaded}, asset.Futures: {channel: channelOrderBooks5, push: 2, updated: loaded}, asset.Options: {channel: channelOrderBooks, push: 4, updated: later, missed: true}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var s orderBookStates
			ethRecords := map[asset.Item]orderBookRecord{asset.Spot: {channel: channelOrderBooks, push: 3, updated: loaded}}
			s.records = map[string]map[asset.Item]orderBookRecord{
				// The options book holds a state pushed after the earlier pushes, as another connection delivered it first
				"BTC-USDT": {asset.Spot: {channel: channelOrderBooks, push: 1, updated: loaded}, asset.Margin: {channel: channelOrderBooks, push: 1, updated: loaded}, asset.Futures: {channel: channelOrderBooks5, push: 2, updated: loaded}, asset.Options: {channel: channelOrderBooks, push: 4, updated: later}},
				"ETH-USDT": maps.Clone(ethRecords),
			}
			assert.ElementsMatch(t, tc.expMissed, s.miss("BTC-USDT", channelOrderBooks, tc.assets, tc.pushed), "miss should return the assets of the channel's books the push does not reach, unless they hold a later state")
			assert.Equal(t, map[string]map[asset.Item]orderBookRecord{"BTC-USDT": tc.expRecords, "ETH-USDT": ethRecords}, s.records, "miss should record only that those books missed the push")
			assert.Empty(t, s.miss("BTC-USDT", channelOrderBooks, tc.assets, tc.pushed), "miss should return no book which had already missed a push")
		})
	}
	var s orderBookStates
	assert.Empty(t, s.miss("BTC-USDT", channelOrderBooks, nil, later), "miss should return no book of an ID with no records")
	assert.Empty(t, s.records, "miss should record no book of an ID with no records")
}

func TestOrderBookStatesMissed(t *testing.T) {
	t.Parallel()
	var s orderBookStates
	s.records = map[string]map[asset.Item]orderBookRecord{
		"BTC-USDT": {asset.Spot: {channel: channelOrderBooks, push: 1, missed: true}, asset.Margin: {channel: channelOrderBooks, push: 1}, asset.Options: {channel: channelOrderBooksRPI, push: 1}},
		"ETH-USDT": {asset.Spot: {channel: channelOrderBooks, push: 2}, asset.Margin: {unrelayed: true}, asset.Options: {channel: channelOrderBooksRPI, push: 1}, asset.PerpetualSwap: {channel: channelOrderBooksRPI}},
		"XRP-USDT": {asset.Spot: {channel: channelOrderBooksRPI, push: 1}, asset.Margin: {channel: channelOrderBooks, push: 1}},
	}
	s.sources = map[string]string{"ETH-USDT": channelOrderBooks, "XRP-USDT": channelOrderBooksRPI}
	for _, tc := range []struct {
		name    string
		id      string
		channel string
		a       asset.Item
		exp     bool
	}{
		{name: "a book which missed a push", id: "BTC-USDT", channel: channelOrderBooks, a: asset.Spot, exp: true},
		{name: "a book which missed no push", id: "BTC-USDT", channel: channelOrderBooks, a: asset.Margin},
		{name: "an ID with no records", id: "SOL-USDT", channel: channelOrderBooks, a: asset.Spot},
		{name: "a book with no record of an ID whose books are loaded from no channel", id: "BTC-USDT", channel: channelOrderBooks, a: asset.Futures},
		{name: "a book with no record once a snapshot of the channel loaded the ID's books", id: "ETH-USDT", channel: channelOrderBooks, a: asset.Futures, exp: true},
		{name: "a book whose forgotten record kept a failed relay once a snapshot of the channel loaded the ID's books", id: "ETH-USDT", channel: channelOrderBooks, a: asset.Margin, exp: true},
		{name: "a book with no record once a snapshot of another channel loaded the ID's books", id: "ETH-USDT", channel: channelOrderBooksRPI, a: asset.Futures},
		{name: "a book loaded from another channel's snapshot once a snapshot of the channel loaded the ID's books", id: "ETH-USDT", channel: channelOrderBooks, a: asset.Options, exp: true},
		{name: "a book awaiting another channel's recovery from before any push once a snapshot of the channel loaded the ID's books", id: "ETH-USDT", channel: channelOrderBooks, a: asset.PerpetualSwap, exp: true},
		{name: "a book loaded from another channel's snapshot of an ID whose books are loaded from no channel", id: "BTC-USDT", channel: channelOrderBooks, a: asset.Options},
		{name: "a book loaded from the channel's snapshot once a snapshot of another channel loaded the ID's books", id: "ETH-USDT", channel: channelOrderBooksRPI, a: asset.Options},
		{name: "a book loaded from the channel's snapshot", id: "ETH-USDT", channel: channelOrderBooks, a: asset.Spot},
		{name: "a book loaded from the snapshot of a channel other than books, once a snapshot of that channel loaded the ID's books", id: "XRP-USDT", channel: channelOrderBooksRPI, a: asset.Spot},
		{name: "a book loaded from books' snapshot once a snapshot of another channel loaded the ID's books", id: "XRP-USDT", channel: channelOrderBooksRPI, a: asset.Margin, exp: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, s.missed(tc.id, tc.channel, tc.a), "missed should report whether the book awaits no snapshot of the channel")
		})
	}
}

func TestOrderBookStatesAwaitsRecovery(t *testing.T) {
	t.Parallel()
	var s orderBookStates
	s.records = map[string]map[asset.Item]orderBookRecord{
		"BTC-USDT": {asset.Spot: {channel: channelOrderBooks}, asset.Margin: {channel: channelOrderBooks, push: 1, missed: true}, asset.Options: {unrelayed: true}},
	}
	s.sources = map[string]string{"BTC-USDT": channelOrderBooks}
	for _, tc := range []struct {
		name    string
		id      string
		channel string
		a       asset.Item
		exp     bool
	}{
		{name: "a book awaiting the channel's recovery", id: "BTC-USDT", channel: channelOrderBooks, a: asset.Spot, exp: true},
		{name: "a book awaiting another channel's recovery", id: "BTC-USDT", channel: channelOrderBooksTBT, a: asset.Spot},
		{name: "a book of the channel which missed a push", id: "BTC-USDT", channel: channelOrderBooks, a: asset.Margin},
		{name: "a book whose forgotten record kept a failed relay", id: "BTC-USDT", channel: channelOrderBooks, a: asset.Options},
		{name: "a book with no record once a snapshot of the channel loaded the ID's books", id: "BTC-USDT", channel: channelOrderBooks, a: asset.Futures},
		{name: "an ID with no records", id: "ETH-USDT", channel: channelOrderBooks, a: asset.Spot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, s.awaitsRecovery(tc.id, tc.channel, tc.a), "awaitsRecovery should report whether the book awaits a recovery of the channel")
		})
	}
}

func TestOrderBookStatesAwaitRecovery(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		assets     []asset.Item
		expRecords map[asset.Item]orderBookRecord
	}{
		{
			name:       "no book when the push reached none, a book which missed a push keeping its miss",
			expRecords: map[asset.Item]orderBookRecord{asset.Spot: {channel: channelOrderBooks, push: 1, missed: true}, asset.Margin: {channel: channelOrderBooks5, push: 2, missed: true}, asset.Futures: {channel: channelOrderBooks, push: 1}},
		},
		{
			name:   "the books of the assets the push recovering them reached, recorded or not, a book it did not reach keeping its miss",
			assets: []asset.Item{asset.Margin, asset.Options},
			expRecords: map[asset.Item]orderBookRecord{
				asset.Spot:    {channel: channelOrderBooks, push: 1, missed: true},
				asset.Margin:  {channel: channelOrderBooks, push: 2},
				asset.Futures: {channel: channelOrderBooks, push: 1},
				asset.Options: {channel: channelOrderBooks},
			},
		},
		{
			name:   "a book of the channel which missed a push, once the push recovering it reached it",
			assets: []asset.Item{asset.Spot},
			expRecords: map[asset.Item]orderBookRecord{
				asset.Spot:    {channel: channelOrderBooks, push: 1},
				asset.Margin:  {channel: channelOrderBooks5, push: 2, missed: true},
				asset.Futures: {channel: channelOrderBooks, push: 1},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var s orderBookStates
			ethRecords := map[asset.Item]orderBookRecord{asset.Spot: {channel: channelOrderBooks, push: 3, missed: true}}
			s.records = map[string]map[asset.Item]orderBookRecord{
				"BTC-USDT": {asset.Spot: {channel: channelOrderBooks, push: 1, missed: true}, asset.Margin: {channel: channelOrderBooks5, push: 2, missed: true}, asset.Futures: {channel: channelOrderBooks, push: 1}},
				"ETH-USDT": maps.Clone(ethRecords),
			}
			s.awaitRecovery("BTC-USDT", channelOrderBooks, tc.assets)
			assert.Equal(t, map[string]map[asset.Item]orderBookRecord{"BTC-USDT": tc.expRecords, "ETH-USDT": ethRecords}, s.records, "awaitRecovery should record only those books of the ID as awaiting the recovery")
		})
	}
	t.Run("an ID with no records", func(t *testing.T) {
		t.Parallel()
		var s orderBookStates
		s.awaitRecovery("SOL-USDT", channelOrderBooks, nil)
		assert.Empty(t, s.records, "awaitRecovery should record no book of an ID with no records when the push reached none")
		s.awaitRecovery("SOL-USDT", channelOrderBooks, []asset.Item{asset.Spot})
		assert.Equal(t, map[string]map[asset.Item]orderBookRecord{"SOL-USDT": {asset.Spot: {channel: channelOrderBooks}}}, s.records, "awaitRecovery should record the book of an asset the push reached as awaiting the recovery")
	})
}

func TestOrderBookStatesBeginRecovery(t *testing.T) {
	t.Parallel()
	conn := &subscriptionRecorderConnection{}
	books := orderBookArgument(channelOrderBooks, mainPair)
	for _, tc := range []struct {
		name     string
		conn     websocket.Connection
		argument string
		exp      bool
	}{
		{name: "the argument on the connection", conn: conn, argument: books},
		{name: "the argument on another connection", conn: &subscriptionRecorderConnection{}, argument: books, exp: true},
		{name: "another channel's argument on the connection", conn: conn, argument: orderBookArgument(channelOrderBooks5, mainPair), exp: true},
		{name: "another instrument's argument on the connection", conn: conn, argument: orderBookArgument(channelOrderBooks, perpetualSwapPair), exp: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			var s orderBookStates
			_, ok := s.beginRecovery(conn, books)
			require.True(t, ok, "beginRecovery must begin a recovery while none is under way")
			_, ok = s.beginRecovery(tc.conn, tc.argument)
			assert.Equal(t, tc.exp, ok, "beginRecovery should begin a recovery only while none of the argument on the connection is under way")
		})
	}
	t.Run("a recovery begun once the last one ended", func(t *testing.T) {
		t.Parallel()
		var s orderBookStates
		end, ok := s.beginRecovery(conn, books)
		require.True(t, ok, "beginRecovery must begin a recovery while none is under way")
		other, ok := s.beginRecovery(conn, orderBookArgument(channelOrderBooks5, mainPair))
		require.True(t, ok, "beginRecovery must begin a recovery of another argument")
		end()
		_, ok = s.beginRecovery(conn, books)
		assert.True(t, ok, "beginRecovery should begin a recovery once the last one ended")
		_, ok = s.beginRecovery(conn, orderBookArgument(channelOrderBooks5, mainPair))
		assert.False(t, ok, "ending one recovery should leave another argument's under way")
		other()
	})
}

func TestOrderBookStatesUnrelayed(t *testing.T) {
	t.Parallel()
	var s orderBookStates
	s.loadBooks("BTC-USDT", channelOrderBooks, time.Time{}, []asset.Item{asset.Spot, asset.Margin}, []asset.Item{asset.Margin})
	s.loadBooks("ETH-USDT", channelOrderBooks, time.Time{}, []asset.Item{asset.Spot}, []asset.Item{asset.Spot})
	assert.True(t, s.unrelayed("BTC-USDT", asset.Margin), "a book whose latest state failed to relay should be reported")
	assert.False(t, s.unrelayed("BTC-USDT", asset.Spot), "a book whose latest state relayed should not be reported")
	assert.False(t, s.unrelayed("BTC-USDT", asset.Futures), "a book with no record should not be reported")
	assert.False(t, s.unrelayed("SOL-USDT", asset.Spot), "an ID with no records should not be reported")
}

func TestOrderBookStatesPushedFrom(t *testing.T) {
	t.Parallel()
	earlier, pushed, later := time.UnixMilli(1659792392540), time.UnixMilli(1659792392640), time.UnixMilli(1659792392740)
	for _, tc := range []struct {
		name    string
		records map[asset.Item]orderBookRecord
		exp     bool
	}{
		{name: "a book holding the channel's pushes from the time of its equivalent's latest state", records: map[asset.Item]orderBookRecord{asset.Margin: {channel: channelOrderBooks, push: 1, updated: pushed}, asset.Spot: {channel: channelOrderBooks, push: 1, updated: pushed}}, exp: true},
		{name: "a book holding the channel's pushes from after its equivalent's latest state", records: map[asset.Item]orderBookRecord{asset.Margin: {channel: channelOrderBooks, push: 2, updated: later}, asset.Spot: {channel: channelOrderBooks, push: 1, updated: pushed}}, exp: true},
		{name: "a book holding the channel's pushes from before its equivalent's latest state", records: map[asset.Item]orderBookRecord{asset.Margin: {channel: channelOrderBooks, push: 1, updated: earlier}, asset.Spot: {channel: channelOrderBooks, push: 2, updated: pushed}}},
		{name: "a book holding the channel's pushes from before the latest state of its equivalent, which missed a push", records: map[asset.Item]orderBookRecord{asset.Margin: {channel: channelOrderBooks, push: 1, updated: earlier}, asset.Spot: {channel: channelOrderBooks, push: 2, updated: pushed, missed: true}}},
		{name: "a book holding another channel's pushes", records: map[asset.Item]orderBookRecord{asset.Margin: {channel: channelOrderBooks5, push: 2, updated: later}, asset.Spot: {channel: channelOrderBooks, push: 1, updated: pushed}}},
		{name: "a book holding a copied REST snapshot", records: map[asset.Item]orderBookRecord{asset.Margin: {channel: channelOrderBooks, push: 2, updated: later, rest: true}, asset.Spot: {channel: channelOrderBooks, push: 1, updated: pushed}}},
		{name: "a book with no record", records: map[asset.Item]orderBookRecord{asset.Spot: {channel: channelOrderBooks, push: 1, updated: pushed}}},
		{name: "a book whose equivalent has no record", records: map[asset.Item]orderBookRecord{asset.Margin: {channel: channelOrderBooks, push: 1, updated: pushed}}, exp: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, channel := range incrementalOrderBookChannels {
				t.Run(channel, func(t *testing.T) {
					t.Parallel()
					// A row's books channel records stand for the channel's
					records := make(map[asset.Item]orderBookRecord, len(tc.records))
					for a, record := range tc.records {
						if record.channel == channelOrderBooks {
							record.channel = channel
						}
						records[a] = record
					}
					var s orderBookStates
					// Another instrument's margin book holds the channel's pushes from after its spot book's, so it must not be consulted
					s.records = map[string]map[asset.Item]orderBookRecord{"BTC-USDT": records, "ETH-USDT": {asset.Margin: {channel: channel, push: 3, updated: later}, asset.Spot: {channel: channel, push: 3, updated: earlier}}}
					assert.Equal(t, tc.exp, s.pushedFrom("BTC-USDT", asset.Margin, asset.Spot, channel), "pushedFrom should report whether the margin book holds the channel's pushes from no earlier than the spot book's latest state")
				})
			}
		})
	}
	var s orderBookStates
	assert.False(t, s.pushedFrom("BTC-USDT", asset.Margin, asset.Spot, channelOrderBooks), "pushedFrom should report no book of an ID with no records")
}

func TestOrderBookStatesPushedAfter(t *testing.T) {
	t.Parallel()
	pushed := time.UnixMilli(1659792392640)
	var s orderBookStates
	s.records = map[string]map[asset.Item]orderBookRecord{"BTC-USDT": {asset.Margin: {channel: channelOrderBooks, push: 2, updated: pushed}, asset.Spot: {channel: channelOrderBooks, push: 1}}}
	assert.True(t, s.pushedAfter("BTC-USDT", asset.Margin, pushed.Add(-time.Millisecond)), "a book recorded holding a state pushed after the time should be reported")
	assert.False(t, s.pushedAfter("BTC-USDT", asset.Margin, pushed), "a book recorded holding a state pushed at the time should not be reported")
	assert.False(t, s.pushedAfter("BTC-USDT", asset.Spot, pushed.Add(-time.Millisecond)), "a book recorded with no push time should not be reported")
	assert.False(t, s.pushedAfter("BTC-USDT", asset.Futures, time.Time{}), "a book with no record should not be reported")
	assert.False(t, s.pushedAfter("ETH-USDT", asset.Margin, time.Time{}), "an ID with no records should not be reported")
}

func TestOrderBookRecordPushedLater(t *testing.T) {
	t.Parallel()
	pushed := time.UnixMilli(1659792392640)
	for _, tc := range []struct {
		name   string
		record orderBookRecord
		exp    bool
	}{
		{name: "a push of the channel after the time", record: orderBookRecord{channel: channelOrderBooks, push: 1, updated: pushed.Add(time.Millisecond)}, exp: true},
		{name: "a push of the channel at the time", record: orderBookRecord{channel: channelOrderBooks, push: 1, updated: pushed}},
		{name: "a push of the channel before the time", record: orderBookRecord{channel: channelOrderBooks, push: 1, updated: pushed.Add(-time.Millisecond)}},
		{name: "a push of another channel after the time", record: orderBookRecord{channel: channelOrderBooks5, push: 1, updated: pushed.Add(time.Millisecond)}},
		{name: "a copied REST snapshot of a push time after the time", record: orderBookRecord{channel: channelOrderBooks, push: 1, updated: pushed.Add(time.Millisecond), rest: true}},
		{name: "a record with no push time", record: orderBookRecord{channel: channelOrderBooks, push: 1}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.Equal(t, tc.exp, tc.record.pushedLater(channelOrderBooks, pushed), "pushedLater should report whether the record holds a later push of the channel")
		})
	}
}

func TestOrderBookStatesHoldsLater(t *testing.T) {
	t.Parallel()
	pushed := time.UnixMilli(1659792392640)
	var s orderBookStates
	s.records = map[string]map[asset.Item]orderBookRecord{"BTC-USDT": {asset.Spot: {channel: channelOrderBooks, push: 1, updated: pushed.Add(time.Millisecond)}}}
	assert.True(t, s.holdsLater("BTC-USDT", asset.Spot, channelOrderBooks, pushed), "holdsLater should report a book holding a later push of the channel")
	assert.False(t, s.holdsLater("BTC-USDT", asset.Spot, channelOrderBooks5, pushed), "holdsLater should not report a book holding another channel's push")
	assert.False(t, s.holdsLater("BTC-USDT", asset.Margin, channelOrderBooks, time.Time{}), "a book with no record should not be reported")
	assert.False(t, s.holdsLater("ETH-USDT", asset.Spot, channelOrderBooks, time.Time{}), "an ID with no records should not be reported")
}

func TestOrderBookStatesDeferRecovery(t *testing.T) {
	t.Parallel()
	var s orderBookStates
	s.deferRecovery("BTC-USDT", "a")
	s.deferRecovery("BTC-USDT", "a")
	s.deferRecovery("ETH-USDT", "b")
	assert.Equal(t, map[string]string{"a": "BTC-USDT", "b": "ETH-USDT"}, s.deferred, "deferRecovery should record each argument's deferred recovery once, under its ID")
}

func TestOrderBookStatesTakeDeferredRecovery(t *testing.T) {
	t.Parallel()
	var s orderBookStates
	assert.False(t, s.takeDeferredRecovery("a"), "an argument without a deferred recovery should have none to take")
	s.deferRecovery("BTC-USDT", "a")
	s.deferRecovery("BTC-USDT", "b")
	assert.True(t, s.takeDeferredRecovery("a"), "a deferred recovery should be taken")
	assert.False(t, s.takeDeferredRecovery("a"), "a deferred recovery should be taken once")
	assert.Equal(t, map[string]string{"b": "BTC-USDT"}, s.deferred, "taking a deferred recovery should leave the others")
}

func TestUnloadedEquivalentOrderbook(t *testing.T) {
	t.Parallel()
	books := func(a asset.Item, pair currency.Pair) func(string) *subscription.Subscription {
		return func(channel string) *subscription.Subscription {
			return &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: a, Pairs: currency.Pairs{pair}, QualifiedChannel: orderBookArgument(channel, pair)}
		}
	}
	margin := books(asset.Margin, mainPair)
	spot := []asset.Item{asset.Spot}
	for _, tc := range []struct {
		name             string
		channels         []string
		reached          []asset.Item
		sub              func(channel string) *subscription.Subscription
		subscribing      bool
		trackedElsewhere bool
		otherConn        bool
		noConn           bool
		typedNilConn     bool
		held             bool
		invalid          bool
		pairDisabled     bool
		assetDisabled    bool
		exp              bool
	}{
		{name: "a margin book missed while its subscription is tracked", reached: spot, sub: margin, exp: true},
		{name: "a spot book missed while its subscription is tracked", reached: []asset.Item{asset.Margin}, sub: books(asset.Spot, mainPair), exp: true},
		{name: "a book missed while its subscription is tracked on another connection", reached: spot, sub: margin, trackedElsewhere: true, exp: true},
		{name: "a book missed while its subscription is being subscribed on the connection", reached: spot, sub: margin, subscribing: true, exp: true},
		{name: "a book missed while its subscription is being subscribed on another connection", reached: spot, sub: margin, subscribing: true, otherConn: true},
		{name: "a book missed while its subscription is being subscribed with no connection", reached: spot, sub: margin, subscribing: true, noConn: true},
		{name: "a book missed while its subscription is being subscribed with a typed-nil connection", reached: spot, sub: margin, subscribing: true, typedNilConn: true},
		{name: "a book missed while its pair is disabled and its subscription is tracked", reached: spot, sub: margin, pairDisabled: true, exp: true},
		{name: "a book missed while its asset is disabled and its subscription is tracked", reached: spot, sub: margin, assetDisabled: true, exp: true},
		{name: "a book missed with no connection while its subscription is tracked", reached: spot, sub: margin, noConn: true, exp: true},
		{name: "a book missed with a typed-nil connection while its subscription is tracked", reached: spot, sub: margin, typedNilConn: true, exp: true},
		{name: "a book missed while its subscription spells the argument with other members", reached: spot, sub: func(channel string) *subscription.Subscription {
			sub := margin(channel)
			sub.QualifiedChannel = `{"instId":"BTC-USDT","channel":"` + channel + `","extraParams":"{\"updateInterval\":\"0\"}"}`
			return sub
		}, exp: true},
		{name: "a book missed while a native subscription of its asset is tracked", reached: spot, sub: func(channel string) *subscription.Subscription {
			return &subscription.Subscription{Channel: channel, Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, QualifiedChannel: orderBookArgument(channel, mainPair)}
		}, exp: true},
		{name: "a book missed while a subscription of its asset to a shallower channel is tracked", reached: spot, sub: func(channel string) *subscription.Subscription {
			return margin(orderBookDepthChannels[slices.Index(orderBookDepthChannels, channel)+1])
		}, exp: true},
		{name: "a book missed while a native subscription of its asset to the five-level channel is tracked", reached: spot, sub: func(string) *subscription.Subscription {
			return &subscription.Subscription{Channel: channelOrderBooks5, Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, QualifiedChannel: orderBookArgument(channelOrderBooks5, mainPair)}
		}, exp: true},
		{name: "a book missed while a subscription of its asset to a shallower channel is being subscribed on the connection", reached: spot, sub: func(string) *subscription.Subscription {
			return margin(channelBBOTBT)
		}, subscribing: true, exp: true},
		{name: "a book missed while a subscription of its asset to a deeper channel is tracked", channels: []string{channelOrderBooks, channelOrderBooksRPI, channelOrderBooks50TBT}, reached: spot, sub: func(channel string) *subscription.Subscription {
			return margin(orderBookDepthChannels[slices.Index(orderBookDepthChannels, channel)-1])
		}},
		{name: "a book missed while a subscription of its asset for another pair is tracked", reached: spot, sub: books(asset.Margin, currency.NewPair(currency.ETH, currency.USDT))},
		{name: "a book missed while only a subscription of the reached asset is tracked", reached: spot, sub: books(asset.Spot, mainPair)},
		{name: "a book missed with no subscription", reached: spot},
		{name: "a book the store holds", reached: spot, sub: margin, held: true},
		{name: "a book the store holds invalid", reached: spot, sub: margin, held: true, invalid: true},
		{name: "both books reached", reached: []asset.Item{asset.Spot, asset.Margin}, sub: margin},
		{name: "no book reached", sub: margin},
		{name: "a swap book reached", reached: []asset.Item{asset.PerpetualSwap}, sub: books(asset.Spot, mainPair)},
		{name: "a snapshot-only channel", channels: []string{channelOrderBooks5, channelBBOTBT}, reached: spot, sub: margin},
		{name: "a channel of no order book", channels: []string{channelTickers}, reached: spot, sub: margin},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			channels := tc.channels
			if channels == nil {
				channels = incrementalOrderBookChannels
			}
			for _, channel := range channels {
				t.Run(channel, func(t *testing.T) {
					t.Parallel()
					ex := new(Exchange)
					require.NoError(t, testexch.Setup(ex), "Setup must not error")
					ex.Name = t.Name()
					conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
					require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
					var c websocket.Connection = conn
					switch {
					case tc.noConn:
						c = nil
					case tc.typedNilConn:
						c = (*subscriptionRecorderConnection)(nil)
					}
					if tc.sub != nil {
						sub := tc.sub(channel)
						switch {
						case tc.subscribing:
							sentOn := c
							if tc.otherConn {
								sentOn = &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
							}
							ex.subscriptionRequests.send(sentOn, &WebsocketSubscriptionRequest{ID: "1", Operation: operationSubscribe, subs: subscription.List{sub}})
						case tc.trackedElsewhere:
							other := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
							require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, other), "TrackTestConnection must not error")
							require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(other, sub), "AddSuccessfulSubscriptions must not error")
						default:
							require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
						}
					}
					if tc.held {
						require.NoError(t, ex.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{Exchange: ex.Name, Pair: mainPair, Asset: asset.Margin, LastUpdateID: 7, LastUpdated: time.UnixMilli(1659792392440), Bids: orderbook.Levels{{Price: 100, Amount: 1}}, Asks: orderbook.Levels{{Price: 101, Amount: 1}}}), "LoadSnapshot must not error")
						if tc.invalid {
							require.NoError(t, ex.Websocket.Orderbook.InvalidateOrderbook(mainPair, asset.Margin), "InvalidateOrderbook must not error")
						}
					}
					if tc.pairDisabled || tc.assetDisabled {
						setWebsocketTestPairEnabled(t, ex, asset.Margin, tc.assetDisabled, false)
					}
					assert.Equal(t, tc.exp, ex.unloadedEquivalentOrderbook(c, channel, mainPair, tc.reached), "unloadedEquivalentOrderbook should report a missed book the store does not hold only while a subscription of its asset which the channel keeps is tracked or being subscribed on the connection")
				})
			}
		})
	}

	t.Run("a book missed while a native subscription of its asset to any shallower channel is tracked or being subscribed on the connection", func(t *testing.T) {
		t.Parallel()
		for _, channel := range incrementalOrderBookChannels {
			for _, shallower := range orderBookDepthChannels[slices.Index(orderBookDepthChannels, channel)+1:] {
				for _, subscribing := range []bool{false, true} {
					state := " tracked"
					if subscribing {
						state = " being subscribed"
					}
					t.Run(channel+" with "+shallower+state, func(t *testing.T) {
						t.Parallel()
						ex := new(Exchange)
						require.NoError(t, testexch.Setup(ex), "Setup must not error")
						conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
						require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
						sub := &subscription.Subscription{Channel: shallower, Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, QualifiedChannel: orderBookArgument(shallower, mainPair)}
						if subscribing {
							ex.subscriptionRequests.send(conn, &WebsocketSubscriptionRequest{ID: "1", Operation: operationSubscribe, subs: subscription.List{sub}})
						} else {
							require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
						}
						assert.True(t, ex.unloadedEquivalentOrderbook(conn, channel, mainPair, []asset.Item{asset.Spot}), "unloadedEquivalentOrderbook should report the missed margin book")
					})
				}
			}
		}
	})
}

func TestRecoverOrderBook(t *testing.T) {
	t.Parallel()
	const argument = `{"channel":"books","instId":"BTC-USDT"}`
	books := func(a asset.Item) *subscription.Subscription {
		return &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: a, Pairs: currency.Pairs{mainPair}, QualifiedChannel: argument}
	}
	t.Run("resubscribes the channel's subscriptions on the connection", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		spot, margin := books(asset.Spot), books(asset.Margin)
		tickers := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT"}`}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, spot, margin, tickers), "AddSuccessfulSubscriptions must not error")
		for _, s := range []*subscription.Subscription{spot, margin, tickers} {
			require.NoError(t, conn.Subscriptions().Add(s), "the connection must hold the subscription")
		}
		require.NoError(t, ex.recoverOrderBook(t.Context(), conn, channelOrderBooks, mainPair, nil, errInvalidOrderbookSequence), "recoverOrderBook must not error")
		require.Eventually(t, func() bool { return len(conn.Requests()) == 2 }, time.Second, 10*time.Millisecond, "recoverOrderBook must unsubscribe and subscribe the channel")
		for _, req := range conn.Requests() {
			assert.ElementsMatch(t, subscription.List{spot, margin}, req.subs, "recoverOrderBook should renew the channel's subscriptions alone")
		}
	})

	t.Run("resubscribes a tracked subscription the connection holds under a key of the caller's", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		spot := books(asset.Spot)
		spot.Key = "caller key"
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, spot), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.Subscriptions().Add(spot), "the connection must hold the subscription")
		require.NoError(t, ex.recoverOrderBook(t.Context(), conn, channelOrderBooks, mainPair, nil, errInvalidOrderbookSequence), "recoverOrderBook must not error")
		require.Eventually(t, func() bool { return len(conn.Requests()) == 2 }, time.Second, 10*time.Millisecond, "recoverOrderBook must unsubscribe and subscribe the channel")
		for _, req := range conn.Requests() {
			assert.Equal(t, subscription.List{spot}, req.subs, "recoverOrderBook should renew the subscription")
		}
	})

	t.Run("resubscribes a subscription naming its instrument in Params", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		params := &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Spot, Params: map[string]any{"instId": mainPair.String()}, QualifiedChannel: argument}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, params), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.Subscriptions().Add(params), "the connection must hold the subscription")
		require.NoError(t, ex.recoverOrderBook(t.Context(), conn, channelOrderBooks, mainPair, nil, errInvalidOrderbookSequence), "recoverOrderBook must not error")
		require.Eventually(t, func() bool { return len(conn.Requests()) == 2 }, time.Second, 10*time.Millisecond, "recoverOrderBook must unsubscribe and subscribe the channel")
		assert.False(t, ex.orderBookStates.takeDeferredRecovery(argument), "recoverOrderBook should leave no recovery deferred for the argument")
	})

	t.Run("finds a subscription whose argument names no book by its channel and pair", func(t *testing.T) {
		t.Parallel()
		for _, channel := range incrementalOrderBookChannels {
			t.Run(channel, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
				require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
				sub := &subscription.Subscription{Channel: channel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}}
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
				require.NoError(t, conn.Subscriptions().Add(sub), "the connection must hold the subscription")
				held := ex.orderBookStates.lock(mainPair.String())
				err := ex.recoverOrderBook(t.Context(), conn, channel, mainPair, []asset.Item{asset.Spot}, errInvalidOrderbookSequence)
				awaiting := !ex.orderBookStates.missed(mainPair.String(), channel, asset.Spot)
				ex.orderBookStates.unlock(mainPair.String(), held)
				require.NoError(t, err, "recoverOrderBook must find the subscription by its channel and pair")
				assert.True(t, awaiting, "the book should await the resubscription's snapshot")
			})
		}
	})

	for name, qualified := range map[string]string{
		"spelt differently":      `{ "instId": "BTC-USDT", "channel": "books" }`,
		"carrying other members": `{"channel":"books","instId":"BTC-USDT","extraParams":"{\"updateInterval\":\"0\"}"}`,
	} {
		t.Run("resubscribes a Params-only subscription whose argument is "+name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
			require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
			params := &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Spot, Params: map[string]any{"instId": mainPair.String()}, QualifiedChannel: qualified}
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, params), "AddSuccessfulSubscriptions must not error")
			require.NoError(t, conn.Subscriptions().Add(params), "the connection must hold the subscription")
			require.NoError(t, ex.recoverOrderBook(t.Context(), conn, channelOrderBooks, mainPair, nil, errInvalidOrderbookSequence), "recoverOrderBook must not error")
			require.Eventually(t, func() bool { return len(conn.Requests()) == 2 }, time.Second, 10*time.Millisecond, "recoverOrderBook must unsubscribe and subscribe the channel")
			for _, req := range conn.Requests() {
				assert.Equal(t, subscription.List{params}, req.subs, "recoverOrderBook should renew the subscription")
			}
		})
	}

	t.Run("a resubscription satisfies the recovery deferred for its argument", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		spot := books(asset.Spot)
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, spot), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.Subscriptions().Add(spot), "the connection must hold the subscription")
		ex.orderBookStates.deferRecovery(mainPair.String(), argument)
		require.NoError(t, ex.recoverOrderBook(t.Context(), conn, channelOrderBooks, mainPair, nil, errOrderbookSourceChanged), "recoverOrderBook must not error")
		require.Eventually(t, func() bool { return len(conn.Requests()) == 2 }, time.Second, 10*time.Millisecond, "recoverOrderBook must unsubscribe and subscribe the channel")
		assert.False(t, ex.orderBookStates.takeDeferredRecovery(argument), "the resubscription should leave no recovery deferred for its argument")
	})

	t.Run("a resubscription leaves a book which missed a push and which the recovering push did not reach to its own recovery", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		spot := books(asset.Spot)
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, spot), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.Subscriptions().Add(spot), "the connection must hold the subscription")
		ex.orderBookStates.loadBooks(mainPair.String(), channelOrderBooks, time.UnixMilli(1659792392540), []asset.Item{asset.Spot, asset.Margin}, nil)
		ex.orderBookStates.miss(mainPair.String(), channelOrderBooks, []asset.Item{asset.Spot}, time.UnixMilli(1659792392640))
		require.True(t, ex.orderBookStates.missed(mainPair.String(), channelOrderBooks, asset.Margin), "the margin book must be recorded as having missed a push")
		// A push recovers under the ID's lock, which keeps the unsubscription from dropping the records first
		held := ex.orderBookStates.lock(mainPair.String())
		err := ex.recoverOrderBook(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, errInvalidOrderbookSequence)
		missed := ex.orderBookStates.missed(mainPair.String(), channelOrderBooks, asset.Margin)
		ex.orderBookStates.unlock(mainPair.String(), held)
		require.NoError(t, err, "recoverOrderBook must not error")
		assert.True(t, missed, "the margin book the recovering push did not reach should keep its miss, as the resubscription's snapshot need not arrive")
		require.Eventually(t, func() bool { return len(conn.Requests()) == 2 }, time.Second, 10*time.Millisecond, "recoverOrderBook must unsubscribe and subscribe the channel")
	})

	t.Run("a resubscription leaves the books of the assets the recovering push reached awaiting its snapshot, whatever asset its subscription names", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		// OKX names no asset in a push, so a push on the margin subscription reaches the spot book too
		margin := books(asset.Margin)
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, margin), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.Subscriptions().Add(margin), "the connection must hold the subscription")
		// A snapshot of the channel loaded the margin book alone, as the spot pair was disabled
		ex.orderBookStates.loadBooks(mainPair.String(), channelOrderBooks, time.UnixMilli(1659792392540), []asset.Item{asset.Margin}, nil)
		ex.orderBookStates.load(mainPair.String(), channelOrderBooks, argument, false)
		require.True(t, ex.orderBookStates.missed(mainPair.String(), channelOrderBooks, asset.Spot), "the spot book the snapshot did not reach must be reported as missing it")
		held := ex.orderBookStates.lock(mainPair.String())
		// The spot pair is enabled and the margin pair disabled, so the recovering push reached the spot book alone
		err := ex.recoverOrderBook(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, errInvalidOrderbookSequence)
		missed := ex.orderBookStates.missed(mainPair.String(), channelOrderBooks, asset.Spot)
		ex.orderBookStates.unlock(mainPair.String(), held)
		require.NoError(t, err, "recoverOrderBook must not error")
		assert.False(t, missed, "the spot book the recovering push reached should await the resubscription's snapshot")
		require.Eventually(t, func() bool { return len(conn.Requests()) == 2 }, time.Second, 10*time.Millisecond, "recoverOrderBook must unsubscribe and subscribe the channel")
	})

	t.Run("defers a recovery while another of the argument on the connection is under way", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore(), reply: acknowledgeArguments}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		subs := subscription.List{books(asset.Spot), books(asset.Margin)}
		for _, s := range subs {
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
			require.NoError(t, conn.Subscriptions().Add(s), "the connection must hold the subscription")
		}
		argument := orderBookArgument(channelOrderBooks, mainPair)
		// A recovery under way may not yet have set its subscriptions resubscribing
		endRecovery, ok := ex.orderBookStates.beginRecovery(conn, argument)
		require.True(t, ok, "beginRecovery must begin a recovery")
		boundedSynctest(t, func(t *testing.T) { //nolint:thelper // A test the helper runs, not a helper
			require.NoError(t, ex.recoverOrderBook(t.Context(), conn, channelOrderBooks, mainPair, nil, errInvalidOrderbookSequence), "recoverOrderBook must not error")
			synctest.Wait()
			assert.Empty(t, conn.Requests(), "nothing should be sent while another recovery of the argument is under way")
			for _, s := range subs {
				assert.Equalf(t, subscription.SubscribedState, s.State(), "the %s subscription should be left to the recovery under way", s.Asset)
			}
			assert.True(t, ex.orderBookStates.takeDeferredRecovery(argument), "the recovery should be deferred to the channel's next push")
			endRecovery()
			require.NoError(t, ex.recoverOrderBook(t.Context(), conn, channelOrderBooks, mainPair, nil, errInvalidOrderbookSequence), "recoverOrderBook must not error")
			synctest.Wait()
			requests := conn.Requests()
			require.Len(t, requests, 2, "the channel must be resubscribed once the other recovery ends")
			assert.Equal(t, operationUnsubscribe, requests[0].Operation, "the first request should unsubscribe")
			assert.Equal(t, operationSubscribe, requests[1].Operation, "the second request should subscribe again")
			for _, s := range subs {
				assert.Equalf(t, subscription.SubscribedState, s.State(), "the %s subscription should be subscribed", s.Asset)
			}
		})
	})

	t.Run("keeps its recovery under way until the resubscription and any repeat end", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name        string
			unsubscribe func(*WebsocketSubscriptionRequest) ([][]byte, error)
		}{
			{name: "the manager's subscribe", unsubscribe: acknowledgeArguments},
			{name: "the repeated subscribe once OKX refuses the unsubscribe", unsubscribe: rejectArguments(0)},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
				require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
				sub := books(asset.Spot)
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
				require.NoError(t, conn.Subscriptions().Add(sub), "the connection must hold the subscription")
				boundedSynctest(t, func(t *testing.T) { //nolint:thelper // A test the helper runs, not a helper
					answer := make(chan struct{})
					conn.reply = func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
						if req.Operation == operationUnsubscribe {
							return tc.unsubscribe(req)
						}
						<-answer
						return acknowledgeArguments(req)
					}
					require.NoError(t, ex.recoverOrderBook(t.Context(), conn, channelOrderBooks, mainPair, nil, errInvalidOrderbookSequence), "recoverOrderBook must not error")
					synctest.Wait()
					requests := conn.Requests()
					require.Len(t, requests, 2, "the recovery must be awaiting the answer to its subscribe")
					assert.Equal(t, operationSubscribe, requests[1].Operation, "the second request should subscribe")
					assert.True(t, recoveryUnderWay(ex, conn), "the recovery should be under way until its subscribe is answered")
					close(answer)
					synctest.Wait()
					assert.False(t, recoveryUnderWay(ex, conn), "the recovery should end once its subscribe is answered")
					assert.Equal(t, subscription.SubscribedState, sub.State(), "the subscription should be subscribed")
				})
			})
		}
	})

	t.Run("subscribes again when OKX leaves the unsubscribe unacknowledged", func(t *testing.T) {
		t.Parallel()
		for name, unsubscribed := range map[string]func(*WebsocketSubscriptionRequest) ([][]byte, error){
			"refused":    rejectArguments(0),
			"unanswered": func(*WebsocketSubscriptionRequest) ([][]byte, error) { return nil, nil },
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore(), reply: func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
					if req.Operation == operationUnsubscribe {
						return unsubscribed(req)
					}
					return acknowledgeArguments(req)
				}}
				require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
				subs := subscription.List{books(asset.Spot), books(asset.Margin)}
				for _, s := range subs {
					require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
					require.NoError(t, conn.Subscriptions().Add(s), "the connection must hold the subscription")
				}
				boundedSynctest(t, func(t *testing.T) { //nolint:thelper // A test the helper runs, not a helper
					require.NoError(t, ex.recoverOrderBook(t.Context(), conn, channelOrderBooks, mainPair, nil, errInvalidOrderbookSequence), "recoverOrderBook must not error")
					time.Sleep(websocketResponseMaxLimit + time.Second)
					synctest.Wait()
					requests := conn.Requests()
					require.Len(t, requests, 2, "recoverOrderBook must unsubscribe and subscribe the channel")
					assert.Equal(t, operationUnsubscribe, requests[0].Operation, "the first request should unsubscribe")
					assert.Equal(t, operationSubscribe, requests[1].Operation, "the second request should subscribe again")
					assert.ElementsMatch(t, subs, requests[1].subs, "the channel's subscriptions should be subscribed again")
					for _, s := range subs {
						assert.Equalf(t, subscription.SubscribedState, s.State(), "the %s subscription should be subscribed", s.Asset)
						assert.Samef(t, s, ex.Websocket.GetSubscription(s), "the %s subscription should stay tracked", s.Asset)
						assert.Samef(t, s, conn.Subscriptions().Get(s), "the connection should keep the %s subscription", s.Asset)
					}
					assert.Empty(t, ex.subscriptionRequests.unansweredConnections(), "nothing should stay recorded as unanswered once OKX acknowledges the subscription")
				})
			})
		}
	})

	for _, tc := range []struct {
		name  string
		reply func(*WebsocketSubscriptionRequest) ([][]byte, error)
	}{
		{name: "refuses to subscribe again", reply: rejectArguments(0)},
		{name: "refuses the unsubscribe and leaves the repeated subscribe unanswered", reply: func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
			if req.Operation == operationUnsubscribe {
				return rejectArguments(0)(req)
			}
			return nil, nil
		}},
		{name: "leaves the unsubscribe and the repeated subscribe unanswered", reply: func(*WebsocketSubscriptionRequest) ([][]byte, error) { return nil, nil }},
	} {
		t.Run("leaves a subscription subscribed for a later recovery when OKX "+tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore(), reply: tc.reply}
			require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
			spot := books(asset.Spot)
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, spot), "AddSuccessfulSubscriptions must not error")
			require.NoError(t, conn.Subscriptions().Add(spot), "the connection must hold the subscription")
			boundedSynctest(t, func(t *testing.T) { //nolint:thelper // A test the helper runs, not a helper
				for recovery := range 2 {
					require.NoErrorf(t, ex.recoverOrderBook(t.Context(), conn, channelOrderBooks, mainPair, nil, errInvalidOrderbookSequence), "recoverOrderBook must not error in recovery %d", recovery)
					time.Sleep(2*websocketResponseMaxLimit + time.Second)
					synctest.Wait()
					assert.Lenf(t, conn.Requests(), 2*(recovery+1), "recovery %d should unsubscribe and subscribe the channel and request nothing more", recovery)
					assert.Equalf(t, subscription.SubscribedState, spot.State(), "the subscription should be left subscribed after recovery %d", recovery)
				}
				assert.Same(t, spot, ex.Websocket.GetSubscription(spot), "the subscription should stay tracked")
			})
		})
	}

	t.Run("subscribes again those still resubscribing which both stores hold once the connection's turn is taken", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			margin bool
			change func(*testing.T, *Exchange, *subscriptionRecorderConnection, *subscription.Subscription)
			expSub bool
		}{
			{name: "a subscription left as it was", expSub: true},
			{name: "a subscription a flush removed", change: func(t *testing.T, ex *Exchange, conn *subscriptionRecorderConnection, s *subscription.Subscription) {
				t.Helper()
				assert.NoError(t, ex.Websocket.RemoveSubscriptions(conn, s), "RemoveSubscriptions should not error")
				assert.NoError(t, conn.Subscriptions().Remove(s), "the connection should drop the subscription")
			}},
			{name: "a subscription the manager no longer tracks", change: func(t *testing.T, ex *Exchange, conn *subscriptionRecorderConnection, s *subscription.Subscription) {
				t.Helper()
				assert.NoError(t, ex.Websocket.RemoveSubscriptions(conn, s), "RemoveSubscriptions should not error")
				assert.NoError(t, s.SetState(subscription.ResubscribingState), "SetState should not error")
			}},
			{name: "a subscription the manager tracks another in place of", change: func(t *testing.T, ex *Exchange, conn *subscriptionRecorderConnection, s *subscription.Subscription) {
				t.Helper()
				assert.NoError(t, ex.Websocket.RemoveSubscriptions(conn, s), "RemoveSubscriptions should not error")
				assert.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s.Clone()), "the manager should track the replacement")
				assert.NoError(t, s.SetState(subscription.ResubscribingState), "SetState should not error")
				assert.NotSame(t, s, ex.Websocket.GetSubscription(s), "the subscription's key should find the replacement")
			}},
			{name: "a subscription the connection no longer holds", change: func(t *testing.T, _ *Exchange, conn *subscriptionRecorderConnection, s *subscription.Subscription) {
				t.Helper()
				assert.NoError(t, conn.Subscriptions().Remove(s), "the connection should drop the subscription")
			}},
			{name: "a subscription the connection holds another in place of", change: func(t *testing.T, _ *Exchange, conn *subscriptionRecorderConnection, s *subscription.Subscription) {
				t.Helper()
				assert.NoError(t, conn.Subscriptions().Remove(s), "the connection should drop the subscription")
				assert.NoError(t, conn.Subscriptions().Add(s.Clone()), "the connection should hold the replacement")
			}},
			{name: "a subscription no longer resubscribing", change: func(t *testing.T, _ *Exchange, _ *subscriptionRecorderConnection, s *subscription.Subscription) {
				t.Helper()
				assert.NoError(t, s.SetState(subscription.SubscribedState), "SetState should not error")
			}},
			{name: "a subscription a flush is unsubscribing", change: func(t *testing.T, _ *Exchange, _ *subscriptionRecorderConnection, s *subscription.Subscription) {
				t.Helper()
				assert.NoError(t, s.SetState(subscription.UnsubscribingState), "SetState should not error")
			}},
			{name: "a spot subscription whose margin equivalent a flush removed", margin: true, change: func(t *testing.T, ex *Exchange, conn *subscriptionRecorderConnection, _ *subscription.Subscription) {
				t.Helper()
				margin := conn.Subscriptions().Get(books(asset.Margin))
				if !assert.NotNil(t, margin, "the connection should hold the margin subscription") {
					return
				}
				assert.NoError(t, ex.Websocket.RemoveSubscriptions(conn, margin), "RemoveSubscriptions should not error")
				assert.NoError(t, conn.Subscriptions().Remove(margin), "the connection should drop the margin subscription")
			}, expSub: true},
			{name: "a spot subscription whose margin equivalent a flush added", change: func(t *testing.T, ex *Exchange, conn *subscriptionRecorderConnection, _ *subscription.Subscription) {
				t.Helper()
				margin := books(asset.Margin)
				assert.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, margin), "AddSuccessfulSubscriptions should not error")
				assert.NoError(t, conn.Subscriptions().Add(margin), "the connection should hold the margin subscription")
			}, expSub: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
				require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
				spot := books(asset.Spot)
				subs := subscription.List{spot}
				if tc.margin {
					subs = append(subs, books(asset.Margin))
				}
				for _, s := range subs {
					require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
					require.NoError(t, conn.Subscriptions().Add(s), "the connection must hold the subscription")
				}
				boundedSynctest(t, func(t *testing.T) { //nolint:thelper // A test the helper runs, not a helper
					changed := make(chan struct{})
					var left subscription.State
					conn.reply = func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
						if req.Operation == operationSubscribe {
							return acknowledgeArguments(req)
						}
						// A flush waiting for the connection's turn takes it before the recovery subscribes again
						go func() {
							defer close(changed)
							endTurn, err := ex.subscriptionTurns.begin(t.Context(), conn)
							if !assert.NoError(t, err, "the flush should take the connection's turn") {
								return
							}
							defer endTurn()
							synctest.Wait()
							if tc.change != nil {
								tc.change(t, ex, conn, spot)
							}
							left = spot.State()
						}()
						synctest.Wait()
						return rejectArguments(0)(req)
					}
					require.NoError(t, ex.recoverOrderBook(t.Context(), conn, channelOrderBooks, mainPair, nil, errInvalidOrderbookSequence), "recoverOrderBook must not error")
					<-changed
					synctest.Wait()
					requests := conn.Requests()
					require.NotEmpty(t, requests, "recoverOrderBook must unsubscribe the channel")
					assert.ElementsMatch(t, subs, requests[0].subs, "the channel's subscriptions should be unsubscribed")
					if !tc.expSub {
						assert.Len(t, requests, 1, "nothing should be subscribed again")
						assert.Equal(t, left, spot.State(), "the subscription should keep the state the change left it in")
						return
					}
					require.Len(t, requests, 2, "the subscription must be subscribed again")
					assert.Equal(t, subscription.List{spot}, requests[1].subs, "only the subscription still resubscribing which both stores hold should be subscribed again")
					assert.Equal(t, []SubscriptionArgument{{Channel: channelOrderBooks, InstrumentID: mainPair}}, requests[1].Arguments, "the request should send the subscription's argument, so OKX pushes a snapshot")
					assert.Equal(t, subscription.SubscribedState, spot.State(), "the subscription should be subscribed")
				})
			})
		}
	})

	t.Run("subscribes again a subscription whose own key finds another the connection holds", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name        string
			ignoreAsset bool
		}{
			{name: "the default key, beside a subscription to another of the pair's books"},
			{name: "a key ignoring the asset, beside a spot subscription to another of the pair's books", ignoreAsset: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				ex.Name = t.Name()
				conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore(), reply: func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
					if req.Operation == operationUnsubscribe {
						return rejectArguments(0)(req)
					}
					return acknowledgeArguments(req)
				}}
				require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
				broad := &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, QualifiedChannel: orderBookArgument(channelOrderBooks5, mainPair)}
				neighbour := books(asset.Margin)
				if tc.ignoreAsset {
					broad.SetKey(subscription.IgnoringAssetKey{Subscription: broad})
					neighbour = books(asset.Spot)
				}
				neighbour.SetKey(subscriptionKey{neighbour})
				for _, s := range []*subscription.Subscription{broad, neighbour} {
					require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
					require.NoError(t, conn.Subscriptions().Add(s), "the connection must hold the subscription")
				}
				key, ok := broad.EnsureKeyed().(subscription.MatchableKey)
				require.True(t, ok && key.Match(subscriptionKey{neighbour}), "the broad subscription's key must find its neighbour")
				boundedSynctest(t, func(t *testing.T) { //nolint:thelper // A test the helper runs, not a helper
					// The stores visit their entries in random order, so the broad key finds the neighbour first in about one lookup in eight
					for attempt := range 200 {
						sent := len(conn.Requests())
						require.NoErrorf(t, ex.recoverOrderBook(t.Context(), conn, channelOrderBooks5, mainPair, nil, errInvalidOrderbookSequence), "recoverOrderBook must not error in attempt %d", attempt)
						synctest.Wait()
						requests := conn.Requests()[sent:]
						require.Lenf(t, requests, 2, "recoverOrderBook must unsubscribe and subscribe again in attempt %d", attempt)
						require.Equalf(t, operationSubscribe, requests[1].Operation, "the second request must subscribe in attempt %d", attempt)
						require.Equalf(t, subscription.List{broad}, requests[1].subs, "the subscription must be subscribed again in attempt %d", attempt)
						require.Equalf(t, subscription.SubscribedState, broad.State(), "the subscription OKX acknowledged must be marked subscribed in attempt %d", attempt)
					}
				})
				assert.Equal(t, subscription.SubscribedState, neighbour.State(), "the subscription to the pair's other books should stay subscribed")
			})
		}
	})

	t.Run("chooses each repeated request from the subscriptions still resubscribing which both stores hold then", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name    string
			replace func(*testing.T, *Exchange, *subscriptionRecorderConnection, *subscription.Subscription)
		}{
			{name: "a subscription the connection holds another in place of once an earlier request is sent", replace: func(t *testing.T, _ *Exchange, conn *subscriptionRecorderConnection, s *subscription.Subscription) {
				t.Helper()
				r := s.Clone()
				r.SetKey(subscriptionKey{r})
				assert.NoError(t, conn.Subscriptions().Remove(s), "the connection should drop the subscription")
				assert.NoError(t, conn.Subscriptions().Add(r), "the connection should hold the replacement")
				assert.Same(t, r, conn.Subscriptions().Get(s), "the subscription's key should find the replacement")
			}},
			{name: "a subscription the manager tracks another in place of once an earlier request is sent", replace: func(t *testing.T, ex *Exchange, conn *subscriptionRecorderConnection, s *subscription.Subscription) {
				t.Helper()
				r := s.Clone()
				r.SetKey(subscriptionKey{r})
				assert.NoError(t, ex.Websocket.RemoveSubscriptions(conn, s), "RemoveSubscriptions should not error")
				assert.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, r), "the manager should track the replacement")
				assert.NoError(t, s.SetState(subscription.ResubscribingState), "SetState should not error")
				assert.Same(t, r, ex.Websocket.GetSubscription(s), "the subscription's key should find the replacement")
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				ex.Name = t.Name()
				// OKX may echo the configured argument as the plain one, so each goes in its own request
				plain, configured := books(asset.Spot), books(asset.Spot)
				configured.QualifiedChannel = `{"channel":"books","instId":"BTC-USDT","extraParams":"{\"updateInterval\":\"0\"}"}`
				var first, other *subscription.Subscription
				conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
				conn.reply = func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
					if req.Operation == operationUnsubscribe {
						return rejectArguments(0)(req)
					}
					if first == nil && assert.Len(t, req.subs, 1, "each subscribe request should carry one subscription") {
						first, other = req.subs[0], configured
						if first == configured {
							other = plain
						}
						tc.replace(t, ex, conn, other)
					}
					return acknowledgeArguments(req)
				}
				require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
				for _, s := range []*subscription.Subscription{plain, configured} {
					s.SetKey(subscriptionKey{s})
					require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
					require.NoError(t, conn.Subscriptions().Add(s), "the connection must hold the subscription")
				}
				boundedSynctest(t, func(t *testing.T) { //nolint:thelper // A test the helper runs, not a helper
					require.NoError(t, ex.recoverOrderBook(t.Context(), conn, channelOrderBooks, mainPair, nil, errInvalidOrderbookSequence), "recoverOrderBook must not error")
					synctest.Wait()
					var subscribed []subscription.List
					for _, req := range conn.Requests() {
						if req.Operation == operationSubscribe {
							subscribed = append(subscribed, req.subs)
						}
					}
					require.NotNil(t, other, "the recovery must subscribe again")
					assert.Equal(t, []subscription.List{{first}}, subscribed, "only the subscription both stores still hold should be subscribed again")
					assert.Equal(t, subscription.SubscribedState, first.State(), "the subscription OKX acknowledged should be marked subscribed")
					assert.Equal(t, subscription.ResubscribingState, other.State(), "the replaced subscription should stay resubscribing")
				})
			})
		}
	})

	t.Run("a book whose recovery's unsubscribe OKX refuses is valid again once its repeated subscription's snapshot arrives", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			// addMargin has a flush add the margin equivalent while OKX holds its reply to the unsubscribe
			addMargin bool
		}{
			{name: "alone"},
			{name: "while a flush adds its margin equivalent", addMargin: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				var snapshots atomic.Int64
				received, release := make(chan struct{}), make(chan struct{})
				var receivedOnce, releaseOnce sync.Once
				releaseReply := func() { releaseOnce.Do(func() { close(release) }) }
				defer releaseReply()
				srv := &websocketTestServer{
					reject: func(_, operation string, _ json.RawMessage) string {
						if operation != operationUnsubscribe {
							return ""
						}
						if tc.addMargin {
							receivedOnce.Do(func() { close(received) })
							select {
							case <-release:
							case <-time.After(5 * time.Second):
							}
						}
						return "60012"
					},
					push: func(_ string, arg json.RawMessage) []string {
						if !strings.Contains(string(arg), `"books"`) {
							return nil
						}
						seq := 10 * snapshots.Add(1)
						return []string{fmt.Sprintf(`{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"snapshot","data":[{"asks":[["101","1","0","1"]],"bids":[["100","1","0","1"]],"ts":"%d","prevSeqId":-1,"seqId":%d}]}`, 1659792392540+seq, seq)}
					},
				}
				spot := &subscription.Subscription{Enabled: true, Channel: subscription.OrderbookChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}}
				// Its own name keeps its books apart from those of the tests alongside
				ex := newWebsocketTestExchange(t, srv, false, subscription.List{spot}, func(ex *Exchange) { ex.Name = t.Name() })
				assets := []asset.Item{asset.Spot}
				if tc.addMargin {
					assets = append(assets, asset.Margin)
				}
				lastUpdateIDs := func(want int64) bool {
					for _, a := range assets {
						if id, err := ex.Websocket.Orderbook.LastUpdateID(mainPair, a); err != nil || id != want {
							return false
						}
					}
					return true
				}
				require.Eventually(t, func() bool { return lastUpdateIDs(10) }, 5*time.Second, 10*time.Millisecond, "the books must load from the first snapshot")
				conn, err := ex.Websocket.GetConnection(publicConnection)
				require.NoError(t, err, "GetConnection must not error")
				gap := []byte(`{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"update","data":[{"asks":[],"bids":[],"ts":"1659792392640","prevSeqId":14,"seqId":15}]}`)
				require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, gap), "the gap must request the book's recovery")
				if tc.addMargin {
					select {
					case <-received:
					case <-time.After(5 * time.Second):
						require.FailNow(t, "OKX must receive the recovery's unsubscribe")
					}
					margin := spot.Clone()
					margin.Asset = asset.Margin
					ex.Features.Subscriptions = subscription.List{spot, margin}
					flushed := make(chan error, 1)
					go func() { flushed <- ex.Websocket.FlushChannels(t.Context()) }()
					// The flush takes the connection's turn once the recovery's unsubscribe ends, before the recovery subscribes again
					require.Eventually(t, func() bool {
						ex.subscriptionTurns.mu.Lock()
						defer ex.subscriptionTurns.mu.Unlock()
						turn := ex.subscriptionTurns.turns[conn]
						return turn != nil && turn.users == 2
					}, 5*time.Second, time.Millisecond, "the flush must await the connection's turn")
					releaseReply()
					select {
					case err := <-flushed:
						require.NoError(t, err, "FlushChannels must not error")
					case <-time.After(10 * time.Second):
						require.FailNow(t, "the flush must return once OKX refuses the unsubscribe")
					}
				}
				assert.Eventually(t, func() bool { return lastUpdateIDs(20) }, 5*time.Second, 10*time.Millisecond, "the books should be valid again from the repeated subscription's snapshot")
				_, frames := srv.recorded()
				operations := make([]string, 0, len(frames))
				for _, f := range frames {
					operations = append(operations, f.operation)
				}
				assert.Equal(t, []string{operationSubscribe, operationUnsubscribe, operationSubscribe}, operations, "the book should be subscribed, its unsubscription refused and the subscription repeated")
			})
		}
	})

	// extraParams is a Params-only subscription to the book whose argument carries another member
	extraParams := func() *subscription.Subscription {
		return &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Spot, Params: map[string]any{"instId": mainPair.String()}, QualifiedChannel: `{"channel":"books","instId":"BTC-USDT","extraParams":"{\"updateInterval\":\"0\"}"}`}
	}
	for _, tc := range []struct {
		name           string
		sub            func() *subscription.Subscription
		requested      bool
		otherConn      bool
		tracked        bool
		held           bool
		ownedElsewhere bool
		noConn         bool
		typedNilConn   bool
		expErr         error
		expDefer       bool
	}{
		{name: "a subscription being subscribed defers the recovery", requested: true, expDefer: true},
		{name: "a subscription the connection holds that the manager tracks another for on another connection defers the recovery and is not found", held: true, ownedElsewhere: true, expErr: subscription.ErrNotFound, expDefer: true},
		{name: "a subscription the connection holds that nothing tracks is not found", held: true, expErr: subscription.ErrNotFound},
		{name: "a subscription tracked but not on the connection defers the recovery and is not found", tracked: true, expErr: subscription.ErrNotFound, expDefer: true},
		{name: "a subscription being subscribed on another connection is not found", requested: true, otherConn: true, expErr: subscription.ErrNotFound},
		{name: "a Params-only subscription carrying other members being subscribed defers the recovery", sub: extraParams, requested: true, expDefer: true},
		{name: "a Params-only subscription carrying other members tracked but not on the connection defers the recovery and is not found", sub: extraParams, tracked: true, expErr: subscription.ErrNotFound, expDefer: true},
		{name: "no subscription to recover", expErr: subscription.ErrNotFound},
		{name: "no connection", noConn: true, expErr: subscription.ErrNotFound},
		{name: "a typed-nil connection", typedNilConn: true, expErr: subscription.ErrNotFound},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
			require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
			sub := books(asset.Spot)
			if tc.sub != nil {
				sub = tc.sub()
			}
			if tc.requested {
				var sentOn websocket.Connection = conn
				if tc.otherConn {
					sentOn = &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
				}
				ex.subscriptionRequests.send(sentOn, &WebsocketSubscriptionRequest{ID: "1", Operation: operationSubscribe, subs: subscription.List{sub}})
			}
			if tc.tracked {
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
			}
			if tc.held {
				require.NoError(t, conn.Subscriptions().Add(sub), "the connection must hold the subscription")
			}
			if tc.ownedElsewhere {
				other := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
				require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, other), "TrackTestConnection must not error")
				owner := sub.Clone()
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(other, owner), "AddSuccessfulSubscriptions must not error")
				require.NoError(t, other.Subscriptions().Add(owner), "the other connection must hold its subscription")
			}
			var c websocket.Connection = conn
			switch {
			case tc.noConn:
				c = nil
			case tc.typedNilConn:
				c = (*subscriptionRecorderConnection)(nil)
			}
			require.ErrorIs(t, ex.recoverOrderBook(t.Context(), c, channelOrderBooks, mainPair, nil, errInvalidOrderbookSequence), tc.expErr, "recoverOrderBook must return the expected error")
			assert.Equal(t, tc.expDefer, ex.orderBookStates.takeDeferredRecovery(argument), "recoverOrderBook should defer the recovery only for a subscription being subscribed on the connection or tracked")
			assert.Empty(t, conn.Requests(), "nothing should be resubscribed")
		})
	}
}

func TestTakeEquivalentOrderbooks(t *testing.T) {
	t.Parallel()
	earlier, pushed, later := time.UnixMilli(1659792392540), time.UnixMilli(1659792392640), time.UnixMilli(1659792392740)
	for _, tc := range []struct {
		name       string
		ownPushed  time.Time
		equivalent orderBookRecord
		restBook   bool
		unheld     bool
		valid      bool
		fullRelay  bool
		ownMissed  bool
		expTaken   bool
	}{
		{name: "an invalid book takes its equivalent holding the channel's later pushes", ownPushed: earlier, equivalent: orderBookRecord{channel: channelOrderBooks, push: 2, updated: pushed}, expTaken: true},
		{name: "an invalid book takes its equivalent holding the channel's pushes from its latest state's time", ownPushed: pushed, equivalent: orderBookRecord{channel: channelOrderBooks, push: 2, updated: pushed}, expTaken: true},
		{name: "an invalid book does not take its equivalent holding the channel's earlier pushes", ownPushed: later, equivalent: orderBookRecord{channel: channelOrderBooks, push: 2, updated: pushed}},
		{name: "an invalid book which missed a push takes its equivalent holding the channel's later pushes", ownPushed: earlier, ownMissed: true, equivalent: orderBookRecord{channel: channelOrderBooks, push: 2, updated: pushed}, expTaken: true},
		{name: "an invalid book which missed a push does not take its equivalent holding the channel's earlier pushes", ownPushed: later, ownMissed: true, equivalent: orderBookRecord{channel: channelOrderBooks, push: 2, updated: pushed}},
		{name: "an invalid book does not take its equivalent holding another channel's pushes", ownPushed: earlier, equivalent: orderBookRecord{channel: channelOrderBooks5, push: 2, updated: pushed}},
		{name: "an invalid book does not take its equivalent holding a copied REST snapshot", ownPushed: earlier, equivalent: orderBookRecord{channel: channelOrderBooks, push: 2, updated: pushed, rest: true}},
		{name: "an invalid book does not take its equivalent holding a REST snapshot", ownPushed: earlier, equivalent: orderBookRecord{channel: channelOrderBooks, push: 2, updated: pushed}, restBook: true},
		{name: "an invalid book does not take an equivalent the store does not hold", ownPushed: earlier, equivalent: orderBookRecord{channel: channelOrderBooks, push: 2, updated: pushed}, unheld: true},
		{name: "a valid book keeps its state", ownPushed: earlier, equivalent: orderBookRecord{channel: channelOrderBooks, push: 2, updated: pushed}, valid: true},
		{name: "an invalid book takes its equivalent beside a full relay", ownPushed: earlier, equivalent: orderBookRecord{channel: channelOrderBooks, push: 2, updated: pushed}, fullRelay: true, expTaken: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, channel := range incrementalOrderBookChannels {
				for _, own := range []asset.Item{asset.Spot, asset.Margin} {
					t.Run(channel+" "+own.String(), func(t *testing.T) {
						t.Parallel()
						// A row's books channel record stands for the channel's
						equivalentRecord := tc.equivalent
						if equivalentRecord.channel == channelOrderBooks {
							equivalentRecord.channel = channel
						}
						equivalent := asset.Margin
						if own == asset.Margin {
							equivalent = asset.Spot
						}
						ex := new(Exchange)
						require.NoError(t, testexch.Setup(ex), "Setup must not error")
						ex.Name = t.Name()
						pair := currency.NewPairWithDelimiter("TAKE", "USDT", currency.DashDelimiter)
						ownBook := &orderbook.Book{Exchange: ex.Name, Pair: pair, Asset: own, LastUpdateID: 10, LastUpdated: tc.ownPushed, Bids: orderbook.Levels{{Price: 1, Amount: 1}}, Asks: orderbook.Levels{{Price: 2, Amount: 1}}}
						require.NoError(t, ex.Websocket.Orderbook.LoadSnapshot(t.Context(), ownBook), "LoadSnapshot must not error")
						if !tc.valid {
							require.NoError(t, ex.Websocket.Orderbook.InvalidateOrderbook(pair, own), "InvalidateOrderbook must not error")
						}
						if !tc.unheld {
							equivalentBook := &orderbook.Book{Exchange: ex.Name, Pair: pair, Asset: equivalent, LastUpdateID: 11, LastUpdated: pushed, Bids: orderbook.Levels{{Price: 1, Amount: 3}}, Asks: orderbook.Levels{{Price: 2, Amount: 4}}}
							require.NoError(t, ex.Websocket.Orderbook.LoadSnapshot(t.Context(), equivalentBook), "LoadSnapshot must not error")
							if tc.restBook {
								equivalentBook.RestSnapshot = true
								require.NoError(t, equivalentBook.Process(), "the REST snapshot must load the equivalent book")
							}
						}
						ownRecord := orderBookRecord{channel: channel, push: 1, updated: tc.ownPushed, missed: tc.ownMissed}
						ex.orderBookStates.records = map[string]map[asset.Item]orderBookRecord{pair.String(): {own: ownRecord, equivalent: equivalentRecord}}
						relayed(ex)
						if tc.fullRelay {
							for len(ex.Websocket.DataHandler.C) < cap(ex.Websocket.DataHandler.C) {
								require.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), struct{}{}), "DataHandler must accept the saturation payload")
							}
						}
						// A futures book has no equivalent, so it must not stop the books after it from being taken
						err := ex.takeEquivalentOrderbooks(t.Context(), channel, pair, []asset.Item{asset.Futures, own})
						if tc.fullRelay {
							assert.ErrorContains(t, err, "channel buffer is full", "takeEquivalentOrderbooks should return the taken book's relay failure")
						} else {
							assert.NoError(t, err, "takeEquivalentOrderbooks should not error")
						}
						switch {
						case tc.expTaken:
							exp := &orderbook.Book{LastUpdateID: 11, LastUpdated: pushed, Asks: orderbook.Levels{{Price: 2, Amount: 4}}, Bids: orderbook.Levels{{Price: 1, Amount: 3}}}
							assert.Equal(t, exp, bookTop(t, ex, pair, own, 1), "the invalid book should take its equivalent's state")
							ownRecord = equivalentRecord
							ownRecord.unrelayed = tc.fullRelay
						case tc.valid:
							exp := &orderbook.Book{LastUpdateID: 10, LastUpdated: tc.ownPushed, Asks: orderbook.Levels{{Price: 2, Amount: 1}}, Bids: orderbook.Levels{{Price: 1, Amount: 1}}}
							assert.Equal(t, exp, bookTop(t, ex, pair, own, 1), "the valid book should keep its state")
						default:
							_, err = ex.Websocket.Orderbook.GetOrderbook(pair, own)
							assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the invalid book should stay invalid")
						}
						assert.Equal(t, map[string]map[asset.Item]orderBookRecord{pair.String(): {own: ownRecord, equivalent: equivalentRecord}}, ex.orderBookStates.records, "the taken book alone should be recorded as holding its equivalent's state")
						if !tc.fullRelay {
							got := relayed(ex)
							if tc.expTaken {
								assert.Len(t, got, 1, "the taken book should be relayed")
							} else {
								assert.Empty(t, got, "no book should be relayed")
							}
						}
					})
				}
			}
		})
	}
}

func TestMissOrderBooks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		push     *orderBookPush
		snapshot bool
		missed   bool
	}{
		{name: "an update invalidates the books it does not reach", push: &orderBookPush{updated: time.UnixMilli(1659792392640), previousSequenceID: 1, sequenceID: 2}, missed: true},
		{name: "a keep-alive invalidates no book", push: &orderBookPush{updated: time.UnixMilli(1659792392640), previousSequenceID: 1, sequenceID: 1}},
		{name: "an update repeating its sequence ID with levels invalidates the books it does not reach", push: &orderBookPush{bids: orderbook.Levels{{Price: 1, Amount: 2}}, updated: time.UnixMilli(1659792392640), previousSequenceID: 1, sequenceID: 1}, missed: true},
		{name: "a snapshot without levels invalidates the books it does not reach", push: &orderBookPush{updated: time.UnixMilli(1659792392640), previousSequenceID: 1, sequenceID: 1}, snapshot: true, missed: true},
		{name: "an update pushed before the books' latest state invalidates no book", push: &orderBookPush{updated: time.UnixMilli(1659792392440), previousSequenceID: 1, sequenceID: 2}},
		{name: "a snapshot pushed before the books' latest state invalidates no book", push: &orderBookPush{bids: orderbook.Levels{{Price: 1, Amount: 2}}, updated: time.UnixMilli(1659792392440), sequenceID: 1}, snapshot: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			ex.Name = t.Name()
			pair := currency.NewPairWithDelimiter("MISS", "USDT", currency.DashDelimiter)
			for _, a := range []asset.Item{asset.Spot, asset.Margin} {
				require.NoError(t, ex.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
					Exchange:     ex.Name,
					Pair:         pair,
					Asset:        a,
					LastUpdateID: 1,
					LastUpdated:  time.UnixMilli(1659792392540),
					Bids:         orderbook.Levels{{Price: 1, Amount: 1}},
					Asks:         orderbook.Levels{{Price: 2, Amount: 1}},
				}), "LoadSnapshot must not error")
			}
			// A book recorded but no longer held by the store, as the futures book here, needs no invalidation
			ex.orderBookStates.loadBooks(pair.String(), channelOrderBooks, time.UnixMilli(1659792392540), []asset.Item{asset.Spot, asset.Margin, asset.Futures}, nil)
			ex.missOrderBooks(pair, channelOrderBooks, []asset.Item{asset.Spot}, tc.push, tc.snapshot)
			_, err := ex.Websocket.Orderbook.GetOrderbook(pair, asset.Spot)
			assert.NoError(t, err, "the spot book the push reaches should stay valid")
			_, err = ex.Websocket.Orderbook.GetOrderbook(pair, asset.Margin)
			if tc.missed {
				assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the margin book the push does not reach should be invalidated")
			} else {
				assert.NoError(t, err, "the margin book should stay valid")
			}
			_, err = ex.Websocket.Orderbook.GetOrderbook(pair, asset.Futures)
			assert.ErrorIs(t, err, orderbook.ErrDepthNotFound, "the futures book the store does not hold should stay missing")
			assert.Equal(t, tc.missed, ex.orderBookStates.missed(pair.String(), channelOrderBooks, asset.Margin), "the margin book should be recorded as having missed the push only when the push changes the book")
			assert.Equal(t, tc.missed, ex.orderBookStates.missed(pair.String(), channelOrderBooks, asset.Futures), "the futures book should be recorded as having missed the push only when the push changes the book")
			assert.False(t, ex.orderBookStates.missed(pair.String(), channelOrderBooks, asset.Spot), "the spot book should not be recorded as having missed the push")
		})
	}
}

func TestInvalidateOrderbooks(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.Name = t.Name()
	pair := currency.NewPairWithDelimiter("INVALID", "USDT", currency.DashDelimiter)
	require.NoError(t, ex.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
		Exchange:     ex.Name,
		Pair:         pair,
		Asset:        asset.Spot,
		LastUpdateID: 1,
		LastUpdated:  time.UnixMilli(1659792392540),
		Bids:         orderbook.Levels{{Price: 1, Amount: 1}},
		Asks:         orderbook.Levels{{Price: 2, Amount: 1}},
	}), "LoadSnapshot must not error")
	cause := errors.New("cause")
	err := ex.invalidateOrderbooks(pair, []asset.Item{asset.Margin, asset.Spot}, cause)
	assert.Same(t, cause, err, "invalidateOrderbooks should return the cause alone when every book which exists invalidates")
	_, err = ex.Websocket.Orderbook.GetOrderbook(pair, asset.Spot)
	assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the spot book should be invalidated")
	_, err = ex.Websocket.Orderbook.GetOrderbook(pair, asset.Margin)
	assert.ErrorIs(t, err, orderbook.ErrDepthNotFound, "the missing margin book should stay missing")
	assert.NoError(t, ex.invalidateOrderbooks(pair, []asset.Item{asset.Margin}, nil), "invalidateOrderbooks should not report a missing book")
}

func TestWebsocketProcessOrderBooks(t *testing.T) {
	t.Parallel()
	rpiSnapshot := func(sequence int) []byte {
		return fmt.Appendf(nil, `{"arg":{"channel":"books-rpi","instId":"BTC-USDT"},"action":"snapshot","data":[{"bids":[["101","4","1","1"],["100","2","2","1"],["99","3","0","1"]],"asks":[["102","1","1","1"],["103","3","3","1"]],"ts":"1700000000000","prevSeqId":-1,"seqId":%d}]}`, sequence)
	}
	rpiUpdate := func(previous, sequence int) []byte {
		return fmt.Appendf(nil, `{"arg":{"channel":"books-rpi","instId":"BTC-USDT"},"action":"update","data":[{"bids":[],"asks":[["102","2","2","1"]],"ts":"1700000001000","prevSeqId":%d,"seqId":%d}]}`, previous, sequence)
	}

	t.Run("live captures", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			fixture string
			exp     *orderbook.Book
		}{
			{"books", &orderbook.Book{
				LastUpdateID: 84749421744, LastUpdated: time.UnixMilli(1795405196109),
				Asks: orderbook.Levels{{Price: 61506.2, Amount: 0.30036128, OrderCount: 5}, {Price: 61506.3, Amount: 0.0000102, OrderCount: 1}, {Price: 61507.6, Amount: 0.08055589, OrderCount: 1}},
				Bids: orderbook.Levels{{Price: 61506.1, Amount: 0.78661596, OrderCount: 8}, {Price: 61501.3, Amount: 0.00131896, OrderCount: 1}, {Price: 61501.2, Amount: 0.00208527, OrderCount: 2}},
			}},
			{"books-rpi", &orderbook.Book{
				LastUpdateID: 84749422618, LastUpdated: time.UnixMilli(1795405196909),
				Asks: orderbook.Levels{{Price: 61503.9, Amount: 5.75376542, OrderCount: 8}, {Price: 61504.2, Amount: 0.0040704, OrderCount: 1}, {Price: 61504.3, Amount: 0.27417959, OrderCount: 1}},
				Bids: orderbook.Levels{{Price: 61503.8, Amount: 0.23088859, OrderCount: 2}, {Price: 61502.4, Amount: 0.00017, OrderCount: 1}, {Price: 61501.2, Amount: 0.00208527, OrderCount: 2}},
			}},
			{"books5", &orderbook.Book{
				LastUpdateID: 84749417760, LastUpdated: time.UnixMilli(1795405194309),
				Asks: orderbook.Levels{{Price: 61512.6, Amount: 0.22258228, OrderCount: 5}, {Price: 61513.1, Amount: 0.00094109, OrderCount: 1}, {Price: 61513.4, Amount: 0.28634567, OrderCount: 1}},
				Bids: orderbook.Levels{{Price: 61512.5, Amount: 0.46390398, OrderCount: 7}, {Price: 61509.8, Amount: 0.10590696, OrderCount: 2}, {Price: 61509.4, Amount: 0.00057618, OrderCount: 1}},
			}},
			{"bbo-tbt", &orderbook.Book{
				LastUpdateID: 84749417760, LastUpdated: time.UnixMilli(1795405194309),
				Asks: orderbook.Levels{{Price: 61512.6, Amount: 0.22258228, OrderCount: 5}},
				Bids: orderbook.Levels{{Price: 61512.5, Amount: 0.46390398, OrderCount: 7}},
			}},
		} {
			t.Run(tc.fixture, func(t *testing.T) {
				t.Parallel()
				ex := newWebsocketHandlerExchange(t)
				ex.Name = t.Name()
				handleFixture(t, ex, tc.fixture)
				for _, a := range []asset.Item{asset.Spot, asset.Margin} {
					assert.Equalf(t, tc.exp, bookTop(t, ex, mainPair, a, 3), "the %s book should hold the snapshot with every update applied", a)
				}
			})
		}
	})

	t.Run("an update's order count replaces the level's", func(t *testing.T) {
		t.Parallel()
		for _, channel := range incrementalOrderBookChannels {
			t.Run(channel, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				ex.Name = t.Name()
				require.NoError(t, ex.wsProcessOrderBooks(t.Context(), nil, []byte(`{"arg":{"channel":"`+channel+`","instId":"BTC-USDT"},"action":"snapshot","data":[{"asks":[["101","1","0","4"]],"bids":[["100","1","0","3"]],"ts":"1659792392540","prevSeqId":-1,"seqId":10}]}`)), "the snapshot must load")
				require.NoError(t, ex.wsProcessOrderBooks(t.Context(), nil, []byte(`{"arg":{"channel":"`+channel+`","instId":"BTC-USDT"},"action":"update","data":[{"asks":[["101","2","0","9"]],"bids":[],"ts":"1659792392640","prevSeqId":10,"seqId":11}]}`)), "the update must apply")
				exp := &orderbook.Book{LastUpdateID: 11, LastUpdated: time.UnixMilli(1659792392640), Asks: orderbook.Levels{{Price: 101, Amount: 2, OrderCount: 9}}, Bids: orderbook.Levels{{Price: 100, Amount: 1, OrderCount: 3}}}
				for _, a := range []asset.Item{asset.Spot, asset.Margin} {
					assert.Equalf(t, exp, bookTop(t, ex, mainPair, a, 5), "the %s book should hold each level's latest order count", a)
				}
			})
		}
	})

	t.Run("books5 snapshot replicates to margin", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		require.NoError(t, ex.wsProcessOrderBooks(t.Context(), nil, []byte(`{"arg":{"channel":"books5","instId":"OKB-USDT"},"data":[{"asks":[["0.0000007465","2290075956","0","4"],["0.0000007466","1747284705","0","4"],["0.0000007467","1338861655","0","3"],["0.0000007468","1661668387","0","6"],["0.0000007469","2715477116","0","5"]],"bids":[["0.0000007464","15693119","0","1"],["0.0000007463","2330835024","0","4"],["0.0000007462","1182926517","0","2"],["0.0000007461","3818684357","0","4"],["0.000000746","6021641435","0","7"]],"instId":"OKB-USDT","ts":"1695864901807","seqId":4826378794}]}`)), "wsProcessOrderBooks must not error")
		pair := currency.NewPairWithDelimiter("OKB", "USDT", "-")
		for _, a := range []asset.Item{asset.Spot, asset.Margin} {
			got, err := ex.Websocket.Orderbook.GetOrderbook(pair, a)
			require.NoErrorf(t, err, "GetOrderbook must not error for %s", a)
			assert.Lenf(t, got.Asks, 5, "the %s book should hold the five asks", a)
			assert.Lenf(t, got.Bids, 5, "the %s book should hold the five bids", a)
		}
	})

	t.Run("recover from sequence gap", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "Test instance Setup must not error")
		tracked.Name = t.Name()
		tracked.ValidateOrderbook = true
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, tracked.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		subs := subscription.List{
			{Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, Channel: subscription.OrderbookChannel, QualifiedChannel: `{"channel":"books","instId":"BTC-USDT"}`, Levels: 400},
			{Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, Channel: subscription.OrderbookChannel, QualifiedChannel: `{"channel":"books","instId":"BTC-USDT"}`, Levels: 400},
		}
		require.NoError(t, tracked.Websocket.AddSuccessfulSubscriptions(conn, subs...), "AddSuccessfulSubscriptions must not error")
		for _, sub := range subs {
			require.NoError(t, conn.Subscriptions().Add(sub), "Connection subscription tracking must not error")
		}

		snapshot := []byte(`{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"snapshot","data":[{"asks":[["101","1","0","1"]],"bids":[["100","1","0","1"]],"ts":"1659792392540","checksum":0,"prevSeqId":-1,"seqId":10}]}`)
		require.NoError(t, tracked.wsProcessOrderBooks(t.Context(), conn, snapshot), "wsProcessOrderBooks must load snapshots without checksum validation")

		gap := []byte(`{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"update","data":[{"asks":[],"bids":[],"ts":"1659792392640","checksum":0,"prevSeqId":12,"seqId":13}]}`)
		require.NoError(t, tracked.wsProcessOrderBooks(t.Context(), conn, gap), "wsProcessOrderBooks must recover from a sequence gap")
		for _, a := range []asset.Item{asset.Spot, asset.Margin} {
			_, err := tracked.Websocket.Orderbook.GetOrderbook(mainPair, a)
			require.ErrorIsf(t, err, orderbook.ErrOrderbookInvalid, "The %s orderbook must remain invalid until a new snapshot arrives", a)
		}
		require.Eventually(t, resubscribed(tracked, conn, subs...), time.Second, 10*time.Millisecond, "Recovery must send an unsubscribe and subscribe request")
		requests := conn.Requests()
		assert.Equal(t, operationUnsubscribe, requests[0].Operation, "Recovery should unsubscribe first")
		require.Len(t, requests[0].Arguments, 1, "Recovery must deduplicate equivalent unsubscribe arguments")
		assert.Equal(t, operationSubscribe, requests[1].Operation, "Recovery should resubscribe second")
		require.Len(t, requests[1].Arguments, 1, "Recovery must deduplicate equivalent subscribe arguments")
		require.Len(t, requests[1].subs, 2, "Recovery must resubscribe both tracked subscriptions")
		for _, sub := range requests[1].subs {
			assert.True(t, slices.Contains(subs, sub), "Recovery should resubscribe the tracked subscription itself")
		}
		recovered := slices.Concat(requests[0].subs, requests[1].subs)
		levels := make([]int, 0, len(recovered))
		for _, sub := range recovered {
			levels = append(levels, sub.Levels)
		}
		assert.Equal(t, []int{400, 400, 400, 400}, levels, "Recovery should keep the tracked subscriptions' levels")
		require.NoError(t, tracked.wsProcessOrderBooks(t.Context(), conn, gap), "wsProcessOrderBooks must ignore updates while awaiting a replacement snapshot")
		require.Never(t, func() bool { return len(conn.Requests()) > 2 }, 100*time.Millisecond, 10*time.Millisecond, "Updates received before the replacement snapshot must not trigger another resubscription")

		freshSnapshot := []byte(`{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"snapshot","data":[{"asks":[["101","1","0","1"]],"bids":[["100","1","0","1"]],"ts":"1659792392740","checksum":0,"prevSeqId":-1,"seqId":50}]}`)
		require.NoError(t, tracked.wsProcessOrderBooks(t.Context(), conn, freshSnapshot), "wsProcessOrderBooks must load a fresh snapshot after recovery")
		validUpdate := []byte(`{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"update","data":[{"asks":[],"bids":[["100","2","0","1"]],"ts":"1659792392840","checksum":0,"prevSeqId":50,"seqId":51}]}`)
		require.NoError(t, tracked.wsProcessOrderBooks(t.Context(), conn, validUpdate), "wsProcessOrderBooks must process updates after recovery")
		for _, a := range []asset.Item{asset.Spot, asset.Margin} {
			book, err := tracked.Websocket.Orderbook.GetOrderbook(mainPair, a)
			require.NoErrorf(t, err, "GetOrderbook must return the recovered %s orderbook", a)
			assert.Equalf(t, int64(51), book.LastUpdateID, "The recovered %s orderbook should accept subsequent updates", a)
		}

		invalidUpdate := []byte(`{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"update","data":[{"asks":[],"bids":[["0","1","0","1"]],"ts":"1659792392940","checksum":0,"prevSeqId":51,"seqId":52}]}`)
		require.NoError(t, tracked.wsProcessOrderBooks(t.Context(), conn, invalidUpdate), "wsProcessOrderBooks must recover from an invalid orderbook update")
		for _, a := range []asset.Item{asset.Spot, asset.Margin} {
			_, err := tracked.Websocket.Orderbook.GetOrderbook(mainPair, a)
			require.ErrorIsf(t, err, orderbook.ErrOrderbookInvalid, "The %s orderbook must be invalidated after an invalid update", a)
		}
		require.Eventually(t, func() bool { return len(conn.Requests()) == 4 }, time.Second, 10*time.Millisecond, "Invalid update recovery must send another unsubscribe and subscribe request")
		requests = conn.Requests()
		assert.Equal(t, operationUnsubscribe, requests[2].Operation, "Invalid update recovery should unsubscribe first")
		assert.Equal(t, operationSubscribe, requests[3].Operation, "Invalid update recovery should resubscribe second")
	})

	t.Run("exchange-specific channel", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "Test instance Setup must not error")
		tracked.Name = t.Name()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, tracked.Websocket.TrackTestConnection(publicLoginConnection, conn), "TrackTestConnection must not error")
		sub := &subscription.Subscription{Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, Channel: channelOrderBooksTBT, QualifiedChannel: `{"channel":"books-l2-tbt","instId":"BTC-USDT"}`}
		require.NoError(t, tracked.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.Subscriptions().Add(sub), "Connection subscription tracking must not error")

		snapshot := []byte(`{"arg":{"channel":"books-l2-tbt","instId":"BTC-USDT"},"action":"snapshot","data":[{"asks":[["101","1","0","1"]],"bids":[["100","1","0","1"]],"ts":"1659792392540","prevSeqId":-1,"seqId":10}]}`)
		require.NoError(t, tracked.wsProcessOrderBooks(t.Context(), conn, snapshot), "wsProcessOrderBooks must load the exchange-specific channel snapshot")
		gap := []byte(`{"arg":{"channel":"books-l2-tbt","instId":"BTC-USDT"},"action":"update","data":[{"asks":[],"bids":[],"ts":"1659792392640","prevSeqId":12,"seqId":13}]}`)
		require.NoError(t, tracked.wsProcessOrderBooks(t.Context(), conn, gap), "wsProcessOrderBooks must recover the exchange-specific channel")
		require.Eventually(t, func() bool { return len(conn.Requests()) == 2 }, time.Second, 10*time.Millisecond, "Recovery must send one unsubscribe and one subscribe request")
		requests := conn.Requests()
		require.Len(t, requests[0].Arguments, 1, "Unsubscribe must contain the exchange-specific channel")
		assert.Equal(t, channelOrderBooksTBT, requests[0].Arguments[0].Channel, "Unsubscribe should use the exchange-specific channel")
		require.Len(t, requests[1].Arguments, 1, "Subscribe must contain the exchange-specific channel")
		assert.Equal(t, channelOrderBooksTBT, requests[1].Arguments[0].Channel, "Subscribe should use the exchange-specific channel")
	})

	t.Run("a shallower channel's push before the deeper channel's subscription is answered is relayed", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		books := &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"books","instId":"BTC-USDT"}`}
		bbo := &subscription.Subscription{Channel: channelBBOTBT, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"bbo-tbt","instId":"BTC-USDT"}`}
		tickers := &subscription.Subscription{Channel: subscription.TickerChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT"}`}
		bboPush := `{"arg":{"channel":"bbo-tbt","instId":"BTC-USDT"},"data":[{"asks":[["102","2","0","1"]],"bids":[["101","1","0","1"]],"ts":"1700000001000","seqId":11}]}`
		conn := dialWebsocketTestServer(t, ex, publicConnection, func(id, operation string, arguments []json.RawMessage) []string {
			return []string{
				subscriptionReply(id, operation, arguments[0]),
				subscriptionReply(id, operation, arguments[1]),
				`{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"snapshot","data":[{"asks":[["102","1","0","1"],["103","3","0","1"]],"bids":[["101","1","0","1"],["100","2","0","1"]],"ts":"1700000000000","prevSeqId":-1,"seqId":10}]}`,
				bboPush,
				subscriptionReply(id, operation, arguments[2]),
			}
		})
		require.NoError(t, ex.Subscribe(t.Context(), conn, subscription.List{books, bbo, tickers}), "Subscribe must not error")
		require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"update","data":[{"asks":[["102","2","0","1"]],"bids":[],"ts":"1700000001000","prevSeqId":10,"seqId":11}]}`)), "the books update must apply")
		exp := &orderbook.Book{
			LastUpdateID: 11, LastUpdated: time.UnixMilli(1700000001000),
			Asks: orderbook.Levels{{Price: 102, Amount: 2, OrderCount: 1}, {Price: 103, Amount: 3, OrderCount: 1}},
			Bids: orderbook.Levels{{Price: 101, Amount: 1, OrderCount: 1}, {Price: 100, Amount: 2, OrderCount: 1}},
		}
		for _, a := range []asset.Item{asset.Spot, asset.Margin} {
			assert.Equalf(t, exp, bookTop(t, ex, mainPair, a, 5), "the %s book should hold the books levels", a)
		}
		expPush := new(WebsocketOrderBookPush)
		require.NoError(t, json.Unmarshal([]byte(bboPush), expPush), "the bbo-tbt push must decode")
		var pushes []any
		for _, r := range relayed(ex) {
			if _, isDepth := r.(*orderbook.Depth); !isDepth {
				pushes = append(pushes, r)
			}
		}
		assert.Equal(t, []any{expPush}, pushes, "the bbo-tbt push should be relayed as it arrived")
	})

	t.Run("an update from a channel taking over the book is not applied to the other channel's snapshot", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		books := &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"books","instId":"BTC-USDT"}`}
		rpi := &subscription.Subscription{Channel: channelOrderBooksRPI, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"books-rpi","instId":"BTC-USDT"}`}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, books, rpi), "AddSuccessfulSubscriptions must not error")
		for _, s := range []*subscription.Subscription{books, rpi} {
			require.NoError(t, conn.Subscriptions().Add(s), "the connection must hold the subscription")
		}
		require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"snapshot","data":[{"asks":[["102","1","0","1"],["103","3","0","1"]],"bids":[["101","1","0","1"],["100","2","0","1"]],"ts":"1700000000000","prevSeqId":-1,"seqId":10}]}`)), "the books snapshot must load")
		require.NoError(t, ex.wsHandleData(t.Context(), conn, rpiSnapshot(10)), "the books-rpi snapshot must be relayed")
		require.NoError(t, ex.Websocket.RemoveSubscriptions(conn, books), "RemoveSubscriptions must not error")
		require.NoError(t, conn.Subscriptions().Remove(books), "the connection must release the books subscription")
		require.NoError(t, ex.wsHandleData(t.Context(), conn, rpiUpdate(10, 11)), "the books-rpi update must start recovery")
		for _, a := range []asset.Item{asset.Spot, asset.Margin} {
			_, err := ex.Websocket.Orderbook.GetOrderbook(mainPair, a)
			require.ErrorIsf(t, err, orderbook.ErrOrderbookInvalid, "the %s book must not serve the books snapshot updated by books-rpi", a)
		}
		require.Eventually(t, func() bool { return len(conn.Requests()) == 2 }, time.Second, 10*time.Millisecond, "the books-rpi subscription must be renewed for its snapshot")
		renewal := make([]string, 0, len(conn.Requests()))
		for _, req := range conn.Requests() {
			renewal = append(renewal, req.Operation+" "+req.subs[0].QualifiedChannel)
		}
		assert.Equal(t, []string{operationUnsubscribe + " " + rpi.QualifiedChannel, operationSubscribe + " " + rpi.QualifiedChannel}, renewal, "the books-rpi subscription should be renewed")
		require.NoError(t, ex.wsHandleData(t.Context(), conn, rpiUpdate(11, 12)), "an update awaiting the books-rpi snapshot must be skipped")
		require.NoError(t, ex.wsHandleData(t.Context(), conn, rpiSnapshot(20)), "the renewed books-rpi snapshot must load")
		require.NoError(t, ex.wsHandleData(t.Context(), conn, rpiUpdate(20, 21)), "the books-rpi update must apply")
		exp := &orderbook.Book{
			LastUpdateID: 21, LastUpdated: time.UnixMilli(1700000001000),
			Asks: orderbook.Levels{{Price: 102, Amount: 2, OrderCount: 1}, {Price: 103, Amount: 3, OrderCount: 1}},
			Bids: orderbook.Levels{{Price: 101, Amount: 4, OrderCount: 1}, {Price: 100, Amount: 2, OrderCount: 1}, {Price: 99, Amount: 3, OrderCount: 1}},
		}
		for _, a := range []asset.Item{asset.Spot, asset.Margin} {
			assert.Equalf(t, exp, bookTop(t, ex, mainPair, a, 5), "the %s book should hold the books-rpi levels alone", a)
		}
		assert.Len(t, conn.Requests(), 2, "the book should be renewed once")
	})

	t.Run("a channel whose snapshot was relayed while a deeper one was requested renews it once it keeps the book", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		rpi := &subscription.Subscription{Channel: channelOrderBooksRPI, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"books-rpi","instId":"BTC-USDT"}`}
		requested := []string{`{"channel":"books","instId":"BTC-USDT"}`, rpi.QualifiedChannel}
		ex.subscriptionRequests.request(requested)
		require.NoError(t, ex.wsHandleData(t.Context(), conn, rpiSnapshot(10)), "the books-rpi snapshot must be relayed while books is requested")
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, rpi), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.Subscriptions().Add(rpi), "the connection must hold the books-rpi subscription")
		ex.subscriptionRequests.release(requested)
		require.NoError(t, ex.wsHandleData(t.Context(), conn, rpiUpdate(10, 11)), "the books-rpi update must renew the snapshot it lacks")
		require.Eventually(t, func() bool { return len(conn.Requests()) == 2 }, time.Second, 5*time.Millisecond, "the books-rpi subscription must be renewed for its snapshot")
		renewal := make([]string, 0, len(conn.Requests()))
		for _, req := range conn.Requests() {
			renewal = append(renewal, req.Operation+" "+req.subs[0].QualifiedChannel)
		}
		assert.Equal(t, []string{operationUnsubscribe + " " + rpi.QualifiedChannel, operationSubscribe + " " + rpi.QualifiedChannel}, renewal, "the books-rpi subscription should be renewed")
		require.NoError(t, ex.wsHandleData(t.Context(), conn, rpiSnapshot(20)), "the renewed books-rpi snapshot must load")
		require.NoError(t, ex.wsHandleData(t.Context(), conn, rpiUpdate(20, 21)), "the books-rpi update must apply")
		exp := &orderbook.Book{
			LastUpdateID: 21, LastUpdated: time.UnixMilli(1700000001000),
			Asks: orderbook.Levels{{Price: 102, Amount: 2, OrderCount: 1}, {Price: 103, Amount: 3, OrderCount: 1}},
			Bids: orderbook.Levels{{Price: 101, Amount: 4, OrderCount: 1}, {Price: 100, Amount: 2, OrderCount: 1}, {Price: 99, Amount: 3, OrderCount: 1}},
		}
		for _, a := range []asset.Item{asset.Spot, asset.Margin} {
			assert.Equalf(t, exp, bookTop(t, ex, mainPair, a, 5), "the %s book should hold the renewed books-rpi levels", a)
		}
		assert.Len(t, conn.Requests(), 2, "the book should be renewed once")
	})

	t.Run("a snapshot loaded on another connection while one is relayed keeps the book", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		rpi, tbt := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}, &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, rpi), "TrackTestConnection must not error")
		require.NoError(t, ex.Websocket.TrackTestConnection(publicLoginConnection, tbt), "TrackTestConnection must not error")
		subscribe := func(conn *subscriptionRecorderConnection, channel string) {
			sub := &subscription.Subscription{Channel: channel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: orderBookArgument(channel, mainPair)}
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
			require.NoError(t, conn.Subscriptions().Add(sub), "the connection must hold the subscription")
		}
		subscribe(rpi, channelOrderBooksRPI)
		ctx := &relayPauseContext{Context: t.Context(), paused: make(chan struct{}), release: make(chan struct{}), ready: func() bool {
			for _, a := range []asset.Item{asset.Spot, asset.Margin} {
				if b, err := ex.Websocket.Orderbook.GetOrderbook(mainPair, a); err != nil || len(b.Bids) != 3 {
					return false
				}
			}
			return true
		}}
		t.Cleanup(ctx.resume)
		rpiHandled := make(chan error, 1)
		go func() { rpiHandled <- ex.wsHandleData(ctx, rpi, rpiSnapshot(10)) }()
		select {
		case <-ctx.paused:
		case <-time.After(5 * time.Second):
			require.FailNow(t, "the books-rpi snapshot must reach its relay")
		}
		subscribe(tbt, channelOrderBooksTBT)
		tbtHandled := make(chan error, 1)
		go func() {
			tbtHandled <- ex.wsHandleData(t.Context(), tbt, []byte(`{"arg":{"channel":"books-l2-tbt","instId":"BTC-USDT"},"action":"snapshot","data":[{"asks":[["102","1","0","1"],["103","3","0","1"]],"bids":[["101","1","0","1"],["100","2","0","1"]],"ts":"1700000000000","prevSeqId":-1,"seqId":10}]}`))
		}()
		assert.Never(t, func() bool { return len(tbtHandled) != 0 }, 50*time.Millisecond, 5*time.Millisecond, "the books-l2-tbt snapshot should wait for the books-rpi snapshot's application")
		ctx.resume()
		for _, handled := range []chan error{rpiHandled, tbtHandled} {
			select {
			case err := <-handled:
				require.NoError(t, err, "each snapshot must be handled")
			case <-time.After(5 * time.Second):
				require.FailNow(t, "each snapshot must be handled")
			}
		}
		require.NoError(t, ex.wsHandleData(t.Context(), tbt, []byte(`{"arg":{"channel":"books-l2-tbt","instId":"BTC-USDT"},"action":"update","data":[{"asks":[["102","2","0","1"]],"bids":[],"ts":"1700000001000","prevSeqId":10,"seqId":11}]}`)), "the books-l2-tbt update must apply")
		exp := &orderbook.Book{
			LastUpdateID: 11, LastUpdated: time.UnixMilli(1700000001000),
			Asks: orderbook.Levels{{Price: 102, Amount: 2, OrderCount: 1}, {Price: 103, Amount: 3, OrderCount: 1}},
			Bids: orderbook.Levels{{Price: 101, Amount: 1, OrderCount: 1}, {Price: 100, Amount: 2, OrderCount: 1}},
		}
		for _, a := range []asset.Item{asset.Spot, asset.Margin} {
			assert.Equalf(t, exp, bookTop(t, ex, mainPair, a, 5), "the %s book should hold the books-l2-tbt levels with its update", a)
		}
		assert.Empty(t, tbt.Requests(), "the books-l2-tbt book should not be renewed")
	})

	t.Run("a push waiting for its instrument decides which channel keeps the book once it holds it", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		instrument := ex.orderBookStates.lock(mainPair.String())
		handled := make(chan error, 1)
		go func() { handled <- ex.wsHandleData(t.Context(), conn, rpiSnapshot(10)) }()
		assert.Never(t, func() bool { return len(handled) != 0 }, 50*time.Millisecond, 5*time.Millisecond, "the books-rpi snapshot should wait for the instrument")
		books := &subscription.Subscription{Channel: subscription.OrderbookChannel, Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, QualifiedChannel: `{"channel":"books","instId":"BTC-USDT"}`}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, books), "AddSuccessfulSubscriptions must not error")
		instrument.Unlock()
		select {
		case err := <-handled:
			require.NoError(t, err, "the books-rpi snapshot must be relayed")
		case <-time.After(5 * time.Second):
			require.FailNow(t, "the books-rpi snapshot must be handled once the instrument is free")
		}
		_, err := ex.Websocket.Orderbook.GetOrderbook(mainPair, asset.Spot)
		assert.ErrorIs(t, err, orderbook.ErrDepthNotFound, "the books-rpi snapshot should not load once books keeps the book")
		expPush := new(WebsocketOrderBookPush)
		require.NoError(t, json.Unmarshal(rpiSnapshot(10), expPush), "the books-rpi snapshot must decode")
		assert.Equal(t, []any{expPush}, relayed(ex), "the books-rpi snapshot should be relayed as it arrived")
	})

	t.Run("a push for an instrument no asset is enabled for misses its channel's books", func(t *testing.T) {
		t.Parallel()
		const (
			snapshot  = `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"snapshot","data":[{"asks":[["101","1","0","1"]],"bids":[["100","1","0","1"]],"ts":"1659792392540","prevSeqId":-1,"seqId":10}]}`
			update    = `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"update","data":[{"asks":[],"bids":[["100","2","0","1"]],"ts":"1659792392640","prevSeqId":10,"seqId":11}]}`
			books5    = `{"arg":{"channel":"books5","instId":"BTC-USDT"},"data":[{"asks":[["101","1","0","1"]],"bids":[["100","3","0","1"]],"ts":"1659792392640","seqId":20}]}`
			resumed   = `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"update","data":[{"asks":[],"bids":[["100","4","0","1"]],"ts":"1659792392740","prevSeqId":20,"seqId":21}]}`
			replanted = `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"snapshot","data":[{"asks":[["101","1","0","1"]],"bids":[["100","3","0","1"]],"ts":"1659792392640","prevSeqId":-1,"seqId":20}]}`
			keepAlive = `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"update","data":[{"asks":[],"bids":[],"ts":"1659792392640","prevSeqId":10,"seqId":10}]}`
		)
		for _, tc := range []struct {
			name        string
			loaded      bool
			push        string
			expKept     bool
			expDeferred bool
			expRecovery bool
		}{
			{name: "a keep-alive leaves the books loaded from the channel for the next update to continue", loaded: true, push: keepAlive, expKept: true},
			{name: "an update invalidates the books loaded from the channel, which the next push finding them recovers", loaded: true, push: update, expRecovery: true},
			{name: "a snapshot invalidates the books loaded from the channel and defers its recovery", loaded: true, push: replanted, expDeferred: true, expRecovery: true},
			{name: "a snapshot of the channel with no book loaded defers its recovery, which the next push finding no book runs", push: replanted, expDeferred: true, expRecovery: true},
			{name: "a snapshot of a channel pushing only snapshots defers none", push: books5},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				for _, channel := range incrementalOrderBookChannels {
					t.Run(channel, func(t *testing.T) {
						t.Parallel()
						frame := func(push string) []byte {
							return []byte(strings.ReplaceAll(push, `"channel":"books"`, `"channel":"`+channel+`"`))
						}
						ex := new(Exchange)
						require.NoError(t, testexch.Setup(ex), "Setup must not error")
						ex.Name = t.Name()
						conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
						require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
						for _, a := range []asset.Item{asset.Spot, asset.Margin} {
							sub := &subscription.Subscription{Asset: a, Pairs: currency.Pairs{mainPair}, Channel: subscription.OrderbookChannel, QualifiedChannel: orderBookArgument(channel, mainPair)}
							require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
							require.NoError(t, conn.Subscriptions().Add(sub), "the connection must hold the subscription")
						}
						if tc.loaded {
							require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, frame(snapshot)), "the snapshot must load both books")
						}
						for _, a := range []asset.Item{asset.Spot, asset.Margin} {
							require.NoErrorf(t, ex.CurrencyPairs.DisablePair(a, mainPair), "DisablePair must not error for %s", a)
						}
						require.ErrorIs(t, ex.wsProcessOrderBooks(t.Context(), conn, frame(tc.push)), asset.ErrNotEnabled, "the push must report that no asset is enabled for its instrument")
						for _, a := range []asset.Item{asset.Spot, asset.Margin} {
							_, err := ex.Websocket.Orderbook.GetOrderbook(mainPair, a)
							switch {
							case tc.expKept:
								assert.NoErrorf(t, err, "the %s book should stay valid", a)
							case tc.loaded:
								assert.ErrorIsf(t, err, orderbook.ErrOrderbookInvalid, "the %s book missing the push should be invalidated", a)
							default:
								assert.ErrorIsf(t, err, orderbook.ErrDepthNotFound, "the %s book should stay missing", a)
							}
						}
						deferred := slices.Collect(maps.Keys(ex.orderBookStates.deferred))
						if tc.expDeferred {
							assert.Equal(t, []string{orderBookArgument(channel, mainPair)}, deferred, "the snapshot should defer its channel's recovery")
						} else {
							assert.Empty(t, deferred, "no recovery should be deferred")
						}
						if tc.expKept {
							for _, a := range []asset.Item{asset.Spot, asset.Margin} {
								require.NoErrorf(t, ex.CurrencyPairs.EnablePair(a, mainPair), "EnablePair must not error for %s", a)
							}
							require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, frame(update)), "the next update must continue both books")
							for _, a := range []asset.Item{asset.Spot, asset.Margin} {
								book, err := ex.Websocket.Orderbook.GetOrderbook(mainPair, a)
								require.NoErrorf(t, err, "GetOrderbook must not error for %s", a)
								assert.Equalf(t, int64(11), book.LastUpdateID, "the next update should continue the %s book", a)
							}
							assert.Never(t, func() bool { return len(conn.Requests()) != 0 }, 50*time.Millisecond, 10*time.Millisecond, "no recovery should be requested")
							return
						}
						if !tc.expRecovery {
							return
						}
						for _, a := range []asset.Item{asset.Spot, asset.Margin} {
							require.NoErrorf(t, ex.CurrencyPairs.EnablePair(a, mainPair), "EnablePair must not error for %s", a)
						}
						require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, frame(resumed)), "the next push must start the recovery")
						require.Eventually(t, func() bool { return len(conn.Requests()) == 2 }, time.Second, 10*time.Millisecond, "the channel must be resubscribed for a snapshot of both books")
						if tc.loaded {
							require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, frame(resumed)), "an update awaiting the recovery's snapshot must be skipped")
						} else {
							require.ErrorIs(t, ex.wsProcessOrderBooks(t.Context(), conn, frame(resumed)), orderbook.ErrDepthNotFound, "an update awaiting the recovery's snapshot must report the missing books")
						}
						assert.Never(t, func() bool { return len(conn.Requests()) != 2 }, 50*time.Millisecond, 10*time.Millisecond, "the books should be recovered once")
					})
				}
			})
		}
	})

	t.Run("a book enabled since the snapshot is recovered by the channel's next push once its subscription shares a book which missed a push", func(t *testing.T) {
		t.Parallel()
		const (
			snapshot  = `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"snapshot","data":[{"asks":[["101","1","0","1"]],"bids":[["100","1","0","1"]],"ts":"1659792392540","prevSeqId":-1,"seqId":10}]}`
			update    = `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"update","data":[{"asks":[],"bids":[["100","2","0","1"]],"ts":"1659792392640","prevSeqId":10,"seqId":11}]}`
			next      = `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"update","data":[{"asks":[],"bids":[],"ts":"1659792392740","prevSeqId":11,"seqId":12}]}`
			recovered = `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"snapshot","data":[{"asks":[["101","1","0","1"]],"bids":[["100","2","0","1"]],"ts":"1659792392750","prevSeqId":-1,"seqId":12}]}`
			later     = `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"update","data":[{"asks":[["101","3","0","1"]],"bids":[],"ts":"1659792392840","prevSeqId":12,"seqId":13}]}`
		)
		for _, channel := range incrementalOrderBookChannels {
			frame := func(push string) []byte {
				return []byte(strings.ReplaceAll(push, `"channel":"books"`, `"channel":"`+channel+`"`))
			}
			t.Run(channel, func(t *testing.T) {
				t.Parallel()
				for _, tc := range []struct {
					name           string
					enabledFirst   bool
					expUpdateError error
				}{
					{name: "after an update reaching it alone, as the spot pair is enabled before the margin pair is disabled", enabledFirst: true, expUpdateError: orderbook.ErrDepthNotFound},
					{name: "after an update reaching neither book, as the margin pair is disabled before the spot pair is enabled", expUpdateError: asset.ErrNotEnabled},
				} {
					t.Run(tc.name, func(t *testing.T) {
						t.Parallel()
						ex := new(Exchange)
						require.NoError(t, testexch.Setup(ex), "Setup must not error")
						ex.Name = t.Name()
						conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
						require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
						margin := &subscription.Subscription{Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, Channel: subscription.OrderbookChannel, QualifiedChannel: orderBookArgument(channel, mainPair)}
						require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, margin), "AddSuccessfulSubscriptions must not error")
						require.NoError(t, conn.Subscriptions().Add(margin), "the connection must hold the margin subscription")
						require.NoError(t, ex.CurrencyPairs.DisablePair(asset.Spot, mainPair), "DisablePair must not error")
						require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, frame(snapshot)), "the snapshot must load the margin book")
						if tc.enabledFirst {
							require.NoError(t, ex.CurrencyPairs.EnablePair(asset.Spot, mainPair), "EnablePair must not error")
						}
						require.NoError(t, ex.CurrencyPairs.DisablePair(asset.Margin, mainPair), "DisablePair must not error")
						require.ErrorIs(t, ex.wsProcessOrderBooks(t.Context(), conn, frame(update)), tc.expUpdateError, "the update must report the book it could not update")
						_, err := ex.Websocket.Orderbook.GetOrderbook(mainPair, asset.Margin)
						require.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the margin book missing the update must be invalidated")
						if !tc.enabledFirst {
							require.NoError(t, ex.CurrencyPairs.EnablePair(asset.Spot, mainPair), "EnablePair must not error")
						}
						spot := &subscription.Subscription{Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, Channel: subscription.OrderbookChannel, QualifiedChannel: orderBookArgument(channel, mainPair)}
						_, registered, err := ex.trackEquivalentSubscriptionsOnExistingConnection(t.Context(), conn, subscription.List{spot})
						require.NoError(t, err, "trackEquivalentSubscriptionsOnExistingConnection must not error")
						require.Equal(t, subscription.List{spot}, registered, "the spot subscription must share the margin subscription's outbound one")
						require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, spot), "AddSuccessfulSubscriptions must not error")
						require.NoError(t, conn.Subscriptions().Add(spot), "the connection must hold the spot subscription")
						require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, frame(next)), "the next push must start the recovery")
						require.Eventually(t, func() bool { return len(conn.Requests()) == 2 }, time.Second, 10*time.Millisecond, "the channel must be resubscribed for a snapshot of the spot book")
						require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, frame(recovered)), "the recovery's snapshot must load the spot book")
						require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, frame(later)), "the next update must continue the spot book")
						exp := &orderbook.Book{LastUpdateID: 13, LastUpdated: time.UnixMilli(1659792392840), Asks: orderbook.Levels{{Price: 101, Amount: 3, OrderCount: 1}}, Bids: orderbook.Levels{{Price: 100, Amount: 2, OrderCount: 1}}}
						assert.Equal(t, exp, bookTop(t, ex, mainPair, asset.Spot, 1), "the spot book should follow the venue's")
						assert.Never(t, func() bool { return len(conn.Requests()) != 2 }, 50*time.Millisecond, 10*time.Millisecond, "the spot book should be recovered once")
					})
				}
			})
		}
	})

	t.Run("a book whose deferred recovery a snapshot of the other book passed while its pair or asset was disabled is recovered by the channel's next push finding it", func(t *testing.T) {
		t.Parallel()
		const (
			snapshot  = `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"snapshot","data":[{"asks":[["101","1","0","1"]],"bids":[["100","1","0","1"]],"ts":"1659792392540","prevSeqId":-1,"seqId":10}]}`
			update    = `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"update","data":[{"asks":[],"bids":[["100","2","0","1"]],"ts":"1659792392640","prevSeqId":10,"seqId":11}]}`
			other     = `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"snapshot","data":[{"asks":[["101","1","0","1"]],"bids":[["100","2","0","1"]],"ts":"1659792392690","prevSeqId":-1,"seqId":11}]}`
			next      = `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"update","data":[{"asks":[],"bids":[],"ts":"1659792392740","prevSeqId":11,"seqId":12}]}`
			recovered = `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"snapshot","data":[{"asks":[["101","1","0","1"]],"bids":[["100","2","0","1"]],"ts":"1659792392750","prevSeqId":-1,"seqId":12}]}`
			later     = `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"update","data":[{"asks":[["101","3","0","1"]],"bids":[],"ts":"1659792392840","prevSeqId":12,"seqId":13}]}`
			again     = `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"snapshot","data":[{"asks":[["101","3","0","1"]],"bids":[["100","2","0","1"]],"ts":"1659792392850","prevSeqId":-1,"seqId":13}]}`
			last      = `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"update","data":[{"asks":[],"bids":[["100","4","0","1"]],"ts":"1659792392940","prevSeqId":13,"seqId":14}]}`
		)
		for _, channel := range incrementalOrderBookChannels {
			frame := func(push string) []byte {
				return []byte(strings.ReplaceAll(push, `"channel":"books"`, `"channel":"`+channel+`"`))
			}
			t.Run(channel, func(t *testing.T) {
				t.Parallel()
				for _, wholeAsset := range []bool{false, true} {
					for _, tc := range []struct {
						name        string
						recovery    bool
						expRequests int
						exp         *orderbook.Book
					}{
						{
							name:        "another connection's snapshot",
							expRequests: 2,
							exp:         &orderbook.Book{LastUpdateID: 13, LastUpdated: time.UnixMilli(1659792392840), Asks: orderbook.Levels{{Price: 101, Amount: 3, OrderCount: 1}}, Bids: orderbook.Levels{{Price: 100, Amount: 2, OrderCount: 1}}},
						},
						{
							name:        "the snapshot of a recovery which took the deferred one",
							recovery:    true,
							expRequests: 4,
							exp:         &orderbook.Book{LastUpdateID: 14, LastUpdated: time.UnixMilli(1659792392940), Asks: orderbook.Levels{{Price: 101, Amount: 3, OrderCount: 1}}, Bids: orderbook.Levels{{Price: 100, Amount: 4, OrderCount: 1}}},
						},
					} {
						scope := " while the spot pair is disabled"
						if wholeAsset {
							scope = " while the spot asset is disabled"
						}
						t.Run(tc.name+scope, func(t *testing.T) {
							t.Parallel()
							ex := new(Exchange)
							require.NoError(t, testexch.Setup(ex), "Setup must not error")
							ex.Name = t.Name()
							conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
							require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
							margin := &subscription.Subscription{Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, Channel: subscription.OrderbookChannel, QualifiedChannel: orderBookArgument(channel, mainPair)}
							require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, margin), "AddSuccessfulSubscriptions must not error")
							require.NoError(t, conn.Subscriptions().Add(margin), "the connection must hold the margin subscription")
							setWebsocketTestPairEnabled(t, ex, asset.Spot, wholeAsset, false)
							require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, frame(snapshot)), "the snapshot must load the margin book")
							require.NoError(t, ex.CurrencyPairs.DisablePair(asset.Margin, mainPair), "DisablePair must not error")
							require.ErrorIs(t, ex.wsProcessOrderBooks(t.Context(), conn, frame(update)), asset.ErrNotEnabled, "the update must reach neither book")
							setWebsocketTestPairEnabled(t, ex, asset.Spot, wholeAsset, true)
							spot := &subscription.Subscription{Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, Channel: subscription.OrderbookChannel, QualifiedChannel: orderBookArgument(channel, mainPair)}
							_, registered, err := ex.trackEquivalentSubscriptionsOnExistingConnection(t.Context(), conn, subscription.List{spot})
							require.NoError(t, err, "trackEquivalentSubscriptionsOnExistingConnection must not error")
							require.Equal(t, subscription.List{spot}, registered, "the spot subscription must share the margin subscription's outbound one")
							require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, spot), "AddSuccessfulSubscriptions must not error")
							require.NoError(t, conn.Subscriptions().Add(spot), "the connection must hold the spot subscription")
							require.NoError(t, ex.CurrencyPairs.EnablePair(asset.Margin, mainPair), "EnablePair must not error")
							tail := []string{recovered, later}
							if tc.recovery {
								require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, frame(next)), "the next push must recover both books")
								require.Eventually(t, resubscribed(ex, conn, margin, spot), time.Second, 10*time.Millisecond, "the channel must be resubscribed for a snapshot of both books")
								setWebsocketTestPairEnabled(t, ex, asset.Spot, wholeAsset, false)
								require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, frame(recovered)), "the recovery's snapshot must load the margin book")
								setWebsocketTestPairEnabled(t, ex, asset.Spot, wholeAsset, true)
								require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, frame(later)), "the next update must continue the margin book")
								tail = []string{again, last}
							} else {
								setWebsocketTestPairEnabled(t, ex, asset.Spot, wholeAsset, false)
								require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, frame(other)), "the other connection's snapshot must load the margin book")
								setWebsocketTestPairEnabled(t, ex, asset.Spot, wholeAsset, true)
								require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, frame(next)), "the next update must continue the margin book")
							}
							require.Eventually(t, func() bool { return len(conn.Requests()) == tc.expRequests }, time.Second, 10*time.Millisecond, "the channel must be resubscribed for a snapshot of the spot book")
							_, err = ex.Websocket.Orderbook.GetOrderbook(mainPair, asset.Spot)
							require.ErrorIs(t, err, orderbook.ErrDepthNotFound, "the spot book must await the recovery's snapshot")
							require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, frame(tail[0])), "the recovery's snapshot must load the spot book")
							require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, frame(tail[1])), "the next update must continue both books")
							for _, a := range []asset.Item{asset.Spot, asset.Margin} {
								assert.Equalf(t, tc.exp, bookTop(t, ex, mainPair, a, 1), "the %s book should follow the venue's", a)
							}
							assert.Never(t, func() bool { return len(conn.Requests()) != tc.expRequests }, 50*time.Millisecond, 10*time.Millisecond, "the spot book should be recovered once")
						})
					}
				}
			})
		}
	})

	t.Run("a book subscribed on a shallower channel alone is recovered by the deeper channel's next push finding it once that channel's snapshot missed it", func(t *testing.T) {
		t.Parallel()
		const (
			snapshot  = `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"snapshot","data":[{"asks":[["101","1","0","1"]],"bids":[["100","1","0","1"]],"ts":"1659792392540","prevSeqId":-1,"seqId":10}]}`
			update    = `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"update","data":[{"asks":[],"bids":[["100","2","0","1"]],"ts":"1659792392640","prevSeqId":10,"seqId":11}]}`
			recovered = `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"snapshot","data":[{"asks":[["101","1","0","1"]],"bids":[["100","2","0","1"]],"ts":"1659792392650","prevSeqId":-1,"seqId":11}]}`
			later     = `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"update","data":[{"asks":[["101","3","0","1"]],"bids":[],"ts":"1659792392740","prevSeqId":11,"seqId":12}]}`
		)
		for _, channel := range incrementalOrderBookChannels {
			frame := func(push string) []byte {
				return []byte(strings.ReplaceAll(push, `"channel":"books"`, `"channel":"`+channel+`"`))
			}
			for _, shallower := range orderBookDepthChannels[slices.Index(orderBookDepthChannels, channel)+1:] {
				for _, wholeAsset := range []bool{false, true} {
					scope := "pair"
					if wholeAsset {
						scope = "asset"
					}
					t.Run(channel+" with "+shallower+" while the spot "+scope+" is disabled", func(t *testing.T) {
						t.Parallel()
						ex := new(Exchange)
						require.NoError(t, testexch.Setup(ex), "Setup must not error")
						ex.Name = t.Name()
						conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
						require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
						margin := &subscription.Subscription{Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, Channel: subscription.OrderbookChannel, QualifiedChannel: orderBookArgument(channel, mainPair)}
						spot := &subscription.Subscription{Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, Channel: shallower, QualifiedChannel: orderBookArgument(shallower, mainPair)}
						for _, sub := range []*subscription.Subscription{margin, spot} {
							require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
							require.NoError(t, conn.Subscriptions().Add(sub), "the connection must hold the subscription")
						}
						setWebsocketTestPairEnabled(t, ex, asset.Spot, wholeAsset, false)
						require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, frame(snapshot)), "the snapshot must load the margin book")
						require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, shallowOrderBookPush(shallower)), "the shallower channel's snapshot must be relayed")
						setWebsocketTestPairEnabled(t, ex, asset.Spot, wholeAsset, true)
						require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, frame(update)), "the update must continue the margin book")
						require.Eventually(t, func() bool { return len(conn.Requests()) == 2 }, time.Second, 10*time.Millisecond, "the channel must be resubscribed for a snapshot of the spot book")
						_, err := ex.Websocket.Orderbook.GetOrderbook(mainPair, asset.Spot)
						require.ErrorIs(t, err, orderbook.ErrDepthNotFound, "the spot book must await the recovery's snapshot")
						require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, frame(recovered)), "the recovery's snapshot must load both books")
						require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, frame(later)), "the next update must continue both books")
						exp := &orderbook.Book{LastUpdateID: 12, LastUpdated: time.UnixMilli(1659792392740), Asks: orderbook.Levels{{Price: 101, Amount: 3, OrderCount: 1}}, Bids: orderbook.Levels{{Price: 100, Amount: 2, OrderCount: 1}}}
						for _, a := range []asset.Item{asset.Spot, asset.Margin} {
							assert.Equalf(t, exp, bookTop(t, ex, mainPair, a, 1), "the %s book should follow the venue's", a)
						}
						assert.Never(t, func() bool { return len(conn.Requests()) != 2 }, 50*time.Millisecond, 10*time.Millisecond, "the spot book should be recovered once")
					})
				}
			}
		}
	})

	t.Run("a book subscribed on a shallower channel alone once the deeper channel's snapshot missed it takes its equivalent's book", func(t *testing.T) {
		t.Parallel()
		const (
			snapshot = `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"snapshot","data":[{"asks":[["101","1","0","1"]],"bids":[["100","1","0","1"]],"ts":"1659792392540","prevSeqId":-1,"seqId":10}]}`
			update   = `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"update","data":[{"asks":[],"bids":[["100","2","0","1"]],"ts":"1659792392640","prevSeqId":10,"seqId":11}]}`
		)
		for _, channel := range incrementalOrderBookChannels {
			frame := func(push string) []byte {
				return []byte(strings.ReplaceAll(push, `"channel":"books"`, `"channel":"`+channel+`"`))
			}
			for _, shallower := range orderBookDepthChannels[slices.Index(orderBookDepthChannels, channel)+1:] {
				for _, wholeAsset := range []bool{false, true} {
					scope := "pair"
					if wholeAsset {
						scope = "asset"
					}
					t.Run(channel+" with "+shallower+" once the spot "+scope+" is enabled again", func(t *testing.T) {
						t.Parallel()
						ex := new(Exchange)
						require.NoError(t, testexch.Setup(ex), "Setup must not error")
						ex.Name = t.Name()
						conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
						require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
						margin := &subscription.Subscription{Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, Channel: channel, QualifiedChannel: orderBookArgument(channel, mainPair)}
						require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, margin), "AddSuccessfulSubscriptions must not error")
						require.NoError(t, conn.Subscriptions().Add(margin), "the connection must hold the subscription")
						setWebsocketTestPairEnabled(t, ex, asset.Spot, wholeAsset, false)
						require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, frame(snapshot)), "the snapshot must load the margin book")
						setWebsocketTestPairEnabled(t, ex, asset.Spot, wholeAsset, true)
						spot := &subscription.Subscription{Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, Channel: shallower, QualifiedChannel: orderBookArgument(shallower, mainPair)}
						require.NoError(t, ex.handleSubscription(t.Context(), conn, operationSubscribe, subscription.List{spot}), "handleSubscription must not error")
						relayed(ex)
						require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, shallowOrderBookPush(shallower)), "the shallower channel's snapshot must be relayed")
						assert.Len(t, relayed(ex), 1, "the shallower channel's snapshot should be relayed alone")
						require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, frame(update)), "the update must continue both books")
						exp := &orderbook.Book{LastUpdateID: 11, LastUpdated: time.UnixMilli(1659792392640), Asks: orderbook.Levels{{Price: 101, Amount: 1, OrderCount: 1}}, Bids: orderbook.Levels{{Price: 100, Amount: 2, OrderCount: 1}}}
						for _, a := range []asset.Item{asset.Spot, asset.Margin} {
							assert.Equalf(t, exp, bookTop(t, ex, mainPair, a, 1), "the %s book should follow the venue's", a)
						}
						assert.Never(t, func() bool { return len(conn.Requests()) != 1 }, 50*time.Millisecond, 10*time.Millisecond, "the spot book should need no recovery")
					})
				}
			}
		}
	})

	t.Run("a keep-alive is checked against the books it reaches", func(t *testing.T) {
		t.Parallel()
		const (
			snapshot = `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"snapshot","data":[{"asks":[["101","1","0","1"]],"bids":[["100","1","0","1"]],"ts":"1659792392540","prevSeqId":-1,"seqId":10}]}`
			update   = `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"update","data":[{"asks":[],"bids":[["100","2","0","1"]],"ts":"1659792392640","prevSeqId":10,"seqId":11}]}`
		)
		for _, tc := range []struct {
			name                 string
			disabledForUpdate    asset.Item
			disabledForKeepAlive asset.Item
			keepAlive            string
			expRecovery          bool
		}{
			{
				name:        "a keep-alive not continuing the books recovers them",
				keepAlive:   `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"update","data":[{"asks":[],"bids":[],"ts":"1659792392740","prevSeqId":10,"seqId":10}]}`,
				expRecovery: true,
			},
			{
				name:              "a keep-alive reaching a book which missed a push gives it its equivalent's book",
				disabledForUpdate: asset.Margin,
				keepAlive:         `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"update","data":[{"asks":[],"bids":[],"ts":"1659792392740","prevSeqId":11,"seqId":11}]}`,
			},
			{
				name:                 "a keep-alive reaching a book which missed a push gives it the book of an equivalent whose asset is disabled",
				disabledForUpdate:    asset.Margin,
				disabledForKeepAlive: asset.Spot,
				keepAlive:            `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"update","data":[{"asks":[],"bids":[],"ts":"1659792392740","prevSeqId":11,"seqId":11}]}`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				ex.Name = t.Name()
				conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
				require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
				assets := []asset.Item{asset.Spot, asset.Margin}
				for _, a := range assets {
					sub := &subscription.Subscription{Asset: a, Pairs: currency.Pairs{mainPair}, Channel: subscription.OrderbookChannel, QualifiedChannel: orderBookArgument(channelOrderBooks, mainPair)}
					require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
					require.NoError(t, conn.Subscriptions().Add(sub), "the connection must hold the subscription")
				}
				require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, []byte(snapshot)), "the snapshot must load both books")
				if tc.disabledForUpdate != asset.Empty {
					require.NoError(t, ex.CurrencyPairs.DisablePair(tc.disabledForUpdate, mainPair), "DisablePair must not error")
				}
				require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, []byte(update)), "the update must apply")
				if tc.disabledForUpdate != asset.Empty {
					require.NoError(t, ex.CurrencyPairs.EnablePair(tc.disabledForUpdate, mainPair), "EnablePair must not error")
				}
				if tc.disabledForKeepAlive != asset.Empty {
					require.NoError(t, ex.CurrencyPairs.DisablePair(tc.disabledForKeepAlive, mainPair), "DisablePair must not error")
				}
				require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, []byte(tc.keepAlive)), "the keep-alive must be handled")
				if tc.expRecovery {
					for _, a := range assets {
						_, err := ex.Websocket.Orderbook.GetOrderbook(mainPair, a)
						assert.ErrorIsf(t, err, orderbook.ErrOrderbookInvalid, "the %s book should await the recovery", a)
					}
					assert.Eventually(t, func() bool { return len(conn.Requests()) == 2 }, time.Second, 10*time.Millisecond, "the channel should be resubscribed for a snapshot of both books")
					return
				}
				exp := &orderbook.Book{LastUpdateID: 11, LastUpdated: time.UnixMilli(1659792392640), Asks: orderbook.Levels{{Price: 101, Amount: 1, OrderCount: 1}}, Bids: orderbook.Levels{{Price: 100, Amount: 2, OrderCount: 1}}}
				for _, a := range assets {
					assert.Equalf(t, exp, bookTop(t, ex, mainPair, a, 2), "the %s book should hold the update", a)
				}
				assert.Never(t, func() bool { return len(conn.Requests()) != 0 }, 50*time.Millisecond, 10*time.Millisecond, "neither book should be recovered")
			})
		}
	})

	t.Run("bbo-tbt push is a snapshot", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "Test instance Setup must not error")
		tracked.Name = t.Name()
		push := []byte(`{"arg":{"channel":"bbo-tbt","instId":"BTC-USDT"},"data":[{"asks":[["101","1","0","1"]],"bids":[["100","1","0","1"]],"ts":"1659792392540","prevSeqId":-1,"seqId":10}]}`)
		require.NoError(t, tracked.wsProcessOrderBooks(t.Context(), nil, push), "wsProcessOrderBooks must load bbo-tbt pushes as snapshots")
		book, err := tracked.Websocket.Orderbook.GetOrderbook(mainPair, asset.Spot)
		require.NoError(t, err, "GetOrderbook must return the bbo-tbt snapshot")
		assert.Equal(t, int64(10), book.LastUpdateID, "The bbo-tbt snapshot should set the sequence ID")
	})

	t.Run("the deepest subscribed channel keeps the book", func(t *testing.T) {
		t.Parallel()
		type framedPush struct {
			connection, frame string
		}
		booksSnapshot := `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"snapshot","data":[{"asks":[["102","1","0","1"],["103","3","0","1"]],"bids":[["101","1","0","1"],["100","2","0","1"]],"ts":"1700000000000","prevSeqId":-1,"seqId":10}]}`
		bboPush := `{"arg":{"channel":"bbo-tbt","instId":"BTC-USDT"},"data":[{"asks":[["102","2","0","1"]],"bids":[["101","1","0","1"]],"ts":"1700000001000","seqId":11}]}`
		bboRelay := &WebsocketOrderBookPush{
			Argument: SubscriptionArgument{Channel: channelBBOTBT, InstrumentID: mainPair},
			Data:     []WebsocketOrderBook{{Asks: [][4]types.Number{{102, 2, 0, 1}}, Bids: [][4]types.Number{{101, 1, 0, 1}}, Timestamp: types.Time(time.UnixMilli(1700000001000)), SequenceID: 11}},
		}
		for _, tc := range []struct {
			name       string
			subscribed map[string][]string
			pushes     []framedPush
			exp        *orderbook.Book
			expRelayed []any
		}{
			{
				name:       "books over bbo-tbt",
				subscribed: map[string][]string{publicConnection: {subscription.OrderbookChannel, channelBBOTBT}},
				pushes: []framedPush{
					{publicConnection, booksSnapshot},
					{publicConnection, bboPush},
					{publicConnection, `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"update","data":[{"asks":[["102","2","0","1"]],"bids":[],"ts":"1700000001000","prevSeqId":10,"seqId":11}]}`},
				},
				exp: &orderbook.Book{
					LastUpdateID: 11, LastUpdated: time.UnixMilli(1700000001000),
					Asks: orderbook.Levels{{Price: 102, Amount: 2, OrderCount: 1}, {Price: 103, Amount: 3, OrderCount: 1}},
					Bids: orderbook.Levels{{Price: 101, Amount: 1, OrderCount: 1}, {Price: 100, Amount: 2, OrderCount: 1}},
				},
				expRelayed: []any{bboRelay},
			},
			{
				name:       "books-l2-tbt on the login connection over books5",
				subscribed: map[string][]string{publicLoginConnection: {channelOrderBooksTBT}, publicConnection: {channelOrderBooks5}},
				pushes: []framedPush{
					{publicLoginConnection, `{"arg":{"channel":"books-l2-tbt","instId":"BTC-USDT"},"action":"snapshot","data":[{"asks":[["102","1","0","1"],["103","3","0","1"]],"bids":[["101","1","0","1"],["100","2","0","1"]],"ts":"1700000000000","prevSeqId":-1,"seqId":20}]}`},
					{publicConnection, `{"arg":{"channel":"books5","instId":"BTC-USDT"},"data":[{"asks":[["102","4","0","2"]],"bids":[["101","5","0","2"]],"ts":"1700000001000","seqId":21}]}`},
				},
				exp: &orderbook.Book{
					LastUpdateID: 20, LastUpdated: time.UnixMilli(1700000000000),
					Asks: orderbook.Levels{{Price: 102, Amount: 1, OrderCount: 1}, {Price: 103, Amount: 3, OrderCount: 1}},
					Bids: orderbook.Levels{{Price: 101, Amount: 1, OrderCount: 1}, {Price: 100, Amount: 2, OrderCount: 1}},
				},
				expRelayed: []any{&WebsocketOrderBookPush{
					Argument: SubscriptionArgument{Channel: channelOrderBooks5, InstrumentID: mainPair},
					Data:     []WebsocketOrderBook{{Asks: [][4]types.Number{{102, 4, 0, 2}}, Bids: [][4]types.Number{{101, 5, 0, 2}}, Timestamp: types.Time(time.UnixMilli(1700000001000)), SequenceID: 21}},
				}},
			},
			{
				name:       "bbo-tbt alone",
				subscribed: map[string][]string{publicConnection: {channelBBOTBT}},
				pushes:     []framedPush{{publicConnection, bboPush}},
				exp: &orderbook.Book{
					LastUpdateID: 11, LastUpdated: time.UnixMilli(1700000001000),
					Asks: orderbook.Levels{{Price: 102, Amount: 2, OrderCount: 1}},
					Bids: orderbook.Levels{{Price: 101, Amount: 1, OrderCount: 1}},
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				ex.Name = t.Name()
				conns := make(map[string]*subscriptionRecorderConnection, len(tc.subscribed))
				for connection, channels := range tc.subscribed {
					conns[connection] = &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
					require.NoError(t, ex.Websocket.TrackTestConnection(connection, conns[connection]), "TrackTestConnection must not error")
					for _, channel := range channels {
						sub := &subscription.Subscription{Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, Channel: channel}
						name, err := channelName(sub, asset.Spot)
						require.NoError(t, err, "channelName must not error")
						sub.QualifiedChannel = `{"channel":"` + name + `","instId":"BTC-USDT"}`
						require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conns[connection], sub), "AddSuccessfulSubscriptions must not error")
					}
				}
				for _, p := range tc.pushes {
					require.NoErrorf(t, ex.wsHandleData(t.Context(), conns[p.connection], []byte(p.frame)), "wsHandleData must not error for %s", p.frame)
				}
				for _, a := range []asset.Item{asset.Spot, asset.Margin} {
					assert.Equalf(t, tc.exp, bookTop(t, ex, mainPair, a, 5), "the %s book should hold the deepest channel's levels", a)
				}
				var pushes []any
				for _, r := range relayed(ex) {
					if _, isDepth := r.(*orderbook.Depth); !isDepth {
						pushes = append(pushes, r)
					}
				}
				assert.Equal(t, tc.expRelayed, pushes, "the pushes of a shallower channel should be relayed as they arrived")
			})
		}
	})

	for _, tc := range []struct {
		name        string
		frame       string
		expErr      error
		expDeferred bool
	}{
		{"unknown action", `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"partial","data":[]}`, orderbook.ErrInvalidAction, false},
		{"action on a snapshot channel", `{"arg":{"channel":"books5","instId":"BTC-USDT"},"action":"update","data":[]}`, orderbook.ErrInvalidAction, false},
		{"no instrument", `{"arg":{"channel":"books"},"action":"snapshot","data":[]}`, currency.ErrCurrencyPairsEmpty, false},
		{"instrument not enabled", `{"arg":{"channel":"books","instId":"XRP-USDT"},"action":"snapshot","data":[]}`, asset.ErrNotEnabled, true},
		{"unsupported instrument type", `{"arg":{"channel":"books","instId":"BTC-USDT","instType":"UNKNOWN"},"action":"snapshot","data":[]}`, asset.ErrNotSupported, false},
		{"no subscription to resubscribe", `{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"update","data":[{"asks":[],"bids":[],"ts":"1659792392640","prevSeqId":12,"seqId":13}]}`, subscription.ErrNotFound, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			ex.Name = t.Name()
			conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
			if errors.Is(tc.expErr, subscription.ErrNotFound) {
				require.NoError(t, ex.wsProcessOrderBooks(t.Context(), conn, []byte(`{"arg":{"channel":"books","instId":"BTC-USDT"},"action":"snapshot","data":[{"asks":[["101","1","0","1"]],"bids":[["100","1","0","1"]],"ts":"1659792392540","prevSeqId":-1,"seqId":10}]}`)), "the snapshot must load")
			}
			require.ErrorIs(t, ex.wsProcessOrderBooks(t.Context(), conn, []byte(tc.frame)), tc.expErr, "wsProcessOrderBooks must return the expected error")
			assert.Equal(t, tc.expDeferred, len(ex.orderBookStates.deferred) != 0, "a recovery should be deferred only for a snapshot no asset is enabled for")
		})
	}

	t.Run("malformed push returns an error", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		assert.Error(t, ex.wsProcessOrderBooks(t.Context(), nil, []byte(`{"data":`)), "wsProcessOrderBooks should report a malformed push")
	})
}

func TestWebsocketProcessSpreadOrderBooks(t *testing.T) {
	t.Parallel()

	t.Run("live captures", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			fixture string
			exp     *orderbook.Book
		}{
			{"sprd-books5", &orderbook.Book{
				LastUpdateID: 1794451134517825, LastUpdated: time.UnixMilli(1795405202903),
				Asks: orderbook.Levels{{Price: -8.7, StrPrice: "-8.7", Amount: 2.7299, StrAmount: "2.7299", OrderCount: 1}}, Bids: orderbook.Levels{{Price: -64.2, StrPrice: "-64.2", Amount: 0.2297, StrAmount: "0.2297", OrderCount: 1}},
			}},
			{"sprd-bbo-tbt", &orderbook.Book{
				LastUpdateID: 1794451134517825, LastUpdated: time.UnixMilli(1795405202954),
				Asks: orderbook.Levels{{Price: -8.7, StrPrice: "-8.7", Amount: 2.7299, StrAmount: "2.7299", OrderCount: 1}}, Bids: orderbook.Levels{{Price: -64.2, StrPrice: "-64.2", Amount: 0.2297, StrAmount: "0.2297", OrderCount: 1}},
			}},
			// The two updates after the snapshot are keep-alive messages OKX pushes when the book has not changed, so
			// the book keeps the snapshot's time
			{"sprd-books-l2-tbt", &orderbook.Book{
				LastUpdateID: 1794451134581245, LastUpdated: time.UnixMilli(1795406820638),
				Asks: orderbook.Levels{{Price: -8.7, StrPrice: "-8.7", Amount: 2.749, StrAmount: "2.749", OrderCount: 1}}, Bids: orderbook.Levels{{Price: -63.9, StrPrice: "-63.9", Amount: 0.2297, StrAmount: "0.2297", OrderCount: 1}},
			}},
		} {
			t.Run(tc.fixture, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				ex.Name = t.Name()
				handleFixture(t, ex, tc.fixture)
				assert.Equal(t, tc.exp, bookTop(t, ex, spreadPair, asset.Spread, 3), "the spread book should hold the snapshot with every update applied")
			})
		}
	})

	t.Run("an update's order count replaces the level's", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		require.NoError(t, ex.wsProcessSpreadOrderBooks(t.Context(), nil, []byte(`{"arg":{"channel":"sprd-books-l2-tbt","sprdId":"BTC-USDT_BTC-USDT-SWAP"},"action":"snapshot","data":[{"asks":[["0.5","1","4"]],"bids":[["-1.5","1","3"]],"ts":"1700000000000","checksum":0,"prevSeqId":-1,"seqId":1}]}`)), "the snapshot must load")
		require.NoError(t, ex.wsProcessSpreadOrderBooks(t.Context(), nil, []byte(`{"arg":{"channel":"sprd-books-l2-tbt","sprdId":"BTC-USDT_BTC-USDT-SWAP"},"action":"update","data":[{"asks":[["0.5","2","9"]],"bids":[],"ts":"1700000001000","checksum":0,"prevSeqId":1,"seqId":2}]}`)), "the update must apply")
		exp := &orderbook.Book{
			LastUpdateID: 2, LastUpdated: time.UnixMilli(1700000001000),
			Asks: orderbook.Levels{{Price: 0.5, StrPrice: "0.5", Amount: 2, StrAmount: "2", OrderCount: 9}},
			Bids: orderbook.Levels{{Price: -1.5, StrPrice: "-1.5", Amount: 1, StrAmount: "1", OrderCount: 3}},
		}
		assert.Equal(t, exp, bookTop(t, ex, spreadPair, asset.Spread, 5), "the spread book should hold each level's latest order count")
	})

	t.Run("a push waits for the pushes applied to its spread", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		spread := ex.orderBookStates.lock("BTC-USDT_BTC-USDT-SWAP")
		spread.Unlock()
		requireWaitsForLock(t, spread, func() {
			assert.NoError(t, ex.wsProcessSpreadOrderBooks(t.Context(), nil, []byte(`{"arg":{"channel":"sprd-books5","sprdId":"BTC-USDT_BTC-USDT-SWAP"},"data":[{"asks":[["0.5","2","1"]],"bids":[["-1.5","3","2"]],"ts":"1700000000000"}]}`)), "wsProcessSpreadOrderBooks should not error")
		})
		exp := &orderbook.Book{
			LastUpdated: time.UnixMilli(1700000000000),
			Asks:        orderbook.Levels{{Price: 0.5, StrPrice: "0.5", Amount: 2, StrAmount: "2", OrderCount: 1}},
			Bids:        orderbook.Levels{{Price: -1.5, StrPrice: "-1.5", Amount: 3, StrAmount: "3", OrderCount: 2}},
		}
		assert.Equal(t, exp, bookTop(t, ex, spreadPair, asset.Spread, 3), "the spread book should load once the spread is free")
	})

	t.Run("zero-priced levels", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		require.NoError(t, ex.wsProcessSpreadOrderBooks(t.Context(), nil, []byte(`{"arg":{"channel":"sprd-books5","sprdId":"BTC-USDT_BTC-USDT-SWAP"},"data":[{"asks":[["0.5","2","1"]],"bids":[["0","1","1"],["-1.5","3","2"]],"ts":"1700000000000"}]}`)), "wsProcessSpreadOrderBooks must not error")
		exp := &orderbook.Book{
			LastUpdated: time.UnixMilli(1700000000000),
			Asks:        orderbook.Levels{{Price: 0.5, StrPrice: "0.5", Amount: 2, StrAmount: "2", OrderCount: 1}},
			Bids:        orderbook.Levels{{Price: 0, StrPrice: "0", Amount: 1, StrAmount: "1", OrderCount: 1}, {Price: -1.5, StrPrice: "-1.5", Amount: 3, StrAmount: "3", OrderCount: 2}},
		}
		assert.Equal(t, exp, bookTop(t, ex, spreadPair, asset.Spread, 3), "the spread book should hold its zero-priced bid")
	})

	t.Run("documented push", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		require.NoError(t, ex.wsProcessSpreadOrderBooks(t.Context(), nil, []byte(`{"arg":{"channel":"sprd-books5", "sprdId": "BTC-USDT_BTC-USDT-SWAP" }, "data": [ { "asks": [ ["111.06","55154","2"], ["111.07","53276","2"], ["111.08","72435","2"], ["111.09","70312","2"], ["111.1","67272","2"]], "bids": [ ["111.05","57745","2"], ["111.04","57109","2"], ["111.03","69563","2"], ["111.02","71248","2"], ["111.01","65090","2"]], "ts": "1670324386802"}]}`)), "wsProcessSpreadOrderBooks must not error")
		book, err := ex.Websocket.Orderbook.GetOrderbook(spreadPair, asset.Spread)
		require.NoError(t, err, "GetOrderbook must not error")
		assert.Len(t, book.Asks, 5, "the spread book should hold the five asks")
		assert.Len(t, book.Bids, 5, "the spread book should hold the five bids")
	})

	t.Run("the deepest subscribed channel keeps the book", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(businessConnection, conn), "TrackTestConnection must not error")
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn,
			&subscription.Subscription{Asset: asset.Spread, Pairs: currency.Pairs{spreadPair}, Channel: subscription.OrderbookChannel, QualifiedChannel: `{"channel":"sprd-books5","sprdId":"BTC-USDT_BTC-USDT-SWAP"}`},
			&subscription.Subscription{Asset: asset.Spread, Pairs: currency.Pairs{spreadPair}, Channel: channelSpreadOrderBooksTBT, QualifiedChannel: `{"channel":"sprd-books-l2-tbt","sprdId":"BTC-USDT_BTC-USDT-SWAP"}`},
		), "AddSuccessfulSubscriptions must not error")
		books5 := []byte(`{"arg":{"channel":"sprd-books5","sprdId":"BTC-USDT_BTC-USDT-SWAP"},"data":[{"asks":[["-8.6","7","2"]],"bids":[["-8.8","6","2"]],"ts":"1700000001000","seqId":6}]}`)
		require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`{"arg":{"channel":"sprd-books-l2-tbt","sprdId":"BTC-USDT_BTC-USDT-SWAP"},"action":"snapshot","data":[{"asks":[["-8.7","2","1"],["-8.5","3","1"]],"bids":[["-9","1","1"],["-9.5","4","1"]],"ts":"1700000000000","checksum":0,"prevSeqId":-1,"seqId":5}]}`)), "the sprd-books-l2-tbt snapshot must load")
		require.NoError(t, ex.wsHandleData(t.Context(), conn, books5), "the sprd-books5 push must not error")
		exp := &orderbook.Book{
			LastUpdateID: 5, LastUpdated: time.UnixMilli(1700000000000),
			Asks: orderbook.Levels{{Price: -8.7, StrPrice: "-8.7", Amount: 2, StrAmount: "2", OrderCount: 1}, {Price: -8.5, StrPrice: "-8.5", Amount: 3, StrAmount: "3", OrderCount: 1}},
			Bids: orderbook.Levels{{Price: -9, StrPrice: "-9", Amount: 1, StrAmount: "1", OrderCount: 1}, {Price: -9.5, StrPrice: "-9.5", Amount: 4, StrAmount: "4", OrderCount: 1}},
		}
		assert.Equal(t, exp, bookTop(t, ex, spreadPair, asset.Spread, 5), "the spread book should hold the sprd-books-l2-tbt levels")
		expPush := new(WebsocketSpreadOrderBookPush)
		require.NoError(t, json.Unmarshal(books5, expPush), "the sprd-books5 push must decode")
		var pushes []any
		for _, r := range relayed(ex) {
			if _, isDepth := r.(*orderbook.Depth); !isDepth {
				pushes = append(pushes, r)
			}
		}
		assert.Equal(t, []any{expPush}, pushes, "the sprd-books5 push should be relayed as it arrived")
	})

	t.Run("checksum", func(t *testing.T) {
		t.Parallel()
		snapshot := func(checksum int64) string {
			return fmt.Sprintf(`{"arg":{"channel":"sprd-books-l2-tbt","sprdId":"BTC-USDT_BTC-USDT-SWAP"},"action":"snapshot","data":[{"asks":[["0","1","1"]],"bids":[["-2.50","3","1"]],"ts":"1700000000000","checksum":%d,"prevSeqId":-1,"seqId":1}]}`, checksum)
		}
		update := func(checksum int64) string {
			return fmt.Sprintf(`{"arg":{"channel":"sprd-books-l2-tbt","sprdId":"BTC-USDT_BTC-USDT-SWAP"},"action":"update","data":[{"asks":[["0","9","1"]],"bids":[],"ts":"1700000001000","checksum":%d,"prevSeqId":1,"seqId":2}]}`, checksum)
		}
		updated := &orderbook.Book{
			LastUpdateID: 2, LastUpdated: time.UnixMilli(1700000001000),
			Asks: orderbook.Levels{{Price: 0, StrPrice: "0", Amount: 9, StrAmount: "9", OrderCount: 1}},
			Bids: orderbook.Levels{{Price: -2.5, StrPrice: "-2.50", Amount: 3, StrAmount: "3", OrderCount: 1}},
		}
		for _, tc := range []struct {
			name        string
			unvalidated bool
			frames      []string
			exp         *orderbook.Book
			expErr      error
		}{
			{name: "an update matching its checksum applies", frames: []string{snapshot(signedCRC32("-2.50:3:0:1")), update(signedCRC32("-2.50:3:0:9"))}, exp: updated},
			{name: "an update failing its checksum invalidates the book", frames: []string{snapshot(signedCRC32("-2.50:3:0:1")), update(signedCRC32("-2.50:3:0:2"))}, expErr: orderbook.ErrOrderbookInvalid},
			{name: "a snapshot failing its checksum is not loaded", frames: []string{snapshot(signedCRC32("-2.5:3:0:1"))}, expErr: orderbook.ErrDepthNotFound},
			{name: "a zero checksum is not verified", frames: []string{snapshot(0), update(0)}, exp: updated},
			{name: "order book validation off skips the checksums", unvalidated: true, frames: []string{snapshot(signedCRC32("-2.5:3:0:1")), update(signedCRC32("-2.50:3:0:2"))}, exp: updated},
			{
				name: "an update respelling a level's price is checked as sent",
				frames: []string{
					fmt.Sprintf(`{"arg":{"channel":"sprd-books-l2-tbt","sprdId":"BTC-USDT_BTC-USDT-SWAP"},"action":"snapshot","data":[{"asks":[["0.010","1","1"]],"bids":[["-2.50","3","1"]],"ts":"1700000000000","checksum":%d,"prevSeqId":-1,"seqId":1}]}`, signedCRC32("-2.50:3:0.010:1")),
					fmt.Sprintf(`{"arg":{"channel":"sprd-books-l2-tbt","sprdId":"BTC-USDT_BTC-USDT-SWAP"},"action":"update","data":[{"asks":[["0.01","2.00","1"]],"bids":[],"ts":"1700000001000","checksum":%d,"prevSeqId":1,"seqId":2}]}`, signedCRC32("-2.50:3:0.01:2.00")),
				},
				exp: &orderbook.Book{
					LastUpdateID: 2, LastUpdated: time.UnixMilli(1700000001000),
					Asks: orderbook.Levels{{Price: 0.01, StrPrice: "0.01", Amount: 2, StrAmount: "2.00", OrderCount: 1}},
					Bids: orderbook.Levels{{Price: -2.5, StrPrice: "-2.50", Amount: 3, StrAmount: "3", OrderCount: 1}},
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				ex.Name = t.Name()
				ex.ValidateOrderbook = !tc.unvalidated
				conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
				require.NoError(t, ex.Websocket.TrackTestConnection(businessConnection, conn), "TrackTestConnection must not error")
				sub := &subscription.Subscription{Asset: asset.Spread, Pairs: currency.Pairs{spreadPair}, Channel: channelSpreadOrderBooksTBT, QualifiedChannel: `{"channel":"sprd-books-l2-tbt","sprdId":"BTC-USDT_BTC-USDT-SWAP"}`}
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
				require.NoError(t, conn.Subscriptions().Add(sub), "Connection subscription tracking must not error")
				for _, frame := range tc.frames {
					require.NoErrorf(t, ex.wsHandleData(t.Context(), conn, []byte(frame)), "wsHandleData must not error for %s", frame)
				}
				if tc.expErr != nil {
					_, err := ex.Websocket.Orderbook.GetOrderbook(spreadPair, asset.Spread)
					require.ErrorIs(t, err, tc.expErr, "a book failing its checksum must not be in service")
					assert.Eventually(t, func() bool { return len(conn.Requests()) == 2 }, time.Second, 10*time.Millisecond, "a checksum failure should resubscribe the channel")
					return
				}
				assert.Equal(t, tc.exp, bookTop(t, ex, spreadPair, asset.Spread, 5), "the spread book should hold the snapshot with the update applied")
				assert.Never(t, func() bool { return len(conn.Requests()) != 0 }, 50*time.Millisecond, 10*time.Millisecond, "a verified book should not resubscribe")
			})
		}
	})

	t.Run("a snapshot failing its checksum before its subscription is tracked recovers once it is", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		ex.ValidateOrderbook = true
		books := &subscription.Subscription{Channel: channelSpreadOrderBooksTBT, Asset: asset.Spread, Pairs: currency.Pairs{spreadPair}, QualifiedChannel: `{"channel":"sprd-books-l2-tbt","sprdId":"BTC-USDT_BTC-USDT-SWAP"}`}
		tickers := &subscription.Subscription{Channel: channelSpreadTickers, Asset: asset.Spread, Pairs: currency.Pairs{spreadPair}, QualifiedChannel: `{"channel":"sprd-tickers","sprdId":"BTC-USDT_BTC-USDT-SWAP"}`}
		snapshot := func(checksum int64) string {
			return fmt.Sprintf(`{"arg":{"channel":"sprd-books-l2-tbt","sprdId":"BTC-USDT_BTC-USDT-SWAP"},"action":"snapshot","data":[{"asks":[["0","1","1"]],"bids":[["-2.50","3","1"]],"ts":"1700000000000","checksum":%d,"prevSeqId":-1,"seqId":1}]}`, checksum)
		}
		boundedSynctest(t, func(t *testing.T) { //nolint:thelper // A test the helper runs, not a helper
			var mu sync.Mutex
			var received []string
			conn := dialWebsocketTestServer(t, ex, businessConnection, func(id, operation string, arguments []json.RawMessage) []string {
				mu.Lock()
				defer mu.Unlock()
				for _, a := range arguments {
					received = append(received, operation+" "+string(a))
				}
				switch {
				case operation == operationSubscribe && len(arguments) == 2:
					return []string{subscriptionReply(id, operation, arguments[0]), snapshot(signedCRC32("-2.50:3:0:9")), subscriptionReply(id, operation, arguments[1])}
				case operation == operationSubscribe:
					return []string{subscriptionReply(id, operation, arguments[0]), snapshot(signedCRC32("-2.50:3:0:1"))}
				}
				return []string{subscriptionReply(id, operation, arguments[0])}
			})
			require.NoError(t, ex.Websocket.TrackTestConnection(businessConnection, conn), "TrackTestConnection must not error")
			require.NoError(t, ex.Subscribe(t.Context(), conn, subscription.List{books, tickers}), "Subscribe must not error")
			for _, s := range []*subscription.Subscription{books, tickers} {
				require.NoError(t, conn.Subscriptions().Add(s), "the connection must hold the subscription, as the websocket manager records it")
			}
			_, err := ex.Websocket.Orderbook.GetOrderbook(spreadPair, asset.Spread)
			require.ErrorIs(t, err, orderbook.ErrDepthNotFound, "the snapshot failing its checksum must not load")
			require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(`{"arg":{"channel":"sprd-books-l2-tbt","sprdId":"BTC-USDT_BTC-USDT-SWAP"},"action":"update","data":[{"asks":[],"bids":[],"ts":"1700000001000","checksum":0,"prevSeqId":1,"seqId":1}]}`)), "the next push must start the recovery")
			synctest.Wait()
			mu.Lock()
			defer mu.Unlock()
			exp := []string{
				operationSubscribe + " " + books.QualifiedChannel,
				operationSubscribe + " " + tickers.QualifiedChannel,
				operationUnsubscribe + " " + books.QualifiedChannel,
				operationSubscribe + " " + books.QualifiedChannel,
			}
			assert.Equal(t, exp, received, "the book's subscription should be renewed once it is tracked")
			expBook := &orderbook.Book{
				LastUpdateID: 1, LastUpdated: time.UnixMilli(1700000000000),
				Asks: orderbook.Levels{{Price: 0, StrPrice: "0", Amount: 1, StrAmount: "1", OrderCount: 1}},
				Bids: orderbook.Levels{{Price: -2.5, StrPrice: "-2.50", Amount: 3, StrAmount: "3", OrderCount: 1}},
			}
			assert.Equal(t, expBook, bookTop(t, ex, spreadPair, asset.Spread, 5), "the renewed snapshot should load")
		})
	})

	for _, tc := range []struct {
		name   string
		frame  string
		expErr error
	}{
		{"unknown action", `{"arg":{"channel":"sprd-books-l2-tbt","sprdId":"BTC-USDT_BTC-USDT-SWAP"},"action":"partial","data":[]}`, orderbook.ErrInvalidAction},
		{"action on a snapshot channel", `{"arg":{"channel":"sprd-books5","sprdId":"BTC-USDT_BTC-USDT-SWAP"},"action":"update","data":[]}`, orderbook.ErrInvalidAction},
		{"no spread", `{"arg":{"channel":"sprd-books5"},"data":[]}`, currency.ErrCurrencyPairsEmpty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			require.ErrorIs(t, ex.wsProcessSpreadOrderBooks(t.Context(), nil, []byte(tc.frame)), tc.expErr, "wsProcessSpreadOrderBooks must return the expected error")
		})
	}

	t.Run("malformed push returns an error", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		assert.Error(t, ex.wsProcessSpreadOrderBooks(t.Context(), nil, []byte(`{"data":`)), "wsProcessSpreadOrderBooks should report a malformed push")
	})
}

func TestApplyOrderBookPush(t *testing.T) { //nolint:tparallel // The failed resubscription case replaces the process-wide log hook, so it runs alone
	push := &orderBookPush{
		asks:       orderbook.Levels{{Price: 101, Amount: 1}},
		bids:       orderbook.Levels{{Price: 100, Amount: 1}},
		updated:    time.UnixMilli(1659792392540),
		sequenceID: 10,
	}

	t.Run("snapshot then update", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		require.NoError(t, ex.applyOrderBookPush(t.Context(), nil, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, push, true), "the snapshot must load")
		assert.Equal(t, map[string]map[asset.Item]orderBookRecord{"BTC-USDT": {asset.Spot: {channel: channelOrderBooks, push: 1, updated: push.updated}}}, ex.orderBookStates.records, "the snapshot should be recorded as loading the book from its channel")
		assert.Nil(t, ex.orderBookStates.chains, "the snapshot should record no update")
		update := &orderBookPush{bids: orderbook.Levels{{Price: 100, Amount: 2}}, updated: time.UnixMilli(1659792392640), previousSequenceID: 10, sequenceID: 11}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), nil, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, update, false), "the update must apply")
		exp := &orderbook.Book{LastUpdateID: 11, LastUpdated: time.UnixMilli(1659792392640), Asks: orderbook.Levels{{Price: 101, Amount: 1}}, Bids: orderbook.Levels{{Price: 100, Amount: 2}}}
		assert.Equal(t, exp, bookTop(t, ex, mainPair, asset.Spot, 3), "the update should apply to the snapshot")
		assert.Equal(t, map[string]map[asset.Item]orderBookRecord{"BTC-USDT": {asset.Spot: {channel: channelOrderBooks, push: 2, updated: update.updated}}}, ex.orderBookStates.records, "the update should record its push and push time, keeping the channel the book was loaded from")
		assert.Equal(t, map[string]orderBookChain{"BTC-USDT": {pushed: update.updated, next: map[int64]int64{10: 11}, previous: map[int64]int64{11: 10}}}, ex.orderBookStates.chains, "the update should be recorded at its push time")
	})

	t.Run("a snapshot records its push for each asset's book", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		require.NoError(t, ex.applyOrderBookPush(t.Context(), nil, channelOrderBooks, mainPair, []asset.Item{asset.Spot, asset.Margin}, push, true), "the snapshot must load")
		assert.Equal(t, map[string]map[asset.Item]orderBookRecord{"BTC-USDT": {asset.Spot: {channel: channelOrderBooks, push: 1, updated: push.updated}, asset.Margin: {channel: channelOrderBooks, push: 1, updated: push.updated}}}, ex.orderBookStates.records, "the snapshot should be recorded as loading each asset's book from its channel at one push")
	})

	t.Run("update before a snapshot", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		require.ErrorIs(t, ex.applyOrderBookPush(t.Context(), nil, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, push, false), orderbook.ErrDepthNotFound, "an update without a book must error")
	})

	t.Run("an update to a valid book left by a channel no longer recorded resubscribes its channel", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, push, true), "the books snapshot must load")
		ex.retireOrderBooks(true)
		rpi := &subscription.Subscription{Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, Channel: channelOrderBooksRPI, QualifiedChannel: orderBookArgument(channelOrderBooksRPI, mainPair)}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, rpi), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.Subscriptions().Add(rpi), "the connection must hold the subscription")
		update := &orderBookPush{asks: orderbook.Levels{{Price: 101, Amount: 9}}, updated: time.UnixMilli(1659792392640), previousSequenceID: 10, sequenceID: 11}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooksRPI, mainPair, []asset.Item{asset.Spot}, update, false), "the recovery must start")
		_, err := ex.Websocket.Orderbook.GetOrderbook(mainPair, asset.Spot)
		assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the book should be invalidated rather than take another channel's update")
		assert.Eventually(t, func() bool { return len(conn.Requests()) == 2 }, time.Second, 10*time.Millisecond, "the updating channel should be resubscribed for its snapshot")
	})

	t.Run("an update to an invalid book holding no recorded channel's snapshot awaits a snapshot", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		sub := &subscription.Subscription{Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, Channel: subscription.OrderbookChannel, QualifiedChannel: orderBookArgument(channelOrderBooks, mainPair)}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.Subscriptions().Add(sub), "the connection must hold the subscription")
		require.NoError(t, ex.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{Exchange: ex.Name, Pair: mainPair, Asset: asset.Spot, LastUpdateID: 10, LastUpdated: time.UnixMilli(1659792392540), Bids: push.bids, Asks: push.asks}), "LoadSnapshot must not error")
		require.NoError(t, ex.Websocket.Orderbook.InvalidateOrderbook(mainPair, asset.Spot), "InvalidateOrderbook must not error")
		assert.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, push, false), "an update while a fresh snapshot is pending should be skipped")
		assert.Never(t, func() bool { return len(conn.Requests()) != 0 }, 50*time.Millisecond, 10*time.Millisecond, "a book awaiting its snapshot should not be resubscribed again")
	})

	t.Run("an update to an invalid book beside its equivalent, which the snapshot recovering both loaded alone, gives it that book and continues both", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		assets := []asset.Item{asset.Spot, asset.Margin}
		for _, a := range assets {
			sub := &subscription.Subscription{Asset: a, Pairs: currency.Pairs{mainPair}, Channel: subscription.OrderbookChannel, QualifiedChannel: orderBookArgument(channelOrderBooks, mainPair)}
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
			require.NoError(t, conn.Subscriptions().Add(sub), "the connection must hold the subscription")
		}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, push, true), "the spot snapshot must load")
		require.NoError(t, ex.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{Exchange: ex.Name, Pair: mainPair, Asset: asset.Margin, LastUpdateID: 7, LastUpdated: time.UnixMilli(1659792392440), Bids: push.bids, Asks: push.asks}), "LoadSnapshot must not error")
		require.NoError(t, ex.Websocket.Orderbook.InvalidateOrderbook(mainPair, asset.Margin), "InvalidateOrderbook must not error")
		update := &orderBookPush{bids: orderbook.Levels{{Price: 100, Amount: 2}}, updated: time.UnixMilli(1659792392640), previousSequenceID: 10, sequenceID: 11}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, assets, update, false), "the update must continue both books")
		exp := &orderbook.Book{LastUpdateID: 11, LastUpdated: update.updated, Asks: push.asks, Bids: update.bids}
		for _, a := range assets {
			assert.Equalf(t, exp, bookTop(t, ex, mainPair, a, 2), "the %s book should continue the snapshot the spot book loaded", a)
		}
		assert.Equal(t, ex.orderBookStates.records["BTC-USDT"][asset.Spot], ex.orderBookStates.records["BTC-USDT"][asset.Margin], "the margin book should take the spot book's record")
		assert.Never(t, func() bool { return len(conn.Requests()) != 0 }, 50*time.Millisecond, 10*time.Millisecond, "neither book should be recovered")
	})

	t.Run("a book which missed a push takes its equivalent's book once the push reaches it again", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			missed *orderBookPush
			alone  bool
		}{
			// Another connection subscribed to the same argument repeats the push its asset missed while disabled
			{name: "from another connection", missed: &orderBookPush{bids: orderbook.Levels{{Price: 100, Amount: 2}}, updated: time.UnixMilli(1659792392640), previousSequenceID: 10, sequenceID: 11}},
			// A fresh snapshot of the channel reaching the other asset alone, as when its subscription is renewed
			{name: "after a snapshot it missed", missed: &orderBookPush{asks: push.asks, bids: push.bids, updated: time.UnixMilli(1659792392590), sequenceID: 10}},
			// The other asset is disabled again before the next push, so the book which missed the push takes the other
			// asset's before that misses the next
			{name: "from another connection while its equivalent is disabled", missed: &orderBookPush{bids: orderbook.Levels{{Price: 100, Amount: 2}}, updated: time.UnixMilli(1659792392640), previousSequenceID: 10, sequenceID: 11}, alone: true},
			{name: "after a snapshot it missed while its equivalent is disabled", missed: &orderBookPush{asks: push.asks, bids: push.bids, updated: time.UnixMilli(1659792392590), sequenceID: 10}, alone: true},
			// OKX can reset the sequence to a lower ID, which another connection repeats
			{name: "resetting the sequence from another connection", missed: &orderBookPush{bids: orderbook.Levels{{Price: 100, Amount: 2}}, updated: time.UnixMilli(1659792392640), previousSequenceID: 10, sequenceID: 4}},
			{name: "resetting the sequence from another connection while its equivalent is disabled", missed: &orderBookPush{bids: orderbook.Levels{{Price: 100, Amount: 2}}, updated: time.UnixMilli(1659792392640), previousSequenceID: 10, sequenceID: 4}, alone: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				for _, channel := range incrementalOrderBookChannels {
					for _, missing := range []asset.Item{asset.Margin, asset.Spot} {
						t.Run(channel+" by the "+missing.String()+" book", func(t *testing.T) {
							t.Parallel()
							equivalent := asset.Spot
							if missing == asset.Spot {
								equivalent = asset.Margin
							}
							ex := new(Exchange)
							require.NoError(t, testexch.Setup(ex), "Setup must not error")
							ex.Name = t.Name()
							conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
							require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
							assets := []asset.Item{asset.Spot, asset.Margin}
							for _, a := range assets {
								sub := &subscription.Subscription{Asset: a, Pairs: currency.Pairs{mainPair}, Channel: subscription.OrderbookChannel, QualifiedChannel: orderBookArgument(channel, mainPair)}
								require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
								require.NoError(t, conn.Subscriptions().Add(sub), "the connection must hold the subscription")
							}
							require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channel, mainPair, assets, push, true), "the snapshot must load both books")
							snapshot := tc.missed.previousSequenceID == 0
							require.NoErrorf(t, ex.applyOrderBookPush(t.Context(), conn, channel, mainPair, []asset.Item{equivalent}, tc.missed, snapshot), "the push must apply to the %s book", equivalent)
							_, err := ex.Websocket.Orderbook.GetOrderbook(mainPair, missing)
							require.ErrorIsf(t, err, orderbook.ErrOrderbookInvalid, "the %s book which missed the push must be invalidated", missing)
							next := tc.missed
							if snapshot {
								next = &orderBookPush{bids: orderbook.Levels{{Price: 100, Amount: 2}}, updated: time.UnixMilli(1659792392640), previousSequenceID: 10, sequenceID: 11}
							}
							reached := assets
							if tc.alone {
								reached = []asset.Item{missing}
							}
							require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channel, mainPair, reached, next, false), "the push reaching the book which missed one must apply")
							later := &orderBookPush{asks: orderbook.Levels{{Price: 101, Amount: 3}}, updated: time.UnixMilli(1659792392740), previousSequenceID: next.sequenceID, sequenceID: next.sequenceID + 1}
							require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channel, mainPair, reached, later, false), "the next update must continue the books it reaches")
							exp := &orderbook.Book{LastUpdateID: later.sequenceID, LastUpdated: later.updated, Asks: later.asks, Bids: orderbook.Levels{{Price: 100, Amount: 2}}}
							for _, a := range reached {
								assert.Equalf(t, exp, bookTop(t, ex, mainPair, a, 2), "the %s book should follow the venue's", a)
							}
							if tc.alone {
								_, err = ex.Websocket.Orderbook.GetOrderbook(mainPair, equivalent)
								assert.ErrorIsf(t, err, orderbook.ErrOrderbookInvalid, "the %s book the pushes did not reach should be invalidated", equivalent)
							}
							assert.Never(t, func() bool { return len(conn.Requests()) != 0 }, 50*time.Millisecond, 10*time.Millisecond, "neither book should be recovered")
						})
					}
				}
			})
		}
	})

	t.Run("an invalid book does not take its equivalent's book unless that holds the state the channel's pushes left", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			setup func(*testing.T, *Exchange)
		}{
			{
				name: "an equivalent loaded from another channel",
				setup: func(t *testing.T, ex *Exchange) {
					t.Helper()
					require.NoError(t, ex.applyOrderBookPush(t.Context(), nil, channelOrderBooks5, mainPair, []asset.Item{asset.Spot}, push, true), "the books5 snapshot must load the spot book")
				},
			},
			{
				name: "an equivalent holding a REST snapshot",
				setup: func(t *testing.T, ex *Exchange) {
					t.Helper()
					require.NoError(t, ex.applyOrderBookPush(t.Context(), nil, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, push, true), "the snapshot must load the spot book")
					rest := &orderbook.Book{Exchange: ex.Name, Pair: mainPair, Asset: asset.Spot, LastUpdateID: 10, LastUpdated: push.updated, Asks: push.asks, Bids: push.bids, RestSnapshot: true}
					require.NoError(t, rest.Process(), "the REST snapshot must load the spot book")
				},
			},
			{
				name: "an equivalent holding a copied REST snapshot",
				setup: func(t *testing.T, ex *Exchange) {
					t.Helper()
					require.NoError(t, ex.applyOrderBookPush(t.Context(), nil, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, push, true), "the snapshot must load the spot book")
					ex.orderBookStates.reload("BTC-USDT", asset.Spot, asset.Spot, true, false)
				},
			},
			{
				// A delayed connection delivers its snapshot after another connection's newer one
				name: "an equivalent pushed earlier than the book's latest state",
				setup: func(t *testing.T, ex *Exchange) {
					t.Helper()
					newer := &orderBookPush{asks: push.asks, bids: push.bids, updated: time.UnixMilli(1659792392590), sequenceID: 10}
					require.NoError(t, ex.applyOrderBookPush(t.Context(), nil, channelOrderBooks, mainPair, []asset.Item{asset.Margin}, newer, true), "the newer snapshot must load the margin book")
					require.NoError(t, ex.applyOrderBookPush(t.Context(), nil, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, push, true), "the older snapshot must load the spot book")
				},
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				ex.Name = t.Name()
				conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
				require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
				assets := []asset.Item{asset.Spot, asset.Margin}
				for _, a := range assets {
					sub := &subscription.Subscription{Asset: a, Pairs: currency.Pairs{mainPair}, Channel: subscription.OrderbookChannel, QualifiedChannel: orderBookArgument(channelOrderBooks, mainPair)}
					require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
					require.NoError(t, conn.Subscriptions().Add(sub), "the connection must hold the subscription")
				}
				tc.setup(t, ex)
				require.NoError(t, ex.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{Exchange: ex.Name, Pair: mainPair, Asset: asset.Margin, LastUpdateID: 7, LastUpdated: time.UnixMilli(1659792392440), Bids: push.bids, Asks: push.asks}), "LoadSnapshot must not error")
				require.NoError(t, ex.Websocket.Orderbook.InvalidateOrderbook(mainPair, asset.Margin), "InvalidateOrderbook must not error")
				relayed(ex)
				update := &orderBookPush{bids: orderbook.Levels{{Price: 100, Amount: 2}}, updated: time.UnixMilli(1659792392640), previousSequenceID: 10, sequenceID: 11}
				require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, assets, update, false), "the recovery must start")
				assert.Empty(t, relayed(ex), "the margin book should not take the spot book")
				for _, a := range assets {
					_, err := ex.Websocket.Orderbook.GetOrderbook(mainPair, a)
					assert.ErrorIsf(t, err, orderbook.ErrOrderbookInvalid, "the %s book should await the recovery", a)
				}
				assert.Eventually(t, func() bool { return len(conn.Requests()) == 2 }, time.Second, 10*time.Millisecond, "the channel should be resubscribed for a snapshot of both books")
			})
		}
	})

	t.Run("a snapshot a delayed connection delivers after a newer push leaves the book holding the newer state to continue", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		assets := []asset.Item{asset.Spot, asset.Margin}
		for _, a := range assets {
			sub := &subscription.Subscription{Asset: a, Pairs: currency.Pairs{mainPair}, Channel: subscription.OrderbookChannel, QualifiedChannel: orderBookArgument(channelOrderBooks, mainPair)}
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
			require.NoError(t, conn.Subscriptions().Add(sub), "the connection must hold the subscription")
		}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, assets, push, true), "the snapshot must load both books")
		update := &orderBookPush{bids: orderbook.Levels{{Price: 100, Amount: 2}}, updated: time.UnixMilli(1659792392640), previousSequenceID: 10, sequenceID: 11}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, assets, update, false), "the update must continue both books")
		delayed := &orderBookPush{asks: push.asks, bids: push.bids, updated: time.UnixMilli(1659792392590), sequenceID: 10}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Margin}, delayed, true), "the delayed snapshot must not error")
		assert.Equal(t, &orderbook.Book{LastUpdateID: 11, LastUpdated: update.updated, Asks: push.asks, Bids: update.bids}, bookTop(t, ex, mainPair, asset.Margin, 1), "the margin book the delayed snapshot reached should keep the newer state")
		later := &orderBookPush{asks: orderbook.Levels{{Price: 101, Amount: 3}}, updated: time.UnixMilli(1659792392740), previousSequenceID: 11, sequenceID: 12}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, later, false), "the next update must continue the spot book")
		assert.Equal(t, &orderbook.Book{LastUpdateID: 12, LastUpdated: later.updated, Asks: later.asks, Bids: update.bids}, bookTop(t, ex, mainPair, asset.Spot, 2), "the spot book should continue the newer state")
		assert.Never(t, func() bool { return len(conn.Requests()) != 0 }, 50*time.Millisecond, 10*time.Millisecond, "the spot book should not be recovered")
	})

	t.Run("a book which missed a push takes its equivalent's book holding it when a delayed connection's earlier snapshot reaches the equivalent first", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		assets := []asset.Item{asset.Spot, asset.Margin}
		for _, a := range assets {
			sub := &subscription.Subscription{Asset: a, Pairs: currency.Pairs{mainPair}, Channel: subscription.OrderbookChannel, QualifiedChannel: orderBookArgument(channelOrderBooks, mainPair)}
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
			require.NoError(t, conn.Subscriptions().Add(sub), "the connection must hold the subscription")
		}
		// Two connections' snapshots hold the same state, and the later one arrives first
		later := &orderBookPush{asks: push.asks, bids: push.bids, updated: time.UnixMilli(1659792392570), sequenceID: 10}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, assets, later, true), "the later snapshot must load both books")
		// The margin pair is disabled, so the update and the delayed connection's earlier snapshot reach the spot book alone
		update := &orderBookPush{bids: orderbook.Levels{{Price: 100, Amount: 2}}, updated: time.UnixMilli(1659792392640), previousSequenceID: 10, sequenceID: 11}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, update, false), "the update must apply to the spot book")
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, push, true), "the earlier snapshot must not error")
		// The margin pair is enabled again before the delayed connection repeats the update
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, assets, update, false), "the repeated update must apply")
		next := &orderBookPush{asks: orderbook.Levels{{Price: 101, Amount: 3}}, updated: time.UnixMilli(1659792392740), previousSequenceID: 11, sequenceID: 12}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, assets, next, false), "the next update must continue both books")
		exp := &orderbook.Book{LastUpdateID: 12, LastUpdated: next.updated, Asks: next.asks, Bids: update.bids}
		for _, a := range assets {
			assert.Equalf(t, exp, bookTop(t, ex, mainPair, a, 1), "the %s book should follow the venue's", a)
		}
		assert.Never(t, func() bool { return len(conn.Requests()) != 0 }, 50*time.Millisecond, 10*time.Millisecond, "neither book should be recovered")
	})

	t.Run("a connection's pushes delivered after another connection's newer ones change neither book", func(t *testing.T) {
		t.Parallel()
		delayed := &orderBookPush{asks: push.asks, bids: push.bids, updated: time.UnixMilli(1659792392545), sequenceID: 10}
		updates := []*orderBookPush{
			{bids: orderbook.Levels{{Price: 100, Amount: 2}}, updated: time.UnixMilli(1659792392640), previousSequenceID: 10, sequenceID: 11},
			{asks: orderbook.Levels{{Price: 101, Amount: 3}}, updated: time.UnixMilli(1659792392740), previousSequenceID: 11, sequenceID: 12},
		}
		for _, tc := range []struct {
			name    string
			delayed bool
			updates []*orderBookPush
		}{
			{name: "updates after its snapshot", delayed: true, updates: updates},
			{name: "updates alone", updates: updates},
			// OKX can reset the sequence to the ID an earlier update continued from
			{name: "an update continuing the sequence ID a reset returned to", updates: []*orderBookPush{
				{bids: orderbook.Levels{{Price: 100, Amount: 2}}, updated: time.UnixMilli(1659792392640), previousSequenceID: 10, sequenceID: 25},
				{asks: orderbook.Levels{{Price: 101, Amount: 3}}, bids: orderbook.Levels{{Price: 100, Amount: 7}}, updated: time.UnixMilli(1659792392740), previousSequenceID: 25, sequenceID: 10},
			}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				for _, channel := range incrementalOrderBookChannels {
					t.Run(channel, func(t *testing.T) {
						t.Parallel()
						ex := new(Exchange)
						require.NoError(t, testexch.Setup(ex), "Setup must not error")
						ex.Name = t.Name()
						conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
						require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
						assets := []asset.Item{asset.Spot, asset.Margin}
						for _, a := range assets {
							sub := &subscription.Subscription{Asset: a, Pairs: currency.Pairs{mainPair}, Channel: subscription.OrderbookChannel, QualifiedChannel: orderBookArgument(channel, mainPair)}
							require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
							require.NoError(t, conn.Subscriptions().Add(sub), "the connection must hold the subscription")
						}
						require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channel, mainPair, assets, push, true), "the snapshot must load both books")
						for _, update := range tc.updates {
							require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channel, mainPair, assets, update, false), "the update must apply to both books")
						}
						held := make(map[asset.Item]*orderbook.Book, len(assets))
						for _, a := range assets {
							held[a] = bookTop(t, ex, mainPair, a, 1)
						}
						relayed(ex)
						unchanged := func(step string) {
							t.Helper()
							for _, a := range assets {
								assert.Equalf(t, held[a], bookTop(t, ex, mainPair, a, 1), "the %s book should be left by the %s", a, step)
							}
							assert.Emptyf(t, relayed(ex), "the %s should relay no book", step)
						}
						// Another connection delivers the same pushes after them
						if tc.delayed {
							require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channel, mainPair, assets, delayed, true), "the delayed snapshot must not error")
							unchanged("delayed snapshot")
						}
						for i, update := range tc.updates {
							require.NoErrorf(t, ex.applyOrderBookPush(t.Context(), conn, channel, mainPair, assets, update, false), "the repeated update %d must not error", i)
							unchanged("repeated update " + strconv.Itoa(i))
						}
						last := tc.updates[len(tc.updates)-1]
						next := &orderBookPush{bids: orderbook.Levels{{Price: 100, Amount: 4}}, updated: time.UnixMilli(1659792392840), previousSequenceID: last.sequenceID, sequenceID: last.sequenceID + 1}
						require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channel, mainPair, assets, next, false), "the next update must continue both books")
						for _, a := range assets {
							assert.Equalf(t, &orderbook.Book{LastUpdateID: next.sequenceID, LastUpdated: next.updated, Asks: held[a].Asks, Bids: next.bids}, bookTop(t, ex, mainPair, a, 1), "the %s book should follow the venue's", a)
						}
						assert.Never(t, func() bool { return len(conn.Requests()) != 0 }, 50*time.Millisecond, 10*time.Millisecond, "neither book should be recovered")
					})
				}
			})
		}
	})

	t.Run("a book taking its equivalent's book beside a full relay reports the relay failure", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name        string
			next        *orderBookPush
			expRecovery bool
		}{
			{name: "when the push applies", next: &orderBookPush{bids: orderbook.Levels{{Price: 100, Amount: 2}}, updated: time.UnixMilli(1659792392640), previousSequenceID: 10, sequenceID: 11}},
			{name: "when the push leaves a gap", next: &orderBookPush{bids: orderbook.Levels{{Price: 100, Amount: 3}}, updated: time.UnixMilli(1659792392740), previousSequenceID: 12, sequenceID: 13}, expRecovery: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				ex.Name = t.Name()
				conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
				require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
				assets := []asset.Item{asset.Spot, asset.Margin}
				for _, a := range assets {
					sub := &subscription.Subscription{Asset: a, Pairs: currency.Pairs{mainPair}, Channel: subscription.OrderbookChannel, QualifiedChannel: orderBookArgument(channelOrderBooks, mainPair)}
					require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
					require.NoError(t, conn.Subscriptions().Add(sub), "the connection must hold the subscription")
				}
				require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, assets, push, true), "the snapshot must load both books")
				missed := &orderBookPush{bids: orderbook.Levels{{Price: 100, Amount: 2}}, updated: time.UnixMilli(1659792392640), previousSequenceID: 10, sequenceID: 11}
				require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, missed, false), "the update must apply to the spot book")
				for len(ex.Websocket.DataHandler.C) < cap(ex.Websocket.DataHandler.C) {
					require.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), struct{}{}), "DataHandler must accept the saturation payload")
				}
				require.ErrorContains(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, assets, tc.next, false), "channel buffer is full", "the margin book's relay failure must be reported")
				if tc.expRecovery {
					assert.Eventually(t, func() bool { return len(conn.Requests()) == 2 }, time.Second, 10*time.Millisecond, "the gap should resubscribe the channel")
					return
				}
				assert.Equal(t, &orderbook.Book{LastUpdateID: 11, LastUpdated: missed.updated, Asks: push.asks, Bids: missed.bids}, bookTop(t, ex, mainPair, asset.Margin, 2), "the margin book should take the spot book")
				assert.True(t, ex.orderBookStates.unrelayed("BTC-USDT", asset.Margin), "the margin book should be recorded as unrelayed")
				assert.False(t, ex.orderBookStates.unrelayed("BTC-USDT", asset.Spot), "the spot book should stay relayed")
				assert.Never(t, func() bool { return len(conn.Requests()) != 0 }, 50*time.Millisecond, 10*time.Millisecond, "neither book should be recovered")
			})
		}
	})

	t.Run("a book whose asset a push does not reach is invalidated, and takes its equivalent's book once a push reaches it alone", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		for _, a := range []asset.Item{asset.Spot, asset.Margin} {
			sub := &subscription.Subscription{Asset: a, Pairs: currency.Pairs{mainPair}, Channel: subscription.OrderbookChannel, QualifiedChannel: orderBookArgument(channelOrderBooks, mainPair)}
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
			require.NoError(t, conn.Subscriptions().Add(sub), "the connection must hold the subscription")
		}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot, asset.Margin}, push, true), "the snapshot must load both books")
		// The margin pair is disabled, so the update reaches the spot book alone
		update := &orderBookPush{bids: orderbook.Levels{{Price: 100, Amount: 2}}, updated: time.UnixMilli(1659792392640), previousSequenceID: 10, sequenceID: 11}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, update, false), "the update must apply to the spot book")
		assert.Equal(t, int64(11), bookTop(t, ex, mainPair, asset.Spot, 1).LastUpdateID, "the spot book should take the update")
		_, err := ex.Websocket.Orderbook.GetOrderbook(mainPair, asset.Margin)
		require.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the margin book missing the update must be invalidated")
		// The spot pair is disabled and the margin pair enabled again, so the next update reaches the margin book alone,
		// which takes the spot book the update continues
		next := &orderBookPush{updated: time.UnixMilli(1659792392740), previousSequenceID: 11, sequenceID: 12}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Margin}, next, false), "the update must apply to the margin book")
		_, err = ex.Websocket.Orderbook.GetOrderbook(mainPair, asset.Spot)
		require.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the spot book missing the update must be invalidated")
		later := &orderBookPush{updated: time.UnixMilli(1659792392840), previousSequenceID: 12, sequenceID: 13}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Margin}, later, false), "the next update must continue the margin book")
		exp := &orderbook.Book{LastUpdateID: 13, LastUpdated: later.updated, Asks: push.asks, Bids: update.bids}
		assert.Equal(t, exp, bookTop(t, ex, mainPair, asset.Margin, 1), "the margin book should follow the venue's")
		assert.Never(t, func() bool { return len(conn.Requests()) != 0 }, 50*time.Millisecond, 10*time.Millisecond, "neither book should be recovered")
	})

	t.Run("a book whose asset was disabled while the venue reset its sequence IDs is not continued once its asset returns", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		// The margin pair is enabled since the snapshot, so its subscription is still to be tracked
		sub := &subscription.Subscription{Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, Channel: subscription.OrderbookChannel, QualifiedChannel: orderBookArgument(channelOrderBooks, mainPair)}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.Subscriptions().Add(sub), "the connection must hold the subscription")
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, push, true), "the spot snapshot must load")
		// While the spot pair is disabled the updates reach the margin pair alone, enabled since the snapshot with no book
		for i, update := range []*orderBookPush{
			{bids: orderbook.Levels{{Price: 100, Amount: 5}}, updated: time.UnixMilli(1659792392640), previousSequenceID: 10, sequenceID: 18},
			{updated: time.UnixMilli(1659792392740), previousSequenceID: 18, sequenceID: 2},
			{updated: time.UnixMilli(1659792392840), previousSequenceID: 2, sequenceID: 10},
		} {
			require.ErrorIsf(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Margin}, update, false), orderbook.ErrDepthNotFound, "update %d must report the missing margin book", i)
		}
		// The spot pair is enabled again, and the next update continues from the sequence ID its book held before the reset
		returned := &orderBookPush{asks: orderbook.Levels{{Price: 101, Amount: 4}}, updated: time.UnixMilli(1659792392940), previousSequenceID: 10, sequenceID: 11}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot, asset.Margin}, returned, false), "the recovery must start")
		_, err := ex.Websocket.Orderbook.GetOrderbook(mainPair, asset.Spot)
		assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the spot book should not be continued from the state the venue left")
		assert.Eventually(t, func() bool { return len(conn.Requests()) == 2 }, time.Second, 10*time.Millisecond, "the channel should be resubscribed for a snapshot of both books")
	})

	t.Run("a book whose records a retirement forgot after it missed a push takes its equivalent's book once a push reaches it alone", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot, asset.Margin}, push, true), "the snapshot must load both books")
		// The spot pair is disabled, so the update reaches the margin book alone
		update := &orderBookPush{bids: orderbook.Levels{{Price: 100, Amount: 2}}, updated: time.UnixMilli(1659792392640), previousSequenceID: 10, sequenceID: 11}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Margin}, update, false), "the update must apply to the margin book")
		_, err := ex.Websocket.Orderbook.GetOrderbook(mainPair, asset.Spot)
		require.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the spot book missing the update must be invalidated")
		// No subscription keeps the books while their channel is resubscribed, so the retirement forgets their records
		require.True(t, ex.retireOrderBooks(true), "retireOrderBooks must retire the books")
		for _, a := range []asset.Item{asset.Spot, asset.Margin} {
			sub := &subscription.Subscription{Asset: a, Pairs: currency.Pairs{mainPair}, Channel: subscription.OrderbookChannel, QualifiedChannel: orderBookArgument(channelOrderBooks, mainPair)}
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
			require.NoError(t, conn.Subscriptions().Add(sub), "the connection must hold the subscription")
		}
		// The resubscription's snapshot reaches the margin book alone, as the spot pair is still disabled
		snapshot := &orderBookPush{asks: push.asks, bids: push.bids, updated: time.UnixMilli(1659792392740), sequenceID: 12}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Margin}, snapshot, true), "the snapshot must load the margin book")
		_, err = ex.Websocket.Orderbook.GetOrderbook(mainPair, asset.Spot)
		require.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the spot book the snapshot did not reach must stay invalid")
		// The spot pair is enabled and the margin pair disabled, so the next update reaches the spot book alone, which
		// takes the margin book the update continues
		next := &orderBookPush{updated: time.UnixMilli(1659792392840), previousSequenceID: 12, sequenceID: 13}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, next, false), "the update must apply to the spot book")
		later := &orderBookPush{updated: time.UnixMilli(1659792392940), previousSequenceID: 13, sequenceID: 14}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, later, false), "the next update must continue the spot book")
		exp := &orderbook.Book{LastUpdateID: 14, LastUpdated: later.updated, Asks: push.asks, Bids: push.bids}
		assert.Equal(t, exp, bookTop(t, ex, mainPair, asset.Spot, 1), "the spot book should follow the venue's")
		_, err = ex.Websocket.Orderbook.GetOrderbook(mainPair, asset.Margin)
		assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the margin book missing the updates should be invalidated")
		assert.Never(t, func() bool { return len(conn.Requests()) != 0 }, 50*time.Millisecond, 10*time.Millisecond, "neither book should be recovered")
	})

	t.Run("a book awaiting a recovery whose snapshot a deeper channel left unloaded takes its equivalent's book once that channel's push reaches it alone", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		// The deeper channel's subscriptions keep the books while the RPI channel is resubscribed
		var rpi []*subscription.Subscription
		for _, channel := range []string{channelOrderBooksRPI, channelOrderBooks} {
			for _, a := range []asset.Item{asset.Spot, asset.Margin} {
				sub := &subscription.Subscription{Asset: a, Pairs: currency.Pairs{mainPair}, Channel: channel, QualifiedChannel: orderBookArgument(channel, mainPair)}
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
				require.NoError(t, conn.Subscriptions().Add(sub), "the connection must hold the subscription")
				if channel == channelOrderBooksRPI {
					rpi = append(rpi, sub)
				}
			}
		}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooksRPI, mainPair, []asset.Item{asset.Spot, asset.Margin}, push, true), "the RPI snapshot must load both books")
		// The spot pair is disabled, so the RPI updates reach the margin book alone
		update := &orderBookPush{bids: orderbook.Levels{{Price: 100, Amount: 2}}, updated: time.UnixMilli(1659792392640), previousSequenceID: 10, sequenceID: 11}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooksRPI, mainPair, []asset.Item{asset.Margin}, update, false), "the RPI update must apply to the margin book")
		gap := &orderBookPush{updated: time.UnixMilli(1659792392740), previousSequenceID: 20, sequenceID: 21}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooksRPI, mainPair, []asset.Item{asset.Margin}, gap, false), "the RPI update after a gap must start a recovery")
		require.Eventually(t, resubscribed(ex, conn, rpi...), time.Second, 10*time.Millisecond, "the RPI channel must be resubscribed")
		// The deeper channel holds the books, so the RPI recovery's snapshot is relayed rather than loaded, and the deeper
		// channel's snapshot reaches the margin book alone, as the spot pair is still disabled
		snapshot := &orderBookPush{asks: push.asks, bids: push.bids, updated: time.UnixMilli(1659792392840), sequenceID: 14}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Margin}, snapshot, true), "the deeper snapshot must load the margin book")
		_, err := ex.Websocket.Orderbook.GetOrderbook(mainPair, asset.Spot)
		require.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the spot book the deeper snapshot did not reach must stay invalid")
		// The spot pair is enabled and the margin pair disabled, so the deeper channel's updates reach the spot book alone,
		// which takes the margin book they continue
		held := ex.orderBookStates.lock(mainPair.String())
		next := &orderBookPush{updated: time.UnixMilli(1659792392940), previousSequenceID: 14, sequenceID: 15}
		nextErr := ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, next, false)
		later := &orderBookPush{updated: time.UnixMilli(1659792393040), previousSequenceID: 15, sequenceID: 16}
		laterErr := ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, later, false)
		ex.orderBookStates.unlock(mainPair.String(), held)
		require.NoError(t, nextErr, "the deeper channel's update must apply to the spot book")
		require.NoError(t, laterErr, "the deeper channel's next update must continue the spot book")
		exp := &orderbook.Book{LastUpdateID: 16, LastUpdated: later.updated, Asks: push.asks, Bids: push.bids}
		assert.Equal(t, exp, bookTop(t, ex, mainPair, asset.Spot, 1), "the spot book should take the margin book the deeper channel loaded and follow the venue's")
		assert.Never(t, func() bool { return len(conn.Requests()) != 2 }, 50*time.Millisecond, 10*time.Millisecond, "the RPI channel alone should be resubscribed")
	})

	t.Run("a book whose asset was disabled when its recovery's snapshot arrived takes its equivalent's book once a push reaches it alone", func(t *testing.T) {
		t.Parallel()
		for _, channel := range incrementalOrderBookChannels {
			t.Run(channel, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				ex.Name = t.Name()
				conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
				require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
				// The books5 subscriptions keep the books while the channel is resubscribed
				for _, subscribed := range []string{channel, channelOrderBooks5} {
					for _, a := range []asset.Item{asset.Spot, asset.Margin} {
						sub := &subscription.Subscription{Asset: a, Pairs: currency.Pairs{mainPair}, Channel: subscribed, QualifiedChannel: orderBookArgument(subscribed, mainPair)}
						require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
						require.NoError(t, conn.Subscriptions().Add(sub), "the connection must hold the subscription")
					}
				}
				require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channel, mainPair, []asset.Item{asset.Spot, asset.Margin}, push, true), "the snapshot must load both books")
				gap := &orderBookPush{updated: time.UnixMilli(1659792392640), previousSequenceID: 20, sequenceID: 21}
				require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channel, mainPair, []asset.Item{asset.Spot, asset.Margin}, gap, false), "the update after a gap must start a recovery")
				require.Eventually(t, func() bool { return len(conn.Requests()) == 2 }, time.Second, 10*time.Millisecond, "the channel must be resubscribed")
				// The margin pair is disabled, so the recovery's snapshot reaches the spot book alone; then the margin pair is
				// enabled and the spot pair disabled, so the next updates reach the margin book alone
				held := ex.orderBookStates.lock(mainPair.String())
				snapshot := &orderBookPush{asks: push.asks, bids: push.bids, updated: time.UnixMilli(1659792392740), sequenceID: 22}
				snapshotErr := ex.applyOrderBookPush(t.Context(), conn, channel, mainPair, []asset.Item{asset.Spot}, snapshot, true)
				missed := ex.orderBookStates.missed(mainPair.String(), channel, asset.Margin)
				next := &orderBookPush{updated: time.UnixMilli(1659792392840), previousSequenceID: 22, sequenceID: 23}
				nextErr := ex.applyOrderBookPush(t.Context(), conn, channel, mainPair, []asset.Item{asset.Margin}, next, false)
				later := &orderBookPush{updated: time.UnixMilli(1659792392940), previousSequenceID: 23, sequenceID: 24}
				laterErr := ex.applyOrderBookPush(t.Context(), conn, channel, mainPair, []asset.Item{asset.Margin}, later, false)
				ex.orderBookStates.unlock(mainPair.String(), held)
				require.NoError(t, snapshotErr, "the recovery's snapshot must load the spot book")
				assert.True(t, missed, "the margin book the recovery's snapshot did not reach should be recorded as missing it")
				require.NoError(t, nextErr, "the update must apply to the margin book")
				require.NoError(t, laterErr, "the next update must continue the margin book")
				exp := &orderbook.Book{LastUpdateID: 24, LastUpdated: later.updated, Asks: push.asks, Bids: push.bids}
				assert.Equal(t, exp, bookTop(t, ex, mainPair, asset.Margin, 1), "the margin book should take the spot book the recovery's snapshot loaded and follow the venue's")
				assert.Never(t, func() bool { return len(conn.Requests()) != 2 }, 50*time.Millisecond, 10*time.Millisecond, "the books should be recovered once")
			})
		}
	})

	t.Run("a keep-alive a disabled asset's book does not reach leaves the book for the next update to continue", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		for _, a := range []asset.Item{asset.Spot, asset.Margin} {
			sub := &subscription.Subscription{Asset: a, Pairs: currency.Pairs{mainPair}, Channel: channelOrderBooks, QualifiedChannel: orderBookArgument(channelOrderBooks, mainPair)}
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
			require.NoError(t, conn.Subscriptions().Add(sub), "the connection must hold the subscription")
		}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot, asset.Margin}, push, true), "the snapshot must load both books")
		// The margin pair is disabled, so the keep-alive reaches the spot book alone
		keepAlive := &orderBookPush{updated: time.UnixMilli(1659792392640), previousSequenceID: 10, sequenceID: 10}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, keepAlive, false), "the keep-alive must apply to the spot book")
		_, err := ex.Websocket.Orderbook.GetOrderbook(mainPair, asset.Margin)
		require.NoError(t, err, "the margin book the keep-alive did not reach must stay valid")
		assert.False(t, ex.orderBookStates.missed(mainPair.String(), channelOrderBooks, asset.Margin), "the margin book should not be recorded as missing the keep-alive")
		update := &orderBookPush{bids: orderbook.Levels{{Price: 100, Amount: 2}}, updated: time.UnixMilli(1659792392740), previousSequenceID: 10, sequenceID: 11}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot, asset.Margin}, update, false), "the next update must continue both books")
		exp := &orderbook.Book{LastUpdateID: 11, LastUpdated: update.updated, Asks: orderbook.Levels{{Price: 101, Amount: 1}}, Bids: orderbook.Levels{{Price: 100, Amount: 2}}}
		for _, a := range []asset.Item{asset.Spot, asset.Margin} {
			assert.Equalf(t, exp, bookTop(t, ex, mainPair, a, 3), "the next update should continue the %s book", a)
		}
		assert.Never(t, func() bool { return len(conn.Requests()) != 0 }, 50*time.Millisecond, 10*time.Millisecond, "no recovery should be requested")
	})

	t.Run("a book which missed a push requests its own recovery once a push reaches it, though a recovery its push did not reach is outstanding", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		// The books5 subscriptions keep the books while the books channel is resubscribed
		var books []*subscription.Subscription
		for _, channel := range []string{channelOrderBooks, channelOrderBooks5} {
			for _, a := range []asset.Item{asset.Spot, asset.Margin} {
				sub := &subscription.Subscription{Asset: a, Pairs: currency.Pairs{mainPair}, Channel: channel, QualifiedChannel: orderBookArgument(channel, mainPair)}
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
				require.NoError(t, conn.Subscriptions().Add(sub), "the connection must hold the subscription")
				if channel == channelOrderBooks {
					books = append(books, sub)
				}
			}
		}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot, asset.Margin}, push, true), "the snapshot must load both books")
		// The margin pair is disabled, so the updates reach the spot book alone
		update := &orderBookPush{bids: orderbook.Levels{{Price: 100, Amount: 2}}, updated: time.UnixMilli(1659792392640), previousSequenceID: 10, sequenceID: 11}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, update, false), "the update must apply to the spot book")
		gap := &orderBookPush{updated: time.UnixMilli(1659792392740), previousSequenceID: 20, sequenceID: 21}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, gap, false), "the update after a gap must start a recovery")
		require.Eventually(t, resubscribed(ex, conn, books...), time.Second, 10*time.Millisecond, "the channel must be resubscribed")
		assert.True(t, ex.orderBookStates.missed(mainPair.String(), channelOrderBooks, asset.Margin), "the margin book the recovering push did not reach should keep its miss")
		// No snapshot answers the recovery, as when OKX refuses its subscribe; the margin pair is enabled again
		next := &orderBookPush{updated: time.UnixMilli(1659792392840), previousSequenceID: 21, sequenceID: 22}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot, asset.Margin}, next, false), "the update reaching the margin book must start its recovery")
		require.Eventually(t, func() bool { return len(conn.Requests()) == 4 }, time.Second, 10*time.Millisecond, "the margin book must be recovered rather than await the snapshot of a recovery its push did not reach")
		later := &orderBookPush{updated: time.UnixMilli(1659792392940), previousSequenceID: 22, sequenceID: 23}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot, asset.Margin}, later, false), "an update awaiting the recovery's snapshot must be skipped")
		assert.Never(t, func() bool { return len(conn.Requests()) != 4 }, 50*time.Millisecond, 10*time.Millisecond, "the margin book should be recovered once")
	})

	t.Run("an update applying to the loaded books beside one enabled since the snapshot", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name          string
			deferred      bool
			keepAlive     bool
			marginTracked bool
			full          bool
			expRecovery   bool
		}{
			{name: "runs a recovery deferred for the channel", deferred: true, expRecovery: true},
			{name: "runs a recovery deferred for the channel on a keep-alive the loaded books hold", deferred: true, keepAlive: true, expRecovery: true},
			{name: "runs the recovery the snapshot deferred for the book of a subscription tracked while its asset was disabled", marginTracked: true, expRecovery: true},
			{name: "runs the recovery the snapshot deferred for the book of a subscription tracked while its asset was disabled, though the snapshot failed to relay", marginTracked: true, full: true, expRecovery: true},
			{name: "leaves the missing book to the refresh of its subscription still to be tracked"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				ex.Name = t.Name()
				conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
				require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
				subscribed := []asset.Item{asset.Spot}
				if tc.marginTracked {
					subscribed = append(subscribed, asset.Margin)
				}
				for _, a := range subscribed {
					sub := &subscription.Subscription{Asset: a, Pairs: currency.Pairs{mainPair}, Channel: subscription.OrderbookChannel, QualifiedChannel: orderBookArgument(channelOrderBooks, mainPair)}
					require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
					require.NoError(t, conn.Subscriptions().Add(sub), "the connection must hold the subscription")
				}
				for tc.full && len(ex.Websocket.DataHandler.C) < cap(ex.Websocket.DataHandler.C) {
					require.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), struct{}{}), "DataHandler must accept the saturation payload")
				}
				err := ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, push, true)
				if tc.full {
					require.ErrorContains(t, err, "channel buffer is full", "the spot snapshot must load and report the relay's failure")
					relayed(ex)
				} else {
					require.NoError(t, err, "the spot snapshot must load")
				}
				if tc.deferred {
					ex.orderBookStates.deferRecovery(mainPair.String(), orderBookArgument(channelOrderBooks, mainPair))
				}
				update := &orderBookPush{bids: orderbook.Levels{{Price: 100, Amount: 2}}, updated: time.UnixMilli(1659792392640), previousSequenceID: 10, sequenceID: 11}
				if tc.keepAlive {
					// OKX pushes an update without levels at the book's sequence ID while the book is unchanged
					update = &orderBookPush{updated: time.UnixMilli(1659792392640), previousSequenceID: 10, sequenceID: 10}
				}
				require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot, asset.Margin}, update, false), "the update must apply to the spot book")
				assert.Equal(t, update.sequenceID, bookTop(t, ex, mainPair, asset.Spot, 1).LastUpdateID, "the spot book should hold the update's sequence ID")
				if tc.expRecovery {
					assert.Eventually(t, func() bool { return len(conn.Requests()) == 2 }, time.Second, 10*time.Millisecond, "the deferred recovery should resubscribe the channel for a snapshot loading the margin book")
					assert.False(t, ex.orderBookStates.takeDeferredRecovery(orderBookArgument(channelOrderBooks, mainPair)), "the deferred recovery should be taken")
					return
				}
				assert.Never(t, func() bool { return len(conn.Requests()) != 0 }, 50*time.Millisecond, 10*time.Millisecond, "the margin book should be left to its subscription's refresh")
			})
		}
	})

	t.Run("update while a snapshot is pending", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		require.NoError(t, ex.applyOrderBookPush(t.Context(), nil, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, push, true), "the snapshot must load")
		require.NoError(t, ex.Websocket.Orderbook.InvalidateOrderbook(mainPair, asset.Spot), "InvalidateOrderbook must not error")
		assert.NoError(t, ex.applyOrderBookPush(t.Context(), nil, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, push, false), "an update while a fresh snapshot is pending should be skipped")
	})

	t.Run("a snapshot which cannot load is reported", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		sub := &subscription.Subscription{Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, Channel: subscription.OrderbookChannel, QualifiedChannel: `{"channel":"books","instId":"BTC-USDT"}`}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.Subscriptions().Add(sub), "Connection subscription tracking must not error")
		untimed := &orderBookPush{asks: push.asks, bids: push.bids, sequenceID: 10}
		err := ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, untimed, true)
		require.ErrorIs(t, err, orderbook.ErrLastUpdatedNotSet, "a snapshot without a time must not load")
		assert.Empty(t, ex.orderBookStates.records, "a snapshot which cannot load should record no book")
		assert.Never(t, func() bool { return len(conn.Requests()) != 0 }, 50*time.Millisecond, 10*time.Millisecond, "a snapshot which cannot load should not resubscribe")
	})

	t.Run("a snapshot which cannot replace another channel's ends the other channel's book", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		ex.ValidateOrderbook = true
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		rpi := &subscription.Subscription{Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, Channel: channelOrderBooksRPI, QualifiedChannel: `{"channel":"books-rpi","instId":"BTC-USDT"}`}
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, rpi), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, conn.Subscriptions().Add(rpi), "the connection must hold the books-rpi subscription")
		spot := []asset.Item{asset.Spot}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, spot, push, true), "the books snapshot must load")
		unpriced := &orderBookPush{asks: push.asks, bids: orderbook.Levels{{Price: 0, Amount: 1}}, updated: time.UnixMilli(1659792392640), sequenceID: 10}
		// The push holds the ID's lock, so the next push can find the book before the renewal's unsubscription retires
		// its record
		held := ex.orderBookStates.lock(mainPair.String())
		err := ex.applyOrderBookPush(t.Context(), conn, channelOrderBooksRPI, mainPair, spot, unpriced, true)
		ex.orderBookStates.mu.Lock()
		awaited := ex.orderBookStates.records[mainPair.String()][asset.Spot].channel
		ex.orderBookStates.mu.Unlock()
		ex.orderBookStates.unlock(mainPair.String(), held)
		require.ErrorIs(t, err, orderbook.ErrPriceZero, "the books-rpi snapshot which cannot load must be reported")
		assert.Equal(t, channelOrderBooksRPI, awaited, "the book should await the books-rpi snapshot, so one missing it while its asset is disabled records the miss")
		_, err = ex.Websocket.Orderbook.GetOrderbook(mainPair, asset.Spot)
		require.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the books snapshot must not stay in service once books-rpi keeps the book")
		require.Eventually(t, func() bool { return len(conn.Requests()) == 2 }, time.Second, 5*time.Millisecond, "the books-rpi subscription must be renewed for its snapshot")
		update := &orderBookPush{asks: orderbook.Levels{{Price: 101, Amount: 2}}, updated: time.UnixMilli(1659792392740), previousSequenceID: 10, sequenceID: 11}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooksRPI, mainPair, spot, update, false), "a books-rpi update awaiting its snapshot must be skipped")
		_, err = ex.Websocket.Orderbook.GetOrderbook(mainPair, asset.Spot)
		assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the books-rpi update should not apply to the books snapshot")
		assert.Never(t, func() bool { return len(conn.Requests()) != 2 }, 50*time.Millisecond, 10*time.Millisecond, "the book should be renewed once")
	})

	t.Run("a snapshot which loads beside a full relay keeps the book", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		spot := []asset.Item{asset.Spot}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, spot, push, true), "the books snapshot must load")
		for len(ex.Websocket.DataHandler.C) < cap(ex.Websocket.DataHandler.C) {
			require.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), struct{}{}), "DataHandler must accept the saturation payload")
		}
		snapshot := &orderBookPush{asks: orderbook.Levels{{Price: 102, Amount: 3}}, bids: orderbook.Levels{{Price: 99, Amount: 4}}, updated: time.UnixMilli(1659792392640), sequenceID: 20}
		require.ErrorContains(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooksRPI, mainPair, spot, snapshot, true), "channel buffer is full", "the books-rpi snapshot's relay failure must be reported")
		update := &orderBookPush{bids: orderbook.Levels{{Price: 99, Amount: 5}}, updated: time.UnixMilli(1659792392740), previousSequenceID: 20, sequenceID: 21}
		require.ErrorContains(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooksRPI, mainPair, spot, update, false), "channel buffer is full", "the books-rpi update's relay failure must be reported")
		exp := &orderbook.Book{LastUpdateID: 21, LastUpdated: time.UnixMilli(1659792392740), Asks: orderbook.Levels{{Price: 102, Amount: 3}}, Bids: orderbook.Levels{{Price: 99, Amount: 5}}}
		assert.Equal(t, exp, bookTop(t, ex, mainPair, asset.Spot, 3), "the books-rpi update should apply to the books-rpi snapshot")
		assert.Equal(t, map[string]map[asset.Item]orderBookRecord{"BTC-USDT": {asset.Spot: {channel: channelOrderBooksRPI, push: 3, updated: update.updated, unrelayed: true}}}, ex.orderBookStates.records, "the pushes which load beside a full relay should be recorded as unrelayed")
		assert.Equal(t, map[string]orderBookChain{"BTC-USDT": {pushed: update.updated, next: map[int64]int64{20: 21}, previous: map[int64]int64{21: 20}}}, ex.orderBookStates.chains, "the update which applies beside a full relay should be recorded")
		assert.Empty(t, conn.Requests(), "the book should not be renewed")
	})

	t.Run("an update from another channel which cannot recover its book reports the handover", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		require.NoError(t, ex.applyOrderBookPush(t.Context(), nil, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, push, true), "the snapshot must load")
		update := &orderBookPush{bids: orderbook.Levels{{Price: 100, Amount: 2}}, updated: time.UnixMilli(1659792392640), previousSequenceID: 10, sequenceID: 11}
		err := ex.applyOrderBookPush(t.Context(), nil, channelOrderBooksRPI, mainPair, []asset.Item{asset.Spot}, update, false)
		require.ErrorIs(t, err, errOrderbookSourceChanged, "an update from another channel than the snapshot's must report the handover")
		assert.ErrorIs(t, err, subscription.ErrNotFound, "the missing subscription to recover the book from should be reported")
		_, err = ex.Websocket.Orderbook.GetOrderbook(mainPair, asset.Spot)
		assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the book should stay invalid")
	})

	t.Run("an update from another channel than the snapshot's invalidates a book it does not reach holding its channel's pushes", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		require.NoError(t, ex.applyOrderBookPush(t.Context(), nil, channelOrderBooksRPI, mainPair, []asset.Item{asset.Spot, asset.Margin}, push, true), "the RPI snapshot must load both books")
		// The margin pair is disabled, so the books snapshot and the RPI update reach the spot book alone
		require.NoError(t, ex.applyOrderBookPush(t.Context(), nil, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, push, true), "the books snapshot must load the spot book")
		update := &orderBookPush{bids: orderbook.Levels{{Price: 100, Amount: 2}}, updated: time.UnixMilli(1659792392640), previousSequenceID: 10, sequenceID: 11}
		err := ex.applyOrderBookPush(t.Context(), nil, channelOrderBooksRPI, mainPair, []asset.Item{asset.Spot}, update, false)
		require.ErrorIs(t, err, errOrderbookSourceChanged, "the RPI update must report the handover")
		_, err = ex.Websocket.Orderbook.GetOrderbook(mainPair, asset.Margin)
		assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the margin book should miss the RPI update")
		assert.True(t, ex.orderBookStates.records[mainPair.String()][asset.Margin].missed, "the margin book should be recorded as missing the RPI update")
	})

	t.Run("a recovery returns the errors relaying the books the update changed", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		pair := currency.NewPairWithDelimiter("RELAY", "USDT", currency.DashDelimiter)
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		for _, a := range []asset.Item{asset.Spot, asset.Margin} {
			sub := &subscription.Subscription{Asset: a, Pairs: currency.Pairs{pair}, Channel: subscription.OrderbookChannel, QualifiedChannel: `{"channel":"books","instId":"RELAY-USDT"}`}
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
			require.NoError(t, conn.Subscriptions().Add(sub), "the connection must hold the subscription")
			require.NoError(t, ex.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
				Exchange:          ex.Name,
				Pair:              pair,
				Asset:             a,
				LastUpdateID:      10,
				LastUpdated:       time.UnixMilli(1659792392540),
				Bids:              orderbook.Levels{{Price: 100, Amount: 1}},
				Asks:              orderbook.Levels{{Price: 101, Amount: 1}},
				ValidateOrderbook: a == asset.Margin, // the zero-priced bid applies to spot, then fails margin's validation
			}), "LoadSnapshot must not error")
		}
		ex.orderBookStates.load(pair.String(), channelOrderBooks, `{"channel":"books","instId":"RELAY-USDT"}`, false)
		ex.orderBookStates.loadBooks(pair.String(), channelOrderBooks, time.UnixMilli(1659792392540), []asset.Item{asset.Spot, asset.Margin}, nil)
		for len(ex.Websocket.DataHandler.C) < cap(ex.Websocket.DataHandler.C) {
			require.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), struct{}{}), "DataHandler must accept the saturation payload")
		}
		update := &orderBookPush{bids: orderbook.Levels{{Price: 0, Amount: 1}}, updated: time.UnixMilli(1659792392640), previousSequenceID: 10, sequenceID: 11}
		err := ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, pair, []asset.Item{asset.Spot, asset.Margin}, update, false)
		require.ErrorContains(t, err, "channel buffer is full", "the spot relay failure must be returned beside the recovery")
		assert.NotErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the invalid margin book should be left to the recovery")
		assert.Eventually(t, func() bool { return len(conn.Requests()) == 2 }, time.Second, 10*time.Millisecond, "the invalid book should be recovered")
	})

	for _, tc := range []struct {
		name   string
		assets []asset.Item
	}{
		{name: "a gap while its subscription is still resubscribing is recovered by the next push once it is subscribed", assets: []asset.Item{asset.Spot}},
		{name: "a gap while one of the subscriptions sharing its argument is still resubscribing is recovered by the next push once it is subscribed", assets: []asset.Item{asset.Spot, asset.Margin}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := new(Exchange)
			require.NoError(t, testexch.Setup(ex), "Setup must not error")
			ex.Name = t.Name()
			conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
			require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
			var subs subscription.List
			for _, a := range tc.assets {
				sub := &subscription.Subscription{Asset: a, Pairs: currency.Pairs{mainPair}, Channel: subscription.OrderbookChannel, QualifiedChannel: `{"channel":"books","instId":"BTC-USDT"}`}
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
				require.NoError(t, conn.Subscriptions().Add(sub), "the connection must hold the subscription")
				subs = append(subs, sub)
			}
			require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, tc.assets, push, true), "the snapshot must load")
			boundedSynctest(t, func(t *testing.T) { //nolint:thelper // A test the helper runs, not a helper
				// As a recovery's repeated subscribe leaves it until the acknowledgement is tracked
				require.NoError(t, subs[0].SetState(subscription.ResubscribingState), "SetState must not error")
				gap := &orderBookPush{updated: time.UnixMilli(1659792392640), previousSequenceID: 12, sequenceID: 13}
				require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, tc.assets, gap, false), "a gap must not error")
				synctest.Wait()
				assert.Empty(t, conn.Requests(), "no recovery should start while a subscription is resubscribing")
				require.NoError(t, subs[0].SetState(subscription.SubscribedState), "SetState must not error")
				next := &orderBookPush{updated: time.UnixMilli(1659792392740), previousSequenceID: 13, sequenceID: 14}
				require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, tc.assets, next, false), "the next push must not error")
				time.Sleep(websocketResponseMaxLimit + time.Second)
				synctest.Wait()
				assert.Len(t, conn.Requests(), 2, "the next push should recover the book once its subscriptions are subscribed")
				for _, s := range subs {
					assert.Equalf(t, subscription.SubscribedState, s.State(), "the %s subscription should be subscribed", s.Asset)
				}
			})
		})
	}

	t.Run("a failed resubscription is logged", func(t *testing.T) {
		// Not parallel: the log hook and log config are process-wide, and cleanup returns both to the package defaults
		var mu sync.Mutex
		var logged []string
		require.NoError(t, gctlog.SetGlobalLogConfig(gctlog.GenDefaultSettings()), "SetGlobalLogConfig must not error")
		gctlog.SetCustomLogHook(func(_, _ string, a ...any) bool {
			mu.Lock()
			logged = append(logged, fmt.Sprint(a...))
			mu.Unlock()
			return true
		})
		t.Cleanup(func() {
			gctlog.SetCustomLogHook(nil)
			assert.NoError(t, gctlog.SetGlobalLogConfig(&gctlog.Config{}), "SetGlobalLogConfig should not error")
		})
		refused := func(operation string) string {
			return errSubscriptionNotAcknowledged.Error() + ": " + operation + " "
		}
		for _, tc := range []struct {
			name        string
			keyed       bool
			reply       func(*WebsocketSubscriptionRequest) ([][]byte, error)
			expLogged   []string
			expRequests int
		}{
			{name: "a subscribe OKX refuses once it acknowledged the unsubscribe", keyed: true, reply: func(req *WebsocketSubscriptionRequest) ([][]byte, error) {
				if req.Operation == operationSubscribe {
					return rejectArguments(0)(req)
				}
				return acknowledgeArguments(req)
			}, expLogged: []string{refused(operationSubscribe)}, expRequests: 2},
			{name: "a repeated subscribe OKX refuses once it refused the unsubscribe", keyed: true, reply: rejectArguments(0), expLogged: []string{refused(operationUnsubscribe), refused(operationSubscribe)}, expRequests: 2},
		} {
			t.Run(tc.name, func(t *testing.T) {
				// Not parallel: the log hook records every test's logs, so the cases are told apart by their subscriptions' keys
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				ex.Name = t.Name()
				conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore(), reply: tc.reply}
				require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
				sub := &subscription.Subscription{Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, Channel: subscription.OrderbookChannel, QualifiedChannel: `{"channel":"books","instId":"BTC-USDT"}`}
				if tc.keyed {
					sub.Key = t.Name()
				}
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
				require.NoError(t, conn.Subscriptions().Add(sub), "Connection subscription tracking must not error")
				require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, push, true), "the snapshot must load")
				gap := &orderBookPush{updated: time.UnixMilli(1659792392640), previousSequenceID: 12, sequenceID: 13}
				require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, gap, false), "a sequence gap must start recovery")
				assert.Eventually(t, func() bool {
					mu.Lock()
					defer mu.Unlock()
					return slices.ContainsFunc(logged, func(s string) bool {
						if !strings.Contains(s, "Failed to resubscribe") || (tc.keyed && !strings.Contains(s, t.Name())) {
							return false
						}
						for _, exp := range tc.expLogged {
							if !strings.Contains(s, exp) {
								return false
							}
						}
						return true
					})
				}, time.Second, 10*time.Millisecond, "the failed resubscription should be logged with each error")
				assert.Len(t, conn.Requests(), tc.expRequests, "the failed resubscription should send the expected requests")
			})
		}
	})
}

func TestWebsocketProcessSnapshotOrderBook(t *testing.T) {
	t.Parallel()
	push := &orderBookPush{
		bids:       orderbook.Levels{{Price: 100.5, Amount: 1.25, OrderCount: 1}},
		asks:       orderbook.Levels{{Price: 100.6, Amount: 0.75, OrderCount: 1}},
		updated:    time.UnixMilli(1659792392540),
		sequenceID: 42,
	}
	exp := &orderbook.Book{
		LastUpdateID: 42,
		LastUpdated:  time.UnixMilli(1659792392540),
		Bids:         orderbook.Levels{{Price: 100.5, Amount: 1.25, OrderCount: 1}},
		Asks:         orderbook.Levels{{Price: 100.6, Amount: 0.75, OrderCount: 1}},
	}

	t.Run("loads the snapshot with its sequence ID", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "Test instance Setup must not error")
		pair := currency.NewPairWithDelimiter("SNAP", "USDT", "-")
		dispatchErr, err := tracked.wsProcessSnapshotOrderBook(t.Context(), channelOrderBooks, push, pair, []asset.Item{asset.Spot})
		require.NoError(t, err, "wsProcessSnapshotOrderBook must load the snapshot")
		require.NoError(t, dispatchErr, "wsProcessSnapshotOrderBook must relay the book")
		assert.Equal(t, exp, bookTop(t, tracked, pair, asset.Spot, 1), "the snapshot should load with its sequence ID")
		assert.Equal(t, map[string]map[asset.Item]orderBookRecord{"SNAP-USDT": {asset.Spot: {channel: channelOrderBooks, push: 1, updated: push.updated}}}, tracked.orderBookStates.records, "the book should be recorded as loaded from the snapshot's channel and push, and relayed")
	})

	t.Run("a full relay still loads every asset", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "Test instance Setup must not error")
		tracked.Name = t.Name()
		pair := currency.NewPairWithDelimiter("HALF", "USDT", "-")
		for len(tracked.Websocket.DataHandler.C) < cap(tracked.Websocket.DataHandler.C) {
			require.NoError(t, tracked.Websocket.DataHandler.Send(t.Context(), struct{}{}), "DataHandler must accept the saturation payload")
		}
		dispatchErr, err := tracked.wsProcessSnapshotOrderBook(t.Context(), channelOrderBooks, push, pair, []asset.Item{asset.Spot, asset.Margin})
		require.NoError(t, err, "wsProcessSnapshotOrderBook must not report books which loaded as unloaded")
		require.ErrorContains(t, dispatchErr, "channel buffer is full", "wsProcessSnapshotOrderBook must report the relay failure")
		for _, a := range []asset.Item{asset.Spot, asset.Margin} {
			assert.Equalf(t, exp, bookTop(t, tracked, pair, a, 1), "the %s snapshot should load despite the relay failure", a)
		}
		exp := map[string]map[asset.Item]orderBookRecord{"HALF-USDT": {asset.Spot: {channel: channelOrderBooks, push: 1, updated: push.updated, unrelayed: true}, asset.Margin: {channel: channelOrderBooks, push: 1, updated: push.updated, unrelayed: true}}}
		assert.Equal(t, exp, tracked.orderBookStates.records, "each book should be recorded as unrelayed")
	})

	t.Run("a snapshot which does not load leaves every book as it was", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name     string
			snapshot *orderBookPush
			expErr   error
		}{
			{name: "levels which do not validate", snapshot: &orderBookPush{bids: orderbook.Levels{{Price: 0, Amount: 1}}, asks: push.asks, updated: time.UnixMilli(1659792392640), sequenceID: 43}, expErr: orderbook.ErrPriceZero},
			{name: "no time", snapshot: &orderBookPush{bids: push.bids, asks: push.asks, sequenceID: 43}, expErr: orderbook.ErrLastUpdatedNotSet},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				tracked := new(Exchange)
				require.NoError(t, testexch.Setup(tracked), "Test instance Setup must not error")
				tracked.Name = t.Name()
				tracked.ValidateOrderbook = true
				pair := currency.NewPairWithDelimiter("KEEP", "USDT", "-")
				assets := []asset.Item{asset.Spot, asset.Margin}
				dispatchErr, err := tracked.wsProcessSnapshotOrderBook(t.Context(), channelOrderBooks, push, pair, assets)
				require.NoError(t, err, "the first snapshot must load")
				require.NoError(t, dispatchErr, "the first snapshot must be relayed")
				relayed(tracked)
				dispatchErr, err = tracked.wsProcessSnapshotOrderBook(t.Context(), channelOrderBooks, tc.snapshot, pair, assets)
				require.ErrorIs(t, err, tc.expErr, "wsProcessSnapshotOrderBook must report the snapshot which does not load")
				assert.NoError(t, dispatchErr, "nothing should be relayed")
				for _, a := range assets {
					assert.Equalf(t, exp, bookTop(t, tracked, pair, a, 1), "the %s book should keep the first snapshot", a)
				}
				assert.Empty(t, relayed(tracked), "no book should be relayed")
				assert.Equal(t, map[string]map[asset.Item]orderBookRecord{"KEEP-USDT": {asset.Spot: {channel: channelOrderBooks, push: 1, updated: push.updated}, asset.Margin: {channel: channelOrderBooks, push: 1, updated: push.updated}}}, tracked.orderBookStates.records, "the books should keep the first snapshot's record")
			})
		}
	})

	t.Run("a snapshot pushed before a valid book's latest push of its channel leaves that book as it is", func(t *testing.T) {
		t.Parallel()
		first := &orderBookPush{bids: orderbook.Levels{{Price: 99, Amount: 2}}, asks: orderbook.Levels{{Price: 101, Amount: 3}}, updated: time.UnixMilli(1659792392640), sequenceID: 43}
		for _, tc := range []struct {
			name         string
			firstChannel string
			firstUpdated time.Time
			firstID      int64
			rest         bool
			invalid      bool
			forget       bool
			expKept      bool
		}{
			{name: "a book holding the channel's later push", expKept: true},
			{name: "a book holding the channel's later push at a lower sequence ID, as after a reset", firstID: 4, expKept: true},
			{name: "a book holding the channel's push of the same time", firstUpdated: push.updated},
			{name: "a book holding the channel's earlier push", firstUpdated: push.updated.Add(-time.Second)},
			{name: "a book holding another channel's later push", firstChannel: channelOrderBooks5},
			{name: "a book holding a copied REST snapshot of a later push time", rest: true},
			{name: "an invalid book holding the channel's later push", invalid: true},
			{name: "a book whose records were forgotten", forget: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				tracked := new(Exchange)
				require.NoError(t, testexch.Setup(tracked), "Test instance Setup must not error")
				tracked.Name = t.Name()
				pair := currency.NewPairWithDelimiter("LATE", "USDT", "-")
				channel, held := channelOrderBooks, *first
				if tc.firstChannel != "" {
					channel = tc.firstChannel
				}
				if !tc.firstUpdated.IsZero() {
					held.updated = tc.firstUpdated
				}
				if tc.firstID != 0 {
					held.sequenceID = tc.firstID
				}
				_, err := tracked.wsProcessSnapshotOrderBook(t.Context(), channel, &held, pair, []asset.Item{asset.Spot})
				require.NoError(t, err, "the first snapshot must load the spot book")
				switch {
				case tc.rest:
					record := tracked.orderBookStates.records["LATE-USDT"][asset.Spot]
					record.rest = true
					tracked.orderBookStates.records["LATE-USDT"][asset.Spot] = record
				case tc.invalid:
					require.NoError(t, tracked.Websocket.Orderbook.InvalidateOrderbook(pair, asset.Spot), "InvalidateOrderbook must not error")
				case tc.forget:
					tracked.orderBookStates.records = nil
				}
				before := tracked.orderBookStates.records["LATE-USDT"][asset.Spot]
				relayed(tracked)
				dispatchErr, err := tracked.wsProcessSnapshotOrderBook(t.Context(), channelOrderBooks, push, pair, []asset.Item{asset.Spot, asset.Margin})
				require.NoError(t, err, "wsProcessSnapshotOrderBook must not error")
				require.NoError(t, dispatchErr, "wsProcessSnapshotOrderBook must relay the books it loads")
				loadedRecord := orderBookRecord{channel: channelOrderBooks, push: 2, updated: push.updated}
				assert.Equal(t, exp, bookTop(t, tracked, pair, asset.Margin, 1), "the margin book with none before should load")
				assert.Equal(t, loadedRecord, tracked.orderBookStates.records["LATE-USDT"][asset.Margin], "the margin book should be recorded as loaded from the snapshot")
				if tc.expKept {
					assert.Equal(t, &orderbook.Book{LastUpdateID: held.sequenceID, LastUpdated: held.updated, Bids: held.bids, Asks: held.asks}, bookTop(t, tracked, pair, asset.Spot, 1), "the spot book should keep the later push")
					assert.Equal(t, before, tracked.orderBookStates.records["LATE-USDT"][asset.Spot], "the spot book should keep its record")
					assert.Len(t, relayed(tracked), 1, "the margin book alone should be relayed")
					return
				}
				assert.Equal(t, exp, bookTop(t, tracked, pair, asset.Spot, 1), "the spot book should load the snapshot")
				assert.Equal(t, loadedRecord, tracked.orderBookStates.records["LATE-USDT"][asset.Spot], "the spot book should be recorded as loaded from the snapshot")
				assert.Len(t, relayed(tracked), 2, "both books should be relayed")
			})
		}
	})

	t.Run("a snapshot failing its checksum invalidates the book", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "Test instance Setup must not error")
		tracked.Name = t.Name()
		tracked.ValidateOrderbook = true
		bids, asks := orderbook.Levels{{Price: -2.5, StrPrice: "-2.50", Amount: 3, StrAmount: "3"}}, orderbook.Levels{{Price: 0, StrPrice: "0", Amount: 1, StrAmount: "1"}}
		dispatchErr, err := tracked.wsProcessSnapshotOrderBook(t.Context(), channelSpreadOrderBooksTBT, &orderBookPush{bids: bids, asks: asks, updated: time.UnixMilli(1700000000000), sequenceID: 1, checksum: crc32.ChecksumIEEE([]byte("-2.50:3:0:1"))}, spreadPair, []asset.Item{asset.Spread})
		require.NoError(t, err, "a snapshot matching its checksum must load")
		require.NoError(t, dispatchErr, "a snapshot matching its checksum must be relayed")
		dispatchErr, err = tracked.wsProcessSnapshotOrderBook(t.Context(), channelSpreadOrderBooksTBT, &orderBookPush{bids: bids, asks: asks, updated: time.UnixMilli(1700000001000), sequenceID: 2, checksum: crc32.ChecksumIEEE([]byte("-2.5:3:0:1"))}, spreadPair, []asset.Item{asset.Spread})
		require.ErrorIs(t, err, errOrderbookChecksumMismatch, "a snapshot failing its checksum must be refused")
		require.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "a snapshot failing its checksum must report the book invalid, which starts recovery")
		assert.NoError(t, dispatchErr, "a snapshot failing its checksum should relay nothing")
		_, err = tracked.Websocket.Orderbook.GetOrderbook(spreadPair, asset.Spread)
		assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the book the refused snapshot was to replace should be invalidated")
	})
}

func TestWebsocketProcessUpdateOrderBook(t *testing.T) {
	t.Parallel()

	snapshotTime, pushTime := time.UnixMilli(1659792392540), time.UnixMilli(1659792392640)
	updateBids, updateAsks := orderbook.Levels{{Price: 100.5, Amount: 9}}, orderbook.Levels{{Price: 100.6, Amount: 9}}
	unchanged := &orderbook.Book{LastUpdateID: 10, LastUpdated: snapshotTime, Bids: orderbook.Levels{{Price: 100.5, Amount: 1.25}}, Asks: orderbook.Levels{{Price: 100.6, Amount: 0.75}}}
	testCases := []struct {
		name               string
		instrument         string
		previousSequenceID int64
		sequenceID         int64
		bids, asks         orderbook.Levels
		exp                *orderbook.Book
		expPublished       int
		expectedError      error
		multipleAssets     bool
	}{
		{name: "contiguous update", instrument: "CONT", previousSequenceID: 10, sequenceID: 11, bids: updateBids, asks: updateAsks, exp: &orderbook.Book{LastUpdateID: 11, LastUpdated: pushTime, Bids: updateBids, Asks: updateAsks}, expPublished: 1},
		{name: "documented sequence reset", instrument: "RESET", previousSequenceID: 10, sequenceID: 3, bids: updateBids, asks: updateAsks, exp: &orderbook.Book{LastUpdateID: 3, LastUpdated: pushTime, Bids: updateBids, Asks: updateAsks}, expPublished: 1},
		{name: "stale update", instrument: "STALE", previousSequenceID: 9, sequenceID: 10, bids: updateBids, asks: updateAsks, exp: unchanged},
		{name: "keep-alive", instrument: "KEEPALIVE", previousSequenceID: 10, sequenceID: 10, exp: unchanged},
		{name: "sequence gap invalidates mapped assets", instrument: "GAP", previousSequenceID: 9, sequenceID: 11, bids: updateBids, asks: updateAsks, expectedError: errInvalidOrderbookSequence, multipleAssets: true},
	}
	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tracked := new(Exchange)
			require.NoError(t, testexch.Setup(tracked), "Test instance Setup must not error")
			pair := currency.NewPairWithDelimiter(tc.instrument, "USDT", "-")
			assets := []asset.Item{asset.Spot}
			if tc.multipleAssets {
				assets = append(assets, asset.Margin)
			}
			for _, a := range assets {
				require.NoError(t, tracked.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
					Exchange:     tracked.Name,
					Pair:         pair,
					Asset:        a,
					LastUpdateID: 10,
					LastUpdated:  snapshotTime,
					Bids:         orderbook.Levels{{Price: 100.5, Amount: 1.25}},
					Asks:         orderbook.Levels{{Price: 100.6, Amount: 0.75}},
				}), "LoadSnapshot must not error")
			}
			tracked.orderBookStates.loadBooks(pair.String(), channelOrderBooks, snapshotTime, assets, nil)
			loaded := map[string]map[asset.Item]orderBookRecord{pair.String(): {}}
			for _, a := range assets {
				loaded[pair.String()][a] = orderBookRecord{channel: channelOrderBooks, push: 1, updated: snapshotTime}
			}
			relayed(tracked)
			dispatchErr, err := tracked.wsProcessUpdateOrderBook(t.Context(), channelOrderBooks, &orderBookPush{
				bids:               tc.bids,
				asks:               tc.asks,
				updated:            pushTime,
				previousSequenceID: tc.previousSequenceID,
				sequenceID:         tc.sequenceID,
			}, pair, assets)
			require.NoError(t, dispatchErr, "wsProcessUpdateOrderBook must relay every book it updates")
			assert.Len(t, relayed(tracked), tc.expPublished, "wsProcessUpdateOrderBook should publish only an applied update")
			if tc.expectedError != nil {
				require.ErrorIs(t, err, tc.expectedError, "wsProcessUpdateOrderBook must return the expected error")
				for _, a := range assets {
					_, err = tracked.Websocket.Orderbook.GetOrderbook(pair, a)
					require.ErrorIsf(t, err, orderbook.ErrOrderbookInvalid, "The %s orderbook must be invalidated", a)
				}
				assert.Equal(t, loaded, tracked.orderBookStates.records, "an update which does not apply should record no book")
				assert.Empty(t, tracked.orderBookStates.chains, "an update which does not apply should record no push")
				return
			}
			require.NoError(t, err, "wsProcessUpdateOrderBook must not error")
			assert.Equal(t, tc.exp, bookTop(t, tracked, pair, asset.Spot, 5), "the book should hold the update only when it applies")
			expRecords := loaded
			var expChains map[string]orderBookChain
			if tc.expPublished != 0 {
				expRecords = map[string]map[asset.Item]orderBookRecord{pair.String(): {asset.Spot: {channel: channelOrderBooks, push: 2, updated: pushTime}}}
				expChains = map[string]orderBookChain{pair.String(): {pushed: pushTime, next: map[int64]int64{tc.previousSequenceID: tc.sequenceID}, previous: map[int64]int64{tc.sequenceID: tc.previousSequenceID}}}
			}
			assert.Equal(t, expRecords, tracked.orderBookStates.records, "the book should be recorded as relayed only when the update applies")
			assert.Equal(t, expChains, tracked.orderBookStates.chains, "the update should be recorded at its push time only when it applies")
		})
	}

	t.Run("records the push for the books it updates alone", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "Test instance Setup must not error")
		tracked.Name = t.Name()
		pair := currency.NewPairWithDelimiter("HELD", "USDT", "-")
		for a, lastUpdateID := range map[asset.Item]int64{asset.Spot: 11, asset.Margin: 10} {
			require.NoError(t, tracked.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
				Exchange:     tracked.Name,
				Pair:         pair,
				Asset:        a,
				LastUpdateID: lastUpdateID,
				LastUpdated:  snapshotTime,
				Bids:         orderbook.Levels{{Price: 100.5, Amount: 1.25}},
				Asks:         orderbook.Levels{{Price: 100.6, Amount: 0.75}},
			}), "LoadSnapshot must not error")
		}
		tracked.orderBookStates.loadBooks(pair.String(), channelOrderBooks, snapshotTime, []asset.Item{asset.Spot, asset.Margin}, nil)
		dispatchErr, err := tracked.wsProcessUpdateOrderBook(t.Context(), channelOrderBooks, &orderBookPush{bids: updateBids, updated: pushTime, previousSequenceID: 10, sequenceID: 11}, pair, []asset.Item{asset.Spot, asset.Margin})
		require.NoError(t, err, "wsProcessUpdateOrderBook must not error")
		require.NoError(t, dispatchErr, "wsProcessUpdateOrderBook must relay the book it updates")
		assert.Equal(t, map[string]map[asset.Item]orderBookRecord{pair.String(): {asset.Spot: {channel: channelOrderBooks, push: 1, updated: snapshotTime}, asset.Margin: {channel: channelOrderBooks, push: 2, updated: pushTime}}}, tracked.orderBookStates.records, "the margin book the update changed should be recorded, and not the spot book already holding it")
		assert.Equal(t, map[string]orderBookChain{pair.String(): {pushed: pushTime, next: map[int64]int64{10: 11}, previous: map[int64]int64{11: 10}}}, tracked.orderBookStates.chains, "the update should be recorded at its push time")
	})

	t.Run("a gap on any mapped book changes none", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "Test instance Setup must not error")
		tracked.Name = t.Name()
		pair := currency.NewPairWithDelimiter("SEQ", "USDT", "-")
		for a, lastUpdateID := range map[asset.Item]int64{asset.Spot: 10, asset.Margin: 9} {
			require.NoError(t, tracked.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
				Exchange:     tracked.Name,
				Pair:         pair,
				Asset:        a,
				LastUpdateID: lastUpdateID,
				LastUpdated:  snapshotTime,
				Bids:         orderbook.Levels{{Price: 100.5, Amount: 1.25}},
				Asks:         orderbook.Levels{{Price: 100.6, Amount: 0.75}},
			}), "LoadSnapshot must not error")
		}
		tracked.orderBookStates.loadBooks(pair.String(), channelOrderBooks, snapshotTime, []asset.Item{asset.Spot, asset.Margin}, nil)
		relayed(tracked)
		dispatchErr, err := tracked.wsProcessUpdateOrderBook(t.Context(), channelOrderBooks, &orderBookPush{bids: updateBids, updated: pushTime, previousSequenceID: 10, sequenceID: 11}, pair, []asset.Item{asset.Spot, asset.Margin})
		require.ErrorIs(t, err, errInvalidOrderbookSequence, "the margin gap must be reported")
		assert.NoError(t, dispatchErr, "no book should be relayed when a mapped book has a gap")
		assert.Empty(t, relayed(tracked), "no book should be published when a mapped book has a gap")
		for _, a := range []asset.Item{asset.Spot, asset.Margin} {
			_, err = tracked.Websocket.Orderbook.GetOrderbook(pair, a)
			assert.ErrorIsf(t, err, orderbook.ErrOrderbookInvalid, "the %s orderbook should be invalidated", a)
		}
	})

	t.Run("an invalid update keeps the dispatch errors before it", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "Test instance Setup must not error")
		tracked.Name = t.Name()
		pair := currency.NewPairWithDelimiter("UPD", "USDT", "-")
		for _, a := range []asset.Item{asset.Spot, asset.Margin} {
			require.NoError(t, tracked.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
				Exchange:          tracked.Name,
				Pair:              pair,
				Asset:             a,
				LastUpdateID:      10,
				LastUpdated:       snapshotTime,
				Bids:              orderbook.Levels{{Price: 100.5, Amount: 1.25}},
				Asks:              orderbook.Levels{{Price: 100.6, Amount: 0.75}},
				ValidateOrderbook: a == asset.Margin, // the zero-priced bid applies to spot, then fails margin's validation
			}), "LoadSnapshot must not error")
		}
		for len(tracked.Websocket.DataHandler.C) < cap(tracked.Websocket.DataHandler.C) {
			require.NoError(t, tracked.Websocket.DataHandler.Send(t.Context(), struct{}{}), "DataHandler must accept the saturation payload")
		}
		tracked.orderBookStates.loadBooks(pair.String(), channelOrderBooks, snapshotTime, []asset.Item{asset.Spot, asset.Margin}, nil)
		dispatchErr, err := tracked.wsProcessUpdateOrderBook(t.Context(), channelOrderBooks, &orderBookPush{bids: orderbook.Levels{{Price: 0, Amount: 1}}, updated: pushTime, previousSequenceID: 10, sequenceID: 11}, pair, []asset.Item{asset.Spot, asset.Margin})
		require.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the invalid margin book must be reported")
		assert.NotContains(t, err.Error(), "channel buffer is full", "the spot dispatch failure should be reported apart from the invalid book")
		assert.ErrorContains(t, dispatchErr, "channel buffer is full", "the spot dispatch failure should be reported")
		assert.Equal(t, map[string]map[asset.Item]orderBookRecord{pair.String(): {asset.Spot: {channel: channelOrderBooks, push: 1, updated: snapshotTime}, asset.Margin: {channel: channelOrderBooks, push: 1, updated: snapshotTime}}}, tracked.orderBookStates.records, "an update which invalidates the books should record no book")
		assert.Empty(t, tracked.orderBookStates.chains, "an update which invalidates the books should record no push")
		for _, a := range []asset.Item{asset.Spot, asset.Margin} {
			_, err = tracked.Websocket.Orderbook.GetOrderbook(pair, a)
			assert.ErrorIsf(t, err, orderbook.ErrOrderbookInvalid, "the %s orderbook should be invalidated", a)
		}
	})

	t.Run("a mapped asset with no book", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name       string
			books      map[asset.Item]bool
			expErr     error
			expPending bool
		}{
			{name: "is skipped while the loaded book takes the update, as an asset enabled since the snapshot is, and awaits a snapshot", books: map[asset.Item]bool{asset.Spot: true}, expErr: orderbook.ErrDepthNotFound, expPending: true},
			{name: "is skipped before the loaded book takes the update, and awaits a snapshot", books: map[asset.Item]bool{asset.Margin: true}, expErr: orderbook.ErrDepthNotFound, expPending: true},
			{name: "awaits the snapshot recovering an invalid book, which loads both", books: map[asset.Item]bool{asset.Spot: false}, expErr: orderbook.ErrOrderbookInvalid, expPending: true},
			{name: "awaits the snapshot recovering an invalid book after it", books: map[asset.Item]bool{asset.Margin: false}, expErr: orderbook.ErrOrderbookInvalid, expPending: true},
			{name: "is reported when no asset has a book", expErr: orderbook.ErrDepthNotFound},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				tracked := new(Exchange)
				require.NoError(t, testexch.Setup(tracked), "Test instance Setup must not error")
				tracked.Name = t.Name()
				pair := currency.NewPairWithDelimiter("PART", "USDT", "-")
				assets := []asset.Item{asset.Spot, asset.Margin}
				for a, valid := range tc.books {
					require.NoErrorf(t, tracked.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
						Exchange:     tracked.Name,
						Pair:         pair,
						Asset:        a,
						LastUpdateID: 20,
						LastUpdated:  snapshotTime,
						Bids:         orderbook.Levels{{Price: 100.5, Amount: 1.25}},
						Asks:         orderbook.Levels{{Price: 100.6, Amount: 0.75}},
					}), "LoadSnapshot must not error for %s", a)
					tracked.orderBookStates.loadBooks(pair.String(), channelOrderBooks, snapshotTime, []asset.Item{a}, nil)
					if !valid {
						require.NoErrorf(t, tracked.Websocket.Orderbook.InvalidateOrderbook(pair, a), "InvalidateOrderbook must not error for %s", a)
					}
				}
				relayed(tracked)
				dispatchErr, err := tracked.wsProcessUpdateOrderBook(t.Context(), channelOrderBooks, &orderBookPush{
					bids:               updateBids,
					asks:               updateAsks,
					updated:            pushTime,
					previousSequenceID: 20,
					sequenceID:         21,
				}, pair, assets)
				require.NoError(t, dispatchErr, "wsProcessUpdateOrderBook must relay every book it updates")
				for _, a := range assets {
					valid, ok := tc.books[a]
					_, bookErr := tracked.Websocket.Orderbook.GetOrderbook(pair, a)
					switch {
					case !ok:
						assert.ErrorIsf(t, bookErr, orderbook.ErrDepthNotFound, "the %s book should stay missing", a)
					case !valid:
						assert.ErrorIsf(t, bookErr, orderbook.ErrOrderbookInvalid, "the %s book should stay invalid", a)
					default:
						assert.Equalf(t, &orderbook.Book{LastUpdateID: 21, LastUpdated: pushTime, Bids: updateBids, Asks: updateAsks}, bookTop(t, tracked, pair, a, 5), "the %s book should take the update", a)
					}
				}
				require.ErrorIs(t, err, tc.expErr, "wsProcessUpdateOrderBook must return the expected error")
				if tc.expPending {
					assert.ErrorIs(t, err, errOrderbookSnapshotPending, "wsProcessUpdateOrderBook should await the snapshot loading the book")
				} else {
					assert.NotErrorIs(t, err, errOrderbookSnapshotPending, "wsProcessUpdateOrderBook should report the missing books rather than await a snapshot")
					assert.NotImplements(t, (*interface{ Unwrap() []error })(nil), err, "wsProcessUpdateOrderBook should report the missing depth alone, not a failure to invalidate it")
					assert.ErrorContains(t, err, asset.Spot.String()+"."+pair.String(), "wsProcessUpdateOrderBook should report the first asset without a book")
				}
				if !slices.Contains(slices.Collect(maps.Values(tc.books)), true) {
					assert.Empty(t, relayed(tracked), "no book should be published")
					return
				}
				assert.Len(t, relayed(tracked), 1, "the loaded book alone should be published")
				for a := range tc.books {
					assert.Equalf(t, map[string]map[asset.Item]orderBookRecord{pair.String(): {a: {channel: channelOrderBooks, push: 2, updated: pushTime}}}, tracked.orderBookStates.records, "the %s book alone should be recorded as updated", a)
				}
			})
		}
	})

	t.Run("an asset which cannot have a book is reported rather than hidden by an invalid book's wait", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name  string
			valid bool
		}{
			{name: "beside an invalid book"},
			{name: "beside a loaded book, which is invalidated", valid: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				tracked := new(Exchange)
				require.NoError(t, testexch.Setup(tracked), "Test instance Setup must not error")
				tracked.Name = t.Name()
				pair := currency.NewPairWithDelimiter("NOBOOK", "USDT", "-")
				require.NoError(t, tracked.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
					Exchange:     tracked.Name,
					Pair:         pair,
					Asset:        asset.Spot,
					LastUpdateID: 20,
					LastUpdated:  snapshotTime,
					Bids:         orderbook.Levels{{Price: 100.5, Amount: 1.25}},
					Asks:         orderbook.Levels{{Price: 100.6, Amount: 0.75}},
				}), "LoadSnapshot must not error")
				if !tc.valid {
					require.NoError(t, tracked.Websocket.Orderbook.InvalidateOrderbook(pair, asset.Spot), "InvalidateOrderbook must not error")
				}
				dispatchErr, err := tracked.wsProcessUpdateOrderBook(t.Context(), channelOrderBooks, &orderBookPush{updated: pushTime, previousSequenceID: 20, sequenceID: 21}, pair, []asset.Item{asset.Spot, asset.Empty})
				require.ErrorIs(t, err, asset.ErrInvalidAsset, "wsProcessUpdateOrderBook must report the asset which cannot have a book")
				assert.NotErrorIs(t, err, errOrderbookSnapshotPending, "wsProcessUpdateOrderBook should not await a snapshot for an asset which cannot have a book")
				assert.NoError(t, dispatchErr, "no book should be relayed")
				_, err = tracked.Websocket.Orderbook.GetOrderbook(pair, asset.Spot)
				assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the spot book should be left invalid")
			})
		}
	})

	t.Run("an asset enabled since the snapshot takes the updates after its subscription's refresh", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "Test instance Setup must not error")
		tracked.Name = t.Name()
		pair := currency.NewPairWithDelimiter("ENABLED", "USDT", "-")
		require.NoError(t, tracked.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
			Exchange:     tracked.Name,
			Pair:         pair,
			Asset:        asset.Spot,
			LastUpdateID: 20,
			LastUpdated:  snapshotTime,
			Bids:         orderbook.Levels{{Price: 100.5, Amount: 1.25}},
			Asks:         orderbook.Levels{{Price: 100.6, Amount: 0.75}},
		}), "LoadSnapshot must not error")
		tracked.orderBookStates.loadBooks(pair.String(), channelOrderBooks, snapshotTime, []asset.Item{asset.Spot}, nil)
		assets := []asset.Item{asset.Spot, asset.Margin}
		dispatchErr, err := tracked.wsProcessUpdateOrderBook(t.Context(), channelOrderBooks, &orderBookPush{bids: updateBids, updated: pushTime, previousSequenceID: 20, sequenceID: 21}, pair, assets)
		require.ErrorIs(t, err, errOrderbookSnapshotPending, "the update must apply to the spot book while the margin book awaits a snapshot")
		require.ErrorIs(t, err, orderbook.ErrDepthNotFound, "the update must report the missing margin book as awaited")
		require.NoError(t, dispatchErr, "the spot book must relay")
		require.NoError(t, tracked.refreshEquivalentOrderbookSnapshot(t.Context(), &subscription.Subscription{Asset: asset.Margin, Channel: channelOrderBooks, QualifiedChannel: `{"channel":"books","instId":"ENABLED-USDT"}`}), "refreshEquivalentOrderbookSnapshot must not error")
		later := pushTime.Add(100 * time.Millisecond)
		dispatchErr, err = tracked.wsProcessUpdateOrderBook(t.Context(), channelOrderBooks, &orderBookPush{asks: updateAsks, updated: later, previousSequenceID: 21, sequenceID: 22}, pair, assets)
		require.NoError(t, err, "the next update must apply to the spot book and the margin book refreshed from it")
		require.NoError(t, dispatchErr, "both books must relay")
		for _, a := range assets {
			assert.Equalf(t, &orderbook.Book{LastUpdateID: 22, LastUpdated: later, Bids: updateBids, Asks: updateAsks}, bookTop(t, tracked, pair, a, 5), "the %s book should hold both updates", a)
		}
	})

	t.Run("invalid book awaits replacement snapshot", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name       string
			assets     []asset.Item
			valid      asset.Item
			missed     asset.Item
			unrecorded asset.Item
			expPending bool
		}{
			{name: "an invalid book", assets: []asset.Item{asset.Spot}, expPending: true},
			{name: "invalid books", assets: []asset.Item{asset.Spot, asset.Margin}, expPending: true},
			{name: "an invalid book beside one the snapshot recovering both loaded alone, as its asset was disabled, awaits none", assets: []asset.Item{asset.Spot, asset.Margin}, valid: asset.Spot},
			{name: "an invalid book before a loaded one, whose asset was disabled when the invalid book was invalidated, awaits none", assets: []asset.Item{asset.Spot, asset.Margin}, valid: asset.Margin},
			{name: "an invalid book which missed a push while its asset was disabled, before one awaiting a recovery, awaits none", assets: []asset.Item{asset.Spot, asset.Margin}, missed: asset.Spot},
			{name: "an invalid book which missed a push while its asset was disabled, after one awaiting a recovery, awaits none", assets: []asset.Item{asset.Spot, asset.Margin}, missed: asset.Margin},
			{name: "an invalid book with no record once a snapshot of the channel loaded the instrument's other book, before one awaiting a recovery, awaits none", assets: []asset.Item{asset.Spot, asset.Margin}, unrecorded: asset.Spot},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				for _, channel := range incrementalOrderBookChannels {
					t.Run(channel, func(t *testing.T) {
						t.Parallel()
						tracked := new(Exchange)
						require.NoError(t, testexch.Setup(tracked), "Test instance Setup must not error")
						tracked.Name = t.Name()
						pair := currency.NewPairWithDelimiter("PENDING", "USDT", "-")
						for _, a := range tc.assets {
							require.NoErrorf(t, tracked.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
								Exchange:     tracked.Name,
								Pair:         pair,
								Asset:        a,
								LastUpdateID: 20,
								LastUpdated:  time.UnixMilli(1659792392540),
								Bids:         orderbook.Levels{{Price: 100.5, Amount: 1.25}},
								Asks:         orderbook.Levels{{Price: 100.6, Amount: 0.75}},
							}), "LoadSnapshot must not error for %s", a)
							if a != tc.valid {
								require.NoErrorf(t, tracked.Websocket.Orderbook.InvalidateOrderbook(pair, a), "InvalidateOrderbook must not error for %s", a)
							}
						}
						if tc.missed != asset.Empty {
							tracked.orderBookStates.loadBooks(pair.String(), channel, time.UnixMilli(1659792392540), tc.assets, nil)
							tracked.orderBookStates.miss(pair.String(), channel, slices.DeleteFunc(slices.Clone(tc.assets), func(a asset.Item) bool { return a == tc.missed }), time.UnixMilli(1659792392590))
						}
						if tc.unrecorded != asset.Empty {
							tracked.orderBookStates.loadBooks(pair.String(), channel, time.UnixMilli(1659792392540), slices.DeleteFunc(slices.Clone(tc.assets), func(a asset.Item) bool { return a == tc.unrecorded }), nil)
							tracked.orderBookStates.load(pair.String(), channel, "", false)
						}
						dispatchErr, err := tracked.wsProcessUpdateOrderBook(t.Context(), channel, &orderBookPush{
							updated:            time.UnixMilli(1659792392640),
							previousSequenceID: 20,
							sequenceID:         21,
						}, pair, tc.assets)
						require.NoError(t, dispatchErr, "no book must be relayed while a mapped book is invalid")
						require.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "wsProcessUpdateOrderBook must preserve the invalid orderbook error")
						if tc.expPending {
							assert.ErrorIs(t, err, errOrderbookSnapshotPending, "wsProcessUpdateOrderBook should report that a replacement snapshot is pending")
						} else {
							assert.NotErrorIs(t, err, errOrderbookSnapshotPending, "wsProcessUpdateOrderBook should report the invalid book for recovery rather than await a snapshot")
						}
						for _, a := range tc.assets {
							_, err = tracked.Websocket.Orderbook.GetOrderbook(pair, a)
							assert.ErrorIsf(t, err, orderbook.ErrOrderbookInvalid, "the %s orderbook should be invalid", a)
						}
					})
				}
			})
		}
	})

	t.Run("dispatch error preserves mapped depths", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "Test instance Setup must not error")
		tracked.Name = t.Name()
		pair := currency.NewPairWithDelimiter("DISPATCH", "USDT", "-")
		assets := []asset.Item{asset.Spot, asset.Margin}
		for _, a := range assets {
			require.NoError(t, tracked.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
				Exchange:     tracked.Name,
				Pair:         pair,
				Asset:        a,
				LastUpdateID: 10,
				LastUpdated:  time.UnixMilli(1659792392540),
				Bids:         orderbook.Levels{{Price: 100.5, Amount: 1.25}},
				Asks:         orderbook.Levels{{Price: 100.6, Amount: 0.75}},
			}), "LoadSnapshot must not error")
		}
		for len(tracked.Websocket.DataHandler.C) < cap(tracked.Websocket.DataHandler.C) {
			require.NoError(t, tracked.Websocket.DataHandler.Send(t.Context(), struct{}{}), "DataHandler must accept the saturation payload")
		}
		tracked.orderBookStates.loadBooks(pair.String(), channelOrderBooks, snapshotTime, assets, nil)
		dispatchErr, err := tracked.wsProcessUpdateOrderBook(t.Context(), channelOrderBooks, &orderBookPush{
			bids:               orderbook.Levels{{Price: 100.5, Amount: 2}},
			updated:            time.UnixMilli(1659792392640),
			previousSequenceID: 10,
			sequenceID:         11,
		}, pair, assets)
		require.NoError(t, err, "a dispatch failure must not fail the update")
		require.ErrorContains(t, dispatchErr, "channel buffer is full", "wsProcessUpdateOrderBook must return the dispatch failure")
		for _, a := range assets {
			book, bookErr := tracked.Websocket.Orderbook.GetOrderbook(pair, a)
			require.NoErrorf(t, bookErr, "The %s orderbook must remain valid after a dispatch failure", a)
			assert.Equalf(t, int64(11), book.LastUpdateID, "The %s orderbook should remain aligned after a dispatch failure", a)
		}
		assert.Equal(t, map[string]map[asset.Item]orderBookRecord{pair.String(): {asset.Spot: {channel: channelOrderBooks, push: 2, updated: pushTime, unrelayed: true}, asset.Margin: {channel: channelOrderBooks, push: 2, updated: pushTime, unrelayed: true}}}, tracked.orderBookStates.records, "each book the update applied to should be recorded as unrelayed")
		assert.Equal(t, map[string]orderBookChain{pair.String(): {pushed: time.UnixMilli(1659792392640), next: map[int64]int64{10: 11}, previous: map[int64]int64{11: 10}}}, tracked.orderBookStates.chains, "an update which applies beside a dispatch failure should be recorded at its push time")
	})

	t.Run("a book loaded from another channel's snapshot, or none recorded, invalidates the books", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name   string
			margin string
		}{
			{name: "another channel", margin: channelOrderBooks5},
			{name: "no recorded channel"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				tracked := new(Exchange)
				require.NoError(t, testexch.Setup(tracked), "Test instance Setup must not error")
				tracked.Name = t.Name()
				pair := currency.NewPairWithDelimiter("LINEAGE", "USDT", "-")
				assets := []asset.Item{asset.Spot, asset.Margin}
				for _, a := range assets {
					require.NoError(t, tracked.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
						Exchange:     tracked.Name,
						Pair:         pair,
						Asset:        a,
						LastUpdateID: 10,
						LastUpdated:  snapshotTime,
						Bids:         orderbook.Levels{{Price: 100.5, Amount: 1.25}},
						Asks:         orderbook.Levels{{Price: 100.6, Amount: 0.75}},
					}), "LoadSnapshot must not error")
				}
				tracked.orderBookStates.loadBooks(pair.String(), channelOrderBooks, snapshotTime, []asset.Item{asset.Spot}, nil)
				if tc.margin != "" {
					tracked.orderBookStates.loadBooks(pair.String(), tc.margin, snapshotTime, []asset.Item{asset.Margin}, nil)
				}
				relayed(tracked)
				dispatchErr, err := tracked.wsProcessUpdateOrderBook(t.Context(), channelOrderBooks, &orderBookPush{bids: updateBids, updated: pushTime, previousSequenceID: 10, sequenceID: 11}, pair, assets)
				require.ErrorIs(t, err, errOrderbookSourceChanged, "an update to a book its channel's snapshot did not load must be refused")
				assert.NoError(t, dispatchErr, "no book should be relayed when one cannot take the update")
				assert.Empty(t, relayed(tracked), "no book should be published when one cannot take the update")
				assert.Empty(t, tracked.orderBookStates.chains, "an update refused should record no push")
				for _, a := range assets {
					_, err = tracked.Websocket.Orderbook.GetOrderbook(pair, a)
					assert.ErrorIsf(t, err, orderbook.ErrOrderbookInvalid, "the %s orderbook should be invalidated", a)
				}
			})
		}
	})

	t.Run("a reset another connection pushed again gaps a book which took its sequence ID before the reset", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "Test instance Setup must not error")
		tracked.Name = t.Name()
		pair := currency.NewPairWithDelimiter("MISSED", "USDT", "-")
		load := func(a asset.Item, id int64, updated time.Time) {
			t.Helper()
			require.NoError(t, tracked.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
				Exchange:     tracked.Name,
				Pair:         pair,
				Asset:        a,
				LastUpdateID: id,
				LastUpdated:  updated,
				Bids:         orderbook.Levels{{Price: 100.5, Amount: 1.25}},
				Asks:         orderbook.Levels{{Price: 100.6, Amount: 0.75}},
			}), "LoadSnapshot must not error")
			tracked.orderBookStates.loadBooks(pair.String(), channelOrderBooks, updated, []asset.Item{a}, nil)
		}
		load(asset.Spot, 105, snapshotTime)
		reset := &orderBookPush{bids: updateBids, updated: pushTime, previousSequenceID: 105, sequenceID: 2}
		dispatchErr, err := tracked.wsProcessUpdateOrderBook(t.Context(), channelOrderBooks, reset, pair, []asset.Item{asset.Spot})
		require.NoError(t, err, "the reset must apply to the spot book")
		require.NoError(t, dispatchErr, "the reset must relay")
		// A delayed connection's snapshot leaves the margin book at the reset's sequence ID from before the reset
		load(asset.Margin, 2, snapshotTime.Add(-time.Second))
		relayed(tracked)
		dispatchErr, err = tracked.wsProcessUpdateOrderBook(t.Context(), channelOrderBooks, reset, pair, []asset.Item{asset.Spot, asset.Margin})
		require.ErrorIs(t, err, errInvalidOrderbookSequence, "the reset pushed again must gap the margin book which missed it")
		assert.NoError(t, dispatchErr, "no book should be relayed when a mapped book has a gap")
		assert.Empty(t, relayed(tracked), "no book should be published when a mapped book has a gap")
		for _, a := range []asset.Item{asset.Spot, asset.Margin} {
			_, err = tracked.Websocket.Orderbook.GetOrderbook(pair, a)
			assert.ErrorIsf(t, err, orderbook.ErrOrderbookInvalid, "the %s orderbook should be invalidated", a)
		}
	})

	t.Run("a reset another connection pushed again is held", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "Test instance Setup must not error")
		tracked.Name = t.Name()
		pair := currency.NewPairWithDelimiter("TWICE", "USDT", "-")
		assets := []asset.Item{asset.Spot, asset.Margin}
		for _, a := range assets {
			require.NoError(t, tracked.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
				Exchange:     tracked.Name,
				Pair:         pair,
				Asset:        a,
				LastUpdateID: 105,
				LastUpdated:  snapshotTime,
				Bids:         orderbook.Levels{{Price: 100.5, Amount: 1.25}},
				Asks:         orderbook.Levels{{Price: 100.6, Amount: 0.75}},
			}), "LoadSnapshot must not error")
		}
		tracked.orderBookStates.loadBooks(pair.String(), channelOrderBooks, snapshotTime, assets, nil)
		reset := &orderBookPush{bids: updateBids, updated: pushTime, previousSequenceID: 105, sequenceID: 2}
		dispatchErr, err := tracked.wsProcessUpdateOrderBook(t.Context(), channelOrderBooks, reset, pair, assets)
		require.NoError(t, err, "the reset must apply")
		require.NoError(t, dispatchErr, "the reset must relay")
		relayed(tracked)
		dispatchErr, err = tracked.wsProcessUpdateOrderBook(t.Context(), channelOrderBooks, reset, pair, assets)
		require.NoError(t, err, "the reset pushed again must be held rather than gap")
		assert.NoError(t, dispatchErr, "the reset pushed again should relay nothing")
		assert.Empty(t, relayed(tracked), "the reset pushed again should publish nothing")
		for _, a := range assets {
			book, bookErr := tracked.Websocket.Orderbook.GetOrderbook(pair, a)
			require.NoErrorf(t, bookErr, "the %s orderbook must stay valid", a)
			assert.Equalf(t, int64(2), book.LastUpdateID, "the %s orderbook should hold the reset", a)
		}
	})
}

func TestRefreshEquivalentOrderbookSnapshot(t *testing.T) {
	t.Parallel()

	for name, marginSub := range map[string]*subscription.Subscription{
		"a subscription":                  {Asset: asset.Margin, Pairs: []currency.Pair{currency.NewBTCUSDT()}, Channel: subscription.OrderbookChannel, QualifiedChannel: `{"channel":"books","instId":"BTC-USDT"}`},
		"a subscription to OKX's channel": {Asset: asset.Margin, Channel: channelOrderBooks, QualifiedChannel: `{"channel":"books","instId":"BTC-USDT"}`},
		"a subscription without pairs":    {Asset: asset.Margin, Channel: subscription.OrderbookChannel, QualifiedChannel: `{"channel":"books","instId":"BTC-USDT"}`},
	} {
		t.Run("copies the inverse snapshot to the equivalent asset of "+name, func(t *testing.T) {
			t.Parallel()
			tracked := new(Exchange)
			require.NoError(t, testexch.Setup(tracked), "Setup must not error")
			tracked.Name = t.Name()
			pair := currency.NewBTCUSDT()
			spot := &orderbook.Book{
				Exchange:          tracked.Name,
				Pair:              pair,
				Asset:             asset.Spot,
				LastUpdateID:      123,
				LastUpdated:       time.Unix(123, 0),
				Bids:              orderbook.Levels{{Price: 99, Amount: 2}},
				Asks:              orderbook.Levels{{Price: 100, Amount: 1}},
				ValidateOrderbook: tracked.ValidateOrderbook,
			}
			require.NoError(t, tracked.Websocket.Orderbook.LoadSnapshot(t.Context(), spot), "LoadSnapshot must not error")
			require.NoError(t, tracked.refreshEquivalentOrderbookSnapshot(t.Context(), marginSub), "refreshEquivalentOrderbookSnapshot must not error")
			book, err := tracked.Websocket.Orderbook.GetOrderbook(pair, asset.Margin)
			require.NoError(t, err, "GetOrderbook must not error")
			assert.Equal(t, tracked.Name, book.Exchange, "the margin book should keep the exchange")
			assert.Equal(t, pair, book.Pair, "the margin book should keep the pair")
			assert.Equal(t, asset.Margin, book.Asset, "the margin book should be for margin")
			exp := &orderbook.Book{LastUpdateID: 123, LastUpdated: time.Unix(123, 0), Bids: spot.Bids, Asks: spot.Asks}
			assert.Equal(t, exp, bookTop(t, tracked, pair, asset.Margin, 1), "the margin book should take the spot snapshot")
		})
	}

	t.Run("copies every level of the inverse book", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "Setup must not error")
		tracked.Name = t.Name()
		pair := currency.NewBTCUSDT()
		spot := &orderbook.Book{Exchange: tracked.Name, Pair: pair, Asset: asset.Spot, LastUpdateID: 123, LastUpdated: time.Unix(123, 0)}
		for i := range 10 {
			spot.Bids = append(spot.Bids, orderbook.Level{Price: float64(99 - i), Amount: float64(i + 1)})
			spot.Asks = append(spot.Asks, orderbook.Level{Price: float64(100 + i), Amount: float64(i + 2)})
		}
		require.NoError(t, tracked.Websocket.Orderbook.LoadSnapshot(t.Context(), spot), "LoadSnapshot must not error")
		require.NoError(t, tracked.refreshEquivalentOrderbookSnapshot(t.Context(), &subscription.Subscription{Asset: asset.Margin, Channel: subscription.OrderbookChannel, QualifiedChannel: `{"channel":"books","instId":"BTC-USDT"}`}), "refreshEquivalentOrderbookSnapshot must not error")
		book, err := tracked.Websocket.Orderbook.GetOrderbook(pair, asset.Margin)
		require.NoError(t, err, "GetOrderbook must not error")
		assert.Equal(t, spot.Bids, book.Bids, "the margin book should hold every bid of the spot book")
		assert.Equal(t, spot.Asks, book.Asks, "the margin book should hold every ask of the spot book")
	})

	t.Run("copies the inverse book over the asset's own unless its own is as current", func(t *testing.T) {
		t.Parallel()
		pushed := time.Unix(123, 0)
		first, second := orderBookRecord{channel: channelOrderBooks, push: 1}, orderBookRecord{channel: channelOrderBooks, push: 2}
		for _, tc := range []struct {
			name                     string
			ownID                    int64
			ownUpdated               time.Time
			ownREST, inverseREST     bool
			ownIdentical             bool
			ownRecord, inverseRecord orderBookRecord
			chain                    orderBookChain
			ownInvalid               bool
			inverseInsertedLater     bool
			expCopied                bool
			expRecorded              bool
		}{
			{name: "an own book of an earlier push time", ownID: 200, ownUpdated: pushed.Add(-time.Second), ownRecord: second, inverseRecord: first, expCopied: true},
			{name: "an own book of a later push time, as a push applied later on another connection can hold an earlier book", ownID: 7, ownUpdated: pushed.Add(time.Second), ownRecord: first, inverseRecord: second},
			{name: "an own book of the same push time and sequence ID applied earlier, as a sequence ID can return within a push time", ownID: 123, ownUpdated: pushed, ownRecord: first, inverseRecord: second, expCopied: true},
			{name: "an own book of the same push time and sequence ID applied later", ownID: 123, ownUpdated: pushed, ownRecord: second, inverseRecord: first},
			{name: "an own book the updates at its push time lead from to the inverse's, as a book misses pushes while its pair is disabled", ownID: 122, ownUpdated: pushed, ownRecord: second, inverseRecord: first, chain: orderBookChain{pushed: pushed, next: map[int64]int64{122: 123}}, expCopied: true},
			{name: "an own book a reset at its push time leads to from the inverse's", ownID: 2, ownUpdated: pushed, ownRecord: first, inverseRecord: second, chain: orderBookChain{pushed: pushed, next: map[int64]int64{123: 2}}},
			{name: "an own book applied later which the updates at its push time order neither way", ownID: 7, ownUpdated: pushed, ownRecord: second, inverseRecord: first},
			{name: "an own book applied earlier which the updates at its push time order neither way", ownID: 7, ownUpdated: pushed, ownRecord: first, inverseRecord: second, expCopied: true},
			{name: "an own book applied earlier which the updates at its push time no longer order, as they returned to a sequence ID", ownID: 7, ownUpdated: pushed, ownRecord: first, inverseRecord: second, chain: orderBookChain{pushed: pushed, next: map[int64]int64{123: 7}, ambiguous: true}, expCopied: true},
			{name: "books with no record at the same push time, as once their records were forgotten, the own inserted later", ownID: 7, ownUpdated: pushed},
			{name: "books with no record at the same push time, the inverse inserted later", ownID: 7, ownUpdated: pushed, inverseInsertedLater: true, expCopied: true},
			{name: "an own book identical to the inverse's with no record beside a recorded inverse", ownID: 123, ownUpdated: pushed, ownIdentical: true, inverseRecord: first, expRecorded: true},
			{name: "an own REST snapshot identical to the inverse's", ownID: 123, ownUpdated: pushed, ownREST: true, ownIdentical: true, ownRecord: second, inverseRecord: first, expRecorded: true},
			{name: "an own REST snapshot with no record identical to a recorded inverse REST snapshot the store inserted later", ownID: 123, ownUpdated: pushed, ownREST: true, inverseREST: true, ownIdentical: true, inverseRecord: first, inverseInsertedLater: true, expRecorded: true},
			{name: "an own REST snapshot with no record identical to a recorded inverse REST snapshot the store inserted earlier", ownID: 123, ownUpdated: pushed, ownREST: true, inverseREST: true, ownIdentical: true, inverseRecord: first},
			{name: "an own REST snapshot of an earlier push time beside an inverse copy of a REST snapshot", ownID: 0, ownUpdated: pushed.Add(-time.Second), ownREST: true, ownRecord: second, inverseRecord: orderBookRecord{channel: channelOrderBooks, push: 1, rest: true}, expCopied: true},
			{name: "an own REST snapshot of an earlier push time beside an inverse REST snapshot with no record", ownID: 0, ownUpdated: pushed.Add(-time.Second), ownREST: true, inverseREST: true, ownRecord: second, expCopied: true},
			{name: "an own book of an earlier push time beside an inverse whose failed relay alone was kept", ownID: 7, ownUpdated: pushed.Add(-time.Second), inverseRecord: orderBookRecord{unrelayed: true}, expCopied: true},
			{name: "an own book identical to the inverse's whose failed relay alone was kept", ownID: 123, ownUpdated: pushed, ownIdentical: true, ownRecord: orderBookRecord{unrelayed: true}, inverseRecord: first, expCopied: true},
			{name: "an own book with no record beside a recorded inverse", ownID: 124, ownUpdated: pushed.Add(time.Second), inverseRecord: first, expCopied: true},
			{name: "an own book whose failed relay alone was kept beside a recorded inverse", ownID: 124, ownUpdated: pushed.Add(time.Second), ownRecord: orderBookRecord{unrelayed: true}, inverseRecord: first, expCopied: true},
			{name: "an own book of a later push time loaded from another channel than the books'", ownID: 124, ownUpdated: pushed.Add(time.Second), ownRecord: orderBookRecord{channel: channelOrderBooks5, push: 2}, inverseRecord: first},
			{name: "an own book of an earlier push time loaded from the books' channel beside an inverse loaded from another", ownID: 7, ownUpdated: pushed.Add(-time.Second), ownRecord: first, inverseRecord: orderBookRecord{channel: channelOrderBooks5, push: 2}, expCopied: true},
			{name: "an own book at the inverse's state loaded from another channel than the books', as updates leave the depth only that channel's snapshot held", ownID: 123, ownUpdated: pushed, ownRecord: orderBookRecord{channel: channelOrderBooks5, push: 2}, inverseRecord: first, expCopied: true},
			{name: "an own book identical to the inverse's loaded from another channel than the books'", ownID: 123, ownUpdated: pushed, ownIdentical: true, ownRecord: orderBookRecord{channel: channelBBOTBT, push: 2}, inverseRecord: first, expRecorded: true},
			{name: "an own REST snapshot of a later push time", ownID: 0, ownUpdated: pushed.Add(time.Second), ownREST: true, ownRecord: second, inverseRecord: first, expCopied: true},
			{name: "an own copy of a REST snapshot of a later push time", ownID: 0, ownUpdated: pushed.Add(time.Second), ownRecord: orderBookRecord{channel: channelOrderBooks, push: 2, rest: true}, inverseRecord: first, expCopied: true},
			{name: "an own book beside an inverse REST snapshot of a later push time", ownID: 7, ownUpdated: pushed.Add(-time.Second), inverseREST: true, ownRecord: first, inverseRecord: second},
			{name: "an own book recorded with no push time awaiting a snapshot", ownID: 124, ownUpdated: pushed.Add(time.Second), ownRecord: second, inverseRecord: first, ownInvalid: true, expCopied: true},
			{name: "an own book of an earlier push time awaiting a snapshot", ownID: 122, ownUpdated: pushed.Add(-time.Second), ownRecord: orderBookRecord{channel: channelOrderBooks, push: 1, updated: pushed.Add(-time.Second)}, inverseRecord: orderBookRecord{channel: channelOrderBooks, push: 2, updated: pushed}, ownInvalid: true, expCopied: true},
			{name: "an own book of the same push time awaiting a snapshot", ownID: 122, ownUpdated: pushed, ownRecord: orderBookRecord{channel: channelOrderBooks, push: 1, updated: pushed}, inverseRecord: orderBookRecord{channel: channelOrderBooks, push: 2, updated: pushed}, ownInvalid: true, expCopied: true},
			{name: "an own book of a later push time awaiting a snapshot, which is recovered rather than rolled back", ownID: 124, ownUpdated: pushed.Add(time.Second), ownRecord: orderBookRecord{channel: channelOrderBooks, push: 2, updated: pushed.Add(time.Second)}, inverseRecord: orderBookRecord{channel: channelOrderBooks, push: 1, updated: pushed}, ownInvalid: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				for own, inverse := range map[asset.Item]asset.Item{asset.Margin: asset.Spot, asset.Spot: asset.Margin} {
					t.Run("refreshing "+own.String(), func(t *testing.T) {
						t.Parallel()
						tracked := new(Exchange)
						require.NoError(t, testexch.Setup(tracked), "Setup must not error")
						tracked.Name = t.Name()
						pair := currency.NewBTCUSDT()
						ownBids := orderbook.Levels{{Price: 98, Amount: 2}, {Price: 97, Amount: 3}}
						if tc.ownIdentical {
							ownBids = orderbook.Levels{{Price: 99, Amount: 2}}
						}
						books := make(map[asset.Item]*orderbook.Book, 2)
						tops := map[asset.Item]struct {
							id      int64
							updated time.Time
							rest    bool
							bids    orderbook.Levels
						}{
							inverse: {123, pushed, tc.inverseREST, orderbook.Levels{{Price: 99, Amount: 2}}},
							own:     {tc.ownID, tc.ownUpdated, tc.ownREST, ownBids},
						}
						loads := []asset.Item{inverse, own}
						if tc.inverseInsertedLater {
							loads = []asset.Item{own, inverse}
						}
						var inserted time.Time
						for _, a := range loads {
							top := tops[a]
							// A clock coarser than the loads could otherwise insert both books at one time
							require.Eventually(t, func() bool { return time.Now().After(inserted) }, time.Second, time.Microsecond, "the clock must pass the earlier book's insertion time")
							books[a] = &orderbook.Book{
								Exchange:          tracked.Name,
								Pair:              pair,
								Asset:             a,
								LastUpdateID:      top.id,
								LastUpdated:       top.updated,
								Bids:              top.bids,
								Asks:              orderbook.Levels{{Price: 100, Amount: 1}},
								ValidateOrderbook: tracked.ValidateOrderbook,
							}
							require.NoErrorf(t, tracked.Websocket.Orderbook.LoadSnapshot(t.Context(), books[a]), "LoadSnapshot must not error for %s", a)
							if top.rest {
								rest := *books[a]
								require.NoErrorf(t, rest.Process(), "Process must not error for %s", a)
							}
							book, err := tracked.Websocket.Orderbook.GetOrderbook(pair, a)
							require.NoErrorf(t, err, "GetOrderbook must not error for %s", a)
							inserted = book.InsertedAt
						}
						tracked.orderBookStates.load("BTC-USDT", channelOrderBooks, "", false)
						var records map[asset.Item]orderBookRecord
						for a, record := range map[asset.Item]orderBookRecord{inverse: tc.inverseRecord, own: tc.ownRecord} {
							if record != (orderBookRecord{}) {
								if records == nil {
									records = make(map[asset.Item]orderBookRecord)
								}
								records[a] = record
							}
						}
						if records != nil {
							tracked.orderBookStates.records = map[string]map[asset.Item]orderBookRecord{"BTC-USDT": maps.Clone(records)}
						}
						if tc.chain.next != nil {
							tracked.orderBookStates.chains = map[string]orderBookChain{"BTC-USDT": tc.chain}
						}
						if tc.ownInvalid {
							require.NoError(t, tracked.Websocket.Orderbook.InvalidateOrderbook(pair, own), "InvalidateOrderbook must not error")
						}
						relayed(tracked)
						sub := &subscription.Subscription{Asset: own, Pairs: []currency.Pair{pair}, Channel: subscription.OrderbookChannel, QualifiedChannel: `{"channel":"books","instId":"BTC-USDT"}`}
						require.NoError(t, tracked.refreshEquivalentOrderbookSnapshot(t.Context(), sub), "refreshEquivalentOrderbookSnapshot must not error")
						expected, expRecords, expRelayed := books[own], records, 0
						if tc.expCopied || tc.expRecorded {
							expRecords = maps.Clone(records)
							delete(expRecords, own)
							record := tc.inverseRecord
							record.rest, record.unrelayed = record.rest || tc.inverseREST, false
							if record != (orderBookRecord{}) {
								if expRecords == nil {
									expRecords = make(map[asset.Item]orderBookRecord)
								}
								expRecords[own] = record
							}
							if len(expRecords) == 0 {
								expRecords = nil
							}
						}
						if tc.expCopied {
							expected, expRelayed = books[inverse], 1
						}
						assert.Equalf(t, expRecords, tracked.orderBookStates.records["BTC-USDT"], "the %s book should be recorded as loaded from its inverse's channel and push only once it takes the inverse's book or is identical to it", own)
						assert.Len(t, relayed(tracked), expRelayed, "the refresh should relay a copy alone")
						if tc.ownInvalid && !tc.expCopied {
							_, err := tracked.Websocket.Orderbook.GetOrderbook(pair, own)
							assert.ErrorIsf(t, err, orderbook.ErrOrderbookInvalid, "the %s book should await its recovery", own)
							return
						}
						exp := &orderbook.Book{LastUpdateID: expected.LastUpdateID, LastUpdated: expected.LastUpdated, Bids: expected.Bids, Asks: expected.Asks}
						assert.Equalf(t, exp, bookTop(t, tracked, pair, own, 2), "the %s book should take its inverse's book unless its own is valid and as current", own)
					})
				}
			})
		}
	})

	t.Run("a book which missed a reset takes the reset's state, which a snapshot a delayed connection delivered after the reset leaves in place", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		assets := []asset.Item{asset.Spot, asset.Margin}
		for _, a := range assets {
			sub := &subscription.Subscription{Asset: a, Pairs: currency.Pairs{mainPair}, Channel: subscription.OrderbookChannel, QualifiedChannel: orderBookArgument(channelOrderBooks, mainPair)}
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, sub), "AddSuccessfulSubscriptions must not error")
			require.NoError(t, conn.Subscriptions().Add(sub), "the connection must hold the subscription")
		}
		stale := &orderBookPush{asks: orderbook.Levels{{Price: 101, Amount: 7}}, bids: orderbook.Levels{{Price: 100, Amount: 5}}, updated: time.UnixMilli(1659792392540), sequenceID: 10}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, assets, stale, true), "the snapshot must load both books")
		update := &orderBookPush{bids: orderbook.Levels{{Price: 100, Amount: 6}}, updated: time.UnixMilli(1659792392640), previousSequenceID: 10, sequenceID: 25}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, assets, update, false), "the update must apply to both books")
		// The margin pair is disabled, so the reset reaches the spot book alone
		reset := &orderBookPush{asks: orderbook.Levels{{Price: 101, Amount: 81}}, bids: orderbook.Levels{{Price: 100, Amount: 88}}, updated: time.UnixMilli(1659792392740), previousSequenceID: 25, sequenceID: 10}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, reset, false), "the reset must apply to the spot book")
		// Another connection's snapshot from before the update arrives after the reset, which the spot book holds
		delayed := &orderBookPush{asks: stale.asks, bids: stale.bids, updated: time.UnixMilli(1659792392565), sequenceID: 10}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, []asset.Item{asset.Spot}, delayed, true), "the delayed snapshot must not error")
		held := &orderbook.Book{LastUpdateID: 10, LastUpdated: reset.updated, Asks: reset.asks, Bids: reset.bids}
		require.Equal(t, held, bookTop(t, ex, mainPair, asset.Spot, 1), "the spot book must keep the reset's state")
		relayed(ex)
		// The margin pair is enabled again and its subscription registered
		marginSub := &subscription.Subscription{Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, Channel: subscription.OrderbookChannel, QualifiedChannel: orderBookArgument(channelOrderBooks, mainPair)}
		require.NoError(t, ex.refreshEquivalentOrderbookSnapshot(t.Context(), marginSub), "refreshEquivalentOrderbookSnapshot must not error")
		assert.Len(t, relayed(ex), 1, "the refresh should relay the margin book")
		assert.Equal(t, held, bookTop(t, ex, mainPair, asset.Margin, 1), "the margin book should take the reset's state")
		next := &orderBookPush{bids: orderbook.Levels{{Price: 100, Amount: 89}}, updated: time.UnixMilli(1659792392840), previousSequenceID: 10, sequenceID: 11}
		require.NoError(t, ex.applyOrderBookPush(t.Context(), conn, channelOrderBooks, mainPair, assets, next, false), "the next update must continue both books")
		for _, a := range assets {
			assert.Equalf(t, &orderbook.Book{LastUpdateID: 11, LastUpdated: next.updated, Asks: reset.asks, Bids: next.bids}, bookTop(t, ex, mainPair, a, 1), "the %s book should follow the venue's", a)
		}
		assert.Never(t, func() bool { return len(conn.Requests()) != 0 }, 50*time.Millisecond, 10*time.Millisecond, "neither book should be recovered")
	})

	t.Run("a copy of a REST snapshot copied again stays behind a pushed book of an earlier push time", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "Setup must not error")
		tracked.Name = t.Name()
		pair := currency.NewPairWithDelimiter("BTC", "USDT", currency.DashDelimiter)
		pushed := time.Unix(123, 0)
		subs := make(map[asset.Item]*subscription.Subscription, 2)
		for _, a := range []asset.Item{asset.Spot, asset.Margin} {
			subs[a] = &subscription.Subscription{Asset: a, Pairs: []currency.Pair{pair}, Channel: subscription.OrderbookChannel, QualifiedChannel: `{"channel":"books","instId":"BTC-USDT"}`}
		}
		earlier := &orderBookPush{bids: orderbook.Levels{{Price: 98, Amount: 1}}, asks: orderbook.Levels{{Price: 100, Amount: 1}}, updated: pushed.Add(-time.Second), sequenceID: 5}
		_, err := tracked.wsProcessSnapshotOrderBook(t.Context(), channelOrderBooks, earlier, pair, []asset.Item{asset.Spot})
		require.NoError(t, err, "the spot snapshot must load")
		rest := &orderbook.Book{Exchange: tracked.Name, Pair: pair, Asset: asset.Spot, LastUpdated: pushed.Add(time.Second), Bids: orderbook.Levels{{Price: 99, Amount: 1}}, Asks: orderbook.Levels{{Price: 100, Amount: 1}}}
		require.NoError(t, rest.Process(), "the spot REST snapshot must process")
		require.NoError(t, tracked.refreshEquivalentOrderbookSnapshot(t.Context(), subs[asset.Margin]), "the margin refresh must copy the spot REST snapshot")
		require.NoError(t, tracked.Websocket.Orderbook.InvalidateOrderbook(pair, asset.Spot), "InvalidateOrderbook must not error")
		require.NoError(t, tracked.refreshEquivalentOrderbookSnapshot(t.Context(), subs[asset.Spot]), "the spot refresh must copy the margin book back")
		later := &orderBookPush{bids: orderbook.Levels{{Price: 99, Amount: 5}}, asks: orderbook.Levels{{Price: 100, Amount: 5}}, updated: pushed, sequenceID: 21}
		_, err = tracked.wsProcessSnapshotOrderBook(t.Context(), channelOrderBooks, later, pair, []asset.Item{asset.Margin})
		require.NoError(t, err, "the margin snapshot must load")
		require.NoError(t, tracked.refreshEquivalentOrderbookSnapshot(t.Context(), subs[asset.Spot]), "refreshEquivalentOrderbookSnapshot must not error")
		exp := &orderbook.Book{LastUpdateID: 21, LastUpdated: pushed, Bids: later.bids, Asks: later.asks}
		assert.Equal(t, exp, bookTop(t, tracked, pair, asset.Spot, 1), "the spot book holding a copy of a copy of a REST snapshot should take the pushed margin book")
	})

	t.Run("returns the error relaying a copy, which the next refresh relays", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name           string
			target         asset.Item
			ownInvalid     bool
			ownLater       bool
			inverseInvalid bool
		}{
			{name: "to a margin book replacing none", target: asset.Margin},
			{name: "to a spot book replacing none", target: asset.Spot},
			{name: "to a margin book replacing an invalid book", target: asset.Margin, ownInvalid: true},
			{name: "to a margin book which then takes a later state its relay also fails to publish", target: asset.Margin, ownLater: true},
			{name: "to a margin book whose inverse then awaits a snapshot", target: asset.Margin, inverseInvalid: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				tracked := new(Exchange)
				require.NoError(t, testexch.Setup(tracked), "Setup must not error")
				tracked.Name = t.Name()
				pair := currency.NewBTCUSDT()
				inverse := asset.Spot
				if tc.target == asset.Spot {
					inverse = asset.Margin
				}
				inverseBook := &orderbook.Book{
					Exchange:          tracked.Name,
					Pair:              pair,
					Asset:             inverse,
					LastUpdateID:      123,
					LastUpdated:       time.Unix(123, 0),
					Bids:              orderbook.Levels{{Price: 99, Amount: 2}},
					Asks:              orderbook.Levels{{Price: 100, Amount: 1}},
					ValidateOrderbook: tracked.ValidateOrderbook,
				}
				require.NoError(t, tracked.Websocket.Orderbook.LoadSnapshot(t.Context(), inverseBook), "LoadSnapshot must not error")
				if tc.ownInvalid {
					ownBook := *inverseBook
					ownBook.Asset, ownBook.Bids = tc.target, orderbook.Levels{{Price: 98, Amount: 2}}
					require.NoError(t, tracked.Websocket.Orderbook.LoadSnapshot(t.Context(), &ownBook), "LoadSnapshot must not error")
					require.NoError(t, tracked.Websocket.Orderbook.InvalidateOrderbook(pair, tc.target), "InvalidateOrderbook must not error")
				}
				tracked.orderBookStates.load("BTC-USDT", channelOrderBooks, "", false)
				tracked.orderBookStates.loadBooks("BTC-USDT", channelOrderBooks, time.Time{}, []asset.Item{inverse}, nil)
				relayed(tracked)
				for len(tracked.Websocket.DataHandler.C) < cap(tracked.Websocket.DataHandler.C) {
					require.NoError(t, tracked.Websocket.DataHandler.Send(t.Context(), struct{}{}), "DataHandler must accept the saturation payload")
				}
				sub := &subscription.Subscription{Asset: tc.target, Pairs: []currency.Pair{pair}, Channel: subscription.OrderbookChannel, QualifiedChannel: `{"channel":"books","instId":"BTC-USDT"}`}
				require.ErrorContains(t, tracked.refreshEquivalentOrderbookSnapshot(t.Context(), sub), "channel buffer is full", "refreshEquivalentOrderbookSnapshot must return the error relaying the copy")
				expected := &orderbook.Book{LastUpdateID: 123, LastUpdated: time.Unix(123, 0), Bids: inverseBook.Bids, Asks: inverseBook.Asks}
				assert.Equal(t, expected, bookTop(t, tracked, pair, tc.target, 1), "the book should hold the copy its relay failed to publish")
				assert.Equal(t, orderBookRecord{channel: channelOrderBooks, push: 1, unrelayed: true}, tracked.orderBookStates.records["BTC-USDT"][tc.target], "a copy whose relay fails should be recorded as loaded from the copied book's channel and push, and unrelayed")
				if tc.ownLater {
					later := *inverseBook
					later.Asset, later.LastUpdateID, later.LastUpdated, later.Bids = tc.target, 124, time.Unix(124, 0), orderbook.Levels{{Price: 99, Amount: 3}}
					require.ErrorContains(t, tracked.Websocket.Orderbook.LoadSnapshot(t.Context(), &later), "channel buffer is full", "LoadSnapshot must fail to relay the later state")
					expected = &orderbook.Book{LastUpdateID: 124, LastUpdated: time.Unix(124, 0), Bids: later.Bids, Asks: later.Asks}
				}
				if tc.inverseInvalid {
					require.NoError(t, tracked.Websocket.Orderbook.InvalidateOrderbook(pair, inverse), "InvalidateOrderbook must not error")
				}
				relayed(tracked)
				require.NoError(t, tracked.refreshEquivalentOrderbookSnapshot(t.Context(), sub), "refreshEquivalentOrderbookSnapshot must not error once the relay has room")
				assert.Len(t, relayed(tracked), 1, "the next refresh should relay the book once")
				assert.Equal(t, expected, bookTop(t, tracked, pair, tc.target, 1), "the next refresh should relay the book's own state when it is ahead, and the copy otherwise")
				assert.Equal(t, orderBookRecord{channel: channelOrderBooks, push: 1}, tracked.orderBookStates.records["BTC-USDT"][tc.target], "the book relayed should be recorded as relayed")
				require.NoError(t, tracked.refreshEquivalentOrderbookSnapshot(t.Context(), sub), "refreshEquivalentOrderbookSnapshot must not error")
				assert.Empty(t, relayed(tracked), "a book relayed should not be relayed again")
			})
		}
	})

	t.Run("keeps its own book while no inverse book is valid, relaying it again only when its latest state failed to relay", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name         string
			inverse      bool
			ownUnrelayed bool
			ownInvalid   bool
			expRelayed   int
		}{
			{name: "an own book whose relay failed beside an inverse awaiting a snapshot", inverse: true, ownUnrelayed: true, expRelayed: 1},
			{name: "an own book whose relay failed with no inverse book", ownUnrelayed: true, expRelayed: 1},
			{name: "an own book relayed beside an inverse awaiting a snapshot", inverse: true},
			{name: "an own book awaiting a snapshot whose relay failed beside an inverse awaiting one", inverse: true, ownUnrelayed: true, ownInvalid: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				tracked := new(Exchange)
				require.NoError(t, testexch.Setup(tracked), "Setup must not error")
				tracked.Name = t.Name()
				pair := currency.NewBTCUSDT()
				assets := []asset.Item{asset.Margin}
				if tc.inverse {
					assets = append(assets, asset.Spot)
				}
				for _, a := range assets {
					require.NoErrorf(t, tracked.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
						Exchange:     tracked.Name,
						Pair:         pair,
						Asset:        a,
						LastUpdateID: 7,
						LastUpdated:  time.Unix(7, 0),
						Bids:         orderbook.Levels{{Price: 99, Amount: 2}},
						Asks:         orderbook.Levels{{Price: 100, Amount: 1}},
					}), "LoadSnapshot must not error for %s", a)
				}
				var unrelayed []asset.Item
				if tc.ownUnrelayed {
					unrelayed = []asset.Item{asset.Margin}
				}
				tracked.orderBookStates.load("BTC-USDT", channelOrderBooks, "", false)
				tracked.orderBookStates.loadBooks("BTC-USDT", channelOrderBooks, time.Time{}, assets, unrelayed)
				if tc.inverse {
					require.NoError(t, tracked.Websocket.Orderbook.InvalidateOrderbook(pair, asset.Spot), "InvalidateOrderbook must not error")
				}
				if tc.ownInvalid {
					require.NoError(t, tracked.Websocket.Orderbook.InvalidateOrderbook(pair, asset.Margin), "InvalidateOrderbook must not error")
				}
				relayed(tracked)
				marginSub := &subscription.Subscription{Asset: asset.Margin, Pairs: []currency.Pair{pair}, Channel: subscription.OrderbookChannel, QualifiedChannel: `{"channel":"books","instId":"BTC-USDT"}`}
				require.NoError(t, tracked.refreshEquivalentOrderbookSnapshot(t.Context(), marginSub), "refreshEquivalentOrderbookSnapshot must not error")
				assert.Len(t, relayed(tracked), tc.expRelayed, "the own book should be relayed again only when its latest state failed to relay and it is valid")
				assert.Equal(t, orderBookRecord{channel: channelOrderBooks, push: 1, unrelayed: tc.ownUnrelayed && tc.expRelayed == 0}, tracked.orderBookStates.records["BTC-USDT"][asset.Margin], "the own book should be recorded as relayed once it is")
				if !tc.ownInvalid {
					assert.Equal(t, int64(7), bookTop(t, tracked, pair, asset.Margin, 1).LastUpdateID, "the own book should be kept")
				}
			})
		}
	})

	t.Run("defers a recovery to the channel's next push for an own book the store does not hold unless either book awaits a recovery of the channel", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name              string
			inverseMissed     bool
			inverseUnrecorded bool
			unloaded          bool
			ownRecord         *orderBookRecord
			ownInvalid        bool
			expDeferred       bool
		}{
			{name: "while the inverse book missed a push", inverseMissed: true, expDeferred: true},
			{name: "while the inverse book has no record once a snapshot of the channel loaded the instrument's books", inverseUnrecorded: true, expDeferred: true},
			{name: "while neither book has a record before the channel's first snapshot, which it can leave before", inverseUnrecorded: true, unloaded: true, expDeferred: true},
			{name: "unless the inverse book awaits the snapshot recovering it"},
			// A push which found the own book missing ran a deferred recovery, whose snapshot the book awaits
			{name: "unless the own book awaits the snapshot recovering it", inverseMissed: true, ownRecord: &orderBookRecord{}},
			{name: "unless the own book is invalid, as the push finding it recovers it", inverseMissed: true, ownRecord: &orderBookRecord{push: 1, missed: true}, ownInvalid: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				for _, channel := range incrementalOrderBookChannels {
					t.Run(channel, func(t *testing.T) {
						t.Parallel()
						tracked := new(Exchange)
						require.NoError(t, testexch.Setup(tracked), "Setup must not error")
						tracked.Name = t.Name()
						pair := currency.NewBTCUSDT()
						loaded := []asset.Item{asset.Spot}
						if tc.ownInvalid {
							loaded = append(loaded, asset.Margin)
						}
						for _, a := range loaded {
							require.NoErrorf(t, tracked.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
								Exchange:     tracked.Name,
								Pair:         pair,
								Asset:        a,
								LastUpdateID: 7,
								LastUpdated:  time.Unix(7, 0),
								Bids:         orderbook.Levels{{Price: 99, Amount: 2}},
								Asks:         orderbook.Levels{{Price: 100, Amount: 1}},
							}), "LoadSnapshot must not error for %s", a)
							require.NoErrorf(t, tracked.Websocket.Orderbook.InvalidateOrderbook(pair, a), "InvalidateOrderbook must not error for %s", a)
						}
						if !tc.unloaded {
							tracked.orderBookStates.load("BTC-USDT", channel, "", false)
						}
						records := map[asset.Item]orderBookRecord{asset.Spot: {channel: channel, push: 1, missed: tc.inverseMissed}}
						if tc.inverseUnrecorded {
							delete(records, asset.Spot)
						}
						if tc.ownRecord != nil {
							own := *tc.ownRecord
							own.channel = channel
							records[asset.Margin] = own
						}
						tracked.orderBookStates.records = map[string]map[asset.Item]orderBookRecord{"BTC-USDT": records}
						relayed(tracked)
						// The recovery is deferred under the argument a push names, however the subscription spells it
						marginSub := &subscription.Subscription{Asset: asset.Margin, Pairs: []currency.Pair{pair}, Channel: subscription.OrderbookChannel, QualifiedChannel: `{"instId":"BTC-USDT","channel":"` + channel + `"}`}
						require.NoError(t, tracked.refreshEquivalentOrderbookSnapshot(t.Context(), marginSub), "refreshEquivalentOrderbookSnapshot must not error")
						if tc.expDeferred {
							assert.Equal(t, map[string]string{`{"channel":"` + channel + `","instId":"BTC-USDT"}`: "BTC-USDT"}, tracked.orderBookStates.deferred, "the own book's recovery should be deferred to the channel's next push")
						} else {
							assert.Empty(t, tracked.orderBookStates.deferred, "no recovery should be deferred")
						}
						_, err := tracked.Websocket.Orderbook.GetOrderbook(pair, asset.Margin)
						if tc.ownInvalid {
							assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "the own book should stay invalid")
						} else {
							assert.ErrorIs(t, err, orderbook.ErrDepthNotFound, "the own book should stay missing")
						}
						assert.Empty(t, relayed(tracked), "no book should be relayed")
					})
				}
			})
		}
	})

	t.Run("defers the recovery of a book subscribed on a shallower channel alone to the next push of the deepest channel subscribed to keep it", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name              string
			inverseMissed     bool
			subscribing       bool
			deeperSubscribing bool
			firstSnapshot     bool
			expDeferred       bool
			expOwnDeferred    bool
		}{
			{name: "while the inverse book missed a push of the channel tracked", inverseMissed: true, expDeferred: true},
			{name: "while the inverse book missed a push of the channel tracked and a deeper channel, which OKX can refuse, is being subscribed", inverseMissed: true, deeperSubscribing: true, expDeferred: true},
			{name: "while the inverse book missed a push of another channel and the channel tracked awaits its first snapshot, which it can leave before", inverseMissed: true, firstSnapshot: true, expDeferred: true},
			{name: "while the inverse book awaits the snapshot of another channel recovering it, which the channel tracked leaves relayed alone", firstSnapshot: true, expDeferred: true},
			{name: "to its own channel's next push while the channel keeping it is still being subscribed, as OKX can refuse it", inverseMissed: true, subscribing: true, expOwnDeferred: true},
			{name: "unless the inverse book awaits the snapshot of the channel recovering it"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				for _, keeping := range incrementalOrderBookChannels {
					depth := slices.Index(orderBookDepthChannels, keeping)
					if tc.deeperSubscribing && depth == 0 {
						continue
					}
					for _, shallower := range orderBookDepthChannels[depth+1:] {
						t.Run(shallower+" kept by "+keeping, func(t *testing.T) {
							t.Parallel()
							tracked := new(Exchange)
							require.NoError(t, testexch.Setup(tracked), "Setup must not error")
							tracked.Name = t.Name()
							pair := mainPair
							require.NoError(t, tracked.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
								Exchange:     tracked.Name,
								Pair:         pair,
								Asset:        asset.Spot,
								LastUpdateID: 7,
								LastUpdated:  time.Unix(7, 0),
								Bids:         orderbook.Levels{{Price: 99, Amount: 2}},
								Asks:         orderbook.Levels{{Price: 100, Amount: 1}},
							}), "LoadSnapshot must not error")
							require.NoError(t, tracked.Websocket.Orderbook.InvalidateOrderbook(pair, asset.Spot), "InvalidateOrderbook must not error")
							source := keeping
							if tc.firstSnapshot {
								source = shallower
							}
							tracked.orderBookStates.load("BTC-USDT", source, "", false)
							tracked.orderBookStates.records = map[string]map[asset.Item]orderBookRecord{"BTC-USDT": {asset.Spot: {channel: source, push: 1, missed: tc.inverseMissed}}}
							if tc.subscribing {
								tracked.subscriptionRequests.request([]string{orderBookArgument(keeping, pair)})
							} else {
								conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
								require.NoError(t, tracked.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
								require.NoError(t, tracked.Websocket.AddSuccessfulSubscriptions(conn, &subscription.Subscription{Asset: asset.Spot, Pairs: []currency.Pair{pair}, Channel: keeping, QualifiedChannel: orderBookArgument(keeping, pair)}), "AddSuccessfulSubscriptions must not error")
							}
							if tc.deeperSubscribing {
								tracked.subscriptionRequests.request([]string{orderBookArgument(orderBookDepthChannels[depth-1], pair)})
							}
							relayed(tracked)
							marginSub := &subscription.Subscription{Asset: asset.Margin, Pairs: []currency.Pair{pair}, Channel: shallower, QualifiedChannel: orderBookArgument(shallower, pair)}
							require.NoError(t, tracked.refreshEquivalentOrderbookSnapshot(t.Context(), marginSub), "refreshEquivalentOrderbookSnapshot must not error")
							switch {
							case tc.expDeferred:
								assert.Equal(t, map[string]string{orderBookArgument(keeping, pair): "BTC-USDT"}, tracked.orderBookStates.deferred, "the own book's recovery should be deferred to the next push of the deepest channel subscribed to keep it")
							case tc.expOwnDeferred:
								assert.Equal(t, map[string]string{orderBookArgument(shallower, pair): "BTC-USDT"}, tracked.orderBookStates.deferred, "the own book's recovery should be deferred to the next push of its own channel, the deepest subscribed")
							default:
								assert.Empty(t, tracked.orderBookStates.deferred, "no recovery should be deferred")
							}
							_, err := tracked.Websocket.Orderbook.GetOrderbook(pair, asset.Margin)
							assert.ErrorIs(t, err, orderbook.ErrDepthNotFound, "the own book should stay missing")
							assert.Empty(t, relayed(tracked), "no book should be relayed")
						})
					}
				}
			})
		}
	})

	t.Run("ignores an inverse book awaiting a snapshot", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "Setup must not error")
		tracked.Name = t.Name()
		pair := currency.NewBTCUSDT()
		require.NoError(t, tracked.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
			Exchange:          tracked.Name,
			Pair:              pair,
			Asset:             asset.Spot,
			LastUpdateID:      123,
			LastUpdated:       time.Unix(123, 0),
			Bids:              orderbook.Levels{{Price: 99, Amount: 2}},
			Asks:              orderbook.Levels{{Price: 100, Amount: 1}},
			ValidateOrderbook: tracked.ValidateOrderbook,
		}), "LoadSnapshot must not error")
		require.NoError(t, tracked.Websocket.Orderbook.InvalidateOrderbook(pair, asset.Spot), "InvalidateOrderbook must not error")
		marginSub := &subscription.Subscription{Asset: asset.Margin, Pairs: []currency.Pair{pair}, Channel: subscription.OrderbookChannel, QualifiedChannel: `{"channel":"books","instId":"BTC-USDT"}`}
		require.NoError(t, tracked.refreshEquivalentOrderbookSnapshot(t.Context(), marginSub), "an inverse book awaiting a snapshot must not error")
		_, err := tracked.Websocket.Orderbook.GetOrderbook(pair, asset.Margin)
		require.ErrorIs(t, err, orderbook.ErrDepthNotFound, "no margin book must be created")
	})

	t.Run("waits for the pushes applied to its instrument", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "Setup must not error")
		tracked.Name = t.Name()
		instrument := tracked.orderBookStates.lock("BTC-USDT")
		instrument.Unlock()
		marginSub := &subscription.Subscription{Asset: asset.Margin, Pairs: []currency.Pair{currency.NewBTCUSDT()}, Channel: subscription.OrderbookChannel, QualifiedChannel: `{"channel":"books","instId":"BTC-USDT"}`}
		requireWaitsForLock(t, instrument, func() {
			assert.NoError(t, tracked.refreshEquivalentOrderbookSnapshot(t.Context(), marginSub), "refreshEquivalentOrderbookSnapshot should not error")
		})
	})

	t.Run("ignores a missing inverse snapshot", func(t *testing.T) {
		t.Parallel()
		tracked := new(Exchange)
		require.NoError(t, testexch.Setup(tracked), "Setup must not error")
		tracked.Name = t.Name()
		err := tracked.refreshEquivalentOrderbookSnapshot(t.Context(), &subscription.Subscription{
			Asset:            asset.Margin,
			Pairs:            []currency.Pair{currency.NewBTCUSDT()},
			Channel:          subscription.OrderbookChannel,
			QualifiedChannel: `{"channel":"books","instId":"BTC-USDT"}`,
		})
		require.NoError(t, err, "a missing inverse snapshot must not error")
		_, err = tracked.Websocket.Orderbook.GetOrderbook(currency.NewBTCUSDT(), asset.Margin)
		require.ErrorIs(t, err, orderbook.ErrDepthNotFound, "no margin book must be created")
	})

	t.Run("ignores a subscription whose argument names no order book channel or instrument", func(t *testing.T) {
		t.Parallel()
		for name, argument := range map[string]string{
			"another channel":                   `{"channel":"tickers","instId":"BTC-USDT"}`,
			"no instrument":                     `{"channel":"books"}`,
			"an argument which does not decode": `{"channel":`,
			"an argument naming a book and instrument which does not decode":           `{"channel":"books","instId":"BTC-USDT"`,
			"an argument naming a book and instrument with a member of the wrong type": `{"channel":"books","instId":"BTC-USDT","instType":1}`,
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				tracked := new(Exchange)
				require.NoError(t, testexch.Setup(tracked), "Setup must not error")
				tracked.Name = t.Name()
				pair := currency.NewBTCUSDT()
				require.NoError(t, tracked.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
					Exchange:          tracked.Name,
					Pair:              pair,
					Asset:             asset.Spot,
					LastUpdateID:      123,
					LastUpdated:       time.Unix(123, 0),
					Bids:              orderbook.Levels{{Price: 99, Amount: 2}},
					Asks:              orderbook.Levels{{Price: 100, Amount: 1}},
					ValidateOrderbook: tracked.ValidateOrderbook,
				}), "LoadSnapshot must not error")
				marginSub := &subscription.Subscription{Asset: asset.Margin, Pairs: []currency.Pair{pair}, Channel: subscription.OrderbookChannel, QualifiedChannel: argument}
				require.NoError(t, tracked.refreshEquivalentOrderbookSnapshot(t.Context(), marginSub), "refreshEquivalentOrderbookSnapshot must not error")
				_, err := tracked.Websocket.Orderbook.GetOrderbook(pair, asset.Margin)
				assert.ErrorIs(t, err, orderbook.ErrDepthNotFound, "no margin book should be created")
			})
		}
	})

	t.Run("ignores other subscriptions", func(t *testing.T) {
		t.Parallel()
		for _, sub := range []*subscription.Subscription{
			nil,
			{Asset: asset.Spot, Pairs: []currency.Pair{mainPair}, Channel: subscription.TickerChannel},
			{Asset: asset.Spot, Channel: subscription.OrderbookChannel},
			{Asset: asset.PerpetualSwap, Pairs: []currency.Pair{perpetualSwapPair}, Channel: subscription.OrderbookChannel},
		} {
			assert.NoError(t, e.refreshEquivalentOrderbookSnapshot(t.Context(), sub), "a subscription without an equivalent should be ignored")
		}
	})
}

func TestRefreshRelayedOrderbooks(t *testing.T) {
	t.Parallel()
	otherPair := currency.NewPairWithDelimiter("ETH", "USDT", currency.DashDelimiter)
	// loaded returns an exchange holding the books of an asset's pairs, which
	// its subscriptions to the books channel keep
	loaded := func(t *testing.T, a asset.Item, pairs ...currency.Pair) *Exchange {
		t.Helper()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		conn := &subscriptionRecorderConnection{subscriptions: subscription.NewStore()}
		require.NoError(t, ex.Websocket.TrackTestConnection(publicConnection, conn), "TrackTestConnection must not error")
		for _, pair := range pairs {
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, &subscription.Subscription{Asset: a, Pairs: currency.Pairs{pair}, Channel: channelOrderBooks, QualifiedChannel: orderBookArgument(channelOrderBooks, pair)}), "AddSuccessfulSubscriptions must not error")
			require.NoError(t, ex.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
				Exchange:     ex.Name,
				Pair:         pair,
				Asset:        a,
				LastUpdateID: 7,
				LastUpdated:  time.Unix(7, 0),
				Bids:         orderbook.Levels{{Price: 99, Amount: 2}},
				Asks:         orderbook.Levels{{Price: 100, Amount: 1}},
			}), "LoadSnapshot must not error")
			ex.orderBookStates.load(pair.String(), channelOrderBooks, "", false)
			ex.orderBookStates.loadBooks(pair.String(), channelOrderBooks, time.Unix(7, 0), []asset.Item{a}, nil)
		}
		relayed(ex)
		return ex
	}
	exp := &orderbook.Book{LastUpdateID: 7, LastUpdated: time.Unix(7, 0), Bids: orderbook.Levels{{Price: 99, Amount: 2}}, Asks: orderbook.Levels{{Price: 100, Amount: 1}}}

	t.Run("copies the equivalent asset's book to a subscription relayed alone", func(t *testing.T) {
		t.Parallel()
		for _, target := range []asset.Item{asset.Spot, asset.Margin} {
			for _, shallower := range []string{channelOrderBooksRPI, channelOrderBooks50TBT, channelOrderBooks5, channelBBOTBT} {
				t.Run(target.String()+" "+shallower, func(t *testing.T) {
					t.Parallel()
					inverse := asset.Spot
					if target == asset.Spot {
						inverse = asset.Margin
					}
					ex := loaded(t, inverse, mainPair)
					sub := &subscription.Subscription{Asset: target, Pairs: currency.Pairs{mainPair}, Channel: shallower, QualifiedChannel: orderBookArgument(shallower, mainPair)}
					require.NoError(t, ex.refreshRelayedOrderbooks(t.Context(), subscription.List{sub}, nil), "refreshRelayedOrderbooks must not error")
					assert.Equal(t, exp, bookTop(t, ex, mainPair, target, 1), "the book should take its equivalent's")
					assert.Equal(t, ex.orderBookStates.records["BTC-USDT"][inverse], ex.orderBookStates.records["BTC-USDT"][target], "the book should take its equivalent's record, so the books channel's updates continue it")
					assert.Len(t, relayed(ex), 1, "the copy should be relayed")
				})
			}
		}
	})

	t.Run("copies no book for other subscriptions or from an equivalent holding none", func(t *testing.T) {
		t.Parallel()
		for name, sub := range map[string]*subscription.Subscription{
			"a subscription to the channel keeping the book":          {Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, Channel: channelOrderBooks, QualifiedChannel: orderBookArgument(channelOrderBooks, mainPair)},
			"a subscription to a deeper channel":                      {Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, Channel: channelOrderBooksTBT, QualifiedChannel: orderBookArgument(channelOrderBooksTBT, mainPair)},
			"a subscription relayed alone for another instrument":     {Asset: asset.Margin, Pairs: currency.Pairs{otherPair}, Channel: channelOrderBooks5, QualifiedChannel: orderBookArgument(channelOrderBooks5, otherPair)},
			"a swap subscription":                                     {Asset: asset.PerpetualSwap, Pairs: currency.Pairs{perpetualSwapPair}, Channel: channelOrderBooks5, QualifiedChannel: orderBookArgument(channelOrderBooks5, perpetualSwapPair)},
			"a subscription to another channel":                       {Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, Channel: subscription.TickerChannel, QualifiedChannel: `{"channel":"tickers","instId":"BTC-USDT"}`},
			"a subscription naming no instrument":                     {Asset: asset.Margin, Channel: channelOrderBooks5, QualifiedChannel: `{"channel":"books5"}`},
			"a subscription whose argument does not decode":           {Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, Channel: channelOrderBooks5, QualifiedChannel: `{"channel":`},
			"a spread subscription":                                   {Asset: asset.Spread, Pairs: currency.Pairs{spreadPair}, Channel: channelSpreadOrderBooks5, QualifiedChannel: orderBookArgument(channelSpreadOrderBooks5, spreadPair)},
			"no subscription":                                         nil,
			"a subscription relayed alone whose asset holds the book": {Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, Channel: channelOrderBooks5, QualifiedChannel: orderBookArgument(channelOrderBooks5, mainPair)},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ex := loaded(t, asset.Spot, mainPair)
				require.NoError(t, ex.refreshRelayedOrderbooks(t.Context(), subscription.List{sub}, nil), "refreshRelayedOrderbooks must not error")
				_, err := ex.Websocket.Orderbook.GetOrderbook(mainPair, asset.Margin)
				assert.ErrorIs(t, err, orderbook.ErrDepthNotFound, "the margin book should stay missing")
				assert.Equal(t, exp, bookTop(t, ex, mainPair, asset.Spot, 1), "the spot book should stay as it was")
				assert.Empty(t, relayed(ex), "no book should be relayed")
			})
		}
	})

	t.Run("copies the equivalent asset's book to a subscription whose argument its connection served before it", func(t *testing.T) {
		t.Parallel()
		for name, tc := range map[string]struct {
			served    SubscriptionArgument
			shared    bool
			expCopied bool
		}{
			"its argument": {served: SubscriptionArgument{Channel: channelOrderBooks, InstrumentID: mainPair}, expCopied: true},
			"its argument, after the equivalent asset's subscription to it": {served: SubscriptionArgument{Channel: channelOrderBooks, InstrumentID: mainPair}, shared: true, expCopied: true},
			"another argument": {served: SubscriptionArgument{Channel: channelOrderBooks, InstrumentID: otherPair}},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ex := loaded(t, asset.Spot, mainPair)
				sub := &subscription.Subscription{Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, Channel: channelOrderBooks, QualifiedChannel: orderBookArgument(channelOrderBooks, mainPair)}
				subs := subscription.List{sub}
				if tc.shared {
					subs = subscription.List{{Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, Channel: channelOrderBooks, QualifiedChannel: sub.QualifiedChannel}, sub}
				}
				require.NoError(t, ex.refreshRelayedOrderbooks(t.Context(), subs, map[SubscriptionArgument]bool{tc.served: true}), "refreshRelayedOrderbooks must not error")
				if !tc.expCopied {
					_, err := ex.Websocket.Orderbook.GetOrderbook(mainPair, asset.Margin)
					assert.ErrorIs(t, err, orderbook.ErrDepthNotFound, "the margin book should stay missing")
					assert.Empty(t, relayed(ex), "no book should be relayed")
					return
				}
				assert.Equal(t, exp, bookTop(t, ex, mainPair, asset.Margin, 1), "the margin book should take the spot book")
				assert.Len(t, relayed(ex), 1, "the copy should be relayed")
			})
		}
	})

	t.Run("refreshes each asset's subscription to an instrument relayed alone in one batch", func(t *testing.T) {
		t.Parallel()
		spot := &subscription.Subscription{Asset: asset.Spot, Pairs: currency.Pairs{mainPair}, Channel: channelOrderBooks5, QualifiedChannel: orderBookArgument(channelOrderBooks5, mainPair)}
		margin := &subscription.Subscription{Asset: asset.Margin, Pairs: currency.Pairs{mainPair}, Channel: channelBBOTBT, QualifiedChannel: orderBookArgument(channelBBOTBT, mainPair)}
		for name, subs := range map[string]subscription.List{
			"spot first":   {spot, margin},
			"margin first": {margin, spot},
		} {
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				ex := loaded(t, asset.Spot, mainPair)
				require.NoError(t, ex.refreshRelayedOrderbooks(t.Context(), subs, nil), "refreshRelayedOrderbooks must not error")
				assert.Equal(t, exp, bookTop(t, ex, mainPair, asset.Margin, 1), "the margin book should take the spot book")
				assert.Equal(t, exp, bookTop(t, ex, mainPair, asset.Spot, 1), "the spot book should stay as it was")
				assert.Len(t, relayed(ex), 1, "only the margin copy should be relayed")
			})
		}
	})

	t.Run("refreshes every subscription relayed alone, returning the errors relaying their copies", func(t *testing.T) {
		t.Parallel()
		ex := loaded(t, asset.Spot, mainPair, otherPair)
		for len(ex.Websocket.DataHandler.C) < cap(ex.Websocket.DataHandler.C) {
			require.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), struct{}{}), "DataHandler must accept the saturation payload")
		}
		pairs := []currency.Pair{mainPair, otherPair}
		subs := make(subscription.List, 0, len(pairs))
		for _, pair := range pairs {
			subs = append(subs, &subscription.Subscription{Asset: asset.Margin, Pairs: currency.Pairs{pair}, Channel: channelOrderBooks5, QualifiedChannel: orderBookArgument(channelOrderBooks5, pair)})
		}
		require.ErrorContains(t, ex.refreshRelayedOrderbooks(t.Context(), subs, nil), "channel buffer is full", "refreshRelayedOrderbooks must return the error relaying a copy")
		for _, pair := range pairs {
			assert.Equalf(t, exp, bookTop(t, ex, pair, asset.Margin, 1), "the margin book of %s should hold the copy its relay failed to publish", pair)
		}
	})
}

func TestInstrumentOrderBookSubscription(t *testing.T) {
	t.Parallel()
	for _, channel := range orderBookDepthChannels {
		t.Run(channel, func(t *testing.T) {
			t.Parallel()
			got, pair, ok := instrumentOrderBookSubscription(&subscription.Subscription{QualifiedChannel: orderBookArgument(channel, mainPair)})
			require.True(t, ok, "an order book channel naming an instrument must be returned")
			assert.Equal(t, channel, got, "the channel should be returned")
			assert.Equal(t, mainPair, pair, "the instrument should be returned")
		})
	}
	for name, argument := range map[string]string{
		"a channel which is not an order book":       `{"channel":"tickers","instId":"BTC-USDT"}`,
		"a spread's order book channel":              `{"channel":"sprd-books5","sprdId":"BTC-USDT_BTC-USDT-SWAP"}`,
		"an order book channel naming a spread":      `{"channel":"books5","sprdId":"BTC-USDT_BTC-USDT-SWAP"}`,
		"an order book channel naming no instrument": `{"channel":"books5"}`,
		"an argument which does not decode":          `{"channel":`,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			channel, pair, ok := instrumentOrderBookSubscription(&subscription.Subscription{QualifiedChannel: argument})
			assert.False(t, ok, "the argument should not be returned as an instrument's order book")
			assert.Empty(t, channel, "no channel should be returned")
			assert.Equal(t, currency.EMPTYPAIR, pair, "no instrument should be returned")
		})
	}
}

// spreadPublicTradesJSON is a docs push example: no spread trade was pushed while capturing
const spreadPublicTradesJSON = `{"arg":{"channel":"sprd-public-trades", "sprdId": "BTC-USDT_BTC-USDT-SWAP" }, "data": [ { "sprdId": "BTC-USDT_BTC-USDT-SWAP", "tradeId": "2499206329160695808", "px": "-10", "sz": "0.001", "side": "sell", "ts": "1726801105519"}]}`

func TestWebsocketProcessSpreadPublicTrades(t *testing.T) {
	t.Parallel()

	t.Run("public spread trades decode", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.SetTradeFeedStatus(true)
		require.NoError(t, ex.wsProcessSpreadPublicTrades(t.Context(), []byte(spreadPublicTradesJSON)), "wsProcessSpreadPublicTrades must not error")
		exp := []any{trade.Data{
			TID: "2499206329160695808", Exchange: ex.Name, CurrencyPair: spreadPair, AssetType: asset.Spread,
			Side: order.Sell, Price: -10, Amount: 0.001, Timestamp: time.UnixMilli(1726801105519),
		}}
		assert.Equal(t, exp, relayed(ex), "the push should relay its trade with its negative price")
	})

	t.Run("honours the save trade data gate", func(t *testing.T) {
		t.Parallel()
		// The zero size trade is rejected by the trade buffer, which shows
		// whether the buffer was reached. The database is only configured,
		// never connected: the rejected trade never enters the buffer.
		zeroSize := strings.Replace(spreadPublicTradesJSON, `"sz": "0.001"`, `"sz": "0"`, 1)
		require.NotEqual(t, spreadPublicTradesJSON, zeroSize, "the zero size replacement must find its fixture anchor")
		for _, tc := range []struct {
			name       string
			save       bool
			push       string
			expErr     string
			wantAnyErr bool
		}{
			{name: "saving off", save: false, push: zeroSize},
			{name: "saving on", save: true, push: zeroSize, expErr: "received invalid trade data"},
			// The decoder's message differs per JSON backend (stdlib vs sonic),
			// so only the presence of the error is pinned for the malformed push.
			{name: "malformed push with saving on", save: true, push: "{", wantAnyErr: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Test instance Setup must not error")
				ex.SetTradeFeedStatus(false)
				ex.SetSaveTradeDataStatus(tc.save)
				err := ex.wsProcessSpreadPublicTrades(t.Context(), []byte(tc.push))
				switch {
				case tc.wantAnyErr:
					assert.Error(t, err, "a malformed push should report its decode error")
				case tc.expErr == "":
					assert.NoError(t, err, "a push with trade saving off should not reach the trade buffer")
				default:
					assert.ErrorContains(t, err, tc.expErr, "the push should report the expected error")
				}
			})
		}
	})

	t.Run("malformed push returns an error", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.SetTradeFeedStatus(true)
		assert.Error(t, ex.wsProcessSpreadPublicTrades(t.Context(), []byte(`{"data":`)), "wsProcessSpreadPublicTrades should report a malformed push")
	})
}

func TestWebsocketProcessSpreadTickers(t *testing.T) {
	t.Parallel()

	t.Run("live capture", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		handleFixture(t, ex, "sprd-tickers")
		exp := []any{[]ticker.Price{{
			Last: -30.5, High: -30.5, Low: -30.5, Bid: -64.2, BidSize: 0.2297, Ask: -8.7, AskSize: 2.7299, Open: -30.5,
			Pair: spreadPair, ExchangeName: ex.Name, AssetType: asset.Spread, LastUpdated: time.UnixMilli(1795405201579),
		}}}
		assert.Equal(t, exp, relayed(ex), "the spread ticker should be processed and relayed")
	})

	t.Run("maps the 24 hour figures", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		require.NoError(t, ex.wsProcessSpreadTickers(t.Context(), []byte(`{"arg":{"channel":"sprd-tickers", "sprdId": "BTC-USDT_BTC-USDT-SWAP" }, "data": [ { "sprdId": "BTC-USDT_BTC-USDT-SWAP", "last": "4", "lastSz": "0.01", "askPx": "19.7", "askSz": "5.79", "bidPx": "5.9", "bidSz": "5.79", "open24h": "-7", "high24h": "19.6", "low24h": "-7", "vol24h": "9.87", "ts": "1715247061026"}]}`)), "wsProcessSpreadTickers must not error")
		exp := []any{[]ticker.Price{{
			Last: 4, High: 19.6, Low: -7, Bid: 5.9, BidSize: 5.79, Ask: 19.7, AskSize: 5.79, Open: -7,
			Pair: spreadPair, ExchangeName: ex.Name, AssetType: asset.Spread, LastUpdated: time.UnixMilli(1715247061026),
		}}}
		assert.Equal(t, exp, relayed(ex), "the 24 hour figures should map, without the volume")
	})

	t.Run("empty data relays nothing", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		require.NoError(t, ex.wsProcessSpreadTickers(t.Context(), []byte(`{"arg":{"channel":"sprd-tickers","sprdId":"BTC-USDT_BTC-USDT-SWAP"},"data":[]}`)), "wsProcessSpreadTickers must not error for empty data")
		assert.Empty(t, ex.Websocket.DataHandler.C, "wsProcessSpreadTickers should not relay an empty batch")
	})

	t.Run("a ticker which fails processing is not relayed", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		ex.Name = t.Name()
		require.Error(t, ex.wsProcessSpreadTickers(t.Context(), []byte(`{"arg":{"channel":"sprd-tickers","sprdId":"BTC-USDT_BTC-USDT-SWAP"},"data":[{"sprdId":"","last":"1"}]}`)), "a ticker without a spread must fail processing")
		assert.Empty(t, ex.Websocket.DataHandler.C, "a ticker which fails processing should not be relayed")
	})

	t.Run("malformed push returns an error", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		assert.Error(t, ex.wsProcessSpreadTickers(t.Context(), []byte(`{"data":`)), "wsProcessSpreadTickers should report a malformed push")
	})
}

func TestWebsocketProcessSpreadCandles(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "Setup must not error")
	ex.cacheSpreads([]SpreadInstrumentResponse{{SpreadID: spreadPair, BaseCurrency: currency.BTC, SizeCurrency: currency.BTC, QuoteCurrency: currency.USDT}})
	handleFixture(t, ex, "sprd-candle1m")
	exp := []any{kline.Item{
		Exchange: ex.Name,
		Pair:     spreadPair,
		Asset:    asset.Spread,
		Interval: kline.OneMin,
		Candles:  []kline.Candle{{Time: time.UnixMilli(1795405200000), Open: -30.5, High: -30.5, Low: -30.5, Close: -30.5}},
	}}
	assert.Equal(t, exp, relayed(ex), "the spread candlestick should be relayed")

	require.ErrorIs(t, ex.wsProcessSpreadCandles(t.Context(), []byte(`{"arg":{"channel":"sprd-candle1m","sprdId":"BTC-USDT_BTC-USDT-SWAP"},"data":[]}`)), kline.ErrNoTimeSeriesDataToConvert, "an empty push must error")
	require.ErrorIs(t, ex.wsProcessSpreadCandles(t.Context(), []byte(`{"arg":{"channel":"sprd-candle1Y","sprdId":"BTC-USDT_BTC-USDT-SWAP"},"data":[["1795405200000","1","1","1","1","1","0"]]}`)), kline.ErrInvalidInterval, "an undocumented interval must error")

	inversePush := []byte(`{"arg":{"channel":"sprd-candle1m","sprdId":"BTC-USD-SWAP_BTC-USD-261225"},"data":[["1795405200000","10","12","9","11","220040","0"]]}`)
	inverseItem := kline.Item{
		Exchange: ex.Name,
		Pair:     inverseSpreadPair,
		Asset:    asset.Spread,
		Interval: kline.OneMin,
		Candles:  []kline.Candle{{Time: time.UnixMilli(1795405200000), Open: 10, High: 12, Low: 9, Close: 11, QuoteVolume: 220040}},
	}

	t.Run("gives the volume in the spread's size currency", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			push []byte
			exp  kline.Item
		}{
			{
				name: "linear spread",
				push: []byte(`{"arg":{"channel":"sprd-candle1m","sprdId":"BTC-USDT_BTC-USDT-SWAP"},"data":[["1795405200000","-30.5","-30","-31","-30","1.25","0"]]}`),
				exp: kline.Item{
					Exchange: ex.Name,
					Pair:     spreadPair,
					Asset:    asset.Spread,
					Interval: kline.OneMin,
					Candles:  []kline.Candle{{Time: time.UnixMilli(1795405200000), Open: -30.5, High: -30, Low: -31, Close: -30, Volume: 1.25}},
				},
			},
			{name: "inverse spread", push: inversePush, exp: inverseItem},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Setup must not error")
				ex.cacheSpreads([]SpreadInstrumentResponse{
					{SpreadID: spreadPair, BaseCurrency: currency.BTC, SizeCurrency: currency.BTC, QuoteCurrency: currency.USDT},
					{SpreadID: inverseSpreadPair, BaseCurrency: currency.BTC, SizeCurrency: currency.USD, QuoteCurrency: currency.USD},
				})
				require.NoError(t, ex.wsProcessSpreadCandles(t.Context(), tc.push), "wsProcessSpreadCandles must not error")
				assert.Equal(t, []any{tc.exp}, relayed(ex), "the candle should be relayed with its volume in the spread's size currency")
			})
		}
	})

	t.Run("relays no candle of a spread whose listing was not read", func(t *testing.T) {
		t.Parallel()
		ex := newMockExchange(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			t.Errorf("unexpected request for %s", r.URL)
			http.NotFound(w, r)
		}))
		assert.ErrorIs(t, ex.wsProcessSpreadCandles(t.Context(), inversePush), errSpreadListingNotRead, "wsProcessSpreadCandles should report a spread whose listing was not read")
		assert.Empty(t, relayed(ex), "no candle should be relayed")
	})

	t.Run("malformed push returns an error", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		assert.Error(t, ex.wsProcessSpreadCandles(t.Context(), []byte(`{"data":`)), "wsProcessSpreadCandles should report a malformed push")
	})
}

func TestWebsocketProcessInstruments(t *testing.T) {
	t.Parallel()

	t.Run("live captures cache the instrument ID codes", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		handleFixture(t, ex, "instruments")
		assert.EqualValues(t, 577809, ex.getInstrumentIDCode("BTC-USD_UM-261123-61800-C"), "the option's instrument ID code should be cached")
		assert.EqualValues(t, 577779, ex.getInstrumentIDCode("BTC-UPDOWN-5MIN-261123-1135-1140"), "the event contract's instrument ID code should be cached")
		got := relayed(ex)
		require.Len(t, got, 2, "both pushes must be relayed")
		push, ok := got[0].(*WebsocketInstrumentsPush)
		require.True(t, ok, "the instruments push must be relayed with its type")
		assert.Equal(t, SubscriptionArgument{Channel: channelInstruments, InstrumentType: instTypeOption}, push.Argument, "the push should keep its argument")
		require.NotEmpty(t, push.Data, "the push must carry its instruments")
		assert.Equal(t, currency.NewPairWithDelimiter("BTC", "USD_UM-261123-61800-C", currency.DashDelimiter), push.Data[0].InstrumentID, "the instrument should decode")
	})

	t.Run("instruments push caches ID codes", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Test instance Setup must not error")
		push := []byte(`{"arg":{"channel":"instruments","instType":"SPOT"},"data":[{"instType":"SPOT","instId":"NEW-USDT","instIdCode":4242}]}`)
		require.NoError(t, ex.wsHandleData(t.Context(), nil, push), "an instruments push must not error")
		assert.EqualValues(t, 4242, ex.getInstrumentIDCode("NEW-USDT"), "the pushed instrument's ID code should be cached")
	})

	t.Run("full relay still updates the code cache", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name string
			code string
			want uint64
		}{
			{name: "new code replaces the old code", code: "4242", want: 4242},
			{name: "null code invalidates the old code", code: "null"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				ex := new(Exchange)
				require.NoError(t, testexch.Setup(ex), "Test instance Setup must not error")
				ex.cacheInstrumentPush([]InstrumentResponse{{InstrumentID: mainPair, InstrumentIDCode: 123}})
				for range cap(ex.Websocket.DataHandler.C) {
					require.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), nil), "prefilling the relay must not error")
				}
				push := []byte(`{"arg":{"channel":"instruments","instType":"SPOT"},"data":[{"instType":"SPOT","instId":"BTC-USDT","instIdCode":` + tc.code + `}]}`)
				require.Error(t, ex.wsHandleData(t.Context(), nil, push), "a full relay must report its delivery error")
				assert.Equal(t, tc.want, ex.getInstrumentIDCode("BTC-USDT"), "the cache should reflect the received push even when relay delivery fails")
			})
		}
	})

	t.Run("malformed push", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "Setup must not error")
		require.Error(t, ex.wsProcessInstruments(t.Context(), []byte(`{"data":[{"instIdCode":"x"}]}`)), "a malformed push must error")
		assert.Empty(t, ex.Websocket.DataHandler.C, "a malformed push should not be relayed")
	})
}
