package poloniex

import (
	"testing"
	"testing/synctest"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
)

const (
	tickerSubscribed   = `{"event":"subscribe","channel":"ticker","symbols":["BTC_USDT"]}`
	tradesSubscribed   = `{"event":"subscribe","channel":"trades","symbols":["BTC_USDT"]}`
	tickerUnsubscribed = `{"event":"unsubscribe","channel":"ticker","symbols":["BTC_USDT"]}`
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

func TestExpect(t *testing.T) {
	t.Parallel()
	r := new(connectionRequests)
	for _, signature := range []string{"subscribe ticker", "subscribe trades", "subscribe ticker"} {
		r.expect(signature)
	}
	assert.Equal(t, []string{"subscribe ticker", "subscribe trades"}, r.unanswered, "expect should list each request once, oldest first")
}

func TestAnsweredBy(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		reply      *SubscriptionResponse
		unanswered []string
		exp        string
		left       []string
	}{
		{
			name:       "acceptance",
			reply:      &SubscriptionResponse{Event: "subscribe", Channel: "trades"},
			unanswered: []string{"subscribe ticker", "subscribe trades"},
			exp:        "subscribe trades",
			left:       []string{"subscribe ticker"},
		},
		{
			name:       "acceptance of another operation",
			reply:      &SubscriptionResponse{Event: "unsubscribe", Channel: "trades"},
			unanswered: []string{"subscribe trades"},
			exp:        "unsubscribe trades",
			left:       []string{"subscribe trades"},
		},
		{
			name:       "refusal",
			reply:      &SubscriptionResponse{Event: "error", Message: "no valid symbols"},
			unanswered: []string{"subscribe ticker", "subscribe trades"},
			exp:        "subscribe ticker",
			left:       []string{"subscribe trades"},
		},
		{
			name:  "refusal with nothing unanswered",
			reply: &SubscriptionResponse{Event: "error", Message: "no valid symbols"},
			exp:   "error ",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := &connectionRequests{unanswered: tc.unanswered}
			assert.Equal(t, tc.exp, r.answeredBy(tc.reply), "answeredBy should return the signature of the request answered")
			assert.Equal(t, tc.left, r.unanswered, "answeredBy should leave the other requests unanswered")
		})
	}
}

func TestManageSubs(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		operation  string
		answers    map[string][]string // Frames sent back for each channel's request
		subscribed []string
		errs       []string
	}{
		{
			name:       "accepted",
			operation:  "subscribe",
			answers:    map[string][]string{"ticker": {tickerSubscribed}, "trades": {tradesSubscribed}},
			subscribed: []string{"ticker", "trades"},
		},
		{
			name:       "refusal arriving after the next request",
			operation:  "subscribe",
			answers:    map[string][]string{"trades": {requestRefused, tradesSubscribed}},
			subscribed: []string{"trades"},
			errs:       []string{`subscribe channel "ticker": Poloniex websocket timeout`},
		},
		{
			name:      "acceptance arriving after the next request",
			operation: "subscribe",
			answers:   map[string][]string{"trades": {tickerSubscribed, requestRefused}},
			errs:      []string{`subscribe channel "ticker": Poloniex websocket timeout`, `subscribe channel "trades": no valid symbols`},
		},
		{
			name:       "one unsubscription refused",
			operation:  "unsubscribe",
			answers:    map[string][]string{"ticker": {tickerUnsubscribed}, "trades": {requestRefused}},
			subscribed: []string{"trades"},
			errs:       []string{`unsubscribe channel "trades": no valid symbols`},
		},
	} {
		for _, messageFilter := range []string{connSpotPublic, connFuturesPublic} {
			t.Run(tc.name+" "+messageFilter, func(t *testing.T) {
				t.Parallel()
				synctest.Test(t, func(t *testing.T) {
					ex := newTestExchange(t)
					conn, _ := connectMockVenue(t, ex, messageFilter, func(request *mockRequest) []string { return tc.answers[request.Channel[0]] })
					subs := subscription.List{
						{Asset: asset.Spot, Channel: subscription.TickerChannel, QualifiedChannel: channelTicker, Pairs: currency.Pairs{currency.NewBTCUSDT()}},
						{Asset: asset.Spot, Channel: subscription.AllTradesChannel, QualifiedChannel: channelTrades, Pairs: currency.Pairs{currency.NewBTCUSDT()}},
					}
					if tc.operation == "unsubscribe" {
						require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, subs...), "AddSuccessfulSubscriptions must not error")
					}
					err := ex.manageSubs(t.Context(), tc.operation, conn, subs)
					if len(tc.errs) == 0 {
						require.NoError(t, err, "manageSubs must not error")
					}
					for _, exp := range tc.errs {
						require.ErrorContains(t, err, exp, "manageSubs must report each request that failed")
					}
					left := ex.Websocket.GetSubscriptions()
					subscribed := make([]string, len(left))
					for i, s := range left {
						subscribed[i] = s.QualifiedChannel
					}
					assert.ElementsMatch(t, tc.subscribed, subscribed, "manageSubs should only change the subscriptions Poloniex accepted")
				})
			})
		}
	}
}

func TestRequestSubscription(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		asset  asset.Item
		answer []string
		err    error
	}{
		{name: "accepted", asset: asset.Spot, answer: []string{tickerSubscribed}},
		{name: "refused", asset: asset.Spot, answer: []string{requestRefused}, err: websocket.ErrSubscriptionFailure},
		{name: "unanswered", asset: asset.Spot, err: websocket.ErrSignatureTimeout},
		{name: "unsupported asset", asset: asset.Options, err: asset.ErrNotSupported},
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
				requests := ex.requestsOn(conn)
				requests.sendMtx.Lock()
				defer requests.sendMtx.Unlock()
				err := ex.requestSubscription(t.Context(), conn, "subscribe", &subscription.Subscription{Asset: tc.asset, QualifiedChannel: channelTicker, Pairs: currency.Pairs{currency.NewBTCUSDT()}})
				assert.ErrorIs(t, err, tc.err, "requestSubscription should return the expected error")
				synctest.Wait()
				if tc.asset != asset.Spot {
					assert.Empty(t, sent, "requestSubscription should not send a request it cannot make")
					return
				}
				assert.Equal(t, []*mockRequest{{Event: "subscribe", Channel: []string{"ticker"}, Symbols: []string{"BTC_USDT"}}}, sent, "requestSubscription should send one request")
			})
		})
	}
}
