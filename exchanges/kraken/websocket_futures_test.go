package kraken

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/buger/jsonparser"
	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/stream"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	exchange "github.com/thrasher-corp/gocryptotrader/exchanges"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/fill"
	"github.com/thrasher-corp/gocryptotrader/exchanges/order"
	"github.com/thrasher-corp/gocryptotrader/exchanges/orderbook"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/sharedtestvalues"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	"github.com/thrasher-corp/gocryptotrader/exchanges/trade"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	testsubs "github.com/thrasher-corp/gocryptotrader/internal/testing/subscriptions"
	"github.com/thrasher-corp/gocryptotrader/types"
)

// futuresTestChallenge is the challenge the mock futures server issues
const futuresTestChallenge = "226aee50-88fc-4618-a42a-34f7709570b2"

// mockFuturesServer answers futures requests as Kraken does: a challenge with futuresTestChallenge, and a subscription
// or unsubscription with one reply for each product, or one for a feed without products, in the order requested. It
// records each request
type mockFuturesServer struct {
	m        sync.Mutex
	requests []string
	// alerts maps a product, or a feed without products, to the alert its request is answered with
	alerts map[string]string
	// challengeReply replaces the reply to a challenge request
	challengeReply string
	// reply replaces each reply to a subscription or unsubscription
	reply string
	// answering, when set, runs before each request is answered, while the call making it is still in progress
	answering func()
}

func (s *mockFuturesServer) handle(_ testing.TB, msg []byte, w *gws.Conn) error {
	var req wsFuturesRequest
	if err := json.Unmarshal(msg, &req); err != nil {
		return err
	}
	s.m.Lock()
	s.requests = append(s.requests, string(msg))
	alerts, challengeReply, rawReply := s.alerts, s.challengeReply, s.reply
	s.m.Unlock()
	if s.answering != nil {
		s.answering()
	}
	reply := func(v map[string]any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		return w.WriteMessage(gws.TextMessage, b)
	}
	if req.Event == wsFuturesEventChallenge {
		if challengeReply != "" {
			return w.WriteMessage(gws.TextMessage, []byte(challengeReply))
		}
		return reply(map[string]any{"event": wsFuturesEventChallenge, "message": futuresTestChallenge})
	}
	targets := req.ProductIDs
	if len(targets) == 0 {
		targets = []string{req.Feed}
	}
	for _, target := range targets {
		if rawReply != "" {
			if err := w.WriteMessage(gws.TextMessage, []byte(rawReply)); err != nil {
				return err
			}
			continue
		}
		if alert, ok := alerts[target]; ok {
			if err := reply(map[string]any{"event": wsFuturesEventAlert, "message": alert}); err != nil {
				return err
			}
			continue
		}
		ack := map[string]any{"event": req.Event + "d", "feed": req.Feed}
		if len(req.ProductIDs) != 0 {
			ack["product_ids"] = []string{target}
		}
		if req.SignedChallenge != "" {
			ack["api_key"], ack["original_challenge"], ack["signed_challenge"] = req.APIKey, req.OriginalChallenge, req.SignedChallenge
		}
		if err := reply(ack); err != nil {
			return err
		}
	}
	return nil
}

// takeRequests returns and forgets the requests received
func (s *mockFuturesServer) takeRequests() []string {
	s.m.Lock()
	defer s.m.Unlock()
	r := s.requests
	s.requests = nil
	return r
}

// newFuturesTestExchange returns an exchange with test credentials whose futures connection, connected without
// subscriptions, is served by server
func newFuturesTestExchange(t *testing.T, server *mockFuturesServer) (*Exchange, websocket.Connection) {
	t.Helper()
	ex := newTestExchange(t)
	useTestCredentials(ex)
	return ex, connectTestWebsocket(t, ex, wsFuturesConnection, server.handle)
}

// futuresTestSignedChallenge returns futuresTestChallenge signed with the test credentials' secret
func futuresTestSignedChallenge(t *testing.T) string {
	t.Helper()
	signed, err := futuresChallengeSignature(decodedTestSecret(t), futuresTestChallenge)
	require.NoError(t, err, "futuresChallengeSignature must not error")
	return signed
}

// futuresTestSigningFields holds an account feed message's signing fields, with placeholder values as long as the values
// Kraken documents
const futuresTestSigningFields = `"api_key":"ak-testak-testak-testak-testak-testak-testak-testak-test","original_challenge":"oc-test0-0000-4000-8000-000000000000","signed_challenge":"sc-testsc-testsc-testsc-testsc-testsc-testsc-testsc-testsc-testsc-testsc-testsc-testsc=="`

// undecodableFuturesFixture returns the first message of a feed in testdata/wsFutures.jsonl, which holds Kraken's
// documented account feed messages, with the member at keys given a value of another type
func undecodableFuturesFixture(tb testing.TB, feed string, keys ...string) []byte {
	tb.Helper()
	for _, line := range fixtureLines(tb, "testdata/wsFutures.jsonl") {
		if f, err := jsonparser.GetString(line, "feed"); err == nil && f == feed {
			msg, err := jsonparser.Set(line, []byte(`"undecodable"`), keys...)
			require.NoError(tb, err, "jsonparser.Set must not error")
			return msg
		}
	}
	require.Failf(tb, "missing fixture", "testdata/wsFutures.jsonl must hold a %s message", feed)
	return nil
}

// assertNoFuturesSigningFields asserts text includes none of the values of futuresTestSigningFields
func assertNoFuturesSigningFields(t *testing.T, text string) {
	t.Helper()
	for _, v := range []string{"ak-test", "oc-test", "sc-test"} {
		assert.NotContainsf(t, text, v, "the text should not include the signing field value %s", v)
	}
}

// futuresSubscription returns a futures subscription to a feed, as template expansion gives it
func futuresSubscription(channel, feed string, pairs ...currency.Pair) *subscription.Subscription {
	return &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: channel, QualifiedChannel: feed, Pairs: pairs, Authenticated: slices.Contains(futuresAccountFeeds, feed)}
}

type timedOutConnection struct {
	websocket.Connection
}

// SendMessageReturnResponses returns websocket.ErrSignatureTimeout, as a connection waiting in vain for replies does
func (*timedOutConnection) SendMessageReturnResponses(context.Context, request.EndpointLimit, any, any, int) ([][]byte, error) {
	return nil, websocket.ErrSignatureTimeout
}

func TestFuturesChallengeSignature(t *testing.T) {
	t.Parallel()
	// Kraken's documented example
	secret, err := base64.StdEncoding.DecodeString("7zxMEF5p/Z8l2p2U7Ghv6x14Af+Fx+92tPgUdVQ748FOIrEoT9bgT+bTRfXc5pz8na+hL/QdrCVG7bh9KpT0eMTm")
	require.NoError(t, err, "DecodeString must not error")
	signed, err := futuresChallengeSignature(string(secret), "c100b894-1729-464d-ace1-52dbce11db42")
	require.NoError(t, err, "futuresChallengeSignature must not error")
	assert.Equal(t, "4JEpF3ix66GA2B+ooK128Ift4XQVtc137N9yeg4Kqsn9PI0Kpzbysl9M1IeCEdjg0zl00wkVqcsnG4bmnlMb3A==", signed, "futuresChallengeSignature should match Kraken's documented example")
}

func TestGenerateFuturesSubscriptions(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	require.NoError(t, ex.CurrencyPairs.EnablePair(asset.Futures, piXBTUSDPair), "EnablePair must not error")
	ex.Features.Subscriptions = append(defaultSubscriptions.Clone(), &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: subscription.HeartbeatChannel})
	public := subscription.List{
		futuresSubscription(subscription.TickerChannel, wsFuturesFeedTicker, futuresTestPair),
		futuresSubscription(subscription.TickerChannel, wsFuturesFeedTicker, piXBTUSDPair),
		futuresSubscription(subscription.AllTradesChannel, wsFuturesFeedTrade, futuresTestPair),
		futuresSubscription(subscription.AllTradesChannel, wsFuturesFeedTrade, piXBTUSDPair),
		futuresSubscription(subscription.OrderbookChannel, wsFuturesFeedBook, futuresTestPair),
		futuresSubscription(subscription.OrderbookChannel, wsFuturesFeedBook, piXBTUSDPair),
		// A feed without products is subscribed to once
		futuresSubscription(subscription.HeartbeatChannel, wsFuturesFeedHeartbeat),
	}
	ex.Websocket.SetCanUseAuthenticatedEndpoints(false)
	got, err := ex.generateFuturesSubscriptions(t.Context())
	require.NoError(t, err, "generateFuturesSubscriptions must not error")
	testsubs.EqualLists(t, public, got)

	useTestCredentials(ex)
	ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
	got, err = ex.generateFuturesSubscriptions(t.Context())
	require.NoError(t, err, "generateFuturesSubscriptions must not error with credentials")
	exp := append(public.Clone(),
		futuresSubscription(subscription.MyOrdersChannel, wsFuturesFeedOpenOrders),
		futuresSubscription(subscription.MyTradesChannel, wsFuturesFeedFills),
		futuresSubscription(subscription.MyWalletChannel, wsFuturesFeedBalances),
	)
	testsubs.EqualLists(t, exp, got)
	for _, s := range ex.Features.Subscriptions {
		assert.Emptyf(t, s.Pairs, "generateFuturesSubscriptions should not change the configured %s subscription", s.Channel)
	}

	type accountFeed struct{ channel, feed string }
	for _, tc := range []struct {
		name  string
		feeds []accountFeed
	}{
		{"context credentials", []accountFeed{
			{subscription.MyOrdersChannel, wsFuturesFeedOpenOrders},
			{subscription.MyTradesChannel, wsFuturesFeedFills},
			{subscription.MyWalletChannel, wsFuturesFeedBalances},
			{wsFuturesFeedOpenPositions, wsFuturesFeedOpenPositions},
			{wsFuturesFeedNotifications, wsFuturesFeedNotifications},
		}},
		{"context credentials for Kraken's feed names", []accountFeed{
			{wsFuturesFeedOpenOrders, wsFuturesFeedOpenOrders},
			{wsFuturesFeedFills, wsFuturesFeedFills},
			{wsFuturesFeedBalances, wsFuturesFeedBalances},
			{wsFuturesFeedOpenPositions, wsFuturesFeedOpenPositions},
			{wsFuturesFeedNotifications, wsFuturesFeedNotifications},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ex := newTestExchange(t)
			ex.SetCredentials(nil)
			ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
			ex.Features.Subscriptions = subscription.List{}
			exp := subscription.List{}
			for _, f := range tc.feeds {
				ex.Features.Subscriptions = append(ex.Features.Subscriptions, &subscription.Subscription{Enabled: true, Asset: asset.Futures, Channel: f.channel, Authenticated: true})
				exp = append(exp, futuresSubscription(f.channel, f.feed))
			}
			got, err := ex.generateFuturesSubscriptions(t.Context())
			require.NoError(t, err, "generateFuturesSubscriptions must not error without credentials")
			assert.Empty(t, got, "generateFuturesSubscriptions should leave out the account feeds without credentials")
			ctx := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "test-key", Secret: testSecret})
			got, err = ex.generateFuturesSubscriptions(ctx)
			require.NoError(t, err, "generateFuturesSubscriptions must not error with context credentials")
			assert.Len(t, got, len(exp), "generateFuturesSubscriptions should generate each account feed once")
			testsubs.EqualLists(t, exp, got)
			for _, s := range got {
				assert.Truef(t, s.Authenticated, "generateFuturesSubscriptions should keep the %s feed authenticated", s.QualifiedChannel)
			}
			useTestCredentials(ex)
			invalid := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "test-key", Secret: "not base64"})
			got, err = ex.generateFuturesSubscriptions(invalid)
			require.NoError(t, err, "generateFuturesSubscriptions must not error with invalid context credentials")
			assert.Empty(t, got, "generateFuturesSubscriptions should leave out the account feeds for invalid context credentials, even with valid stored ones")
		})
	}
}

func TestValidateFuturesSubscription(t *testing.T) {
	t.Parallel()
	valid := subscription.List{
		futuresSubscription(subscription.TickerChannel, wsFuturesFeedTicker, futuresTestPair),
		futuresSubscription(subscription.OrderbookChannel, wsFuturesFeedBook, futuresTestPair),
		futuresSubscription(subscription.AllTradesChannel, wsFuturesFeedTrade, futuresTestPair),
		futuresSubscription(subscription.MyOrdersChannel, wsFuturesFeedOpenOrders),
		futuresSubscription(subscription.MyTradesChannel, wsFuturesFeedFills),
		futuresSubscription(subscription.MyWalletChannel, wsFuturesFeedBalances),
		futuresSubscription(wsFuturesFeedOpenPositions, wsFuturesFeedOpenPositions),
		futuresSubscription(wsFuturesFeedNotifications, wsFuturesFeedNotifications),
		futuresSubscription(subscription.HeartbeatChannel, wsFuturesFeedHeartbeat),
	}
	assert.NoError(t, e.ValidateSubscriptions(valid), "ValidateSubscriptions should accept every feed the futures connection handles")
	for _, s := range valid {
		t.Run("valid "+s.QualifiedChannel, func(t *testing.T) {
			t.Parallel()
			assert.NoErrorf(t, validateFuturesSubscription(s), "validateFuturesSubscription should accept %s", s)
		})
	}
	t.Run("a feed other than book at a depth", func(t *testing.T) {
		t.Parallel()
		s := futuresSubscription(subscription.TickerChannel, wsFuturesFeedTicker, futuresTestPair)
		s.Levels = 10
		assert.NoError(t, validateFuturesSubscription(s), "validateFuturesSubscription should check the depth of the book feed alone")
	})
	for _, tc := range []struct {
		name string
		s    *subscription.Subscription
		err  error
		// detail is what the error gives after the subscription
		detail string
	}{
		{"unsupported candles feed", futuresSubscription(subscription.CandlesChannel, subscription.CandlesChannel, futuresTestPair), errFuturesUnsupportedFeed, ""},
		{"unsupported allOrders feed", futuresSubscription(subscription.AllOrdersChannel, subscription.AllOrdersChannel, futuresTestPair), errFuturesUnsupportedFeed, ""},
		{"unsupported ticker_lite feed", futuresSubscription("ticker_lite", "ticker_lite", futuresTestPair), errFuturesUnsupportedFeed, ""},
		{"unsupported book_snapshot feed", futuresSubscription(wsFuturesFeedBookSnapshot, wsFuturesFeedBookSnapshot, futuresTestPair), errFuturesUnsupportedFeed, ""},
		{"no feed", futuresSubscription("", "", futuresTestPair), errFuturesUnsupportedFeed, ""},
		{"book levels", &subscription.Subscription{Asset: asset.Futures, Channel: subscription.OrderbookChannel, QualifiedChannel: wsFuturesFeedBook, Levels: 10, Pairs: currency.Pairs{futuresTestPair}}, errFuturesOrderbookLevels, " depth 10"},
		{"book depth 1", &subscription.Subscription{Asset: asset.Futures, Channel: subscription.OrderbookChannel, QualifiedChannel: wsFuturesFeedBook, Levels: 1, Pairs: currency.Pairs{futuresTestPair}}, errFuturesOrderbookLevels, " depth 1"},
		{"book depth 7", &subscription.Subscription{Asset: asset.Futures, Channel: subscription.OrderbookChannel, QualifiedChannel: wsFuturesFeedBook, Levels: 7, Pairs: currency.Pairs{futuresTestPair}}, errFuturesOrderbookLevels, " depth 7"},
		{"book depth -1", &subscription.Subscription{Asset: asset.Futures, Channel: subscription.OrderbookChannel, QualifiedChannel: wsFuturesFeedBook, Levels: -1, Pairs: currency.Pairs{futuresTestPair}}, errFuturesOrderbookLevels, " depth -1"},
		{"book named by its feed at depth 10", &subscription.Subscription{Asset: asset.Futures, Channel: wsFuturesFeedBook, QualifiedChannel: wsFuturesFeedBook, Levels: 10, Pairs: currency.Pairs{futuresTestPair}}, errFuturesOrderbookLevels, " depth 10"},
		{"book depth 1000", &subscription.Subscription{Asset: asset.Futures, Channel: subscription.OrderbookChannel, QualifiedChannel: wsFuturesFeedBook, Levels: 1000, Pairs: currency.Pairs{futuresTestPair}}, errFuturesOrderbookLevels, " depth 1000"},
		{"unsupported BOOK feed", &subscription.Subscription{Asset: asset.Futures, Channel: "BOOK", QualifiedChannel: "BOOK", Pairs: currency.Pairs{futuresTestPair}}, errFuturesUnsupportedFeed, ""},
		{"unsupported heartbeats feed", futuresSubscription("heartbeats", "heartbeats"), errFuturesUnsupportedFeed, ""},
		{"unsupported authenticated account_log feed", &subscription.Subscription{Asset: asset.Futures, Channel: "account_log", QualifiedChannel: "account_log", Authenticated: true}, errFuturesUnsupportedFeed, ""},
		{"unsupported authenticated open_orders_snapshot feed", &subscription.Subscription{Asset: asset.Futures, Channel: wsFuturesFeedOpenOrdersSnapshot, QualifiedChannel: wsFuturesFeedOpenOrdersSnapshot, Authenticated: true}, errFuturesUnsupportedFeed, ""},
		{"unsupported authenticated fills_snapshot feed", &subscription.Subscription{Asset: asset.Futures, Channel: wsFuturesFeedFillsSnapshot, QualifiedChannel: wsFuturesFeedFillsSnapshot, Authenticated: true}, errFuturesUnsupportedFeed, ""},
		{"unsupported authenticated balances_snapshot feed", &subscription.Subscription{Asset: asset.Futures, Channel: wsFuturesFeedBalancesSnapshot, QualifiedChannel: wsFuturesFeedBalancesSnapshot, Authenticated: true}, errFuturesUnsupportedFeed, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			assert.ErrorIsf(t, e.ValidateSubscriptions(subscription.List{tc.s}), tc.err, "ValidateSubscriptions should reject %s", tc.s)
			err := validateFuturesSubscription(tc.s)
			assert.ErrorIsf(t, err, tc.err, "validateFuturesSubscription should reject %s", tc.s)
			assert.EqualErrorf(t, err, tc.err.Error()+": "+tc.s.String()+tc.detail, "validateFuturesSubscription should name %s in its error", tc.s)
		})
	}
}

func TestFuturesSubscribe(t *testing.T) {
	t.Parallel()
	// These cases are served locally, so they come before the connection a live run makes to Kraken, which can fail
	for _, tc := range []struct {
		name   string
		alerts map[string]string
		err    error
	}{
		{"a call in progress", nil, nil},
		{"a call in progress that Kraken refuses", map[string]string{"PF_XBTUSD": "Couldn't subscribe to invalid product `PF_XBTUSD`"}, errFuturesSubscriptionFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := &mockFuturesServer{alerts: tc.alerts}
			ex, conn := newFuturesTestExchange(t, server)
			testSubscribeCall(t, ex, conn, &server.answering, ex.futuresSubscribe, subscription.List{
				futuresSubscription(subscription.OrderbookChannel, wsFuturesFeedBook, futuresTestPair),
				futuresSubscription(subscription.AllTradesChannel, wsFuturesFeedTrade, futuresTestPair),
			}, tc.err)
		})
	}

	t.Run("subscriptions Kraken alerts", func(t *testing.T) {
		t.Parallel()
		piETHUSD := currency.NewPairWithDelimiter("PI", "ETHUSD", currency.UnderscoreDelimiter)
		server := &mockFuturesServer{alerts: map[string]string{"PI_XBTUSD": "Couldn't subscribe to invalid product `PI_XBTUSD`"}}
		ex, conn := newFuturesTestExchange(t, server)
		accepted := futuresSubscription(subscription.TickerChannel, wsFuturesFeedTicker, futuresTestPair)
		rejected := futuresSubscription(subscription.TickerChannel, wsFuturesFeedTicker, piXBTUSDPair)
		alsoAccepted := futuresSubscription(subscription.TickerChannel, wsFuturesFeedTicker, piETHUSD)
		err := ex.futuresSubscribe(t.Context(), conn, subscription.List{accepted, rejected, alsoAccepted})
		require.ErrorIs(t, err, errFuturesSubscriptionFailed, "a subscription Kraken alerts must error")
		assert.ErrorContains(t, err, "Couldn't subscribe to invalid product `PI_XBTUSD`", "the error should carry Kraken's alert")
		assertRequests(t, []string{`{"event":"subscribe","feed":"ticker","product_ids":["PF_XBTUSD","PI_XBTUSD","PI_ETHUSD"]}`}, server.takeRequests())
		assert.NotNil(t, ex.Websocket.GetSubscription(accepted), "the subscription acknowledged before the alert should be stored")
		assert.Nil(t, ex.Websocket.GetSubscription(rejected), "the alerted subscription should not be stored")
		assert.NotNil(t, ex.Websocket.GetSubscription(alsoAccepted), "the subscription acknowledged after the alert should be stored")

		// A request whose subscription is already as asked changes nothing, so it succeeds
		server.m.Lock()
		server.alerts = map[string]string{"PI_XBTUSD": wsFuturesAlreadySubscribed}
		server.m.Unlock()
		require.NoError(t, ex.futuresSubscribe(t.Context(), conn, subscription.List{rejected}), "futuresSubscribe must not error for a subscription Kraken already holds")
		assert.NotNil(t, ex.Websocket.GetSubscription(rejected), "a subscription Kraken already holds should be stored")
		server.m.Lock()
		server.alerts = map[string]string{"PI_XBTUSD": wsFuturesNotSubscribed}
		server.m.Unlock()
		require.NoError(t, ex.futuresUnsubscribe(t.Context(), conn, subscription.List{rejected}), "futuresUnsubscribe must not error for a subscription Kraken does not hold")
		assert.Nil(t, ex.Websocket.GetSubscription(rejected), "a subscription Kraken does not hold should be removed")

		server.m.Lock()
		server.alerts = map[string]string{"PF_XBTUSD": "Unsubscribe failed"}
		server.m.Unlock()
		err = ex.futuresUnsubscribe(t.Context(), conn, subscription.List{accepted})
		assert.ErrorIs(t, err, errFuturesSubscriptionFailed, "an unsubscription Kraken alerts should error")
		assert.NotNil(t, ex.Websocket.GetSubscription(accepted), "a subscription Kraken did not unsubscribe should be kept")
	})

	t.Run("acknowledgement of a product not requested", func(t *testing.T) {
		t.Parallel()
		ex, conn := newFuturesTestExchange(t, &mockFuturesServer{reply: `{"event":"subscribed","feed":"ticker","product_ids":["PF_MOONUSD"]}`})
		s := futuresSubscription(subscription.TickerChannel, wsFuturesFeedTicker, futuresTestPair)
		err := ex.futuresSubscribe(t.Context(), conn, subscription.List{s})
		assert.ErrorIs(t, err, errFuturesUnexpectedReply, "an acknowledgement of a product not requested should error")
		assert.Nil(t, ex.Websocket.GetSubscription(s), "the subscription should not be stored")
	})

	for _, tc := range []struct {
		channel, feed, snapshot string
		exp                     futuresTrackerCoverage
	}{
		{subscription.MyTradesChannel, wsFuturesFeedFills, `{"feed":"fills_snapshot","account":"DemoUser","fills":[]}`, futuresTrackerCoverage{fillsSnapshotSeen: true}},
		{subscription.MyOrdersChannel, wsFuturesFeedOpenOrders, `{"feed":"open_orders_snapshot","account":"DemoUser","orders":[` + futuresOpenOrder("o-1", 10, 0) + `]}`, futuresTrackerCoverage{ordersSnapshotSeen: true, quantity: 10}},
	} {
		t.Run("a snapshot of "+tc.feed+" stored while the call is in progress", func(t *testing.T) {
			t.Parallel()
			server := new(mockFuturesServer)
			ex, conn := newFuturesTestExchange(t, server)
			server.answering = func() {
				assert.NoError(t, ex.wsFuturesHandleData(t.Context(), conn, []byte(tc.snapshot)), "wsFuturesHandleData should store the snapshot")
			}
			require.NoError(t, ex.futuresSubscribe(t.Context(), conn, subscription.List{futuresSubscription(tc.channel, tc.feed)}), "futuresSubscribe must not error")
			ex.futuresOrders.mu.Lock()
			defer ex.futuresOrders.mu.Unlock()
			tc.exp.conn = conn
			assert.Equal(t, tc.exp, trackerCoverage(&ex.futuresOrders), "futuresSubscribe should keep what the feed's snapshot gave the order tracker")
		})
	}

	t.Run("challenge Kraken does not issue", func(t *testing.T) {
		t.Parallel()
		for _, tc := range []struct {
			name, reply string
			err         error
		}{
			{"refused", `{"event":"error","message":"Json Error"}`, errFuturesSubscriptionFailed},
			{"empty", `{"event":"challenge","message":""}`, errFuturesChallengeEmpty},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				server := &mockFuturesServer{challengeReply: tc.reply}
				ex, conn := newFuturesTestExchange(t, server)
				s := futuresSubscription(subscription.MyOrdersChannel, wsFuturesFeedOpenOrders)
				err := ex.futuresSubscribe(t.Context(), conn, subscription.List{s})
				assert.ErrorIs(t, err, tc.err, "a challenge Kraken does not issue should fail the subscription")
				assertRequests(t, []string{`{"event":"challenge","api_key":"test-key"}`}, server.takeRequests())
				assert.Nil(t, ex.Websocket.GetSubscription(s), "the subscription should not be stored")
			})
		}
	})

	ex := newTestExchange(t)
	server := new(mockFuturesServer)
	var url string
	if mockTests {
		url = newMockWebsocketURL(t, server.handle)
		useTestCredentials(ex)
	}
	useTestWebsocket(t, ex, url, wsFuturesConnection)
	// Feeds relay to the data handler, which is drained as the engine drains it, keeping what was not handled
	var errs []error
	var unhandled []websocket.UnhandledMessageWarning
	stop, drained := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(drained)
		for {
			select {
			case <-stop:
				return
			case p := <-ex.Websocket.DataHandler.C:
				switch data := p.Data.(type) {
				case error:
					errs = append(errs, data)
				case websocket.UnhandledMessageWarning:
					unhandled = append(unhandled, data)
				}
			}
		}
	}()
	stopDraining := sync.OnceFunc(func() {
		close(stop)
		<-drained
	})
	t.Cleanup(stopDraining)
	require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must subscribe without error")
	exp := subscription.List{
		futuresSubscription(subscription.TickerChannel, wsFuturesFeedTicker, futuresTestPair),
		futuresSubscription(subscription.AllTradesChannel, wsFuturesFeedTrade, futuresTestPair),
		futuresSubscription(subscription.OrderbookChannel, wsFuturesFeedBook, futuresTestPair),
	}
	// A live run subscribes to the account feeds only when the test config enables authenticated websocket use and holds
	// credentials
	if ex.Websocket.CanUseAuthenticatedEndpoints() && ex.AreCredentialsValid(t.Context()) {
		exp = append(exp, futuresSubscription(subscription.MyOrdersChannel, wsFuturesFeedOpenOrders), futuresSubscription(subscription.MyTradesChannel, wsFuturesFeedFills),
			futuresSubscription(subscription.MyWalletChannel, wsFuturesFeedBalances))
	}
	subs := ex.Websocket.GetSubscriptions()
	testsubs.EqualLists(t, exp, subs.Clone())
	for _, s := range subs {
		assert.Equalf(t, subscription.SubscribedState, s.State(), "%s should be subscribed", s)
	}
	if !mockTests {
		require.Eventually(t, func() bool {
			_, err := ticker.GetTicker(ex.Name, futuresTestPair, asset.Futures)
			return err == nil
		}, 30*time.Second, 100*time.Millisecond, "the ticker feed must store the futures ticker")
		require.Eventually(t, func() bool {
			_, err := ex.Websocket.Orderbook.GetOrderbook(futuresTestPair, asset.Futures)
			return err == nil
		}, 30*time.Second, 100*time.Millisecond, "the book feed must store the futures order book")
	}
	signed := futuresTestSignedChallenge(t)
	if mockTests {
		assertRequests(t, []string{
			`{"event":"subscribe","feed":"ticker","product_ids":["PF_XBTUSD"]}`,
			`{"event":"subscribe","feed":"trade","product_ids":["PF_XBTUSD"]}`,
			`{"event":"subscribe","feed":"book","product_ids":["PF_XBTUSD"]}`,
			`{"event":"challenge","api_key":"test-key"}`,
			`{"event":"subscribe","feed":"open_orders","api_key":"test-key","original_challenge":"` + futuresTestChallenge + `","signed_challenge":"` + signed + `"}`,
			`{"event":"subscribe","feed":"fills","api_key":"test-key","original_challenge":"` + futuresTestChallenge + `","signed_challenge":"` + signed + `"}`,
			`{"event":"subscribe","feed":"balances","api_key":"test-key","original_challenge":"` + futuresTestChallenge + `","signed_challenge":"` + signed + `"}`,
		}, server.takeRequests())
	}

	conn, err := ex.Websocket.GetConnection(wsFuturesConnection)
	require.NoError(t, err, "GetConnection must not error")
	require.NoError(t, ex.Websocket.UnsubscribeChannels(t.Context(), conn, subs), "UnsubscribeChannels must not error")
	assert.Empty(t, ex.Websocket.GetSubscriptions(), "UnsubscribeChannels should remove every subscription")
	stopDraining()
	assert.Empty(t, errs, "futures messages should be handled without error")
	assert.Empty(t, unhandled, "futures messages should all be handled")
	if mockTests {
		// The challenge issued on the connection is reused
		assertRequests(t, []string{
			`{"event":"unsubscribe","feed":"ticker","product_ids":["PF_XBTUSD"]}`,
			`{"event":"unsubscribe","feed":"trade","product_ids":["PF_XBTUSD"]}`,
			`{"event":"unsubscribe","feed":"book","product_ids":["PF_XBTUSD"]}`,
			`{"event":"unsubscribe","feed":"open_orders","api_key":"test-key","original_challenge":"` + futuresTestChallenge + `","signed_challenge":"` + signed + `"}`,
			`{"event":"unsubscribe","feed":"fills","api_key":"test-key","original_challenge":"` + futuresTestChallenge + `","signed_challenge":"` + signed + `"}`,
			`{"event":"unsubscribe","feed":"balances","api_key":"test-key","original_challenge":"` + futuresTestChallenge + `","signed_challenge":"` + signed + `"}`,
		}, server.takeRequests())
	}
}

