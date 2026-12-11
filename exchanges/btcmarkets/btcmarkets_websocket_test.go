package btcmarkets

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	gws "github.com/gorilla/websocket"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/thrasher-corp/gocryptotrader/config"
	"github.com/thrasher-corp/gocryptotrader/currency"
	"github.com/thrasher-corp/gocryptotrader/encoding/json"
	"github.com/thrasher-corp/gocryptotrader/exchange/accounts"
	"github.com/thrasher-corp/gocryptotrader/exchange/websocket"
	"github.com/thrasher-corp/gocryptotrader/exchanges/asset"
	"github.com/thrasher-corp/gocryptotrader/exchanges/request"
	"github.com/thrasher-corp/gocryptotrader/exchanges/subscription"
	"github.com/thrasher-corp/gocryptotrader/exchanges/ticker"
	testexch "github.com/thrasher-corp/gocryptotrader/internal/testing/exchange"
	mockws "github.com/thrasher-corp/gocryptotrader/internal/testing/websocket"
)

type subscriptionConnection struct {
	websocket.Connection
	messages []WsSubscribe
	onSend   func() error
}

func (c *subscriptionConnection) SendJSONMessage(_ context.Context, _ request.EndpointLimit, payload any) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	var message WsSubscribe
	if err := json.Unmarshal(raw, &message); err != nil {
		return err
	}
	c.messages = append(c.messages, message)
	if c.onSend != nil {
		callback := c.onSend
		c.onSend = nil
		return callback()
	}
	return nil
}

func newSubscriptionConnection(t *testing.T, e *Exchange) *subscriptionConnection {
	t.Helper()
	conn, err := e.Websocket.CreateTestConnection(asset.Spot)
	require.NoError(t, err, "managed test connection must initialise")
	capture := &subscriptionConnection{Connection: conn}
	require.NoError(t, e.Websocket.TrackTestConnection(asset.Spot, capture), "test connection must register")
	return capture
}

