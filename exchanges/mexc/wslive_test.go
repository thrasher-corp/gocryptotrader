//go:build mock_test_off

package mexc

import (
	"fmt"
	"os"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/kline"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
)

// websocketLiveClockSkew bounds how far a push's send time may stray from the local clock
const websocketLiveClockSkew = 10 * time.Second

// websocketLiveWindow returns how long a live websocket test listens: fallback, unless MEXC_LIVE_WINDOW_SEC sets it
func websocketLiveWindow(t *testing.T, fallback time.Duration) time.Duration {
	t.Helper()
	v := os.Getenv("MEXC_LIVE_WINDOW_SEC")
	if v == "" {
		return fallback
	}
	seconds, err := strconv.Atoi(v)
	require.NoError(t, err, "MEXC_LIVE_WINDOW_SEC must be an integer")
	return time.Duration(seconds) * time.Second
}

// websocketLiveSubscribe subscribes ex's public spot connection to subs, after discarding what the relay holds, so that
// the test reads only the pushes of its own subscriptions
func websocketLiveSubscribe(t *testing.T, ex *Exchange, subs subscription.List) {
	t.Helper()
	require.NotEmpty(t, subs, "the subscriptions must be generated")
	conn, err := ex.Websocket.GetConnection(asset.Spot)
	require.NoError(t, err, "GetConnection must not error")
	drainData(t, ex)
	require.NoError(t, ex.Subscribe(t.Context(), conn, subs), "Subscribe must not error")
}