func TestFuturesUnsubscribe(t *testing.T) {
	t.Parallel()
	t.Run("products Kraken unsubscribes or alerts", func(t *testing.T) {
		t.Parallel()
		server := &mockFuturesServer{alerts: map[string]string{"PI_XBTUSD": "Unsubscribe failed"}}
		ex, conn := newFuturesTestExchange(t, server)
		acknowledged := futuresSubscription(subscription.TickerChannel, wsFuturesFeedTicker, futuresTestPair)
		alerted := futuresSubscription(subscription.TickerChannel, wsFuturesFeedTicker, piXBTUSDPair)
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, acknowledged, alerted), "AddSuccessfulSubscriptions must not error")
		err := ex.futuresUnsubscribe(t.Context(), conn, subscription.List{acknowledged, alerted})
		require.ErrorIs(t, err, errFuturesSubscriptionFailed, "an unsubscription Kraken alerts must error")
		assert.ErrorContains(t, err, "unsubscribe "+alerted.String()+": "+errFuturesSubscriptionFailed.Error()+": alert Unsubscribe failed", "the error should name the subscription and carry Kraken's alert")
		assertRequests(t, []string{`{"event":"unsubscribe","feed":"ticker","product_ids":["PF_XBTUSD","PI_XBTUSD"]}`}, server.takeRequests())
		assert.Nil(t, ex.Websocket.GetSubscription(acknowledged), "a subscription Kraken unsubscribed should be removed")
		assert.NotNil(t, ex.Websocket.GetSubscription(alerted), "a subscription Kraken did not unsubscribe should be kept")
		assert.Equal(t, subscription.SubscribedState, alerted.State(), "a subscription Kraken did not unsubscribe should stay subscribed")
	})
	t.Run("a product Kraken does not hold", func(t *testing.T) {
		t.Parallel()
		server := &mockFuturesServer{alerts: map[string]string{"PF_XBTUSD": wsFuturesNotSubscribed}}
		ex, conn := newFuturesTestExchange(t, server)
		s := futuresSubscription(subscription.TickerChannel, wsFuturesFeedTicker, futuresTestPair)
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
		require.NoError(t, ex.futuresUnsubscribe(t.Context(), conn, subscription.List{s}), "futuresUnsubscribe must not error for a subscription Kraken does not hold")
		assertRequests(t, []string{`{"event":"unsubscribe","feed":"ticker","product_ids":["PF_XBTUSD"]}`}, server.takeRequests())
		assert.Nil(t, ex.Websocket.GetSubscription(s), "a subscription Kraken does not hold should be removed")
	})
	t.Run("account feeds signed with the connection's challenge", func(t *testing.T) {
		t.Parallel()
		server := new(mockFuturesServer)
		ex, conn := newFuturesTestExchange(t, server)
		fills := futuresSubscription(subscription.MyTradesChannel, wsFuturesFeedFills)
		balances := futuresSubscription(subscription.MyWalletChannel, wsFuturesFeedBalances)
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, fills, balances), "AddSuccessfulSubscriptions must not error")
		ex.futuresOrders.fillsSnapshot(conn)
		require.NoError(t, ex.futuresUnsubscribe(t.Context(), conn, subscription.List{fills, balances}), "futuresUnsubscribe must not error")
		signed := futuresTestSignedChallenge(t)
		assertRequests(t, []string{
			`{"event":"challenge","api_key":"test-key"}`,
			`{"event":"unsubscribe","feed":"fills","api_key":"test-key","original_challenge":"` + futuresTestChallenge + `","signed_challenge":"` + signed + `"}`,
			`{"event":"unsubscribe","feed":"balances","api_key":"test-key","original_challenge":"` + futuresTestChallenge + `","signed_challenge":"` + signed + `"}`,
		}, server.takeRequests())
		assert.Empty(t, ex.Websocket.GetSubscriptions(), "futuresUnsubscribe should remove the account feeds Kraken unsubscribed")
		ex.futuresOrders.mu.Lock()
		coverage := trackerCoverage(&ex.futuresOrders)
		ex.futuresOrders.mu.Unlock()
		assert.Equal(t, futuresTrackerCoverage{conn: conn}, coverage, "unsubscribing the fills feed should end the coverage its snapshot gave")
	})
	t.Run("an account feed Kraken alerts", func(t *testing.T) {
		t.Parallel()
		server := &mockFuturesServer{alerts: map[string]string{wsFuturesFeedFills: "Unsubscribe failed"}}
		ex, conn := newFuturesTestExchange(t, server)
		fills := futuresSubscription(subscription.MyTradesChannel, wsFuturesFeedFills)
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, fills), "AddSuccessfulSubscriptions must not error")
		ex.futuresOrders.fillsSnapshot(conn)
		err := ex.futuresUnsubscribe(t.Context(), conn, subscription.List{fills})
		assert.ErrorIs(t, err, errFuturesSubscriptionFailed, "an unsubscription Kraken alerts should error")
		assert.NotNil(t, ex.Websocket.GetSubscription(fills), "a feed Kraken did not unsubscribe should be kept")
		ex.futuresOrders.mu.Lock()
		coverage := trackerCoverage(&ex.futuresOrders)
		ex.futuresOrders.mu.Unlock()
		assert.Equal(t, futuresTrackerCoverage{conn: conn, fillsSnapshotSeen: true}, coverage, "a fills feed Kraken did not unsubscribe should keep the coverage its snapshot gave")
	})
	t.Run("a reply naming another product", func(t *testing.T) {
		t.Parallel()
		server := &mockFuturesServer{reply: `{"event":"unsubscribed","feed":"ticker","product_ids":["PI_XBTUSD"]}`}
		ex, conn := newFuturesTestExchange(t, server)
		s := futuresSubscription(subscription.TickerChannel, wsFuturesFeedTicker, futuresTestPair)
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
		err := ex.futuresUnsubscribe(t.Context(), conn, subscription.List{s})
		assert.ErrorIs(t, err, errFuturesUnexpectedReply, "a reply naming another product should error")
		assertRequests(t, []string{`{"event":"unsubscribe","feed":"ticker","product_ids":["PF_XBTUSD"]}`}, server.takeRequests())
		assert.NotNil(t, ex.Websocket.GetSubscription(s), "a subscription no reply confirmed should be kept")
	})
	for _, tc := range []struct {
		name         string
		alertedFirst bool
	}{
		{"an alert on one feed beside another feed Kraken unsubscribes", true},
		{"an alert on one feed after another feed Kraken unsubscribes", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := &mockFuturesServer{alerts: map[string]string{"PI_XBTUSD": "Unsubscribe failed"}}
			ex, conn := newFuturesTestExchange(t, server)
			alerted := futuresSubscription(subscription.TickerChannel, wsFuturesFeedTicker, piXBTUSDPair)
			acknowledged := futuresSubscription(subscription.AllTradesChannel, wsFuturesFeedTrade, futuresTestPair)
			subs := subscription.List{alerted, acknowledged}
			if !tc.alertedFirst {
				subs = subscription.List{acknowledged, alerted}
			}
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, subs...), "AddSuccessfulSubscriptions must not error")
			err := ex.futuresUnsubscribe(t.Context(), conn, subs)
			require.ErrorIs(t, err, errFuturesSubscriptionFailed, "an alert must error whatever another feed's reply")
			assert.ErrorContains(t, err, "Unsubscribe failed", "the error should carry Kraken's alert")
			assertRequests(t, []string{
				`{"event":"unsubscribe","feed":"ticker","product_ids":["PI_XBTUSD"]}`,
				`{"event":"unsubscribe","feed":"trade","product_ids":["PF_XBTUSD"]}`,
			}, server.takeRequests())
			assert.NotNil(t, ex.Websocket.GetSubscription(alerted), "a subscription Kraken did not unsubscribe should be kept")
			assert.Nil(t, ex.Websocket.GetSubscription(acknowledged), "a subscription Kraken unsubscribed should be removed")
		})
	}
	t.Run("an account feed on a connection whose challenge is empty", func(t *testing.T) {
		t.Parallel()
		server := &mockFuturesServer{challengeReply: `{"event":"challenge","message":""}`}
		ex, conn := newFuturesTestExchange(t, server)
		fills := futuresSubscription(subscription.MyTradesChannel, wsFuturesFeedFills)
		require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, fills), "AddSuccessfulSubscriptions must not error")
		assert.ErrorIs(t, ex.futuresUnsubscribe(t.Context(), conn, subscription.List{fills}), errFuturesChallengeEmpty, "an empty challenge should fail the unsubscription")
		assertRequests(t, []string{`{"event":"challenge","api_key":"test-key"}`}, server.takeRequests())
		assert.NotNil(t, ex.Websocket.GetSubscription(fills), "a feed whose unsubscription was not sent should be kept")
	})
	for _, tc := range []struct {
		name      string
		conn      websocket.Connection
		cancelled bool
		pair      currency.Pair
		err       error
	}{
		{"a cancelled request", new(immediateSubscriptionConnection), true, futuresTestPair, context.Canceled},
		{"a request Kraken does not answer in time", new(timedOutConnection), false, futuresTestPair, websocket.ErrSignatureTimeout},
		{"a subscription to an empty pair", new(immediateSubscriptionConnection), false, currency.EMPTYPAIR, currency.ErrCurrencyPairEmpty},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx, cancel := context.WithCancel(t.Context())
			if tc.cancelled {
				cancel()
			} else {
				defer cancel()
			}
			s := futuresSubscription(subscription.TickerChannel, wsFuturesFeedTicker, tc.pair)
			assert.ErrorIsf(t, newTestExchange(t).futuresUnsubscribe(ctx, tc.conn, subscription.List{s}), tc.err, "futuresUnsubscribe should return %s's error", tc.name)
		})
	}
	t.Run("a request whose deadline has passed", func(t *testing.T) {
		t.Parallel()
		ctx, cancel := context.WithDeadline(t.Context(), time.Now().Add(-time.Second))
		defer cancel()
		s := futuresSubscription(subscription.TickerChannel, wsFuturesFeedTicker, futuresTestPair)
		assert.ErrorIs(t, newTestExchange(t).futuresUnsubscribe(ctx, new(immediateSubscriptionConnection), subscription.List{s}), context.DeadlineExceeded, "futuresUnsubscribe should return the request's deadline error")
	})
	t.Run("an account feed without credentials", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		ex.SkipAuthCheck = false
		sharedtestvalues.SetTestCredentials(ex, &accounts.Credentials{})
		s := futuresSubscription(subscription.MyTradesChannel, wsFuturesFeedFills)
		assert.ErrorIs(t, ex.futuresUnsubscribe(t.Context(), new(timedOutConnection), subscription.List{s}), exchange.ErrCredentialsAreEmpty, "futuresUnsubscribe should not unsubscribe from an account feed it cannot sign")
	})
	for _, tc := range []struct {
		channel, feed string
		signed        bool
	}{
		{subscription.HeartbeatChannel, wsFuturesFeedHeartbeat, false},
		{wsFuturesFeedOpenPositions, wsFuturesFeedOpenPositions, true},
		{wsFuturesFeedNotifications, wsFuturesFeedNotifications, true},
	} {
		t.Run("the "+tc.feed+" feed, which takes no products", func(t *testing.T) {
			t.Parallel()
			server := new(mockFuturesServer)
			ex, conn := newFuturesTestExchange(t, server)
			s := futuresSubscription(tc.channel, tc.feed)
			require.NoError(t, ex.Websocket.AddSuccessfulSubscriptions(conn, s), "AddSuccessfulSubscriptions must not error")
			require.NoErrorf(t, ex.futuresUnsubscribe(t.Context(), conn, subscription.List{s}), "futuresUnsubscribe must not error for the %s feed", tc.feed)
			exp := []string{`{"event":"unsubscribe","feed":"` + tc.feed + `"}`}
			if tc.signed {
				exp = []string{
					`{"event":"challenge","api_key":"test-key"}`,
					`{"event":"unsubscribe","feed":"` + tc.feed + `","api_key":"test-key","original_challenge":"` + futuresTestChallenge + `","signed_challenge":"` + futuresTestSignedChallenge(t) + `"}`,
				}
			}
			assertRequests(t, exp, server.takeRequests())
			assert.Nilf(t, ex.Websocket.GetSubscription(s), "futuresUnsubscribe should remove the %s feed Kraken unsubscribed", tc.feed)
		})
	}
	t.Run("subscriptions made on connecting", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		seedTestAssetNames(ex)
		server := new(mockFuturesServer)
		var url string
		if mockTests {
			url = newMockWebsocketURL(t, server.handle)
		}
		ex.Features.Subscriptions = subscription.List{{Enabled: true, Asset: asset.Futures, Channel: subscription.TickerChannel}}
		useTestWebsocket(t, ex, url, wsFuturesConnection)
		require.NoError(t, ex.Websocket.Connect(t.Context()), "Connect must subscribe without error")
		conn, err := ex.Websocket.GetConnection(wsFuturesConnection)
		require.NoError(t, err, "GetConnection must not error")
		subs := ex.Websocket.GetSubscriptions()
		testsubs.EqualLists(t, subscription.List{futuresSubscription(subscription.TickerChannel, wsFuturesFeedTicker, futuresTestPair)}, subs.Clone())
		require.NoError(t, ex.futuresUnsubscribe(t.Context(), conn, subs), "futuresUnsubscribe must not error")
		assert.Empty(t, ex.Websocket.GetSubscriptions(), "futuresUnsubscribe should remove every subscription Kraken unsubscribed")
		if mockTests {
			assertRequests(t, []string{
				`{"event":"subscribe","feed":"ticker","product_ids":["PF_XBTUSD"]}`,
				`{"event":"unsubscribe","feed":"ticker","product_ids":["PF_XBTUSD"]}`,
			}, server.takeRequests())
		}
	})
}