func TestSubscribe(t *testing.T) {
	t.Parallel()
	t.Run("public ticker continues after private subscription refusal", func(t *testing.T) {
		t.Parallel()
		ex := new(Exchange)
		require.NoError(t, testexch.Setup(ex), "exchange setup must succeed")
		ex.SkipAuthCheck = true
		ex.SetCredentials(&accounts.Credentials{Key: "test-key", Secret: "test-secret"})
		ex.Websocket.SetCanUseAuthenticatedEndpoints(true)
		require.NoError(t, ex.CurrencyPairs.StorePairs(asset.Spot, currency.Pairs{spotTestPair}, true), "public pair must be enabled")
		ex.Features.Subscriptions = subscription.List{{Enabled: true, Channel: subscription.TickerChannel, Asset: asset.Spot}}
		server := httptest.NewTestServer(t, mockws.CurryWsMockUpgrader(t, func(_ testing.TB, payload []byte, socket *gws.Conn) error {
			var msg WsSubscribe
			if err := json.Unmarshal(payload, &msg); err != nil {
				return err
			}
			if !slices.Contains(msg.Channels, orderChange) {
				return nil
			}
			assert.NotEmpty(t, msg.Signature, "private request should be signed")
			if err := socket.WriteJSON(WsError{MessageType: "error", Code: 401, Message: "private subscription refused"}); err != nil {
				return err
			}
			return socket.WriteMessage(gws.TextMessage, []byte(`{"messageType":"tick","marketId":"BTC-AUD","timestamp":"2019-04-08T18:56:17.405Z","bestBid":"98","bestAsk":"102","lastPrice":"100","volume24h":"150"}`))
		}))
		server.Start()
		require.NoError(t, ex.Websocket.SetAllConnectionURLs("ws"+strings.TrimPrefix(server.URL, "http")), "test websocket endpoint must be configured")
		t.Cleanup(func() {
			if err := ex.Websocket.Disable(); err != nil {
				assert.ErrorIs(t, err, websocket.ErrAlreadyDisabled, "manager should disable")
			}
			if err := ex.Websocket.Shutdown(); err != nil {
				assert.ErrorIs(t, err, websocket.ErrNotConnected, "manager should close the socket")
			}
		})
		require.NoError(t, ex.Websocket.Enable(t.Context()), "public subscription must connect")
		before, err := ex.Websocket.GetConnection(asset.Spot)
		require.NoError(t, err, "public socket must be available")
		ex.Features.Subscriptions = append(ex.Features.Subscriptions, &subscription.Subscription{Enabled: true, Authenticated: true, Channel: subscription.MyOrdersChannel})
		require.NoError(t, ex.Websocket.FlushChannels(t.Context()), "flush must send the private subscription")
		ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
		defer cancel()
		var refused bool
		for {
			select {
			case event := <-ex.Websocket.DataHandler.C:
				switch data := event.Data.(type) {
				case error:
					require.ErrorContains(t, data, "private subscription refused", "reader must relay the private refusal")
					refused = true
				case *ticker.Price:
					require.True(t, refused, "private refusal must precede the public update")
					assert.Equal(t, float64(100), data.Last, "public ticker should continue after the refusal")
					after, err := ex.Websocket.GetConnection(asset.Spot)
					require.NoError(t, err, "public socket must remain available")
					assert.Same(t, before, after, "public data should use the original socket")
					return
				}
			case <-ctx.Done():
				require.FailNow(t, "public ticker must arrive after private refusal")
			}
		}
	})
	t.Run("initial message belongs to each connection", func(t *testing.T) {
		t.Parallel()
		e := new(Exchange)
		require.NoError(t, testexch.Setup(e), "exchange must initialise")
		first, second := newSubscriptionConnection(t, e), newSubscriptionConnection(t, e)
		firstSub := &subscription.Subscription{Channel: subscription.TickerChannel, QualifiedChannel: tick, Asset: asset.Spot, Pairs: currency.Pairs{spotTestPair}}
		require.NoError(t, e.Subscribe(t.Context(), first, subscription.List{firstSub}), "first subscription must succeed")
		require.NoError(t, first.Subscriptions().Add(firstSub), "manager-owned connection store must record subscription")
		secondSubs := subscription.List{
			{Channel: subscription.OrderbookChannel, QualifiedChannel: wsOrderbookUpdate, Asset: asset.Spot, Pairs: currency.Pairs{spotTestPair}},
			{Channel: subscription.HeartbeatChannel, QualifiedChannel: heartbeat},
		}
		require.NoError(t, e.Subscribe(t.Context(), second, secondSubs), "second connection subscriptions must succeed")
		require.Len(t, second.messages, 2, "different pair groups must produce two messages")
		assert.Equal(t, subscribe, second.messages[0].MessageType, "new socket should start with subscribe despite other active sockets")
		assert.Empty(t, second.messages[0].ClientType, "initial subscribe should omit clientType")
		assert.Equal(t, addSubscription, second.messages[1].MessageType, "next successful batch should add subscriptions")
		assert.Equal(t, clientType, second.messages[1].ClientType, "addSubscription should include clientType")
	})
	pairs := currency.Pairs{spotTestPair, currency.NewPairWithDelimiter("ETH", "AUD", currency.DashDelimiter)}
	for _, tc := range []struct {
		name     string
		held     subscription.List
		state    subscription.State
		incoming subscription.List
		channels []string
		markets  []string
		key      string
	}{
		{
			name:  "public channels beside the order and account streams",
			held:  subscription.List{{Channel: subscription.MyOrdersChannel, QualifiedChannel: orderChange, Authenticated: true}, {Channel: subscription.MyAccountChannel, QualifiedChannel: fundChange, Authenticated: true}},
			state: subscription.SubscribedState,
			incoming: subscription.List{
				{Channel: subscription.TickerChannel, QualifiedChannel: tick, Asset: asset.Spot, Pairs: pairs},
				{Channel: subscription.OrderbookChannel, QualifiedChannel: wsOrderbookUpdate, Asset: asset.Spot, Pairs: pairs},
			},
			channels: []string{tick, wsOrderbookUpdate},
			markets:  pairs.Strings(),
		},
		{
			name:  "account streams beside a public ticker",
			held:  subscription.List{{Channel: subscription.TickerChannel, QualifiedChannel: tick, Asset: asset.Spot, Pairs: currency.Pairs{spotTestPair}}},
			state: subscription.SubscribedState,
			incoming: subscription.List{
				{Channel: subscription.MyOrdersChannel, QualifiedChannel: orderChange, Authenticated: true},
				{Channel: subscription.MyAccountChannel, QualifiedChannel: fundChange, Authenticated: true},
			},
			channels: []string{orderChange, fundChange},
			key:      "mock-key",
		},
		{
			name:     "a ticker beside the heartbeat",
			held:     subscription.List{{Channel: subscription.HeartbeatChannel, QualifiedChannel: heartbeat}},
			state:    subscription.SubscribedState,
			incoming: subscription.List{{Channel: subscription.TickerChannel, QualifiedChannel: tick, Asset: asset.Spot, Pairs: currency.Pairs{spotTestPair}}},
			channels: []string{tick},
			markets:  []string{spotTestPair.String()},
		},
		{
			name:     "a ticker beside a heartbeat whose removal failed",
			held:     subscription.List{{Channel: subscription.HeartbeatChannel, QualifiedChannel: heartbeat}},
			state:    subscription.ResubscribingState,
			incoming: subscription.List{{Channel: subscription.TickerChannel, QualifiedChannel: tick, Asset: asset.Spot, Pairs: currency.Pairs{spotTestPair}}},
			channels: []string{tick},
			markets:  []string{spotTestPair.String()},
		},
	} {
		t.Run("later call adds "+tc.name, func(t *testing.T) {
			t.Parallel()
			e := new(Exchange)
			require.NoError(t, testexch.Setup(e), "exchange must initialise")
			e.SkipAuthCheck = true
			e.SetCredentials(&accounts.Credentials{Key: "mock-key", Secret: "bW9jay1zZWNyZXQ="})
			conn := newSubscriptionConnection(t, e)
			for _, held := range tc.held {
				require.NoError(t, held.SetState(tc.state), "held subscription must take the state the manager leaves")
				require.NoError(t, conn.Subscriptions().Add(held), "connection must already hold the subscription")
			}
			require.NoError(t, e.Subscribe(t.Context(), conn, tc.incoming), "later subscription must succeed")
			require.Len(t, conn.messages, 1, "later subscription must be sent once")
			assert.Equal(t, addSubscription, conn.messages[0].MessageType, "later call should add to the session rather than replace it")
			assert.Equal(t, clientType, conn.messages[0].ClientType, "addSubscription should include clientType")
			assert.ElementsMatch(t, tc.channels, conn.messages[0].Channels, "addSubscription should name every new channel")
			assert.ElementsMatch(t, tc.markets, conn.messages[0].MarketIDs, "addSubscription should name every market in the group")
			assert.Equal(t, tc.key, conn.messages[0].Key, "addSubscription should carry the key only when the call adds private channels")
			assert.Equal(t, tc.key != "", conn.messages[0].Signature != "", "addSubscription should carry a signature only when the call adds private channels")
			assert.Equal(t, tc.key != "", conn.messages[0].Timestamp != "", "addSubscription should carry its signed timestamp only when the call adds private channels")
			for _, sub := range tc.incoming {
				assert.Equal(t, subscription.SubscribedState, sub.State(), "added subscription should be marked subscribed")
				assert.Same(t, sub, e.Websocket.GetSubscription(sub), "added subscription should be recorded")
				assert.NoError(t, e.Websocket.RemoveSubscriptions(conn, sub), "added subscription should be removable through its connection")
				assert.Nil(t, e.Websocket.GetSubscription(sub), "removed subscription should leave no other record")
			}
		})
	}
	t.Run("failed first batch leaves the next to subscribe", func(t *testing.T) {
		t.Parallel()
		e := new(Exchange)
		require.NoError(t, testexch.Setup(e), "exchange must initialise")
		conn := newSubscriptionConnection(t, e)
		conn.onSend = func() error { return websocket.ErrNotConnected }
		subs := subscription.List{
			{Channel: subscription.OrderbookChannel, QualifiedChannel: wsOrderbookUpdate, Asset: asset.Spot, Pairs: currency.Pairs{spotTestPair}},
			{Channel: subscription.HeartbeatChannel, QualifiedChannel: heartbeat},
		}
		assert.ErrorIs(t, e.Subscribe(t.Context(), conn, subs), websocket.ErrNotConnected, "failed batch should be reported")
		require.Len(t, conn.messages, 2, "both batches must be attempted")
		assert.ElementsMatch(t, [][]string{{wsOrderbookUpdate}, {heartbeat}}, [][]string{conn.messages[0].Channels, conn.messages[1].Channels}, "each batch should be attempted once")
		assert.Equal(t, subscribe, conn.messages[1].MessageType, "next batch should subscribe while the session has no subscription")
		for _, sub := range subs {
			if slices.Contains(conn.messages[1].Channels, sub.QualifiedChannel) {
				assert.Equal(t, subscription.SubscribedState, sub.State(), "sent subscription should be marked subscribed")
				assert.Same(t, sub, e.Websocket.GetSubscription(sub), "sent subscription should be recorded")
				assert.NoError(t, e.Websocket.RemoveSubscriptions(conn, sub), "sent subscription should be removable through its connection")
				assert.Nil(t, e.Websocket.GetSubscription(sub), "removed subscription should leave no other record")
			} else {
				assert.Equal(t, subscription.InactiveState, sub.State(), "unsent subscription should stay inactive")
				assert.Nil(t, e.Websocket.GetSubscription(sub), "unsent subscription should not be recorded")
				assert.Nil(t, conn.Subscriptions().Get(sub), "unsent subscription should not be held by the connection")
			}
		}
	})
	t.Run("mixed call sends the ticker and signs the order stream", func(t *testing.T) {
		t.Parallel()
		e := new(Exchange)
		require.NoError(t, testexch.Setup(e), "exchange must initialise")
		e.SkipAuthCheck = true
		e.SetCredentials(&accounts.Credentials{Key: "mock-key", Secret: "bW9jay1zZWNyZXQ="})
		conn := newSubscriptionConnection(t, e)
		subs := subscription.List{
			{Channel: subscription.TickerChannel, QualifiedChannel: tick, Asset: asset.Spot, Pairs: currency.Pairs{spotTestPair}},
			{Channel: subscription.MyOrdersChannel, QualifiedChannel: orderChange, Authenticated: true},
		}
		require.NoError(t, e.Subscribe(t.Context(), conn, subs), "mixed subscription must succeed")
		require.Len(t, conn.messages, 2, "each pair group must be sent")
		assert.Equal(t, subscribe, conn.messages[0].MessageType, "mixed call should open the session with its first batch")
		assert.Equal(t, addSubscription, conn.messages[1].MessageType, "mixed call should add its second batch to the session")
		i := slices.IndexFunc(conn.messages, func(m WsSubscribe) bool { return slices.Contains(m.Channels, tick) })
		require.NotEqual(t, -1, i, "ticker batch must be sent")
		assert.Equal(t, []string{tick}, conn.messages[i].Channels, "ticker batch should carry only the ticker")
		assert.Equal(t, []string{spotTestPair.String()}, conn.messages[i].MarketIDs, "ticker batch should name its market")
		i = slices.IndexFunc(conn.messages, func(m WsSubscribe) bool { return slices.Contains(m.Channels, orderChange) })
		require.NotEqual(t, -1, i, "order stream batch must be sent")
		assert.Equal(t, []string{orderChange}, conn.messages[i].Channels, "order stream batch should carry only the order stream")
		assert.Empty(t, conn.messages[i].MarketIDs, "order stream batch should name no market")
		assert.Equal(t, "mock-key", conn.messages[i].Key, "order stream batch should include credentials")
		assert.NotEmpty(t, conn.messages[i].Signature, "order stream batch should carry a signature")
		assert.NotEmpty(t, conn.messages[i].Timestamp, "order stream batch should carry its signed timestamp")
		for _, sub := range subs {
			assert.Equal(t, subscription.SubscribedState, sub.State(), "mixed subscription should be marked subscribed")
			assert.Same(t, sub, e.Websocket.GetSubscription(sub), "mixed subscription should be recorded")
		}
	})
	t.Run("private subscription is signed before sending", func(t *testing.T) {
		t.Parallel()
		e := new(Exchange)
		require.NoError(t, testexch.Setup(e), "exchange must initialise")
		e.SkipAuthCheck = true
		e.SetCredentials(&accounts.Credentials{Key: "mock-key", Secret: "bW9jay1zZWNyZXQ="})
		conn := newSubscriptionConnection(t, e)
		require.NoError(t, e.Subscribe(t.Context(), conn, subscription.List{{Channel: subscription.MyOrdersChannel, QualifiedChannel: orderChange, Authenticated: true}}), "private subscription must succeed")
		require.Len(t, conn.messages, 1, "private request must be sent once")
		assert.Equal(t, "mock-key", conn.messages[0].Key, "private request should include credentials")
		assert.NotEmpty(t, conn.messages[0].Signature, "private request should already be signed")
		assert.NotEmpty(t, conn.messages[0].Timestamp, "private request should include its signed timestamp")
	})
}

