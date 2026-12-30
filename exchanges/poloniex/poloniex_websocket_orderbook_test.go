package poloniex

import (
	"context"
	"fmt"
	"testing"
	"testing/synctest"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
)

func TestLoadBook(t *testing.T) {
	t.Parallel()
	for _, venue := range []struct {
		asset  asset.Item
		pair   currency.Pair
		handle func(*Exchange, context.Context, websocket.Connection, []byte) error
		push   string
	}{
		{
			asset:  asset.Spot,
			pair:   currency.NewPairWithDelimiter("BTC", "USDT", "_"),
			handle: (*Exchange).wsHandleData,
			push:   `{"channel":"book","data":[{"symbol":"BTC_USDT","createTime":1694469187686,"asks":[["103","1"]],"bids":[["102","4"]],"id":100,"ts":1694469187733}]}`,
		},
		{
			asset:  asset.Futures,
			pair:   currency.NewPairWithDelimiter("BTC", "USDT_PERP", "_"),
			handle: (*Exchange).wsFuturesHandleData,
			push:   `{"channel":"book","data":[{"asks":[["103","1"]],"bids":[["102","4"]],"id":100,"ts":1765921828543,"s":"BTC_USDT_PERP","cT":1765921827839}]}`,
		},
	} {
		for _, tc := range []struct {
			name    string
			channel string
			pair    currency.Pair
			loaded  bool
		}{
			{name: "book subscription only", channel: "book", pair: venue.pair, loaded: true},
			{name: "level 2 subscription", channel: "book_lv2", pair: venue.pair},
			{name: "level 2 subscription for another pair", channel: "book_lv2", pair: currency.NewBTCUSD(), loaded: true},
		} {
			t.Run(venue.asset.String()+" "+tc.name, func(t *testing.T) {
				t.Parallel()
				ex := newTestExchange(t)
				require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(nil, &subscription.Subscription{Asset: venue.asset, QualifiedChannel: tc.channel, Pairs: currency.Pairs{tc.pair}}), "AddSuccessfulSubscriptions must not error")
				require.NoError(t, venue.handle(ex, t.Context(), nil, []byte(venue.push)), "a book push must not error")
				_, err := ex.Websocket.Orderbook.LastUpdateID(venue.pair, venue.asset)
				if tc.loaded {
					assert.NoError(t, err, "loadBook should load a book that no level 2 subscription maintains")
				} else {
					assert.ErrorIs(t, err, orderbook.ErrDepthNotFound, "loadBook should leave a level 2 book alone")
				}
			})
		}
	}
}

func TestApplyLevel2Update(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		noBook     bool
		invalid    bool
		pair       currency.Pair
		previousID int64
		asks       orderbook.Levels
		err        error
		lastID     int64 // Zero when the book should be left without a usable snapshot
		refreshes  bool
	}{
		{name: "next update", pair: currency.NewBTCUSDT(), previousID: 100, asks: orderbook.Levels{{Price: 104, Amount: 1}}, lastID: 102},
		{name: "missed update", pair: currency.NewBTCUSDT(), previousID: 101, asks: orderbook.Levels{{Price: 104, Amount: 1}}, err: errOrderbookOutOfSequence, refreshes: true},
		{name: "earlier update", pair: currency.NewBTCUSDT(), previousID: 99, asks: orderbook.Levels{{Price: 104, Amount: 1}}, err: errOrderbookOutOfSequence, refreshes: true},
		{name: "refused update", pair: currency.NewBTCUSDT(), previousID: 100, asks: orderbook.Levels{{Amount: 1}}, err: orderbook.ErrPriceZero, refreshes: true},
		{name: "empty update", pair: currency.NewBTCUSDT(), previousID: 100, err: orderbook.ErrEmptyUpdate, refreshes: true},
		{name: "no book", noBook: true, pair: currency.NewBTCUSDT(), previousID: 100, asks: orderbook.Levels{{Price: 104, Amount: 1}}, refreshes: true},
		{name: "invalid book", invalid: true, pair: currency.NewBTCUSDT(), previousID: 100, asks: orderbook.Levels{{Price: 104, Amount: 1}}, refreshes: true},
		{name: "no pair", previousID: 100, asks: orderbook.Levels{{Price: 104, Amount: 1}}, err: currency.ErrCurrencyPairEmpty, lastID: 100},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				ex := newTestExchange(t)
				if !tc.noBook {
					require.NoError(t, ex.Websocket.Orderbook.LoadSnapshot(t.Context(), &orderbook.Book{
						Exchange:          ex.Name,
						Pair:              currency.NewBTCUSDT(),
						Asset:             asset.Spot,
						Asks:              orderbook.Levels{{Price: 103, Amount: 1}},
						Bids:              orderbook.Levels{{Price: 102, Amount: 4}},
						LastUpdated:       time.Now(),
						LastUpdateID:      100,
						ValidateOrderbook: true,
					}), "LoadSnapshot must not error")
				}
				if tc.invalid {
					require.NoError(t, ex.Websocket.Orderbook.InvalidateOrderbook(currency.NewBTCUSDT(), asset.Spot), "InvalidateOrderbook must not error")
				}
				err := ex.applyLevel2Update(t.Context(), nil, tc.previousID, &orderbook.Update{Pair: tc.pair, Asset: asset.Spot, UpdateID: 102, UpdateTime: time.Now(), Asks: tc.asks})
				assert.ErrorIs(t, err, tc.err, "applyLevel2Update should return the expected error")
				assert.Equal(t, tc.refreshes, ex.requestsOn(nil).refreshing.Load(), "applyLevel2Update should only refresh a book without a usable snapshot")
				lastID, err := ex.Websocket.Orderbook.LastUpdateID(currency.NewBTCUSDT(), asset.Spot)
				assert.Equal(t, tc.lastID, lastID, "LastUpdateID should match")
				assert.Equal(t, tc.lastID == 0, err != nil, "only a book without a usable snapshot should have no update ID")
				synctest.Sleep(orderbookRefreshDelay)
			})
		})
	}
}