func TestWebsocketFuturesHandleData(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	seedTestAssetNames(ex)
	useTestCredentials(ex)
	ex.Features.Enabled.TradeFeed = true
	ex.Websocket.Trade.Setup(true, ex.Websocket.DataHandler)
	ex.Features.Enabled.FillsFeed = true
	ex.Websocket.Fills.Setup(true, ex.Websocket.DataHandler)
	ex.futuresOrders.setUp = time.UnixMilli(1600256910739)
	conn, err := ex.Websocket.CreateTestConnection(wsFuturesConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	testexch.FixtureToDataHandler(t, "testdata/wsFutures.jsonl", func(ctx context.Context, b []byte) error {
		return ex.wsFuturesHandleData(ctx, conn, b)
	})
	got := relayed(ex)
	require.Len(t, got, 24, "wsFuturesHandleData must relay every payload")

	expTicker := &ticker.Price{
		Last:                82382,
		Bid:                 82380,
		BidSize:             0.0003,
		Ask:                 82381,
		AskSize:             0.4671,
		BaseVolume:          7779.8361,
		QuoteVolume:         636625710.8256,
		Open:                82634,
		High:                83262,
		Low:                 80320,
		PercentChange24Hour: -0.3,
		OpenInterest:        2370.562,
		MarkPrice:           82380.4640336367,
		IndexPrice:          82367.95,
		Pair:                futuresTestPair,
		ExchangeName:        t.Name(),
		AssetType:           asset.Futures,
		LastUpdated:         time.UnixMilli(1791518715420),
	}
	assert.Equal(t, expTicker, got[0], "the ticker should be relayed")
	stored, err := ticker.GetTicker(t.Name(), futuresTestPair, asset.Futures)
	require.NoError(t, err, "GetTicker must not error")
	assert.Equal(t, expTicker, stored, "the ticker should be stored as it was relayed")

	for i := 1; i < 5; i++ {
		assert.IsTypef(t, &orderbook.Depth{}, got[i], "payload %d should be the order book", i)
	}
	book, err := ex.Websocket.Orderbook.GetOrderbook(futuresTestPair, asset.Futures)
	require.NoError(t, err, "GetOrderbook must not error")
	// The updates add bids below the snapshot's
	assert.Equal(t, orderbook.Levels{{Price: 82380, Amount: 0.0003}, {Price: 82379, Amount: 0.0012}, {Price: 82378, Amount: 0.0003}, {Price: 82343, Amount: 0.1228}, {Price: 81529, Amount: 1.5296}, {Price: 81235, Amount: 0.0031}}, book.Bids, "the bids should have the updates applied")
	assert.Equal(t, orderbook.Levels{{Price: 82381, Amount: 0.6051}, {Price: 82382, Amount: 0.4345}, {Price: 82383, Amount: 0.0243}}, book.Asks, "the asks should be the snapshot's")
	assert.Equal(t, time.UnixMilli(1791518718754), book.LastUpdated, "the book should be as of the last update")
	lastUpdateID, err := ex.Websocket.Orderbook.LastUpdateID(futuresTestPair, asset.Futures)
	require.NoError(t, err, "LastUpdateID must not error")
	assert.Equal(t, int64(173877394), lastUpdateID, "the book should follow the last update's sequence number")

	futuresTrade := func(uid string, price, amount float64, ms int64) trade.Data {
		return trade.Data{Exchange: t.Name(), CurrencyPair: futuresTestPair, AssetType: asset.Futures, TID: uid, Side: order.Sell, Price: price, Amount: amount, Timestamp: time.UnixMilli(ms)}
	}
	assert.Equal(t, []trade.Data{
		futuresTrade("8fc9d2b3-f541-4e2b-8e0c-11559e0cd62b", 82382, 0.0002, 1791518714883),
		futuresTrade("d4d20435-6841-4f2d-8df9-0cd6a4198172", 82382, 0.0001, 1791518714883),
	}, got[5], "the trade snapshot should be relayed")
	assert.Equal(t, []trade.Data{futuresTrade("4fba15f2-e9e2-4811-8016-2c8b5d1e4c6e", 82380, 0.0002, 1791518719257)}, got[6], "the trade should be relayed")

	snapshotTime := time.UnixMilli(1612275024153)
	expOrders := []any{
		&order.Detail{
			Exchange:        t.Name(),
			AssetType:       asset.Futures,
			OrderID:         "723ba95f-13b7-418b-8fcf-ab7ba6620555",
			Pair:            futuresTestPair,
			Side:            order.Sell,
			Type:            order.StopLimit,
			Status:          order.Open,
			Price:           34900,
			TriggerPrice:    13789,
			Amount:          1000,
			RemainingAmount: 1000,
			Date:            snapshotTime,
			LastUpdated:     snapshotTime,
		},
		&order.Detail{
			Exchange:        t.Name(),
			AssetType:       asset.Futures,
			OrderID:         "59302619-41d2-4f0b-941f-7e7914760ad3",
			Pair:            futuresTestPair,
			Side:            order.Sell,
			Type:            order.TrailingStop,
			Status:          order.Open,
			TriggerPrice:    3200.1,
			Amount:          12,
			RemainingAmount: 12,
			Date:            snapshotTime,
			LastUpdated:     time.UnixMilli(1612275178153),
		},
		&order.Detail{
			Exchange:        t.Name(),
			AssetType:       asset.Futures,
			OrderID:         "7a2f793e-26f3-4987-a938-56d296a11560",
			Pair:            futuresTestPair,
			Side:            order.Sell,
			Type:            order.Limit,
			Status:          order.Open,
			Price:           35058,
			Amount:          1000,
			RemainingAmount: 1000,
			Date:            time.UnixMilli(1612275209430),
			LastUpdated:     time.UnixMilli(1612275209430),
		},
		&order.Detail{
			Exchange:        t.Name(),
			AssetType:       asset.Futures,
			OrderID:         "59302619-41d2-4f0b-941f-7e7914760ad3",
			Pair:            futuresTestPair,
			Side:            order.Sell,
			Type:            order.Limit,
			Status:          order.Open,
			ReduceOnly:      true,
			Price:           10640,
			Amount:          304,
			RemainingAmount: 304,
			Date:            time.UnixMilli(1567702877410),
			LastUpdated:     time.UnixMilli(1567702877410),
		},
		// A cancelled order is named by its ID alone
		&order.Detail{Exchange: t.Name(), AssetType: asset.Futures, OrderID: "660c6b23-8007-48c1-a7c9-4893f4572e8c", Status: order.Cancelled},
	}
	for i := range expOrders {
		assert.Equalf(t, expOrders[i], got[7+i], "open orders payload %d should be relayed", i)
	}

	piETHUSD := currency.NewPairWithDelimiter("PI", "ETHUSD", currency.UnderscoreDelimiter)
	makerTime, takerTime := time.UnixMilli(1600256910739), time.UnixMilli(1600256945531)
	expFills := []any{
		&order.Detail{
			Exchange:    t.Name(),
			AssetType:   asset.Futures,
			OrderID:     "9e30258b-5a98-4002-968a-5b0e149bcfbf",
			Pair:        futuresTestPair,
			Side:        order.Buy,
			Type:        order.Limit,
			LastUpdated: makerTime,
			Trades: []order.TradeHistory{{
				TID:       "cad76f07-814e-4dc6-8478-7867407b6bff",
				Price:     10937.5,
				Amount:    5000,
				Fee:       -0.00009142857,
				FeeAsset:  "XBT",
				Exchange:  t.Name(),
				Type:      order.Limit,
				Side:      order.Buy,
				Timestamp: makerTime,
				IsMaker:   true,
			}},
		},
		&order.Detail{
			Exchange:    t.Name(),
			AssetType:   asset.Futures,
			OrderID:     "7e60b6e8-e4c2-4ce8-bbd0-ef81e18b65bb",
			Pair:        piETHUSD,
			Side:        order.Buy,
			Type:        order.Limit,
			LastUpdated: takerTime,
			Trades: []order.TradeHistory{{
				TID:       "b1aa44b2-4f2a-4031-999c-ae1175c91580",
				Price:     364.65,
				Amount:    5000,
				Fee:       0.00685588921,
				FeeAsset:  "ETH",
				Exchange:  t.Name(),
				Type:      order.Limit,
				Side:      order.Buy,
				Timestamp: takerTime,
			}},
		},
		[]fill.Data{
			{
				ID:           "cad76f07-814e-4dc6-8478-7867407b6bff",
				Timestamp:    makerTime,
				Exchange:     t.Name(),
				AssetType:    asset.Futures,
				CurrencyPair: futuresTestPair,
				Side:         order.Buy,
				OrderID:      "9e30258b-5a98-4002-968a-5b0e149bcfbf",
				TradeID:      "cad76f07-814e-4dc6-8478-7867407b6bff",
				Price:        10937.5,
				Amount:       5000,
			},
			{
				ID:           "b1aa44b2-4f2a-4031-999c-ae1175c91580",
				Timestamp:    takerTime,
				Exchange:     t.Name(),
				AssetType:    asset.Futures,
				CurrencyPair: piETHUSD,
				Side:         order.Buy,
				OrderID:      "7e60b6e8-e4c2-4ce8-bbd0-ef81e18b65bb",
				TradeID:      "b1aa44b2-4f2a-4031-999c-ae1175c91580",
				Price:        364.65,
				Amount:       5000,
			},
		},
	}
	for i := range expFills {
		assert.Equalf(t, expFills[i], got[12+i], "fills payload %d should be relayed", i)
	}

	// The balances snapshot stores and relays the cash and multi-collateral wallets, then relays the message
	cash := accounts.CurrencyBalances{}
	for code, amount := range map[string]float64{
		"USDT": 4997.5012493753, "XBT": 0.1285407184, "ETH": 1.8714395862, "LTC": 47.6462740614, "GBP": 3733.488646461,
		"USDC": 5001.00020004, "USD": 5000, "BCH": 16.8924625832, "EUR": 4459.070194683, "XRP": 7065.5399485629,
	} {
		c := currency.NewCode(code)
		cash[c] = accounts.Balance{Currency: c, Total: amount, Free: amount}
	}
	flex := accounts.CurrencyBalances{
		currency.USDT: {Currency: currency.USDT},
		currency.USD:  {Currency: currency.USD},
	}
	assert.Equal(t, accounts.SubAccounts{
		{ID: "cash", AssetType: asset.Futures, Balances: cash},
		{ID: "flex", AssetType: asset.Futures, Balances: flex},
	}, futuresTestSubAccounts(t, got[15]), "the balances snapshot's wallets should be relayed")
	assert.IsType(t, &WebsocketFuturesBalances{}, got[16], "the balances snapshot should be relayed")
	usd := accounts.CurrencyBalances{currency.USD: {Currency: currency.USD, Total: 5000, Free: 5000}}
	assert.Equal(t, accounts.SubAccounts{{ID: "cash", AssetType: asset.Futures, Balances: usd}}, futuresTestSubAccounts(t, got[17]), "the cash wallet update should be relayed")
	assert.IsType(t, &WebsocketFuturesBalances{}, got[18], "the cash wallet update should be relayed")
	assert.Equal(t, accounts.SubAccounts{{ID: "flex", AssetType: asset.Futures, Balances: usd}}, futuresTestSubAccounts(t, got[19]), "the multi-collateral wallet update should be relayed")
	assert.IsType(t, &WebsocketFuturesBalances{}, got[20], "the multi-collateral wallet update should be relayed")
	margin, ok := got[21].(*WebsocketFuturesBalances)
	require.True(t, ok, "a margin account update must be relayed as the message alone")
	assert.Equal(t, map[string]WebsocketFuturesMarginAccount{"F-XBT:USD": {
		Name:           "F-XBT:USD",
		Pair:           "XBT/USD",
		Unit:           "XBT",
		PortfolioValue: 0.1219368845,
		Balance:        0.1219368845,
		Available:      0.1219368845,
	}}, margin.Futures, "the margin account should be relayed")
	// The cases share ex and read the balances it stored, in order
	for _, tc := range []struct {
		subAccount string
		c          currency.Code
		exp        accounts.Balance
	}{
		{"cash", currency.USD, accounts.Balance{Currency: currency.USD, Total: 5000, Free: 5000}},
		{"cash", currency.XBT, accounts.Balance{Currency: currency.XBT, Total: 0.1285407184, Free: 0.1285407184}},
		{"flex", currency.USD, accounts.Balance{Currency: currency.USD, Total: 5000, Free: 5000}},
	} {
		t.Run(tc.subAccount+" "+tc.c.String(), func(t *testing.T) {
			b, err := ex.Accounts.GetBalance(tc.subAccount, ex.GetDefaultCredentials(), asset.Futures, tc.c)
			require.NoErrorf(t, err, "GetBalance must not error for %s %s", tc.subAccount, tc.c)
			b.UpdatedAt = time.Time{}
			assert.Equalf(t, tc.exp, b, "the %s %s balance should be stored", tc.subAccount, tc.c)
		})
	}

	positions, ok := got[22].(*WebsocketFuturesPositions)
	require.True(t, ok, "the open positions must be relayed")
	require.Len(t, positions.Positions, 3, "every open position must be relayed")
	assert.Equal(t, time.Date(2023, 6, 21, 21, 40, 2, 118000000, time.UTC), positions.Positions[1].FillTime, "the position's latest fill time should be relayed")
	notifications, ok := got[23].(*WebsocketFuturesNotifications)
	require.True(t, ok, "the notifications must be relayed")
	assert.Equal(t, []WebsocketFuturesNotification{{ID: 5, Type: "market", Priority: "low", Note: "A note describing the notification.", EffectiveTime: types.Time(time.UnixMilli(1520288300000))}}, notifications.Notifications, "the notification should be relayed")

	t.Run("messages it rejects", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		conn, err := ex.Websocket.CreateTestConnection(wsFuturesConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		for _, tc := range []struct {
			name string
			msg  string
			err  error
		}{
			{"unmatched reply", `{"event":"subscribed","feed":"ticker","product_ids":["PF_XBTUSD"]}`, errFuturesUnexpectedReply},
			{"unsolicited alert", `{"event":"alert","message":"Bad request"}`, errFuturesUnexpectedReply},
			{"neither event nor feed", `{"product_id":"PF_XBTUSD"}`, websocket.ErrSignatureNotMatched},
			{"ticker product", `{"feed":"ticker","product_id":"PF_MOONUSD"}`, currency.ErrPairNotFound},
			{"book snapshot product", `{"feed":"book_snapshot","product_id":"PF_MOONUSD","bids":[],"asks":[]}`, currency.ErrPairNotFound},
			{"book update product", `{"feed":"book","product_id":"PF_MOONUSD","side":"buy","seq":1}`, currency.ErrPairNotFound},
			{"book update without a snapshot", `{"feed":"book","product_id":"PF_ETHUSD","side":"buy","seq":1,"price":2500,"qty":1,"timestamp":1791518718707}`, orderbook.ErrDepthNotFound},
			{"trade product", `{"feed":"trade","product_id":"PF_MOONUSD","side":"buy"}`, currency.ErrPairNotFound},
			{"trade side", `{"feed":"trade","product_id":"PF_XBTUSD","side":"up"}`, order.ErrSideIsInvalid},
			{"open order instrument", `{"feed":"open_orders_snapshot","orders":[{"instrument":"PF_MOONUSD","type":"limit"}]}`, currency.ErrPairNotFound},
			{"open order type", `{"feed":"open_orders","order":{"instrument":"PF_XBTUSD","type":"moon"}}`, errUnknownOrderType},
			{"fill instrument", `{"feed":"fills","fills":[{"instrument":"PF_MOONUSD","order_type":"lmt"}]}`, currency.ErrPairNotFound},
			{"fill order type", `{"feed":"fills","fills":[{"instrument":"PF_XBTUSD","order_type":"moon"}]}`, errUnknownOrderType},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				tcEx := newTestExchange(t)
				tcEx.Features.Enabled.TradeFeed = true
				assert.ErrorIs(t, tcEx.wsFuturesHandleData(t.Context(), conn, []byte(tc.msg)), tc.err, "wsFuturesHandleData should return the expected error")
			})
		}
		ex.Features.Enabled.TradeFeed = true
		// The cases share ex and conn in order, so each also checks that a message it rejects leaves nothing for the next
		for _, feed := range []string{
			wsFuturesFeedTicker, wsFuturesFeedBookSnapshot, wsFuturesFeedBook, wsFuturesFeedTradeSnapshot, wsFuturesFeedTrade,
			wsFuturesFeedOpenOrdersSnapshot, wsFuturesFeedOpenOrders, wsFuturesFeedFillsSnapshot, wsFuturesFeedFills,
			wsFuturesFeedBalancesSnapshot, wsFuturesFeedBalances, wsFuturesFeedOpenPositions, wsFuturesFeedNotifications,
		} {
			t.Run("undecodable "+feed, func(t *testing.T) {
				msg := `{"feed":"` + feed + `","product_id":7,"order":7,"orders":7,"fills":7,"holding":7,"positions":7,"notifications":7,"trades":7}`
				assert.Errorf(t, ex.wsFuturesHandleData(t.Context(), conn, []byte(msg)), "wsFuturesHandleData should reject a %s message it cannot decode", feed)
			})
		}
	})

	t.Run("account feed messages it cannot decode", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		conn, err := ex.Websocket.CreateTestConnection(wsFuturesConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		for _, tc := range []struct {
			name string
			msg  []byte
			exp  string
		}{
			{"open positions", []byte(`{"feed":"open_positions",` + futuresTestSigningFields + `,"positions":7}`), "*kraken.WebsocketFuturesPositions"},
			{"notifications", []byte(`{"feed":"notifications_auth",` + futuresTestSigningFields + `,"notifications":7}`), "*kraken.WebsocketFuturesNotifications"},
			{"open positions with a position it cannot decode", undecodableFuturesFixture(t, wsFuturesFeedOpenPositions, "positions", "[0]", "balance"), "*kraken.WebsocketFuturesPositions"},
			{"notifications with a notification it cannot decode", undecodableFuturesFixture(t, wsFuturesFeedNotifications, "notifications", "[0]", "id"), "*kraken.WebsocketFuturesNotifications"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				err := ex.wsFuturesHandleData(t.Context(), conn, tc.msg)
				assert.ErrorIs(t, err, errFuturesUndecodable, "wsFuturesHandleData should reject an account feed message it cannot decode")
				assert.EqualError(t, err, errFuturesUndecodable.Error()+": "+tc.exp, "wsFuturesHandleData should name only the type it decodes the message into")
				assertNoFuturesSigningFields(t, fmt.Sprint(err))
			})
		}
	})

	t.Run("unexpected events quoted by their fields", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		conn, err := ex.Websocket.CreateTestConnection(wsFuturesConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		type eventCase struct{ name, msg, exp string }
		cases := []eventCase{
			{
				name: "account feed acknowledgement",
				msg:  `{"event":"subscribed","feed":"open_orders","api_key":"test-key","original_challenge":"` + futuresTestChallenge + `","signed_challenge":"test-signed-challenge"}`,
				exp:  `event "subscribed", feed "open_orders", products [], message ""`,
			},
			{
				name: "product feed acknowledgement",
				msg:  `{"event":"unsubscribed","feed":"ticker","product_ids":["PF_XBTUSD","PF_ETHUSD"],"api_key":"test-key"}`,
				exp:  `event "unsubscribed", feed "ticker", products ["PF_XBTUSD" "PF_ETHUSD"], message ""`,
			},
			{
				name: "alert",
				msg:  `{"event":"alert","message":"Bad request","api_key":"test-key"}`,
				exp:  `event "alert", feed "", products [], message "Bad request"`,
			},
			{
				name: "invalid feed error",
				msg:  `{"event":"error","message":"Invalid feed"}`,
				exp:  `event "error", feed "", products [], message "Invalid feed"`,
			},
			{
				name: "invalid product error",
				msg:  `{"event":"error","message":"Invalid product id"}`,
				exp:  `event "error", feed "", products [], message "Invalid product id"`,
			},
			{
				name: "JSON error",
				msg:  `{"event":"error","message":"Json Error"}`,
				exp:  `event "error", feed "", products [], message "Json Error"`,
			},
			{
				name: "event it cannot decode",
				msg:  `{"event":"subscribed","feed":"open_orders","product_ids":"PF_XBTUSD","api_key":"test-key"}`,
				exp:  `event "subscribed"`,
			},
			{
				name: "event it cannot decode beside signing fields",
				msg:  `{"event":"subscribed",` + futuresTestSigningFields + `,"product_ids":7}`,
				exp:  `event "subscribed"`,
			},
			{
				name: "event that is not a string",
				msg:  `{"event":{` + futuresTestSigningFields + `}}`,
				exp:  "event of JSON type object",
			},
			{
				name: "event that is an array",
				msg:  `{"event":["ak-test","oc-test","sc-test"]}`,
				exp:  "event of JSON type array",
			},
		}
		// Kraken documents each feed's acknowledgement members, of which those of balances may leave out the signing fields
		feeds := []struct{ name, label, members, products string }{
			{"account_log", " beside signing fields", futuresTestSigningFields, "[]"},
			{"balances", "", "", "[]"},
			{"balances", " beside signing fields", futuresTestSigningFields, "[]"},
			{"fills", " beside signing fields", `"product_ids":["PF_XBTUSD"],` + futuresTestSigningFields, `["PF_XBTUSD"]`},
			{"heartbeat", "", "", "[]"},
			{"notifications_auth", " beside signing fields", futuresTestSigningFields, "[]"},
			{"open_orders", " beside signing fields", futuresTestSigningFields, "[]"},
			{"open_orders_verbose", " beside signing fields", futuresTestSigningFields, "[]"},
			{"open_positions", " beside signing fields", futuresTestSigningFields, "[]"},
			{"book", "", `"product_ids":["PF_XBTUSD"]`, `["PF_XBTUSD"]`},
			{"ticker", "", `"product_ids":["PF_XBTUSD"]`, `["PF_XBTUSD"]`},
			{"ticker_lite", "", `"product_ids":["PF_XBTUSD"]`, `["PF_XBTUSD"]`},
			{"trade", "", `"product_ids":["PF_XBTUSD"]`, `["PF_XBTUSD"]`},
		}
		events := []string{wsFuturesEventSubscribed, "subscribed_failed", wsFuturesEventUnsubscribed, "unsubscribed_failed"}
		acknowledgements := make([]eventCase, 0, len(feeds)*len(events))
		for _, feed := range feeds {
			for _, event := range events {
				msg := `{"event":"` + event + `","feed":"` + feed.name + `"`
				if feed.members != "" {
					msg += "," + feed.members
				}
				acknowledgements = append(acknowledgements, eventCase{
					name: feed.name + " " + event + " acknowledgement" + feed.label,
					msg:  msg + "}",
					exp:  fmt.Sprintf(`event %q, feed %q, products %s, message ""`, event, feed.name, feed.products),
				})
			}
		}
		for _, tc := range append(cases, acknowledgements...) {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				err := ex.wsFuturesHandleData(t.Context(), conn, []byte(tc.msg))
				assert.ErrorIs(t, err, errFuturesUnexpectedReply, "wsFuturesHandleData should reject an event no request awaits")
				assert.EqualError(t, err, errFuturesUnexpectedReply.Error()+": "+tc.exp, "wsFuturesHandleData should quote no field but the event, feed, products and message")
				assertNoFuturesSigningFields(t, fmt.Sprint(err))
			})
		}
	})

	t.Run("messages with neither event nor feed quoted by their fields", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		conn, err := ex.Websocket.CreateTestConnection(wsFuturesConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		for _, tc := range []struct{ name, msg, exp string }{
			{"products and message", `{"product_ids":["PF_XBTUSD"],"message":"Bad request",` + futuresTestSigningFields + `}`, `event "", feed "", products ["PF_XBTUSD"], message "Bad request"`},
			{"fields it cannot decode", `{` + futuresTestSigningFields + `,"product_ids":7}`, "event, feed, products and message undecodable"},
			{"invalid JSON", `{` + futuresTestSigningFields + `}}`, "event, feed, products and message undecodable"},
			{"array", `["ak-test","oc-test","sc-test"]`, "event, feed, products and message undecodable"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				err := ex.wsFuturesHandleData(t.Context(), conn, []byte(tc.msg))
				assert.ErrorIs(t, err, websocket.ErrSignatureNotMatched, "wsFuturesHandleData should reject a message with neither event nor feed")
				assert.EqualError(t, err, websocket.ErrSignatureNotMatched.Error()+": "+tc.exp, "wsFuturesHandleData should quote no field but the event, feed, products and message")
				assertNoFuturesSigningFields(t, fmt.Sprint(err))
			})
		}
	})

	t.Run("unhandled messages", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		conn, err := ex.Websocket.CreateTestConnection(wsFuturesConnection)
		require.NoError(t, err, "CreateTestConnection must not error")
		// The cases share ex, whose data handler the statements after them check is empty
		for _, tc := range []struct{ name, msg string }{
			{"info event", `{"event":"info","version":1}`},
			{"heartbeat", `{"feed":"heartbeat","time":1791518718452}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				require.NoErrorf(t, ex.wsFuturesHandleData(t.Context(), conn, []byte(tc.msg)), "wsFuturesHandleData must not error for %s", tc.msg)
			})
		}
		assert.Empty(t, ex.Websocket.DataHandler.C, "the info event and heartbeats should not be relayed")
		require.NoError(t, ex.wsFuturesHandleData(t.Context(), conn, []byte(`{"feed":"account_log","logs":[]}`)), "wsFuturesHandleData must not error for an unhandled feed")
		require.Len(t, ex.Websocket.DataHandler.C, 1, "an unhandled feed's message must be relayed")
		warning, ok := (<-ex.Websocket.DataHandler.C).Data.(websocket.UnhandledMessageWarning)
		require.True(t, ok, "an unhandled feed's message must be relayed as a warning")
		assert.Contains(t, warning.Message, "account_log", "the warning should carry the message")
		// The cases share ex, so each reads its own warning before the next is relayed
		for _, tc := range []struct{ name, msg, exp string }{
			{"unhandled feed beside signing fields", `{"feed":"account_log",` + futuresTestSigningFields + `,"logs":[]}`, `event "", feed "account_log", products [], message ""`},
			{"unhandled feed it cannot decode", `{"feed":"account_log",` + futuresTestSigningFields + `,"product_ids":7}`, "event, feed, products and message undecodable"},
			{"feed that is not a string", `{"feed":{` + futuresTestSigningFields + `}}`, "event, feed, products and message undecodable"},
			{"feed that is an array", `{"feed":["ak-test","oc-test","sc-test"]}`, "event, feed, products and message undecodable"},
			{"unhandled feed in invalid JSON", `{"feed":"account_log",` + futuresTestSigningFields + `}}`, "event, feed, products and message undecodable"},
			{
				"account log snapshot",
				`{"feed":"account_log_snapshot","logs":[{"id":1690,"date":"2019-07-11T08:00:00.000Z","asset":"bch","info":"funding rate change","booking_uid":"86fdc252-1b6e-40ec-ac1d-c7bd46ddeebf","margin_account":"f-bch:usd","old_balance":0.01215667051,"new_balance":0.01215736653,"old_average_entry_price":0.0,"new_average_entry_price":0.0,"trade_price":0.0,"mark_price":0.0,"realized_pnl":0.0,"fee":0.0,"execution":"","collateral":"bch","funding_rate":-8.7002552653e-8,"realized_funding":6.9602e-7,"conversion_spread_percentage":0.0,"liquidation_fee":0.0},{"id":1689,"date":"2019-07-11T04:00:00.000Z","asset":"bch","info":"funding rate change","booking_uid":"680d3973-5774-4a9d-b807-ab8aa73f95c3","margin_account":"f-bch:usd","old_balance":0.01215715298,"new_balance":0.01215667051,"old_average_entry_price":0.0,"new_average_entry_price":0.0,"trade_price":0.0,"mark_price":0.0,"realized_pnl":0.0,"fee":0.0,"execution":"","collateral":"bch","funding_rate":6.0309345058e-8,"realized_funding":-4.8247e-7,"conversion_spread_percentage":0.0,"liquidation_fee":0.0}]}`,
				`event "", feed "account_log_snapshot", products [], message ""`,
			},
			{
				"account log entry",
				`{"feed":"account_log","new_entry":{"id":1697,"date":"2019-07-11T13:00:27.632Z","asset":"pi_bchusd","info":"futures trade","booking_uid":"55a02b5b-2c90-4d43-b0eb-eb3801d50e3f","margin_account":"f-bch:usd","old_balance":1.0,"new_balance":2.0,"old_average_entry_price":413.3,"new_average_entry_price":374.3445326979084,"trade_price":342.1,"mark_price":342.4,"realized_pnl":0.0,"fee":0.0,"execution":"fc49fea9-8827-4a2e-8e36-c047523ddc30","collateral":"bch","funding_rate":1.64955714332e-7,"realized_funding":-1.31965e-6,"conversion_spread_percentage":0.0,"liquidation_fee":0.0}}`,
				`event "", feed "account_log", products [], message ""`,
			},
			{
				"verbose order cancellation",
				`{"feed":"open_orders_verbose","order_id":"660c6b23-8007-48c1-a7c9-4893f4572e8c","is_cancel":true,"reason":"cancelled_by_user"}`,
				`event "", feed "open_orders_verbose", products [], message ""`,
			},
			{
				"verbose open orders snapshot",
				`{"feed":"open_orders_verbose_snapshot","account":"0f9c23b8-63e2-40e4-9592-6d5aa57c12ba","orders":[{"instrument":"PF_XBTUSD","time":1567428848005,"last_update_time":1567428848005,"qty":100.0,"filled":0.0,"limit_price":8500.0,"stop_price":0.0,"type":"limit","order_id":"566942c8-a3b5-4184-a451-622b09493129","direction":0,"reduce_only":false},{"instrument":"PF_XBTUSD","time":1567428874347,"last_update_time":1567428874347,"qty":1501.0,"filled":0.0,"limit_price":7200.0,"stop_price":0.0,"type":"limit","order_id":"fcbb1459-6ed2-4b3c-a58c-67c4df7412cf","direction":0,"reduce_only":false},{"instrument":"PF_XBTUSD","time":1567515137945,"last_update_time":1567515137945,"qty":102.0,"filled":0.0,"limit_price":8500.0,"stop_price":0.0,"type":"limit","order_id":"3deea5c8-0274-4d33-988c-9e5a3895ccf8","direction":0,"reduce_only":false}]}`,
				`event "", feed "open_orders_verbose_snapshot", products [], message ""`,
			},
			{
				"verbose order rejection",
				`{"feed":"open_orders_verbose","order":{"instrument":"PF_XBTUSD","time":1567597581495,"last_update_time":1567597581495,"qty":102.0,"filled":0.0,"limit_price":10601.0,"stop_price":0.0,"type":"limit","order_id":"fa9806c9-cba9-4661-9f31-8c5fd045a95d","direction":0,"reduce_only":false},"is_cancel":true,"reason":"post_order_failed_because_it_would_be_filled"}`,
				`event "", feed "open_orders_verbose", products [], message ""`,
			},
			{
				"lite ticker",
				`{"feed":"ticker_lite","product_id":"PF_XBTUSD","bid":34932,"ask":34949.5,"change":3.3705205220015966,"premium":0.1,"volume":264126741,"tag":"perpetual","pair":"XBT:USD","dtm":0,"maturityTime":0,"volumeQuote":264126741}`,
				`event "", feed "ticker_lite", products [], message ""`,
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				require.NoErrorf(t, ex.wsFuturesHandleData(t.Context(), conn, []byte(tc.msg)), "wsFuturesHandleData must not error for the %s", tc.name)
				require.Len(t, ex.Websocket.DataHandler.C, 1, "the message must be relayed")
				warning, ok := (<-ex.Websocket.DataHandler.C).Data.(websocket.UnhandledMessageWarning)
				require.True(t, ok, "the message must be relayed as a warning")
				assert.Equal(t, ex.Name+websocket.UnhandledMessage+tc.exp, warning.Message, "the warning should quote no field but the event, feed, products and message")
				assertNoFuturesSigningFields(t, warning.Message)
			})
		}
	})

	t.Run("relay full", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		fillRelay(t, ex)
		messages := fixtureLines(t, "testdata/wsFutures.jsonl")[17:] // The open positions and the notifications
		for _, msg := range append(messages, []byte(`{"feed":"account_log","logs":[]}`)) {
			assert.ErrorContainsf(t, ex.wsFuturesHandleData(t.Context(), nil, msg), "channel buffer is full", "wsFuturesHandleData should return the error relaying %s", msg)
		}
	})
	t.Run("trades with the trade feed disabled", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		ex.Features.Enabled.TradeFeed = false
		ex.Features.Enabled.SaveTradeData = false
		require.NoError(t, ex.wsFuturesHandleData(t.Context(), nil, []byte(`{"feed":"trade","product_id":7}`)), "wsFuturesHandleData must not decode trades nobody uses")
		assert.Empty(t, ex.Websocket.DataHandler.C, "trades should not be relayed when the trade feed is disabled")
	})
	t.Run("balances once another account is configured", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		useTestCredentials(ex)
		subscribed := ex.GetDefaultCredentials()
		ex.wsFuturesAccount.Store(subscribed)
		ex.SetCredentials(&accounts.Credentials{Key: "a-later-key", Secret: testSecret})
		require.NoError(t, ex.wsFuturesHandleData(t.Context(), nil, []byte(`{"feed":"balances","holding":{"usd":222}}`)), "wsFuturesHandleData must not error")
		b, err := ex.Accounts.GetBalance("cash", subscribed, asset.Futures, currency.USD)
		require.NoError(t, err, "GetBalance must not error")
		assert.Equal(t, 222.0, b.Total, "wsFuturesHandleData should store the balances for the account they were subscribed to for")
		_, err = ex.Accounts.GetBalance("cash", ex.GetDefaultCredentials(), asset.Futures, currency.USD)
		assert.ErrorIs(t, err, accounts.ErrNoBalances, "wsFuturesHandleData should store nothing for the account configured since")

		// A wallet the feed reports unified is emptied, for the account it was reported to alone
		require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{{ID: "flex", AssetType: asset.Futures, Balances: accounts.CurrencyBalances{currency.USD: {Total: 30, Free: 30}}}}, true), "Save must not error")
		require.NoError(t, ex.wsFuturesHandleData(t.Context(), nil, []byte(`{"feed":"balances_snapshot","holding":{},"flex_futures":{"currencies":{},"unified_balances":true}}`)), "wsFuturesHandleData must not error")
		b, err = ex.Accounts.GetBalance("flex", ex.GetDefaultCredentials(), asset.Futures, currency.USD)
		require.NoError(t, err, "GetBalance must not error")
		assert.Equal(t, 30.0, b.Total, "wsFuturesHandleData should empty no wallet of the account configured since")
	})
}

// futuresTestSubAccounts asserts a payload is relayed sub-accounts whose balances are stamped, and clears the stamps so
// they compare with an expected value
func futuresTestSubAccounts(t *testing.T, payload any) accounts.SubAccounts {
	t.Helper()
	subAccts, ok := payload.(accounts.SubAccounts)
	require.True(t, ok, "the payload must be sub-accounts")
	for _, s := range subAccts {
		for c, b := range s.Balances {
			assert.NotZerof(t, b.UpdatedAt, "the %s %s balance should be stamped", s.ID, c)
			b.UpdatedAt = time.Time{}
			s.Balances[c] = b
		}
	}
	return subAccts
}

func TestWebsocketFuturesBookSequenceGap(t *testing.T) {
	t.Parallel()
	server := new(mockFuturesServer)
	ex, conn := newFuturesTestExchange(t, server)
	s := futuresSubscription(subscription.OrderbookChannel, wsFuturesFeedBook, futuresTestPair)
	require.NoError(t, ex.futuresSubscribe(t.Context(), conn, subscription.List{s}), "futuresSubscribe must not error")
	server.takeRequests()
	snapshot := `{"feed":"book_snapshot","product_id":"PF_XBTUSD","timestamp":1791518718655,"seq":173877391,"tickSize":null,"bids":[{"price":82380.0,"qty":0.0003}],"asks":[{"price":82381.0,"qty":0.6051}]}`
	require.NoError(t, ex.wsFuturesHandleData(t.Context(), conn, []byte(snapshot)), "wsFuturesHandleData must load the snapshot")
	gap := `{"feed":"book","product_id":"PF_XBTUSD","side":"buy","seq":173877393,"price":81529.0,"qty":1.5296,"timestamp":1791518718725}`
	require.ErrorIs(t, ex.wsFuturesHandleData(t.Context(), conn, []byte(gap)), errFuturesSequenceGap, "an update out of sequence must error")
	_, err := ex.Websocket.Orderbook.GetOrderbook(futuresTestPair, asset.Futures)
	assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "an update out of sequence should invalidate the book")
	next := `{"feed":"book","product_id":"PF_XBTUSD","side":"buy","seq":173877394,"price":82343.0,"qty":0.1228,"timestamp":1791518718754}`
	assert.NoError(t, ex.wsFuturesHandleData(t.Context(), conn, []byte(next)), "updates to an invalid book should be dropped until a new snapshot")

	exp := []string{
		`{"event":"unsubscribe","feed":"book","product_ids":["PF_XBTUSD"]}`,
		`{"event":"subscribe","feed":"book","product_ids":["PF_XBTUSD"]}`,
	}
	var got []string
	require.Eventually(t, func() bool {
		got = append(got, server.takeRequests()...)
		return len(got) >= len(exp)
	}, testWaitTimeout, 10*time.Millisecond, "an update out of sequence must resubscribe the book")
	assert.Equal(t, exp, got, "an update out of sequence should resubscribe the book, unsubscribing first")
	require.Eventually(t, func() bool {
		stored := ex.Websocket.GetSubscription(s)
		return stored != nil && stored.State() == subscription.SubscribedState
	}, testWaitTimeout, 10*time.Millisecond, "the book must be subscribed again")
	require.NoError(t, ex.wsFuturesHandleData(t.Context(), conn, []byte(snapshot)), "wsFuturesHandleData must load the new snapshot")
	_, err = ex.Websocket.Orderbook.GetOrderbook(futuresTestPair, asset.Futures)
	assert.NoError(t, err, "a new snapshot should restore the book")
}

func TestWebsocketFuturesResubscribeBookChannelNames(t *testing.T) {
	t.Parallel()
	snapshot := `{"feed":"book_snapshot","product_id":"PF_XBTUSD","timestamp":1791518718655,"seq":173877391,"tickSize":null,"bids":[{"price":82380.0,"qty":0.0003}],"asks":[{"price":82381.0,"qty":0.6051}]}`
	gap := `{"feed":"book","product_id":"PF_XBTUSD","side":"buy","seq":173877393,"price":81529.0,"qty":1.5296,"timestamp":1791518718725}`
	// The book cannot apply an update without a timestamp
	rejected := `{"feed":"book","product_id":"PF_XBTUSD","side":"buy","seq":173877392,"price":81529.0,"qty":1.5296}`
	for _, tc := range []struct {
		name    string
		channel string
		update  string
		err     error
	}{
		{"orderbook sequence gap", subscription.OrderbookChannel, gap, errFuturesSequenceGap},
		{"book sequence gap", wsFuturesFeedBook, gap, errFuturesSequenceGap},
		{"orderbook rejected update", subscription.OrderbookChannel, rejected, orderbook.ErrLastUpdatedNotSet},
		{"book rejected update", wsFuturesFeedBook, rejected, orderbook.ErrLastUpdatedNotSet},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			server := new(mockFuturesServer)
			ex, conn := newFuturesTestExchange(t, server)
			s := futuresSubscription(tc.channel, wsFuturesFeedBook, futuresTestPair)
			require.NoError(t, ex.futuresSubscribe(t.Context(), conn, subscription.List{s}), "futuresSubscribe must not error")
			server.takeRequests()
			require.NoError(t, ex.wsFuturesHandleData(t.Context(), conn, []byte(snapshot)), "wsFuturesHandleData must load the snapshot")
			require.ErrorIs(t, ex.wsFuturesHandleData(t.Context(), conn, []byte(tc.update)), tc.err, "wsFuturesHandleData must reject the update")
			exp := []string{
				`{"event":"unsubscribe","feed":"book","product_ids":["PF_XBTUSD"]}`,
				`{"event":"subscribe","feed":"book","product_ids":["PF_XBTUSD"]}`,
			}
			var got []string
			require.Eventually(t, func() bool {
				got = append(got, server.takeRequests()...)
				return len(got) >= len(exp)
			}, testWaitTimeout, 10*time.Millisecond, "the book must be resubscribed")
			assert.Equal(t, exp, got, "the book should be unsubscribed before being subscribed again")
			require.Eventually(t, func() bool {
				return s.State() == subscription.SubscribedState && ex.Websocket.GetSubscription(s) == s
			}, testWaitTimeout, 10*time.Millisecond, "the subscription must be subscribed again")
		})
	}
}

func TestFuturesOrderUpdateStatus(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		reason   string
		isCancel bool
		filled   float64
		exp      order.Status
	}{
		{"new_placed_order_by_user", false, 0, order.Open},
		{"limit_order_from_stop", false, 0, order.Open},
		{"partial_fill", false, 0.25, order.PartiallyFilled},
		{"full_fill", true, 0, order.Filled},
		{"stop_order_triggered", true, 0, order.Closed},
		{"contract_expired", true, 0, order.Expired},
		{"cancelled_by_user", true, 0, order.Cancelled},
		{"cancelled_by_user", true, 0.25, order.PartiallyFilledCancelled},
		{"cancelled_by_admin", true, 0, order.Cancelled},
		{"dead_man_switch", true, 0, order.Cancelled},
		{"liquidation", true, 0, order.Cancelled},
		{"not_enough_margin", true, 0, order.Cancelled},
		{"market_inactive", true, 0, order.Cancelled},
		{"post_order_failed_because_it_would_filled", true, 0, order.Rejected},
		{"post_order_failed_because_it_would_filled", true, 0.0001, order.PartiallyFilledCancelled},
		{"post_order_failed_because_it_would_filled", true, 0.25, order.PartiallyFilledCancelled},
		{"post_order_failed_because_it_would_filled", true, 1, order.PartiallyFilledCancelled},
		{"post_order_failed_because_it_would_filled", true, 1.5, order.PartiallyFilledCancelled},
		{"post_order_failed_because_it_would_filled", true, 3, order.PartiallyFilledCancelled},
		{"ioc_order_failed_because_it_would_not_be_executed", true, 0, order.Rejected},
		{"ioc_order_failed_because_it_would_not_be_executed", true, 0.0001, order.PartiallyFilledCancelled},
		{"ioc_order_failed_because_it_would_not_be_executed", true, 0.25, order.PartiallyFilledCancelled},
		{"ioc_order_failed_because_it_would_not_be_executed", true, 1, order.PartiallyFilledCancelled},
		{"ioc_order_failed_because_it_would_not_be_executed", true, 1.5, order.PartiallyFilledCancelled},
		{"ioc_order_failed_because_it_would_not_be_executed", true, 3, order.PartiallyFilledCancelled},
		{"would_execute_self", true, 0, order.Rejected},
		{"would_execute_self", true, 0.0001, order.PartiallyFilledCancelled},
		{"would_execute_self", true, 0.25, order.PartiallyFilledCancelled},
		{"would_execute_self", true, 1, order.PartiallyFilledCancelled},
		{"would_execute_self", true, 1.5, order.PartiallyFilledCancelled},
		{"would_execute_self", true, 3, order.PartiallyFilledCancelled},
		{"would_not_reduce_position", true, 0, order.Rejected},
		{"would_not_reduce_position", true, 0.0001, order.PartiallyFilledCancelled},
		{"would_not_reduce_position", true, 0.25, order.PartiallyFilledCancelled},
		{"would_not_reduce_position", true, 1, order.PartiallyFilledCancelled},
		{"would_not_reduce_position", true, 1.5, order.PartiallyFilledCancelled},
		{"would_not_reduce_position", true, 3, order.PartiallyFilledCancelled},
		{"order_for_edit_not_found", true, 0, order.Rejected},
		{"order_for_edit_not_found", true, 0.25, order.Rejected},
	} {
		t.Run(tc.reason+" with "+strconv.FormatFloat(tc.filled, 'f', -1, 64)+" filled", func(t *testing.T) {
			t.Parallel()
			assert.Equalf(t, tc.exp, futuresOrderUpdateStatus(tc.reason, tc.isCancel, tc.filled), "futuresOrderUpdateStatus should convert %s with %v filled", tc.reason, tc.filled)
		})
	}
}

func TestWebsocketFuturesConnect(t *testing.T) {
	t.Parallel()
	var restRequests atomic.Int32
	ex := newHTTPTestExchange(t, func(w http.ResponseWriter, _ *http.Request) {
		restRequests.Add(1)
		_, err := w.Write([]byte(`{"error":["EService:Unavailable"]}`))
		assert.NoError(t, err, "Write should not error")
	})
	useTestWebsocket(t, ex, newMockWebsocketURL(t, func(testing.TB, []byte, *gws.Conn) error { return nil }), wsFuturesConnection)
	conn, err := ex.Websocket.CreateTestConnection(wsFuturesConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	// The built-in asset names serve until Kraken's are read, so connecting goes on without them
	require.NoError(t, ex.wsFuturesConnect(t.Context(), conn), "wsFuturesConnect must not error when the assets cannot be seeded")
	t.Cleanup(func() { assert.NoError(t, conn.Shutdown(), "Shutdown should not error") })
	assert.NotZero(t, restRequests.Load(), "wsFuturesConnect should try to seed the assets")
	assert.False(t, ex.assetNames.seeded(), "wsFuturesConnect should leave the assets unseeded when seeding fails")

	seedTestAssetNames(ex)
	restRequests.Store(0)
	seeded, err := ex.Websocket.CreateTestConnection(wsFuturesConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	require.NoError(t, ex.wsFuturesConnect(t.Context(), seeded), "wsFuturesConnect must not error with the assets seeded")
	t.Cleanup(func() { assert.NoError(t, seeded.Shutdown(), "Shutdown should not error") })
	assert.Zero(t, restRequests.Load(), "wsFuturesConnect should not seed assets already seeded")

	useTestWebsocket(t, ex, "ws://127.0.0.1:1", wsFuturesConnection)
	unreachable, err := ex.Websocket.CreateTestConnection(wsFuturesConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	assert.Error(t, ex.wsFuturesConnect(t.Context(), unreachable), "wsFuturesConnect should return a failed dial's error")
}

func TestManageFuturesSubs(t *testing.T) {
	t.Parallel()
	server := &mockFuturesServer{alerts: map[string]string{"PI_XBTUSD": "Couldn't subscribe to invalid product `PI_XBTUSD`"}}
	ex, conn := newFuturesTestExchange(t, server)
	tickerPF := futuresSubscription(subscription.TickerChannel, wsFuturesFeedTicker, futuresTestPair)
	tradePF := futuresSubscription(subscription.AllTradesChannel, wsFuturesFeedTrade, futuresTestPair)
	tickerPI := futuresSubscription(subscription.TickerChannel, wsFuturesFeedTicker, piXBTUSDPair)
	err := ex.manageFuturesSubs(t.Context(), conn, wsFuturesEventSubscribe, subscription.List{tickerPF, tradePF, tickerPI})
	assert.ErrorIs(t, err, errFuturesSubscriptionFailed, "manageFuturesSubs should report a subscription Kraken alerts")
	assertRequests(t, []string{
		`{"event":"subscribe","feed":"ticker","product_ids":["PF_XBTUSD","PI_XBTUSD"]}`,
		`{"event":"subscribe","feed":"trade","product_ids":["PF_XBTUSD"]}`,
	}, server.takeRequests())
	assert.NotNil(t, ex.Websocket.GetSubscription(tickerPF), "manageFuturesSubs should record a subscription Kraken acknowledges")
	assert.NotNil(t, ex.Websocket.GetSubscription(tradePF), "manageFuturesSubs should go on to the next group after a failed one")
	assert.Nil(t, ex.Websocket.GetSubscription(tickerPI), "manageFuturesSubs should not record a subscription Kraken alerts")

	require.NoError(t, ex.manageFuturesSubs(t.Context(), conn, wsFuturesEventUnsubscribe, subscription.List{tickerPF, tradePF}), "manageFuturesSubs must not error unsubscribing")
	assertRequests(t, []string{
		`{"event":"unsubscribe","feed":"ticker","product_ids":["PF_XBTUSD"]}`,
		`{"event":"unsubscribe","feed":"trade","product_ids":["PF_XBTUSD"]}`,
	}, server.takeRequests())
	assert.Empty(t, ex.Websocket.GetSubscriptions(), "manageFuturesSubs should remove each subscription Kraken unsubscribes")
}

func TestManageFuturesSubGroup(t *testing.T) { //nolint:tparallel // its cases share ex, conn and server in order
	t.Parallel()
	server := &mockFuturesServer{alerts: map[string]string{wsFuturesFeedHeartbeat: wsFuturesAlreadySubscribed}}
	ex, conn := newFuturesTestExchange(t, server)
	signed := futuresTestSignedChallenge(t)
	tickers := subscription.List{
		futuresSubscription(subscription.TickerChannel, wsFuturesFeedTicker, futuresTestPair),
		futuresSubscription(subscription.TickerChannel, wsFuturesFeedTicker, piXBTUSDPair),
	}
	// The cases share ex, conn and server in order, so each also checks that a request keeps nothing from the last
	for _, tc := range []struct {
		name  string
		group subscription.List
		exp   []string
	}{
		{name: "product feed", group: tickers, exp: []string{`{"event":"subscribe","feed":"ticker","product_ids":["PF_XBTUSD","PI_XBTUSD"]}`}},
		// Kraken alerts a request for a feed already subscribed to, which leaves the feed as asked
		{name: "feed without products", group: subscription.List{futuresSubscription(subscription.HeartbeatChannel, wsFuturesFeedHeartbeat)}, exp: []string{`{"event":"subscribe","feed":"heartbeat"}`}},
		{
			name:  "account feed",
			group: subscription.List{futuresSubscription(subscription.MyOrdersChannel, wsFuturesFeedOpenOrders)},
			exp: []string{
				`{"event":"challenge","api_key":"test-key"}`,
				`{"event":"subscribe","feed":"open_orders","api_key":"test-key","original_challenge":"` + futuresTestChallenge + `","signed_challenge":"` + signed + `"}`,
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.NoErrorf(t, ex.manageFuturesSubGroup(t.Context(), conn, wsFuturesEventSubscribe, tc.group), "manageFuturesSubGroup must not error subscribing to the %s", tc.name)
			assertRequests(t, tc.exp, server.takeRequests())
			for _, s := range tc.group {
				assert.Equalf(t, subscription.SubscribedState, s.State(), "manageFuturesSubGroup should record the %s subscription %s", tc.name, s)
			}
		})
	}
	require.NoError(t, ex.manageFuturesSubGroup(t.Context(), conn, wsFuturesEventUnsubscribe, tickers), "manageFuturesSubGroup must not error unsubscribing")
	assertRequests(t, []string{`{"event":"unsubscribe","feed":"ticker","product_ids":["PF_XBTUSD","PI_XBTUSD"]}`}, server.takeRequests())
	// The cases read ex's subscriptions before the statements after them subscribe to PF_XBTUSD's ticker again
	for _, s := range tickers {
		t.Run("unsubscribed "+s.Pairs[0].String(), func(t *testing.T) {
			assert.Nilf(t, ex.Websocket.GetSubscription(s), "manageFuturesSubGroup should remove the unsubscribed %s", s)
		})
	}

	unanswered := futuresSubscription(subscription.TickerChannel, wsFuturesFeedTicker)
	answered := futuresSubscription(subscription.TickerChannel, wsFuturesFeedTicker, futuresTestPair)
	err := ex.manageFuturesSubGroup(t.Context(), conn, wsFuturesEventSubscribe, subscription.List{answered, unanswered})
	assert.ErrorIs(t, err, errSubscriptionResponseMissing, "manageFuturesSubGroup should report a subscription no reply answers")
	assert.NotNil(t, ex.Websocket.GetSubscription(answered), "manageFuturesSubGroup should record the subscription a reply answers")
	assertRequests(t, []string{`{"event":"subscribe","feed":"ticker","product_ids":["PF_XBTUSD"]}`}, server.takeRequests())

	err = ex.manageFuturesSubGroup(t.Context(), conn, wsFuturesEventSubscribe, subscription.List{futuresSubscription(subscription.TickerChannel, wsFuturesFeedTicker, currency.EMPTYPAIR)})
	assert.ErrorIs(t, err, currency.ErrCurrencyPairEmpty, "manageFuturesSubGroup should reject a subscription it cannot name a product for")
	assert.Empty(t, server.takeRequests(), "manageFuturesSubGroup should send nothing for a subscription it rejects")

	disconnected, err := ex.Websocket.CreateTestConnection(wsFuturesConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	assert.Error(t, ex.manageFuturesSubGroup(t.Context(), disconnected, wsFuturesEventSubscribe, subscription.List{futuresSubscription(subscription.HeartbeatChannel, wsFuturesFeedHeartbeat)}), "manageFuturesSubGroup should return a failed request's error")

	tickerSub := futuresSubscription(subscription.TickerChannel, wsFuturesFeedTicker, futuresTestPair)
	heartbeatSub := futuresSubscription(subscription.HeartbeatChannel, wsFuturesFeedHeartbeat)
	ordersSub := futuresSubscription(subscription.MyOrdersChannel, wsFuturesFeedOpenOrders)
	// The cases set the reply of the server they share with ex and conn in turn
	for _, tc := range []struct {
		name, reply string
		s           *subscription.Subscription
		err         error
		quoted      string
	}{
		{"error event", `{"event":"error","message":"Invalid product id"}`, tickerSub, errFuturesSubscriptionFailed, ""},
		{"product not requested", `{"event":"subscribed","feed":"ticker","product_ids":["PF_ETHUSD"]}`, tickerSub, errFuturesUnexpectedReply, `event "subscribed", feed "ticker", products ["PF_ETHUSD"], message ""`},
		{"several products", `{"event":"subscribed","feed":"ticker","product_ids":["PF_XBTUSD","PF_ETHUSD"]}`, tickerSub, errFuturesUnexpectedReply, `event "subscribed", feed "ticker", products ["PF_XBTUSD" "PF_ETHUSD"], message ""`},
		{"product for a feed without products", `{"event":"subscribed","feed":"heartbeat","product_ids":["PF_XBTUSD"]}`, heartbeatSub, errFuturesUnexpectedReply, `event "subscribed", feed "heartbeat", products ["PF_XBTUSD"], message ""`},
		{"product not requested with other fields", `{"event":"subscribed","feed":"ticker","product_ids":["PF_ETHUSD"],"message":"Subscribed","api_key":"test-key","original_challenge":"` + futuresTestChallenge + `","signed_challenge":"` + signed + `"}`, tickerSub, errFuturesUnexpectedReply, `event "subscribed", feed "ticker", products ["PF_ETHUSD"], message "Subscribed"`},
		{"products it cannot decode beside signing fields", `{"event":"unsubscribed","feed":"ticker",` + futuresTestSigningFields + `,"product_ids":7}`, tickerSub, errFuturesUndecodable, "*kraken.wsFuturesEvent"},
		{"products it cannot decode beside an account feed's signing fields", `{"event":"unsubscribed","feed":"open_orders",` + futuresTestSigningFields + `,"product_ids":7}`, ordersSub, errFuturesUndecodable, "*kraken.wsFuturesEvent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server.m.Lock()
			server.reply = tc.reply
			server.m.Unlock()
			err := ex.manageFuturesSubGroup(t.Context(), conn, wsFuturesEventUnsubscribe, subscription.List{tc.s})
			assert.ErrorIsf(t, err, tc.err, "manageFuturesSubGroup should reject a reply with %s", tc.name)
			if tc.quoted != "" {
				exp := fmt.Sprintf("%s %s: %s: %s", wsFuturesEventUnsubscribe, subscription.List{tc.s}, tc.err, tc.quoted)
				assert.EqualErrorf(t, err, exp, "manageFuturesSubGroup should quote no field of a reply with %s but its event, feed, products and message", tc.name)
			}
			assertNoFuturesSigningFields(t, fmt.Sprint(err))
		})
	}
	server.m.Lock()
	server.reply = `{"event":"unsubscribed","feed":"ticker","product_ids":"PF_XBTUSD"}`
	server.m.Unlock()
	assert.Error(t, ex.manageFuturesSubGroup(t.Context(), conn, wsFuturesEventUnsubscribe, subscription.List{answered}), "manageFuturesSubGroup should reject a reply it cannot decode")
	assert.NotNil(t, ex.Websocket.GetSubscription(answered), "manageFuturesSubGroup should keep a subscription whose unsubscription fails")

	noCreds := newTestExchange(t)
	noCreds.SkipAuthCheck = false
	sharedtestvalues.SetTestCredentials(noCreds, &accounts.Credentials{})
	err = noCreds.manageFuturesSubGroup(t.Context(), conn, wsFuturesEventSubscribe, subscription.List{futuresSubscription(subscription.MyTradesChannel, wsFuturesFeedFills)})
	assert.ErrorIs(t, err, exchange.ErrCredentialsAreEmpty, "manageFuturesSubGroup should not request an account feed it cannot sign")
}

func TestSignFuturesRequest(t *testing.T) { //nolint:tparallel // its cases run before the later statements, which sign requests too
	t.Parallel()
	server := new(mockFuturesServer)
	ex, conn := newFuturesTestExchange(t, server)
	signed := futuresTestSignedChallenge(t)
	req := &wsFuturesRequest{Event: wsFuturesEventSubscribe, Feed: wsFuturesFeedOpenOrders}
	require.NoError(t, ex.signFuturesRequest(t.Context(), conn, req), "signFuturesRequest must not error")
	exp := &wsFuturesRequest{Event: wsFuturesEventSubscribe, Feed: wsFuturesFeedOpenOrders, APIKey: "test-key", OriginalChallenge: futuresTestChallenge, SignedChallenge: signed}
	assert.Equal(t, exp, req, "signFuturesRequest should sign the request with the connection's challenge")
	assertRequests(t, []string{`{"event":"challenge","api_key":"test-key"}`}, server.takeRequests())

	req = &wsFuturesRequest{Event: wsFuturesEventSubscribe, Feed: wsFuturesFeedOpenOrders}
	require.NoError(t, ex.signFuturesRequest(t.Context(), conn, req), "signFuturesRequest must not error signing again")
	assert.Equal(t, exp, req, "signFuturesRequest should sign with the challenge it holds")
	assert.Empty(t, server.takeRequests(), "signFuturesRequest should not request a challenge the connection holds")

	// A challenge is issued on a connection, so another connection's challenge is not reused
	other, err := ex.Websocket.CreateTestConnection(wsFuturesConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	ex.futuresChallengeMu.Lock()
	ex.futuresChallenge = futuresChallenge{conn: other, account: ex.GetDefaultCredentials(), original: "stale", signed: "stale"}
	ex.futuresChallengeMu.Unlock()
	req = &wsFuturesRequest{Event: wsFuturesEventSubscribe, Feed: wsFuturesFeedOpenOrders}
	require.NoError(t, ex.signFuturesRequest(t.Context(), conn, req), "signFuturesRequest must not error for a connection without a challenge")
	assert.Equal(t, exp, req, "signFuturesRequest should sign with the connection's own challenge")
	assertRequests(t, []string{`{"event":"challenge","api_key":"test-key"}`}, server.takeRequests())
	assert.Error(t, ex.signFuturesRequest(t.Context(), other, &wsFuturesRequest{}), "signFuturesRequest should return a failed challenge request's error")

	// Nor is another account's, which its key signed
	account := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "another-key", Secret: "another-secret", SecretBase64Decoded: true})
	signedByAnother, err := futuresChallengeSignature("another-secret", futuresTestChallenge)
	require.NoError(t, err, "futuresChallengeSignature must not error")
	req = &wsFuturesRequest{Event: wsFuturesEventSubscribe, Feed: wsFuturesFeedOpenOrders}
	require.NoError(t, ex.signFuturesRequest(account, conn, req), "signFuturesRequest must not error for another account")
	assert.Equal(t, &wsFuturesRequest{Event: wsFuturesEventSubscribe, Feed: wsFuturesFeedOpenOrders, APIKey: "another-key", OriginalChallenge: futuresTestChallenge, SignedChallenge: signedByAnother}, req,
		"signFuturesRequest should sign another account's request with a challenge of its own")
	assertRequests(t, []string{`{"event":"challenge","api_key":"another-key"}`}, server.takeRequests())

	// The statements after the cases call signFuturesRequest too, so the cases run before them, as they did
	for _, tc := range []struct {
		name, reply string
		err         error
		exp         string
	}{
		{"refused", `{"event":"error","message":"Json Error"}`, errFuturesSubscriptionFailed, "futures websocket subscription failed: error Json Error"},
		{"empty", `{"event":"challenge","message":""}`, errFuturesChallengeEmpty, "futures websocket challenge empty"},
		{"undecodable beside signing fields", `{"event":"challenge",` + futuresTestSigningFields + `,"message":7}`, errFuturesUndecodable, "undecodable futures websocket message: *kraken.wsFuturesEvent"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tcEx, tcConn := newFuturesTestExchange(t, &mockFuturesServer{challengeReply: tc.reply})
			err := tcEx.signFuturesRequest(t.Context(), tcConn, &wsFuturesRequest{})
			assert.ErrorIsf(t, err, tc.err, "signFuturesRequest should reject a challenge reply that is %s", tc.name)
			assert.EqualErrorf(t, err, tc.exp, "signFuturesRequest should quote no field of a challenge reply that is %s but its event and message", tc.name)
			assertNoFuturesSigningFields(t, fmt.Sprint(err))
		})
	}
	undecodableEx, undecodableConn := newFuturesTestExchange(t, &mockFuturesServer{challengeReply: `{"event":7}`})
	assert.Error(t, undecodableEx.signFuturesRequest(t.Context(), undecodableConn, &wsFuturesRequest{}), "signFuturesRequest should reject a challenge reply it cannot decode")

	noCreds := newTestExchange(t)
	noCreds.SkipAuthCheck = false
	sharedtestvalues.SetTestCredentials(noCreds, &accounts.Credentials{})
	assert.ErrorIs(t, noCreds.signFuturesRequest(t.Context(), conn, &wsFuturesRequest{}), exchange.ErrCredentialsAreEmpty, "signFuturesRequest should not sign without credentials")
}

func TestFuturesRequest(t *testing.T) {
	t.Parallel()
	server := new(mockFuturesServer)
	ex, conn := newFuturesTestExchange(t, server)
	resps, err := ex.futuresRequest(t.Context(), conn, &wsFuturesRequest{Event: wsFuturesEventSubscribe, Feed: wsFuturesFeedTicker, ProductIDs: []string{"PF_XBTUSD", "PI_XBTUSD"}}, 2)
	require.NoError(t, err, "futuresRequest must not error")
	require.Len(t, resps, 2, "futuresRequest must return each reply expected")
	assert.JSONEq(t, `{"event":"subscribed","feed":"ticker","product_ids":["PF_XBTUSD"]}`, string(resps[0]), "futuresRequest should return the replies in the order received")
	assert.JSONEq(t, `{"event":"subscribed","feed":"ticker","product_ids":["PI_XBTUSD"]}`, string(resps[1]), "futuresRequest should return the replies in the order received")
	assertRequests(t, []string{`{"event":"subscribe","feed":"ticker","product_ids":["PF_XBTUSD","PI_XBTUSD"]}`}, server.takeRequests())

	// Kraken's replies do not name the request they answer, so each request must wait for the one before to be answered.
	// The cases share conn and send their requests at once, each from its own goroutine, rather than as parallel subtests
	var wg sync.WaitGroup
	for _, product := range []string{"PF_XBTUSD", "PF_ETHUSD", "PF_SOLUSD", "PF_XRPUSD", "PF_LTCUSD", "PF_DOTUSD", "PF_ADAUSD", "PF_BCHUSD"} {
		wg.Go(func() {
			t.Run(product, func(t *testing.T) {
				resps, err := ex.futuresRequest(t.Context(), conn, &wsFuturesRequest{Event: wsFuturesEventSubscribe, Feed: wsFuturesFeedTicker, ProductIDs: []string{product}}, 1)
				if assert.NoErrorf(t, err, "futuresRequest should not error for %s", product) && assert.Lenf(t, resps, 1, "futuresRequest should return %s's reply", product) {
					assert.JSONEqf(t, `{"event":"subscribed","feed":"ticker","product_ids":["`+product+`"]}`, string(resps[0]), "futuresRequest should return the reply to %s's request", product)
				}
			})
		})
	}
	wg.Wait()

	disconnected, err := ex.Websocket.CreateTestConnection(wsFuturesConnection)
	require.NoError(t, err, "CreateTestConnection must not error")
	_, err = ex.futuresRequest(t.Context(), disconnected, &wsFuturesRequest{Event: wsFuturesEventSubscribe, Feed: wsFuturesFeedHeartbeat}, 1)
	assert.Error(t, err, "futuresRequest should return a failed send's error")
}

func TestFuturesDecodeError(t *testing.T) {
	t.Parallel()
	err := futuresDecodeError(new(WebsocketFuturesFills))
	assert.ErrorIs(t, err, errFuturesUndecodable, "futuresDecodeError should return errFuturesUndecodable")
	assert.EqualError(t, err, "undecodable futures websocket message: *kraken.WebsocketFuturesFills", "futuresDecodeError should name the type decoded into")
}

func TestFuturesMessageFields(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ name, msg, exp string }{
		{"every field", `{"event":"alert","feed":"ticker","product_ids":["PF_XBTUSD","PF_ETHUSD"],"message":"Bad request",` + futuresTestSigningFields + `}`, `event "alert", feed "ticker", products ["PF_XBTUSD" "PF_ETHUSD"], message "Bad request"`},
		{"signing fields alone", `{` + futuresTestSigningFields + `}`, `event "", feed "", products [], message ""`},
		{"field it cannot decode", `{"feed":"account_log",` + futuresTestSigningFields + `,"product_ids":7}`, "event, feed, products and message undecodable"},
		{"invalid JSON", `{"feed":"account_log",` + futuresTestSigningFields + `}}`, "event, feed, products and message undecodable"},
		{"array", `["ak-test","oc-test","sc-test"]`, "event, feed, products and message undecodable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got := futuresMessageFields([]byte(tc.msg))
			assert.Equal(t, tc.exp, got, "futuresMessageFields should name the message by its event, feed, products and message alone")
			assertNoFuturesSigningFields(t, got)
		})
	}
}

func TestFuturesPair(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	pair, err := ex.futuresPair("PF_XBTUSD")
	require.NoError(t, err, "futuresPair must not error")
	assert.Equal(t, futuresTestPair, pair, "futuresPair should return the available pair the product ID names")
	_, err = ex.futuresPair("PF_MOONUSD")
	assert.ErrorIs(t, err, currency.ErrPairNotFound, "futuresPair should reject a product without an available pair")
}

func TestWebsocketFuturesProcessTicker(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	msg := `{"time":1791518715420,"product_id":"PI_XBTUSD","feed":"ticker","bid":82370.5,"ask":82371.0,"bid_size":1200,"ask_size":3400,"volume":596069,"volumeQuote":596102,"index":82367.95,"last":82371.0,"change":-0.25,"openInterest":21450021,"markPrice":82370.2,"open":82590.0,"high":83200.0,"low":80310.0}`
	require.NoError(t, ex.wsFuturesProcessTicker(t.Context(), []byte(msg)), "wsFuturesProcessTicker must not error")
	exp := &ticker.Price{
		Last:    82371,
		Bid:     82370.5,
		BidSize: 1200,
		Ask:     82371,
		AskSize: 3400,
		// An inverse contract's volume counts its quote currency
		QuoteVolume:         596102,
		Open:                82590,
		High:                83200,
		Low:                 80310,
		PercentChange24Hour: -0.25,
		OpenInterest:        21450021,
		MarkPrice:           82370.2,
		IndexPrice:          82367.95,
		Pair:                piXBTUSDPair,
		ExchangeName:        t.Name(),
		AssetType:           asset.Futures,
		LastUpdated:         time.UnixMilli(1791518715420),
	}
	assert.Equal(t, []any{exp}, relayed(ex), "wsFuturesProcessTicker should relay the ticker")
	stored, err := ticker.GetTicker(t.Name(), piXBTUSDPair, asset.Futures)
	require.NoError(t, err, "GetTicker must not error")
	assert.Equal(t, exp, stored, "wsFuturesProcessTicker should store the ticker it relays")

	err = ex.wsFuturesProcessTicker(t.Context(), []byte(`{"feed":"ticker","product_id":"PF_XBTUSD","bid":82380.0,"ask":82380.0}`))
	assert.ErrorIs(t, err, ticker.ErrBidEqualsAsk, "wsFuturesProcessTicker should return a ticker the store rejects")
	assert.Empty(t, relayed(ex), "wsFuturesProcessTicker should not relay a ticker the store rejects")
	assert.ErrorIs(t, ex.wsFuturesProcessTicker(t.Context(), []byte(`{"feed":"ticker","product_id":"PF_MOONUSD"}`)), currency.ErrPairNotFound, "wsFuturesProcessTicker should reject an unknown product")
	assert.Error(t, ex.wsFuturesProcessTicker(t.Context(), []byte(`{"feed":"ticker","product_id":7}`)), "wsFuturesProcessTicker should reject a ticker it cannot decode")
}

func TestWebsocketFuturesLoadBookSnapshot(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	require.NoError(t, ex.wsFuturesLoadBookSnapshot(t.Context(), fixtureLines(t, "testdata/wsFutures.jsonl")[3]), "wsFuturesLoadBookSnapshot must not error")
	book, err := ex.Websocket.Orderbook.GetOrderbook(futuresTestPair, asset.Futures)
	require.NoError(t, err, "GetOrderbook must not error")
	assert.Equal(t, orderbook.Levels{{Price: 82380, Amount: 0.0003}, {Price: 82379, Amount: 0.0012}, {Price: 82378, Amount: 0.0003}}, book.Bids, "wsFuturesLoadBookSnapshot should load the bids")
	assert.Equal(t, orderbook.Levels{{Price: 82381, Amount: 0.6051}, {Price: 82382, Amount: 0.4345}, {Price: 82383, Amount: 0.0243}}, book.Asks, "wsFuturesLoadBookSnapshot should load the asks")
	assert.Equal(t, time.UnixMilli(1791518718655), book.LastUpdated, "wsFuturesLoadBookSnapshot should stamp the book with the snapshot's time")
	assert.Equal(t, int64(173877391), book.LastUpdateID, "wsFuturesLoadBookSnapshot should record the snapshot's sequence number")
	assert.ErrorIs(t, ex.wsFuturesLoadBookSnapshot(t.Context(), []byte(`{"feed":"book_snapshot","product_id":"PF_MOONUSD","bids":[],"asks":[]}`)), currency.ErrPairNotFound, "wsFuturesLoadBookSnapshot should reject an unknown product")
	assert.Error(t, ex.wsFuturesLoadBookSnapshot(t.Context(), []byte(`{"feed":"book_snapshot","bids":7}`)), "wsFuturesLoadBookSnapshot should reject a snapshot it cannot decode")
}

func TestWebsocketFuturesUpdateBook(t *testing.T) {
	t.Parallel()
	server := new(mockFuturesServer)
	ex, conn := newFuturesTestExchange(t, server)
	s := futuresSubscription(subscription.OrderbookChannel, wsFuturesFeedBook, futuresTestPair)
	require.NoError(t, ex.futuresSubscribe(t.Context(), conn, subscription.List{s}), "futuresSubscribe must not error")
	server.takeRequests()
	lines := fixtureLines(t, "testdata/wsFutures.jsonl")
	assert.ErrorIs(t, ex.wsFuturesUpdateBook(t.Context(), conn, lines[4]), orderbook.ErrDepthNotFound, "wsFuturesUpdateBook should reject an update before a snapshot")
	require.NoError(t, ex.wsFuturesLoadBookSnapshot(t.Context(), lines[3]), "wsFuturesLoadBookSnapshot must not error")
	require.NoError(t, ex.wsFuturesUpdateBook(t.Context(), conn, lines[4]), "wsFuturesUpdateBook must not error for a bid update")
	ask := `{"feed":"book","product_id":"PF_XBTUSD","side":"sell","seq":173877393,"price":82382.0,"qty":0.0,"timestamp":1791518718725}`
	require.NoError(t, ex.wsFuturesUpdateBook(t.Context(), conn, []byte(ask)), "wsFuturesUpdateBook must not error for an ask update")
	book, err := ex.Websocket.Orderbook.GetOrderbook(futuresTestPair, asset.Futures)
	require.NoError(t, err, "GetOrderbook must not error")
	assert.Equal(t, orderbook.Levels{{Price: 82380, Amount: 0.0003}, {Price: 82379, Amount: 0.0012}, {Price: 82378, Amount: 0.0003}, {Price: 81235, Amount: 0.0031}}, book.Bids, "wsFuturesUpdateBook should apply a buy update to the bids")
	assert.Equal(t, orderbook.Levels{{Price: 82381, Amount: 0.6051}, {Price: 82383, Amount: 0.0243}}, book.Asks, "wsFuturesUpdateBook should remove the ask level a sell update zeroes")
	assert.Equal(t, int64(173877393), book.LastUpdateID, "wsFuturesUpdateBook should follow the updates' sequence numbers")
	assert.Equal(t, time.UnixMilli(1791518718725), book.LastUpdated, "wsFuturesUpdateBook should stamp the book with the last update's time")

	gap := `{"feed":"book","product_id":"PF_XBTUSD","side":"buy","seq":173877395,"price":82343.0,"qty":0.1228,"timestamp":1791518718754}`
	assert.ErrorIs(t, ex.wsFuturesUpdateBook(t.Context(), conn, []byte(gap)), errFuturesSequenceGap, "wsFuturesUpdateBook should reject an update out of sequence")
	_, err = ex.Websocket.Orderbook.GetOrderbook(futuresTestPair, asset.Futures)
	assert.ErrorIs(t, err, orderbook.ErrOrderbookInvalid, "wsFuturesUpdateBook should invalidate a book an update skips")
	assert.NoError(t, ex.wsFuturesUpdateBook(t.Context(), conn, []byte(gap)), "wsFuturesUpdateBook should drop updates to an invalid book")
	exp := []string{
		`{"event":"unsubscribe","feed":"book","product_ids":["PF_XBTUSD"]}`,
		`{"event":"subscribe","feed":"book","product_ids":["PF_XBTUSD"]}`,
	}
	var got []string
	require.Eventually(t, func() bool {
		got = append(got, server.takeRequests()...)
		return len(got) >= len(exp)
	}, testWaitTimeout, 10*time.Millisecond, "wsFuturesUpdateBook must resubscribe a book an update skips")
	assert.Equal(t, exp, got, "wsFuturesUpdateBook should resubscribe a book an update skips once, unsubscribing first")
	require.Eventually(t, func() bool {
		stored := ex.Websocket.GetSubscription(s)
		return stored != nil && stored.State() == subscription.SubscribedState
	}, testWaitTimeout, 10*time.Millisecond, "the book must be subscribed again")

	assert.ErrorIs(t, ex.wsFuturesUpdateBook(t.Context(), conn, []byte(`{"feed":"book","product_id":"PF_MOONUSD","side":"buy","seq":1}`)), currency.ErrPairNotFound, "wsFuturesUpdateBook should reject an unknown product")
	assert.Error(t, ex.wsFuturesUpdateBook(t.Context(), conn, []byte(`{"feed":"book","product_id":"PF_XBTUSD","seq":"1"}`)), "wsFuturesUpdateBook should reject an update it cannot decode")

	t.Run("book resubscription", func(t *testing.T) {
		t.Parallel()
		snapshot := `{"feed":"book_snapshot","product_id":"PF_XBTUSD","timestamp":1791518718655,"seq":173877391,"tickSize":null,"bids":[{"price":82380.0,"qty":0.0003}],"asks":[{"price":82381.0,"qty":0.6051}]}`
		setup := func(t *testing.T) (*Exchange, websocket.Connection, *mockFuturesServer, *subscription.Subscription) {
			t.Helper()
			server := new(mockFuturesServer)
			ex, conn := newFuturesTestExchange(t, server)
			s := futuresSubscription(subscription.OrderbookChannel, wsFuturesFeedBook, futuresTestPair)
			require.NoError(t, ex.futuresSubscribe(t.Context(), conn, subscription.List{s}), "futuresSubscribe must not error")
			server.takeRequests()
			require.NoError(t, ex.wsFuturesHandleData(t.Context(), conn, []byte(snapshot)), "wsFuturesHandleData must load the snapshot")
			return ex, conn, server, s
		}

		t.Run("rejected update", func(t *testing.T) {
			t.Parallel()
			ex, conn, server, s := setup(t)
			// The book cannot apply an update without a timestamp
			rejected := `{"feed":"book","product_id":"PF_XBTUSD","side":"buy","seq":173877392,"price":81529.0,"qty":1.5296}`
			err := ex.wsFuturesUpdateBook(t.Context(), conn, []byte(rejected))
			require.ErrorIs(t, err, orderbook.ErrLastUpdatedNotSet, "an update the book rejects must error")
			exp := []string{
				`{"event":"unsubscribe","feed":"book","product_ids":["PF_XBTUSD"]}`,
				`{"event":"subscribe","feed":"book","product_ids":["PF_XBTUSD"]}`,
			}
			var got []string
			require.Eventually(t, func() bool {
				got = append(got, server.takeRequests()...)
				return len(got) >= len(exp)
			}, testWaitTimeout, 10*time.Millisecond, "an update the book rejects must resubscribe the book")
			assert.Equal(t, exp, got, "an update the book rejects should resubscribe the book, unsubscribing first")
			require.Eventually(t, func() bool {
				stored := ex.Websocket.GetSubscription(s)
				return stored != nil && stored.State() == subscription.SubscribedState
			}, testWaitTimeout, 10*time.Millisecond, "the book must be subscribed again")
		})

		t.Run("unrelayed update", func(t *testing.T) {
			t.Parallel()
			ex, conn, server, _ := setup(t)
			fillRelay(t, ex)
			update := `{"feed":"book","product_id":"PF_XBTUSD","side":"buy","seq":173877392,"price":81529.0,"qty":1.5296,"timestamp":1791518718725}`
			err := ex.wsFuturesUpdateBook(t.Context(), conn, []byte(update))
			require.Error(t, err, "an update the data handler cannot relay must error")
			assert.NotErrorIs(t, err, orderbook.ErrOrderbookInvalid, "an update the data handler cannot relay should leave the book valid")
			id, err := ex.Websocket.Orderbook.LastUpdateID(futuresTestPair, asset.Futures)
			require.NoError(t, err, "LastUpdateID must not error for a valid book")
			assert.Equal(t, int64(173877392), id, "the update should be applied although it was not relayed")
			var got []string
			assert.Never(t, func() bool {
				got = append(got, server.takeRequests()...)
				return len(got) != 0
			}, 100*time.Millisecond, 5*time.Millisecond, "an update the data handler cannot relay should not resubscribe the book")
		})
	})
}

func TestFuturesBookLevels(t *testing.T) {
	t.Parallel()
	got := futuresBookLevels([]WebsocketFuturesBookLevel{{Price: 82380, Quantity: 0.0003}, {Price: 82379, Quantity: 0.0012}})
	assert.Equal(t, orderbook.Levels{{Price: 82380, Amount: 0.0003}, {Price: 82379, Amount: 0.0012}}, got, "futuresBookLevels should convert each level in order")
	assert.Empty(t, futuresBookLevels(nil), "futuresBookLevels should return no levels without any")
}

func TestWebsocketFuturesProcessTrades(t *testing.T) { //nolint:tparallel // its cases share ex, whose relayed payloads the later statements check
	t.Parallel()
	ex := newTestExchange(t)
	ex.Features.Enabled.TradeFeed = true
	ex.Websocket.Trade.Setup(true, ex.Websocket.DataHandler)
	snapshot := `{"feed":"trade_snapshot","product_id":"PF_XBTUSD","trades":[` +
		`{"product_id":"PF_XBTUSD","feed":"trade","uid":"8fc9d2b3-f541-4e2b-8e0c-11559e0cd62b","side":"sell","type":"fill","time":1791518714883,"qty":0.0002,"price":82382.0,"seq":842136},` +
		`{"product_id":"PF_XBTUSD","feed":"trade","uid":"d4d20435-6841-4f2d-8df9-0cd6a4198172","side":"buy","type":"fill","time":1791518714890,"qty":0.0001,"price":82383.0,"seq":842137}]}`
	require.NoError(t, ex.wsFuturesProcessTrades(wsFuturesFeedTradeSnapshot, []byte(snapshot)), "wsFuturesProcessTrades must not error for a snapshot")
	assert.Equal(t, []any{[]trade.Data{
		{Exchange: t.Name(), CurrencyPair: futuresTestPair, AssetType: asset.Futures, TID: "8fc9d2b3-f541-4e2b-8e0c-11559e0cd62b", Side: order.Sell, Price: 82382, Amount: 0.0002, Timestamp: time.UnixMilli(1791518714883)},
		{Exchange: t.Name(), CurrencyPair: futuresTestPair, AssetType: asset.Futures, TID: "d4d20435-6841-4f2d-8df9-0cd6a4198172", Side: order.Buy, Price: 82383, Amount: 0.0001, Timestamp: time.UnixMilli(1791518714890)},
	}}, relayed(ex), "wsFuturesProcessTrades should relay a snapshot's trades")
	single := `{"product_id":"PF_XBTUSD","feed":"trade","uid":"4fba15f2-e9e2-4811-8016-2c8b5d1e4c6e","side":"sell","type":"liquidation","time":1791518719257,"qty":0.0002,"price":82380.0,"seq":842138}`
	require.NoError(t, ex.wsFuturesProcessTrades(wsFuturesFeedTrade, []byte(single)), "wsFuturesProcessTrades must not error for a trade")
	assert.Equal(t, []any{[]trade.Data{
		{Exchange: t.Name(), CurrencyPair: futuresTestPair, AssetType: asset.Futures, TID: "4fba15f2-e9e2-4811-8016-2c8b5d1e4c6e", Side: order.Sell, Price: 82380, Amount: 0.0002, Timestamp: time.UnixMilli(1791518719257)},
	}}, relayed(ex), "wsFuturesProcessTrades should relay a trade")

	// The cases share ex, whose relayed payloads the statements after them check are empty
	for _, tc := range []struct {
		name, feed, msg string
		err             error
	}{
		{"unknown product", wsFuturesFeedTrade, `{"feed":"trade","product_id":"PF_MOONUSD","side":"buy"}`, currency.ErrPairNotFound},
		{"unknown side", wsFuturesFeedTradeSnapshot, `{"feed":"trade_snapshot","trades":[{"product_id":"PF_XBTUSD","side":"up"}]}`, order.ErrSideIsInvalid},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.ErrorIsf(t, ex.wsFuturesProcessTrades(tc.feed, []byte(tc.msg)), tc.err, "wsFuturesProcessTrades should reject a trade with an %s", tc.name)
		})
	}
	assert.Error(t, ex.wsFuturesProcessTrades(wsFuturesFeedTradeSnapshot, []byte(`{"feed":"trade_snapshot","trades":7}`)), "wsFuturesProcessTrades should reject a snapshot it cannot decode")
	assert.Error(t, ex.wsFuturesProcessTrades(wsFuturesFeedTrade, []byte(`{"feed":"trade","qty":"1"}`)), "wsFuturesProcessTrades should reject a trade it cannot decode")
	assert.Empty(t, relayed(ex), "wsFuturesProcessTrades should relay no trades from a message it rejects")

	ex.Features.Enabled.TradeFeed = false
	ex.Features.Enabled.SaveTradeData = false
	assert.NoError(t, ex.wsFuturesProcessTrades(wsFuturesFeedTrade, []byte(`{"feed":"trade","qty":"1"}`)), "wsFuturesProcessTrades should not decode trades with the trade feed and trade saving disabled")
}

func TestWebsocketFuturesProcessOpenOrders(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	placed, updated := time.UnixMilli(1612275024153), time.UnixMilli(1612275178153)
	snapshot := `{"feed":"open_orders_snapshot","account":"e258dba9-4dd4-4da5-bfef-75beb91c098e","orders":[{"instrument":"PF_XBTUSD","time":1612275024153,"last_update_time":1612275178153,"qty":10,"filled":4,"limit_price":34900,"stop_price":0,"type":"limit","order_id":"723ba95f-13b7-418b-8fcf-ab7ba6620555","cli_ord_id":"my-order","direction":0,"reduce_only":false}]}`
	require.NoError(t, ex.wsFuturesProcessOpenOrders(t.Context(), nil, wsFuturesFeedOpenOrdersSnapshot, []byte(snapshot)), "wsFuturesProcessOpenOrders must not error for a snapshot")
	assert.Equal(t, []any{&order.Detail{
		Exchange:        t.Name(),
		AssetType:       asset.Futures,
		OrderID:         "723ba95f-13b7-418b-8fcf-ab7ba6620555",
		ClientOrderID:   "my-order",
		Pair:            futuresTestPair,
		Side:            order.Buy,
		Type:            order.Limit,
		Status:          order.PartiallyFilled,
		Price:           34900,
		Amount:          10,
		ExecutedAmount:  4,
		RemainingAmount: 6,
		Date:            placed,
		LastUpdated:     updated,
	}}, relayed(ex), "wsFuturesProcessOpenOrders should relay a snapshot's orders, a partly filled one as such")

	filled := `{"feed":"open_orders","order":{"instrument":"PF_XBTUSD","time":1612275024153,"last_update_time":1612275178153,"qty":10,"filled":10,"limit_price":34900,"stop_price":0,"type":"limit","order_id":"723ba95f-13b7-418b-8fcf-ab7ba6620555","cli_ord_id":"my-order","direction":0,"reduce_only":false},"is_cancel":true,"reason":"full_fill"}`
	require.NoError(t, ex.wsFuturesProcessOpenOrders(t.Context(), nil, wsFuturesFeedOpenOrders, []byte(filled)), "wsFuturesProcessOpenOrders must not error for an update")
	assert.Equal(t, []any{&order.Detail{
		Exchange:       t.Name(),
		AssetType:      asset.Futures,
		OrderID:        "723ba95f-13b7-418b-8fcf-ab7ba6620555",
		ClientOrderID:  "my-order",
		Pair:           futuresTestPair,
		Side:           order.Buy,
		Type:           order.Limit,
		Status:         order.Filled,
		Price:          34900,
		Amount:         10,
		ExecutedAmount: 10,
		Date:           placed,
		LastUpdated:    updated,
	}}, relayed(ex), "wsFuturesProcessOpenOrders should relay an order removed as filled")

	cancelled := `{"feed":"open_orders","order_id":"660c6b23-8007-48c1-a7c9-4893f4572e8c","is_cancel":true,"reason":"cancelled_by_user"}`
	require.NoError(t, ex.wsFuturesProcessOpenOrders(t.Context(), nil, wsFuturesFeedOpenOrders, []byte(cancelled)), "wsFuturesProcessOpenOrders must not error for a cancellation")
	assert.Equal(t, []any{&order.Detail{Exchange: t.Name(), AssetType: asset.Futures, OrderID: "660c6b23-8007-48c1-a7c9-4893f4572e8c", Status: order.Cancelled}}, relayed(ex), "wsFuturesProcessOpenOrders should relay a cancelled order by its ID alone")

	rejected := `{"feed":"open_orders","order_id":"9f1b2c47-5e43-4d19-8f7a-2c3e8d6b1a05","is_cancel":true,"reason":"order_for_edit_not_found"}`
	require.NoError(t, ex.wsFuturesProcessOpenOrders(t.Context(), nil, wsFuturesFeedOpenOrders, []byte(rejected)), "wsFuturesProcessOpenOrders must not error for an edit's rejection")
	assert.Equal(t, []any{&order.Detail{Exchange: t.Name(), AssetType: asset.Futures, OrderID: "9f1b2c47-5e43-4d19-8f7a-2c3e8d6b1a05", Status: order.Rejected}}, relayed(ex), "wsFuturesProcessOpenOrders should relay an order it has no removal of as rejected when an edit of it is rejected")

	// Orders on a contract missing from the available pairs, such as an expired one, and of a type that cannot be decoded
	// come ahead of an order on a listed contract
	unrelayable := `{"feed":"open_orders_snapshot","account":"DemoUser","orders":[` + strings.Replace(futuresOpenOrder("unlisted", 5, 2), `"PF_XBTUSD"`, `"FF_XBTUSD_250926"`, 1) + `,` +
		strings.Replace(futuresOpenOrder("undecoded", 5, 0), `"type":"limit"`, `"type":"moon"`, 1) + `,` + futuresOpenOrder("listed", 10, 4) + `]}`
	err := ex.wsFuturesProcessOpenOrders(t.Context(), nil, wsFuturesFeedOpenOrdersSnapshot, []byte(unrelayable))
	assert.ErrorIs(t, err, currency.ErrPairNotFound, "wsFuturesProcessOpenOrders should return the error of an order on a contract missing from the available pairs")
	assert.ErrorIs(t, err, errUnknownOrderType, "wsFuturesProcessOpenOrders should return the error of an order of a type it cannot decode")
	assert.Equal(t, []any{&order.Detail{
		Exchange:        t.Name(),
		AssetType:       asset.Futures,
		OrderID:         "listed",
		Pair:            futuresTestPair,
		Side:            order.Buy,
		Type:            order.Limit,
		Status:          order.PartiallyFilled,
		Price:           20000,
		Amount:          10,
		ExecutedAmount:  4,
		RemainingAmount: 6,
		Date:            placed,
		LastUpdated:     updated,
	}}, relayed(ex), "wsFuturesProcessOpenOrders should relay a snapshot's order after ones it cannot relay")
	assert.Equal(t, 5.0, ex.futuresOrders.get("unlisted").quantity, "wsFuturesProcessOpenOrders should record an order it cannot relay")

	// The cases share ex, whose relayed payloads the statements after them check are empty
	for _, tc := range []struct {
		name, feed, msg string
		err             error
	}{
		{"snapshot instrument", wsFuturesFeedOpenOrdersSnapshot, `{"feed":"open_orders_snapshot","orders":[{"instrument":"PF_MOONUSD","type":"limit"}]}`, currency.ErrPairNotFound},
		{"update order type", wsFuturesFeedOpenOrders, `{"feed":"open_orders","order":{"instrument":"PF_XBTUSD","type":"moon"}}`, errUnknownOrderType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.ErrorIsf(t, ex.wsFuturesProcessOpenOrders(t.Context(), nil, tc.feed, []byte(tc.msg)), tc.err, "wsFuturesProcessOpenOrders should reject a %s it cannot convert", tc.name)
		})
	}
	assert.Error(t, ex.wsFuturesProcessOpenOrders(t.Context(), nil, wsFuturesFeedOpenOrdersSnapshot, []byte(`{"feed":"open_orders_snapshot","orders":7}`)), "wsFuturesProcessOpenOrders should reject a snapshot it cannot decode")
	assert.Error(t, ex.wsFuturesProcessOpenOrders(t.Context(), nil, wsFuturesFeedOpenOrders, []byte(`{"feed":"open_orders","order":7}`)), "wsFuturesProcessOpenOrders should reject an update it cannot decode")
	assert.Empty(t, relayed(ex), "wsFuturesProcessOpenOrders should relay no orders from a message it rejects")

	for _, tc := range []struct {
		name, feed string
		msg        []byte
		exp        string
	}{
		{"snapshot it cannot decode beside signing fields", wsFuturesFeedOpenOrdersSnapshot, []byte(`{"feed":"open_orders_snapshot",` + futuresTestSigningFields + `,"orders":7}`), "*kraken.WebsocketFuturesOpenOrdersSnapshot"},
		{"update it cannot decode beside signing fields", wsFuturesFeedOpenOrders, []byte(`{"feed":"open_orders",` + futuresTestSigningFields + `,"order":7}`), "*kraken.WebsocketFuturesOpenOrderUpdate"},
		{"snapshot with an order it cannot decode", wsFuturesFeedOpenOrdersSnapshot, undecodableFuturesFixture(t, wsFuturesFeedOpenOrdersSnapshot, "orders", "[0]", "qty"), "*kraken.WebsocketFuturesOpenOrdersSnapshot"},
		{"update with an order it cannot decode", wsFuturesFeedOpenOrders, undecodableFuturesFixture(t, wsFuturesFeedOpenOrders, "order", "qty"), "*kraken.WebsocketFuturesOpenOrderUpdate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := newTestExchange(t).wsFuturesProcessOpenOrders(t.Context(), nil, tc.feed, tc.msg)
			assert.ErrorIsf(t, err, errFuturesUndecodable, "wsFuturesProcessOpenOrders should reject a %s", tc.name)
			assert.EqualErrorf(t, err, errFuturesUndecodable.Error()+": "+tc.exp, "wsFuturesProcessOpenOrders should name only the type it decodes a %s into", tc.name)
			assertNoFuturesSigningFields(t, fmt.Sprint(err))
		})
	}

	t.Run("relay full", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		ex.Websocket.DataHandler = stream.NewRelay(1)
		require.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), "earlier payload"), "Send must not error")
		snapshot := `{"feed":"open_orders_snapshot","account":"DemoUser","orders":[` + futuresOpenOrder("first", 10, 0) + `,` + futuresOpenOrder("second", 10, 0) + `]}`
		var errs interface{ Unwrap() []error }
		require.ErrorAs(t, ex.wsFuturesProcessOpenOrders(t.Context(), nil, wsFuturesFeedOpenOrdersSnapshot, []byte(snapshot)), &errs, "wsFuturesProcessOpenOrders must return the relay's errors")
		assert.Len(t, errs.Unwrap(), 2, "wsFuturesProcessOpenOrders should try to relay each order of a snapshot")
		update := futuresOpenOrderMessage("third", 10, 0, "new_placed_order_by_user")
		assert.Error(t, ex.wsFuturesProcessOpenOrders(t.Context(), nil, wsFuturesFeedOpenOrders, []byte(update)), "wsFuturesProcessOpenOrders should return the error relaying an update")
		// An order store holds the amount of none of them, so a fill leaving nothing of one remaining after the tracker has
		// forgotten its quantity must give it no status
		for _, orderID := range []string{"first", "second", "third"} {
			assert.Falsef(t, ex.futuresOrders.get(orderID).quantitiesRelayed, "wsFuturesProcessOpenOrders should not take the quantities of order %s, which it could not relay, as relayed", orderID)
		}
	})
	t.Run("relay full for a removal that names the order alone", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		fillRelay(t, ex)
		removal := futuresRemovalMessage("third", "cancelled_by_user")
		assert.ErrorContains(t, ex.wsFuturesProcessOpenOrders(t.Context(), nil, wsFuturesFeedOpenOrders, []byte(removal)), "channel buffer is full", "wsFuturesProcessOpenOrders should return the error relaying a removal")
	})
}

func TestFuturesWebsocketOrderDetail(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	placed, updated := time.UnixMilli(1612275024153), time.UnixMilli(1612275178153)
	stop := &WebsocketFuturesOpenOrder{
		Instrument:     "PF_XBTUSD",
		Time:           types.Time(placed),
		LastUpdateTime: types.Time(updated),
		Quantity:       1000,
		Filled:         250,
		LimitPrice:     34900,
		StopPrice:      13789,
		Type:           "stop",
		OrderID:        "723ba95f-13b7-418b-8fcf-ab7ba6620555",
		ClientOrderID:  "my-stop",
		Direction:      1,
		ReduceOnly:     true,
	}
	d, err := ex.futuresWebsocketOrderDetail(stop, order.PartiallyFilled)
	require.NoError(t, err, "futuresWebsocketOrderDetail must not error")
	assert.Equal(t, &order.Detail{
		Exchange:        t.Name(),
		AssetType:       asset.Futures,
		OrderID:         "723ba95f-13b7-418b-8fcf-ab7ba6620555",
		ClientOrderID:   "my-stop",
		Pair:            futuresTestPair,
		Side:            order.Sell,
		Type:            order.StopLimit,
		Status:          order.PartiallyFilled,
		ReduceOnly:      true,
		Price:           34900,
		TriggerPrice:    13789,
		Amount:          1000,
		ExecutedAmount:  250,
		RemainingAmount: 750,
		Date:            placed,
		LastUpdated:     updated,
	}, d, "futuresWebsocketOrderDetail should convert a sell stop with a limit price to a stop limit order")
	for _, tc := range []struct {
		orderType             string
		limitPrice, stopPrice float64
		expType               order.Type
		expTIF                order.TimeInForce
	}{
		{"stop", 0, 0, order.Stop, order.UnknownTIF},
		{"stop", 0, 13789, order.Stop, order.UnknownTIF},
		{"stp", 34900, 13789, order.StopLimit, order.UnknownTIF},
		{"stop", 34900, 35000, order.StopLimit, order.UnknownTIF},
		{"stop", 0.6, 0.59, order.StopLimit, order.UnknownTIF},
		{"take_profit", 35000, 0, order.TakeProfit | order.Limit, order.UnknownTIF},
		{"take_profit", 34000, 35000, order.TakeProfit | order.Limit, order.UnknownTIF},
		{"take_profit", 0, 0, order.TakeProfit, order.UnknownTIF},
		{"take_profit", 0, 36000, order.TakeProfit, order.UnknownTIF},
		{"trailing_stop", 0, 0, order.TrailingStop, order.UnknownTIF},
		{"trailing_stop", 0, 3200.1, order.TrailingStop, order.UnknownTIF},
		{"limit", 34900, 0, order.Limit, order.UnknownTIF},
		{"post", 34900, 0, order.Limit, order.PostOnly},
	} {
		name := tc.orderType + " with a limit price of " + strconv.FormatFloat(tc.limitPrice, 'f', -1, 64)
		if tc.stopPrice != 0 {
			name += " and a trigger price of " + strconv.FormatFloat(tc.stopPrice, 'f', -1, 64)
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			d, err := ex.futuresWebsocketOrderDetail(&WebsocketFuturesOpenOrder{Instrument: "PF_XBTUSD", Type: tc.orderType, LimitPrice: tc.limitPrice, StopPrice: tc.stopPrice}, order.Open)
			require.NoErrorf(t, err, "futuresWebsocketOrderDetail must not error for a %s order", tc.orderType)
			assert.Equalf(t, tc.expType, d.Type, "futuresWebsocketOrderDetail should convert the type of a %s order with a limit price of %v and a trigger price of %v", tc.orderType, tc.limitPrice, tc.stopPrice)
			assert.Equalf(t, tc.expTIF, d.TimeInForce, "futuresWebsocketOrderDetail should convert the time in force of a %s order", tc.orderType)
			assert.Equalf(t, order.Buy, d.Side, "futuresWebsocketOrderDetail should convert a %s order in direction 0 to a buy", tc.orderType)
			assert.Equalf(t, tc.limitPrice, d.Price, "futuresWebsocketOrderDetail should give a %s order its limit price", tc.orderType)
			assert.Equalf(t, tc.stopPrice, d.TriggerPrice, "futuresWebsocketOrderDetail should give a %s order its trigger price", tc.orderType)
		})
	}
	for _, tc := range []struct {
		name, instrument string
		pair             currency.Pair
		direction        uint8
		side             order.Side
	}{
		{"a reduce-only buy of a linear contract", "PF_XBTUSD", futuresTestPair, 0, order.Buy},
		{"a reduce-only buy of an inverse contract", "PI_XBTUSD", piXBTUSDPair, 0, order.Buy},
		{"a reduce-only sell of an inverse contract", "PI_XBTUSD", piXBTUSDPair, 1, order.Sell},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, err := ex.futuresWebsocketOrderDetail(&WebsocketFuturesOpenOrder{Instrument: tc.instrument, Type: "limit", LimitPrice: 34900, Quantity: 10, Direction: tc.direction, ReduceOnly: true}, order.Open)
			require.NoErrorf(t, err, "futuresWebsocketOrderDetail must not error for %s", tc.name)
			assert.Equalf(t, tc.pair, d.Pair, "futuresWebsocketOrderDetail should convert the instrument of %s", tc.name)
			assert.Equalf(t, tc.side, d.Side, "futuresWebsocketOrderDetail should convert the direction of %s", tc.name)
			assert.Truef(t, d.ReduceOnly, "futuresWebsocketOrderDetail should keep %s reduce-only", tc.name)
		})
	}
	_, err = ex.futuresWebsocketOrderDetail(&WebsocketFuturesOpenOrder{Instrument: "PF_MOONUSD", Type: "limit"}, order.Open)
	assert.ErrorIs(t, err, currency.ErrPairNotFound, "futuresWebsocketOrderDetail should reject an unknown instrument")
	_, err = ex.futuresWebsocketOrderDetail(&WebsocketFuturesOpenOrder{Instrument: "PF_XBTUSD", Type: "moon"}, order.Open)
	assert.ErrorIs(t, err, errUnknownOrderType, "futuresWebsocketOrderDetail should reject an unknown order type")
	for _, tc := range remainingAmountCases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			d, err := ex.futuresWebsocketOrderDetail(&WebsocketFuturesOpenOrder{Instrument: "PF_XBTUSD", Type: "limit", LimitPrice: 34900, Quantity: tc.quantity, Filled: tc.filled}, order.PartiallyFilled)
			require.NoErrorf(t, err, "futuresWebsocketOrderDetail must not error for %s", tc.name)
			assert.Equalf(t, tc.quantity, d.Amount, "futuresWebsocketOrderDetail should report exactly what was ordered with %s", tc.name)
			assert.Equalf(t, tc.filled, d.ExecutedAmount, "futuresWebsocketOrderDetail should report exactly what filled with %s", tc.name)
			assert.Equalf(t, tc.expected, d.RemainingAmount, "futuresWebsocketOrderDetail should report exactly what remains with %s", tc.name)
		})
	}
}

func TestWebsocketFuturesProcessFills(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	seedTestAssetNames(ex)
	ex.Features.Enabled.FillsFeed = false
	fillTime := time.UnixMilli(1600256966528)
	msg := []byte(`{"feed":"fills","account":"DemoUser","fills":[{"instrument":"PF_XBTUSD","time":1600256966528,"price":10935.5,"seq":38,"buy":false,"qty":2500.0,"remaining_order_qty":0.0,"order_id":"3696d19b-3226-46bd-993d-a9a7aacc8fbc","cli_ord_id":"my-stop","fill_id":"c14ee7cb-ad6b-4f25-b0c0-7e0b4e7a4e3b","fill_type":"taker","fee_paid":0.000456,"fee_currency":"BTC","taker_order_type":"stop","order_type":"stop"}]}`)
	// Without an open_orders snapshot, the fill could follow fills of the order it never saw, so it gives the trade
	expDetail := &order.Detail{
		Exchange:      t.Name(),
		AssetType:     asset.Futures,
		OrderID:       "3696d19b-3226-46bd-993d-a9a7aacc8fbc",
		ClientOrderID: "my-stop",
		Pair:          futuresTestPair,
		Side:          order.Sell,
		Type:          order.Stop,
		LastUpdated:   fillTime,
		Trades: []order.TradeHistory{{
			TID:       "c14ee7cb-ad6b-4f25-b0c0-7e0b4e7a4e3b",
			Price:     10935.5,
			Amount:    2500,
			Fee:       0.000456,
			FeeAsset:  "XBT",
			Exchange:  t.Name(),
			Type:      order.Stop,
			Side:      order.Sell,
			Timestamp: fillTime,
		}},
	}
	require.NoError(t, ex.wsFuturesProcessFills(t.Context(), nil, wsFuturesFeedFills, msg), "wsFuturesProcessFills must not error with the fills feed disabled")
	assert.Equal(t, []any{expDetail}, relayed(ex), "wsFuturesProcessFills should relay a fill as its order's trade alone with the fills feed disabled")

	ex.Features.Enabled.FillsFeed = true
	ex.Websocket.Fills.Setup(true, ex.Websocket.DataHandler)
	require.NoError(t, ex.wsFuturesProcessFills(t.Context(), nil, wsFuturesFeedFills, msg), "wsFuturesProcessFills must not error with the fills feed enabled")
	expFill := []fill.Data{{
		ID:            "c14ee7cb-ad6b-4f25-b0c0-7e0b4e7a4e3b",
		Timestamp:     fillTime,
		Exchange:      t.Name(),
		AssetType:     asset.Futures,
		CurrencyPair:  futuresTestPair,
		Side:          order.Sell,
		OrderID:       "3696d19b-3226-46bd-993d-a9a7aacc8fbc",
		ClientOrderID: "my-stop",
		TradeID:       "c14ee7cb-ad6b-4f25-b0c0-7e0b4e7a4e3b",
		Price:         10935.5,
		Amount:        2500,
	}}
	assert.Equal(t, []any{expDetail, expFill}, relayed(ex), "wsFuturesProcessFills should relay a fill as a fill too with the fills feed enabled")

	// The cases share ex, whose relayed payloads the statements after them check are empty
	for _, tc := range []struct {
		name, msg string
		err       error
	}{
		{"instrument", `{"feed":"fills","fills":[{"instrument":"PF_MOONUSD","order_type":"lmt"}]}`, currency.ErrPairNotFound},
		{"order type", `{"feed":"fills","fills":[{"instrument":"PF_XBTUSD","order_type":"moon"}]}`, errUnknownOrderType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			assert.ErrorIsf(t, ex.wsFuturesProcessFills(t.Context(), nil, wsFuturesFeedFills, []byte(tc.msg)), tc.err, "wsFuturesProcessFills should reject a fill by its %s", tc.name)
		})
	}
	assert.Error(t, ex.wsFuturesProcessFills(t.Context(), nil, wsFuturesFeedFills, []byte(`{"feed":"fills","fills":7}`)), "wsFuturesProcessFills should reject fills it cannot decode")
	assert.Empty(t, relayed(ex), "wsFuturesProcessFills should relay nothing from a message it rejects")

	undecodableSnapshot := undecodableFuturesFixture(t, wsFuturesFeedFillsSnapshot, "fills", "[0]", "price")
	undecodableUpdate, err := jsonparser.Set(slices.Clone(undecodableSnapshot), []byte(`"`+wsFuturesFeedFills+`"`), "feed")
	require.NoError(t, err, "jsonparser.Set must not error")
	for _, tc := range []struct {
		name, feed string
		msg        []byte
	}{
		{"fills it cannot decode beside signing fields", wsFuturesFeedFills, []byte(`{"feed":"fills",` + futuresTestSigningFields + `,"fills":7}`)},
		{"fills_snapshot it cannot decode beside signing fields", wsFuturesFeedFillsSnapshot, []byte(`{"feed":"fills_snapshot",` + futuresTestSigningFields + `,"fills":7}`)},
		{"fills with a fill it cannot decode", wsFuturesFeedFills, undecodableUpdate},
		{"fills_snapshot with a fill it cannot decode", wsFuturesFeedFillsSnapshot, undecodableSnapshot},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := newTestExchange(t).wsFuturesProcessFills(t.Context(), nil, tc.feed, tc.msg)
			assert.ErrorIsf(t, err, errFuturesUndecodable, "wsFuturesProcessFills should reject %s", tc.name)
			assert.EqualErrorf(t, err, errFuturesUndecodable.Error()+": *kraken.WebsocketFuturesFills", "wsFuturesProcessFills should name only the type it decodes %s into", tc.name)
			assertNoFuturesSigningFields(t, fmt.Sprint(err))
		})
	}

	t.Run("fills it cannot relay first", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		seedTestAssetNames(ex)
		ex.Features.Enabled.FillsFeed = true
		ex.Websocket.Fills.Setup(true, ex.Websocket.DataHandler)
		// A snapshot lists the oldest fills first, which can be on a contract missing from the available pairs, such as an
		// expired one
		snapshot := `{"feed":"fills_snapshot","account":"DemoUser","fills":[` + futuresFill("unlisted", "f-1", "FF_XBTUSD_250926", 2, 3, 20000, 0.25, "USD") + `,` +
			strings.Replace(futuresFill("undecoded", "f-2", "PF_XBTUSD", 1, 0, 20000, 0.25, "USD"), `"order_type":"lmt"`, `"order_type":"moon"`, 1) + `,` +
			futuresFill("listed", "f-3", "PF_XBTUSD", 4, 6, 20000, 0.5, "USD") + `]}`
		err := ex.wsFuturesProcessFills(t.Context(), nil, wsFuturesFeedFillsSnapshot, []byte(snapshot))
		assert.ErrorIs(t, err, currency.ErrPairNotFound, "wsFuturesProcessFills should return the error of a fill on a contract missing from the available pairs")
		assert.ErrorIs(t, err, errUnknownOrderType, "wsFuturesProcessFills should return the error of a fill of an order type it cannot decode")
		fillTime := time.UnixMilli(1600256966528)
		exp := []any{
			&order.Detail{
				Exchange:    ex.Name,
				AssetType:   asset.Futures,
				OrderID:     "listed",
				Pair:        futuresTestPair,
				Side:        order.Buy,
				Type:        order.Limit,
				LastUpdated: fillTime,
				Trades:      []order.TradeHistory{{TID: "f-3", Price: 20000, Amount: 4, Fee: 0.5, FeeAsset: "USD", Exchange: ex.Name, Type: order.Limit, Side: order.Buy, Timestamp: fillTime}},
			},
			[]fill.Data{{ID: "f-3", Timestamp: fillTime, Exchange: ex.Name, AssetType: asset.Futures, CurrencyPair: futuresTestPair, Side: order.Buy, OrderID: "listed", TradeID: "f-3", Price: 20000, Amount: 4}},
		}
		assert.Equal(t, exp, relayed(ex), "wsFuturesProcessFills should relay a fill after ones it cannot relay, as its order's trade and as a fill")
		assert.Equal(t, 4.0, ex.futuresOrders.get("listed").fillQuantity, "wsFuturesProcessFills should count a fill after ones it cannot relay towards its order's executed quantity")
		assert.Equal(t, 2.0, ex.futuresOrders.get("unlisted").fillQuantity, "wsFuturesProcessFills should count a fill it cannot relay towards its order's executed quantity")
	})

	t.Run("relay full", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		seedTestAssetNames(ex)
		ex.Websocket.DataHandler = stream.NewRelay(1)
		require.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), "earlier payload"), "Send must not error")
		ex.Features.Enabled.FillsFeed = true
		ex.Websocket.Fills.Setup(true, ex.Websocket.DataHandler)
		msg := `{"feed":"fills","account":"DemoUser","fills":[` + futuresFill("first", "f-1", "PF_XBTUSD", 4, 6, 20000, 0.25, "USD") + `,` +
			futuresFill("second", "f-2", "PF_XBTUSD", 6, 0, 20000, 0.25, "USD") + `]}`
		var errs interface{ Unwrap() []error }
		require.ErrorAs(t, ex.wsFuturesProcessFills(t.Context(), nil, wsFuturesFeedFills, []byte(msg)), &errs, "wsFuturesProcessFills must return the relay's errors")
		assert.Len(t, errs.Unwrap(), 3, "wsFuturesProcessFills should try to relay each fill as its order's trade, and the fills to the fills feed")
		assert.Equal(t, 6.0, ex.futuresOrders.get("second").fillQuantity, "wsFuturesProcessFills should count a fill after one it could not relay towards its order's executed quantity")
	})

	t.Run("snapshot holding fills from before the exchange was set up", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		seedTestAssetNames(ex)
		ex.Features.Enabled.FillsFeed = true
		ex.Websocket.Fills.Setup(true, ex.Websocket.DataHandler)
		openOrders := `{"feed":"open_orders_snapshot","account":"DemoUser","orders":[` + futuresOpenOrder("open", 10, 4) + `]}`
		require.NoError(t, ex.wsFuturesProcessOpenOrders(t.Context(), nil, wsFuturesFeedOpenOrdersSnapshot, []byte(openOrders)), "wsFuturesProcessOpenOrders must not error")
		relayed(ex)
		// Placed since, and filled before the feeds were subscribed
		since := strconv.FormatInt(ex.futuresOrders.setUp.Add(time.Second).UnixMilli(), 10)
		placedSince := strings.Replace(futuresFill("placed since", "f-4", "PF_XBTUSD", 3, 0, 20000, 0.25, "USD"), "1600256966528", since, 1)
		snapshot := `{"feed":"fills_snapshot","account":"DemoUser","fills":[` + futuresFill("filled", "f-1", "PF_XBTUSD", 2, 0, 20000, 0.25, "USD") + `,` +
			futuresFill("cancelled", "f-2", "PF_XBTUSD", 1, 3, 20000, 0.25, "USD") + `,` + futuresFill("open", "f-3", "PF_XBTUSD", 4, 6, 20000, 0.25, "USD") + `,` + placedSince + `]}`
		require.NoError(t, ex.wsFuturesProcessFills(t.Context(), nil, wsFuturesFeedFillsSnapshot, []byte(snapshot)), "wsFuturesProcessFills must not error")
		var orderIDs, fillIDs []string
		for _, payload := range relayed(ex) {
			switch p := payload.(type) {
			case *order.Detail:
				orderIDs = append(orderIDs, p.OrderID)
			case []fill.Data:
				for i := range p {
					fillIDs = append(fillIDs, p[i].ID)
				}
			}
		}
		assert.Equal(t, []string{"open", "placed since"}, orderIDs, "wsFuturesProcessFills should relay no update of an order that finished before the exchange was set up")
		assert.Equal(t, []string{"f-1", "f-2", "f-3", "f-4"}, fillIDs, "wsFuturesProcessFills should relay every fill as a fill")
		assert.Zero(t, ex.futuresOrders.get("filled"), "wsFuturesProcessFills should not track an order that finished before the exchange was set up")
		unlisted := futuresFillMessage(wsFuturesFeedFillsSnapshot, "expired", "f-5", "FI_XBTUSD_200828", 1, 0, 20000, 0.25, "USD")
		assert.ErrorIs(t, ex.wsFuturesProcessFills(t.Context(), nil, wsFuturesFeedFillsSnapshot, []byte(unlisted)), currency.ErrPairNotFound, "wsFuturesProcessFills should return the error of such an order's fill on a contract missing from the available pairs")
		ex.Features.Enabled.FillsFeed = false
		alone := futuresFillMessage(wsFuturesFeedFillsSnapshot, "filled", "f-1", "PF_XBTUSD", 2, 0, 20000, 0.25, "USD")
		require.NoError(t, ex.wsFuturesProcessFills(t.Context(), nil, wsFuturesFeedFillsSnapshot, []byte(alone)), "wsFuturesProcessFills must not error for a snapshot of one fill")
		assert.Empty(t, relayed(ex), "wsFuturesProcessFills should relay nothing of a snapshot of such an order's fill alone while the fills feed is off")
	})

	t.Run("contract listed after a fill", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		seedTestAssetNames(ex)
		ex.Features.Enabled.FillsFeed = false
		listedLater := currency.NewPairWithDelimiter("PF", "GCTUSD", currency.UnderscoreDelimiter)
		snapshot := `{"feed":"open_orders_snapshot","account":"DemoUser","orders":[` + strings.Replace(futuresOpenOrder("o-1", 5, 0), `"PF_XBTUSD"`, `"PF_GCTUSD"`, 1) + `]}`
		assert.ErrorIs(t, ex.wsFuturesProcessOpenOrders(t.Context(), nil, wsFuturesFeedOpenOrdersSnapshot, []byte(snapshot)), currency.ErrPairNotFound, "wsFuturesProcessOpenOrders should return the error of an order on a contract missing from the available pairs")
		earlier := futuresFillMessage(wsFuturesFeedFills, "o-1", "f-1", "PF_GCTUSD", 2, 3, 100, 0.25, "USD")
		assert.ErrorIs(t, ex.wsFuturesProcessFills(t.Context(), nil, wsFuturesFeedFills, []byte(earlier)), currency.ErrPairNotFound, "wsFuturesProcessFills should return the error of a fill on a contract missing from the available pairs")
		assert.Empty(t, relayed(ex), "nothing should be relayed for a contract missing from the available pairs")
		pairs, err := ex.CurrencyPairs.GetPairs(asset.Futures, false)
		require.NoError(t, err, "GetPairs must not error")
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Futures, append(pairs, listedLater), false), "StorePairs must not error")
		later := futuresFillMessage(wsFuturesFeedFills, "o-1", "f-2", "PF_GCTUSD", 3, 0, 200, 0.5, "USD")
		require.NoError(t, ex.wsFuturesProcessFills(t.Context(), nil, wsFuturesFeedFills, []byte(later)), "wsFuturesProcessFills must not error once the contract is listed")
		fillTime := time.UnixMilli(1600256966528)
		exp := &order.Detail{
			Exchange:       ex.Name,
			AssetType:      asset.Futures,
			OrderID:        "o-1",
			Pair:           listedLater,
			Side:           order.Buy,
			Type:           order.Limit,
			Status:         order.Filled,
			Amount:         5,
			ExecutedAmount: 5,
			LastUpdated:    fillTime,
			Trades:         []order.TradeHistory{{TID: "f-2", Price: 200, Amount: 3, Fee: 0.5, FeeAsset: "USD", Exchange: ex.Name, Type: order.Limit, Side: order.Buy, Timestamp: fillTime}},
		}
		assert.Equal(t, []any{exp}, relayed(ex), "wsFuturesProcessFills should relay the order filled once its contract is listed")
		assert.Equal(t, 5.0, ex.futuresOrders.get("o-1").fillQuantity, "wsFuturesProcessFills should count the fill it could not relay before its contract was listed towards its order's executed quantity")
	})

	t.Run("order type it cannot decode before a later fill", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		seedTestAssetNames(ex)
		ex.Features.Enabled.FillsFeed = false
		snapshot := `{"feed":"open_orders_snapshot","account":"DemoUser","orders":[` + futuresOpenOrder("o-1", 5, 0) + `]}`
		require.NoError(t, ex.wsFuturesProcessOpenOrders(t.Context(), nil, wsFuturesFeedOpenOrdersSnapshot, []byte(snapshot)), "wsFuturesProcessOpenOrders must not error")
		relayed(ex)
		earlier := strings.Replace(futuresFillMessage(wsFuturesFeedFills, "o-1", "f-1", "PF_XBTUSD", 2, 3, 100, 0.25, "USD"), `"order_type":"lmt"`, `"order_type":"moon"`, 1)
		assert.ErrorIs(t, ex.wsFuturesProcessFills(t.Context(), nil, wsFuturesFeedFills, []byte(earlier)), errUnknownOrderType, "wsFuturesProcessFills should return the error of a fill of an order type it cannot decode")
		assert.Empty(t, relayed(ex), "nothing should be relayed for a fill of an order type it cannot decode")
		later := futuresFillMessage(wsFuturesFeedFills, "o-1", "f-2", "PF_XBTUSD", 3, 0, 200, 0.5, "USD")
		require.NoError(t, ex.wsFuturesProcessFills(t.Context(), nil, wsFuturesFeedFills, []byte(later)), "wsFuturesProcessFills must not error for a fill it can decode")
		fillTime := time.UnixMilli(1600256966528)
		exp := &order.Detail{
			Exchange:       ex.Name,
			AssetType:      asset.Futures,
			OrderID:        "o-1",
			Pair:           futuresTestPair,
			Side:           order.Buy,
			Type:           order.Limit,
			Status:         order.Filled,
			Amount:         5,
			ExecutedAmount: 5,
			LastUpdated:    fillTime,
			Trades:         []order.TradeHistory{{TID: "f-2", Price: 200, Amount: 3, Fee: 0.5, FeeAsset: "USD", Exchange: ex.Name, Type: order.Limit, Side: order.Buy, Timestamp: fillTime}},
		}
		assert.Equal(t, []any{exp}, relayed(ex), "wsFuturesProcessFills should relay the order filled with a fill it can decode")
		assert.Equal(t, 5.0, ex.futuresOrders.get("o-1").fillQuantity, "wsFuturesProcessFills should count the fill of an order type it could not decode towards its order's executed quantity")
	})
}

func TestWebsocketFuturesProcessBalances(t *testing.T) {
	t.Parallel()
	ex := newTestExchange(t)
	useTestCredentials(ex)
	reportSeparateFlexWallet(ex)
	msg := `{"feed":"balances","account":"7a641082-55c7-4411-a85f-930ec2e09617","holding":{"usd":5000.0},"futures":{},` +
		`"flex_futures":{"currencies":{"USD":{"quantity":5000.0,"available":4000.0},"XBT":{"quantity":0.5,"available":-0.1},"ETH":{"quantity":2.0,"available":2.5}}},"timestamp":1640995200000,"seq":84}`
	ctx := &accountReadContext{Context: t.Context(), read: func() {
		_, err := ex.Accounts.SubAccounts(ex.GetDefaultCredentials(), asset.Futures)
		assert.ErrorIs(t, err, accounts.ErrNoSubAccounts, "a read of the account should show no balance of a message before the others")
	}}
	require.NoError(t, ex.wsFuturesProcessBalances(ctx, wsFuturesFeedBalances, []byte(msg)), "wsFuturesProcessBalances must not error")
	got := relayed(ex)
	require.Len(t, got, 2, "wsFuturesProcessBalances must relay the wallets and the message")
	assert.Equal(t, accounts.SubAccounts{
		{ID: "cash", AssetType: asset.Futures, Balances: accounts.CurrencyBalances{currency.USD: {Currency: currency.USD, Total: 5000, Free: 5000}}},
		{ID: "flex", AssetType: asset.Futures, Balances: accounts.CurrencyBalances{
			// Margin in use holds the rest of a currency, and unrealised profit cannot free more than the currency held
			currency.USD: {Currency: currency.USD, Total: 5000, Hold: 1000, Free: 4000},
			currency.XBT: {Currency: currency.XBT, Total: 0.5, Hold: 0.5},
			currency.ETH: {Currency: currency.ETH, Total: 2, Free: 2},
		}},
	}, futuresTestSubAccounts(t, got[0]), "wsFuturesProcessBalances should relay the cash and multi-collateral wallets")
	b, ok := got[1].(*WebsocketFuturesBalances)
	require.True(t, ok, "wsFuturesProcessBalances must relay the message")
	assert.Equal(t, uint64(84), b.Sequence, "wsFuturesProcessBalances should relay the message as sent")
	stored, err := ex.Accounts.GetBalance("flex", ex.GetDefaultCredentials(), asset.Futures, currency.XBT)
	require.NoError(t, err, "GetBalance must not error")
	stored.UpdatedAt = time.Time{}
	assert.Equal(t, accounts.Balance{Currency: currency.XBT, Total: 0.5, Hold: 0.5}, stored, "wsFuturesProcessBalances should store the wallets' balances")

	require.NoError(t, ex.wsFuturesProcessBalances(t.Context(), wsFuturesFeedBalances, fixtureLines(t, "testdata/wsFutures.jsonl")[16]), "wsFuturesProcessBalances must not error for a margin account update")
	got = relayed(ex)
	require.Len(t, got, 1, "wsFuturesProcessBalances must relay a margin account update as the message alone")
	assert.IsType(t, &WebsocketFuturesBalances{}, got[0], "wsFuturesProcessBalances should relay a margin account update as the message")
	assert.Error(t, ex.wsFuturesProcessBalances(t.Context(), wsFuturesFeedBalances, []byte(`{"feed":"balances","holding":7}`)), "wsFuturesProcessBalances should reject balances it cannot decode")
	for _, tc := range []struct {
		name, feed string
		msg        []byte
	}{
		{"balances with a holding of another type beside signing fields", wsFuturesFeedBalances, []byte(`{"feed":"balances",` + futuresTestSigningFields + `,"holding":7}`)},
		{"balances with a timestamp its decoder rejects beside signing fields", wsFuturesFeedBalances, []byte(`{"feed":"balances",` + futuresTestSigningFields + `,"timestamp":"sc-test"}`)},
		{"balances_snapshot with a holding of another type beside signing fields", wsFuturesFeedBalancesSnapshot, []byte(`{"feed":"balances_snapshot",` + futuresTestSigningFields + `,"holding":7}`)},
		{"balances with a holding it cannot decode", wsFuturesFeedBalances, undecodableFuturesFixture(t, wsFuturesFeedBalances, "holding", "USD")},
		{"balances_snapshot with a holding it cannot decode", wsFuturesFeedBalancesSnapshot, undecodableFuturesFixture(t, wsFuturesFeedBalancesSnapshot, "holding", "USDT")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := newTestExchange(t).wsFuturesProcessBalances(t.Context(), tc.feed, tc.msg)
			assert.ErrorIsf(t, err, errFuturesUndecodable, "wsFuturesProcessBalances should reject %s", tc.name)
			assert.EqualErrorf(t, err, errFuturesUndecodable.Error()+": *kraken.WebsocketFuturesBalances", "wsFuturesProcessBalances should name only the type it decodes %s into", tc.name)
			assertNoFuturesSigningFields(t, fmt.Sprint(err))
		})
	}

	noCreds := newTestExchange(t)
	noCreds.SkipAuthCheck = false
	sharedtestvalues.SetTestCredentials(noCreds, &accounts.Credentials{})
	assert.ErrorIs(t, noCreds.wsFuturesProcessBalances(t.Context(), wsFuturesFeedBalances, []byte(`{"feed":"balances","holding":{"usd":1}}`)), exchange.ErrCredentialsAreEmpty, "wsFuturesProcessBalances should return the error storing the balances")
	assert.Empty(t, relayed(noCreds), "wsFuturesProcessBalances should relay nothing of balances it could not store")

	ex.Websocket.DataHandler = stream.NewRelay(1)
	require.NoError(t, ex.Websocket.DataHandler.Send(t.Context(), struct{}{}), "DataHandler must accept the saturation payload")
	err = ex.wsFuturesProcessBalances(t.Context(), wsFuturesFeedBalances, []byte(`{"feed":"balances","holding":{"usd":2}}`))
	assert.ErrorContains(t, err, "channel buffer is full: failed to relay <accounts.SubAccounts>", "wsFuturesProcessBalances should return the error relaying the wallets")
	t.Run("relay full for a margin account update", func(t *testing.T) {
		t.Parallel()
		full := newTestExchange(t)
		useTestCredentials(full)
		fillRelay(t, full)
		err := full.wsFuturesProcessBalances(t.Context(), wsFuturesFeedBalances, fixtureLines(t, "testdata/wsFutures.jsonl")[16])
		assert.ErrorContains(t, err, "channel buffer is full", "wsFuturesProcessBalances should return the error relaying the message")
	})

	t.Run("holds of amounts to ten and seventeen decimal places", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		useTestCredentials(ex)
		reportSeparateFlexWallet(ex)
		setFuturesMarginCurrencies(ex, map[string]currency.Code{"fi_xbtusd": currency.NewCode("xbt")})
		msg := `{"feed":"balances","account":"DemoUser","flex_futures":{"currencies":{"USD":{"quantity":0.3,"available":0.1},` +
			`"XBT":{"quantity":0.3000000003,"available":0.1000000001},"ETH":{"quantity":0.5,"available":0.49999966035931903}}},"futures":{` +
			`"F-XBT:USD":{"name":"F-XBT:USD","pair":"XBT/USD","unit":"XBT","balance":0.3000000003,"available":0.1000000001}},"timestamp":1640995200000,"seq":85}`
		require.NoError(t, ex.wsFuturesProcessBalances(t.Context(), wsFuturesFeedBalances, []byte(msg)), "wsFuturesProcessBalances must not error")
		got := relayed(ex)
		require.NotEmpty(t, got, "wsFuturesProcessBalances must relay the wallets")
		wallets := futuresWalletBalances(futuresTestSubAccounts(t, got[0]))
		assert.Equal(t, 0.2, wallets["flex"][currency.USD].Hold, "wsFuturesProcessBalances should hold exactly what is unavailable of a multi-collateral currency")
		assert.Equal(t, 0.2000000002, wallets["flex"][currency.XBT].Hold, "wsFuturesProcessBalances should hold exactly what is unavailable of a currency to ten decimal places")
		assert.Equal(t, 0.00000033964068097, wallets["flex"][currency.ETH].Hold, "wsFuturesProcessBalances should hold exactly what is unavailable of a currency to seventeen decimal places")
		assert.Equal(t, 0.2000000002, wallets["fi_xbtusd"][currency.XBT].Hold, "wsFuturesProcessBalances should hold exactly what is unavailable of a margin account's balance")
	})

	t.Run("balances snapshots", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		useTestCredentials(ex)
		require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{
			{ID: "cash", AssetType: asset.Futures, Balances: accounts.CurrencyBalances{currency.USD: {Total: 1, Free: 1}, currency.EUR: {Total: 2, Free: 2}}},
			{ID: "flex", AssetType: asset.Futures, Balances: accounts.CurrencyBalances{currency.USD: {Total: 3, Free: 3}}},
			{ID: "fi_xbtusd", AssetType: asset.Futures, Balances: accounts.CurrencyBalances{currency.XBT: {Total: 1, Free: 1}, currency.XRP: {Total: 9, Free: 9}}},
		}, true), "Save must not error")
		setFuturesMarginCurrencies(ex, map[string]currency.Code{"fi_xbtusd": currency.NewCode("xbt"), "fi_etheur": currency.ETH})
		stored := func(id string) accounts.CurrencyBalances {
			subAccts, err := ex.Accounts.SubAccounts(ex.GetDefaultCredentials(), asset.Futures)
			require.NoError(t, err, "SubAccounts must not error")
			for _, s := range subAccts {
				if s.ID == id {
					for c, b := range s.Balances {
						b.UpdatedAt = time.Time{}
						s.Balances[c] = b
					}
					return s.Balances
				}
			}
			return nil
		}

		snapshot := `{"feed":"balances_snapshot","account":"DemoUser","holding":{"usd":100},"flex_futures":{"currencies":{}},"futures":{` +
			`"F-XBT:USD":{"name":"F-XBT:USD","pair":"XBT/USD","unit":"XBT","balance":0.5,"available":0.25},` +
			`"F-ETH:EUR":{"name":"F-ETH:EUR","pair":"ETH/EUR","unit":"EUR","balance":7,"available":7}},"timestamp":1640995200000,"seq":1}`
		require.NoError(t, ex.wsFuturesHandleData(t.Context(), nil, []byte(snapshot)), "wsFuturesHandleData must not error for a balances snapshot")
		relayed(ex)
		assert.Equal(t, accounts.CurrencyBalances{currency.USD: {Currency: currency.USD, Total: 100, Free: 100}}, stored("cash"), "a snapshot should store its cash wallet whole, removing a currency it no longer lists")
		assert.Empty(t, stored("flex"), "a snapshot carrying an empty multi-collateral wallet should empty it")
		assert.Equal(t, accounts.CurrencyBalances{
			currency.XBT: {Currency: currency.XBT, Total: 0.5, Hold: 0.25, Free: 0.25},
			currency.XRP: {Currency: currency.XRP, Total: 9, Free: 9},
		}, stored("fi_xbtusd"), "a snapshot should store a margin account under its REST name, keeping the currencies it does not report")
		assert.Nil(t, stored("fi_etheur"), "a margin account whose currency differs from the REST account's should be left to REST")

		update := `{"feed":"balances","account":"DemoUser","flex_futures":{"currencies":{"XBT":{"quantity":0.1,"available":0.1}}},"timestamp":1640995200001,"seq":2}`
		require.NoError(t, ex.wsFuturesHandleData(t.Context(), nil, []byte(update)), "wsFuturesHandleData must not error for a balances update")
		relayed(ex)
		assert.Equal(t, accounts.CurrencyBalances{currency.USD: {Currency: currency.USD, Total: 100, Free: 100}}, stored("cash"), "an update leaving the cash wallet out should keep it")
		assert.Equal(t, accounts.CurrencyBalances{currency.XBT: {Currency: currency.XBT, Total: 0.1, Free: 0.1}}, stored("flex"), "an update should store the balances it holds")

		require.NoError(t, ex.wsFuturesHandleData(t.Context(), nil, []byte(`{"feed":"balances_snapshot","account":"DemoUser","holding":{"usd":100},"timestamp":1640995200002,"seq":3}`)), "wsFuturesHandleData must not error for a balances snapshot")
		relayed(ex)
		assert.Equal(t, accounts.CurrencyBalances{currency.XBT: {Currency: currency.XBT, Total: 0.1, Free: 0.1}}, stored("flex"), "a snapshot leaving a wallet out should keep it")

		require.NoError(t, ex.wsFuturesHandleData(t.Context(), nil, []byte(`{"feed":"balances_snapshot","account":"DemoUser","holding":{},"timestamp":1640995200003,"seq":4}`)), "wsFuturesHandleData must not error for a balances snapshot")
		relayed(ex)
		assert.Empty(t, stored("cash"), "a snapshot carrying an empty cash wallet should empty it")
	})

	t.Run("snapshot of four wallets, two of them all in use, then an update emptying them", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		useTestCredentials(ex)
		setFuturesMarginCurrencies(ex, map[string]currency.Code{"fi_xbtusd": currency.NewCode("xbt"), "fi_ethusd": currency.ETH})
		msg := `{"feed":"balances_snapshot","account":"DemoUser","holding":{"usd":24},"flex_futures":{"currencies":{"USDT":{"quantity":5,"available":0}}},"futures":{` +
			`"F-XBT:USD":{"name":"F-XBT:USD","pair":"XBT/USD","unit":"XBT","balance":0.5,"available":0.25},` +
			`"F-ETH:USD":{"name":"F-ETH:USD","pair":"ETH/USD","unit":"ETH","balance":3,"available":0}},"timestamp":1640995200000,"seq":1}`
		require.NoError(t, ex.wsFuturesHandleData(t.Context(), nil, []byte(msg)), "wsFuturesHandleData must not error")
		exp := map[string]accounts.CurrencyBalances{
			"cash":      {currency.USD: {Currency: currency.USD, Total: 24, Free: 24}},
			"flex":      {currency.USDT: {Currency: currency.USDT, Total: 5, Hold: 5}},
			"fi_xbtusd": {currency.XBT: {Currency: currency.XBT, Total: 0.5, Hold: 0.25, Free: 0.25}},
			"fi_ethusd": {currency.ETH: {Currency: currency.ETH, Total: 3, Hold: 3}},
		}
		got := relayed(ex)
		require.NotEmpty(t, got, "wsFuturesHandleData must relay the wallets")
		assert.Equal(t, exp, futuresWalletBalances(futuresTestSubAccounts(t, got[0])), "a snapshot should relay every wallet")
		assert.Equal(t, exp, storedFuturesWallets(t, ex), "a snapshot should store every wallet")

		emptied := `{"feed":"balances","account":"DemoUser","holding":{"usd":0},"flex_futures":{"currencies":{"USDT":{"quantity":0,"available":0}}},"futures":{` +
			`"F-XBT:USD":{"name":"F-XBT:USD","pair":"XBT/USD","unit":"XBT","balance":0,"available":0},` +
			`"F-ETH:USD":{"name":"F-ETH:USD","pair":"ETH/USD","unit":"ETH","balance":0,"available":0}},"timestamp":1640995200001,"seq":2}`
		require.NoError(t, ex.wsFuturesHandleData(t.Context(), nil, []byte(emptied)), "wsFuturesHandleData must not error for the update")
		for _, balances := range exp {
			for code := range balances {
				balances[code] = accounts.Balance{Currency: code}
			}
		}
		got = relayed(ex)
		require.NotEmpty(t, got, "wsFuturesHandleData must relay the update")
		assert.Equal(t, exp, futuresWalletBalances(futuresTestSubAccounts(t, got[0])), "an update should relay the balances it empties")
		assert.Equal(t, exp, storedFuturesWallets(t, ex), "an update should store the balances it empties")
	})

	t.Run("snapshot with a cash value and a portfolio margin breakdown", func(t *testing.T) {
		t.Parallel()
		ex := newTestExchange(t)
		useTestCredentials(ex)
		msg := `{"feed":"balances_snapshot","account":"DemoUser","holding":{},"futures":{"F-XBT:USD":{"name":"F-XBT:USD","pair":"XBT/USD","unit":"XBT",` +
			`"portfolio_value":0.1221793845,"balance":0.1219368845,"maintenance_margin":0.0003344,"initial_margin":0.0006689,"available":0.1215104845,` +
			`"unrealized_funding":0.0,"pnl":0.0002425,"cash_value":3645.9702}},"flex_futures":{"currencies":{"USD":{"quantity":5000.0,"value":5000.0,` +
			`"collateral_value":5000.0,"available":5098.031,"haircut":0.0,"conversion_spread":0.0}},"balance_value":5000.0,"portfolio_value":5119.5604,` +
			`"collateral_value":5000.0,"initial_margin":21.5294,"initial_margin_without_orders":21.5294,"maintenance_margin":10.7647,"pnl":119.56,` +
			`"unrealized_funding":0.0004,"total_unrealized":119.5604,"total_unrealized_as_margin":119.5604,"margin_equity":5119.5604,` +
			`"available_margin":5098.031,"total_position_size":1196.0324,"unified_balances":false,"isolated":{},"cross":{"balance_value":5000.0,` +
			`"portfolio_value":5119.5604,"collateral_value":5000.0,"initial_margin":21.5294,"initial_margin_without_orders":21.5294,` +
			`"maintenance_margin":10.7647,"pnl":119.56,"unrealized_funding":0.0004,"total_unrealized":119.5604,"total_unrealized_as_margin":119.5604,` +
			`"margin_equity":5119.5604,"available_margin":5098.031,"effective_leverage":0.2336,"total_position_size":1196.0324,` +
			`"portfolio_margin_breakdown":{"market_risk":35.12,"abs_options_delta":0.02,"net_position_delta":0.06,"futures_maintenance_margin":20.7634,` +
			`"futures_cash_value":3645.9702,"futures_upnl_cash_value":3653.221}}},"timestamp":1687383625330,"seq":5}`
		require.NoError(t, ex.wsFuturesProcessBalances(t.Context(), wsFuturesFeedBalancesSnapshot, []byte(msg)), "wsFuturesProcessBalances must not error")
		got := relayed(ex)
		require.NotEmpty(t, got, "wsFuturesProcessBalances must relay the message")
		b, ok := got[len(got)-1].(*WebsocketFuturesBalances)
		require.True(t, ok, "wsFuturesProcessBalances must relay the message last")
		exp := &WebsocketFuturesBalances{
			Feed:      wsFuturesFeedBalancesSnapshot,
			Account:   "DemoUser",
			Timestamp: types.Time(time.UnixMilli(1687383625330)),
			Sequence:  5,
			Holding:   map[string]float64{},
			Futures: map[string]WebsocketFuturesMarginAccount{"F-XBT:USD": {
				Name:              "F-XBT:USD",
				Pair:              "XBT/USD",
				Unit:              "XBT",
				PortfolioValue:    0.1221793845,
				Balance:           0.1219368845,
				MaintenanceMargin: 0.0003344,
				InitialMargin:     0.0006689,
				Available:         0.1215104845,
				PNL:               0.0002425,
				CashValue:         3645.9702,
			}},
			FlexFutures: &WebsocketFuturesFlexAccount{
				Currencies:                 map[string]WebsocketFuturesFlexCurrency{"USD": {Quantity: 5000, Value: 5000, CollateralValue: 5000, Available: 5098.031}},
				BalanceValue:               5000,
				PortfolioValue:             5119.5604,
				CollateralValue:            5000,
				InitialMargin:              21.5294,
				InitialMarginWithoutOrders: 21.5294,
				MaintenanceMargin:          10.7647,
				PNL:                        119.56,
				UnrealisedFunding:          0.0004,
				TotalUnrealised:            119.5604,
				TotalUnrealisedAsMargin:    119.5604,
				MarginEquity:               5119.5604,
				AvailableMargin:            5098.031,
				TotalPositionSize:          1196.0324,
				UnifiedBalances:            new(false),
				Isolated:                   map[string]WebsocketFuturesFlexIsolatedMargin{},
				Cross: &WebsocketFuturesFlexCrossMargin{
					BalanceValue:               5000,
					PortfolioValue:             5119.5604,
					CollateralValue:            5000,
					InitialMargin:              21.5294,
					InitialMarginWithoutOrders: 21.5294,
					MaintenanceMargin:          10.7647,
					PNL:                        119.56,
					UnrealisedFunding:          0.0004,
					TotalUnrealised:            119.5604,
					TotalUnrealisedAsMargin:    119.5604,
					MarginEquity:               5119.5604,
					AvailableMargin:            5098.031,
					EffectiveLeverage:          0.2336,
					TotalPositionSize:          1196.0324,
					PortfolioMarginBreakdown: &WebsocketFuturesPortfolioMarginBreakdown{
						MarketRisk:                    35.12,
						AbsoluteOptionsDelta:          0.02,
						NetPositionDelta:              0.06,
						FuturesMaintenanceMargin:      20.7634,
						FuturesCashValue:              3645.9702,
						FuturesUnrealisedPNLCashValue: 3653.221,
					},
				},
			},
		}
		assert.Equal(t, exp, b, "wsFuturesProcessBalances should relay the snapshot as sent")
	})

	t.Run("margin account stored under its REST name", func(t *testing.T) {
		t.Parallel()
		ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
			if !assert.Equal(t, "/derivatives/api/v3/accounts", r.URL.Path, "only the futures accounts should be requested") {
				http.Error(w, "unexpected request", http.StatusNotFound)
				return
			}
			// Another account's credentials hold no margin account
			accounts := `"fi_xbtusd":{"type":"marginAccount","currency":"xbt","balances":{"xbt":"1","xrp":"9","FI_XBTUSD_171215":"5000"},` +
				`"auxiliary":{"af":0.5},"marginRequirements":{},"triggerEstimates":{}},`
			if r.Header.Get("APIKey") != "test-key" {
				accounts = ""
			}
			_, err := w.Write([]byte(`{"result":"success","accounts":{` + accounts + `"cash":{"type":"cashAccount","balances":{"usd":"100"}},` +
				`"flex":{"type":"multiCollateralMarginAccount","currencies":{}}},"serverTime":"2026-10-16T00:00:00.000Z"}`))
			assert.NoError(t, err, "Write should not error")
		})
		_, err := ex.UpdateAccountBalances(t.Context(), asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		other := accounts.DeployCredentialsToContext(t.Context(), &accounts.Credentials{Key: "other-key", Secret: testSecret})
		_, err = ex.UpdateAccountBalances(other, asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error for other credentials")

		update := `{"feed":"balances","account":"DemoUser","futures":{"F-XBT:USD":{"name":"F-XBT:USD","pair":"XBT/USD","unit":"XBT","balance":0.75,"available":0.5}},"timestamp":1640995200000,"seq":2}`
		require.NoError(t, ex.wsFuturesHandleData(t.Context(), nil, []byte(update)), "wsFuturesHandleData must not error for a balances update")
		got := relayed(ex)
		require.Len(t, got, 2, "the update must relay the margin account and the message")
		subAccts, ok := got[0].(accounts.SubAccounts)
		require.True(t, ok, "the margin account must be relayed as a sub-account")
		require.Len(t, subAccts, 1, "one margin account must be relayed")
		assert.Equal(t, "fi_xbtusd", subAccts[0].ID, "the margin account should be relayed under its REST name")
		b, err := ex.Accounts.GetBalance("fi_xbtusd", ex.GetDefaultCredentials(), asset.Futures, currency.XBT)
		require.NoError(t, err, "GetBalance must not error")
		b.UpdatedAt = time.Time{}
		assert.Equal(t, accounts.Balance{Currency: currency.XBT, Total: 0.75, Hold: 0.25, Free: 0.5}, b, "the margin account's balance should be stored under its REST name, whatever another account's REST read held")
		b, err = ex.Accounts.GetBalance("fi_xbtusd", ex.GetDefaultCredentials(), asset.Futures, currency.XRP)
		require.NoError(t, err, "GetBalance must not error")
		assert.Equal(t, 9.0, b.Total, "the margin account's other currencies should be kept")
	})

	t.Run("unified wallet", func(t *testing.T) {
		t.Parallel()
		newUnifiedTestExchange := func(t *testing.T) *Exchange {
			t.Helper()
			ex := newHTTPTestExchange(t, func(w http.ResponseWriter, r *http.Request) {
				if !assert.Equal(t, "/derivatives/api/v3/accounts", r.URL.Path, "only the futures accounts should be requested") {
					http.Error(w, "unexpected request", http.StatusNotFound)
					return
				}
				_, err := w.Write([]byte(`{"result":"success","accounts":{"cash":{"type":"cashAccount","balances":{}},"flex":{"type":"multiCollateralMarginAccount",` +
					`"currencies":{"USD":{"quantity":100,"value":100,"collateral_value":100,"available":100}}}},"serverTime":"2026-10-30T00:00:00.000Z"}`))
				assert.NoError(t, err, "Write should not error")
			})
			// The unified wallet holds the account's spot and futures funds as one balance, which spot lists
			require.NoError(t, ex.Accounts.Save(t.Context(), accounts.SubAccounts{{AssetType: asset.Spot, Balances: accounts.CurrencyBalances{currency.USD: {Total: 100, Free: 100}}}}, true), "Save must not error")
			return ex
		}
		ex := newUnifiedTestExchange(t)
		totalUSD := func(ex *Exchange) float64 {
			balances, err := ex.Accounts.CurrencyBalances(nil, asset.All)
			require.NoError(t, err, "CurrencyBalances must not error")
			return balances[currency.USD].Total
		}
		read, err := ex.UpdateAccountBalances(t.Context(), asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		assert.Equal(t, map[string]accounts.CurrencyBalances{"cash": {}, "flex": {}}, futuresWalletBalances(read),
			"a futures read should return the multi-collateral wallet emptied until the balances feed reports it separate, as Kraken's reply does not say whether it is unified")
		assert.Equal(t, 100.0, totalUSD(ex), "a futures read before the balances feed reports the wallet should leave its funds to spot alone, so a unified wallet's are counted once")
		send := func(ex *Exchange, msg string) []any {
			require.NoErrorf(t, ex.wsFuturesHandleData(t.Context(), nil, []byte(msg)), "wsFuturesHandleData must not error for %s", msg)
			return relayed(ex)
		}

		got := send(ex, `{"feed":"balances_snapshot","account":"DemoUser","holding":{},"flex_futures":{"currencies":{"USD":{"quantity":100,"available":100}},"unified_balances":true},"timestamp":1640995200000,"seq":1}`)
		require.Len(t, got, 2, "the snapshot must relay the wallets it stored and the message")
		subAccts, ok := got[0].(accounts.SubAccounts)
		require.True(t, ok, "the wallets must be relayed as sub-accounts")
		assert.Equal(t, map[string]accounts.CurrencyBalances{"cash": {}, "flex": {}}, futuresWalletBalances(subAccts), "the snapshot should relay the multi-collateral wallet emptied once it is the unified wallet")
		assert.Equal(t, 100.0, totalUSD(ex), "a snapshot reporting the multi-collateral wallet as the unified wallet should leave its funds to spot alone")

		send(ex, `{"feed":"balances","account":"DemoUser","flex_futures":{"currencies":{"USD":{"quantity":90,"available":90}}},"timestamp":1640995200001,"seq":2}`)
		assert.Empty(t, storedFuturesWallets(t, ex)["flex"], "an update leaving out whether the multi-collateral wallet is the unified wallet should keep it emptied")

		read, err = ex.UpdateAccountBalances(t.Context(), asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		assert.Equal(t, map[string]accounts.CurrencyBalances{"cash": {}, "flex": {}}, futuresWalletBalances(read), "a futures read should return the unified wallet's multi-collateral wallet emptied")
		assert.Equal(t, 100.0, totalUSD(ex), "a futures read after the balances feed reported the unified wallet should leave its funds to spot alone")

		send(ex, `{"feed":"balances_snapshot","account":"DemoUser","holding":{},"flex_futures":{"currencies":{"USD":{"quantity":50,"available":50}},"unified_balances":false},"timestamp":1640995200002,"seq":3}`)
		assert.Equal(t, accounts.CurrencyBalances{currency.USD: {Currency: currency.USD, Total: 50, Free: 50}}, storedFuturesWallets(t, ex)["flex"], "a snapshot reporting a separate multi-collateral wallet should store it")
		_, err = ex.UpdateAccountBalances(t.Context(), asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		assert.Equal(t, accounts.CurrencyBalances{currency.USD: {Currency: currency.USD, Total: 100, Free: 100}}, storedFuturesWallets(t, ex)["flex"],
			"a futures read should store a multi-collateral wallet the balances feed reported separate as read")
		assert.Equal(t, 200.0, totalUSD(ex), "a separate multi-collateral wallet's funds should be counted beside spot's")

		// Spot reads keep the unified wallet's funds current only while spot is enabled
		require.NoError(t, ex.CurrencyPairs.SetAssetEnabled(asset.Spot, false), "SetAssetEnabled must not error")
		send(ex, `{"feed":"balances_snapshot","account":"DemoUser","holding":{},"flex_futures":{"currencies":{"USD":{"quantity":125,"available":125}},"unified_balances":true},"timestamp":1640995200003,"seq":4}`)
		assert.Equal(t, accounts.CurrencyBalances{currency.USD: {Currency: currency.USD, Total: 125, Free: 125}}, storedFuturesWallets(t, ex)["flex"],
			"the unified wallet should be stored under futures while spot is disabled")

		// Kraken documents unified_balances as false for a separate wallet, and its snapshot examples leave it out
		ex = newUnifiedTestExchange(t)
		send(ex, `{"feed":"balances_snapshot","account":"DemoUser","holding":{},"flex_futures":{"currencies":{"USD":{"quantity":30,"available":30}}},"timestamp":1640995200000,"seq":0}`)
		assert.Equal(t, accounts.CurrencyBalances{currency.USD: {Currency: currency.USD, Total: 30, Free: 30}}, storedFuturesWallets(t, ex)["flex"],
			"a snapshot leaving out unified_balances should store the multi-collateral wallet as a separate wallet")
		_, err = ex.UpdateAccountBalances(t.Context(), asset.Futures)
		require.NoError(t, err, "UpdateAccountBalances must not error")
		assert.Equal(t, accounts.CurrencyBalances{currency.USD: {Currency: currency.USD, Total: 100, Free: 100}}, storedFuturesWallets(t, ex)["flex"],
			"a futures read should store as read a multi-collateral wallet a snapshot reported separate by leaving out unified_balances")
		send(ex, `{"feed":"balances_snapshot","account":"DemoUser","holding":{},"flex_futures":{"currencies":{"USD":{"quantity":100,"available":100}},"unified_balances":true},"timestamp":1640995200001,"seq":0}`)
		require.Empty(t, storedFuturesWallets(t, ex)["flex"], "a snapshot reporting the unified wallet must leave the multi-collateral wallet emptied")
		send(ex, `{"feed":"balances_snapshot","account":"DemoUser","holding":{},"flex_futures":{"currencies":{"USD":{"quantity":20,"available":20}}},"timestamp":1640995200002,"seq":0}`)
		assert.Equal(t, accounts.CurrencyBalances{currency.USD: {Currency: currency.USD, Total: 20, Free: 20}}, storedFuturesWallets(t, ex)["flex"],
			"a snapshot leaving out unified_balances should report the multi-collateral wallet separate, though an earlier one reported it unified")

		noCreds := newTestExchange(t)
		noCreds.SkipAuthCheck = false
		sharedtestvalues.SetTestCredentials(noCreds, &accounts.Credentials{})
		// The cases share noCreds and run in turn, as each reads what its own message relayed
		for _, tc := range []struct{ name, msg string }{
			{name: "an update carrying an empty multi-collateral wallet", msg: `{"feed":"balances","account":"DemoUser","flex_futures":{}}`},
			{name: "a snapshot carrying no wallet", msg: `{"feed":"balances_snapshot","account":"DemoUser"}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				require.NoErrorf(t, noCreds.wsFuturesHandleData(t.Context(), nil, []byte(tc.msg)), "wsFuturesHandleData must not need credentials for %s, which carries no wallet and says nothing of the wallet's kind", tc.msg)
				assert.Lenf(t, relayed(noCreds), 1, "wsFuturesHandleData should relay %s, which carries no wallet", tc.msg)
			})
		}
		for _, tc := range []struct{ name, flex string }{
			{name: "a snapshot reporting the unified wallet", flex: `{"unified_balances":true}`},
			{name: "a snapshot reporting a separate wallet", flex: `{"unified_balances":false}`},
			{name: "a snapshot leaving out the wallet's kind", flex: `{}`},
		} {
			t.Run(tc.name, func(t *testing.T) {
				err := noCreds.wsFuturesHandleData(t.Context(), nil, []byte(`{"feed":"balances_snapshot","account":"DemoUser","flex_futures":`+tc.flex+`}`))
				assert.ErrorIsf(t, err, exchange.ErrCredentialsAreEmpty, "wsFuturesHandleData should return the error recording the wallet's kind a snapshot carrying %s reports", tc.flex)
			})
		}
	})
}
