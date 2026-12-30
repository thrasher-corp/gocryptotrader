package poloniex

import (
	"context"
	"slices"
	"strings"
	"testing"
	"testing/synctest"

	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
)

const (
	tickerSubscribed   = `{"event":"subscribe","channel":"ticker","symbols":["BTC_USDT"]}`
	tradesSubscribed   = `{"event":"subscribe","channel":"trades","symbols":["BTC_USDT"]}`
	tickerUnsubscribed = `{"event":"unsubscribe","channel":"ticker","symbols":["BTC_USDT"]}`
	bookSubscribed     = `{"event":"subscribe","channel":"book","symbols":["BTC_USDT"]}`
	level2Subscribed   = `{"event":"subscribe","channel":"book_lv2","symbols":["BTC_USDT"]}`
	bookSnapshot       = `{"channel":"book_lv2","data":[{"symbol":"BTC_USDT","createTime":1694469187745,"asks":[["103","1"]],"bids":[["102","4"]],"lastId":99,"id":100,"ts":1694469187760}],"action":"snapshot"}`
	requestRefused     = `{"message":"no valid symbols","event":"error"}`
)

// statusConnection is a connection that only reports whether it is connected
type statusConnection struct {
	websocket.Connection
	connected bool
}

func (c *statusConnection) IsConnected() bool { return c.connected }

func TestRequestsOn(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	live, lost := &statusConnection{connected: true}, &statusConnection{connected: true}
	requests := ex.requestsOn(live)
	assert.Same(t, requests, ex.requestsOn(live), "requestsOn should return a connection's requests again")
	assert.NotSame(t, requests, ex.requestsOn(lost), "requestsOn should keep the requests of two connections apart")
	lost.connected = false
	ex.requestsOn(&statusConnection{connected: true})
	assert.NotContains(t, ex.requests, websocket.Connection(lost), "requestsOn should forget the requests of a closed connection")
	assert.Same(t, requests, ex.requestsOn(live), "requestsOn should keep the requests of a live connection")
}

func TestHasClosed(t *testing.T) {
	t.Parallel()
	assert.True(t, hasClosed(new(statusConnection)), "hasClosed should report a closed connection")
	assert.False(t, hasClosed(&statusConnection{connected: true}), "hasClosed should not report a live connection")
	assert.False(t, hasClosed(nil), "hasClosed should not report a connection that cannot tell")
}

func TestExpect(t *testing.T) {
	t.Parallel()
	r := new(connectionRequests)
	first, second := new(SubscriptionPayload), new(SubscriptionPayload)
	r.expect(first)
	r.expect(second)
	require.Len(t, r.unanswered, 2, "expect must list every request, an identical one too")
	assert.Same(t, first, r.unanswered[0], "expect should keep the oldest request first")
	assert.Same(t, second, r.unanswered[1], "expect should add the newest request last")
}