func TestUnsubscribe(t *testing.T) {
	t.Parallel()
	e := new(Exchange)
	require.NoError(t, testexch.Setup(e), "exchange must initialise")
	conn := newSubscriptionConnection(t, e)
	sub := &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: wsOrderbookUpdate, Asset: asset.Spot, Pairs: currency.Pairs{spotTestPair}}
	require.NoError(t, e.Websocket.AddSuccessfulSubscriptions(conn, sub), "subscription must register")
	require.NoError(t, e.Unsubscribe(t.Context(), conn, subscription.List{sub}), "unsubscription must succeed")
	require.Len(t, conn.messages, 1, "one unsubscription must be sent")
	assert.Equal(t, []string{wsOrderbookUpdate}, conn.messages[0].Channels, "unsubscription should use the wire channel")
	assert.Nil(t, e.Websocket.GetSubscription(sub), "subscription should leave its managed store")
}

func TestReSubscribeSpecificOrderbook(t *testing.T) {
	t.Parallel()
	t.Run("legacy entry point resolves the managed connection", func(t *testing.T) {
		t.Parallel()
		e := new(Exchange)
		require.NoError(t, testexch.Setup(e), "exchange must initialise")
		require.ErrorIs(t, e.ReSubscribeSpecificOrderbook(spotTestPair), websocket.ErrNotConnected, "legacy entry point must reject disconnected use")

		server, dialer := mockws.NewTestServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			mockws.WsMockUpgrader(t, w, r, mockws.EchoHandler)
		}))
		e.Websocket = websocket.NewManager()
		require.NoError(t, e.Websocket.Setup(&websocket.ManagerSetup{
			UseMultiConnectionManagement: true,
			ExchangeConfig:               &config.Exchange{Name: e.Name, Features: &config.FeaturesConfig{Enabled: config.FeaturesEnabledConfig{Websocket: true}}, WebsocketTrafficTimeout: time.Hour},
			Features:                     &e.Features.Supports.WebsocketCapabilities,
		}), "test manager must initialise")
		sub := &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: wsOrderbookUpdate, Asset: asset.Spot, Pairs: currency.Pairs{spotTestPair}}
		require.NoError(t, e.Websocket.SetupNewConnection(&websocket.ConnectionSetup{
			URL:                   "ws" + server.URL[len("http"):],
			MessageFilter:         asset.Spot,
			Connector:             func(ctx context.Context, conn websocket.Connection) error { return conn.Dial(ctx, dialer, nil, nil) },
			GenerateSubscriptions: func(context.Context) (subscription.List, error) { return subscription.List{sub}, nil },
			Subscriber:            e.Subscribe,
			Unsubscriber:          e.Unsubscribe,
			Handler:               func(context.Context, websocket.Connection, []byte) error { return nil },
		}), "test connection must register")
		t.Cleanup(func() {
			assert.NoError(t, e.Websocket.Disable(), "manager should disable")
			if err := e.Websocket.Shutdown(); err != nil {
				assert.ErrorIs(t, err, websocket.ErrNotConnected, "manager should close the socket or already be disconnected")
			}
		})
		require.NoError(t, e.WsConnect(), "legacy connect entry point must start managed lifecycle")
		conn, err := e.Websocket.GetConnection(asset.Spot)
		require.NoError(t, err, "managed connection must be available")
		require.NoError(t, e.ReSubscribeSpecificOrderbook(spotTestPair), "legacy entry point must resolve the owning connection")
		assert.Same(t, sub, conn.Subscriptions().Get(sub), "legacy recovery should preserve ownership")
		require.ErrorIs(t, e.ReSubscribeSpecificOrderbook(currency.NewPair(currency.ETH, currency.AUD)), subscription.ErrNotFound, "legacy entry point must not refresh an unowned book")
	})
}