func TestRefreshOrderbooks(t *testing.T) {
	t.Parallel()
	testRefreshOrderbooks(t, asset.Spot, connSpotPublic, "",
		`{"channel":"book_lv2","data":[{"symbol":%q,"createTime":1694469187745,"asks":[[%q,"1"]],"bids":[["102","4"]],"lastId":%d,"id":%d,"ts":1694469187760}],"action":%q}`)
	testRefreshOrderbooks(t, asset.Futures, connFuturesPublic, "_PERP",
		`{"channel":"book_lv2","data":[{"s":%q,"cT":1765921828619,"asks":[[%q,"1"]],"bids":[["102","4"]],"lid":%d,"id":%d,"ts":1765921828626}],"action":%q}`)
}

// testRefreshOrderbooks checks which of an asset's books are asked for again and when. push is formatted with a symbol, an
// ask price, the IDs of the previous push and its own, and its action.
func testRefreshOrderbooks(t *testing.T, a asset.Item, messageFilter, suffix, push string) {
	t.Helper()
	btc, eth, ltc := "BTC_USDT"+suffix, "ETH_USDT"+suffix, "LTC_USDT"+suffix
	frame := func(action, symbol, ask string, lastID, id int64) string {
		return fmt.Sprintf(push, symbol, ask, lastID, id, action)
	}
	missed := func(symbol string) string { return frame("update", symbol, "104", 101, 102) }
	type round struct {
		subscribe   bool
		err         error    // What subscribing returns
		pushed      []string // Frames that the venue pushes
		unsubscribe bool
		closes      bool     // Whether the venue is told to close the connection
		requested   []string // Symbols then asked for again
		unusable    []string // Symbols left without a usable book
	}
	for _, tc := range []struct {
		name    string
		answers map[int][]string // Frames answering a request, by its number, instead of an acceptance and every snapshot
		rounds  []round
	}{
		{
			name: "one request for every book without a snapshot",
			answers: map[int][]string{
				0: {acceptance("subscribe", channelBookLevel2, btc, eth, ltc), frame("snapshot", btc, "103", 99, 100), frame("snapshot", eth, "103", 99, 100)},
				1: {acceptance("subscribe", channelBookLevel2, ltc)},
			},
			rounds: []round{
				{subscribe: true, requested: []string{ltc}, unusable: []string{ltc}},
				{unusable: []string{ltc}},
				{pushed: []string{missed(btc), missed(eth), missed(btc), missed(ltc)}, requested: []string{btc, eth, ltc}},
			},
		},
		{
			name: "other books are left alone",
			rounds: []round{
				{subscribe: true},
				{pushed: []string{missed(eth)}, requested: []string{eth}},
			},
		},
		{
			name: "snapshot arrived meanwhile",
			rounds: []round{
				{subscribe: true},
				{pushed: []string{missed(btc), frame("snapshot", btc, "103", 102, 103)}},
			},
		},
		{
			name: "unsubscribed meanwhile",
			rounds: []round{
				{subscribe: true},
				{pushed: []string{missed(btc)}, unsubscribe: true, unusable: []string{btc}},
			},
		},
		{
			name: "connection closed meanwhile",
			rounds: []round{
				{subscribe: true},
				{pushed: []string{missed(btc)}, closes: true, unusable: []string{btc}},
			},
		},
		{
			name:    "book from an earlier subscription",
			answers: map[int][]string{1: {acceptance("subscribe", channelBookLevel2, btc, eth, ltc), frame("snapshot", btc, "103", 99, 100), frame("snapshot", eth, "103", 99, 100)}},
			rounds: []round{
				{subscribe: true},
				{unsubscribe: true},
				{subscribe: true, requested: []string{ltc}},
			},
		},
		{
			name:    "refused subscription to books that another keeps",
			answers: map[int][]string{1: {requestRefused}},
			rounds: []round{
				{subscribe: true},
				{subscribe: true, err: websocket.ErrSubscriptionFailure},
			},
		},
		{
			name:    "update missed during a request",
			answers: map[int][]string{1: {missed(eth), acceptance("subscribe", channelBookLevel2, btc), frame("snapshot", btc, "103", 99, 100)}},
			rounds: []round{
				{subscribe: true},
				{pushed: []string{missed(btc)}, requested: []string{btc}, unusable: []string{eth}},
				{requested: []string{eth}},
			},
		},
		{
			name:    "refused request",
			answers: map[int][]string{1: {requestRefused}},
			rounds: []round{
				{subscribe: true},
				{pushed: []string{missed(btc)}, requested: []string{btc}, unusable: []string{btc}},
				{pushed: []string{missed(btc)}, requested: []string{btc}},
			},
		},
		{
			name:    "refused snapshot",
			answers: map[int][]string{1: {acceptance("subscribe", channelBookLevel2, btc), frame("snapshot", btc, "0", 99, 100)}},
			rounds: []round{
				{subscribe: true},
				{pushed: []string{missed(btc)}, requested: []string{btc}, unusable: []string{btc}},
				{pushed: []string{missed(btc)}, requested: []string{btc}},
			},
		},
	} {
		t.Run(a.String()+" "+tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var requests [][]string
				ex := newTestExchange(t)
				ex.ValidateOrderbook = true
				conn, push := connectMockVenue(t, ex, messageFilter, func(request *mockRequest) []string {
					frames := []string{acceptance(request.Event, request.Channel[0], request.Symbols...)}
					if request.Event == "unsubscribe" {
						return frames
					}
					requests = append(requests, request.Symbols)
					if answer, ok := tc.answers[len(requests)-1]; ok {
						return answer
					}
					for _, symbol := range request.Symbols {
						frames = append(frames, frame("snapshot", symbol, "103", 99, 100))
					}
					return frames
				})
				pairs, err := currency.NewPairsFromStrings([]string{btc, eth, ltc})
				require.NoError(t, err, "NewPairsFromStrings must not error")
				subs := subscription.List{{Asset: a, QualifiedChannel: "BOOK_LV2", Pairs: pairs}} // Requested in lower case
				for i, r := range tc.rounds {
					if r.subscribe {
						require.ErrorIsf(t, ex.Subscribe(t.Context(), conn, subs), r.err, "Subscribe must return the expected error in round %d", i)
						synctest.Wait()
					}
					sent := len(requests)
					push(r.pushed...)
					synctest.Wait()
					if r.unsubscribe {
						require.NoErrorf(t, ex.Unsubscribe(t.Context(), conn, subs), "Unsubscribe must not error in round %d", i)
					}
					if r.closes {
						require.NoErrorf(t, conn.SendRawMessage(t.Context(), request.Unset, gws.CloseMessage, nil), "SendRawMessage must not error in round %d", i)
					}
					require.Equalf(t, r.subscribe && r.err == nil || len(r.pushed) != 0 || len(r.requested) != 0, ex.requestsOn(conn).refreshing.Load(), "round %d must only have a refresh waiting after a subscription or an unusable update", i)
					synctest.Sleep(time.Second - time.Nanosecond)
					require.Lenf(t, requests, sent, "round %d must not ask for a snapshot before the delay", i)
					synctest.Sleep(time.Nanosecond)
					if len(r.requested) == 0 {
						assert.Lenf(t, requests, sent, "round %d should ask for no snapshot", i)
					} else {
						require.Lenf(t, requests, sent+1, "round %d must ask for the snapshots in one request", i)
						assert.Equalf(t, r.requested, requests[sent], "round %d should ask for the books without a usable snapshot", i)
					}
					var unusable []string
					for _, pair := range pairs {
						if _, err := ex.Websocket.Orderbook.LastUpdateID(pair, a); err != nil {
							unusable = append(unusable, pair.String())
						}
					}
					assert.Equalf(t, r.unusable, unusable, "round %d should leave the other books usable", i)
					assert.Emptyf(t, ex.requestsOn(conn).unanswered, "round %d should leave no request without a reply", i)
				}
			})
		})
	}
}

func TestLevel2Pairs(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	btc, eth, ltc := currency.NewBTCUSDT(), currency.NewPair(currency.ETH, currency.USDT), currency.NewPair(currency.LTC, currency.USDT)
	require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(nil,
		&subscription.Subscription{Asset: asset.Spot, QualifiedChannel: "BOOK_LV2", Pairs: currency.Pairs{btc}},
		&subscription.Subscription{Asset: asset.Spot, QualifiedChannel: "book_lv2", Pairs: currency.Pairs{ltc}},
		&subscription.Subscription{Asset: asset.Spot, QualifiedChannel: "book", Pairs: currency.Pairs{eth}},
		&subscription.Subscription{Asset: asset.Futures, QualifiedChannel: "book_lv2", Pairs: currency.Pairs{eth}},
	), "AddSuccessfulSubscriptions must not error")
	assert.ElementsMatch(t, currency.Pairs{btc, ltc}, ex.level2Pairs(asset.Spot), "level2Pairs should return the spot level 2 pairs")
	assert.Equal(t, currency.Pairs{eth}, ex.level2Pairs(asset.Futures), "level2Pairs should return the futures level 2 pairs")
}