func TestAnsweredBy(t *testing.T) {
	t.Parallel()
	subscribe := func(channel, symbol string) *SubscriptionPayload {
		return &SubscriptionPayload{Event: "subscribe", Channel: []string{channel}, Symbols: []string{symbol}}
	}
	btcTicker, btcTickerAgain, ethTicker, btcTrades := subscribe("ticker", "BTC_USDT"), subscribe("ticker", "BTC_USDT"), subscribe("ticker", "ETH_USDT"), subscribe("trades", "BTC_USDT")
	accepted := &SubscriptionResponse{Event: "subscribe", Channel: "ticker", Symbols: []string{"BTC_USDT"}}
	refused := &SubscriptionResponse{Event: "error", Message: "no valid symbols"}
	for _, tc := range []struct {
		name       string
		reply      *SubscriptionResponse
		unanswered []*SubscriptionPayload
		exp        *SubscriptionPayload
		left       []*SubscriptionPayload
	}{
		{name: "acceptance", reply: accepted, unanswered: []*SubscriptionPayload{btcTrades, btcTicker, ethTicker}, exp: btcTicker, left: []*SubscriptionPayload{btcTicker, ethTicker}},
		{name: "acceptance of a request sent again", reply: accepted, unanswered: []*SubscriptionPayload{btcTicker, btcTickerAgain}, exp: btcTickerAgain, left: []*SubscriptionPayload{btcTickerAgain}},
		{name: "acceptance of no request listed", reply: accepted, unanswered: []*SubscriptionPayload{ethTicker, btcTrades}, left: []*SubscriptionPayload{btcTrades}},
		{name: "refusal", reply: refused, unanswered: []*SubscriptionPayload{btcTicker, btcTrades}, exp: btcTicker, left: []*SubscriptionPayload{btcTrades}},
		{name: "refusal with no request listed", reply: refused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := &connectionRequests{unanswered: tc.unanswered}
			assert.Same(t, tc.exp, r.answeredBy(tc.reply), "answeredBy should return the request answered")
			assert.True(t, slices.Equal(tc.left, r.unanswered), "answeredBy should take the oldest request off the list")
		})
	}
}

func TestAcceptedBy(t *testing.T) {
	t.Parallel()
	accepted := func(symbols ...string) *SubscriptionResponse {
		return &SubscriptionResponse{Event: "subscribe", Channel: "ticker", Symbols: symbols}
	}
	for _, tc := range []struct {
		name  string
		asked []string
		reply *SubscriptionResponse
		exp   bool
	}{
		{name: "every symbol asked for", asked: []string{"BTC_USDT", "ETH_USDT"}, reply: accepted("ETH_USDT", "BTC_USDT"), exp: true},
		{name: "one symbol asked for", asked: []string{"NOPE_USDT", "ETH_USDT"}, reply: accepted("BTC_USDT", "ETH_USDT"), exp: true},
		{name: "no symbol asked for", asked: []string{"NOPE_USDT", "ETH_USDT"}, reply: accepted("BTC_USDT")},
		{name: "part of a symbol asked for", asked: []string{"BTC_USDT_PERP"}, reply: accepted("BTC_USDT")},
		{name: "all symbols", asked: []string{"BTC_USDT"}, reply: accepted("ALL"), exp: true},
		{name: "unnamed symbols", asked: []string{"BTC_USDT"}, reply: accepted(), exp: true},
		{name: "request for all symbols", asked: []string{"all"}, reply: accepted("BTC_USDT"), exp: true},
		{name: "request without symbols", reply: accepted("BTC_USDT"), exp: true},
		{name: "another operation", asked: []string{"BTC_USDT"}, reply: &SubscriptionResponse{Event: "unsubscribe", Channel: "ticker", Symbols: []string{"BTC_USDT"}}},
		{name: "another channel", asked: []string{"BTC_USDT"}, reply: &SubscriptionResponse{Event: "subscribe", Channel: "trades", Symbols: []string{"BTC_USDT"}}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			payload := &SubscriptionPayload{Event: "subscribe", Channel: []string{"ticker"}, Symbols: tc.asked}
			assert.Equal(t, tc.exp, payload.acceptedBy(tc.reply), "acceptedBy should only hold if the acceptance shows that Poloniex accepts the request")
		})
	}
}

func TestSubscriptionPayloadString(t *testing.T) {
	t.Parallel()
	assert.Equal(t, "subscribe ticker", (&SubscriptionPayload{Event: "subscribe", Channel: []string{"ticker"}, Symbols: []string{"BTC_USDT"}}).String(), "String should leave out the symbols")
}