func TestResubscribeOrderbookOnConnection(t *testing.T) {
	t.Parallel()
	e := new(Exchange)
	require.NoError(t, testexch.Setup(e), "exchange must initialise")
	other, owner := newSubscriptionConnection(t, e), newSubscriptionConnection(t, e)
	sub := &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: wsOrderbookUpdate, Asset: asset.Spot, Pairs: currency.Pairs{spotTestPair, currency.NewPair(currency.ETH, currency.AUD)}}
	require.NoError(t, e.Websocket.AddSuccessfulSubscriptions(owner, sub), "grouped subscription must register")
	require.NoError(t, owner.Subscriptions().Add(sub), "connection must own its grouped subscription")
	require.NoError(t, e.resubscribeOrderbookOnConnection(t.Context(), owner, spotTestPair), "owning connection must refresh the book")
	require.Len(t, owner.messages, 2, "refresh must remove then add the affected pair")
	assert.Equal(t, removeSubscription, owner.messages[0].MessageType, "refresh should unsubscribe first")
	assert.Equal(t, addSubscription, owner.messages[1].MessageType, "refresh should add to the existing session")
	for _, message := range owner.messages {
		assert.Equal(t, []string{wsOrderbookUpdate}, message.Channels, "refresh should retain the wire channel")
		assert.Equal(t, []string{spotTestPair.String()}, message.MarketIDs, "refresh should affect only the requested pair")
	}
	assert.Empty(t, other.messages, "other connection should receive no refresh traffic")
	assert.Same(t, sub, owner.Subscriptions().Get(sub), "connection should retain the original grouped subscription")
	assert.Same(t, sub, e.Websocket.GetSubscription(sub), "manager should retain the original grouped subscription")
	t.Run("response before ownership is copied", func(t *testing.T) {
		t.Parallel()
		e := new(Exchange)
		require.NoError(t, testexch.Setup(e), "exchange must initialise")
		conn := newSubscriptionConnection(t, e)
		sub := &subscription.Subscription{Channel: subscription.OrderbookChannel, QualifiedChannel: wsOrderbookUpdate, Asset: asset.Spot, Pairs: currency.Pairs{spotTestPair}}
		conn.onSend = func() error {
			assert.Empty(t, conn.Subscriptions().List(), "response should arrive before ownership is copied")
			return e.resubscribeOrderbookOnConnection(t.Context(), conn, spotTestPair)
		}
		require.NoError(t, e.Subscribe(t.Context(), conn, subscription.List{sub}), "early orderbook recovery must not depend on ownership bookkeeping")
		require.Len(t, conn.messages, 3, "initial subscription must be followed by removal and recovery")
		assert.Equal(t, removeSubscription, conn.messages[1].MessageType, "early recovery should remove the affected pair")
		assert.Equal(t, addSubscription, conn.messages[2].MessageType, "early recovery should add the affected pair")
		assert.Same(t, sub, e.Websocket.GetSubscription(sub), "subscription callback should retain the original manager entry")
		assert.Empty(t, conn.Subscriptions().List(), "recovery should not create premature connection ownership")
		require.NoError(t, conn.Subscriptions().Add(sub), "manager must still be able to copy ownership without duplicates")
	})
}

func TestWebsocketConnect(t *testing.T) {
	t.Parallel()
	e := new(Exchange)
	require.NoError(t, testexch.Setup(e), "exchange must initialise")
	require.False(t, e.Websocket.IsEnabled(), "test setup must leave websocket disabled")
	require.ErrorIs(t, e.WsConnect(), websocket.ErrWebsocketNotEnabled, "legacy connector must use the manager lifecycle")
}

func TestDialWebsocket(t *testing.T) {
	t.Parallel()
	ex := new(Exchange)
	require.NoError(t, testexch.Setup(ex), "exchange setup must succeed")
	assert.ErrorIs(t, ex.dialWebsocket(t.Context(), nil), websocket.ErrWebsocketNotEnabled, "disabled manager should reject the dial before opening a socket")
}