// TestLiveSpotTickerFlow subscribes the public spot channels on the live venue and checks the tickers and books they
// relay, as a ticker that never arrives raises no error
func TestLiveSpotTickerFlow(t *testing.T) {
	window := websocketLiveWindow(t, time.Minute)
	ex := newLiveWebsocketExchange(t, livePublic)
	all, err := defaultSubscriptions.Clone().ExpandTemplates(ex)
	require.NoError(t, err, "ExpandTemplates must not error")
	var subs subscription.List
	for _, s := range all {
		if s.Asset == asset.Spot && !s.Authenticated {
			subs = append(subs, s)
		}
	}
	start := time.Now()
	websocketLiveSubscribe(t, ex, subs)

	// Each check stops at its first failure, so a broken feed reports one value rather than every push in the window
	tickerValid := func(tick *ticker.Price) bool {
		ok := assert.Equal(t, ex.Name, tick.ExchangeName, "the ticker should name the exchange") &&
			assert.Truef(t, tick.Pair.Equal(spotTradablePair), "the ticker should be for %s, not %s", spotTradablePair, tick.Pair) &&
			assert.Equal(t, asset.Spot, tick.AssetType, "the ticker should be a spot ticker") &&
			assert.WithinRange(t, tick.LastUpdated, start.Add(-websocketLiveClockSkew), time.Now().Add(websocketLiveClockSkew), "the ticker should be stamped with a current send time")
		for name, v := range map[string]float64{
			"bid": tick.Bid, "bid size": tick.BidSize, "ask": tick.Ask, "ask size": tick.AskSize, "last": tick.Last,
			"high": tick.High, "low": tick.Low, "base volume": tick.BaseVolume, "quote volume": tick.QuoteVolume,
		} {
			ok = ok && assert.GreaterOrEqualf(t, v, 0.0, "the ticker's %s should not be negative", name)
		}
		if tick.Bid > 0 && tick.Ask > 0 {
			ok = ok && assert.LessOrEqual(t, tick.Bid, tick.Ask, "the best bid should not exceed the best ask")
		}
		if tick.Low > 0 && tick.High > 0 {
			ok = ok && assert.LessOrEqual(t, tick.Low, tick.High, "the low should not exceed the high")
		}
		return ok
	}
	bookValid := func(book *orderbook.Book) bool {
		ok := assert.Equal(t, ex.Name, book.Exchange, "the book should name the exchange") &&
			assert.Truef(t, book.Pair.Equal(spotTradablePair), "the book should be for %s, not %s", spotTradablePair, book.Pair) &&
			assert.Equal(t, asset.Spot, book.Asset, "the book should be a spot book") &&
			assert.WithinRange(t, book.LastUpdated, start.Add(-websocketLiveClockSkew), time.Now().Add(websocketLiveClockSkew), "the book should be stamped with a current send time") &&
			assert.Positive(t, book.LastUpdateID, "the book should carry the push's version") &&
			assert.NotEmpty(t, book.Bids, "the book should hold bids") &&
			assert.NotEmpty(t, book.Asks, "the book should hold asks") &&
			assert.LessOrEqual(t, len(book.Bids), 20, "the book should hold no more bids than the 20 levels subscribed") &&
			assert.LessOrEqual(t, len(book.Asks), 20, "the book should hold no more asks than the 20 levels subscribed") &&
			assert.LessOrEqual(t, book.Bids[0].Price, book.Asks[0].Price, "the best bid should not exceed the best ask")
		for side, levels := range map[string]orderbook.Levels{"bid": book.Bids, "ask": book.Asks} {
			for i, l := range levels {
				ok = ok && assert.Positivef(t, l.Price, "each %s price should be positive", side) &&
					assert.Positivef(t, l.Amount, "each %s amount should be positive", side)
				if i > 0 && side == "bid" {
					ok = ok && assert.Less(t, l.Price, levels[i-1].Price, "the bids should fall in price from the best")
				}
				if i > 0 && side == "ask" {
					ok = ok && assert.Greater(t, l.Price, levels[i-1].Price, "the asks should rise in price from the best")
				}
			}
		}
		return ok
	}

	// The books are read from the depth store, as the orderbook manager relays to the data handler the websocket was set
	// up with, not the one SetupWebsocket swaps in
	var lastBook time.Time
	bookPoll := time.NewTicker(100 * time.Millisecond)
	defer bookPoll.Stop()
	var tickers, tickersWithBBO, tickersWithLast, bookUpdates int
	deadline := time.After(window)
collect:
	for {
		select {
		case <-deadline:
			break collect
		case <-bookPoll.C:
			book, err := orderbook.Get(ex.Name, spotTradablePair, asset.Spot)
			if err != nil || !book.LastUpdated.After(lastBook) {
				continue
			}
			lastBook = book.LastUpdated
			bookUpdates++
			if !bookValid(book) {
				break collect
			}
		case p := <-ex.Websocket.DataHandler.C:
			tick, ok := p.Data.(*ticker.Price)
			if !ok {
				continue
			}
			tickers++
			if tick.Bid > 0 && tick.Ask > 0 {
				tickersWithBBO++
			}
			if tick.Last > 0 {
				tickersWithLast++
			}
			if !tickerValid(tick) {
				break collect
			}
		}
	}
	t.Logf("over %s: %d tickers (%d with a bid and ask, %d with a last price), %d orderbook updates", window, tickers, tickersWithBBO, tickersWithLast, bookUpdates)
	assert.Positive(t, tickersWithBBO, "a ticker with a positive best bid and ask should arrive")
	assert.Positive(t, tickersWithLast, "a ticker with a positive last price should arrive")
	assert.Positive(t, bookUpdates, "the book should be updated")
}