func TestManageSubs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		operation  string
		requests   []string         // Channel and symbols of each request
		answers    map[int][]string // Frames sent back for each request, by its number
		subscribed []string         // Channel and symbols of each subscription then recorded
		err        error
		errs       []string // Text that the error must contain
	}{
		{
			name:       "accepted",
			operation:  "subscribe",
			requests:   []string{"ticker BTC_USDT", "trades BTC_USDT", "book BTC_USDT"},
			answers:    map[int][]string{0: {tickerSubscribed}, 1: {tradesSubscribed}, 2: {bookSubscribed}},
			subscribed: []string{"ticker BTC_USDT", "trades BTC_USDT", "book BTC_USDT"},
		},
		{
			name:       "refusal arriving after the next request",
			operation:  "subscribe",
			requests:   []string{"ticker BTC_USDT", "trades BTC_USDT"},
			answers:    map[int][]string{1: {requestRefused, tradesSubscribed}},
			subscribed: []string{"trades BTC_USDT"},
			err:        websocket.ErrSubscriptionFailure,
			errs:       []string{`subscribe channel "ticker": Poloniex websocket timeout`},
		},
		{
			name:      "acceptance arriving after the next request",
			operation: "subscribe",
			requests:  []string{"ticker BTC_USDT", "trades BTC_USDT"},
			answers:   map[int][]string{1: {tickerSubscribed, requestRefused}},
			err:       websocket.ErrSubscriptionFailure,
			errs:      []string{`subscribe channel "ticker": Poloniex websocket timeout`, `subscribe channel "trades": no valid symbols`},
		},
		{
			name:      "acceptance arriving after the next request for its channel",
			operation: "subscribe",
			requests:  []string{"ticker BTC_USDT", "ticker ETH_USDT"},
			answers:   map[int][]string{1: {tickerSubscribed, requestRefused}},
			err:       websocket.ErrSubscriptionFailure,
			errs:      []string{`subscribe channel "ticker": Poloniex websocket timeout`, `subscribe channel "ticker": no valid symbols`},
		},
		{
			name:      "acceptances arriving after a later request for another symbol",
			operation: "subscribe",
			requests:  []string{"ticker BTC_USDT", "ticker BTC_USDT,ETH_USDT", "ticker NOPE_USDT"},
			answers:   map[int][]string{2: {tickerSubscribed, acceptance("subscribe", "ticker", "ETH_USDT", "BTC_USDT"), requestRefused}},
			err:       websocket.ErrSubscriptionFailure,
			errs:      []string{`subscribe channel "ticker": Poloniex websocket timeout`, `subscribe channel "ticker": no valid symbols`},
		},
		{
			name:       "refusals arriving after a later request for another symbol",
			operation:  "subscribe",
			requests:   []string{"ticker NOPE_USDT", "ticker NOPE_USDT", "ticker BTC_USDT"},
			answers:    map[int][]string{2: {requestRefused, requestRefused, tickerSubscribed}},
			subscribed: []string{"ticker BTC_USDT"},
			err:        websocket.ErrSubscriptionFailure,
			errs:       []string{`subscribe channel "ticker": Poloniex websocket timeout`},
		},
		{
			name:       "refusal arriving before the acceptance of a request sent again",
			operation:  "subscribe",
			requests:   []string{"ticker BTC_USDT", "ticker NOPE_USDT", "ticker BTC_USDT"},
			answers:    map[int][]string{2: {requestRefused, tickerSubscribed}},
			subscribed: []string{"ticker BTC_USDT"},
			err:        websocket.ErrSubscriptionFailure,
			errs:       []string{`subscribe channel "ticker": Poloniex websocket timeout`},
		},
		{
			name:       "acceptance without an unknown symbol, for a request sent again",
			operation:  "subscribe",
			requests:   []string{"ticker BTC_USDT,NOPE_USDT", "ticker BTC_USDT", "ticker BTC_USDT,NOPE_USDT"},
			answers:    map[int][]string{2: {tickerSubscribed}},
			subscribed: []string{"ticker BTC_USDT,NOPE_USDT"},
			err:        websocket.ErrSubscriptionFailure,
			errs:       []string{`subscribe channel "ticker": Poloniex websocket timeout`},
		},
		{
			name:       "subscription recorded already",
			operation:  "subscribe",
			requests:   []string{"ticker BTC_USDT", "ticker BTC_USDT"},
			answers:    map[int][]string{0: {tickerSubscribed}, 1: {tickerSubscribed}},
			subscribed: []string{"ticker BTC_USDT"},
			err:        subscription.ErrDuplicate,
			errs:       []string{subscription.ErrDuplicate.Error()},
		},
		{
			name:       "book channel listed before level 2",
			operation:  "subscribe",
			requests:   []string{"book BTC_USDT", "BOOK BTC_USDT", "ticker BTC_USDT", "book_lv2 ETH_USDT", "book_lv2 BTC_USDT"},
			answers:    map[int][]string{0: {tickerSubscribed}, 1: {acceptance("subscribe", "book_lv2", "ETH_USDT")}, 2: {level2Subscribed}, 3: {bookSubscribed}, 4: {bookSubscribed}},
			subscribed: []string{"book BTC_USDT", "BOOK BTC_USDT", "ticker BTC_USDT", "book_lv2 ETH_USDT", "book_lv2 BTC_USDT"},
		},
		{
			name:       "one unsubscription refused",
			operation:  "unsubscribe",
			requests:   []string{"ticker BTC_USDT", "trades BTC_USDT"},
			answers:    map[int][]string{0: {tickerUnsubscribed}, 1: {requestRefused}},
			subscribed: []string{"trades BTC_USDT"},
			err:        websocket.ErrSubscriptionFailure,
			errs:       []string{`unsubscribe channel "trades": no valid symbols`},
		},
	} {
		for messageFilter, a := range map[string]asset.Item{connSpotPublic: asset.Spot, connFuturesPublic: asset.Futures} {
			t.Run(tc.name+" "+messageFilter, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					var sent int
					ex := newTestExchange(t)
					conn, _ := connectMockVenue(t, ex, messageFilter, func(*mockRequest) []string {
						sent++
						if !assert.LessOrEqual(t, sent, len(tc.requests), "manageSubs should send at most one request for each subscription") {
							return []string{requestRefused}
						}
						return tc.answers[sent-1]
					})
					subs := make(subscription.List, len(tc.requests))
					for i, r := range tc.requests {
						channel, symbols, _ := strings.Cut(r, " ")
						pairs, err := currency.NewPairsFromString(symbols, ",")
						require.NoError(t, err, "NewPairsFromString must not error")
						subs[i] = &subscription.Subscription{Asset: a, Channel: channel, QualifiedChannel: channel, Pairs: pairs}
					}
					if tc.operation == "unsubscribe" {
						require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, subs...), "AddSuccessfulSubscriptions must not error")
					}
					listed := slices.Clone(subs)
					err := ex.manageSubs(t.Context(), tc.operation, conn, subs)
					assert.True(t, slices.Equal(listed, subs), "manageSubs should leave its caller's list as it was")
					require.ErrorIs(t, err, tc.err, "manageSubs must return the expected error")
					for _, exp := range tc.errs {
						require.ErrorContains(t, err, exp, "manageSubs must report each request that failed")
					}
					left := ex.Websocket.GetSubscriptions()
					subscribed := make([]string, len(left))
					for i, s := range left {
						subscribed[i] = s.QualifiedChannel + " " + s.Pairs.Join()
					}
					assert.ElementsMatch(t, tc.subscribed, subscribed, "manageSubs should only change the subscriptions Poloniex accepted")
					assert.Equal(t, slices.Contains(tc.subscribed, "book_lv2 BTC_USDT"), ex.requestsOn(conn).refreshing.Load(), "manageSubs should only check the books of a level 2 subscription")
				})
			})
		}
	}
}

func TestRequestSubscription(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		asset    asset.Item
		channel  string
		ended    bool // Whether the context has ended
		closed   bool // Whether the connection has closed
		kept     bool // Whether another subscription keeps the pair's book
		answer   []string
		err      error
		unusable bool // Whether the pair's old book should no longer be usable
	}{
		{name: "accepted", asset: asset.Spot, channel: channelTicker, answer: []string{tickerSubscribed}},
		{name: "refused", asset: asset.Spot, channel: channelTicker, answer: []string{requestRefused}, err: websocket.ErrSubscriptionFailure},
		{name: "unanswered", asset: asset.Spot, channel: channelTicker, err: websocket.ErrSignatureTimeout},
		{name: "unsupported asset", asset: asset.Options, channel: channelTicker, err: asset.ErrNotSupported},
		{name: "ended context", asset: asset.Spot, channel: channelBookLevel2, ended: true, err: context.Canceled},
		{name: "closed connection", asset: asset.Spot, channel: channelBookLevel2, closed: true, err: websocket.ErrNotConnected},
		{name: "level 2 acceptance without a snapshot", asset: asset.Spot, channel: channelBookLevel2, answer: []string{level2Subscribed}, unusable: true},
		{name: "level 2 snapshot before the acceptance", asset: asset.Spot, channel: channelBookLevel2, answer: []string{bookSnapshot, level2Subscribed}},
		{name: "level 2 refusal for a book that another subscription keeps", asset: asset.Spot, channel: channelBookLevel2, kept: true, answer: []string{requestRefused}, err: websocket.ErrSubscriptionFailure},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			synctest.Test(t, func(t *testing.T) {
				var sent []*mockRequest
				ex := newTestExchange(t)
				conn, _ := connectMockVenue(t, ex, connSpotPublic, func(request *mockRequest) []string {
					sent = append(sent, request)
					return tc.answer
				})
				require.NoError(t, ex.wsHandleData(t.Context(), conn, []byte(bookSnapshot)), "a snapshot must not error")
				if tc.kept {
					require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, &subscription.Subscription{Asset: tc.asset, QualifiedChannel: tc.channel, Pairs: currency.Pairs{currency.NewBTCUSDT()}}), "AddSuccessfulSubscriptions must not error")
				}
				requests := ex.requestsOn(conn)
				requests.sendMtx.Lock()
				defer requests.sendMtx.Unlock()
				ctx, cancel := context.WithCancel(t.Context())
				defer cancel()
				if tc.ended {
					cancel()
				}
				if tc.closed {
					require.NoError(t, conn.SendRawMessage(t.Context(), request.Unset, gws.CloseMessage, nil), "SendRawMessage must not error")
					synctest.Wait()
				}
				err := ex.requestSubscription(ctx, conn, "subscribe", &subscription.Subscription{Asset: tc.asset, QualifiedChannel: tc.channel, Pairs: currency.Pairs{currency.NewBTCUSDT()}})
				assert.ErrorIs(t, err, tc.err, "requestSubscription should return the expected error")
				if tc.err != nil && tc.asset == asset.Spot {
					assert.ErrorIs(t, err, websocket.ErrSubscriptionFailure, "requestSubscription should report a subscription failure")
				}
				synctest.Wait()
				assert.Equal(t, len(sent) != 0 && tc.answer == nil, len(requests.unanswered) != 0, "requestSubscription should only leave a request listed if it was sent and got no reply")
				_, err = ex.Websocket.Orderbook.LastUpdateID(currency.NewBTCUSDT(), asset.Spot)
				assert.Equal(t, tc.unusable, err != nil, "requestSubscription should only leave a book unusable while it waits for a level 2 snapshot")
				if tc.asset != asset.Spot || tc.ended || tc.closed {
					assert.Empty(t, sent, "requestSubscription should not send a request it cannot make")
					return
				}
				assert.Equal(t, []*mockRequest{{Event: "subscribe", Channel: []string{tc.channel}, Symbols: []string{"BTC_USDT"}}}, sent, "requestSubscription should send one request")
			})
		})
	}
}