// TestLiveSpotKlineTimestamp subscribes the live one-minute candles and checks the forming candle relayed: MEXC sends
// its window in seconds, which read as milliseconds would stamp it near the Unix epoch
func TestLiveSpotKlineTimestamp(t *testing.T) {
	ex := newLiveWebsocketExchange(t, livePublic)
	subs, err := subscription.List{{Enabled: true, Asset: asset.Spot, Channel: subscription.CandlesChannel, Interval: kline.OneMin}}.ExpandTemplates(ex)
	require.NoError(t, err, "ExpandTemplates must not error")
	start := time.Now()
	websocketLiveSubscribe(t, ex, subs)

	deadline := time.After(90 * time.Second)
	for {
		select {
		case <-deadline:
			require.Fail(t, "a candle must arrive within the window")
		case p := <-ex.Websocket.DataHandler.C:
			item, ok := p.Data.(kline.Item)
			if !ok {
				continue
			}
			received := time.Now()
			assert.Equal(t, ex.Name, item.Exchange, "the candles should name the exchange")
			assert.Truef(t, item.Pair.Equal(spotTradablePair), "the candles should be for %s, not %s", spotTradablePair, item.Pair)
			assert.Equal(t, asset.Spot, item.Asset, "the candles should be spot candles")
			assert.Equal(t, kline.OneMin, item.Interval, "the candles should be of the interval subscribed")
			require.Len(t, item.Candles, 1, "a push must relay one candle")
			c := item.Candles[0]
			t.Logf("candle time: %s (now %s)", c.Time.UTC(), received.UTC())
			assert.Equal(t, c.Time.Truncate(time.Minute), c.Time, "the candle should open on a whole minute")
			assert.WithinRange(t, c.Time, start.Add(-time.Minute-websocketLiveClockSkew), received.Add(websocketLiveClockSkew), "the forming candle should have opened within the last minute")
			assert.Positive(t, c.Low, "the low should be positive")
			assert.LessOrEqual(t, c.Low, min(c.Open, c.Close), "the low should not exceed the open or close")
			assert.GreaterOrEqual(t, c.High, max(c.Open, c.Close), "the high should not be below the open or close")
			assert.GreaterOrEqual(t, c.Volume, 0.0, "the volume should not be negative")
			assert.Equal(t, kline.PartialCandle, c.ValidationIssues, "the candle should be marked as still forming")
			return
		}
	}
}

// TestLiveSpotPrivateSubscriptions subscribes the private spot channels on the live venue. It places no order, so it
// checks the venue accepts the channels rather than what they push
func TestLiveSpotPrivateSubscriptions(t *testing.T) {
	sharedtestvalues.SkipTestIfCredentialsUnset(t, e)
	// A refused key then fails here, rather than as a refused subscription
	listenKey := websocketLiveListenKey(t, e)
	assert.True(t, slices.Contains(websocketLiveListenKeys(t.Context(), t, e), listenKey), "the generated listen key should be valid")

	ex := newLiveWebsocketExchange(t, liveReadOnly)
	require.True(t, ex.Websocket.CanUseAuthenticatedEndpoints(), "the authenticated websocket must be usable")
	conn, err := ex.Websocket.GetConnection(privateConnection)
	require.NoError(t, err, "GetConnection must not error")
	all, err := defaultSubscriptions.Clone().ExpandTemplates(ex)
	require.NoError(t, err, "ExpandTemplates must not error")
	var subs subscription.List
	var qualified []string
	for _, s := range all {
		if s.Asset == asset.Spot && s.Authenticated {
			subs = append(subs, s)
			qualified = append(qualified, s.QualifiedChannel)
		}
	}
	require.ElementsMatch(t, []string{"spot@" + channelAccountV3, "spot@" + channelPrivateDealsV3, "spot@" + channelPrivateOrdersAPI}, qualified, "the spot defaults must declare the account, deals and orders channels")
	require.NoError(t, ex.Subscribe(t.Context(), conn, subs), "Subscribe must not error")
	for _, s := range subs {
		assert.Equalf(t, subscription.SubscribedState, s.State(), "%s should be subscribed", s.QualifiedChannel)
		assert.Samef(t, s, ex.Websocket.GetSubscription(s), "%s should be stored", s.QualifiedChannel)
	}

	// Logged rather than asserted, as the account pushes only on activity: trade during a longer MEXC_LIVE_WINDOW_SEC to
	// see the pushes
	window := websocketLiveWindow(t, 15*time.Second)
	drainData(t, ex)
	counts := map[string]int{}
	deadline := time.After(window)
collect:
	for {
		select {
		case <-deadline:
			break collect
		case p := <-ex.Websocket.DataHandler.C:
			counts[fmt.Sprintf("%T", p.Data)]++
		}
	}
	if len(counts) == 0 {
		t.Logf("over %s: no pushes, as expected of an idle account", window)
	}
	for typ, n := range counts {
		t.Logf("over %s: %d x %s", window, n, typ)
	}
}
